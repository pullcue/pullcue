// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package catchup

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// at is a time some minutes after the first webhook that most tests' repositories
// missed.
func at(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }

func updated(number, minutes int) githubapp.UpdatedPullRequest {
	return githubapp.UpdatedPullRequest{Number: number, UpdatedAt: at(minutes), State: githubapp.PROpen}
}

func closedAt(pr githubapp.UpdatedPullRequest, state githubapp.PRState, t time.Time) githubapp.UpdatedPullRequest {
	pr.State, pr.ClosedAt = state, t
	return pr
}

func TestToRead(t *testing.T) {
	hour := at(-60)
	list := []githubapp.UpdatedPullRequest{
		updated(1, 30),
		closedAt(updated(2, 25), githubapp.PRMerged, hour.Add(-time.Second)),
		closedAt(updated(3, 20), githubapp.PRClosed, hour.Add(-time.Second)),
		closedAt(updated(4, 15), githubapp.PRMerged, hour),
		closedAt(updated(5, 10), githubapp.PRClosed, at(-20)),
		updated(6, 5),
		updated(7, 0),
		updated(8, -50),
	}
	for _, tt := range []struct {
		name string
		look records.Look
		want []int
	}{
		{"from the start", records.Look{FirstMissed: at(0), Mark: hour}, []int{8, 7, 6, 5, 4, 1}},
		// Those that closed after the hour before the time are read, also if that was
		// before the mark.
		{"from a later mark", records.Look{FirstMissed: at(0), Mark: at(0)}, []int{8, 7, 6, 5, 4, 1}},
		{"without those left out", records.Look{FirstMissed: at(0), LeftOut: []int{7, 1}}, []int{8, 6, 5, 4}},
		{"after a later webhook", records.Look{FirstMissed: at(45)}, []int{8, 7, 6, 1}},
	} {
		var got []int
		for _, pr := range toRead(list, tt.look) {
			got = append(got, pr.Number)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
	// The mark relies on the order, so it is not left to GitHub.
	if got := toRead([]githubapp.UpdatedPullRequest{updated(1, 5), updated(2, 9), updated(3, 7)}, records.Look{}); got[0].Number != 1 || got[1].Number != 3 || got[2].Number != 2 {
		t.Errorf("a list out of order gives %+v", got)
	}
}

func TestMarkAfter(t *testing.T) {
	listed := at(30)
	for _, tt := range []struct{ updated, want time.Time }{
		{at(10), at(10)},
		{at(25), at(25)},
		{at(25).Add(time.Second), at(25)},
		{at(40), at(25)},
	} {
		if got := markAfter(githubapp.UpdatedPullRequest{UpdatedAt: tt.updated}, listed); !got.Equal(tt.want) {
			t.Errorf("after one updated at %v the mark is %v, want %v", tt.updated, got, tt.want)
		}
	}
}

func TestWaiting(t *testing.T) {
	for n, minutes := range []int{1, 1, 2, 4, 8, 15, 15, 15} {
		if got := waiting(n); got != time.Duration(minutes)*time.Minute {
			t.Errorf("waiting(%d) = %v, want %d minutes", n, got, minutes)
		}
	}
	if got := waiting(1000); got != 15*time.Minute {
		t.Errorf("waiting(1000) = %v", got)
	}
}

func TestLastTry(t *testing.T) {
	for _, tt := range []struct {
		failed, fails, pr int
		want              bool
	}{{0, 0, 5, false}, {5, 3, 5, false}, {5, 4, 5, true}, {5, 9, 5, true}, {6, 4, 5, false}} {
		if got := lastTry(records.Look{FailedPR: tt.failed, PRFails: tt.fails}, tt.pr); got != tt.want {
			t.Errorf("after %d failures of %d, the next of %d: %v", tt.fails, tt.failed, tt.pr, got)
		}
	}
}

func TestBlames(t *testing.T) {
	for _, tt := range []struct {
		name string
		read map[int]bool
		want bool
	}{
		{"none was read", nil, false},
		{"it was read before in the same look", map[int]bool{5: true}, false},
		{"another was read", map[int]bool{6: true}, true},
		{"both were read before", map[int]bool{5: true, 6: true}, true},
	} {
		if got := blames(5, tt.read); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestWaitOf(t *testing.T) {
	early, late := &waitError{until: at(1)}, &waitError{until: at(2)}
	for _, tt := range []struct {
		name string
		errs []error
		want *waitError
	}{
		{"no wait", []error{nil, errUnread, errors.New("bad")}, nil},
		{"the last to end", []error{nil, early, fmt.Errorf("x: %w", late), early}, late},
	} {
		if got := waitOf(tt.errs); got != tt.want {
			t.Errorf("%s: %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

func TestOutlived(t *testing.T) {
	l := records.Look{WaitingSince: at(-100 * 24 * 60), AddedAt: at(0)}
	if outlived(l, at(4*24*60)) {
		t.Error("given up after 4 days")
	}
	if !outlived(l, at(4*24*60).Add(time.Second)) {
		t.Error("not given up after more than 4 days")
	}
}

func TestInTurn(t *testing.T) {
	look := func(repo records.RepositoryID, since int) records.Look {
		return records.Look{Installation: 7, Repository: repo, WaitingSince: at(since)}
	}
	looks := []records.Look{look(1, 5), look(2, 0), look(3, 9), look(4, 2), look(5, 2)}
	order := func(looked map[repoKey]time.Time) (got []records.RepositoryID) {
		for _, l := range inTurn(looks, looked) {
			got = append(got, l.Repository)
		}
		return got
	}
	if got := order(nil); !slices.Equal(got, []records.RepositoryID{2, 4, 5, 1, 3}) {
		t.Errorf("at first %v, want those first that have waited the longest", got)
	}
	// The one that has waited the longest was looked at last, so it goes to the end.
	looked := map[repoKey]time.Time{{7, 2}: at(20), {7, 4}: at(10), {8, 3}: at(30)}
	if got := order(looked); !slices.Equal(got, []records.RepositoryID{5, 1, 3, 4, 2}) {
		t.Errorf("later %v, want those last that were looked at last", got)
	}
}

func TestMeaningOf(t *testing.T) {
	limited := &githubapp.Error{Status: 403, RateLimited: true, LimitedUntil: at(5)}
	a := newAllowances()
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

func TestDeciding(t *testing.T) {
	var (
		bad  = errors.New("bad")
		wait = &waitError{}
		no   = fmt.Errorf("x: %w", githubapp.ErrInstallationGone)
	)
	for _, tt := range []struct {
		name            string
		errs            []error
		deciding, first int
	}{
		{"all done", []error{nil, nil}, -1, 2},
		{"the first failure", []error{nil, bad, nil, bad}, 1, 1},
		{"a wait", []error{nil, nil, wait, errUnread}, 2, 2},
		{"a failure after a wait", []error{nil, wait, bad, errUnread}, 2, 1},
		{"a wait after one not begun", []error{errUnread, wait}, 1, 0},
		{"none begun", []error{errUnread, errUnread}, 0, 0},
		{"uninstalled", []error{bad, wait, no, bad}, 2, 0},
	} {
		if got := deciding(tt.errs); got != tt.deciding {
			t.Errorf("%s: decided by %d, want %d", tt.name, got, tt.deciding)
		}
		if got := doneFirst(tt.errs); got != tt.first {
			t.Errorf("%s: %d are done first, want %d", tt.name, got, tt.first)
		}
	}
}
