// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

import (
	"context"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
)

// LookAt makes the pass that a round or a look at a repository makes for a pull
// request. It is the pass of a webhook that names the pull request, but for two things:
// it takes a team that a review names to have been requested, and it does not wait for
// GitHub to name a review's teams.
//
// owner and name are the repository's present name. happened is the time that what
// the pass finds is dated at, which decides whether a notification is late.
//
// mergeSHA is the merge commit if the pull request's record says after the pass
// that it has merged, whether or not this pass found that out, and empty otherwise.
// An error means that something failed which trying again could fix, and wraps
// GitHub's if it is GitHub that failed.
func (r *Runner) LookAt(ctx context.Context, ref records.PRRef, owner, name string, happened time.Time) (mergeSHA string, err error) {
	if err := r.changed(ctx, subject{ref: ref, owner: owner, name: name, happened: happened, fromLook: true}); err != nil {
		return "", err
	}
	// Only a pull request that has merged has one.
	pr, _, err := r.Records.PR(ctx, ref)
	return pr.MergeSHA, err
}

// LookAtChecks makes the pass that a round makes for a pull request of whose head commit
// GitHub gives another number of failed checks than the record has. It is LookAt's, but
// ends before it asks GitHub anything if the author is not told of failed checks there,
// or if the record has another head by then. asked says whether GitHub was asked. The
// error is githubapp.ErrChecksUnknown if GitHub gave the pull request without its checks.
func (r *Runner) LookAtChecks(ctx context.Context, ref records.PRRef, owner, name, head string, happened time.Time) (asked bool, err error) {
	failed := router.FinishedCheck{SHA: head, Finished: true, Failed: true}
	err = r.changed(ctx, subject{ref: ref, owner: owner, name: name, happened: happened, fromLook: true, check: &failed, asked: &asked})
	return asked, err
}
