package router

import (
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
)

// offerAgain is how old the record of an offer that was never sent must be for
// the repository to be offered again. By then the offer has expired or the chat
// platform has refused it.
const offerAgain = 24 * time.Hour

// personal queues what the author is told, as their settings ask for it.
func (p *pass) personal() {
	if p.next.AuthorID <= 0 || len(p.Author.Destinations) == 0 {
		return
	}
	if p.changes.Has(Approved) {
		p.tell(settings.ReviewsComplete, records.Entry{Event: records.EventReviewsComplete, Key: records.ReviewsCompleteKey(p.next.ApprovalSeq)})
	}
	if p.changes.Has(ChangesRequested) {
		for _, r := range NewChangeRequests(p.prev, p.GitHub.Reviews) {
			p.tell(settings.ChangesRequested, records.Entry{Event: records.EventChangesRequested, Reviewer: changeRequest(r).Reviewer()})
		}
	}
	if newFailure(p.prev.Checks, p.next.Checks, p.Author.Repo.Filters) {
		p.tell(settings.ChecksFailed, records.Entry{Event: records.EventChecksFailed, Head: p.next.HeadSHA})
	}
	if p.Run != nil {
		p.tellRun()
	}
	if p.GitHub != nil && p.next.State == records.PROpen && !p.next.Draft && offerDue(p.Author.Repo, p.Author.RepoFound, p.now) {
		// The offer is about a repository, and the answer to it holds for every
		// delivery, so one place is enough.
		p.queue(p.Author.Destinations[0], records.Entry{Event: records.EventOffer, Account: p.next.AuthorID})
	}
}

// tell queues an entry for each of the author's destinations where their
// settings ask for the kind of notification.
func (p *pass) tell(k records.Kind, e records.Entry) {
	e.Account = p.next.AuthorID
	for _, d := range p.Author.Destinations {
		if send, why := settings.Decide(p.Author.Person, p.Author.Repo, d.Delivery, k, p.next); !send {
			p.skip(d, e.Event, why)
			continue
		}
		p.queue(d, e)
	}
}

func (p *pass) skip(d Destination, ev records.Event, why string) {
	p.Skipped = append(p.Skipped, Skipped{Destination: d, Event: ev, Why: why})
}

// offerDue says whether an author is offered notifications about a repository:
// they have no record for it, or one that says it was offered, with no message
// and too old for the message to be still on its way.
func offerDue(r records.PersonRepo, found bool, now time.Time) bool {
	return !found || r.State == records.RepoOffered && r.Offer == "" && now.Sub(r.ChangedAt) > offerAgain
}

// OfferRecord gives the record of the author's repository that has to be written
// before an offer's entry is put in the queue, from the one there is. The entry
// is put in the queue whether or not the record has to be written. write is false
// if the one there is stays: it has been written for this entry already, by a
// pass that did not finish, or for another offer, or the author has decided in
// the meantime.
func OfferRecord(e records.Entry, repository string, r records.PersonRepo, found bool) (offered records.PersonRepo, write bool) {
	if !offerDue(r, found, e.Queued) {
		return r, false
	}
	if !found {
		r = records.PersonRepo{
			Person:         e.Account,
			Repository:     e.PR.Repository,
			RepositoryName: repository,
			State:          records.RepoOffered,
			Filters:        settings.DefaultFilters(),
		}
	}
	r.ChangedAt = e.Queued
	return r, true
}

// failedOn gives the checks that have failed on a head commit as the record
// holds them.
func failedOn(head string, checks []githubapp.Check) records.HeadChecks {
	out := records.HeadChecks{Head: head, Failed: []records.FailedCheck{}}
	for _, c := range checks {
		if c.Failed() {
			out.Failed = append(out.Failed, records.FailedCheck(c))
		}
	}
	return out
}

// CountingChecks gives those of a record's failed checks that count for a
// person: only the required ones if their filters say so, and none that they
// ignore.
func CountingChecks(failed []records.FailedCheck, f records.RepoFilters) []records.FailedCheck {
	var checks []githubapp.Check
	for _, c := range failed {
		checks = append(checks, githubapp.Check(c))
	}
	var out []records.FailedCheck
	for _, c := range settings.FailedChecks(checks, f.RequiredChecksOnly, f.IgnoreChecks) {
		out = append(out, records.FailedCheck(c))
	}
	return out
}

// newFailure says whether a check that counts for a person fails that did not
// before, or that failed on another head commit.
func newFailure(before, now records.HeadChecks, f records.RepoFilters) bool {
	return slices.ContainsFunc(CountingChecks(now.Failed, f), func(c records.FailedCheck) bool { return !hasFailed(before, now.Head, c.Name) })
}

// hasFailed says whether a record has a check as failed on a head commit.
func hasFailed(c records.HeadChecks, head, name string) bool {
	return c.Head == head && slices.ContainsFunc(c.Failed, func(f records.FailedCheck) bool { return f.Name == name })
}
