// Package notify sends the personal and channel notifications that follow from
// what router finds has changed on a pull request. Engine decides and sends them
// as a webhook comes in. Delivery sends what the queue hands it, and is not in use
// yet.
package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/settings"
)

// LateAfter is how long after its time a webhook, or the end of a wait for
// labels, counts as late.
const LateAfter = 30 * time.Minute

// savePasses is how many times PullRequestChanged starts again when another
// webhook saved the pull request's record while it was working.
const savePasses = 3

// Hint is what the engine takes from the webhook rather than from the pull
// request's current state: the facts that cannot go stale.
type Hint struct {
	// RequestedTeam is the team a review_requested webhook names, or zero.
	RequestedTeam records.TeamID
	// LabelsWaited is set when it is no webhook but the end of a wait for
	// labels, so that the rules are tested although nothing changed.
	LabelsWaited bool
	// LateFrom is when GitHub first attempted the webhook, if the webhook is
	// late: PullCue asked GitHub for it again, and that first attempt was more
	// than LateAfter ago. The end of a wait for labels is late if it is handled
	// more than LateAfter after its time, which is then LateFrom. It is zero if
	// neither is late.
	LateFrom time.Time
}

func (h Hint) late() bool { return !h.LateFrom.IsZero() }

// GitHub is what the engine asks GitHub, as the installation an event came
// from.
type GitHub interface {
	// PullRequest reads a pull request's current state, with the checks on
	// its head commit if withChecks is true. ok is false if the pull request
	// does not exist or the installation cannot see it.
	PullRequest(ctx context.Context, installation int64, owner, name string, number int, withChecks bool) (pr githubapp.PullRequest, ok bool, err error)
}

// Engine turns GitHub events into notifications. It keeps nothing between
// calls: everything it must remember is in the store.
type Engine struct {
	db         *records.DB
	github     GitHub
	sender     chat.Sender
	dir        chat.Directory
	reactions  Reactions
	githubWeb  string
	deliveries settings.Deliveries
	delivery   records.DeliveryName
	now        func() time.Time
	wait       func(context.Context, time.Duration) error
	log        *slog.Logger
}

// Deps is what an Engine is built from.
type Deps struct {
	Records *records.DB
	GitHub  GitHub
	Sender  chat.Sender
	// Directory gives the names channel posts show for authors.
	Directory chat.Directory
	// Reactions are what the reaction mode adds to a channel post.
	Reactions Reactions
	// GitHubWeb is the GitHub site users visit, with no trailing slash, which
	// messages link approvers' names to. Empty, names are not links.
	GitHubWeb string
	// Deliveries are the places a person's notifications can go, and
	// Delivery is the one of them that Sender sends to.
	Deliveries settings.Deliveries
	Delivery   records.DeliveryName
	Now        func() time.Time
	// Wait pauses for a duration, or until ctx is done. Nil means a real
	// timer; tests pass their own.
	Wait func(ctx context.Context, d time.Duration) error
	Log  *slog.Logger
}

// NewEngine returns an Engine.
func NewEngine(d Deps) *Engine {
	wait := d.Wait
	if wait == nil {
		wait = sleep
	}
	return &Engine{db: d.Records, github: d.GitHub, sender: d.Sender, dir: d.Directory, reactions: d.Reactions, githubWeb: d.GitHubWeb,
		deliveries: d.Deliveries, delivery: d.Delivery,
		now: d.Now, wait: wait, log: d.Log}
}

// sleep waits for d, or until ctx is done.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// PR names a pull request for the engine: its record's reference and the
// repository's name, which GitHub's query needs.
type PR struct {
	Ref   records.PRRef
	Owner string
	Name  string
}

// PullRequestChanged handles any event about a pull request. It reads the
// pull request's current state, works out what changed since its record,
// offers the author notifications about the repository if they have not been
// offered it or decided, sends the DMs, channel posts and follow-ups that
// follow, and saves the record last. It returns an error if anything failed
// that trying again could fix.
func (e *Engine) PullRequestChanged(ctx context.Context, pr PR, hint Hint) error {
	for pass := range savePasses {
		// Only the first pass waits for GitHub to name a review's teams, so
		// that the webhook stays within GitHub's time.
		err := e.pullRequestPass(ctx, pr, hint, pass == 0)
		if !errors.Is(err, records.ErrConflict) {
			return err
		}
	}
	return fmt.Errorf("pull request %s/%s #%d kept changing while it was saved: %w", pr.Owner, pr.Name, pr.Ref.Number, records.ErrConflict)
}

// pullRequestPass is one pass of PullRequestChanged. It waits for the teams of
// a new approval if wait is true, as teamsNamed says. It returns
// records.ErrConflict if the record changed while it worked.
func (e *Engine) pullRequestPass(ctx context.Context, pr PR, hint Hint, wait bool) error {
	ref := pr.Ref
	old, found, err := e.db.PR(ctx, ref)
	if err != nil {
		return err
	}
	current, ok, err := e.github.PullRequest(ctx, int64(ref.Installation), pr.Owner, pr.Name, ref.Number, false)
	if err != nil {
		return err
	}
	if !ok || current.RepositoryID != int64(ref.Repository) {
		e.log.Info("pull request not found, so nothing to do", "pr", refAttr(ref), "repository", pr.Owner+"/"+pr.Name)
		return nil
	}
	var oldp *records.PullRequest
	if found {
		oldp = &old
	}
	if wait {
		if current, ok, err = e.teamsNamed(ctx, pr, old, current); err != nil || !ok {
			return err
		}
	}
	next, changes := router.Diff(ref, oldp, current, hint.RequestedTeam)

	if changes.Has(router.NewHead) {
		if err := e.db.PutHead(ctx, ref, next.HeadSHA); err != nil {
			return err
		}
		if found && old.HeadSHA != "" && old.HeadSHA != next.HeadSHA {
			if err := e.db.DeleteHead(ctx, ref, old.HeadSHA); err != nil {
				return err
			}
		}
	}
	if changes.Has(router.Merged) && next.MergeSHA != "" {
		if err := e.db.PutMerge(ctx, ref, next.MergeSHA); err != nil {
			return err
		}
	}

	link, linked, err := e.authorLink(ctx, next)
	if err != nil {
		return err
	}
	// A DM that fails does not hold up the other DMs or the channels. Its error
	// is returned after them, before the record is saved, so that the webhook
	// comes again and finds the same changes. What was sent is claimed by then.
	var failed []error
	var ns []Notification
	if linked {
		a, err := e.settingsOf(ctx, link, ref.Repository, next.Repository)
		if err != nil {
			return err
		}
		offered := false
		if !a.found && next.State == records.PROpen && !next.Draft {
			if offered, err = e.offer(ctx, next, link); err != nil {
				failed = append(failed, err)
			}
		}
		if !offered && err == nil {
			ns = e.personal(&next, changes, router.NewChangeRequests(old, current.Reviews), a)
		}
	}
	for _, n := range ns {
		n.LateFrom, n.Person = hint.LateFrom, next.AuthorID
		sent, err := e.send(ctx, n)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		if !sent && n.Reviewer != "" {
			// The DM was left out as late or could not be sent, so the author
			// has not been told about this reviewer, and the reviewer's next
			// request for changes has a DM.
			next.ChangesTold = slices.DeleteFunc(next.ChangesTold, func(login string) bool { return login == n.Reviewer })
		}
	}
	details := PostDetails{Description: current.Description, AuthorURL: current.AuthorURL, AuthorAvatar: current.AuthorAvatar}
	if linked {
		details.Author = &link.Chat
	}
	failed = append(failed, e.channels(ctx, next, changes, router.LabelsBy(current), hint, router.TeamApprovers(next, router.TeamApprovals(old, next), current.Reviews), router.ReReviews(old, next), details))
	if err := errors.Join(failed...); err != nil {
		return err
	}

	saved, err := e.db.SavePR(ctx, next)
	if err != nil {
		return err
	}
	if err := e.keepFor(ctx, saved); err != nil {
		return err
	}
	if linked && link.GitHubLogin != next.AuthorLogin && next.AuthorLogin != "" {
		err := e.db.SetLinkLogin(ctx, link.Chat, link.GitHubUserID, next.AuthorLogin)
		if err != nil && !errors.Is(err, records.ErrConflict) {
			return err
		}
	}
	return nil
}

// teamWaits are the pauses before each read again for the teams of a new
// approval. GitHub names a review's teams 1 to 2 seconds after the review, and
// waits 10 seconds for the webhook's answer.
var teamWaits = []time.Duration{2 * time.Second, 3 * time.Second}

// teamsNamed gives the pull request once GitHub names the teams of its new
// approvals. GitHub names them a moment after the review, so the webhook about
// an approval often comes first, and a team's approval would wait for the next
// webhook. While router.LackingTeams finds a team, and the pull request has a
// channel post whose rule names one of them, it pauses and reads the pull
// request again, at most once for each of teamWaits. Then it gives what it has. If a
// read again fails, it gives the first. ok is false if the pull request is no
// longer found.
func (e *Engine) teamsNamed(ctx context.Context, pr PR, old records.PullRequest, current githubapp.PullRequest) (githubapp.PullRequest, bool, error) {
	lacking := router.LackingTeams(old, current)
	if len(lacking) == 0 {
		return current, true, nil
	}
	if posted, err := e.postedFor(ctx, pr.Ref, lacking); err != nil || !posted {
		return current, err == nil, err
	}
	for _, d := range teamWaits {
		if err := e.wait(ctx, d); err != nil {
			return githubapp.PullRequest{}, false, err
		}
		again, ok, err := e.github.PullRequest(ctx, int64(pr.Ref.Installation), pr.Owner, pr.Name, pr.Ref.Number, false)
		switch {
		case err != nil:
			e.log.Warn("could not read the pull request again for the teams of an approval, so the first read is used", "pr", refAttr(pr.Ref), "err", err)
			return current, true, nil
		case !ok || again.RepositoryID != int64(pr.Ref.Repository):
			e.log.Info("pull request not found, so nothing to do", "pr", refAttr(pr.Ref), "repository", pr.Owner+"/"+pr.Name)
			return githubapp.PullRequest{}, false, nil
		}
		current = again
		if len(router.LackingTeams(old, current)) == 0 {
			break
		}
	}
	return current, true, nil
}

// postedFor reports whether a pull request has a channel post whose rule names
// one of the teams.
func (e *Engine) postedFor(ctx context.Context, ref records.PRRef, teams []records.TeamID) (bool, error) {
	posts, err := e.db.Posts(ctx, ref)
	if err != nil || len(posts) == 0 {
		return false, err
	}
	all, err := e.db.Rules(ctx)
	if err != nil {
		return false, err
	}
	for _, p := range posts {
		i := slices.IndexFunc(all, func(r records.Rule) bool { return r.Number == p.Rule })
		if i >= 0 && slices.Contains(teams, all[i].TeamID()) {
			return true, nil
		}
	}
	return false, nil
}

// authorLink reads the link of a pull request's author. linked is false if
// the author has none, or their account has been deleted.
func (e *Engine) authorLink(ctx context.Context, pr records.PullRequest) (l records.Link, linked bool, err error) {
	if pr.AuthorID <= 0 {
		return records.Link{}, false, nil
	}
	return e.db.Link(ctx, pr.AuthorID)
}

// personal builds the DMs to a linked author that the changes call for, if
// their settings ask for them.
// requests are the reviews that request changes and are new. Each has a DM of
// its own, unless the author has been told about the same reviewer in this
// round. personal adds the reviewers it tells the author about to the record.
func (e *Engine) personal(pr *records.PullRequest, changes router.Changes, requests []githubapp.Review, a recipient) []Notification {
	var ns []Notification
	if changes.Has(router.Approved) {
		key := records.ApprovedDM(pr.Ref, pr.ApprovalSeq)
		if e.wanted(key, a, settings.ReviewsComplete, *pr) {
			ns = append(ns, Notification{Key: key, To: a.link.Chat, Message: ReviewsCompleteMessage(*pr, e.githubWeb)})
		}
	}
	if changes.Has(router.ChangesRequested) {
		for _, r := range requests {
			key := records.ChangesDM(pr.Ref, r.ID)
			if !e.wanted(key, a, settings.ChangesRequested, *pr) {
				continue
			}
			if slices.Contains(pr.ChangesTold, r.Login) {
				e.logNotification(key, a.link.Chat.ID, "skipped: the author was told about this reviewer in this round")
				continue
			}
			ns = append(ns, Notification{Key: key, To: a.link.Chat, Message: ChangesRequestedMessage(*pr, r, e.githubWeb), Reviewer: r.Login})
			// A deleted account has no login, so it cannot be told from another.
			if r.Login != "" {
				pr.ChangesTold = append(slices.Clone(pr.ChangesTold), r.Login)
			}
		}
	}
	return ns
}

// keepFor sets the expiry of a closed or merged pull request's records, and
// clears it from an open one's. It goes by the record's state, not by the
// change, so a webhook that failed after saving the record finishes the job
// when it comes again.
func (e *Engine) keepFor(ctx context.Context, pr records.PullRequest) error {
	open := pr.State == records.PROpen
	switch {
	case !open && pr.Expires().IsZero():
		closed := pr.ClosedAt
		if closed.IsZero() {
			closed = e.now()
		}
		return e.db.SetPRExpiry(ctx, pr.Ref, closed.Add(router.Retention))
	case open && !pr.Expires().IsZero():
		return e.db.ClearPRExpiry(ctx, pr.Ref)
	}
	return nil
}
