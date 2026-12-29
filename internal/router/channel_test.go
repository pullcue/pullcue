// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package router

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// channelBench is a bench whose author has not linked, so that only channels
// are told.
func channelBench(t *testing.T) *bench {
	b := newBench(t)
	b.in.Author = Author{}
	return b
}

func TestTheFirstPostInAChannel(t *testing.T) {
	const post = "C1 needs_review post"
	b := channelBench(t)
	b.rule("C1", 9, func(r *records.Rule) { r.RequireLabels = []string{"backend"} })
	b.steps([]step{
		{name: "opened as a draft", gh: draft(labelled(waiting(), "backend"))},
		{name: "ready, with no team requested", gh: labelled(waiting(), "backend")},
		{name: "the team requested, without the label", gh: requested(waiting(), testers)},
		{name: "the label added", gh: labelled(waiting(), "backend"), want: []string{post}},
		{name: "another label", gh: labelled(waiting(), "backend", "x")},
		{name: "the label removed", gh: waiting()},
		{name: "merged: a post keeps its follow-ups", gh: mergedPR(waiting()), want: []string{"C1 merged merged"}},
	})

	b = channelBench(t)
	b.rule("C1", 9, nil)
	b.steps([]step{
		{name: "a review that a team was asked for and gave", gh: waiting(approve("alice")),
			change: func(in *Input) { in.RequestedTeam = 9 }, want: []string{post}},
	})

	// The webhook names the team, but by the time the pull request is read a
	// member has reviewed for it and GitHub has removed the request.
	b = channelBench(t)
	b.rule("C1", 9, nil)
	b.steps([]step{
		{name: "opened", gh: waiting()},
		{name: "a team was asked, and a member has reviewed", gh: waiting(githubapp.Review{ReviewerID: 11, Login: "alice", State: "COMMENTED"}),
			change: func(in *Input) { in.RequestedTeam = 9 }, want: []string{post}},
	})

	b = channelBench(t)
	b.rule("C1", 0, nil)
	b.steps([]step{{name: "first seen closed", gh: closedPR(waiting(), closedAt)}, {name: "reopened", gh: waiting()},
		{name: "labelled", gh: labelled(waiting(), "x"), want: []string{post}}})

	b = channelBench(t)
	b.steps([]step{{name: "opened", gh: waiting()}})
	b.rule("C1", 0, nil)
	b.steps([]step{
		{name: "a push, after the rule was added", gh: pushed("bbb", waiting())},
		{name: "a person requested", gh: with(func(pr *githubapp.PullRequest) { pr.HeadSHA, pr.ReviewRequests = "bbb", 1 }), want: []string{post}},
	})
}

func TestOnePostForEachChannel(t *testing.T) {
	b := channelBench(t)
	b.rule("C1", 9, nil)
	b.rule("C1", 0, nil)
	b.rule("C2", 0, nil)
	b.rule("C3", 0, func(r *records.Rule) { r.Repositories = []records.RuleRepository{{ID: 200, Name: "acme/web"}} })
	gh := waiting()
	b.pass(&gh, nil)
	want := []records.PRChannel{
		{Delivery: slack, Channel: "C1", Rule: 2, Matched: true, Queued: start},
		{Delivery: slack, Channel: "C2", Rule: 3, Matched: true, Queued: start},
	}
	if got := b.record().Channels; !reflect.DeepEqual(got, want) {
		t.Errorf("channels %+v, want %+v", got, want)
	}
	// The first rule matches as well once its team is requested. The channel
	// has its post, so the rule that posted goes on deciding.
	b.steps([]step{{name: "the team requested", gh: requested(waiting(), testers)}})
	if got := b.record().Channels; !reflect.DeepEqual(got, want) {
		t.Errorf("channels %+v, want %+v", got, want)
	}
}

// A first post that was refused, or that waited too long in the queue, is asked
// for again each time the rules are tested and match.
func TestAFirstPostThatWasNeverMade(t *testing.T) {
	const post = "C1 needs_review post"
	b := channelBench(t)
	b.stuck = true
	b.rule("C1", 0, func(r *records.Rule) { r.RequireLabels = []string{"backend"} })
	b.rule("C1", 9, nil)
	matched := func(name string, rule int, want bool) {
		t.Helper()
		if c := b.record().Channels[0]; c.Rule != rule || c.Matched != want {
			t.Errorf("%s: rule %d, matched %v; want rule %d, matched %v", name, c.Rule, c.Matched, rule, want)
		}
	}
	b.steps([]step{
		{name: "opened", gh: labelled(waiting(), "backend"), want: []string{post}},
		{name: "a push, which tests no rule", gh: pushed("bbb", labelled(waiting(), "backend"))},
		{name: "a label added", gh: pushed("bbb", labelled(waiting(), "backend", "x")), want: []string{post}},
		{name: "a follow-up is queued all the same", gh: pushed("bbb", labelled(complete(approve("alice")), "backend", "x")),
			want: []string{"C1 approved approved/0/1"}},
	})
	matched("while it matches", 1, true)
	b.steps([]step{{name: "the label removed", gh: pushed("bbb", labelled(complete(approve("alice")), "x"))}})
	matched("the label removed", 1, false)
	b.steps([]step{{name: "a push", gh: pushed("ccc", labelled(complete(approve("alice")), "x"))}})
	matched("a push tests no rule", 1, false)
	b.steps([]step{{name: "another rule for the channel matches", gh: pushed("ccc", labelled(requested(complete(approve("alice")), testers), "x")), want: []string{post}}})
	matched("another rule matches", 2, true)

	b.stuck = false
	b.steps([]step{
		{name: "the post is made at last", gh: pushed("ccc", labelled(requested(complete(approve("alice")), testers), "y")), want: []string{post}},
		{name: "and not asked for again", gh: pushed("ccc", labelled(requested(complete(approve("alice")), testers), "z"))},
	})
}

func TestTheWaitForLabels(t *testing.T) {
	const post = "C1 needs_review post"
	opened := waiting()
	opened.ReadyAt = start.Add(-10 * time.Second)
	until := opened.ReadyAt.Add(LabelsWait)
	at := func(when time.Time) func(*Input) { return func(in *Input) { in.Now = when } }
	over := func(in *Input) { in.Now, in.Happened, in.LabelsWaited = until, until, true }
	skips := func(r *records.Rule) { r.ExcludeLabels = []string{"wip"} }

	b := channelBench(t)
	b.rule("C1", 0, skips)
	b.rule("C1", 0, nil)
	b.rule("C2", 0, nil)
	b.steps([]step{{name: "opened: the first rule for a channel decides, so it waits", gh: opened, change: at(start), want: []string{"C2 needs_review post"}}})
	want := records.Wait{PR: ref, Repository: "acme/api", Until: until}
	if b.last.Wait == nil || *b.last.Wait != want {
		t.Errorf("wait %+v, want %+v", b.last.Wait, want)
	}
	if got := len(b.record().Channels); got != 1 {
		t.Errorf("%d channels in the record, want 1: a rule that waits has not matched", got)
	}
	b.steps([]step{
		{name: "a label meanwhile", gh: labelled(opened, "x"), change: at(start.Add(20 * time.Second))},
		{name: "the wait is over", gh: labelled(opened, "x"), change: over, want: []string{post}},
	})
	if b.last.Wait != nil {
		t.Errorf("wait %+v, want none", b.last.Wait)
	}
	if e := b.last.Record.Owed[0]; !e.Happened.Equal(until) || e.Rule != 1 {
		t.Errorf("the entry happened at %v under the rule %d, want %v and 1", e.Happened, e.Rule, until)
	}

	for _, tc := range []struct {
		name string
		gh   githubapp.PullRequest
	}{
		{"labelled by then", labelled(opened, "WIP")},
		{"a draft by then", draft(opened)},
		{"merged by then", mergedPR(opened)},
	} {
		b := channelBench(t)
		b.rule("C1", 0, skips)
		b.steps([]step{{name: tc.name + ": opened", gh: opened, change: at(start)}, {name: tc.name, gh: tc.gh, change: over}})
	}

	// A pull request marked ready again while its first post waits in the queue
	// waits for its labels again, and the post with it.
	b = channelBench(t)
	b.stuck = true
	b.rule("C1", 0, skips)
	again := opened
	again.ReadyAt = until.Add(time.Hour)
	b.steps([]step{
		{name: "posted after the wait", gh: opened, change: over, want: []string{post}},
		{name: "a draft", gh: draft(opened), want: []string{"C1 changed"}},
		{name: "ready", gh: again, change: at(again.ReadyAt), want: []string{"C1 changed"}},
	})
	if c := b.record().Channels[0]; c.Matched || b.last.Wait == nil {
		t.Errorf("matched %v, wait %+v; want a wait and no match", c.Matched, b.last.Wait)
	}
}

func TestFollowUpsToATeamsChannel(t *testing.T) {
	alice, bob := approval("alice", "R1", testers), approval("bob", "R2", payments)
	b := channelBench(t)
	b.rule("C1", 9, nil)
	b.rule("C2", 4, nil)
	b.rule("C3", 0, nil)
	b.steps([]step{
		{name: "opened", gh: requested(waiting(), testers, payments),
			want: []string{"C1 needs_review post", "C2 needs_review post", "C3 needs_review post"}},
		{name: "one team approves", gh: waiting(alice), want: []string{"C1 approved approved/9/1"}},
		{name: "a second approver of the team", gh: waiting(alice, approval("carol", "R3", testers))},
		{name: "the other approves", gh: complete(alice, bob), want: []string{"C2 approved approved/4/1", "C3 approved approved/0/1"}},
		{name: "a push dismisses both", gh: pushed("bbb", waiting()),
			want: []string{"C1 review_again again/9/1", "C2 review_again again/4/1", "C3 review_again again/0/1"}},
		{name: "another push", gh: pushed("ccc", waiting())},
		{name: "one approves again", gh: pushed("ccc", waiting(alice)), want: []string{"C1 approved approved/9/2"}},
		{name: "every review it needs, without the other team", gh: pushed("ccc", complete(alice, approve("dave"))),
			want: []string{"C2 approved approved/0/2", "C3 approved approved/0/2"}},
		{name: "the other team after all", gh: pushed("ccc", complete(alice, approve("dave"), bob)), want: []string{"C2 approved approved/4/2"}},
		{name: "merged", gh: mergedPR(pushed("ccc", complete(alice, approve("dave"), bob))),
			want: []string{"C1 merged merged", "C2 merged merged", "C3 merged merged"}},
	})
}

func TestFollowUpsInOtherCases(t *testing.T) {
	alice := approval("alice", "R1", testers)
	asks := approve("alice")
	asks.State, asks.ID = githubapp.ReviewChangesRequested, "R5"
	b := channelBench(t)
	b.rule("C1", 9, nil)
	b.steps([]step{
		{name: "opened with the approval it needs", gh: requested(complete(alice), testers), want: []string{"C1 needs_review post", "C1 approved approved/9/1"}},
		{name: "the reviewer asks for changes instead", gh: refused(asks), want: []string{"C1 changed"}},
		{name: "approved again", gh: complete(alice), want: []string{"C1 approved approved/9/2"}},
		{name: "a draft", gh: draft(complete(alice)), want: []string{"C1 changed"}},
		// The channel has been told of this approval, which its key says.
		{name: "ready", gh: complete(alice), want: []string{"C1 approved approved/9/2"}},
		{name: "a draft again", gh: draft(complete(alice)), want: []string{"C1 changed"}},
		{name: "a push dismisses it", gh: draft(waiting())},
		{name: "ready without it", gh: waiting(), want: []string{"C1 review_again again/9/2"}},
		{name: "closed", gh: closedPR(waiting(), closedAt), want: []string{"C1 closed closed/1797516000"}},
		{name: "reopened", gh: waiting(), want: []string{"C1 changed"}},
		{name: "closed again", gh: closedPR(waiting(), closedAt.Add(time.Hour)), want: []string{"C1 closed closed/1797519600"}},
	})
}

func TestTheApproversInTheRecord(t *testing.T) {
	b := newBench(t)
	gh := complete(approval("alice", "R1", testers), approval("bob", "R2", payments), approval("carol", "R3", testers))
	b.pass(&gh, nil)
	pr := b.record()
	if got, want := pr.Approval(9).ApproverLogins(), []string{"alice", "carol"}; !slices.Equal(got, want) {
		t.Errorf("the team's approvers %q, want %q", got, want)
	}
	if got, want := pr.Approvers, []string{"alice", "bob", "carol"}; !slices.Equal(got, want) {
		t.Errorf("approvers %q, want %q", got, want)
	}
	if a := pr.Approval(0); a.State != records.ApprovalGiven || len(a.ApproverLogins()) != 0 {
		t.Errorf("the whole approval is %s, by %q; want it given, with the approvers only in the record", a.State, a.ApproverLogins())
	}
	gh = waiting(approval("bob", "R2", payments))
	b.pass(&gh, nil)
	if got := b.record().Approval(9).ApproverLogins(); len(got) != 0 {
		t.Errorf("approvers %q of an approval that is gone, want none", got)
	}
}

// GitHub names other teams for a reviewer's later review. The approval stands for
// as long as they approve, and they stay named until somebody else approves for
// the team.
func TestTheApproversOfAnApprovalThatStands(t *testing.T) {
	b := newBench(t)
	for _, s := range []struct {
		name string
		gh   githubapp.PullRequest
		want []string
	}{
		{"approved for the team", waiting(approval("alice", "R1", testers)), []string{"alice"}},
		{"approved again, for another team alone", waiting(approval("alice", "R2", payments)), []string{"alice"}},
		{"seen again", waiting(approval("alice", "R2", payments), approve("dave")), []string{"alice"}},
		{"approved again, with no team named yet", waiting(unnamed(approval("alice", "R3"))), []string{"alice"}},
		{"another of the team", waiting(approval("alice", "R2", payments), approval("carol", "R4", testers)), []string{"carol"}},
		{"only the other", waiting(approval("carol", "R4", testers)), []string{"carol"}},
		{"the first again, with no team named yet", waiting(unnamed(approval("alice", "R5")), approval("carol", "R4", testers)), []string{"alice", "carol"}},
	} {
		b.pass(&s.gh, nil)
		if a := b.record().Approval(9); a.State != records.ApprovalGiven || !slices.Equal(a.ApproverLogins(), s.want) {
			t.Errorf("%s: %s, by %q; want it given, by %q", s.name, a.State, a.ApproverLogins(), s.want)
		}
	}

	// The first approval was dismissed before GitHub had named its team, and the
	// second names another. The approval stands, and nobody is known to have
	// given it for the team.
	b = newBench(t)
	gh := waiting(unnamed(approval("alice", "R1")))
	b.pass(&gh, nil)
	gh = waiting(approval("alice", "R2", payments))
	gh.Dismissed = []githubapp.Review{{ID: "R1", ReviewerID: 11, Login: "alice", State: githubapp.ReviewDismissed, Teams: []int64{testers.ID}}}
	b.pass(&gh, nil)
	if a := b.record().Approval(9); a.State != records.ApprovalGiven || len(a.ApproverLogins()) != 0 {
		t.Errorf("a dismissed approval: %s, by %q; want it given, by nobody named", a.State, a.ApproverLogins())
	}
}

// A reviewer who approves for another team alone is not named as an approver of
// the team, although they have reviewed for it before, once another's approval
// stands for it.
func TestAnApproverOfAnotherTeamIsNotNamed(t *testing.T) {
	alice, carol := approval("alice", "R3", testers), approval("carol", "R2", payments)
	asked := changesReview("carol", "R1")
	asked.Teams = []int64{testers.ID, payments.ID}
	for _, tc := range []struct {
		name   string
		before []githubapp.PullRequest
		seq    int
	}{
		{"approved for both, and dismissed", []githubapp.PullRequest{waiting(approval("carol", "R1", testers, payments)), pushed("bbb", waiting())}, 2},
		{"asked for changes for both", []githubapp.PullRequest{refused(asked)}, 1},
	} {
		for order, reviews := range map[string][]githubapp.Review{"carol first": {carol, alice}, "alice first": {alice, carol}} {
			t.Run(tc.name+", "+order, func(t *testing.T) {
				b := newBench(t)
				for _, gh := range tc.before {
					b.pass(&gh, nil)
				}
				gh := pushed("bbb", waiting(reviews...))
				b.pass(&gh, nil)
				check := func(name string) {
					t.Helper()
					if a := b.record().Approval(9); a.State != records.ApprovalGiven || a.Seq != tc.seq || !slices.Equal(a.ApproverLogins(), []string{"alice"}) {
						t.Errorf("%s: %s %d, by %q; want it given, %d, by alice", name, a.State, a.Seq, a.ApproverLogins(), tc.seq)
					}
				}
				check("approved")
				b.pass(&gh, nil)
				check("the same again")
			})
		}
	}
}

// Carol approved for the team before a push, and approves for another after it.
// Whatever GitHub had said by an earlier pass, she is not named once somebody
// approves for the team.
func TestAProvisionalApproverIsNotKept(t *testing.T) {
	carol := approval("carol", "R2", payments)
	alice, bob := approval("alice", "R3", testers), approval("bob", "R4", testers)
	for _, tc := range []struct {
		name  string
		after []githubapp.PullRequest
		want  string
	}{
		{"her teams were not named yet", []githubapp.PullRequest{draft(waiting(alice)), draft(waiting(alice, unnamed(carol))),
			draft(waiting(alice, carol)), waiting(alice, carol)}, "alice"},
		{"only she approved for a while", []githubapp.PullRequest{draft(waiting(carol, alice)), draft(waiting(carol)),
			draft(waiting(carol, bob)), waiting(carol, bob)}, "bob"},
	} {
		b := newBench(t)
		for _, gh := range append([]githubapp.PullRequest{waiting(approval("carol", "R1", testers, payments)), waiting(), draft(waiting())}, tc.after...) {
			b.pass(&gh, nil)
		}
		if a := b.record().Approval(9); a.State != records.ApprovalGiven || !slices.Equal(a.ApproverLogins(), []string{tc.want}) {
			t.Errorf("%s: %s, by %q; want it given, by %s", tc.name, a.State, a.ApproverLogins(), tc.want)
		}
	}
}

// An approver whose account has been deleted has no login to name.
func TestAnApproverWithNoLogin(t *testing.T) {
	b := newBench(t)
	gh := waiting(approval("", "R1", testers))
	b.pass(&gh, nil)
	if a := b.record().Approval(9); a.State != records.ApprovalGiven || len(a.ApproverLogins()) != 0 {
		t.Errorf("alone: %s, by %q; want it given, by nobody named", a.State, a.ApproverLogins())
	}
	gh = waiting(approval("", "R1", testers), approval("alice", "R2", testers))
	b.pass(&gh, nil)
	if got := b.record().Approval(9).ApproverLogins(); !slices.Equal(got, []string{"alice"}) {
		t.Errorf("with another: approvers %q, want alice", got)
	}

	// Alice approves for another team since, and the one with no login for this.
	gh = waiting(approval("", "R1", testers), approval("alice", "R5", payments))
	b.pass(&gh, nil)
	if got := b.record().Approval(9).ApproverLogins(); len(got) != 0 {
		t.Errorf("with one named before: approvers %q, want nobody named", got)
	}

	// Carol asked for changes for the team, and approves for another alone.
	b = newBench(t)
	asked := changesReview("carol", "R3")
	asked.Teams = []int64{testers.ID, payments.ID}
	gh = refused(asked)
	b.pass(&gh, nil)
	gh = waiting(approval("carol", "R4", payments), approval("", "R1", testers))
	for range 2 {
		b.pass(&gh, nil)
		if got := b.record().Approval(9).ApproverLogins(); len(got) != 0 {
			t.Errorf("with a reviewer who approves for another team: approvers %q, want nobody named", got)
		}
	}
}

// A pass can read what a channel has been shown just before its post is made,
// and save another rule for it. The rule that posted decides all the same.
func TestTheRuleThatPostedDecides(t *testing.T) {
	b := channelBench(t)
	b.stuck = true
	b.rule("C1", 9, nil)
	b.rule("C1", 0, nil)
	b.steps([]step{
		{name: "opened", gh: waiting(), want: []string{"C1 needs_review post"}},
		{name: "the team requested", gh: requested(waiting(), testers), want: []string{"C1 needs_review post"}},
	})
	if got := b.record().Channels[0].Rule; got != 1 {
		t.Fatalf("the record names the rule %d, want 1", got)
	}
	b.in.Shown = []records.Shown{{PR: ref, Delivery: slack, Destination: "C1", Life: "life1", Told: []string{"post"}, State: records.PostOpen, Rule: 2}}
	alice := approval("alice", "R1", testers)
	b.steps([]step{
		{name: "the team approves, which its rule alone tells", gh: waiting(alice)},
		{name: "every review it needs", gh: complete(alice, approve("dave")), want: []string{"C1 approved approved/0/1"}},
	})
	for _, e := range b.last.Record.Owed {
		if e.Rule != 2 {
			t.Errorf("the entry is for the rule %d, want 2", e.Rule)
		}
	}
	b.steps([]step{
		{name: "a label, which tests the rules", gh: labelled(complete(alice, approve("dave")), "x")},
		{name: "merged", gh: mergedPR(complete(alice)), want: []string{"C1 merged merged"}},
	})
	if c := b.record().Channels[0]; c.Rule != 2 || b.last.Record.Owed[0].Rule != 2 {
		t.Errorf("the record names the rule %d and the entry %d, want 2", c.Rule, b.last.Record.Owed[0].Rule)
	}
}

func TestADeletedRuleIsToldNothing(t *testing.T) {
	b := channelBench(t)
	b.rule("C1", 0, nil)
	b.steps([]step{{name: "opened", gh: waiting(), want: []string{"C1 needs_review post"}}})
	b.in.Rules = nil
	b.steps([]step{{name: "approved", gh: complete(approve("alice"))}, {name: "merged", gh: mergedPR(complete(approve("alice")))}})
}

func TestBringingAPostUpToDate(t *testing.T) {
	post := func(state records.PostState) records.Shown {
		return records.Shown{PR: ref, Delivery: slack, Destination: "C1", Life: "life1", Told: []string{"post"}, State: state, Rule: 1}
	}
	of := func(life string) records.Shown {
		s := post(records.PostUnknown)
		s.Life = life
		return s
	}
	for _, tc := range []struct {
		name  string
		shown records.Shown
		after time.Duration
		want  []string
	}{
		{"shows the state", post(records.PostOpen), time.Hour, nil},
		{"shows another", post(records.PostApproved), 10 * time.Minute, []string{"C1 changed"}},
		{"shows another, just after an entry", post(records.PostApproved), 10*time.Minute - time.Millisecond, nil},
		{"not known", post(records.PostUnknown), 10 * time.Minute, []string{"C1 changed"}},
		{"in another message than a post", post(""), time.Hour, nil},
		{"not posted", records.Shown{}, time.Hour, nil},
		{"of an earlier record", of("life0"), time.Hour, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := channelBench(t)
			b.stuck = true
			b.rule("C1", 0, nil)
			b.steps([]step{{name: "opened", gh: waiting(), want: []string{"C1 needs_review post"}}})
			b.in.Shown = []records.Shown{tc.shown}
			later := func(in *Input) { in.Now = start.Add(tc.after) }
			b.steps([]step{{name: "a push", gh: pushed("bbb", waiting()), change: later, want: tc.want}})
			queued := start
			if tc.want != nil {
				queued = start.Add(tc.after)
			}
			if got := b.record().Channels[0].Queued; !got.Equal(queued) {
				t.Errorf("last queued at %v, want %v", got, queued)
			}
			if tc.want == nil {
				return
			}
			b.steps([]step{
				{name: "a push a minute later", gh: pushed("ccc", waiting())},
				{name: "a change of state meanwhile", gh: pushed("ccc", draft(waiting())), want: []string{"C1 changed"}},
			})
		})
	}
}

// A pull request that a channel was shown only in another message is told of its
// follow-ups, and its state alone changes nothing there.
func TestAPullRequestWithNoPostOfItsOwn(t *testing.T) {
	b := channelBench(t)
	b.stuck = true
	b.rule("C1", 0, nil)
	b.steps([]step{{name: "opened", gh: waiting(), want: []string{"C1 needs_review post"}}})
	b.in.Shown = []records.Shown{{PR: ref, Delivery: slack, Destination: "C1", Life: "life1", Told: []string{"post"}, Rule: 1}}
	b.steps([]step{
		{name: "labelled", gh: labelled(waiting(), "x")},
		{name: "a draft", gh: draft(waiting())},
		{name: "approved", gh: complete(approve("alice")), want: []string{"C1 approved approved/0/1"}},
	})
}

func TestWaitsForTeams(t *testing.T) {
	rule := func(number int, team records.TeamID) records.Rule {
		return records.Rule{Number: number, Team: &records.RuleTeam{ID: team}, Channel: chat.Channel{ID: "C1"}}
	}
	old := *recorded(func(pr *records.PullRequest) {
		pr.Teams = []records.TeamID{9}
		pr.Channels = []records.PRChannel{{Delivery: slack, Channel: "C1", Rule: 2}}
	})
	old.Life = "life1"
	unposted := old
	unposted.Channels = nil
	noID := old
	noID.Teams = []records.TeamID{0}
	posted := func(rule int, life string) []records.Shown {
		return []records.Shown{{Delivery: slack, Destination: "C1", Life: life, Told: []string{"post"}, Rule: rule}}
	}
	for _, tc := range []struct {
		name  string
		old   records.PullRequest
		gh    githubapp.PullRequest
		rule  records.Rule
		want  bool
		shown []records.Shown
	}{
		{"another rule posted", old, waiting(approve("alice")), rule(2, 9), false, posted(1, "life1")},
		{"this rule posted, and the record has another", old, waiting(approve("alice")), rule(1, 9), true, posted(1, "life1")},
		{"another rule posted an earlier record's", old, waiting(approve("alice")), rule(2, 9), true, posted(1, "life0")},
		{"an approval with no team named", old, waiting(approve("alice")), rule(2, 9), true, nil},
		{"the team is named", old, waiting(approveFor("alice", testers)), rule(2, 9), false, nil},
		{"no approval", old, waiting(), rule(2, 9), false, nil},
		{"the rule names another team", old, waiting(approve("alice")), rule(2, 4), false, nil},
		{"the rule names no team, and a team has no ID", noID, waiting(approve("alice")), records.Rule{Number: 2}, false, nil},
		{"an enterprise owns the team", old, waiting(approve("alice")), records.Rule{Number: 2,
			Team: &records.RuleTeam{ID: 9, Name: "acme/ent:payments"}, Channel: chat.Channel{ID: "C1"}}, false, nil},
		{"the rule names no team", old, waiting(approve("alice")), records.Rule{Number: 2}, false, nil},
		{"another rule names the team", old, waiting(approve("alice")), rule(3, 9), false, nil},
		{"no channel", unposted, waiting(approve("alice")), rule(2, 9), false, nil},
	} {
		if got := WaitsForTeams(tc.old, tc.gh, []records.Rule{tc.rule}, tc.shown); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestStateFor(t *testing.T) {
	given := []records.Approval{{Team: 9, State: records.ApprovalGiven, Seq: 1}}
	for _, tc := range []struct {
		name string
		pr   records.PullRequest
		team records.TeamID
		want records.PostState
	}{
		{"waits for review", records.PullRequest{State: records.PROpen}, 0, records.PostOpen},
		{"a draft", records.PullRequest{State: records.PROpen, Draft: true}, 0, records.PostDraft},
		{"a draft that the team approved", records.PullRequest{State: records.PROpen, Draft: true, Approvals: given}, 9, records.PostDraft},
		{"approved", records.PullRequest{State: records.PROpen, Approved: true}, 9, records.PostApproved},
		{"approved by the team", records.PullRequest{State: records.PROpen, Approvals: given}, 9, records.PostApproved},
		{"approved by another team", records.PullRequest{State: records.PROpen, Approvals: given}, 4, records.PostOpen},
		{"merged", records.PullRequest{State: records.PRMerged, Approved: true}, 0, records.PostMerged},
		{"a draft that was closed", records.PullRequest{State: records.PRClosed, Draft: true}, 0, records.PostClosed},
	} {
		if got := StateFor(tc.pr, tc.team); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
