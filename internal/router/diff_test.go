// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package router

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

var (
	ref      = records.PRRef{Installation: 7, Repository: 100, Number: 5}
	mergedAt = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	testers  = githubapp.Team{ID: 9, Slug: "testers", Org: "acme"}
	payments = githubapp.Team{ID: 4, Slug: "payments", Org: "acme"}
)

// reviewerIDs are the IDs of the reviewers' accounts.
var reviewerIDs = map[string]int64{"alice": 11, "bob": 12, "carol": 13, "dave": 14, "erin": 15, "github-actions": 16}

func approve(login string) githubapp.Review {
	return githubapp.Review{ReviewerID: reviewerIDs[login], Login: login, State: githubapp.ReviewApproved}
}

func requestChanges(login string) githubapp.Review {
	return changesReview(login, "PRR_"+login)
}

// changesReview is a review with the ID that requests changes.
func changesReview(login, id string) githubapp.Review {
	return githubapp.Review{ID: id, URL: "https://github.com/acme/api/pull/5#" + id, ReviewerID: reviewerIDs[login], Login: login, State: githubapp.ReviewChangesRequested}
}

func TestReviewsComplete(t *testing.T) {
	for _, tc := range []struct {
		name string
		pr   githubapp.PullRequest
		want bool
	}{
		{"decision approved", githubapp.PullRequest{ReviewDecision: githubapp.ReviewApproved}, true},
		{"decision approved, a request still outstanding", githubapp.PullRequest{ReviewDecision: githubapp.ReviewApproved, ReviewRequests: 1}, true},
		{"decision review required", githubapp.PullRequest{ReviewDecision: githubapp.ReviewRequired, Reviews: []githubapp.Review{approve("a")}}, false},
		{"decision changes requested", githubapp.PullRequest{ReviewDecision: githubapp.ReviewChangesRequested, Reviews: []githubapp.Review{approve("a")}}, false},
		{"decision unknown", githubapp.PullRequest{ReviewDecision: "SOMETHING_NEW", Reviews: []githubapp.Review{approve("a")}}, false},

		{"no decision: no reviews", githubapp.PullRequest{}, false},
		{"no decision: one approval", githubapp.PullRequest{Reviews: []githubapp.Review{approve("a")}}, true},
		{"no decision: two approvals", githubapp.PullRequest{Reviews: []githubapp.Review{approve("a"), approve("b")}}, true},
		{"no decision: approval, request outstanding", githubapp.PullRequest{Reviews: []githubapp.Review{approve("a")}, ReviewRequests: 1}, false},
		{"no decision: approval, changes requested", githubapp.PullRequest{Reviews: []githubapp.Review{approve("a"), requestChanges("b")}}, false},
		{"no decision: approval, changes requested, request outstanding", githubapp.PullRequest{Reviews: []githubapp.Review{approve("a"), requestChanges("b")}, ReviewRequests: 1}, false},
		{"no decision: changes requested only", githubapp.PullRequest{Reviews: []githubapp.Review{requestChanges("b")}}, false},
		{"no decision: request outstanding only", githubapp.PullRequest{ReviewRequests: 1}, false},
		{"no decision: changes requested, request outstanding", githubapp.PullRequest{Reviews: []githubapp.Review{requestChanges("b")}, ReviewRequests: 2}, false},

		{"draft with decision approved", githubapp.PullRequest{Draft: true, ReviewDecision: githubapp.ReviewApproved}, false},
		{"draft with no decision and an approval", githubapp.PullRequest{Draft: true, Reviews: []githubapp.Review{approve("a")}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReviewsComplete(tc.pr); got != tc.want {
				t.Errorf("ReviewsComplete = %v, want %v", got, tc.want)
			}
		})
	}
}

// open is an open, unreviewed pull request as GitHub gives it.
func open() githubapp.PullRequest {
	return githubapp.PullRequest{
		RepositoryID:   100,
		Repository:     "acme/api",
		Number:         5,
		Title:          "Add rate limiting",
		URL:            "https://github.com/acme/api/pull/5",
		State:          githubapp.PROpen,
		Author:         githubapp.Account{ID: 42, Login: "octocat", Type: "User"},
		BaseBranch:     "main",
		HeadSHA:        "aaa",
		ReviewDecision: githubapp.ReviewRequired,
		Labels:         []string{},
		RequestedTeams: []githubapp.Team{},
		Reviews:        []githubapp.Review{},
	}
}

// with returns the open pull request changed by f.
func with(f func(*githubapp.PullRequest)) githubapp.PullRequest {
	pr := open()
	f(&pr)
	return pr
}

func approved(pr *githubapp.PullRequest) {
	pr.ReviewDecision = githubapp.ReviewApproved
	pr.Reviews = []githubapp.Review{approve("alice")}
}

// recorded is the record Diff makes of an open pull request, changed by f.
func recorded(f func(*records.PullRequest)) *records.PullRequest {
	r := records.PullRequest{
		Ref:         ref,
		Repository:  "acme/api",
		Title:       "Add rate limiting",
		URL:         "https://github.com/acme/api/pull/5",
		BaseBranch:  "main",
		AuthorID:    42,
		AuthorLogin: "octocat",
		State:       records.PROpen,
		HeadSHA:     "aaa",
		Labels:      []string{},
		Teams:       []records.TeamID{},
		Approvers:   []string{},

		ChangeRequests: []string{},
	}
	if f != nil {
		f(&r)
	}
	return &r
}

func TestDiff(t *testing.T) {
	for _, tc := range []struct {
		name    string
		old     *records.PullRequest
		current githubapp.PullRequest
		team    records.TeamID
		want    *records.PullRequest
		changes Changes
	}{
		{
			name:    "no change",
			old:     recorded(nil),
			current: open(),
			want:    recorded(nil),
		},
		{
			name:    "first seen",
			current: open(),
			want:    recorded(nil),
			changes: Changes{FirstSeen, NewHead},
		},
		{
			name:    "first seen as a draft",
			current: with(func(pr *githubapp.PullRequest) { pr.Draft = true; approved(pr) }),
			want: recorded(func(r *records.PullRequest) {
				r.Draft = true
				r.Approvers = []string{"alice"}
			}),
			changes: Changes{FirstSeen, NewHead},
		},
		{
			name: "first seen already approved, with a team, labels and requests",
			current: with(func(pr *githubapp.PullRequest) {
				approved(pr)
				pr.Labels = []string{"frontend"}
				pr.RequestedTeams = []githubapp.Team{testers}
				pr.ReviewRequests = 1
			}),
			want: recorded(func(r *records.PullRequest) {
				r.Labels = []string{"frontend"}
				r.Teams = []records.TeamID{9}
				r.ReviewRequests = 1
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			changes: Changes{FirstSeen, ReviewerRequested, TeamRequested, LabelsChanged, NewHead, Approved},
		},
		{
			name: "first seen already merged, and approved",
			current: with(func(pr *githubapp.PullRequest) {
				approved(pr)
				pr.State = githubapp.PRMerged
				pr.MergeSHA = "mmm"
				pr.MergedAt = mergedAt
				pr.ClosedAt = mergedAt
			}),
			want: recorded(func(r *records.PullRequest) {
				r.State = records.PRMerged
				r.MergeSHA = "mmm"
				r.MergedAt = mergedAt
				r.ClosedAt = mergedAt
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			changes: Changes{FirstSeen, NewHead, Merged},
		},
		{
			name: "first seen already closed, and approved",
			current: with(func(pr *githubapp.PullRequest) {
				approved(pr)
				pr.State = githubapp.PRClosed
				pr.ClosedAt = mergedAt
			}),
			want: recorded(func(r *records.PullRequest) {
				r.State = records.PRClosed
				r.ClosedAt = mergedAt
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			changes: Changes{FirstSeen, NewHead, Closed},
		},
		{
			name:    "ready for review",
			old:     recorded(func(r *records.PullRequest) { r.Draft = true }),
			current: open(),
			want:    recorded(nil),
			changes: Changes{ReadyForReview},
		},
		{
			name:    "back to draft is not a change",
			old:     recorded(nil),
			current: with(func(pr *githubapp.PullRequest) { pr.Draft = true }),
			want:    recorded(func(r *records.PullRequest) { r.Draft = true }),
		},
		{
			name:    "a person requested",
			old:     recorded(nil),
			current: with(func(pr *githubapp.PullRequest) { pr.ReviewRequests = 1 }),
			want:    recorded(func(r *records.PullRequest) { r.ReviewRequests = 1 }),
			changes: Changes{ReviewerRequested},
		},
		{
			name: "a team requested",
			old:  recorded(nil),
			current: with(func(pr *githubapp.PullRequest) {
				pr.ReviewRequests = 1
				pr.RequestedTeams = []githubapp.Team{testers}
			}),
			team: 9,
			want: recorded(func(r *records.PullRequest) {
				r.ReviewRequests = 1
				r.Teams = []records.TeamID{9}
			}),
			changes: Changes{ReviewerRequested, TeamRequested},
		},
		{
			name: "a second team requested",
			old: recorded(func(r *records.PullRequest) {
				r.ReviewRequests = 1
				r.Teams = []records.TeamID{9}
			}),
			current: with(func(pr *githubapp.PullRequest) {
				pr.ReviewRequests = 2
				pr.RequestedTeams = []githubapp.Team{testers, payments}
			}),
			want: recorded(func(r *records.PullRequest) {
				r.ReviewRequests = 2
				r.Teams = []records.TeamID{4, 9}
			}),
			changes: Changes{ReviewerRequested, TeamRequested},
		},
		{
			name: "a team requested then removed is still remembered",
			old: recorded(func(r *records.PullRequest) {
				r.ReviewRequests = 1
				r.Teams = []records.TeamID{9}
			}),
			current: open(),
			want:    recorded(func(r *records.PullRequest) { r.Teams = []records.TeamID{9} }),
		},
		{
			name:    "a stale hint: the team's request is gone, but it was requested",
			old:     recorded(nil),
			current: open(),
			team:    9,
			want:    recorded(func(r *records.PullRequest) { r.Teams = []records.TeamID{9} }),
			changes: Changes{TeamRequested},
		},
		{
			name:    "a stale hint for a team already remembered",
			old:     recorded(func(r *records.PullRequest) { r.Teams = []records.TeamID{9} }),
			current: open(),
			team:    9,
			want:    recorded(func(r *records.PullRequest) { r.Teams = []records.TeamID{9} }),
		},
		{
			name:    "a label added",
			old:     recorded(nil),
			current: with(func(pr *githubapp.PullRequest) { pr.Labels = []string{"frontend"} }),
			want:    recorded(func(r *records.PullRequest) { r.Labels = []string{"frontend"} }),
			changes: Changes{LabelsChanged},
		},
		{
			name:    "a label removed",
			old:     recorded(func(r *records.PullRequest) { r.Labels = []string{"backend", "frontend"} }),
			current: with(func(pr *githubapp.PullRequest) { pr.Labels = []string{"frontend"} }),
			want:    recorded(func(r *records.PullRequest) { r.Labels = []string{"frontend"} }),
			changes: Changes{LabelsChanged},
		},
		{
			name:    "labels reordered",
			old:     recorded(func(r *records.PullRequest) { r.Labels = []string{"backend", "frontend"} }),
			current: with(func(pr *githubapp.PullRequest) { pr.Labels = []string{"frontend", "backend"} }),
			want:    recorded(func(r *records.PullRequest) { r.Labels = []string{"backend", "frontend"} }),
		},
		{
			name:    "a push",
			old:     recorded(nil),
			current: with(func(pr *githubapp.PullRequest) { pr.HeadSHA = "bbb" }),
			want:    recorded(func(r *records.PullRequest) { r.HeadSHA = "bbb" }),
			changes: Changes{NewHead},
		},
		{
			name:    "approved",
			old:     recorded(nil),
			current: with(approved),
			want: recorded(func(r *records.PullRequest) {
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			changes: Changes{Approved},
		},
		{
			name: "approved by one more reviewer is not a change",
			old: recorded(func(r *records.PullRequest) {
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			current: with(func(pr *githubapp.PullRequest) {
				approved(pr)
				pr.Reviews = append(pr.Reviews, approve("bob"))
			}),
			want: recorded(func(r *records.PullRequest) {
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice", "bob"}
			}),
		},
		{
			name: "approval lost",
			old: recorded(func(r *records.PullRequest) {
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			current: open(),
			want:    recorded(func(r *records.PullRequest) { r.ApprovalSeq = 1 }),
			changes: Changes{ApprovalLost},
		},
		{
			name:    "approved again after a loss",
			old:     recorded(func(r *records.PullRequest) { r.ApprovalSeq = 1 }),
			current: with(approved),
			want: recorded(func(r *records.PullRequest) {
				r.Approved = true
				r.ApprovalSeq = 2
				r.Approvers = []string{"alice"}
			}),
			changes: Changes{Approved},
		},
		{
			name: "a push that dismisses the approval",
			old: recorded(func(r *records.PullRequest) {
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			current: with(func(pr *githubapp.PullRequest) { pr.HeadSHA = "bbb" }),
			want: recorded(func(r *records.PullRequest) {
				r.HeadSHA = "bbb"
				r.ApprovalSeq = 1
			}),
			changes: Changes{NewHead, ApprovalLost},
		},
		{
			name: "a push on an approved PR that keeps its approval",
			old: recorded(func(r *records.PullRequest) {
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			current: with(func(pr *githubapp.PullRequest) {
				approved(pr)
				pr.HeadSHA = "bbb"
			}),
			want: recorded(func(r *records.PullRequest) {
				r.HeadSHA = "bbb"
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			changes: Changes{NewHead},
		},
		{
			name: "an approved draft marked ready",
			old: recorded(func(r *records.PullRequest) {
				r.Draft = true
				r.Approvers = []string{"alice"}
			}),
			current: with(approved),
			want: recorded(func(r *records.PullRequest) {
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			changes: Changes{ReadyForReview, Approved},
		},
		{
			name: "an approved PR made a draft loses its approval",
			old: recorded(func(r *records.PullRequest) {
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			current: with(func(pr *githubapp.PullRequest) {
				approved(pr)
				pr.Draft = true
			}),
			want: recorded(func(r *records.PullRequest) {
				r.Draft = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			changes: Changes{ApprovalLost},
		},
		{
			name: "no review requirement: approved",
			old:  recorded(nil),
			current: with(func(pr *githubapp.PullRequest) {
				pr.ReviewDecision = ""
				pr.Reviews = []githubapp.Review{approve("github-actions")}
			}),
			want: recorded(func(r *records.PullRequest) {
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"github-actions"}
			}),
			changes: Changes{Approved},
		},
		{
			name: "approved then merged before the webhook is handled",
			old:  recorded(nil),
			current: with(func(pr *githubapp.PullRequest) {
				approved(pr)
				pr.State = githubapp.PRMerged
				pr.MergeSHA = "mmm"
				pr.MergedAt = mergedAt
				pr.ClosedAt = mergedAt
			}),
			want: recorded(func(r *records.PullRequest) {
				r.State = records.PRMerged
				r.MergeSHA = "mmm"
				r.MergedAt = mergedAt
				r.ClosedAt = mergedAt
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			changes: Changes{Merged},
		},
		{
			name: "merged",
			old: recorded(func(r *records.PullRequest) {
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			current: with(func(pr *githubapp.PullRequest) {
				approved(pr)
				pr.State = githubapp.PRMerged
				pr.MergeSHA = "mmm"
				pr.MergedAt = mergedAt
				pr.ClosedAt = mergedAt
			}),
			want: recorded(func(r *records.PullRequest) {
				r.State = records.PRMerged
				r.MergeSHA = "mmm"
				r.MergedAt = mergedAt
				r.ClosedAt = mergedAt
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			changes: Changes{Merged},
		},
		{
			name: "merged again, by a late webhook, is not a change",
			old: recorded(func(r *records.PullRequest) {
				r.State = records.PRMerged
				r.MergeSHA = "mmm"
				r.MergedAt = mergedAt
				r.ClosedAt = mergedAt
			}),
			current: with(func(pr *githubapp.PullRequest) {
				pr.State = githubapp.PRMerged
				pr.MergeSHA = "mmm"
				pr.MergedAt = mergedAt
				pr.ClosedAt = mergedAt
			}),
			want: recorded(func(r *records.PullRequest) {
				r.State = records.PRMerged
				r.MergeSHA = "mmm"
				r.MergedAt = mergedAt
				r.ClosedAt = mergedAt
			}),
		},
		{
			name: "approval lost on a merged PR is not reported",
			old: recorded(func(r *records.PullRequest) {
				r.State = records.PRMerged
				r.Approved = true
				r.ApprovalSeq = 1
			}),
			current: with(func(pr *githubapp.PullRequest) { pr.State = githubapp.PRMerged }),
			want: recorded(func(r *records.PullRequest) {
				r.State = records.PRMerged
				r.ApprovalSeq = 1
			}),
		},
		{
			name:    "closed",
			old:     recorded(nil),
			current: with(func(pr *githubapp.PullRequest) { pr.State = githubapp.PRClosed; pr.ClosedAt = mergedAt }),
			want: recorded(func(r *records.PullRequest) {
				r.State = records.PRClosed
				r.ClosedAt = mergedAt
			}),
			changes: Changes{Closed},
		},
		{
			name:    "reopened",
			old:     recorded(func(r *records.PullRequest) { r.State = records.PRClosed; r.ClosedAt = mergedAt }),
			current: open(),
			want:    recorded(nil),
			changes: Changes{Reopened},
		},
		{
			name: "reopened already approved",
			old: recorded(func(r *records.PullRequest) {
				r.State = records.PRClosed
				r.ClosedAt = mergedAt
			}),
			current: with(approved),
			want: recorded(func(r *records.PullRequest) {
				r.Approved = true
				r.ApprovalSeq = 1
				r.Approvers = []string{"alice"}
			}),
			changes: Changes{Approved, Reopened},
		},
		{
			name: "closed again after a reopen",
			old:  recorded(nil),
			current: with(func(pr *githubapp.PullRequest) {
				pr.State = githubapp.PRClosed
				pr.ClosedAt = mergedAt.Add(time.Hour)
			}),
			want: recorded(func(r *records.PullRequest) {
				r.State = records.PRClosed
				r.ClosedAt = mergedAt.Add(time.Hour)
			}),
			changes: Changes{Closed},
		},
		{
			name:    "title, base and author login follow GitHub",
			old:     recorded(func(r *records.PullRequest) { r.Title = "old"; r.BaseBranch = "dev"; r.AuthorLogin = "renamed" }),
			current: open(),
			want:    recorded(nil),
		},
		{
			name: "the author's account deleted",
			old:  recorded(nil),
			current: with(func(pr *githubapp.PullRequest) {
				pr.Author = githubapp.Account{}
			}),
			want: recorded(func(r *records.PullRequest) { r.AuthorID = 0; r.AuthorLogin = "" }),
		},
		{
			name:    "nil lists from GitHub",
			old:     recorded(nil),
			current: with(func(pr *githubapp.PullRequest) { pr.Labels = nil; pr.RequestedTeams = nil; pr.Reviews = nil }),
			want:    recorded(nil),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var old *records.PullRequest
			if tc.old != nil {
				o := *tc.old
				old = &o
			}
			got, changes := Diff(ref, old, tc.current, tc.team)
			got.Approvals, got.ApprovingReviews = nil, nil // TestApprovals checks them.
			if !reflect.DeepEqual(got, *tc.want) {
				t.Errorf("record =\n%+v\nwant\n%+v", got, *tc.want)
			}
			if !reflect.DeepEqual(changes, tc.changes) {
				t.Errorf("changes = %v, want %v", changes, tc.changes)
			}
			if old != nil && !reflect.DeepEqual(*old, *tc.old) {
				t.Errorf("Diff changed the old record")
			}
		})
	}
}

// TestDiffSequence runs one pull request through a series of states, each
// diffed against the record the one before left.
func TestDiffSequence(t *testing.T) {
	steps := []struct {
		current githubapp.PullRequest
		changes Changes
		seq     int
	}{
		{open(), Changes{FirstSeen, NewHead}, 0},
		{with(approved), Changes{Approved}, 1},
		{with(approved), nil, 1},
		{open(), Changes{ApprovalLost}, 1},
		{with(approved), Changes{Approved}, 2},
		{with(func(pr *githubapp.PullRequest) { approved(pr); pr.State = githubapp.PRClosed }), Changes{Closed}, 2},
		{with(approved), Changes{Reopened}, 2},
	}
	var rec *records.PullRequest
	for i, s := range steps {
		next, changes := Diff(ref, rec, s.current, 0)
		if !reflect.DeepEqual(changes, s.changes) || next.ApprovalSeq != s.seq {
			t.Errorf("step %d: changes %v, seq %d; want %v, %d", i, changes, next.ApprovalSeq, s.changes, s.seq)
		}
		rec = &next
	}
}

// TestDiffChangesRequested runs one pull request through a series of
// reviews, each state diffed against the record the one before left.
func TestDiffChangesRequested(t *testing.T) {
	reviewed := func(state githubapp.PRState, reviews ...githubapp.Review) githubapp.PullRequest {
		return with(func(pr *githubapp.PullRequest) { pr.State = state; pr.Reviews = reviews })
	}
	alice, alice2, bob := changesReview("alice", "R1"), changesReview("alice", "R3"), changesReview("bob", "R2")
	pushed := func(sha string, pr githubapp.PullRequest) githubapp.PullRequest {
		pr.HeadSHA = sha
		return pr
	}
	steps := []struct {
		name    string
		current githubapp.PullRequest
		changes Changes
		ids     []string
		round   bool
		head    string
	}{
		{"first seen", open(), Changes{FirstSeen, NewHead}, []string{}, false, ""},
		{"changes requested", reviewed(githubapp.PROpen, alice), Changes{ChangesRequested}, []string{"R1"}, true, "aaa"},
		{"the same again", reviewed(githubapp.PROpen, alice), nil, []string{"R1"}, false, "aaa"},
		{"by a second reviewer", reviewed(githubapp.PROpen, bob, alice), Changes{ChangesRequested}, []string{"R1", "R2"}, false, "aaa"},
		{"in another order", reviewed(githubapp.PROpen, alice, bob), nil, []string{"R1", "R2"}, false, "aaa"},
		{"by the first reviewer again", reviewed(githubapp.PROpen, alice2, bob), Changes{ChangesRequested}, []string{"R2", "R3"}, false, "aaa"},
		{"a push", pushed("bbb", reviewed(githubapp.PROpen, alice2, bob)), Changes{NewHead}, []string{"R2", "R3"}, false, "aaa"},
		{"requested again after the push", pushed("bbb", reviewed(githubapp.PROpen, alice, bob)), Changes{ChangesRequested}, []string{"R1", "R2"}, true, "bbb"},
		{"one approves", pushed("bbb", reviewed(githubapp.PROpen, approve("alice"), bob)), nil, []string{"R2"}, false, "bbb"},
		{"requested again while the other is outstanding", pushed("bbb", reviewed(githubapp.PROpen, alice2, bob)), Changes{ChangesRequested}, []string{"R2", "R3"}, false, "bbb"},
		{"both cleared", pushed("bbb", reviewed(githubapp.PROpen, approve("alice"), githubapp.Review{ID: "R2", ReviewerID: 12, Login: "bob", State: "DISMISSED"})), nil, []string{}, false, "bbb"},
		{"requested again on the same commit", pushed("bbb", reviewed(githubapp.PROpen, bob)), Changes{ChangesRequested}, []string{"R2"}, true, "bbb"},
		{"closed with a new request", pushed("bbb", reviewed(githubapp.PRClosed, alice, bob)), Changes{Closed}, []string{"R1", "R2"}, false, "bbb"},
		{"reopened", pushed("bbb", reviewed(githubapp.PROpen, alice, bob)), Changes{Reopened}, []string{"R1", "R2"}, false, "bbb"},
		{"a push and a request seen at once", pushed("ccc", reviewed(githubapp.PROpen, alice2, bob)), Changes{NewHead, ChangesRequested}, []string{"R2", "R3"}, true, "ccc"},
		{"merged with a new request", pushed("ccc", reviewed(githubapp.PRMerged, alice, bob)), Changes{Merged}, []string{"R1", "R2"}, false, "ccc"},
	}
	var rec *records.PullRequest
	for _, s := range steps {
		s.current.ReviewDecision = githubapp.ReviewRequired
		next, changes := Diff(ref, rec, s.current, 0)
		if !reflect.DeepEqual(changes, s.changes) || !reflect.DeepEqual(next.ChangeRequests, s.ids) {
			t.Errorf("%s: changes %v, recorded %q; want %v, %q", s.name, changes, next.ChangeRequests, s.changes, s.ids)
		}
		if started := rec == nil || next.Round != rec.Round; rec != nil && started != s.round || next.ChangesHead != s.head {
			t.Errorf("%s: round started %v, on %q, want %v, on %q", s.name, started, next.ChangesHead, s.round, s.head)
		}
		rec = &next
	}

	draft := reviewed(githubapp.PROpen, alice)
	draft.Draft = true
	if _, changes := Diff(ref, nil, draft, 0); !changes.Has(ChangesRequested) {
		t.Errorf("first seen as a draft with changes requested: changes %v", changes)
	}
}

func TestDiffKeepsVersionForASave(t *testing.T) {
	// A record read from the store and diffed is saved as a versioned
	// write, so a webhook that raced it loses.
	ctx := context.Background()
	db := records.New(store.NewMemory())
	if _, err := db.SavePR(ctx, *recorded(nil)); err != nil {
		t.Fatal(err)
	}
	read, _, err := db.PR(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := Diff(ref, &read, with(approved), 0)
	second, _ := Diff(ref, &read, with(func(pr *githubapp.PullRequest) { pr.HeadSHA = "bbb" }), 0)
	if _, err := db.SavePR(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SavePR(ctx, second); err == nil {
		t.Error("a diff of a stale record was saved")
	}

	// A first sight is created, and only once.
	other := records.PRRef{Installation: 7, Repository: 100, Number: 6}
	a, _ := Diff(other, nil, open(), 0)
	b, _ := Diff(other, nil, open(), 0)
	if _, err := db.SavePR(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SavePR(ctx, b); err == nil {
		t.Error("a second first sight was saved")
	}
}

func TestChangesHas(t *testing.T) {
	cs := Changes{FirstSeen, Approved}
	if !cs.Has(Approved) || cs.Has(Merged) || (Changes(nil)).Has(Approved) {
		t.Error("Has is wrong")
	}
}
