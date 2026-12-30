// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
)

// Handle handles a webhook about a pull request, a commit or a repository.
// happened is when it took place, as router.Happened gives it. Any other webhook
// is nothing to it. An error means that something failed which trying again could
// fix.
func (r *Runner) Handle(ctx context.Context, d githubapp.Delivery, happened time.Time) error {
	switch e := d.Event.(type) {
	case githubapp.PullRequestEvent:
		s := pullRequest(e.InstallationID, e.Repository, e.Number, happened, d.GUID)
		if e.RequestedTeam != nil {
			s.team = records.TeamID(e.RequestedTeam.ID)
		}
		return r.changed(ctx, s)
	case githubapp.PullRequestReviewEvent:
		return r.changed(ctx, pullRequest(e.InstallationID, e.Repository, e.Number, happened, d.GUID))
	case githubapp.CheckRunEvent:
		return r.checkFinished(ctx, router.CheckRun(e), e.Repository, happened, d.GUID)
	case githubapp.StatusEvent:
		return r.checkFinished(ctx, router.Status(e), e.Repository, happened, d.GUID)
	case githubapp.WorkflowRunEvent:
		return r.runFinished(ctx, e, happened, d.GUID)
	case githubapp.InstallationEvent:
		if e.Action == "deleted" {
			return r.installationRemoved(ctx, records.InstallationID(e.InstallationID))
		}
	case githubapp.InstallationRepositoriesEvent:
		if e.Action == "removed" {
			return r.repositoriesRemoved(ctx, records.InstallationID(e.InstallationID), e.RemovedRepositoryIDs, happened)
		}
	}
	return nil
}

// pullRequest is the subject of a webhook that names a pull request.
func pullRequest(inst int64, repo githubapp.RepoRef, number int, happened time.Time, githubDelivery string) subject {
	return subject{ref: records.PRRef{Installation: records.InstallationID(inst), Repository: records.RepositoryID(repo.ID), Number: number},
		owner: repo.Owner, name: repo.Name, happened: happened, githubDelivery: githubDelivery}
}

// changed makes the pass of a webhook that names a pull request. One that names
// no installation or no pull request leads to nothing.
func (r *Runner) changed(ctx context.Context, s subject) error {
	if s.ref.Installation <= 0 || s.ref.Repository <= 0 || s.ref.Number <= 0 {
		return nil
	}
	return r.over(ctx, s)
}

// checkFinished makes a pass for each pull request whose head is or was the commit
// of a check that finished.
//
// A failure is kept first, whichever pull requests there are. The webhook of the
// push or the pull request that makes the commit a head can be still to come, or be
// in the hands of another pass. That pass looks for failures once it has saved its
// record, so it finds this one, unless it saved before the failure was kept. Then
// the record is there for the pass that this webhook makes.
func (r *Runner) checkFinished(ctx context.Context, c router.FinishedCheck, repo githubapp.RepoRef, happened time.Time, githubDelivery string) error {
	if !c.Finished || c.Installation <= 0 || c.Repository <= 0 || c.SHA == "" {
		return nil
	}
	if c.Failed {
		if err := r.Records.Keep(ctx, router.KeepCheck(c, happened), r.Now().Add(router.UnmatchedLife)); err != nil {
			return err
		}
	}
	refs, err := r.Records.PRsWithHead(ctx, c.Installation, c.Repository, c.SHA)
	if err != nil {
		return err
	}
	// One that fails does not hold up the others.
	var errs []error
	for _, ref := range refs {
		if err := r.over(ctx, subject{ref: ref, owner: repo.Owner, name: repo.Name, happened: happened, githubDelivery: githubDelivery, check: &c}); err != nil {
			errs = append(errs, fmt.Errorf("pull request #%d: %w", ref.Number, err))
		}
	}
	return errors.Join(errs...)
}

// runFinished makes a pass for the pull request whose merge commit a failed
// workflow run ran on. The failure is kept first, as checkFinished does.
func (r *Runner) runFinished(ctx context.Context, e githubapp.WorkflowRunEvent, happened time.Time, githubDelivery string) error {
	inst, repo, run := records.InstallationID(e.InstallationID), records.RepositoryID(e.Repository.ID), router.RunOf(e)
	if !router.RunFailed(e) || inst <= 0 || repo <= 0 || run.ID <= 0 || run.Commit == "" {
		return nil
	}
	if err := r.Records.Keep(ctx, router.KeepRun(inst, repo, run, happened), r.Now().Add(router.UnmatchedLife)); err != nil {
		return err
	}
	ref, found, err := r.Records.MergedPR(ctx, inst, repo, run.Commit)
	if err != nil || !found {
		return err
	}
	return r.over(ctx, subject{ref: ref, owner: e.Repository.Owner, name: e.Repository.Name, happened: happened, githubDelivery: githubDelivery, run: &run})
}

// installationRemoved deletes everything stored about the pull requests of an
// installation that has been deleted.
func (r *Runner) installationRemoved(ctx context.Context, inst records.InstallationID) error {
	if inst <= 0 {
		return nil
	}
	if err := r.Records.DeleteInstallation(ctx, inst); err != nil {
		return err
	}
	r.Log.Info("installation removed, so its pull requests are forgotten", "installation", int64(inst))
	return nil
}

const (
	// liveRemoval is how long after a removal its webhook counts as one that was not
	// missed. What is stored is then deleted without asking GitHub, which could name the
	// installation for a moment longer, and no other webhook would delete it later.
	liveRemoval = time.Minute
	// catchingUp is how long after a pass over GitHub's log recorded a repository to look
	// at a removal does not count as live. Two copies of PullCue that start at once both
	// ask for its webhook. When the second one arrives, the record that says when it was
	// first sent has gone with the first, and it seems to have taken place on arrival.
	catchingUp = 10 * time.Minute
)

// repositoriesRemoved deletes everything stored about the pull requests of
// repositories taken out of an installation at the time happened. One that was given back
// since is left alone.
func (r *Runner) repositoriesRemoved(ctx context.Context, inst records.InstallationID, ids []int64, happened time.Time) error {
	if inst <= 0 {
		return nil
	}
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		back, err := r.givenBack(ctx, inst, id, happened)
		if err != nil {
			return err
		}
		if back {
			r.Log.Info("repository removed and given back since, so its pull requests are kept", "installation", int64(inst), "repository_id", id)
			continue
		}
		if err := r.Records.DeleteRepository(ctx, inst, records.RepositoryID(id)); err != nil {
			return err
		}
		r.Log.Info("repository removed, so its pull requests are forgotten", "installation", int64(inst), "repository_id", id)
	}
	return nil
}

// givenBack reports whether an installation covers a repository at present, although a
// webhook says that it was taken out at the time happened. GitHub is asked only if
// catch-up can have asked for the webhook again, and the repository missed webhooks not
// long ago. The webhook then arrives after the look at the repository has begun or ended,
// and what the look needs, or has recorded as told, must not be deleted.
//
// Reading the repository would not do, because an installation can read every public
// repository.
func (r *Runner) givenBack(ctx context.Context, inst records.InstallationID, id int64, happened time.Time) (bool, error) {
	added, missed, err := r.Records.LookAddedAt(ctx, inst, records.RepositoryID(id))
	if err != nil || !missed {
		return false, err
	}
	if now := r.Now(); now.Sub(happened) <= liveRemoval && now.Sub(added) > catchingUp {
		return false, nil
	}
	covers, ok, err := r.GitHub.RepositoryInstallationByID(ctx, id)
	if err != nil {
		return false, fmt.Errorf("reading which installation covers the repository %d: %w", id, err)
	}
	return ok && covers.ID == int64(inst), nil
}
