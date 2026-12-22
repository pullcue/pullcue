package notify

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
)

// pendingWait is how long a check failure waits for a checks failed DM that
// another webhook has claimed and is still sending, before failing its own
// webhook so that it is tried again.
const pendingWait = 2 * time.Second

// pendingLost is how old a claimed checks failed DM with no message must be
// to count as lost: the process that claimed it stopped before it stored the
// message, so there is nothing to edit.
const pendingLost = time.Minute

// FinishedCheck is a check run or commit status that finished on a commit,
// as a webhook reports it.
type FinishedCheck struct {
	Installation records.InstallationID
	Repository   records.RepositoryID
	// Owner and Name are the repository's, which GitHub's query needs.
	Owner string
	Name  string
	SHA   string
	// Failed is whether the webhook says the check failed.
	Failed bool
	// LateFrom is as in Hint.
	LateFrom time.Time
}

// CheckRun is the finished check of a check_run webhook. Only a completed
// check run that concludes failure, timed_out or startup_failure has failed.
func CheckRun(e githubapp.CheckRunEvent) FinishedCheck {
	failed := false
	if e.Action == "completed" {
		switch e.Conclusion {
		case "failure", "timed_out", "startup_failure":
			failed = true
		}
	}
	return finished(e.InstallationID, e.Repository, e.HeadSHA, failed)
}

// Status is the finished check of a status webhook. A status of failure or
// error has failed.
func Status(e githubapp.StatusEvent) FinishedCheck {
	return finished(e.InstallationID, e.Repository, e.SHA, e.State == "failure" || e.State == "error")
}

func finished(inst int64, repo githubapp.RepoRef, sha string, failed bool) FinishedCheck {
	return FinishedCheck{
		Installation: records.InstallationID(inst),
		Repository:   records.RepositoryID(repo.ID),
		Owner:        repo.Owner,
		Name:         repo.Name,
		SHA:          sha,
		Failed:       failed,
	}
}

// CheckFinished handles a check run or commit status that finished. If it
// failed, it tells the author of each open pull request whose head is the
// commit, in one DM per commit that is edited when more checks fail. It
// returns an error if anything failed that trying again could fix.
func (e *Engine) CheckFinished(ctx context.Context, c FinishedCheck) error {
	if !c.Failed || c.Installation <= 0 || c.Repository <= 0 || c.SHA == "" {
		return nil
	}
	refs, err := e.db.PRsWithHead(ctx, c.Installation, c.Repository, c.SHA)
	if err != nil {
		return err
	}
	var errs []error
	for _, ref := range refs {
		if err := e.checksFailed(ctx, c, ref); err != nil {
			errs = append(errs, fmt.Errorf("pull request #%d: %w", ref.Number, err))
		}
	}
	return errors.Join(errs...)
}

// checksFailed tells the author of one pull request that checks failed on
// its head commit, or edits the DM already sent to list the checks that
// have failed since.
func (e *Engine) checksFailed(ctx context.Context, c FinishedCheck, ref records.PRRef) error {
	pr, found, err := e.db.PR(ctx, ref)
	if err != nil || !found || pr.State != records.PROpen {
		return err
	}
	link, linked, err := e.authorLink(ctx, pr)
	if err != nil || !linked {
		return err
	}
	key := records.ChecksDM(ref, c.SHA)
	// The webhook's name for the repository is newer than the record's,
	// which is the name when the pull request last changed.
	author, err := e.settingsOf(ctx, link, ref.Repository, webhookName(c.Owner, c.Name))
	if err != nil {
		return err
	}
	// The labels are checked once they have been read from GitHub, below.
	if !e.wantedBeforeLabels(key, author, settings.ChecksFailed, pr) {
		return nil
	}

	current, ok, err := e.github.PullRequest(ctx, int64(ref.Installation), c.Owner, c.Name, ref.Number, true)
	if err != nil {
		return err
	}
	switch {
	case !ok || current.RepositoryID != int64(ref.Repository):
		e.logNotification(key, link.Chat.ID, "skipped: pull request not found")
		return nil
	case current.State != githubapp.PROpen:
		e.logNotification(key, link.Chat.ID, "skipped: pull request closed")
		return nil
	case current.HeadSHA != c.SHA:
		e.logNotification(key, link.Chat.ID, "skipped: not the head commit")
		return nil
	}
	pr.Title, pr.URL, pr.Labels = current.Title, current.URL, sortedLabels(current.Labels)
	if !e.wanted(key, author, settings.ChecksFailed, pr) {
		return nil
	}
	filters := author.repo.Filters
	failed := settings.FailedChecks(current.Checks, filters.RequiredChecksOnly, filters.IgnoreChecks)
	if len(failed) == 0 {
		e.logNotification(key, link.Chat.ID, "skipped: no failed check")
		return nil
	}

	s, claimed, err := e.claim(ctx, key)
	if err != nil {
		return err
	}
	if claimed {
		_, err := e.deliver(ctx, Notification{Key: key, To: link.Chat, Message: ChecksFailedMessage(pr, failed), Checks: checkNames(failed),
			LateFrom: c.LateFrom, Person: link.GitHubUserID}, s)
		return err
	}
	// A check the DM lists already stays listed if the user has ignored it
	// since, so the edit is made from the failed checks before the ignore
	// list is applied.
	unignored := settings.FailedChecks(current.Checks, filters.RequiredChecksOnly, nil)
	return e.editChecks(ctx, key, link, pr, failed, unignored, !c.LateFrom.IsZero())
}

// editChecks edits a checks failed DM sent already, if checks in failed
// have failed that it does not list. The edited DM lists those of
// unignored, the failed checks before the ignore list is applied, that are
// in failed or that the DM lists already. A DM that says it is late goes on
// saying so.
func (e *Engine) editChecks(ctx context.Context, key records.SentKey, author records.Link, pr records.PullRequest, failed, unignored []githubapp.Check, late bool) error {
	to := author.Chat
	s, found, err := e.settled(ctx, key)
	if err != nil {
		return err
	}
	if !found {
		// The other webhook gave up its claim. If its send failed, it comes
		// again and reads the checks then, this one's included. If it left out
		// a late DM, which takes a late notice, it does not come again, so a
		// check that failed in time must.
		if !late {
			told, err := e.db.LateNotice(ctx, author.GitHubUserID)
			if err != nil {
				return err
			}
			if told {
				return fmt.Errorf("the notification %s was given up by the webhook sending it, so this one is left for the next delivery", key)
			}
		}
		e.logNotification(key, to.ID, "skipped: being sent")
		return nil
	}
	if s.Ref == "" {
		e.logNotification(key, to.ID, "skipped: lost")
		return nil
	}
	if !hasNew(s.Checks, checkNames(failed)) {
		e.logNotification(key, to.ID, "skipped: already sent")
		return nil
	}
	var listed []githubapp.Check
	for _, c := range unignored {
		if slices.Contains(s.Checks, c.Name) || slices.ContainsFunc(failed, func(f githubapp.Check) bool { return f.Name == c.Name }) {
			listed = append(listed, c)
		}
	}
	n := Notification{Key: key, To: to, Message: ChecksFailedMessage(pr, listed), Checks: checkNames(listed)}
	if s.Late {
		n.Message = LateMessage(n.Message, e.githubWeb)
	}
	if err := e.sender.Edit(ctx, s.Ref, n.Message); err != nil {
		if !chat.IsPermanent(err) {
			e.log.Warn("notification", "key", n.Key.String(), "pr", refAttr(n.Key.PR), "to", n.To.ID, "outcome", "edit failed", "err", err)
			return err
		}
		// Store the list anyway, so that later failures on the commit do not
		// try the same edit again.
		e.log.Warn("notification", "key", n.Key.String(), "pr", refAttr(n.Key.PR), "to", n.To.ID, "outcome", "edit dropped", "err", err)
	} else {
		e.logNotification(n.Key, n.To.ID, "edited")
	}
	s.Checks = n.Checks
	_, err = e.db.PutSent(ctx, s)
	return err
}

func checkNames(checks []githubapp.Check) []string {
	out := make([]string, 0, len(checks))
	for _, c := range checks {
		out = append(out, c.Name)
	}
	return out
}

// hasNew reports whether names holds a name that listed does not.
func hasNew(listed, names []string) bool {
	for _, n := range names {
		if !slices.Contains(listed, n) {
			return true
		}
	}
	return false
}
