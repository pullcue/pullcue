// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package catchup

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
)

const (
	// reservePart is how much of an installation's calls looks leave to webhooks,
	// which use the same allowance: a fifth.
	reservePart = 5
	// firstWait is how long a look waits after a failure, and the looks of an
	// installation after GitHub refuses a call for a rate limit. The wait doubles
	// each time that this happens again, up to longestWait.
	firstWait   = time.Minute
	longestWait = 15 * time.Minute
	// suspendedWait is how long the looks of an installation wait each time that
	// GitHub says it is suspended.
	suspendedWait = 15 * time.Minute
)

// waiting gives the wait after something has gone wrong for the nth time in a row.
func waiting(n int) time.Duration {
	d := firstWait
	for ; n > 1 && d < longestWait; n-- {
		d *= 2
	}
	return min(d, longestWait)
}

// reason is why the looks of an installation wait.
type reason int

const (
	// reserved means that so few calls are left that they are kept for webhooks.
	reserved reason = iota
	// refused means that GitHub refused a call for a rate limit.
	refused
	// suspended means that GitHub says the installation is suspended.
	suspended
)

// waitError says that no look at a repository of an installation may call GitHub
// before a time. It is no failure of the look.
type waitError struct {
	why   reason
	until time.Time
	// err is GitHub's refusal, or nil if the reserve is the reason.
	err error
	// again means that the installation is still suspended after such a wait.
	again bool
}

func (e *waitError) Error() string {
	if e.err == nil {
		return fmt.Sprintf("GitHub's allowance is kept for webhooks until %v", e.until)
	}
	return e.err.Error()
}

// hold is what GitHub's refusals mean for the looks of an installation.
type hold struct {
	waitError
	// refusals counts the rate limits that were met one after another.
	refusals int
}

// refuse returns the hold after GitHub has refused a call for a rate limit that it
// says holds until named. A refusal while the hold is in force is one of a call made
// at the same time as the one that led to it, and is not counted again.
func (h hold) refuse(named, now time.Time, err error) hold {
	if !now.Before(h.until) {
		h.refusals++
	}
	until := now.Add(waiting(h.refusals))
	for _, t := range []time.Time{named, h.until} {
		if t.After(until) {
			until = t
		}
	}
	h.waitError = waitError{why: refused, until: until, err: err}
	return h
}

// suspend returns the hold after GitHub has said that the installation is suspended.
// If the hold is in force, the call was made at the same time as the one that led to
// it, and that one says whether the installation is still suspended.
func (h hold) suspend(now time.Time, err error) hold {
	again := h.why == suspended && (h.again || !now.Before(h.until))
	h.waitError = waitError{why: suspended, until: now.Add(suspendedWait), err: err, again: again}
	return h
}

// reservedUntil gives the time until which a look makes no call because of a limit,
// or a time that is not after now if it may. Nothing is held back if GitHub does not
// say how many calls there are in all, for which Total is 0.
func reservedUntil(l githubapp.Limit, now time.Time) time.Time {
	if l.Remaining*reservePart >= l.Total {
		return now
	}
	return l.Reset
}

// allowances is what this copy of PullCue knows of the calls that each installation
// may make. It is in memory only: another copy, or this one after a start, learns the
// same from GitHub's next answer. It is safe for concurrent use.
type allowances struct {
	mu sync.Mutex
	// limits holds GitHub's latest answer for each installation and each kind of
	// limit. The number of calls left can rise as well as fall from one answer to
	// the next, so no earlier one counts.
	limits map[limitKey]githubapp.Limit
	holds  map[int64]hold
}

type limitKey struct {
	installation int64
	resource     string
}

func newAllowances() *allowances {
	return &allowances{limits: map[limitKey]githubapp.Limit{}, holds: map[int64]hold{}}
}

func (a *allowances) observe(l githubapp.Limit) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.limits[limitKey{l.Installation, l.Resource}] = l
}

// check returns a *waitError if no look at the installation's repositories may call
// GitHub at present, for the reason that holds the longest.
func (a *allowances) check(installation int64, now time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := waitError{until: now}
	if h := a.holds[installation]; h.until.After(now) {
		w = h.waitError
	}
	for key, l := range a.limits {
		if key.installation != installation {
			continue
		}
		if until := reservedUntil(l, now); until.After(w.until) {
			w = waitError{why: reserved, until: until}
		}
	}
	if !w.until.After(now) {
		return nil
	}
	return &w
}

// note takes in what came of a call to GitHub, and returns its error. For a rate
// limit or a suspension that is a *waitError, and check then gives one too.
func (a *allowances) note(installation int64, err error, now time.Time) error {
	until, limited := githubapp.RateLimitedUntil(err)
	isSuspended := errors.Is(err, githubapp.ErrInstallationSuspended)
	if !limited && !isSuspended {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	h := a.holds[installation]
	if isSuspended {
		h = h.suspend(now, err)
	} else {
		h = h.refuse(until, now, err)
	}
	a.holds[installation] = h
	return &h.waitError
}

// passed notes that a stretch of calls has gone through with no refusal, so that the
// next refusal is the first again.
func (a *allowances) passed(installation int64, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if h, ok := a.holds[installation]; ok && !now.Before(h.until) {
		delete(a.holds, installation)
	}
}
