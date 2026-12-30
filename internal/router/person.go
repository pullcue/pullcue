// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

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
	p.tellChecks()
	if p.Run != nil {
		p.tellRun()
	}
	if p.GitHub != nil && p.next.State == records.PROpen && !p.next.Draft && offerDue(p.Author.Repo, p.Author.RepoFound, p.now) {
		// The offer is about a repository, and the answer to it holds for every
		// delivery, so one place is enough.
		p.queue(p.Author.Destinations[0], records.Entry{Event: records.EventOffer, Account: p.next.AuthorID})
	}
}

// tellChecks queues the checks that failed on the head commit, if one that counts
// for the author fails that did not before. The record says that a check has failed
// whether or not anyone was told, so the check that a webhook reports is queued
// again for a destination that has not been told of it. A look's pass has no such
// webhook, so it queues them for a destination that has not been told of one of them.
func (p *pass) tellChecks() {
	e := records.Entry{Event: records.EventChecksFailed, Head: p.next.HeadSHA}
	before := len(p.entries)
	switch {
	case newFailure(p.prev.Checks, p.next.Checks, p.Author.Repo.Filters):
		p.tell(settings.ChecksFailed, e)
	case p.failedAgain():
		key := records.CheckFailedKey(p.next.HeadSHA, p.FailedCheck)
		p.tellThose(settings.ChecksFailed, e, func(d Destination) bool {
			return !shownTo(p.Shown, d.Delivery, d.Name, p.prev.Life).HasTold(key)
		})
	case p.FromLook && p.next.State == records.PROpen && p.Happened.After(p.next.Checks.Queued):
		// An entry queued since the time that the round or the look goes by is about
		// every check that has failed, so one that goes on queues no other.
		p.tellThose(settings.ChecksFailed, e, p.untoldCheck)
	}
	if len(p.entries) > before {
		p.next.Checks.Queued = p.now
	}
}

// failedAgain says whether the check that a webhook reports as failed counts for
// the author and still fails, and failed after an entry about the commit's checks
// was last queued. That entry is about every check that had failed by then, so the
// webhooks of checks that fail together, and a webhook that is delivered again,
// queue no more of them.
func (p *pass) failedAgain() bool {
	return p.FailedCheck != "" && p.next.State == records.PROpen && p.Happened.After(p.next.Checks.Queued) &&
		slices.ContainsFunc(CountingChecks(p.next.Checks.Failed, p.Author.Repo.Filters), func(c records.FailedCheck) bool { return c.Name == p.FailedCheck })
}

// untoldCheck says whether a check that counts for the author fails on the head
// commit and a destination has not been told of it.
func (p *pass) untoldCheck(d Destination) bool {
	shown := shownTo(p.Shown, d.Delivery, d.Name, p.prev.Life)
	return slices.ContainsFunc(CountingChecks(p.next.Checks.Failed, p.Author.Repo.Filters), func(c records.FailedCheck) bool {
		return !shown.HasTold(records.CheckFailedKey(p.next.HeadSHA, c.Name))
	})
}

// tell queues an entry for each of the author's destinations where their
// settings ask for the kind of notification.
func (p *pass) tell(k records.Kind, e records.Entry) {
	p.tellThose(k, e, func(Destination) bool { return true })
}

// tellThose is tell for the destinations that to accepts.
func (p *pass) tellThose(k records.Kind, e records.Entry, to func(Destination) bool) {
	e.Account = p.next.AuthorID
	for _, d := range p.Author.Destinations {
		if !to(d) {
			continue
		}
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
