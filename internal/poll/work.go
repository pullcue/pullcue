// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package poll

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
)

const (
	// atOnce is how many pull requests are worked on at a time.
	atOnce = 4
	// writeLimit bounds a write that unstopped does not let a stop cut short. A round that
	// is stopped makes two at most, so it ends within the 30 seconds that a stop allows
	// the requests in hand.
	writeLimit = 10 * time.Second
)

// meaning is what an error from the work of a round means for it.
type meaning int

const (
	// done means that there is no error.
	done meaning = iota
	// unread means that the round had ended before the work began.
	unread
	// waits means that GitHub allows no more calls until later.
	waits
	// failed means that the work itself failed.
	failed
	// gone means that the GitHub App is not installed there any more.
	gone
)

// errUnread is in place of the error of work that was not begun.
var errUnread = errors.New("the work ended before this pull request's turn")

// meaningOf gives the meaning of an error.
func meaningOf(err error) meaning {
	if _, wait := errors.AsType[*WaitError](err); wait {
		return waits
	}
	switch {
	case err == nil:
		return done
	case errors.Is(err, errUnread):
		return unread
	case errors.Is(err, githubapp.ErrInstallationGone):
		return gone
	}
	return failed
}

// waitOf returns the error of the wait that ends last, or nil if none of the errors
// means that the installation waits.
func waitOf(errs []error) *WaitError {
	var last *WaitError
	for _, err := range errs {
		if w, ok := errors.AsType[*WaitError](err); ok && (last == nil || w.Until.After(last.Until)) {
			last = w
		}
	}
	return last
}

// deciding gives the place of the error that decides how a round goes on after some pull
// requests, or -1 if all of them are done. Of several that mean the
// same it is the first. A failure comes before a wait, because it is to be counted and
// the wait is kept in memory in any case.
func deciding(errs []error) int {
	at, most := -1, done
	for i, err := range errs {
		if m := meaningOf(err); m > most {
			at, most = i, m
		}
	}
	return at
}

// each does the work of n pull requests, atOnce at a time and in order, and returns
// what came of each. A failure does not hold up the others. If GitHub allows no more
// calls, or the GitHub App is not installed any more, or ctx is done, no more are begun.
func each(ctx context.Context, n int, work func(i int) error) []error {
	errs := make([]error, n)
	var next atomic.Int64
	var ended atomic.Bool
	var working sync.WaitGroup
	for range atOnce {
		working.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				if ctx.Err() != nil || ended.Load() {
					errs[i] = errUnread
					continue
				}
				errs[i] = work(i)
				if m := meaningOf(errs[i]); m == waits || m == gone {
					ended.Store(true)
				}
			}
		})
	}
	working.Wait()
	return errs
}

// guard does the work of one pull request, within the time that a webhook has. A panic
// becomes an error, as it does for a webhook: the same work is done again at each
// start, so PullCue would stop each time. attrs name the pull request in the log.
func guard(ctx context.Context, log *slog.Logger, attrs []any, work func(context.Context) error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			log.Error("the pass over a pull request panicked", append(slices.Clip(attrs), "panic", p, "stack", string(debug.Stack()))...)
			err = fmt.Errorf("the pass panicked: %v", p)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, githubapp.HandlerTimeout)
	defer cancel()
	return work(ctx)
}

// unstopped gives a context for a write that a stop does not cut short.
func unstopped(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), writeLimit)
}
