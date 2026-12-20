package notify

import (
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// approveFor is an approval made for teams.
func approveFor(login string, teams ...githubapp.Team) githubapp.Review {
	r := approve(login)
	for _, t := range teams {
		r.Teams = append(r.Teams, t.ID)
	}
	return r
}

// approval is approveFor with an ID.
func approval(login, id string, teams ...githubapp.Team) githubapp.Review {
	r := approveFor(login, teams...)
	r.ID = id
	return r
}

// unnamed is a review as GitHub gives it before it has named the teams.
func unnamed(r githubapp.Review) githubapp.Review {
	r.Teams = nil
	return r
}

// dismissed is an open pull request whose reviews were all dismissed.
func dismissed(reviews ...githubapp.Review) githubapp.PullRequest {
	return with(func(pr *githubapp.PullRequest) {
		for _, r := range reviews {
			r.State = githubapp.ReviewDismissed
			pr.Dismissed = append(pr.Dismissed, r)
		}
	})
}

// waiting is an open pull request that lacks a review it needs, with the
// reviews.
func waiting(reviews ...githubapp.Review) githubapp.PullRequest {
	return with(func(pr *githubapp.PullRequest) { pr.Reviews = reviews })
}

// complete is an open pull request with every review it needs.
func complete(reviews ...githubapp.Review) githubapp.PullRequest {
	pr := waiting(reviews...)
	pr.ReviewDecision = githubapp.ReviewApproved
	return pr
}

func draft(pr githubapp.PullRequest) githubapp.PullRequest {
	pr.Draft = true
	return pr
}

func pushed(sha string, pr githubapp.PullRequest) githubapp.PullRequest {
	pr.HeadSHA = sha
	return pr
}

// TestApprovals runs pull requests through a series of states, each diffed
// against the record the one before left.
func TestApprovals(t *testing.T) {
	const (
		whole = records.TeamID(0)
		tst   = records.TeamID(9)
		pay   = records.TeamID(4)
	)
	alice, bob := approval("alice", "R1", testers), approval("bob", "R9", payments)
	aliceRefuses := requestChanges("alice")
	type step struct {
		name    string
		current githubapp.PullRequest
		again   []records.TeamID
	}
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"a push dismisses the only approval", []step{
			{"approved by one team", waiting(alice), nil},
			{"pushed", pushed("bbb", waiting()), []records.TeamID{tst}},
			{"the same again", pushed("bbb", waiting()), nil},
			{"pushed again", pushed("ccc", waiting()), nil},
			{"approved again", pushed("ccc", waiting(alice)), nil},
			{"pushed a third time", pushed("ddd", waiting()), []records.TeamID{tst}},
		}},
		{"a push dismisses two teams' approvals", []step{
			{"approved by one", waiting(alice), nil},
			{"approved by both", complete(alice, bob), nil},
			{"pushed", waiting(), []records.TeamID{whole, pay, tst}},
			{"one approves", waiting(bob), nil},
			{"pushed", waiting(), []records.TeamID{pay}},
		}},
		{"the dismissals are seen one at a time", []step{
			{"approved by both", complete(alice, bob), nil},
			{"one is gone", waiting(bob), []records.TeamID{whole, tst}},
			{"both are gone", waiting(), []records.TeamID{pay}},
		}},
		{"a draft and back", []step{
			{"approved", complete(alice), nil},
			{"a draft", draft(complete(alice)), nil},
			{"ready", complete(alice), nil},
			{"pushed", waiting(), []records.TeamID{whole, tst}},
			{"a draft again", draft(waiting()), nil},
			{"ready again", waiting(), nil},
		}},
		{"dismissed while a draft", []step{
			{"approved", complete(alice), nil},
			{"a draft", draft(complete(alice)), nil},
			{"pushed", draft(waiting()), nil},
			{"ready", waiting(), []records.TeamID{whole, tst}},
		}},
		{"dismissed while closed", []step{
			{"approved", complete(alice), nil},
			{"closed and dismissed", closedPR(waiting(), closedAt), nil},
			{"reopened", waiting(), []records.TeamID{whole, tst}},
		}},
		{"the reviewer asks for changes", []step{
			{"approved", complete(alice), nil},
			{"changes requested", waiting(aliceRefuses), nil},
			{"dismissed", waiting(), []records.TeamID{whole, tst}},
		}},
		{"another reviewer of the team still approves", []step{
			{"approved by two", waiting(alice, approveFor("carol", testers)), nil},
			{"one is dismissed", waiting(approveFor("carol", testers)), nil},
			{"the other too", waiting(), []records.TeamID{tst}},
		}},
		{"a dismissed approval that is not needed", []step{
			{"approved by both", complete(alice, bob), nil},
			{"one is dismissed", complete(bob), nil},
			{"the other too", waiting(), []records.TeamID{whole, pay, tst}},
		}},
		{"the teams are named only once the approval is dismissed", []step{
			{"approved", waiting(unnamed(alice)), nil},
			{"pushed", dismissed(alice), []records.TeamID{tst}},
			{"pushed again", dismissed(alice), nil},
			{"approved again", waiting(unnamed(approval("alice", "R2", testers))), nil},
			{"pushed once more", dismissed(alice, approval("alice", "R2", testers)), []records.TeamID{tst}},
		}},
		{"approved again by someone new, and the team named late", []step{
			{"approved", waiting(alice), nil},
			{"pushed", dismissed(alice), []records.TeamID{tst}},
			{"approved by another", waiting(unnamed(approval("carol", "R2", testers))), nil},
			{"pushed again", dismissed(alice, approval("carol", "R2", testers)), []records.TeamID{tst}},
		}},
		{"a request for changes is dismissed", []step{
			{"changes requested", waiting(aliceRefuses), nil},
			{"dismissed", dismissed(approval("alice", "PRR_alice", testers)), nil},
		}},
		{"GitHub names fewer teams for the second approval", []step{
			{"approved for both", waiting(approval("alice", "R1", testers, payments)), nil},
			{"pushed", waiting(), []records.TeamID{pay, tst}},
			{"approved again, no team named yet", waiting(unnamed(approval("alice", "R2"))), nil},
			{"named for one", waiting(approval("alice", "R2", payments)), nil},
			{"pushed again", waiting(), []records.TeamID{pay, tst}},
		}},
		{"an approval for another team does not give a lost one back", []step{
			{"approved for both", waiting(approval("alice", "R1", testers, payments)), nil},
			{"pushed", waiting(), []records.TeamID{pay, tst}},
			{"approved for one", waiting(approval("alice", "R2", payments)), nil},
			{"pushed again", waiting(), []records.TeamID{pay}},
		}},
		{"an approval becomes a request for changes for fewer teams", []step{
			{"approved for both", waiting(approval("alice", "R1", testers, payments)), nil},
			{"changes requested", waiting(githubapp.Review{Login: "alice", State: githubapp.ReviewChangesRequested, Teams: []int64{payments.ID}}), nil},
			{"dismissed", waiting(), []records.TeamID{pay, tst}},
		}},
		{"approved and dismissed while a draft", []step{
			{"approved", draft(complete(alice)), nil},
			{"pushed", draft(waiting()), nil},
			{"ready", waiting(), []records.TeamID{whole, tst}},
		}},
		{"reviews that name no team", []step{
			{"approved for the team", waiting(alice), nil},
			{"pushed", waiting(), []records.TeamID{tst}},
			{"approved again", waiting(approve("alice")), nil},
			{"pushed again", waiting(), []records.TeamID{tst}},
			{"approved by someone else", waiting(approve("dave")), nil},
			{"pushed once more", waiting(), nil},
		}},
		{"changes requested first, for the team", []step{
			{"changes requested", waiting(githubapp.Review{Login: "alice", State: githubapp.ReviewChangesRequested, Teams: []int64{testers.ID}}), nil},
			{"approved", waiting(approve("alice")), nil},
			{"pushed", waiting(), []records.TeamID{tst}},
		}},
		{"never approved", []step{
			{"open", waiting(), nil},
			{"pushed", pushed("bbb", waiting()), nil},
		}},
		{"merged", []step{
			{"approved", complete(alice), nil},
			{"merged", with(func(pr *githubapp.PullRequest) { pr.State = githubapp.PRMerged; pr.MergedAt = mergedAt }), nil},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rec records.PullRequest
			old := (*records.PullRequest)(nil)
			for _, s := range tc.steps {
				before := slices.Clone(rec.Approvals)
				for i := range before {
					before[i].Reviewers = slices.Clone(before[i].Reviewers)
				}
				next, _ := Diff(ref, old, s.current, Hint{})
				if got := reReviews(rec, next); !slices.Equal(got, s.again) {
					t.Errorf("%s: needed again from %v, want %v; record %+v", s.name, got, s.again, next.Approvals)
				}
				if !reflect.DeepEqual(rec.Approvals, before) {
					t.Errorf("%s: Diff changed the old record", s.name)
				}
				rec = next
				old = &rec
			}
		})
	}
}

// reReviewing returns r with its follow-up for another review set.
func reReviewing(r records.Rule, m records.Mode) records.Rule {
	r.OnReReview = m
	return r
}

// A pull request whose approvals go is followed up in the rule's mode, with
// the rule's ping wherever there is a message.
func TestReReviewModes(t *testing.T) {
	for _, team := range []bool{true, false} {
		for _, mode := range records.Modes {
			name := string(mode) + "/no team"
			text := "@S7 another review is required"
			if team {
				name, text = string(mode)+"/team", "@S7 another review is required from acme/testers"
			}
			t.Run(name, func(t *testing.T) {
				e := newEnv(t)
				e.addRule(t, pinging(reReviewing(rule(chan1, team), mode), pingGroup))
				e.deliver(t, teamed(waiting()))
				post := e.posts()[0].Ref
				e.deliver(t, complete(approveFor("alice", testers)))
				before := len(e.chat.Calls())
				e.deliver(t, waiting())
				e.deliver(t, waiting())
				e.deliver(t, pushed("bbb", waiting()))

				calls := slices.DeleteFunc(e.chat.Calls()[before:], func(c chattest.Call) bool { return c.Op == chattest.OpEdit })
				if mode == records.ModeNone {
					if len(calls) != 0 {
						t.Errorf("calls = %+v, want none", calls)
					}
					return
				}
				if len(calls) != 1 {
					t.Fatalf("calls = %+v, want one", calls)
				}
				c := calls[0]
				switch mode {
				case records.ModeEmoji:
					if c.Op != chattest.OpReact || c.Ref != post {
						t.Errorf("call %+v, want a reaction to the post", c)
					}
					if got := e.chat.Reactions(post); !slices.Equal(got, []string{"arrows_counterclockwise"}) {
						t.Errorf("reactions = %q", got)
					}
					return
				case records.ModeMessage:
					text += "  ·  " + prLineText
					if c.Op != chattest.OpPost || c.Channel != chan1 {
						t.Errorf("call %+v, want a post in C1", c)
					}
				default:
					if c.Op != chattest.OpReply || c.Ref != post || c.AlsoInChannel != (mode == records.ModeThreadChannel) {
						t.Errorf("call %+v, want a reply to the post", c)
					}
				}
				if got := lineText(c.Message.Lines[0]); got != text {
					t.Errorf("message = %q, want %q", got, text)
				}
				wantMentions(t, "the follow-up", c.Message, pingGroup)
			})
		}
	}
}

// Only the channels of the teams whose approval went are told.
func TestReReviewGoesToTheTeamsChannel(t *testing.T) {
	e := newEnv(t)
	forPayments := reReviewing(rule(chan2, false), records.ModeMessage)
	forPayments.Team = &records.RuleTeam{ID: records.TeamID(payments.ID), Name: "acme/payments"}
	e.addRule(t, reReviewing(rule(chan1, true), records.ModeMessage))
	e.addRule(t, forPayments)
	both := waiting()
	both.RequestedTeams, both.ReviewRequests = []githubapp.Team{testers, payments}, 2
	e.deliver(t, both)

	in := func(c chat.Channel) int {
		n := 0
		for _, p := range e.posts() {
			if p.Channel == c {
				n++
			}
		}
		return n - 1 // The pull request's own post.
	}
	e.deliver(t, waiting(approveFor("alice", testers)))
	e.deliver(t, pushed("bbb", waiting()))
	if a, b := in(chan1), in(chan2); a != 1 || b != 0 {
		t.Errorf("after one team's approval went: %d and %d messages, want 1 and 0", a, b)
	}
	e.deliver(t, pushed("bbb", complete(approveFor("alice", testers), approveFor("bob", payments))))
	e.deliver(t, pushed("ccc", waiting()))
	if a, b := in(chan1), in(chan2); a != 2 || b != 1 {
		t.Errorf("after both went: %d and %d messages, want 2 and 1", a, b)
	}
}

// A team is told each time its approval goes, also while the pull request as a
// whole never has every review it needs.
func TestReReviewCountsTheTeamsOwnApprovals(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, reReviewing(rule(chan1, true), records.ModeThread))
	e.deliver(t, teamed(waiting()))
	for want := 1; want <= 3; want++ {
		e.deliver(t, waiting(approveFor("alice", testers)))
		e.deliver(t, waiting())
		if got := len(e.replies()); got != want {
			t.Errorf("after approval %d went: %d replies", want, got)
		}
	}
}

// A draft is posted when it is marked ready. The post asks for the review that
// was lost meanwhile, so nothing else does. A later loss is told.
func TestNoReReviewBesideANewPost(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, pinging(reReviewing(rule(chan1, true), records.ModeMessage), pingGroup))
	e.deliver(t, teamed(draft(waiting())))
	e.deliver(t, teamed(draft(waiting(approveFor("alice", testers)))))
	e.deliver(t, teamed(draft(waiting())))
	e.deliver(t, teamed(waiting()))
	e.deliver(t, teamed(waiting()))
	if got := len(e.posts()); got != 1 {
		t.Fatalf("%d messages, want the post alone", got)
	}
	e.deliver(t, waiting(approveFor("alice", testers)))
	e.deliver(t, waiting())
	if got := len(e.posts()); got != 2 {
		t.Errorf("after the second loss: %d messages, want 2", got)
	}
}

// Marking a draft ready sends several webhooks, and each may see the lost
// approval. The one that does not make the post sends nothing either.
func TestNoReReviewBesideANewPostFromAnotherWebhook(t *testing.T) {
	for range 50 {
		e := newEnv(t)
		e.addRule(t, reReviewing(rule(chan1, true), records.ModeMessage))
		e.deliver(t, teamed(draft(waiting(approveFor("alice", testers)))))
		e.deliver(t, teamed(draft(waiting())))
		e.gh.set(teamed(waiting()))
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() { _ = e.engine.PullRequestChanged(ctx, target, Hint{}) })
		}
		wg.Wait()
		e.deliver(t, teamed(waiting()))
		if got := len(e.posts()); got != 1 {
			t.Fatalf("%d messages, want the post alone", got)
		}
	}
}

// A pull request that is newly posted in one channel still follows up its
// older post in another.
func TestReReviewWhileAnotherChannelGetsItsPost(t *testing.T) {
	e := newEnv(t)
	labelled := reReviewing(rule(chan2, true), records.ModeMessage)
	labelled.RequireLabels = []string{"bug"}
	e.addRule(t, reReviewing(rule(chan1, true), records.ModeMessage))
	e.addRule(t, labelled)
	e.deliver(t, teamed(waiting()))
	e.deliver(t, teamed(waiting(approveFor("alice", testers))))
	e.deliver(t, labels(teamed(waiting()), "bug"))
	in := map[chat.Channel]int{}
	for _, p := range e.posts() {
		in[p.Channel]++
	}
	if in[chan1] != 2 || in[chan2] != 1 {
		t.Errorf("%d and %d messages, want the post and the follow-up in one, and the post in the other", in[chan1], in[chan2])
	}
}

// A post made while the team's approval stands asks for no review, so losing
// the approval is told.
func TestReReviewOfAPostMadeWhileApproved(t *testing.T) {
	e := newEnv(t)
	labelled := reReviewing(rule(chan1, true), records.ModeMessage)
	labelled.RequireLabels = []string{"bug"}
	e.addRule(t, labelled)
	e.deliver(t, teamed(waiting()))
	e.deliver(t, waiting(approveFor("alice", testers)))
	e.deliver(t, labels(waiting(approveFor("alice", testers)), "bug"))
	if got := len(e.posts()); got != 1 {
		t.Fatalf("%d messages, want the post", got)
	}
	e.deliver(t, labels(waiting(), "bug"))
	if got := len(e.posts()); got != 2 {
		t.Errorf("after the approval went: %d messages, want 2", got)
	}
}

// Another webhook rewrites the post's record while the post is being sent. The
// record must still say which review the post asks for.
func TestAPostWhoseRecordWasRewrittenKeepsItsReview(t *testing.T) {
	hook := &beforePut{key: "posts/7/100/5/C1"}
	e := newEnvOver(t, store.NewMemory(), func(s store.Store) store.Store {
		hook.Store = s
		return hook
	})
	e.addRule(t, reReviewing(rule(chan1, true), records.ModeMessage))
	e.deliver(t, teamed(draft(waiting(approveFor("alice", testers)))))
	e.deliver(t, teamed(draft(waiting())))
	hook.f = func() {
		p, _ := e.post(t, chan1)
		if _, err := e.db.PutPost(ctx, p); err != nil {
			t.Error(err)
		}
	}
	e.deliver(t, teamed(waiting()))
	if p, _ := e.post(t, chan1); p.Seq != 1 || p.Ref == "" {
		t.Errorf("the post's record is %+v, want its message and the count 1", p)
	}
}

// Webhooks about one push that arrive at once send one message.
func TestReReviewsAtOnceSendOnce(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, reReviewing(rule(chan1, true), records.ModeThread))
	e.deliver(t, teamed(waiting()))
	e.deliver(t, waiting(approveFor("alice", testers)))
	e.gh.set(pushed("bbb", waiting()))
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			// One that loses every race is redelivered, as below.
			_ = e.engine.PullRequestChanged(ctx, target, Hint{})
		})
	}
	wg.Wait()
	e.deliver(t, pushed("bbb", waiting()))
	if got := len(e.replies()); got != 1 {
		t.Errorf("%d replies, want 1", got)
	}
}

// A message that fails is sent by the redelivery.
func TestAReReviewThatFailsIsSentByTheRedelivery(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, reReviewing(rule(chan1, true), records.ModeThread))
	e.deliver(t, teamed(waiting()))
	e.deliver(t, waiting(approveFor("alice", testers)))
	e.chat.Fail(chattest.ErrRetryable)
	e.gh.set(waiting())
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("PullRequestChanged = %v, want the reply's error", err)
	}
	e.chat.Fail(nil)
	e.deliver(t, waiting())
	e.deliver(t, waiting())
	if got := len(e.replies()); got != 1 {
		t.Errorf("%d replies, want 1", got)
	}
}
