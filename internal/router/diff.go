package router

import (
	"cmp"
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
	return !pr.Draft && hasEveryReview(pr)
}

// hasEveryReview is ReviewsComplete for a pull request that may be a draft.
func hasEveryReview(pr githubapp.PullRequest) bool {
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
// are now. requested is a team that a webhook says was requested as a reviewer,
// or zero: that cannot go stale, although GitHub may have removed the request
// since.
//
// The new record keeps old's version and expiry, so that saving it is a
// versioned write. Approval and changes requested are reported only for an
// open pull request: one that has merged or closed reports that instead.
func Diff(ref records.PRRef, old *records.PullRequest, current githubapp.PullRequest, requested records.TeamID) (records.PullRequest, Changes) {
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
	next.Labels = SortedLabels(current.Labels)
	next.ReviewRequests = current.ReviewRequests
	next.Teams = teamsEver(prev.Teams, current.RequestedTeams, requested)
	next.Approved = ReviewsComplete(current)
	next.ApprovalSeq = prev.ApprovalSeq
	if next.Approved && !prev.Approved {
		next.ApprovalSeq++
	}
	next.Approvers = approvers(current.Reviews)
	next.ApprovingReviews = reviewIDs(current.Reviews, githubapp.ReviewApproved)
	next.Approvals = approvals(prev, current)
	next.ChangeRequests = reviewIDs(current.Reviews, githubapp.ReviewChangesRequested)
	asked := len(NewChangeRequests(prev, current.Reviews)) > 0
	if asked && (len(prev.ChangeRequests) == 0 || prev.ChangesHead != next.HeadSHA) {
		next.Round++
		next.ChangesHead = next.HeadSHA
		next.ChangesTold = nil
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
	add(ChangesRequested, open && asked)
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

// SortedLabels gives the labels in order, so that GitHub listing them in
// another order is not a change.
func SortedLabels(labels []string) []string {
	out := slices.Clone(nonNil(labels))
	slices.Sort(out)
	return slices.Compact(out)
}

// teamsEver adds the teams requested now, and the team a webhook named, to
// the teams ever requested.
func teamsEver(before []records.TeamID, now []githubapp.Team, requested records.TeamID) []records.TeamID {
	out := slices.Clone(nonNil(before))
	for _, t := range now {
		out = append(out, records.TeamID(t.ID))
	}
	if requested != 0 {
		out = append(out, requested)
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

// approvals brings the approvals on record up to date with the pull request as
// it is now. One that was given and no longer stands is needed again while the
// pull request is open, is not a draft and lacks a review it needs. If the
// reviewer asks for changes instead, the next step is the author's, so nothing
// is needed of the reviewer yet. An approval that goes while none of that holds
// stays gone, and is needed again once it does. A team's approval that stands
// names who gives it.
func approvals(prev records.PullRequest, pr githubapp.PullRequest) []records.Approval {
	var out []records.Approval
	for _, a := range prev.Approvals {
		a.Reviewers = slices.Clone(a.Reviewers)
		out = append(out, a)
	}
	// of gives a team's place in out, adding the team if it is not there.
	of := func(team records.TeamID) *records.Approval {
		i := slices.IndexFunc(out, func(a records.Approval) bool { return a.Team == team })
		if i < 0 {
			i, out = len(out), append(out, records.Approval{Team: team})
		}
		return &out[i]
	}
	give := func(a *records.Approval) {
		if a.State != records.ApprovalGiven {
			a.State = records.ApprovalGiven
			a.Seq++
		}
	}
	for _, r := range slices.Concat(pr.Reviews, pr.Dismissed) {
		for _, t := range r.Teams {
			a := of(records.TeamID(t))
			if r.Login != "" && !slices.Contains(a.Reviewers, r.Login) {
				a.Reviewers = append(a.Reviewers, r.Login)
				slices.Sort(a.Reviewers)
			}
			// GitHub names a review's teams a moment after the review, so the
			// webhook about an approval may not have seen them. A dismissed
			// review that was an approval when last seen was given for them.
			if r.State == githubapp.ReviewDismissed && slices.Contains(prev.ApprovingReviews, r.ID) {
				give(a)
			}
		}
	}
	every := hasEveryReview(pr)
	if every {
		of(0)
	}
	slices.SortFunc(out, func(a, b records.Approval) int { return cmp.Compare(a.Team, b.Team) })

	waits := pr.State == githubapp.PROpen && !pr.Draft && !every
	for i := range out {
		a := &out[i]
		given, refused, by := standing(*a, pr.Reviews)
		if a.Team == 0 {
			// PullRequest.Approvers holds these.
			given, by = every, nil
		}
		switch {
		case given:
			give(a)
		case a.State == records.ApprovalGiven:
			a.State = records.ApprovalGone
		}
		if a.State == records.ApprovalGone && waits && !refused {
			a.State = records.ApprovalNeededAgain
		}
		a.Approvers = by
	}
	return out
}

// standing says whether one of a team's reviewers approves, and whether one
// requests changes. With no team, any reviewer counts. An approval that names no
// team may be too new for GitHub to have named them, so it is taken to be for
// the teams its reviewer has reviewed for before. Once a team's approval is
// given, it stands for as long as one of its reviewers approves, whichever
// teams GitHub names for the review by then: only a dismissal or a request for
// changes takes it away.
//
// by are the logins to name as the approvers, in GitHub's order: those who
// approve for the team, or whose approval names no team yet. A reviewer whose
// approval names only other teams keeps the approval standing. They are named
// only if they were before and nobody approves for the team.
func standing(a records.Approval, reviews []githubapp.Review) (given, refused bool, by []string) {
	var before []string
	own := false
	for _, r := range reviews {
		named := a.Team == 0 || slices.Contains(r.Teams, int64(a.Team))
		known := slices.Contains(a.Reviewers, r.Login)
		switch r.State {
		case githubapp.ReviewApproved:
			if !named && (!known || len(r.Teams) > 0 && a.State != records.ApprovalGiven) {
				continue
			}
			given = true
			theirs := named || len(r.Teams) == 0
			own = own || theirs
			switch {
			case r.Login == "":
			case theirs:
				by = append(by, r.Login)
			case slices.Contains(a.Approvers, r.Login):
				before = append(before, r.Login)
			}
		case githubapp.ReviewChangesRequested:
			refused = refused || named || known
		}
	}
	if !own {
		by = before
	}
	return given, refused, by
}

// ReReviews gives the teams whose approval is needed again and was not before,
// or has been given and lost since, with zero for the approval of the pull
// request as a whole.
func ReReviews(prev, next records.PullRequest) []records.TeamID {
	var out []records.TeamID
	for _, a := range next.Approvals {
		before := prev.Approval(a.Team)
		if a.State == records.ApprovalNeededAgain && (before.State != a.State || before.Seq != a.Seq) {
			out = append(out, a.Team)
		}
	}
	return out
}

// TeamApprovals gives the teams whose approval stands on an open pull request
// that is not a draft, and did not before: it is new, it has been lost and
// given again, or the pull request has been reopened or marked ready since. The
// pull request as a whole is left out: its approval is the Approved change.
// An approval given again across a draft or a close keeps its Seq, so the
// follow-up's key stops it being told twice.
func TeamApprovals(prev, next records.PullRequest) []records.TeamID {
	reviewable := func(pr records.PullRequest) bool { return pr.State == records.PROpen && !pr.Draft }
	if !reviewable(next) {
		return nil
	}
	var out []records.TeamID
	for _, a := range next.Approvals {
		if a.Team == 0 || a.State != records.ApprovalGiven {
			continue
		}
		before := prev.Approval(a.Team)
		if !reviewable(prev) || before.State != records.ApprovalGiven || before.Seq != a.Seq {
			out = append(out, a.Team)
		}
	}
	return out
}

// TeamApprovers gives, for each of the teams, the logins whose latest review
// approves for it, in GitHub's order, when the approval is new. A review that
// names no team yet counts for a team its author has reviewed for before, as
// standing has it. For as long as an approval stands, Approval.Approvers has them.
func TeamApprovers(pr records.PullRequest, teams []records.TeamID, reviews []githubapp.Review) map[records.TeamID][]string {
	out := map[records.TeamID][]string{}
	for _, team := range teams {
		out[team] = nil
		for _, r := range reviews {
			if r.State != githubapp.ReviewApproved || r.Login == "" {
				continue
			}
			named := slices.Contains(r.Teams, int64(team))
			known := len(r.Teams) == 0 && slices.Contains(pr.Approval(team).Reviewers, r.Login)
			if named || known {
				out[team] = append(out[team], r.Login)
			}
		}
	}
	return out
}

// reviewIDs gives the IDs of the reviews in a state, in order, so that GitHub
// listing them in another order is not a change.
func reviewIDs(reviews []githubapp.Review, state string) []string {
	out := []string{}
	for _, r := range reviews {
		if r.State == state {
			out = append(out, r.ID)
		}
	}
	slices.Sort(out)
	return out
}

// NewChangeRequests gives the reviews that request changes and that the
// record prev does not hold, in GitHub's order. Each is a review of its own,
// so a reviewer who requests changes again is in it again.
func NewChangeRequests(prev records.PullRequest, reviews []githubapp.Review) []githubapp.Review {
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

// LackingTeams gives the teams that an approval may yet be named for: those
// requested now or before that neither old holds as approved nor an approval
// names. It gives none unless the pull request is open, is not a draft, and
// has an approval that names no team and that old does not hold.
func LackingTeams(old records.PullRequest, current githubapp.PullRequest) []records.TeamID {
	if current.State != githubapp.PROpen || current.Draft {
		return nil
	}
	if !slices.ContainsFunc(current.Reviews, func(r githubapp.Review) bool {
		return r.State == githubapp.ReviewApproved && len(r.Teams) == 0 && !slices.Contains(old.ApprovingReviews, r.ID)
	}) {
		return nil
	}
	var out []records.TeamID
	for _, t := range teamsEver(old.Teams, current.RequestedTeams, 0) {
		named := slices.ContainsFunc(current.Reviews, func(r githubapp.Review) bool {
			return r.State == githubapp.ReviewApproved && slices.Contains(r.Teams, int64(t))
		})
		if !named && old.Approval(t).State != records.ApprovalGiven {
			out = append(out, t)
		}
	}
	return out
}
