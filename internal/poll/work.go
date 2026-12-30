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
	// AtOnce is how many pull requests are worked on at a time.
	AtOnce = 4
	// writeLimit bounds a write that Unstopped does not let a stop cut short. A round or
	// a look that is stopped makes two at most, so it ends within the 30 seconds that a
	// stop allows the requests in hand.
	writeLimit = 10 * time.Second
)

// Meaning is what an error from the work of a round or a look means for it.
type Meaning int

const (
	// Done means that there is no error.
	Done Meaning = iota
	// Unread means that the round or the look had ended before the work began.
	Unread
	// Waits means that GitHub allows no more calls until later.
	Waits
	// Failed means that the work itself failed.
	Failed
	// Gone means that the GitHub App is not installed there any more.
	Gone
)

// ErrUnread is in place of the error of work that was not begun.
var ErrUnread = errors.New("the work ended before this pull request's turn")

// MeaningOf gives the meaning of an error.
func MeaningOf(err error) Meaning {
	if _, wait := errors.AsType[*WaitError](err); wait {
		return Waits
	}
	switch {
	case err == nil:
		return Done
	case errors.Is(err, ErrUnread):
		return Unread
	case errors.Is(err, githubapp.ErrInstallationGone):
		return Gone
	}
	return Failed
}

// WaitOf returns the error of the wait that ends last, or nil if none of the errors
// means that the installation waits.
func WaitOf(errs []error) *WaitError {
	var last *WaitError
	for _, err := range errs {
		if w, ok := errors.AsType[*WaitError](err); ok && (last == nil || w.Until.After(last.Until)) {
			last = w
		}
	}
	return last
}

// Deciding gives the place of the error that decides how a round or a look goes on
// after some pull requests, or -1 if all of them are done. Of several that mean the
// same it is the first. A failure comes before a wait, because it is to be counted and
// the wait is kept in memory in any case.
func Deciding(errs []error) int {
	at, most := -1, Done
	for i, err := range errs {
		if m := MeaningOf(err); m > most {
			at, most = i, m
		}
	}
	return at
}

// Each does the work of n pull requests, AtOnce at a time and in order, and returns
// what came of each. A failure does not hold up the others. If GitHub allows no more
// calls, or the GitHub App is not installed any more, or ctx is done, no more are begun.
func Each(ctx context.Context, n int, work func(i int) error) []error {
	errs := make([]error, n)
	var next atomic.Int64
	var ended atomic.Bool
	var working sync.WaitGroup
	for range AtOnce {
		working.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				if ctx.Err() != nil || ended.Load() {
					errs[i] = ErrUnread
					continue
				}
				errs[i] = work(i)
				if m := MeaningOf(errs[i]); m == Waits || m == Gone {
					ended.Store(true)
				}
			}
		})
	}
	working.Wait()
	return errs
}

// Guard does the work of one pull request, within the time that a webhook has. A panic
// becomes an error, as it does for a webhook: the same work is done again at each
// start, so PullCue would stop each time. attrs name the pull request in the log.
func Guard(ctx context.Context, log *slog.Logger, attrs []any, work func(context.Context) error) (err error) {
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

// Unstopped gives a context for a write that a stop does not cut short.
func Unstopped(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), writeLimit)
}
