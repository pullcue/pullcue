// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package router

import (
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/rules"
)

// testedOn are the changes on which a pull request is tested against the rules.
// A rule added later does not post the pull requests that already match it.
var testedOn = []Change{FirstSeen, ReadyForReview, ReviewerRequested, TeamRequested, LabelsChanged}

// TestsRules says whether a pull request is tested against the rules: it is open
// and not a draft, and one of the changes that can make a rule match has
// happened or a wait for labels has ended.
func TestsRules(pr records.PullRequest, changes Changes, labelsWaited bool) bool {
	return pr.State == records.PROpen && !pr.Draft && (labelsWaited || slices.ContainsFunc(testedOn, changes.Has))
}

// FirstPerChannel returns the rules that match the pull request, one per
// channel: the one with the lowest number, which decides the post and its
// follow-ups. rs is in number order.
func FirstPerChannel(rs []records.Rule, pr records.PullRequest) []records.Rule {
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

// LabelsWait is how long after a pull request is opened, or marked ready for
// review, a rule that skips labels waits before it posts. Labels are often added
// by a workflow, which takes 10 to 30 seconds.
const LabelsWait = time.Minute

// LabelsBy is when the labels that a workflow adds to a pull request are taken
// to be there. It goes by GitHub's times alone, so that every webhook, retry
// and copy of PullCue works out the same time.
func LabelsBy(pr githubapp.PullRequest) time.Time {
	return pr.ReadyAt.Add(LabelsWait)
}

// PostState is the state a pull request's post shows for a rule, with a draft as
// one that waits for review. team is the team the rule names, or zero if it
// names none. A post shows approval while the pull request has every review it
// needs, and a team's post also while the team's own approval stands and the
// pull request is not a draft.
func PostState(pr records.PullRequest, team records.TeamID) records.PostState {
	switch {
	case pr.State == records.PRMerged:
		return records.PostMerged
	case pr.State == records.PRClosed:
		return records.PostClosed
	case pr.Approved:
		return records.PostApproved
	case team != 0 && !pr.Draft && pr.Approval(team).State == records.ApprovalGiven:
		return records.PostApproved
	}
	return records.PostOpen
}

// StateFor is the state a pull request has for a rule, as PostState gives it but
// with a draft as a state of its own.
func StateFor(pr records.PullRequest, team records.TeamID) records.PostState {
	if pr.State == records.PROpen && pr.Draft {
		return records.PostDraft
	}
	return PostState(pr, team)
}

// WaitsForTeams says whether a pass has to wait for GitHub to name the teams of
// a new approval: the pull request lacks one that a rule names which decides for
// a channel the pull request has matched. It is false whenever LackingTeams gives
// none, so the rules and the shown records need reading only if it gives some. A
// team that an enterprise owns is not waited for, since GitHub never names it.
func WaitsForTeams(old records.PullRequest, current githubapp.PullRequest, rs []records.Rule, shown []records.Shown) bool {
	lacking := LackingTeams(old, current)
	return slices.ContainsFunc(old.Channels, func(c records.PRChannel) bool {
		r, found := ruleNumbered(rs, decidingRule(c, shown, old.Life))
		return found && r.Team != nil && slices.Contains(lacking, r.Team.ID) && !r.Team.OfEnterprise()
	})
}

// decidingRule is the number of the rule that decides for a channel: the one that
// made its post, whatever the pull request's record says, or if it has none the
// one in the record. A pass can read the shown records just before a post is
// made, and save another rule. life is the record's.
func decidingRule(c records.PRChannel, shown []records.Shown, life string) int {
	if s := shownTo(shown, c.Delivery, c.Channel, life); s.HasTold(records.PostKey) {
		return s.Rule
	}
	return c.Rule
}

func ruleNumbered(rs []records.Rule, number int) (records.Rule, bool) {
	i := slices.IndexFunc(rs, func(r records.Rule) bool { return r.Number == number })
	if i < 0 {
		return records.Rule{}, false
	}
	return rs[i], true
}

// channels tests the rules if anything calls for it, and queues what each
// channel in the record is told.
func (p *pass) channels() {
	p.next.Channels = slices.Clone(p.prev.Channels)
	for i := range p.next.Channels {
		c := &p.next.Channels[i]
		c.Rule = decidingRule(*c, p.Shown, p.prev.Life)
	}
	first := map[string]bool{}
	if p.GitHub != nil && TestsRules(p.next, p.changes, p.LabelsWaited) {
		first = p.testRules()
	}
	for i := range p.next.Channels {
		c := &p.next.Channels[i]
		r, found := ruleNumbered(p.Rules, c.Rule)
		if !found || c.Delivery != p.Delivery {
			// A rule that has been deleted follows nothing up.
			continue
		}
		before := len(p.entries)
		if first[c.Channel] {
			p.tellChannel(c, records.EventNeedsReview, records.PostKey)
		}
		p.followUp(c, r.TeamID())
		if len(p.entries) == before && p.outOfDate(*c, r.TeamID()) {
			p.tellChannel(c, records.EventChanged, "")
		}
		if len(p.entries) > before {
			c.Queued = p.now
		}
	}
}

// testRules tests the rules and brings the record's channels up to date with
// them. It returns the channels that the pull request has to be posted in.
//
// A channel that has the pull request's post keeps the rule that posted it. Any
// other takes the first rule that matches. A rule that skips labels does not
// match until the labels that a workflow adds are taken to be there.
func (p *pass) testRules() map[string]bool {
	by := LabelsBy(*p.GitHub)
	first := map[string]bool{}
	matching := FirstPerChannel(p.Rules, p.next)
	for i := range p.next.Channels {
		c := &p.next.Channels[i]
		if c.Delivery != p.Delivery {
			continue
		}
		c.Matched = false
		if r, found := ruleNumbered(p.Rules, c.Rule); found && p.posted(c.Channel) {
			c.Matched = rules.Match(r, p.next)
		}
	}
	for _, r := range matching {
		if p.posted(r.Channel.ID) {
			continue
		}
		if len(r.ExcludeLabels) > 0 && p.now.Before(by) {
			p.Wait = &records.Wait{PR: p.Ref, Repository: p.next.Repository, Until: by, GitHubDelivery: p.GitHubDelivery}
			continue
		}
		i := slices.IndexFunc(p.next.Channels, func(c records.PRChannel) bool { return c.Delivery == p.Delivery && c.Channel == r.Channel.ID })
		if i < 0 {
			i = len(p.next.Channels)
			p.next.Channels = append(p.next.Channels, records.PRChannel{Delivery: p.Delivery, Channel: r.Channel.ID})
		}
		c := &p.next.Channels[i]
		c.Rule, c.Matched = r.Number, true
		first[c.Channel] = true
	}
	return first
}

// followUp queues the follow-ups of one channel, whose rule names the team, or
// none if team is zero. A rule that names a team is told of the team's approval.
// It is told of the approval of the pull request as a whole only if the team has
// not approved.
func (p *pass) followUp(c *records.PRChannel, team records.TeamID) {
	approval := p.next.Approval(team)
	if team != 0 && slices.Contains(TeamApprovals(p.prev, p.next), team) {
		p.tellChannel(c, records.EventApproved, records.ApprovedKey(team, approval.Seq))
	}
	if p.changes.Has(Approved) && (team == 0 || approval.State != records.ApprovalGiven) {
		p.tellChannel(c, records.EventApproved, records.ApprovedKey(0, p.next.ApprovalSeq))
	}
	if p.changes.Has(Merged) {
		p.tellChannel(c, records.EventMerged, records.MergedKey)
	}
	if p.changes.Has(Closed) {
		p.tellChannel(c, records.EventClosed, records.ClosedKey(p.next.ClosedAt))
	}
	if slices.Contains(ReReviews(p.prev, p.next), team) {
		p.tellChannel(c, records.EventReviewAgain, records.ReviewAgainKey(team, approval.Seq))
	}
}

// tellChannel queues an entry for a channel, under the rule that decides for it.
func (p *pass) tellChannel(c *records.PRChannel, ev records.Event, key string) {
	p.queue(Destination{Delivery: c.Delivery, Name: c.Channel}, records.Entry{Event: ev, Key: key, Rule: c.Rule})
}

// outOfDate says whether a channel's post has to be brought up to date although
// nothing is told: the state it shows changed in this pass, or the post shows
// another, or one that is not known, and nothing was queued for the channel in
// changedInterval that may yet put that right.
func (p *pass) outOfDate(c records.PRChannel, team records.TeamID) bool {
	shown := p.shown(c.Channel)
	if shown.HasTold(records.PostKey) && shown.State == "" {
		// The channel was shown the pull request in another message than a post
		// of its own, which shows no state.
		return false
	}
	state := StateFor(p.next, team)
	if StateFor(p.prev, team) != state {
		return true
	}
	return shown.State != "" && shown.State != state && p.now.Sub(c.Queued) >= changedInterval
}

// posted says whether a channel has been shown the pull request.
func (p *pass) posted(channel string) bool { return p.shown(channel).HasTold(records.PostKey) }

// shown gives what a channel has been told and shown.
func (p *pass) shown(channel string) records.Shown {
	return shownTo(p.Shown, p.Delivery, channel, p.prev.Life)
}

// shownTo gives what a channel has been told and shown about a pull request
// whose record has the life. What was made for an earlier record does not count.
func shownTo(shown []records.Shown, d records.DeliveryName, channel, life string) records.Shown {
	for _, s := range shown {
		if s.Delivery == d && s.Destination == channel && s.Life != "" && s.Life == life {
			return s
		}
	}
	return records.Shown{}
}
