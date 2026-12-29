// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

// The rules of the tests of what an entry is worth.
const (
	plain   = 1 // names no team
	teams   = 2 // names the team
	gone    = 3 // has been deleted
	another = 4 // names another repository
)

func approval(team records.TeamID, state records.ApprovalState, seq int) records.Approval {
	return records.Approval{Team: team, State: state, Seq: seq}
}

// TestChannelEntry checks what a channel's entry is worth, and under which rule.
func TestChannelEntry(t *testing.T) {
	closed := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	given, again := records.ApprovalGiven, records.ApprovalNeededAgain
	posted := []string{records.PostKey}
	matched := func(pr *records.PullRequest) {
		pr.Channels = []records.PRChannel{{Delivery: fake, Channel: channel, Rule: plain, Matched: true}}
	}
	for _, tt := range []struct {
		name  string
		entry records.Entry
		pr    func(pr *records.PullRequest)
		// told and rule are what the channel's record holds.
		told []string
		rule int

		level Level
		why   string
		// under is the rule that decides, if it is not the entry's.
		under int
	}{
		{name: "a first post", entry: records.Entry{Event: records.EventNeedsReview, Key: "post", Rule: plain}, pr: matched, level: Tell},
		{name: "a first post of a draft", entry: records.Entry{Event: records.EventNeedsReview, Key: "post", Rule: plain},
			pr: func(pr *records.PullRequest) { matched(pr); pr.Draft = true }, level: UpdateOnly, why: whyUntrue},
		{name: "a first post of a merged pull request", entry: records.Entry{Event: records.EventNeedsReview, Key: "post", Rule: plain},
			pr: func(pr *records.PullRequest) { matched(pr); pr.State = records.PRMerged }, level: UpdateOnly, why: whyUntrue},
		{name: "a first post that no rule matches any more", entry: records.Entry{Event: records.EventNeedsReview, Key: "post", Rule: plain},
			pr:    func(pr *records.PullRequest) { matched(pr); pr.Channels[0].Matched = false },
			level: Nothing, why: whyUnmatched},
		{name: "a first post that another rule decides", entry: records.Entry{Event: records.EventNeedsReview, Key: "post", Rule: teams}, pr: matched,
			level: Nothing, why: whyUnmatched},
		{name: "a first post of a rule that left the repository", entry: records.Entry{Event: records.EventNeedsReview, Key: "post", Rule: another},
			pr:    func(pr *records.PullRequest) { matched(pr); pr.Channels[0].Rule = another },
			level: Nothing, why: whyUnmatched},
		{name: "a first post when there is one", entry: records.Entry{Event: records.EventNeedsReview, Key: "post", Rule: teams}, told: posted, rule: plain,
			level: UpdateOnly, why: whyTold, under: plain},
		{name: "a rule that has gone", entry: records.Entry{Event: records.EventMerged, Key: "merged", Rule: gone}, level: Nothing, why: whyRule},
		{name: "the rule of the post has gone", entry: records.Entry{Event: records.EventMerged, Key: "merged", Rule: plain}, told: posted, rule: gone,
			level: Nothing, why: whyRule},
		{name: "the entry's rule has gone and the post's has not", entry: records.Entry{Event: records.EventMerged, Key: "merged", Rule: gone}, told: posted, rule: plain,
			level: Tell, under: plain},

		{name: "approved as a whole", entry: records.Entry{Event: records.EventApproved, Key: "approved/0/2", Rule: plain},
			pr: func(pr *records.PullRequest) { pr.Approved, pr.ApprovalSeq = true, 2 }, level: Tell},
		{name: "approved once more since", entry: records.Entry{Event: records.EventApproved, Key: "approved/0/1", Rule: plain},
			pr: func(pr *records.PullRequest) { pr.Approved, pr.ApprovalSeq = true, 2 }, level: UpdateOnly, why: whyUntrue},
		{name: "the approval was lost", entry: records.Entry{Event: records.EventApproved, Key: "approved/0/2", Rule: plain},
			pr: func(pr *records.PullRequest) { pr.ApprovalSeq = 2 }, level: UpdateOnly, why: whyUntrue},
		{name: "approved by the team", entry: records.Entry{Event: records.EventApproved, Key: "approved/9/1", Rule: teams},
			pr: func(pr *records.PullRequest) { pr.Approvals = []records.Approval{approval(team, given, 1)} }, level: Tell},
		{name: "approved by the team and told", entry: records.Entry{Event: records.EventApproved, Key: "approved/9/1", Rule: teams}, told: []string{"post", "approved/9/1"}, rule: teams,
			pr: func(pr *records.PullRequest) { pr.Approvals = []records.Approval{approval(team, given, 1)} }, level: UpdateOnly, why: whyTold},
		{name: "approved by a team that the post's rule does not name", entry: records.Entry{Event: records.EventApproved, Key: "approved/9/1", Rule: teams}, told: posted, rule: plain,
			pr:    func(pr *records.PullRequest) { pr.Approvals = []records.Approval{approval(team, given, 1)} },
			level: UpdateOnly, why: whyUntrue, under: plain},
		{name: "approved and merged since", entry: records.Entry{Event: records.EventApproved, Key: "approved/0/1", Rule: plain},
			pr: func(pr *records.PullRequest) { pr.Approved, pr.ApprovalSeq, pr.State = true, 1, records.PRMerged }, level: UpdateOnly, why: whyUntrue},

		{name: "another review is needed", entry: records.Entry{Event: records.EventReviewAgain, Key: "again/0/1", Rule: plain},
			pr: func(pr *records.PullRequest) { pr.Approvals = []records.Approval{approval(0, again, 1)} }, level: Tell},
		{name: "the team's review is needed again", entry: records.Entry{Event: records.EventReviewAgain, Key: "again/9/1", Rule: teams},
			pr: func(pr *records.PullRequest) { pr.Approvals = []records.Approval{approval(team, again, 1)} }, level: Tell},
		{name: "it was given again", entry: records.Entry{Event: records.EventReviewAgain, Key: "again/9/1", Rule: teams},
			pr: func(pr *records.PullRequest) { pr.Approvals = []records.Approval{approval(team, given, 2)} }, level: UpdateOnly, why: whyUntrue},
		{name: "it was given and lost again", entry: records.Entry{Event: records.EventReviewAgain, Key: "again/9/1", Rule: teams},
			pr: func(pr *records.PullRequest) { pr.Approvals = []records.Approval{approval(team, again, 2)} }, level: UpdateOnly, why: whyUntrue},

		{name: "merged", entry: records.Entry{Event: records.EventMerged, Key: "merged", Rule: plain}, level: Tell},
		{name: "closed", entry: records.Entry{Event: records.EventClosed, Key: records.ClosedKey(closed), Rule: plain},
			pr: func(pr *records.PullRequest) { pr.State, pr.ClosedAt = records.PRClosed, closed }, level: Tell},
		{name: "closed and reopened", entry: records.Entry{Event: records.EventClosed, Key: records.ClosedKey(closed), Rule: plain}, level: UpdateOnly, why: whyUntrue},
		{name: "closed again later", entry: records.Entry{Event: records.EventClosed, Key: records.ClosedKey(closed), Rule: plain},
			pr: func(pr *records.PullRequest) { pr.State, pr.ClosedAt = records.PRClosed, closed.Add(time.Hour) }, level: UpdateOnly, why: whyUntrue},
		{name: "changed", entry: records.Entry{Event: records.EventChanged, Rule: plain}, told: posted, rule: plain, level: UpdateOnly, why: whyUntrue},
		{name: "another life", entry: records.Entry{Event: records.EventMerged, Key: "merged", Rule: plain, Life: "life0"}, level: Nothing, why: whyLife},
	} {
		t.Run(tt.name, func(t *testing.T) {
			scenario(t, store.NewMemory(), func(fx *fixture) {
				ctx := context.Background()
				fx.rule(nil)
				fx.rule(func(r *records.Rule) { r.Team = &records.RuleTeam{ID: team, Name: "acme/core"} })
				fx.rule(nil)
				must(t, fx.db.DeleteRule(ctx, gone))
				fx.rule(func(r *records.Rule) { r.Repositories[0].ID = 555 })
				pr := fx.pr(1, tt.pr)
				if tt.told != nil {
					_, err := fx.db.SaveShown(ctx, records.Shown{PR: ref(1), Delivery: fake, Destination: channel, Life: "life1", Told: tt.told, Rule: tt.rule, State: records.PostOpen})
					must(t, err)
				}
				it, why, err := newJudge(fx.db, fx.rec, router.Destination{Delivery: fake, Name: channel}).decide(ctx, fx.place(tt.entry, fake, channel, 1))
				must(t, err)
				if it.Level != tt.level || why != tt.why {
					t.Fatalf("at level %d, because %q; want %d, %q", it.Level, why, tt.level, tt.why)
				}
				if it.Level == Nothing {
					return
				}
				under := tt.entry.Rule
				if tt.under != 0 {
					under = tt.under
				}
				var shows records.PostState
				if tt.told != nil {
					shows = records.PostOpen
				}
				if it.Rule.Number != under || it.State != router.StateFor(pr, it.Rule.TeamID()) || it.Shows != shows {
					t.Errorf("rule %d, showing %q and to show %q", it.Rule.Number, it.Shows, it.State)
				}
			})
		})
	}
}

// TestPersonEntry checks what a person's entry is worth.
func TestPersonEntry(t *testing.T) {
	request := records.Entry{Event: records.EventChangesRequested, Reviewer: "12"}
	bob := func(pr *records.PullRequest) {
		pr.Round, pr.Requests = 2, []records.ChangeRequest{{ReviewerID: 12, Login: "bob", Review: "R1"}}
	}
	checks := records.Entry{Event: records.EventChecksFailed, Head: "aaa"}
	lint := func(pr *records.PullRequest) {
		pr.Checks = records.HeadChecks{Head: pr.HeadSHA, Failed: []records.FailedCheck{{Name: "lint", Result: "FAILURE"}}}
	}
	complete := records.Entry{Event: records.EventReviewsComplete, Key: "complete/2"}
	approved := func(pr *records.PullRequest) { pr.Approved, pr.ApprovalSeq = true, 2 }
	offer := records.Entry{Event: records.EventOffer}
	for _, tt := range []struct {
		name  string
		entry records.Entry
		pr    func(pr *records.PullRequest)
		// repo changes sarah's record for the repository, and to where her
		// notifications go.
		repo func(r *records.PersonRepo)
		to   string
		told []string
		// why is empty for an entry that is told.
		why string
	}{
		{name: "every review", entry: complete, pr: approved},
		{name: "every review, told", entry: complete, pr: approved, told: []string{"complete/2"}, why: whyTold},
		{name: "every review, once more since", entry: complete, pr: func(pr *records.PullRequest) { pr.Approved, pr.ApprovalSeq = true, 3 }, why: whyUntrue},
		{name: "every review, and a draft", entry: complete, pr: func(pr *records.PullRequest) { approved(pr); pr.Draft = true }, why: whyUntrue},
		{name: "every review, and merged", entry: complete, pr: func(pr *records.PullRequest) { approved(pr); pr.State = records.PRMerged }, why: whyUntrue},
		{name: "every review, told of an earlier one", entry: complete, pr: approved, told: []string{"complete/1"}},

		{name: "changes requested", entry: request, pr: bob},
		{name: "changes requested, told in this round", entry: request, pr: bob, told: []string{"changes/12/2"}, why: whyTold},
		{name: "changes requested, told in the last round", entry: request, pr: bob, told: []string{"changes/12/1"}},
		{name: "changes requested, and approved since", entry: request, why: whyUntrue},
		{name: "changes requested on a draft", entry: request, pr: func(pr *records.PullRequest) { bob(pr); pr.Draft = true }},

		{name: "checks failed", entry: checks, pr: lint},
		{name: "checks failed, and a new head commit", entry: checks, pr: func(pr *records.PullRequest) { pr.HeadSHA = "bbb"; lint(pr) }, why: whyUntrue},
		{name: "checks failed, and passed since", entry: checks, pr: func(pr *records.PullRequest) { pr.Checks.Head = "aaa" }, why: whyUntrue},
		{name: "checks failed, told", entry: checks, pr: lint, told: []string{"check/aaa/lint"}, why: whyUntrue},
		{name: "checks failed that are ignored", entry: checks, pr: lint, repo: func(r *records.PersonRepo) { r.Filters.IgnoreChecks = []string{"li*"} }, why: whyUntrue},
		{name: "checks failed that are not required", entry: checks, pr: lint, repo: func(r *records.PersonRepo) { r.Filters.RequiredChecksOnly = true }, why: whyUntrue},

		{name: "a workflow failed", entry: run(5), pr: func(pr *records.PullRequest) { pr.State = records.PRMerged }},
		{name: "a workflow failed that is ignored", entry: run(5), pr: func(pr *records.PullRequest) { pr.Runs = []records.FailedRun{{ID: 5, Workflow: "Deploy"}} },
			repo: func(r *records.PersonRepo) { r.Filters.IgnoreWorkflows = []string{"deploy"} }, why: whyIgnored},

		{name: "an offer", entry: offer, repo: func(r *records.PersonRepo) { r.State = records.RepoOffered }},
		{name: "an offer that was made", entry: offer, repo: func(r *records.PersonRepo) { r.State, r.Offer = records.RepoOffered, "m1" }, why: whyUntrue},
		{name: "an offer that was answered", entry: offer, why: whyUntrue},

		{name: "the repository was turned off", entry: complete, pr: approved, repo: func(r *records.PersonRepo) { r.State = records.RepoIgnored }, why: settings.WhyNotOn},
		{name: "the box was cleared", entry: complete, pr: approved, repo: func(r *records.PersonRepo) {
			r.Boxes = map[records.DeliveryName]records.Boxes{fake: {settings.ReviewsComplete: false}}
		}, why: settings.WhyNotTicked},
		{name: "a label came that is left out", entry: complete, pr: func(pr *records.PullRequest) { approved(pr); pr.Labels = []string{"wip"} },
			repo: func(r *records.PersonRepo) { r.Filters.ExcludeLabels = []string{"wip"} }, why: settings.WhyLabels},
		{name: "the notifications go elsewhere", entry: complete, pr: approved, to: "T1/U43", why: whyDestination},
		{name: "another life", entry: records.Entry{Event: records.EventWorkflowFailed, Key: "run/5", Life: "life0"}, why: whyLife},
	} {
		t.Run(tt.name, func(t *testing.T) {
			scenario(t, store.NewMemory(), func(fx *fixture) {
				ctx := context.Background()
				fx.subscribe(fake)
				if tt.repo != nil {
					fx.changeRepo(tt.repo)
				}
				if tt.to != "" {
					fx.rec.reaches(sarah, tt.to)
				}
				fx.pr(1, tt.pr)
				if tt.told != nil {
					_, err := fx.db.SaveShown(ctx, records.Shown{PR: ref(1), Delivery: fake, Destination: dm, Life: "life1", Told: tt.told})
					must(t, err)
				}
				it, why, err := newJudge(fx.db, fx.rec, router.Destination{Delivery: fake, Name: dm}).decide(ctx, fx.forSarah(1, tt.entry))
				must(t, err)
				want := Tell
				if tt.why != "" {
					want = Nothing
				}
				if it.Level != want || why != tt.why {
					t.Errorf("at level %d, because %q; want %d, %q", it.Level, why, want, tt.why)
				}
			})
		})
	}
}

// TestTellFirstPost checks what a first post is recorded as.
func TestTellFirstPost(t *testing.T) {
	it := Item{Entry: records.Entry{Event: records.EventNeedsReview, Key: "post"}, key: "post", Rule: records.Rule{Number: 2, Team: &records.RuleTeam{ID: team}},
		PR: records.PullRequest{Approvals: []records.Approval{approval(team, records.ApprovalNeededAgain, 1)}}}
	s := tell(records.Shown{}, it)
	if s.Rule != 2 || !slices.Equal(s.Told, []string{"post", "again/9/1"}) {
		t.Errorf("recorded %+v", s)
	}
	it.PR.Approvals[0].State = records.ApprovalGiven
	if s := tell(records.Shown{}, it); !slices.Equal(s.Told, []string{"post"}) {
		t.Errorf("recorded %+v", s)
	}
}

func TestLate(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		event            records.Event
		happened, queued time.Duration // before now
		late, lateQueued bool
		expired          bool
	}{
		{event: records.EventMerged, happened: 30 * time.Minute},
		{event: records.EventMerged, happened: 31 * time.Minute, queued: 31 * time.Minute, late: true},
		{event: records.EventMerged, happened: 2 * time.Hour, queued: time.Hour, late: true, lateQueued: true},
		{event: records.EventOffer, happened: 2 * time.Hour, queued: time.Hour},
		{event: records.EventMerged, happened: 24 * time.Hour, queued: 24 * time.Hour, late: true},
		{event: records.EventMerged, happened: 25 * time.Hour, queued: 25 * time.Hour, late: true, expired: true},
		{event: records.EventOffer, happened: 25 * time.Hour, queued: 25 * time.Hour, expired: true},
	} {
		e := records.Entry{Event: tt.event, Happened: now.Add(-tt.happened), Queued: now.Add(-tt.queued)}
		if late(e, now) != tt.late || lateWhenQueued(e) != tt.lateQueued || expired(e, now) != tt.expired {
			t.Errorf("%+v: late %v, late when queued %v, expired %v", tt, late(e, now), lateWhenQueued(e), expired(e, now))
		}
	}
}

func TestJobLength(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	line := func(prs ...int) []records.Entry {
		var out []records.Entry
		for _, n := range prs {
			e := records.Entry{Event: records.EventMerged, Happened: now.Add(-time.Hour), QueuePlace: records.QueuePlace{PR: ref(max(n, 1))}}
			switch n {
			case 0:
				e.Event = records.EventOffer
			case -1:
				e.Happened = now
			}
			out = append(out, e)
		}
		return out
	}
	var many []int
	for n := 1; n <= 40; n++ {
		many = append(many, n, n)
	}
	for _, tt := range []struct {
		line []records.Entry
		want int
	}{
		{line(-1, 2, 3), 1},
		{line(2, -1, -1), 1},
		{line(2, -1, 3), 3},
		{line(2, 2, 3, -1, 4, -1), 5},
		{line(2, -1, 0, 4), 1},
		{line(2, 3, 0, 4), 2},
		{line(0, 2, 3), 1},
		{line(2, 0), 1},
		{line(many...), 60},
	} {
		if got := jobLength(tt.line, now); got != tt.want {
			t.Errorf("a job of %d of %s, want %d", got, fmt.Sprint(len(tt.line)), tt.want)
		}
	}
}
