package notify

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/rules"
)

// Reactions are the emoji names, without colons, that the reaction mode
// adds to a channel post for each follow-up event.
type Reactions struct {
	Approved []string
	Merged   []string
	Closed   []string
}

// evaluateOn are the changes on which a pull request is tested against the
// rules. A rule added later does not post the pull requests that already
// match it.
var evaluateOn = []Change{FirstSeen, ReadyForReview, ReviewerRequested, TeamRequested, LabelsChanged}

// channels posts a pull request in the channels of the rules it now
// matches, and follows up its posts on approval, merge and close. author is
// the author's chat user, or nil if they have not linked. It goes on past a
// failure, so that one channel does not hold up another, and returns every
// error that trying again could fix.
func (e *Engine) channels(ctx context.Context, pr records.PullRequest, changes Changes, author *chat.User) error {
	evaluate := pr.State == records.PROpen && !pr.Draft && slices.ContainsFunc(evaluateOn, changes.Has)
	var events []FollowUp
	for _, ev := range []struct {
		change Change
		event  FollowUp
	}{{Approved, FollowApproved}, {Merged, FollowMerged}, {Closed, FollowClosed}} {
		if changes.Has(ev.change) {
			events = append(events, ev.event)
		}
	}
	if !evaluate && len(events) == 0 {
		return nil
	}
	all, err := e.db.Rules(ctx)
	if err != nil {
		return err
	}
	var errs []error
	if evaluate {
		for _, r := range firstPerChannel(all, pr) {
			errs = append(errs, e.post(ctx, pr, r, author))
		}
	}
	if len(events) > 0 {
		errs = append(errs, e.followUps(ctx, pr, events, all))
	}
	return errors.Join(errs...)
}

// firstPerChannel returns the rules that match the pull request, one per
// channel: the one with the lowest number, which decides the post and its
// follow-ups. rs is in number order.
func firstPerChannel(rs []records.Rule, pr records.PullRequest) []records.Rule {
	var out []records.Rule
	seen := map[chat.Channel]bool{}
	for _, r := range rs {
		if seen[r.Channel] || !rules.Match(r, pr) {
			continue
		}
		seen[r.Channel] = true
		out = append(out, r)
	}
	return out
}

// post posts a pull request in a rule's channel, once per channel. A post
// that fails is given up, so that a later change can post it. If trying
// again could help, the error is returned; otherwise, as when the bot has
// left the channel, it is logged and the change counts as handled.
func (e *Engine) post(ctx context.Context, pr records.PullRequest, r records.Rule, author *chat.User) error {
	p, claimed, err := e.db.ClaimPost(ctx, pr.Ref, r.Channel, r.Number, e.now(), time.Time{})
	if err != nil {
		return err
	}
	if !claimed {
		_, found, err := e.settledPost(ctx, pr.Ref, r.Channel)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the post in %s was given up by the webhook posting it, so this one is left for the next delivery", r.Channel.ID)
		}
		e.logPost(pr.Ref, r.Channel, "skipped: already posted")
		return nil
	}
	team := ""
	if r.Team != nil {
		team = r.Team.Name
	}
	ref, err := e.sender.Post(ctx, r.Channel, PostMessage(pr, team, author))
	if err != nil {
		outcome := "failed"
		if chat.IsPermanent(err) {
			outcome = "dropped"
		}
		e.log.Warn("notification", "key", "post", "pr", refAttr(pr.Ref), "to", r.Channel.ID, "rule", r.Number, "outcome", outcome, "err", err)
		if rerr := e.db.ReleasePost(ctx, pr.Ref, r.Channel); rerr != nil {
			return errors.Join(err, rerr)
		}
		if chat.IsPermanent(err) {
			return nil
		}
		return err
	}
	e.log.Info("notification", "key", "post", "pr", refAttr(pr.Ref), "to", r.Channel.ID, "rule", r.Number, "outcome", "sent")
	p.Ref = ref
	_, err = e.db.PutPost(ctx, p)
	return err
}

// settledPost reads a post that is claimed already, waiting for it as
// settled does for a notification: a post with no message, claimed less
// than pendingLost ago, is still being posted.
func (e *Engine) settledPost(ctx context.Context, pr records.PRRef, c chat.Channel) (p records.Post, found bool, err error) {
	p, found, err = e.db.Post(ctx, pr, c)
	if err != nil || !found || p.Ref != "" || e.now().Sub(p.ClaimedAt) >= pendingLost {
		return p, found, err
	}
	if err := e.wait(ctx, pendingWait); err != nil {
		return records.Post{}, false, err
	}
	p, found, err = e.db.Post(ctx, pr, c)
	if err != nil {
		return records.Post{}, false, err
	}
	if found && p.Ref == "" {
		return records.Post{}, false, fmt.Errorf("the post in %s is still being posted, so this webhook is left for the next delivery", c.ID)
	}
	return p, found, nil
}

// followUps follows up each of a pull request's channel posts on the
// events, as the rule that posted it says. A post whose rule has been
// deleted gets nothing. A rule's number is never given to another rule, and
// a rule keeps its channel, so the rule found is the one that posted.
func (e *Engine) followUps(ctx context.Context, pr records.PullRequest, events []FollowUp, all []records.Rule) error {
	posts, err := e.db.Posts(ctx, pr.Ref)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range posts {
		if p.Ref == "" {
			settled, found, err := e.settledPost(ctx, pr.Ref, p.Channel)
			switch {
			case err != nil:
				errs = append(errs, err)
				continue
			case !found:
				// Its webhook failed and will come again, and so must this
				// one, or the follow-up would be lost.
				errs = append(errs, fmt.Errorf("the post in %s was given up by the webhook posting it, so its follow-up is left for the next delivery", p.Channel.ID))
				continue
			case settled.Ref == "":
				e.logPost(pr.Ref, p.Channel, "skipped follow-up: post lost")
				continue
			}
			p = settled
		}
		i := slices.IndexFunc(all, func(r records.Rule) bool { return r.Number == p.Rule })
		if i < 0 {
			e.logPost(pr.Ref, p.Channel, "skipped follow-up: rule deleted")
			continue
		}
		for _, ev := range events {
			errs = append(errs, e.followUp(ctx, pr, p, all[i], ev))
		}
	}
	return errors.Join(errs...)
}

// followUp follows up one post on one event, in the rule's mode for it.
func (e *Engine) followUp(ctx context.Context, pr records.PullRequest, p records.Post, r records.Rule, ev FollowUp) error {
	var mode records.Mode
	var key records.SentKey
	var reactions []string
	switch ev {
	case FollowApproved:
		mode, key, reactions = r.OnApproval, records.ChannelApproved(pr.Ref, p.Channel, pr.ApprovalSeq), e.reactions.Approved
	case FollowMerged:
		mode, key, reactions = r.OnMerge, records.ChannelMerged(pr.Ref, p.Channel), e.reactions.Merged
	case FollowClosed:
		mode, key, reactions = r.OnClose, records.ChannelClosed(pr.Ref, p.Channel, pr.ClosedAt), e.reactions.Closed
	default:
		return nil
	}
	n := Notification{Key: key, Channel: p.Channel}
	switch mode {
	case records.ModeMessage:
		n.Message = FollowUpMessage(pr, ev, true)
	case records.ModeThread, records.ModeThreadChannel:
		n.Message = FollowUpMessage(pr, ev, false)
		n.ReplyTo, n.AlsoInChannel = p.Ref, mode == records.ModeThreadChannel
	case records.ModeEmoji:
		return e.react(ctx, key, p, reactions)
	default:
		return nil
	}
	return e.send(ctx, n)
}

// react adds the reactions to a post. Reactions are not claimed: adding one
// that is there already succeeds, so doing it again is harmless.
func (e *Engine) react(ctx context.Context, key records.SentKey, p records.Post, names []string) error {
	var errs []error
	for _, name := range names {
		err := e.sender.React(ctx, p.Ref, name)
		switch {
		case err == nil:
			e.logNotification(key, p.Channel.ID, "reacted")
		case chat.IsPermanent(err):
			e.log.Warn("notification", "key", key.String(), "pr", refAttr(key.PR), "to", p.Channel.ID, "outcome", "reaction dropped", "err", err)
		default:
			e.log.Warn("notification", "key", key.String(), "pr", refAttr(key.PR), "to", p.Channel.ID, "outcome", "reaction failed", "err", err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (e *Engine) logPost(pr records.PRRef, c chat.Channel, outcome string) {
	e.log.Info("notification", "key", "post", "pr", refAttr(pr), "to", c.ID, "outcome", outcome)
}
