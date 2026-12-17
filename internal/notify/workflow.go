package notify

import (
	"context"
	"fmt"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/subscriptions"
)

// PostMergeWindow is how long after a pull request merges a workflow run on
// its merge commit still counts as part of it. A run is judged by its own
// start time, so a redelivered webhook is judged as the original was.
const PostMergeWindow = 24 * time.Hour

// runFailed reports whether a workflow run's conclusion is a failure. A run
// that was cancelled or skipped has not failed.
func runFailed(conclusion string) bool {
	switch conclusion {
	case "failure", "timed_out", "startup_failure":
		return true
	}
	return false
}

// WorkflowRunFinished handles a workflow_run webhook. If the run completed
// and failed on the merge commit of a pull request, on its base branch and
// within PostMergeWindow of the merge, it tells the pull request's author,
// once per run. It returns an error if anything failed that trying again
// could fix.
func (e *Engine) WorkflowRunFinished(ctx context.Context, run githubapp.WorkflowRunEvent) error {
	if run.Action != "completed" || !runFailed(run.Conclusion) ||
		run.InstallationID <= 0 || run.Repository.ID <= 0 || run.HeadSHA == "" || run.RunID <= 0 {
		return nil
	}
	ref, found, err := e.db.MergedPR(ctx, records.InstallationID(run.InstallationID), records.RepositoryID(run.Repository.ID), run.HeadSHA)
	if err != nil || !found {
		return err
	}
	pr, found, err := e.db.PR(ctx, ref)
	if err != nil || !found {
		return err
	}
	if pr.State != records.PRMerged {
		// The merge pointer is written before the record is saved as
		// merged, so the webhook that merged it has not finished. It will
		// be delivered again, and so will this one.
		return fmt.Errorf("pull request #%d has a merge pointer but its record is not merged yet", ref.Number)
	}
	author, linked, err := e.authorLink(ctx, pr)
	if err != nil || !linked {
		return err
	}
	key := records.WorkflowDM(ref, run.RunID)
	switch {
	case pr.MergeSHA != run.HeadSHA:
		e.logNotification(key, author.Chat.ID, "skipped: not the merge commit")
		return nil
	case run.HeadBranch != pr.BaseBranch:
		e.logNotification(key, author.Chat.ID, "skipped: not the base branch")
		return nil
	case pr.MergedAt.IsZero() || run.StartedAt.IsZero() || run.StartedAt.Sub(pr.MergedAt) > PostMergeWindow:
		e.logNotification(key, author.Chat.ID, "skipped: outside the window")
		return nil
	}
	// The record's labels are the ones the pull request had when it merged.
	// The webhook's name for the repository is newer than the record's.
	sub, found, err := e.subscription(ctx, author.Chat, ref.Repository, webhookName(run.Repository.Owner, run.Repository.Name))
	if err != nil {
		return err
	}
	if !e.wanted(key, author.Chat, sub, found, subscriptions.WorkflowFailed, pr) {
		return nil
	}
	if subscriptions.IgnoresWorkflow(sub.Settings, run.Name) {
		e.logNotification(key, author.Chat.ID, "skipped: workflow ignored")
		return nil
	}
	// The pull request has merged, so its records already expire, or will
	// when the webhook that merged it finishes. The claim is made after that
	// may have happened, so it is given the same expiry.
	s, claimed, err := e.db.Claim(ctx, key, e.now(), mergedExpiry(pr))
	if err != nil {
		return err
	}
	if !claimed {
		e.logNotification(key, author.Chat.ID, "skipped: already sent")
		return nil
	}
	return e.deliver(ctx, Notification{Key: key, To: author.Chat, Message: WorkflowFailedMessage(pr, run)}, s)
}

// mergedExpiry is when the records of a merged pull request may be removed:
// the record's own expiry, or if that is not set yet, the one keepFor will
// give it.
func mergedExpiry(pr records.PullRequest) time.Time {
	if t := pr.Expires(); !t.IsZero() {
		return t
	}
	if !pr.ClosedAt.IsZero() {
		return pr.ClosedAt.Add(Retention)
	}
	return time.Time{}
}

// InstallationRemoved deletes everything stored about the pull requests of an
// installation that has been deleted.
func (e *Engine) InstallationRemoved(ctx context.Context, inst records.InstallationID) error {
	if inst <= 0 {
		return nil
	}
	if err := e.db.DeleteInstallation(ctx, inst); err != nil {
		return err
	}
	e.log.Info("installation removed, so its pull requests are forgotten", "installation", int64(inst))
	return nil
}

// RepositoryRemoved deletes everything stored about the pull requests of
// repositories taken out of an installation.
func (e *Engine) RepositoryRemoved(ctx context.Context, inst records.InstallationID, repos []records.RepositoryID) error {
	if inst <= 0 {
		return nil
	}
	for _, repo := range repos {
		if repo <= 0 {
			continue
		}
		if err := e.db.DeleteRepository(ctx, inst, repo); err != nil {
			return err
		}
		e.log.Info("repository removed, so its pull requests are forgotten", "installation", int64(inst), "repository", int64(repo))
	}
	return nil
}
