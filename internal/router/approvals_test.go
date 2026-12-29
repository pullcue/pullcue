// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package router

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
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

var closedAt = time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)

func closedPR(pr githubapp.PullRequest, at time.Time) githubapp.PullRequest {
	pr.State, pr.ClosedAt = githubapp.PRClosed, at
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
			{"changes requested", waiting(githubapp.Review{ReviewerID: 11, Login: "alice", State: githubapp.ReviewChangesRequested, Teams: []int64{payments.ID}}), nil},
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
			{"changes requested", waiting(githubapp.Review{ReviewerID: 11, Login: "alice", State: githubapp.ReviewChangesRequested, Teams: []int64{testers.ID}}), nil},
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
				next, _ := Diff(ref, old, s.current, 0)
				if got := ReReviews(rec, next); !slices.Equal(got, s.again) {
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

// TestTeamApprovals runs pull requests through a series of states, each diffed
// against the record the one before left, and checks which teams' approvals
// are new.
func TestTeamApprovals(t *testing.T) {
	const (
		tst = records.TeamID(9)
		pay = records.TeamID(4)
	)
	alice, bob := approval("alice", "R1", testers), approval("bob", "R9", payments)
	type step struct {
		name     string
		current  githubapp.PullRequest
		approved []records.TeamID
	}
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"two teams one at a time", []step{
			{"open", waiting(), nil},
			{"one team approves", waiting(alice), []records.TeamID{tst}},
			{"the same again", waiting(alice), nil},
			{"the other approves", complete(alice, bob), []records.TeamID{pay}},
			{"pushed", waiting(), nil},
			{"one approves again", waiting(bob), []records.TeamID{pay}},
		}},
		{"two teams at once", []step{
			{"both approve", complete(alice, bob), []records.TeamID{pay, tst}},
		}},
		{"a second approver of the same team", []step{
			{"one approves", waiting(alice), []records.TeamID{tst}},
			{"another approves", waiting(alice, approval("carol", "R2", testers)), nil},
		}},
		{"the team is named a webhook late", []step{
			{"approved, no team named", waiting(unnamed(alice)), nil},
			{"named", waiting(alice), []records.TeamID{tst}},
		}},
		{"a draft and back", []step{
			{"approved", waiting(alice), []records.TeamID{tst}},
			{"a draft", draft(waiting(alice)), nil},
			{"ready", waiting(alice), []records.TeamID{tst}},
		}},
		{"approved while a draft", []step{
			{"approved", draft(waiting(alice)), nil},
			{"ready", waiting(alice), []records.TeamID{tst}},
		}},
		{"reopened", []step{
			{"approved", waiting(alice), []records.TeamID{tst}},
			{"closed", closedPR(waiting(alice), closedAt), nil},
			{"reopened", waiting(alice), []records.TeamID{tst}},
		}},
		{"merged as it is approved", []step{
			{"open", waiting(), nil},
			{"merged", with(func(pr *githubapp.PullRequest) {
				pr.State, pr.MergedAt, pr.Reviews = githubapp.PRMerged, mergedAt, []githubapp.Review{alice}
			}), nil},
		}},
		{"an approval that names no team", []step{
			{"approved", complete(approve("dave")), nil},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rec records.PullRequest
			old := (*records.PullRequest)(nil)
			for _, s := range tc.steps {
				next, _ := Diff(ref, old, s.current, 0)
				if got := TeamApprovals(rec, next); !slices.Equal(got, s.approved) {
					t.Errorf("%s: approved by %v, want %v; record %+v", s.name, got, s.approved, next.Approvals)
				}
				rec = next
				old = &rec
			}
		})
	}
}

func TestTheApproversOfATeam(t *testing.T) {
	reviews := []githubapp.Review{approval("alice", "R1", testers), approval("bob", "R2", payments),
		approval("carol", "R3", testers, payments), approve("dave")}
	next, _ := Diff(ref, nil, complete(reviews...), 0)
	for team, want := range map[records.TeamID][]string{9: {"alice", "carol"}, 4: {"bob", "carol"}, 5: nil} {
		if got := next.Approval(team).ApproverLogins(); !slices.Equal(got, want) {
			t.Errorf("team %d: approvers %q, want %q", team, got, want)
		}
	}

	// Carol reviewed for testers before, and approves for payments alone now.
	// Erin reviewed for testers before, and approves with no team named yet,
	// which counts for the teams she reviewed for.
	old, _ := Diff(ref, nil, waiting(approval("carol", "R1", testers), approval("erin", "R0", testers)), 0)
	next, _ = Diff(ref, &old, waiting(approval("carol", "R2", payments), approval("alice", "R3", testers), unnamed(approval("erin", "R4"))), 0)
	if got, want := next.Approval(9).ApproverLogins(), []string{"alice", "erin"}; !slices.Equal(got, want) {
		t.Errorf("testers' approvers %q, want %q", got, want)
	}
}

// renamed is a review whose reviewer has another login now.
func renamed(r githubapp.Review, login string) githubapp.Review {
	r.Login = login
	return r
}

// A reviewer who renames their account is still the one who reviewed for the team.
func TestARenamedReviewer(t *testing.T) {
	alice := approval("alice", "R1", testers)
	first, _ := Diff(ref, nil, waiting(alice), 0)
	for _, tc := range []struct {
		name string
		gh   githubapp.PullRequest
	}{
		{"the same review", waiting(renamed(alice, "alicia"))},
		{"a later review, with no team named yet", waiting(renamed(approve("alice"), "alicia"))},
		{"a later review, for another team alone", waiting(renamed(approval("alice", "R2", payments), "alicia"))},
	} {
		next, _ := Diff(ref, &first, tc.gh, 0)
		a := next.Approval(9)
		if a.State != records.ApprovalGiven || a.Seq != 1 || !slices.Equal(a.ApproverLogins(), []string{"alicia"}) {
			t.Errorf("%s: %s %d, by %q; want it given once, by alicia", tc.name, a.State, a.Seq, a.ApproverLogins())
		}
		if got := TeamApprovals(first, next); slices.Contains(got, 9) {
			t.Errorf("%s: approved again by %v", tc.name, got)
		}
		if got := ReReviews(first, next); len(got) != 0 {
			t.Errorf("%s: needed again from %v", tc.name, got)
		}
	}
}

// Someone who registers the login that a reviewer gave up has not reviewed for the
// reviewer's team.
func TestAReviewerWithATakenLogin(t *testing.T) {
	taker := approve("alice")
	taker.ID, taker.ReviewerID = "R2", 99
	alice := approval("alice", "R1", testers)

	approved, _ := Diff(ref, nil, waiting(alice), 0)
	pushed, _ := Diff(ref, &approved, dismissed(alice), 0)
	next, _ := Diff(ref, &pushed, waiting(taker), 0)
	if a := next.Approval(9); a.State != records.ApprovalNeededAgain || a.Seq != 1 || len(a.Approvers) != 0 {
		t.Errorf("after the taker's approval: %s %d, by %q; want it needed again", a.State, a.Seq, a.ApproverLogins())
	}

	// The reviewer's approval of another team keeps the first one, and the
	// taker's does not.
	taker.Teams = []int64{payments.ID}
	next, _ = Diff(ref, &approved, waiting(taker), 0)
	if a := next.Approval(9); a.State != records.ApprovalNeededAgain {
		t.Errorf("after the taker's approval for another team: %s, want it needed again", a.State)
	}

	// Nor does the taker's request for changes stop the team being asked again.
	taker.State, taker.Teams = githubapp.ReviewChangesRequested, nil
	next, _ = Diff(ref, &approved, waiting(taker), 0)
	if a := next.Approval(9); a.State != records.ApprovalNeededAgain {
		t.Errorf("after the taker's request for changes: %s, want it needed again", a.State)
	}
}

// The reviewers that a record holds for a team are in the order of their IDs,
// whichever reviewed first.
func TestReviewersAreSorted(t *testing.T) {
	late, early := approval("late", "R1", testers), approval("early", "R2", testers)
	late.ReviewerID, early.ReviewerID = 900, 800
	rec, _ := Diff(ref, nil, waiting(late, early), 0)
	if got := rec.Approval(9).Reviewers; !slices.Equal(got, []records.GitHubUserID{800, 900}) {
		t.Errorf("reviewers %v", got)
	}
}

// Reviewers of a kind that GitHub gives no ID for are not taken for one another,
// and are not remembered. They are still named.
func TestAReviewerWithNoID(t *testing.T) {
	odd := approval("odd", "R1", testers)
	first, _ := Diff(ref, nil, waiting(odd), 0)
	if a := first.Approval(9); a.State != records.ApprovalGiven || len(a.Reviewers) != 0 || !slices.Equal(a.ApproverLogins(), []string{"odd"}) {
		t.Errorf("%s, reviewers %v, by %q; want it given by odd, and nobody remembered", a.State, a.Reviewers, a.ApproverLogins())
	}
	next, _ := Diff(ref, &first, waiting(approve("other")), 0)
	if a := next.Approval(9); a.State != records.ApprovalNeededAgain {
		t.Errorf("after another's approval: %s, want it needed again", a.State)
	}
}
