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
func (r *Runner) Handle(ctx context.Context, e githubapp.Event, happened time.Time) error {
	switch e := e.(type) {
	case githubapp.PullRequestEvent:
		s := pullRequest(e.InstallationID, e.Repository, e.Number, happened)
		if e.RequestedTeam != nil {
			s.team = records.TeamID(e.RequestedTeam.ID)
		}
		return r.changed(ctx, s)
	case githubapp.PullRequestReviewEvent:
		return r.changed(ctx, pullRequest(e.InstallationID, e.Repository, e.Number, happened))
	case githubapp.CheckRunEvent:
		return r.checkFinished(ctx, router.CheckRun(e), e.Repository, happened)
	case githubapp.StatusEvent:
		return r.checkFinished(ctx, router.Status(e), e.Repository, happened)
	case githubapp.WorkflowRunEvent:
		return r.runFinished(ctx, e, happened)
	case githubapp.InstallationEvent:
		if e.Action == "deleted" {
			return r.installationRemoved(ctx, records.InstallationID(e.InstallationID))
		}
	case githubapp.InstallationRepositoriesEvent:
		if e.Action == "removed" {
			return r.repositoriesRemoved(ctx, records.InstallationID(e.InstallationID), e.RemovedRepositoryIDs)
		}
	}
	return nil
}

// pullRequest is the subject of a webhook that names a pull request.
func pullRequest(inst int64, repo githubapp.RepoRef, number int, happened time.Time) subject {
	return subject{ref: records.PRRef{Installation: records.InstallationID(inst), Repository: records.RepositoryID(repo.ID), Number: number},
		owner: repo.Owner, name: repo.Name, happened: happened}
}

// changed makes the pass of a webhook that names a pull request. One that names
// no installation or no pull request leads to nothing.
func (r *Runner) changed(ctx context.Context, s subject) error {
	if s.ref.Installation <= 0 || s.ref.Repository <= 0 || s.ref.Number <= 0 {
		return nil
	}
	return r.over(ctx, s)
}

// checkFinished makes a pass for each pull request whose head is the commit of a
// check that finished. If there is none and the check failed, the failure is kept
// until a pass has the commit. The commit is looked for once more then: that pass
// may have looked for the failure before it was kept.
func (r *Runner) checkFinished(ctx context.Context, c router.FinishedCheck, repo githubapp.RepoRef, happened time.Time) error {
	if !c.Finished || c.Installation <= 0 || c.Repository <= 0 || c.SHA == "" {
		return nil
	}
	refs, err := r.Records.PRsWithHead(ctx, c.Installation, c.Repository, c.SHA)
	if err != nil {
		return err
	}
	if len(refs) == 0 && router.CheckFate(c, nil, router.Author{}) == router.Kept {
		if err := r.Records.Keep(ctx, router.KeepCheck(c, happened), r.Now().Add(router.UnmatchedLife)); err != nil {
			return err
		}
		if refs, err = r.Records.PRsWithHead(ctx, c.Installation, c.Repository, c.SHA); err != nil {
			return err
		}
	}
	// One that fails does not hold up the others.
	var errs []error
	for _, ref := range refs {
		if err := r.over(ctx, subject{ref: ref, owner: repo.Owner, name: repo.Name, happened: happened, check: &c}); err != nil {
			errs = append(errs, fmt.Errorf("pull request #%d: %w", ref.Number, err))
		}
	}
	return errors.Join(errs...)
}

// runFinished makes a pass for the pull request whose merge commit a failed
// workflow run ran on. If there is none, the failure is kept as checkFinished
// does, unless the commit is the head of a pull request.
func (r *Runner) runFinished(ctx context.Context, e githubapp.WorkflowRunEvent, happened time.Time) error {
	inst, repo, run := records.InstallationID(e.InstallationID), records.RepositoryID(e.Repository.ID), router.RunOf(e)
	if !router.RunFailed(e) || inst <= 0 || repo <= 0 || run.ID <= 0 || run.Commit == "" {
		return nil
	}
	ref, found, err := r.Records.MergedPR(ctx, inst, repo, run.Commit)
	if err != nil {
		return err
	}
	if !found {
		heads, err := r.Records.PRsWithHead(ctx, inst, repo, run.Commit)
		if err != nil || router.RunFate(run, nil, len(heads) > 0) != router.Kept {
			return err
		}
		if err := r.Records.Keep(ctx, router.KeepRun(inst, repo, run, happened), r.Now().Add(router.UnmatchedLife)); err != nil {
			return err
		}
		if ref, found, err = r.Records.MergedPR(ctx, inst, repo, run.Commit); err != nil || !found {
			return err
		}
	}
	return r.over(ctx, subject{ref: ref, owner: e.Repository.Owner, name: e.Repository.Name, happened: happened, run: &run})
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

// repositoriesRemoved deletes everything stored about the pull requests of
// repositories taken out of an installation.
func (r *Runner) repositoriesRemoved(ctx context.Context, inst records.InstallationID, ids []int64) error {
	if inst <= 0 {
		return nil
	}
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if err := r.Records.DeleteRepository(ctx, inst, records.RepositoryID(id)); err != nil {
			return err
		}
		r.Log.Info("repository removed, so its pull requests are forgotten", "installation", int64(inst), "repository", id)
	}
	return nil
}
