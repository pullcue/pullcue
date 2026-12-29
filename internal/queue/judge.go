// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/settings"
)

// late says whether an entry is told as a late one. An offer never is.
func late(e records.Entry, now time.Time) bool {
	return e.Event != records.EventOffer && now.Sub(e.Happened) > lateAfter
}

// lateWhenQueued says whether an entry was late already when it was queued.
func lateWhenQueued(e records.Entry) bool { return late(e, e.Queued) }

// expired says whether an entry has waited too long to be told.
func expired(e records.Entry, now time.Time) bool { return now.Sub(e.Queued) > expireAfter }

// kinds are the kinds of notification that a person's settings are asked about,
// for each event.
var kinds = map[records.Event]records.Kind{
	records.EventReviewsComplete:  settings.ReviewsComplete,
	records.EventChangesRequested: settings.ChangesRequested,
	records.EventChecksFailed:     settings.ChecksFailed,
	records.EventWorkflowFailed:   settings.WorkflowFailed,
}

// The reasons for not telling an entry, for the log.
const (
	whyLife        = "PullCue no longer has a record of the pull request"
	whyDestination = "the author's notifications no longer go there"
	whyRule        = "the channel notification rule was deleted"
	whyUnmatched   = "the channel notification rule no longer covers the pull request"
	whyIgnored     = "the author ignores this workflow"
	whyTold        = "it was sent already"
	whyUntrue      = "the pull request has changed, so it is no longer true"
)

// personal is what is known of the person an entry is for.
type personal struct {
	// here is whether the delivery sends their notifications to the destination.
	here   bool
	person records.Person
	repo   records.PersonRepo
}

// wantsPersonal says whether an entry for a person is still wanted, and if not
// why. It is the test the router makes, with the settings as they are now. An
// offer is wanted as long as it can reach them.
func wantsPersonal(e records.Entry, d records.DeliveryName, p personal, pr records.PullRequest) (why string) {
	if !p.here {
		return whyDestination
	}
	kind, ok := kinds[e.Event]
	if !ok {
		return ""
	}
	if send, why := settings.Decide(p.person, p.repo, d, kind, pr); !send {
		return why
	}
	if e.Event == records.EventWorkflowFailed && slices.ContainsFunc(pr.Runs, func(r records.FailedRun) bool {
		return r.ID == e.Run && settings.IgnoresWorkflow(p.repo.Filters, r.Workflow)
	}) {
		return whyIgnored
	}
	return ""
}

// wantsChannel says whether an entry for a channel is still wanted under the rule
// that decides for the channel, and if not why. A first post is wanted only if
// the rule still names the repository and still matched the pull request when
// the rules were last tested. If the channel has a post, there is none to make,
// and the entry brings the post up to date as any other does.
func wantsChannel(e records.Entry, r records.Rule, found bool, shown records.Shown, pr records.PullRequest) (why string) {
	switch {
	case !found:
		return whyRule
	case e.Event != records.EventNeedsReview || shown.HasTold(records.PostKey):
		return ""
	case !slices.ContainsFunc(r.Repositories, func(repo records.RuleRepository) bool { return repo.ID == e.PR.Repository }),
		!slices.ContainsFunc(pr.Channels, func(c records.PRChannel) bool {
			return c.Delivery == e.Delivery && c.Channel == e.Destination && c.Rule == r.Number && c.Matched
		}):
		return whyUnmatched
	}
	return ""
}

// decidingRule is the number of the rule that decides for a channel's entry: the
// one that made the channel's post, or if it has none the entry's.
func decidingRule(e records.Entry, shown records.Shown) int {
	if shown.HasTold(records.PostKey) {
		return shown.Rule
	}
	return e.Rule
}

// eventKey is the event key of an entry as it counts now. It is empty for an
// event that has none, and for checks that failed, which have one each.
func eventKey(e records.Entry, pr records.PullRequest) string {
	if e.Event == records.EventChangesRequested {
		return records.ChangesRequestedKey(e.Reviewer, pr.Round)
	}
	return e.Key
}

// holds says whether what an entry tells is still so. team is the team of the
// rule that decides for a channel, checks are the checks that count for a
// person, and repo is their record for the repository.
//
// An approval, its loss and a close hold only if their key is the one that the
// router would give them for the rule now, so an entry about a team that the
// rule does not name does not hold.
func holds(e records.Entry, pr records.PullRequest, team records.TeamID, shown records.Shown, checks []records.FailedCheck, repo records.PersonRepo) bool {
	open := pr.State == records.PROpen
	ready := open && !pr.Draft
	approval := pr.Approval(team)
	switch e.Event {
	case records.EventReviewsComplete:
		return ready && pr.Approved && e.Key == records.ReviewsCompleteKey(pr.ApprovalSeq)
	case records.EventChangesRequested:
		return open && slices.ContainsFunc(pr.Requests, func(r records.ChangeRequest) bool { return r.Reviewer() == e.Reviewer })
	case records.EventChecksFailed:
		return open && pr.HeadSHA == e.Head && slices.ContainsFunc(checks, func(c records.FailedCheck) bool {
			return !shown.HasTold(records.CheckFailedKey(e.Head, c.Name))
		})
	case records.EventWorkflowFailed, records.EventMerged:
		return true
	case records.EventOffer:
		return repo.State == records.RepoOffered && repo.Offer == ""
	case records.EventNeedsReview:
		return ready
	case records.EventApproved:
		whole := pr.Approved && e.Key == records.ApprovedKey(0, pr.ApprovalSeq)
		own := team != 0 && approval.State == records.ApprovalGiven && e.Key == records.ApprovedKey(team, approval.Seq)
		return ready && (whole || own)
	case records.EventReviewAgain:
		return ready && approval.State == records.ApprovalNeededAgain && e.Key == records.ReviewAgainKey(team, approval.Seq)
	case records.EventClosed:
		return pr.State == records.PRClosed && e.Key == records.ClosedKey(pr.ClosedAt)
	}
	// EventChanged only brings the post up to date.
	return false
}

// countingChecks gives the checks that had failed on a head commit and count for
// a person.
func countingChecks(pr records.PullRequest, head string, f records.RepoFilters) []records.FailedCheck {
	if pr.Checks.Head != head {
		return nil
	}
	return router.CountingChecks(pr.Checks.Failed, f)
}

// listedChecks gives the checks that a message about failed checks lists: those
// of the record that count or that the author has been told about, and then the
// others they have been told about, which have passed since.
func listedChecks(pr records.PullRequest, head string, counting []records.FailedCheck, shown records.Shown) []records.FailedCheck {
	var out []records.FailedCheck
	listed := map[string]bool{}
	add := func(c records.FailedCheck) {
		if !listed[c.Name] {
			listed[c.Name] = true
			out = append(out, c)
		}
	}
	if pr.Checks.Head == head {
		for _, c := range pr.Checks.Failed {
			if shown.HasTold(records.CheckFailedKey(head, c.Name)) || slices.ContainsFunc(counting, func(x records.FailedCheck) bool { return x.Name == c.Name }) {
				add(c)
			}
		}
	}
	for _, key := range shown.Told {
		if on, name, ok := records.ParseCheckFailedKey(key); ok && on == head {
			add(records.FailedCheck{Name: name})
		}
	}
	return out
}

// tell gives a shown record as it is once an item has been told.
func tell(s records.Shown, it Item) records.Shown {
	s.Told = slices.Clone(s.Told)
	add := func(key string) {
		if !s.HasTold(key) {
			s.Told = append(s.Told, key)
		}
	}
	switch it.Entry.Event {
	case records.EventOffer:
		// The person's record for the repository holds the offer.
	case records.EventNeedsReview:
		add(records.PostKey)
		s.Rule = it.Rule.Number
		// The post asks for the review itself, so that its approval was lost is
		// not told as well.
		if a := it.PR.Approval(it.Rule.TeamID()); a.State == records.ApprovalNeededAgain {
			add(records.ReviewAgainKey(a.Team, a.Seq))
		}
	case records.EventChecksFailed:
		s.Told = slices.DeleteFunc(s.Told, func(key string) bool {
			head, _, check := records.ParseCheckFailedKey(key)
			return check && head != it.Entry.Head
		})
		for _, c := range it.Checks {
			add(records.CheckFailedKey(it.Entry.Head, c.Name))
		}
	default:
		add(it.key)
	}
	return s
}

// tellApproval gives a shown record as it is once a message has said that the pull
// request of an item is approved.
func tellApproval(s records.Shown, it Item) records.Shown {
	var keys []string
	if it.PR.Approved {
		keys = append(keys, records.ApprovedKey(0, it.PR.ApprovalSeq))
	}
	if a := it.PR.Approval(it.Rule.TeamID()); a.Team != 0 && a.State == records.ApprovalGiven {
		keys = append(keys, records.ApprovedKey(a.Team, a.Seq))
	}
	s.Told = slices.Clone(s.Told)
	for _, key := range keys {
		if !s.HasTold(key) {
			s.Told = append(s.Told, key)
		}
	}
	return s
}

// subject is a pull request that a job is about, as its destination knows it.
type subject struct {
	pr    records.PullRequest
	found bool
	// stored is the destination's shown record as it is in the store, and shown
	// the same as it counts: empty if it was made for an earlier record of the
	// pull request.
	stored, shown records.Shown
	// view is shown as it is once the job's entries so far have been told, which
	// is how the next is judged.
	view records.Shown
	// handled is set once the delivery has handled an entry about it, so that
	// shown is as things stand after that.
	handled bool
}

// judge reads what a job's entries are decided from, each record once.
type judge struct {
	db       *records.DB
	delivery Delivery
	to       router.Destination

	subjects map[records.PRRef]*subject
	// order has the pull requests of subjects in the order they came.
	order  []records.PRRef
	rules  map[int]*records.Rule
	people map[personAt]personal
}

// personAt is a person and a repository of theirs.
type personAt struct {
	account records.GitHubUserID
	repo    records.RepositoryID
}

func newJudge(db *records.DB, d Delivery, to router.Destination) *judge {
	return &judge{db: db, delivery: d, to: to, subjects: map[records.PRRef]*subject{}, rules: map[int]*records.Rule{}, people: map[personAt]personal{}}
}

// decide says what an entry is worth now. The item is empty at the level Nothing.
func (j *judge) decide(ctx context.Context, e records.Entry) (it Item, why string, err error) {
	s, err := j.subject(ctx, e.PR)
	if err != nil {
		return Item{}, "", err
	}
	if !s.found || s.pr.Life != e.Life {
		return Item{}, whyLife, nil
	}
	it = Item{Entry: e, PR: s.pr, Notes: s.shown.Notes, key: eventKey(e, s.pr)}
	var so bool
	if e.Account != 0 {
		p, err := j.person(ctx, e.Account, e.PR.Repository)
		if err != nil {
			return Item{}, "", err
		}
		if why := wantsPersonal(e, j.to.Delivery, p, s.pr); why != "" {
			return Item{}, why, nil
		}
		var counting []records.FailedCheck
		if e.Event == records.EventChecksFailed {
			counting = countingChecks(s.pr, e.Head, p.repo.Filters)
			it.Checks = listedChecks(s.pr, e.Head, counting, s.view)
		}
		so = holds(e, s.pr, 0, s.view, counting, p.repo)
	} else {
		r, err := j.rule(ctx, decidingRule(e, s.view))
		if err != nil {
			return Item{}, "", err
		}
		if r != nil {
			it.Rule = *r
		}
		if why := wantsChannel(e, it.Rule, r != nil, s.view, s.pr); why != "" {
			return Item{}, why, nil
		}
		it.Shows, it.State = s.shown.State, router.StateFor(s.pr, it.Rule.TeamID())
		so = holds(e, s.pr, it.Rule.TeamID(), s.view, nil, records.PersonRepo{})
	}
	switch {
	case it.key != "" && s.view.HasTold(it.key):
		why = whyTold
	case !so:
		why = whyUntrue
	default:
		it.Level = Tell
		s.view = tell(s.view, it)
		return it, "", nil
	}
	if e.Account != 0 {
		return Item{}, why, nil
	}
	it.Level = UpdateOnly
	return it, why, nil
}

func (j *judge) subject(ctx context.Context, ref records.PRRef) (*subject, error) {
	if s, ok := j.subjects[ref]; ok {
		return s, nil
	}
	s := &subject{}
	var err error
	if s.pr, s.found, err = j.db.PR(ctx, ref); err != nil {
		return nil, err
	}
	if s.stored, err = j.db.Shown(ctx, ref, j.to.Delivery, j.to.Name); err != nil {
		return nil, err
	}
	s.shown = s.stored
	if s.stored.Life != s.pr.Life {
		s.shown.Told, s.shown.State, s.shown.Rule, s.shown.Notes = nil, "", 0, nil
		s.shown.Life = s.pr.Life
	}
	s.view = s.shown
	j.subjects[ref], j.order = s, append(j.order, ref)
	return s, nil
}

// repository is the name of a pull request's repository as owner/name, or empty if
// no record that says it has been read.
func (j *judge) repository(ref records.PRRef) string {
	if s := j.subjects[ref]; s != nil {
		return s.pr.Repository
	}
	return ""
}

func (j *judge) rule(ctx context.Context, n int) (*records.Rule, error) {
	if r, ok := j.rules[n]; ok {
		return r, nil
	}
	r, found, err := j.db.Rule(ctx, n)
	if err != nil {
		return nil, err
	}
	j.rules[n] = nil
	if found {
		j.rules[n] = &r
	}
	return j.rules[n], nil
}

// errDelivery is a delivery that panicked.
var errDelivery = errors.New("the delivery failed")

// destination asks the delivery where it sends an account's notifications.
func (j *judge) destination(ctx context.Context, id records.GitHubUserID) (name string, reaches bool, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%w while it looked for a destination: %v\n%s", errDelivery, p, debug.Stack())
		}
	}()
	return j.delivery.Destination(ctx, id)
}

func (j *judge) person(ctx context.Context, id records.GitHubUserID, repo records.RepositoryID) (personal, error) {
	at := personAt{account: id, repo: repo}
	if p, ok := j.people[at]; ok {
		return p, nil
	}
	var p personal
	name, reaches, err := j.destination(ctx, id)
	if err != nil {
		return personal{}, err
	}
	if p.here = reaches && name == j.to.Name; p.here {
		if p.person, _, err = j.db.Person(ctx, id); err != nil {
			return personal{}, err
		}
		if p.repo, _, err = j.db.PersonRepo(ctx, id, repo); err != nil {
			return personal{}, err
		}
	}
	j.people[at] = p
	return p, nil
}
