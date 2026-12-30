// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package poll

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
)

const (
	// reservePart is how much of an installation's calls rounds and looks leave to
	// webhooks, which use the same allowance: a fifth.
	reservePart = 5
	// firstWait is how long an installation's rounds and looks wait after GitHub
	// refuses a call for a rate limit. The wait doubles each time that this happens
	// again, up to longestWait.
	firstWait   = time.Minute
	longestWait = 15 * time.Minute
	// suspendedWait is how long they wait each time that GitHub says the installation
	// is suspended.
	suspendedWait = 15 * time.Minute
)

// Waiting gives the wait after something has gone wrong for the nth time in a row.
func Waiting(n int) time.Duration {
	d := firstWait
	for ; n > 1 && d < longestWait; n-- {
		d *= 2
	}
	return min(d, longestWait)
}

// Reason is why the rounds and looks of an installation wait.
type Reason int

const (
	// Reserved means that so few calls are left that they are kept for webhooks.
	Reserved Reason = iota
	// Refused means that GitHub refused a call for a rate limit.
	Refused
	// Suspended means that GitHub says the installation is suspended.
	Suspended
)

// WaitError says that no round and no look of an installation may call GitHub before a
// time. It is no failure of the round or the look.
type WaitError struct {
	Why   Reason
	Until time.Time
	// Err is GitHub's refusal, or nil if the reserve is the reason.
	Err error
	// Again means that the installation is still suspended after such a wait.
	Again bool
}

func (e *WaitError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("GitHub's allowance is kept for webhooks until %v", e.Until)
	}
	return e.Err.Error()
}

// hold is what GitHub's refusals mean for the rounds and looks of an installation.
type hold struct {
	WaitError
	// refusals counts the rate limits that were met one after another.
	refusals int
}

// refuse returns the hold after GitHub has refused a call for a rate limit that it
// says holds until named. A refusal while the hold is in force is one of a call made
// at the same time as the one that led to it, and is not counted again.
func (h hold) refuse(named, now time.Time, err error) hold {
	if !now.Before(h.Until) {
		h.refusals++
	}
	until := now.Add(Waiting(h.refusals))
	for _, t := range []time.Time{named, h.Until} {
		if t.After(until) {
			until = t
		}
	}
	h.WaitError = WaitError{Why: Refused, Until: until, Err: err}
	return h
}

// suspend returns the hold after GitHub has said that the installation is suspended.
// If the hold is in force, the call was made at the same time as the one that led to
// it, and that one says whether the installation is still suspended.
func (h hold) suspend(now time.Time, err error) hold {
	again := h.Why == Suspended && (h.Again || !now.Before(h.Until))
	h.WaitError = WaitError{Why: Suspended, Until: now.Add(suspendedWait), Err: err, Again: again}
	return h
}

// reservedUntil gives the time until which no call is made because of a limit, or a
// time that is not after now if one may be. Nothing is held back if GitHub does not
// say how many calls there are in all, for which Total is 0.
func reservedUntil(l githubapp.Limit, now time.Time) time.Time {
	if l.Remaining*reservePart >= l.Total {
		return now
	}
	return l.Reset
}

// Allowances is what this copy of PullCue knows of the calls that each installation
// may make. It is in memory only: another copy, or this one after a start, learns the
// same from GitHub's next answer. It is safe for concurrent use.
type Allowances struct {
	mu sync.Mutex
	// limits holds GitHub's latest answer for each installation and each kind of
	// limit. The number of calls left can rise as well as fall from one answer to
	// the next, so no earlier one counts.
	limits map[limitKey]githubapp.Limit
	holds  map[int64]hold
	// noRuns has each installation whose workflow runs the GitHub App may not read, once
	// the log says so.
	noRuns map[int64]bool
}

type limitKey struct {
	installation int64
	resource     string
}

// NewAllowances returns an Allowances that knows nothing yet, so that nothing waits.
func NewAllowances() *Allowances {
	return &Allowances{limits: map[limitKey]githubapp.Limit{}, holds: map[int64]hold{}, noRuns: map[int64]bool{}}
}

// Observe takes in how many calls GitHub says an installation has left. It is to be
// called after each answer to a call as the installation, whatever led to the call.
func (a *Allowances) Observe(l githubapp.Limit) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.limits[limitKey{l.Installation, l.Resource}] = l
}

// Held says why no round and no look of an installation may call GitHub at present,
// for the reason that holds the longest. It returns nil if they may.
func (a *Allowances) Held(installation int64, now time.Time) *WaitError {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := WaitError{Until: now}
	if h := a.holds[installation]; h.Until.After(now) {
		w = h.WaitError
	}
	for key, l := range a.limits {
		if key.installation != installation {
			continue
		}
		if until := reservedUntil(l, now); until.After(w.Until) {
			w = WaitError{Why: Reserved, Until: until}
		}
	}
	if !w.Until.After(now) {
		return nil
	}
	return &w
}

// Ask makes a call to GitHub as an installation, unless its rounds and looks have to
// wait. An error that means that they have to is a *WaitError.
func (a *Allowances) Ask(installation int64, now func() time.Time, call func() error) error {
	if w := a.Held(installation, now()); w != nil {
		return w
	}
	return a.note(installation, call(), now())
}

// note takes in what came of a call to GitHub, and returns its error. For a rate
// limit or a suspension that is a *WaitError, and Held then gives one too.
func (a *Allowances) note(installation int64, err error, now time.Time) error {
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
	return &h.WaitError
}

// Passed notes that a stretch of calls has gone through with no refusal, so that the
// next refusal is the first again.
func (a *Allowances) Passed(installation int64, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if h, ok := a.holds[installation]; ok && !now.Before(h.Until) {
		delete(a.holds, installation)
	}
}

// newPermissions is the part of the install guide that says how the GitHub App gets a
// permission that it lacks.
const newPermissions = "https://pullcue.dev/docs/installation/maintenance/#new-permissions-after-an-upgrade"

// ReportNoRuns logs that the GitHub App may not read the workflow runs of an
// installation's account, once for each installation since the start. err is GitHub's
// refusal, and attrs name the account or the repository.
//
// Either the GitHub App's registration lacks the permission, or it has it and an owner
// of the account has yet to approve it. PullCue finds out the second nowhere else:
// GitHub sends no webhook about a run without the permission, and no refusal either.
func (a *Allowances) ReportNoRuns(log *slog.Logger, installation int64, err error, attrs ...any) {
	a.mu.Lock()
	said := a.noRuns[installation]
	a.noRuns[installation] = true
	a.mu.Unlock()
	if !said {
		log.Warn("the GitHub App lacks the Actions permission in an account, so nobody is told of a workflow that fails there after a merge; what to do is at "+newPermissions, append(attrs, "err", err)...)
	}
}
