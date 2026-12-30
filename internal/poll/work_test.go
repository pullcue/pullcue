// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package poll

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

func TestMeaningOf(t *testing.T) {
	limited := &githubapp.Error{Status: 403, RateLimited: true, LimitedUntil: at(5)}
	a := NewAllowances()
	for _, tt := range []struct {
		name string
		err  error
		want meaning
	}{
		{"nothing", nil, done},
		{"not begun", errUnread, unread},
		{"a rate limit", a.note(7, limited, at(0)), waits},
		{"a query's rate limit", a.note(7, fmt.Errorf("x: %w", &githubapp.GraphQLError{Errors: []githubapp.GraphQLMessage{{Type: "RATE_LIMITED"}}}), at(0)), waits},
		{"suspended", a.note(7, &githubapp.Error{Status: 403, Message: "This installation has been suspended"}, at(0)), waits},
		{"uninstalled", a.note(7, fmt.Errorf("x: %w", githubapp.ErrInstallationGone), at(0)), gone},
		{"a 403 that names no limit", a.note(7, &githubapp.Error{Status: 403, Message: "Resource not accessible by integration"}, at(0)), failed},
		{"a 404", a.note(7, &githubapp.Error{Status: http.StatusNotFound}, at(0)), failed},
		{"a conflict of a pull request's record", fmt.Errorf("x: %w", records.ErrConflict), failed},
	} {
		if got := meaningOf(tt.err); got != tt.want {
			t.Errorf("%s means %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestWaitOf(t *testing.T) {
	early, late := &WaitError{Until: at(1)}, &WaitError{Until: at(2)}
	for _, tt := range []struct {
		name string
		errs []error
		want *WaitError
	}{
		{"no wait", []error{nil, errUnread, errors.New("bad")}, nil},
		{"the last to end", []error{nil, early, fmt.Errorf("x: %w", late), early}, late},
	} {
		if got := waitOf(tt.errs); got != tt.want {
			t.Errorf("%s: %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

func TestDeciding(t *testing.T) {
	var (
		bad  = errors.New("bad")
		wait = &WaitError{}
		no   = fmt.Errorf("x: %w", githubapp.ErrInstallationGone)
	)
	for _, tt := range []struct {
		name string
		errs []error
		want int
	}{
		{"all done", []error{nil, nil}, -1},
		{"the first failure", []error{nil, bad, nil, bad}, 1},
		{"a wait", []error{nil, nil, wait, errUnread}, 2},
		{"a failure after a wait", []error{nil, wait, bad, errUnread}, 2},
		{"a wait after one not begun", []error{errUnread, wait}, 1},
		{"none begun", []error{errUnread, errUnread}, 0},
		{"uninstalled", []error{bad, wait, no, bad}, 2},
	} {
		if got := deciding(tt.errs); got != tt.want {
			t.Errorf("%s: decided by %d, want %d", tt.name, got, tt.want)
		}
	}
}
