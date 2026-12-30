// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package router decides what follows from a webhook about a pull request: what
// happened to the pull request, what is written down about it, and who is told
// what. It reads and writes nothing. What it needs is handed to it, and what it
// decides is handed back, so that every rule about what is sent, to whom and
// when can be tested as a function.
package router

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// Retention is how long after a pull request closes everything stored about it
// is kept.
const Retention = 30 * 24 * time.Hour

// changedInterval is how long after an entry was last queued for a channel its
// post may be brought up to date, if nothing happened that would do so.
const changedInterval = 10 * time.Minute

// Input is everything that one pass over a pull request decides from.
type Input struct {
	Ref records.PRRef
	// Old is the pull request's record. It is nil if there is none.
	Old *records.PullRequest
	// GitHub is the pull request as just read from GitHub, with its checks if
	// they were asked for. It is nil for a workflow run, which needs no read.
	GitHub *githubapp.PullRequest
	// RequestedTeam is the team a review_requested webhook names, or zero.
	RequestedTeam records.TeamID
	// FromLook is set when a round or a look at the repository calls for the pass, and
	// no webhook. The webhook that named a requested team may have been missed, and
	// GitHub withdraws the request when a member reviews. So a team that a review
	// names is taken to have been requested.
	FromLook bool
	// LabelsWaited is set at the end of a wait for labels, so that the rules are
	// tested although nothing changed.
	LabelsWaited bool
	// AboutCheck is set when a check calls for the pass, and FailedCheck is its
	// name if a webhook reports that it failed on the head commit.
	AboutCheck  bool
	FailedCheck string
	// Run is the failed workflow run that a webhook reports, or nil.
	Run *records.FailedRun
	// Kept is set when the pass handles a failure that was kept for a commit, as
	// KeptCounts says, and not a webhook.
	Kept bool

	// Rules are all the rules, in number order, and Delivery is the delivery
	// their channels are on.
	Rules    []records.Rule
	Delivery records.DeliveryName
	Author   Author
	// Shown is what the pull request's destinations have been told and shown.
	Shown []records.Shown

	// Happened is when the webhook took place, as Happened gives it. At the end
	// of a wait for labels it is when the wait was due to end. In a look's pass it
	// is the time that the look dates what it finds at.
	Happened time.Time
	// GitHubDelivery is GitHub's ID of that webhook, for the log. It is empty in a
	// look's pass.
	GitHubDelivery string
	Now            time.Time
	// Life is a random value, for the record if it has none.
	Life string
}

// Author is what is known of a pull request's author. It is the zero value for
// one who has not linked their account.
type Author struct {
	// Destinations are where the deliveries send the author's notifications, in
	// the order the deliveries are shown.
	Destinations []Destination
	Person       records.Person
	// Repo is their record for the pull request's repository, or the zero value
	// if RepoFound is false.
	Repo      records.PersonRepo
	RepoFound bool
}

// Destination is one place that a delivery sends to.
type Destination struct {
	Delivery records.DeliveryName
	// Name is the delivery's own name for the place.
	Name string
}

// Decision is what follows from an Input.
type Decision struct {
	// Record is the pull request's new record. The entries to queue are the
	// ones it owes, and it has its expiry.
	Record records.PullRequest
	// Save is whether the record has to be saved. It does not if nothing changed
	// and nothing is owed, by the old record either, and a check or a workflow run
	// calls for the pass.
	//
	// Any other pass saves whatever it found. A change of the pull request can be
	// undone again, and the pass of the second webhook then finds the record as it
	// was. Its save makes the pass of the first lose its own, if that one read
	// GitHub before the second change and has not saved yet. A look's pass stands in
	// for webhooks that were missed, so it saves as theirs would. A check's pass needs
	// no such save, because every change of the pull request has a webhook of its
	// own. Many checks can fail at once, and their passes would hold each other up.
	// One that finds nothing but another update time on GitHub does save it, so that
	// the record says how far it is up to date. The passes of the other checks then
	// find that time on the record.
	Save bool

	// Head is the commit to write a head pointer for, and Merge the one to write
	// a merge pointer for. Each is empty if there is nothing to do.
	Head  string
	Merge string
	// Wait is the wait for labels to write, if a rule has to wait.
	Wait *records.Wait
	// Look are the commits whose kept failures the pass has to look up once the
	// record is saved and its entries are in the queue: those that the record
	// names. It is empty in a pass that handles one of them, which leaves the
	// lookup to the pass that found it.
	Look []string

	// Skipped are the notifications that the author is not sent, for the log.
	Skipped []Skipped
}

// Skipped is a notification that an author is not sent.
type Skipped struct {
	Destination Destination
	Event       records.Event
	Why         string
}

// Decide works out a pull request's new record from its old one and what GitHub
// said, and who is told what. An entry is queued every time its event occurs,
// for each destination that wants it. Whether the destination has been told
// already is found out when the entry is handled.
//
// With neither a pull request read from GitHub nor a record there is nothing to
// decide from, and the Decision is the zero value.
func Decide(in Input) Decision {
	if in.GitHub == nil && in.Old == nil {
		return Decision{}
	}
	p := pass{Input: in, queued: map[Destination]int{}}
	if in.Old != nil {
		p.prev = *in.Old
	}
	p.now = in.Now.UTC().Truncate(time.Millisecond)
	p.saved = p.now
	if next := p.prev.Saved.UTC().Add(time.Millisecond); !p.prev.Saved.IsZero() && p.saved.Before(next) {
		p.saved = next
	}

	p.read()
	if p.next.Life == "" {
		p.next.Life = in.Life
	}
	p.expire()
	p.next.Owed = nil

	p.personal()
	p.channels()

	p.Save = in.GitHub != nil && !in.AboutCheck || len(p.entries) > 0 || len(p.prev.Owed) > 0 || !p.next.Same(p.unowed())
	if p.Save {
		p.next.Saved, p.next.Owed = p.saved, p.entries
	}
	p.Record = p.next
	if !in.Kept {
		p.Look = p.next.Look
	}
	return p.Decision
}

// pass is one call of Decide while it works.
type pass struct {
	Input
	Decision
	// prev is the old record, or an empty one, and next the new one.
	prev, next records.PullRequest
	changes    Changes
	// now is the time of the pass and saved that of its save, both as a record
	// holds them.
	now, saved time.Time
	entries    []records.Entry
	// queued counts the entries for each destination.
	queued map[Destination]int
}

// unowed is the old record as it is once what it owes is in the queue.
func (p *pass) unowed() records.PullRequest {
	old := p.prev
	old.Owed = nil
	return old
}

// queue adds an entry for a destination. The caller has set what depends on the
// event.
func (p *pass) queue(to Destination, e records.Entry) {
	e.QueuePlace = records.QueuePlace{Delivery: to.Delivery, Destination: to.Name, Saved: p.saved, PR: p.Ref, N: p.queued[to]}
	e.Life, e.Queued, e.Happened = p.next.Life, p.now, p.Happened.UTC()
	e.GitHubDelivery = p.GitHubDelivery
	p.queued[to]++
	p.entries = append(p.entries, e)
}

// read works out the new record from what GitHub said, and which pointers have
// to be written for it.
func (p *pass) read() {
	p.next = p.prev
	if p.GitHub == nil {
		p.addRun()
		return
	}
	current := *p.GitHub
	requested := []records.TeamID{p.RequestedTeam}
	if p.FromLook {
		requested = append(requested, reviewedFor(current)...)
	}
	p.next, p.changes = Diff(p.Ref, p.Old, current, requested...)
	p.next.Requests = requests(current.Reviews)
	p.next.Description, p.next.DescriptionCut = cutText(current.Description, maxDescription)
	p.next.AuthorURL, p.next.AuthorAvatar = current.AuthorURL, current.AuthorAvatar
	p.next.ReadyAt, p.next.UpdatedAt = current.ReadyAt, current.UpdatedAt
	switch {
	case current.Checks != nil && p.next.State == records.PROpen:
		p.next.Checks = failedOn(p.next.HeadSHA, current.Checks)
		if p.prev.Checks.Head == p.next.HeadSHA {
			p.next.Checks.Queued = p.prev.Checks.Queued
		}
	case p.next.Checks.Head != p.next.HeadSHA:
		p.next.Checks = records.HeadChecks{}
	}

	if p.changes.Has(NewHead) {
		p.Head = p.next.HeadSHA
	}
	if p.changes.Has(NewHead) || p.changes.Has(Reopened) {
		// A check that fails while the record says closed calls for nothing until the
		// pull request is open again.
		p.next.Look = append(without(p.next.Look, p.prev.HeadSHA), p.next.HeadSHA)
	}
	if p.next.State == records.PRMerged && p.next.MergeSHA != "" && p.next.MergeSHA != p.prev.MergeSHA {
		p.Merge = p.next.MergeSHA
		p.next.Look = append(without(p.next.Look, p.Merge), p.Merge)
	}
}

// without gives the commits but for those in done, and nil if none are left.
func without(commits []string, done ...string) []string {
	var out []string
	for _, c := range commits {
		if !slices.Contains(done, c) {
			out = append(out, c)
		}
	}
	return out
}

// Queued is a record as it is saved once the entries it owes are in the queue and
// the failures kept for some of the commits in its Look have been handled, or none
// were kept. Another commit that has come to be named meanwhile is left to the pass
// that named it or the next. save is false if that leaves the record as it is.
func Queued(pr records.PullRequest, commits []string) (queued records.PullRequest, save bool) {
	look := without(pr.Look, commits...)
	save = len(pr.Owed) > 0 || len(look) != len(pr.Look)
	pr.Owed, pr.Look = nil, look
	return pr, save
}

// expire gives the record its expiry: none while the pull request is open, and
// Retention after it closed. A record that has one keeps it.
func (p *pass) expire() {
	switch {
	case p.next.State == records.PROpen:
		p.next = p.next.ExpiringAt(time.Time{})
	case p.next.Expires().IsZero():
		closed := p.next.ClosedAt
		if closed.IsZero() {
			closed = p.now
		}
		p.next = p.next.ExpiringAt(closed.Add(Retention))
	}
}

// requests gives the reviews that request changes as the record holds them.
func requests(reviews []githubapp.Review) []records.ChangeRequest {
	var out []records.ChangeRequest
	for _, r := range reviews {
		if r.State == githubapp.ReviewChangesRequested {
			out = append(out, changeRequest(r))
		}
	}
	slices.SortFunc(out, func(a, b records.ChangeRequest) int { return cmp.Compare(a.Reviewer(), b.Reviewer()) })
	return out
}

func changeRequest(r githubapp.Review) records.ChangeRequest {
	c := records.ChangeRequest{ReviewerID: records.GitHubUserID(r.ReviewerID), Login: r.Login, Review: r.ID, URL: r.URL}
	c.Text, c.TextCut = cutText(r.Text, maxReviewText)
	return c
}

// How many characters a pull request's record holds of its description, and of
// what each reviewer who requests changes wrote. No message shows more. A record
// can hold the text of 100 reviewers, and Firestore takes 1 MiB for a record.
const (
	maxDescription = 2000
	maxReviewText  = 1000
)

// cutText gives a text, or if it is longer than limit characters its start,
// ending after a word if one ends in the second half of that. Text in a language
// written without spaces may have no such place.
func cutText(text string, limit int) (start string, cut bool) {
	text = strings.TrimSpace(text)
	runes := []rune(text)
	if len(runes) <= limit {
		return text, false
	}
	end := limit
	for i := limit; i > limit/2; i-- {
		if unicode.IsSpace(runes[i]) {
			end = i
			break
		}
	}
	return strings.TrimRightFunc(string(runes[:end]), unicode.IsSpace), true
}
