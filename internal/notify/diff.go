// Package notify works out what changed on a pull request and sends the
// personal and channel notifications that follow from it.
package notify

import (
	"slices"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// Change is one thing that changed on a pull request since PullCue last
// recorded it.
type Change string

// The changes Diff reports, in the order it reports them.
const (
	// FirstSeen is a pull request PullCue had no record of.
	FirstSeen Change = "first_seen"
	// ReadyForReview is a draft marked ready for review.
	ReadyForReview Change = "ready_for_review"
	// ReviewerRequested is a review requested from a team or a person.
	ReviewerRequested Change = "reviewer_requested"
	// TeamRequested is a team requested as a reviewer for the first time.
	TeamRequested Change = "team_requested"
	// LabelsChanged is a label added or removed.
	LabelsChanged Change = "labels_changed"
	// NewHead is a head commit PullCue has not recorded: on a first sight,
	// or after a push.
	NewHead Change = "new_head"
	// Approved is an open pull request that now has every review it needs.
	Approved Change = "approved"
	// ApprovalLost is an open pull request that no longer has every review
	// it needs.
	ApprovalLost Change = "approval_lost"
	// ChangesRequested is an open pull request with a review that requests
	// changes and that PullCue has not recorded.
	ChangesRequested Change = "changes_requested"
	// Merged is a pull request that has merged.
	Merged Change = "merged"
	// Closed is a pull request closed without merging.
	Closed Change = "closed"
	// Reopened is a closed pull request opened again.
	Reopened Change = "reopened"
)

// Changes is what Diff found, in the order of the constants.
type Changes []Change

// Has reports whether c is among the changes.
func (cs Changes) Has(c Change) bool { return slices.Contains(cs, c) }

// Hint is what Diff takes from the webhook rather than from the pull
// request's current state: the facts that cannot go stale.
type Hint struct {
	// RequestedTeam is the team a review_requested webhook names, or zero.
	RequestedTeam records.TeamID
}

// ReviewsComplete reports whether a pull request has every review it needs:
// GitHub's review decision is approved, or GitHub gives no decision because
// nothing requires reviews and the pull request has at least one approval,
// no reviewer whose latest review requests changes, and no review request
// outstanding. A draft never has every review it needs.
//
// Where nothing requires reviews, GitHub gives a decision once the pull
// request has an approving review, approved even with a request
// outstanding, and that decision is followed.
func ReviewsComplete(pr githubapp.PullRequest) bool {
	if pr.Draft {
		return false
	}
	switch pr.ReviewDecision {
	case githubapp.ReviewApproved:
		return true
	case "":
	default:
		return false
	}
	if pr.ReviewRequests > 0 {
		return false
	}
	approved := false
	for _, r := range pr.Reviews {
		switch r.State {
		case githubapp.ReviewChangesRequested:
			return false
		case githubapp.ReviewApproved:
			approved = true
		}
	}
	return approved
}

// Diff compares PullCue's record of a pull request with its current state,
// just read from GitHub. It returns the new record and what changed.
//
// old is nil when there is no record. The pull request is then compared with
// an empty record, so a first sight also reports its head, its labels, its
// review requests, and approval, changes requested, merge or close as they
// are now.
//
// The new record keeps old's version and expiry, so that saving it is a
// versioned write. Approval and changes requested are reported only for an
// open pull request: one that has merged or closed reports that instead.
func Diff(ref records.PRRef, old *records.PullRequest, current githubapp.PullRequest, hint Hint) (records.PullRequest, Changes) {
	var prev records.PullRequest
	if old != nil {
		prev = *old
	}
	next := prev
	next.Ref = ref
	next.Repository = current.Repository
	next.Title = current.Title
	next.URL = current.URL
	next.BaseBranch = current.BaseBranch
	next.AuthorID = records.GitHubUserID(current.Author.ID)
	next.AuthorLogin = current.Author.Login
	next.State = state(current.State)
	next.Draft = current.Draft
	next.HeadSHA = current.HeadSHA
	next.MergeSHA = current.MergeSHA
	next.MergedAt = current.MergedAt
	next.ClosedAt = current.ClosedAt
	next.Labels = sortedLabels(current.Labels)
	next.ReviewRequests = current.ReviewRequests
	next.Teams = teamsEver(prev.Teams, current.RequestedTeams, hint.RequestedTeam)
	next.Approved = ReviewsComplete(current)
	next.ApprovalSeq = prev.ApprovalSeq
	if next.Approved && !prev.Approved {
		next.ApprovalSeq++
	}
	next.Approvers = approvers(current.Reviews)
	next.ChangeRequests = changeRequestIDs(current.Reviews)
	requested := len(newChangeRequests(prev, current.Reviews)) > 0
	if requested && (len(prev.ChangeRequests) == 0 || prev.ChangesHead != next.HeadSHA) {
		next.ChangesSeq++
		next.ChangesHead = next.HeadSHA
	}

	open := next.State == records.PROpen
	var cs Changes
	add := func(c Change, happened bool) {
		if happened {
			cs = append(cs, c)
		}
	}
	add(FirstSeen, old == nil)
	add(ReadyForReview, prev.Draft && !next.Draft)
	add(ReviewerRequested, next.ReviewRequests > prev.ReviewRequests)
	add(TeamRequested, len(next.Teams) > len(prev.Teams))
	add(LabelsChanged, !slices.Equal(next.Labels, nonNil(prev.Labels)))
	add(NewHead, next.HeadSHA != "" && next.HeadSHA != prev.HeadSHA)
	add(Approved, open && next.Approved && !prev.Approved)
	add(ApprovalLost, open && !next.Approved && prev.Approved)
	add(ChangesRequested, open && requested)
	add(Merged, next.State == records.PRMerged && prev.State != records.PRMerged)
	add(Closed, next.State == records.PRClosed && prev.State != records.PRClosed)
	add(Reopened, open && prev.State == records.PRClosed)
	return next, cs
}

func state(s githubapp.PRState) records.PRState {
	switch s {
	case githubapp.PRMerged:
		return records.PRMerged
	case githubapp.PRClosed:
		return records.PRClosed
	}
	return records.PROpen
}

// sortedLabels gives the labels in order, so that GitHub listing them in
// another order is not a change.
func sortedLabels(labels []string) []string {
	out := slices.Clone(nonNil(labels))
	slices.Sort(out)
	return slices.Compact(out)
}

// teamsEver adds the teams requested now, and the team a webhook named, to
// the teams ever requested.
func teamsEver(before []records.TeamID, now []githubapp.Team, hint records.TeamID) []records.TeamID {
	out := slices.Clone(nonNil(before))
	for _, t := range now {
		out = append(out, records.TeamID(t.ID))
	}
	if hint != 0 {
		out = append(out, hint)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// approvers gives the logins whose latest review approves, in GitHub's
// order.
func approvers(reviews []githubapp.Review) []string {
	out := []string{}
	for _, r := range reviews {
		if r.State == githubapp.ReviewApproved && r.Login != "" {
			out = append(out, r.Login)
		}
	}
	return out
}

// changeRequestIDs gives the IDs of the reviews that request changes, in
// order, so that GitHub listing them in another order is not a change.
func changeRequestIDs(reviews []githubapp.Review) []string {
	out := []string{}
	for _, r := range reviews {
		if r.State == githubapp.ReviewChangesRequested {
			out = append(out, r.ID)
		}
	}
	slices.Sort(out)
	return out
}

// newChangeRequests gives the reviews that request changes and that the
// record prev does not hold, in GitHub's order. Each is a review of its own,
// so a reviewer who requests changes again is in it again.
func newChangeRequests(prev records.PullRequest, reviews []githubapp.Review) []githubapp.Review {
	var out []githubapp.Review
	for _, r := range reviews {
		if r.State == githubapp.ReviewChangesRequested && !slices.Contains(prev.ChangeRequests, r.ID) {
			out = append(out, r)
		}
	}
	return out
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
