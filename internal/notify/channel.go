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
	ReReview []string
	Merged   []string
	Closed   []string
}

// evaluateOn are the changes on which a pull request is tested against the
// rules. A rule added later does not post the pull requests that already
// match it.
var evaluateOn = []Change{FirstSeen, ReadyForReview, ReviewerRequested, TeamRequested, LabelsChanged}

// channels posts a pull request in the channels of the rules it now
// matches, shows its state on the posts it has, and follows them up on
// approval, merge and close, and when another review is required. approved
// holds the teams whose approval is new, as teamApprovals gives them, each with
// its approvers, and again
// the teams that have to review again, as reReviews gives them. d is what a
// post shows beside the record; its card style, ping, team and author's name
// are each post's own, and are filled in here. It goes on past a failure, so
// that one channel does not hold up another, and returns every error that
// trying again could fix.
//
// A rule that skips labels posts nothing until labelsBy, when the labels a
// workflow adds are taken to be there. hint says whether that wait has ended,
// and the rules are then tested whatever changed, and whether the webhook is
// late, and a channel then gets one new post at most and the follow-ups are only
// the emoji.
func (e *Engine) channels(ctx context.Context, pr records.PullRequest, changes Changes, labelsBy time.Time, hint Hint, approved map[records.TeamID][]string, again []records.TeamID, d PostDetails) error {
	evaluate := pr.State == records.PROpen && !pr.Draft && (hint.LabelsWaited || slices.ContainsFunc(evaluateOn, changes.Has))
	var events []FollowUp
	for _, ev := range []struct {
		change Change
		event  FollowUp
	}{{Approved, FollowApproved}, {Merged, FollowMerged}, {Closed, FollowClosed}} {
		if changes.Has(ev.change) {
			events = append(events, ev.event)
		}
	}
	var errs []error
	if evaluate {
		all, err := e.db.Rules(ctx)
		if err != nil {
			return err
		}
		waiting := false
		for _, r := range firstPerChannel(all, pr) {
			if len(r.ExcludeLabels) > 0 && e.now().Before(labelsBy) {
				waiting = true
				e.logPost(pr.Ref, r.Channel, "waiting for labels")
				continue
			}
			errs = append(errs, e.post(ctx, pr, r, all, hint.Late, d))
		}
		if waiting {
			errs = append(errs, e.db.AddWait(ctx, records.Wait{PR: pr.Ref, Repository: pr.Repository, Until: labelsBy}))
		}
	}
	errs = append(errs, e.followUps(ctx, pr, events, approved, again, hint.Late, d))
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
//
// If the webhook is late, the post says so, and is made only if it is the
// channel's first late one. One that is left out is not claimed, so that a later
// change that is not late can post the pull request. all are the rules.
func (e *Engine) post(ctx context.Context, pr records.PullRequest, r records.Rule, all []records.Rule, late bool, d PostDetails) error {
	if late {
		// Most late posts end here, without a claim for another webhook about
		// the same pull request to find and wait for.
		_, claimed, err := e.db.Post(ctx, pr.Ref, r.Channel)
		if err != nil {
			return err
		}
		if !claimed {
			told, err := e.db.LatePost(ctx, r.Channel, e.now())
			if err != nil {
				return err
			}
			if told {
				e.logPost(pr.Ref, r.Channel, leftOutPost)
				return nil
			}
		}
	}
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
	if late {
		first, err := e.db.ClaimLatePost(ctx, r.Channel, e.now(), e.now().Add(lateNoticeLife))
		if err != nil {
			return errors.Join(err, e.releasePost(ctx, pr.Ref, r.Channel))
		}
		if !first {
			e.logPost(pr.Ref, r.Channel, leftOutPost)
			return e.releasePost(ctx, pr.Ref, r.Channel)
		}
		p.Late = true
	}
	// The ping asks for a review, so a pull request that has every review it
	// needs already, or the approval of the rule's team, is posted without one.
	state := postState(pr, ruleTeam(r))
	if state == records.PostOpen {
		p.Ping = r.Ping
	}
	if a := pr.Approval(ruleTeam(r)); a.State == records.ApprovalNeededAgain {
		p.Seq = a.Seq
	}
	ref, err := e.sender.Post(ctx, r.Channel, e.postMessage(ctx, pr, r, all, p, d))
	if err != nil {
		outcome := "failed"
		if chat.IsPermanent(err) {
			outcome = "dropped"
		}
		e.log.Warn("notification", "key", "post", "pr", refAttr(pr.Ref), "to", r.Channel.ID, "rule", r.Number, "outcome", outcome, "err", err)
		if late {
			// Nothing has told the channel of the outage, so another late post may.
			if rerr := e.releaseLatePost(ctx, r.Channel); rerr != nil {
				e.log.Warn("could not release a late notice, so the channel is sent no late post", "pr", refAttr(pr.Ref), "to", r.Channel.ID, "err", rerr)
			}
		}
		if rerr := e.releasePost(ctx, pr.Ref, r.Channel); rerr != nil {
			return errors.Join(err, rerr)
		}
		if chat.IsPermanent(err) {
			return nil
		}
		return err
	}
	e.log.Info("notification", "key", "post", "pr", refAttr(pr.Ref), "to", r.Channel.ID, "rule", r.Number, "outcome", "sent")
	p.Ref, p.Shown = ref, state
	_, err = e.db.PutPost(ctx, p)
	if errors.Is(err, records.ErrConflict) {
		// The pull request closed meanwhile, which set the record's expiry.
		// Without the message in it, the post could never be edited or
		// followed up.
		return e.updatePost(ctx, p, func(now *records.Post) {
			now.Ref, now.Shown, now.Ping, now.Seq, now.Late = p.Ref, p.Shown, p.Ping, p.Seq, p.Late
		})
	}
	return err
}

// leftOutPost is what the log says of a late post that is not made.
const leftOutPost = "skipped: late, the channel has been told"

// releasePost gives up the claim on a post. It has its own time, as release
// does.
func (e *Engine) releasePost(ctx context.Context, pr records.PRRef, c chat.Channel) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), updateTimeout)
	defer cancel()
	return e.db.ReleasePost(ctx, pr, c)
}

// releaseLatePost gives up the claim on a channel's late post. It has its own
// time, as release does.
func (e *Engine) releaseLatePost(ctx context.Context, c chat.Channel) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), updateTimeout)
	defer cancel()
	return e.db.ReleaseLatePost(ctx, c)
}

// updateTimeout is how long updatePost has.
const updateTimeout = 10 * time.Second

// updatePost changes a post's record as it is now, whatever was written since
// p was read. It does nothing if the record has gone. It has its own time, as
// the webhook's may have run out waiting for the chat platform.
func (e *Engine) updatePost(ctx context.Context, p records.Post, change func(*records.Post)) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), updateTimeout)
	defer cancel()
	var err error
	for range savePasses {
		now, found, rerr := e.db.Post(ctx, p.PR, p.Channel)
		if rerr != nil || !found {
			return rerr
		}
		change(&now)
		if _, err = e.db.PutPost(ctx, now); !errors.Is(err, records.ErrConflict) {
			return err
		}
	}
	return err
}

// postMessage builds the post p of the rule r, mentioning whoever p does, and
// fills in the details that are the post's own. A late post links to the pull
// requests of every rule for the channel, which are among all.
func (e *Engine) postMessage(ctx context.Context, pr records.PullRequest, r records.Rule, all []records.Rule, p records.Post, d PostDetails) chat.Message {
	d.Card, d.Ping = r.Card, p.Ping
	if r.Team != nil {
		d.Team, d.TeamID = r.Team.Name, r.Team.ID
	}
	if d.Author != nil {
		// A post without the name is better than none.
		name, err := e.dir.DisplayName(ctx, *d.Author)
		if err != nil {
			e.log.Warn("could not read the author's name in the chat app, so the post leaves it out", "pr", refAttr(pr.Ref), "chat_user", d.Author.ID, "err", err)
		}
		d.AuthorName = name
	}
	m := PostMessage(pr, d)
	if p.Late {
		m = latePostMessage(m, e.githubWeb, channelRepositories(all, r.Channel))
	}
	return m
}

// channelRepositories returns the full names of the repositories that a
// channel's rules name, each once.
func channelRepositories(rs []records.Rule, c chat.Channel) []string {
	var out []string
	for _, r := range rs {
		if r.Channel != c {
			continue
		}
		for _, repo := range r.Repositories {
			if !slices.Contains(out, repo.Name) {
				out = append(out, repo.Name)
			}
		}
	}
	return out
}

// redraw edits a post to show the pull request as it is now, if the state it
// shows is another. It goes on mentioning whoever it mentioned when it was
// posted, so that an edit never mentions anyone new. If the edit may or may
// not have been made, or another webhook wrote the record while it was, what
// the post shows is not known. The record then says so, and the next webhook
// or pass edits the post again. An edit that cannot be made, such as of a
// deleted message, is logged and not tried again for the same state.
func (e *Engine) redraw(ctx context.Context, pr records.PullRequest, p records.Post, r records.Rule, all []records.Rule, d PostDetails) error {
	state := postState(pr, ruleTeam(r))
	if p.Shown == state {
		return nil
	}
	unknown := func(now *records.Post) { now.Shown = records.PostUnknown }
	err := e.sender.Edit(ctx, p.Ref, e.postMessage(ctx, pr, r, all, p, d))
	switch {
	case err == nil:
		e.logPost(pr.Ref, p.Channel, "edited to show "+string(state))
	case chat.IsPermanent(err):
		e.log.Warn("notification", "key", "post", "pr", refAttr(pr.Ref), "to", p.Channel.ID, "outcome", "edit dropped", "err", err)
	default:
		e.log.Warn("notification", "key", "post", "pr", refAttr(pr.Ref), "to", p.Channel.ID, "outcome", "edit failed", "err", err)
		return errors.Join(err, e.updatePost(ctx, p, unknown))
	}
	p.Shown = state
	if _, err := e.db.PutPost(ctx, p); err != nil {
		return errors.Join(err, e.updatePost(ctx, p, unknown))
	}
	return nil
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

// followUps makes each of a pull request's channel posts show its state, and
// follows it up on the events, as the rule that posted it says. A rule that
// names a team follows up approval when approved has the team, and not on the
// approval of the pull request as a whole. It follows up another review being
// required if again has the rule's team. A post that was made while that review
// was needed already asks for it, and gets no follow-up that does. What the
// posts show is checked whether or not anything changed, since a webhook that
// failed may have edited a post and not saved the pull request. A post whose
// rule has been deleted gets nothing. A rule's number is never given to another
// rule, and a rule keeps its channel, so the rule found is the one that posted.
// late is whether the webhook is late.
func (e *Engine) followUps(ctx context.Context, pr records.PullRequest, events []FollowUp, approved map[records.TeamID][]string, again []records.TeamID, late bool, d PostDetails) error {
	posts, err := e.db.Posts(ctx, pr.Ref)
	if err != nil {
		return err
	}
	quiet := len(events) == 0 && len(approved) == 0 && len(again) == 0
	if quiet {
		// A post still being posted is left to its own webhook, which checks
		// it if the pull request changes meanwhile.
		posts = slices.DeleteFunc(posts, func(p records.Post) bool { return p.Ref == "" })
	}
	if len(posts) == 0 {
		return nil
	}
	all, err := e.db.Rules(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range posts {
		if quiet {
			// Nothing happened, so only a post that shows another state than
			// its rule's needs anything.
			i := slices.IndexFunc(all, func(r records.Rule) bool { return r.Number == p.Rule })
			if i < 0 || p.Shown == postState(pr, ruleTeam(all[i])) {
				continue
			}
		}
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
			e.logPost(pr.Ref, p.Channel, "skipped: rule deleted")
			continue
		}
		errs = append(errs, e.redraw(ctx, pr, p, all[i], all, d))
		team := ruleTeam(all[i])
		if approvers, ok := approved[team]; ok && team != 0 {
			errs = append(errs, e.followUp(ctx, pr, p, all[i], FollowTeamApproved, approvers, late))
		}
		for _, ev := range events {
			// A team's approval is told above. The pull request's approval is
			// told to a team's channel only if the team has not approved.
			if ev == FollowApproved && team != 0 && pr.Approval(team).State == records.ApprovalGiven {
				continue
			}
			errs = append(errs, e.followUp(ctx, pr, p, all[i], ev, nil, late))
		}
		if slices.Contains(again, team) && pr.Approval(team).Seq > p.Seq {
			errs = append(errs, e.followUp(ctx, pr, p, all[i], FollowReReview, nil, late))
		}
	}
	return errors.Join(errs...)
}

// ruleTeam is the team a rule names, or zero if it names none.
func ruleTeam(r records.Rule) records.TeamID {
	if r.Team == nil {
		return 0
	}
	return r.Team.ID
}

// followUp follows up one post on one event, in the rule's mode for it.
// approvers are those of the rule's team, for FollowTeamApproved. A late event
// gets no message and no reply, only the emoji. What is left out is claimed all
// the same, so that no later webhook that finds the event again sends it.
func (e *Engine) followUp(ctx context.Context, pr records.PullRequest, p records.Post, r records.Rule, ev FollowUp, approvers []string, late bool) error {
	var mode records.Mode
	var key records.SentKey
	var reactions []string
	switch ev {
	case FollowApproved:
		mode, key, reactions = r.OnApproval, records.ChannelApproved(pr.Ref, p.Channel, pr.ApprovalSeq), e.reactions.Approved
	case FollowTeamApproved:
		team := ruleTeam(r)
		mode, key, reactions = r.OnApproval, records.ChannelTeamApproved(pr.Ref, p.Channel, team, pr.Approval(team).Seq), e.reactions.Approved
	case FollowReReview:
		team := ruleTeam(r)
		mode, key, reactions = r.OnReReview, records.ChannelReReview(pr.Ref, p.Channel, team, pr.Approval(team).Seq), e.reactions.ReReview
	case FollowMerged:
		mode, key, reactions = r.OnMerge, records.ChannelMerged(pr.Ref, p.Channel), e.reactions.Merged
	case FollowClosed:
		mode, key, reactions = r.OnClose, records.ChannelClosed(pr.Ref, p.Channel, pr.ClosedAt), e.reactions.Closed
	default:
		return nil
	}
	if late && (mode == records.ModeMessage || mode == records.ModeThread || mode == records.ModeThreadChannel) {
		if err := e.forgo(ctx, key); err != nil {
			return err
		}
		e.logNotification(key, p.Channel.ID, "skipped: late")
		return nil
	}
	n := Notification{Key: key, Channel: p.Channel}
	switch mode {
	case records.ModeMessage:
		n.Message = e.followUpMessage(pr, r, ev, approvers, true)
	case records.ModeThread, records.ModeThreadChannel:
		n.Message = e.followUpMessage(pr, r, ev, approvers, false)
		n.ReplyTo, n.AlsoInChannel = p.Ref, mode == records.ModeThreadChannel
	case records.ModeEmoji:
		return e.react(ctx, key, p, reactions)
	default:
		return nil
	}
	_, err := e.send(ctx, n)
	return err
}

// followUpMessage builds a rule's follow-up. One that asks for another review
// names the rule's team and mentions whoever the rule pings. The team's
// approval names the team and the approvers. Any other mentions nobody.
func (e *Engine) followUpMessage(pr records.PullRequest, r records.Rule, ev FollowUp, approvers []string, withPR bool) chat.Message {
	team := ""
	if r.Team != nil {
		team = r.Team.Name
	}
	switch ev {
	case FollowReReview:
		return ReReviewMessage(pr, team, r.Ping, withPR)
	case FollowTeamApproved:
		return TeamApprovedMessage(pr, team, approvers, withPR, e.githubWeb)
	}
	return FollowUpMessage(pr, ev, withPR, e.githubWeb)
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
