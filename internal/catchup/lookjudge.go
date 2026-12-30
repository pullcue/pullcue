// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package catchup

import (
	"cmp"
	"errors"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

const (
	// listMargin is how long before a look listed the pull requests its mark stays.
	// GitHub shows a new update time some seconds after the change, so one that the
	// list lacks was updated after the mark.
	listMargin = 5 * time.Minute
	// listPage is how many pull requests GitHub gives in one answer.
	listPage = 100
	// failsForPR is at how many looks the work of a pull request fails before the
	// look goes on without it.
	failsForPR = 5
	// failsForLook is how many looks at a repository fail one after another before
	// it is given up. With the waits between them that takes about a day.
	failsForLook = 100
)

// repoKey names a repository as an installation sees it.
type repoKey struct {
	installation records.InstallationID
	repository   records.RepositoryID
}

func keyOf(l records.Look) repoKey { return repoKey{l.Installation, l.Repository} }

// inTurn puts the repositories in the order in which this copy looks at them. Those
// that it has not looked at come first, by how long they have waited, and then the one
// that it began to look at the longest ago. So one that always fails, or that uses up
// GitHub's allowance each time, comes after every other. looked is when this copy last
// began a look at each.
func inTurn(looks []records.Look, looked map[repoKey]time.Time) []records.Look {
	out := slices.Clone(looks)
	slices.SortStableFunc(out, func(a, b records.Look) int {
		return cmp.Or(looked[keyOf(a)].Compare(looked[keyOf(b)]), a.WaitingSince.Compare(b.WaitingSince))
	})
	return out
}

// outlived says whether a record has waited for so long since its last addition that
// the look is given up.
func outlived(l records.Look, now time.Time) bool { return now.Sub(l.AddedAt) > records.LookLife }

// toRead picks from GitHub's list the pull requests that a look reads, the one that
// was updated first at the front. It leaves out those that kept failing, and those
// that closed more than records.LookBack before the first missed webhook and are
// still closed. A comment has updated those, and nothing that anyone is told of can
// have changed. The first missed webhook counts for that and not the mark, which is
// later when a look goes on.
func toRead(list []githubapp.UpdatedPullRequest, l records.Look) []githubapp.UpdatedPullRequest {
	oldest := l.FirstMissed.Add(-records.LookBack)
	var out []githubapp.UpdatedPullRequest
	for _, pr := range list {
		closedBefore := pr.State != githubapp.PROpen && pr.ClosedAt.Before(oldest)
		if !closedBefore && !slices.Contains(l.LeftOut, pr.Number) {
			out = append(out, pr)
		}
	}
	slices.SortStableFunc(out, func(a, b githubapp.UpdatedPullRequest) int { return a.UpdatedAt.Compare(b.UpdatedAt) })
	return out
}

// markAfter gives the mark of a look that is done with every pull request up to and
// including last, from a list that was asked for at listed.
func markAfter(last githubapp.UpdatedPullRequest, listed time.Time) time.Time {
	if latest := listed.Add(-listMargin); last.UpdatedAt.After(latest) {
		return latest
	}
	return last.UpdatedAt
}

// moved says whether a pull request can be missing from a list because it was updated
// while the list was read. It then moves to the front, and is on no page if it was to
// be on a later one than the first. One page is one answer, so a list that does not
// fill it has them all.
func moved(list []githubapp.UpdatedPullRequest) bool { return len(list) >= listPage }

// blames says whether a failure counts against a pull request, which it does only if
// the work of another one succeeded in the same look. If all fail, the cause is
// elsewhere, and sound ones would be left out. read has those whose work succeeded.
func blames(pr int, read map[int]bool) bool {
	for other := range read {
		if other != pr {
			return true
		}
	}
	return false
}

// lastTry says whether the look is to go on without a pull request, now that its work
// has failed once more.
func lastTry(l records.Look, pr int) bool { return l.FailedPR == pr && l.PRFails+1 >= failsForPR }

// meaning is what an error from a look's work means for the look.
type meaning int

const (
	// done means that there is no error.
	done meaning = iota
	// unread means that the look had ended before the work began.
	unread
	// waits means that GitHub allows no more calls until later.
	waits
	// failed means that the work itself failed.
	failed
	// gone means that the GitHub App is not installed there any more.
	gone
)

// errUnread is in place of the error of work that was not begun.
var errUnread = errors.New("the look ended before this pull request's turn")

func meaningOf(err error) meaning {
	if _, wait := errors.AsType[*waitError](err); wait {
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

// waitOf returns the error of the wait that ends last, or nil if none of the
// errors means that the look waits.
func waitOf(errs []error) *waitError {
	var last *waitError
	for _, err := range errs {
		if w, ok := errors.AsType[*waitError](err); ok && (last == nil || w.until.After(last.until)) {
			last = w
		}
	}
	return last
}

// deciding gives the place of the error that decides how a look goes on after some
// pull requests, or -1 if all of them are done. Of several that mean the same it is
// the first. A failure comes before a wait, because it is to be counted and the wait
// is kept in memory in any case.
func deciding(errs []error) int {
	at, most := -1, done
	for i, err := range errs {
		if m := meaningOf(err); m > most {
			at, most = i, m
		}
	}
	return at
}

// doneFirst counts the pull requests that are done before the first that is not. The
// mark can move past those and no further.
func doneFirst(errs []error) int {
	if i := slices.IndexFunc(errs, func(err error) bool { return err != nil }); i >= 0 {
		return i
	}
	return len(errs)
}
