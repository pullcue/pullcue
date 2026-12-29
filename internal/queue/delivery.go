// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"context"
	"time"

	"github.com/pullcue/pullcue/internal/records"
)

// Delivery is a way of telling people, such as Slack.
type Delivery interface {
	// Name is the name the delivery is stored as.
	Name() records.DeliveryName
	// Destination gives where the delivery sends the notifications of a GitHub
	// account, and false if it can reach nobody for the account. It reads the
	// data store only.
	Destination(ctx context.Context, account records.GitHubUserID) (string, bool, error)
	// Handle shows a job's entries to their destination, in one new message at
	// most. ctx ends when the job's time is up, and Handle has to return then: the
	// lease lasts a minute longer, and after that another copy may send to the
	// destination.
	Handle(ctx context.Context, job Job) Result
	// Diagnose says in a few words why the delivery's service takes no
	// messages, for the log and the status page.
	Diagnose(ctx context.Context) string
}

// Level is what a delivery may do for an entry.
type Level int

// The levels.
const (
	// Nothing is an entry that a delivery is not given: it belongs to an earlier
	// record of its pull request, it is not wanted, or it is a person's and there
	// is nothing to tell.
	Nothing Level = iota
	// UpdateOnly is a channel's entry that has been told or is not true any more.
	// The channel's post is brought up to date, and nothing else is done.
	UpdateOnly
	// Tell is an entry to tell the destination about.
	Tell
)

// Job is what a delivery is handed in one call: one entry, or a run of late ones.
type Job struct {
	// Destination is the delivery's own name for the place.
	Destination string
	// Late is whether an item at the level Tell is late. The delivery tells the
	// items of a late job in one message, those between two late ones that are on
	// time too. A job that is not late has one item at that level at most.
	Late  bool
	Items []Item
}

// Item is one entry of a job, with what a delivery needs to show it.
type Item struct {
	Entry records.Entry
	Level Level
	// Late is whether the entry is told later than it should have been.
	Late bool
	// PR is the pull request's record as it is now.
	PR records.PullRequest

	// Rule is the rule that decides for a channel: the one that made the
	// channel's post, or if there is none the entry's.
	Rule records.Rule
	// Shows is the state that the channel's post shows, which may not be known.
	// It is empty if the pull request has no post of its own there. State is the
	// state it has to show.
	Shows, State records.PostState

	// Checks are the checks that a message about failed checks lists: those that
	// the author has been told about on this head commit, and those that are
	// failing and count for them. One that has passed since has only its name.
	Checks []records.FailedCheck

	// Notes are what the delivery noted when it last showed the destination
	// something about the pull request.
	Notes map[string]string

	// key is the entry's event key, worked out if the entry has none of its own.
	key string
}

// Outcome is what became of one item.
type Outcome int

// The outcomes.
const (
	// NothingToTell is an item at UpdateOnly, or one that the delivery found
	// nothing to send for.
	NothingToTell Outcome = iota
	// Told is an item that was shown to the destination: the message was sent, or
	// what the rule says for the event was done, which can be nothing.
	Told
	// Refused is an item that the service will never take, or that the delivery
	// cannot build a message for.
	Refused
)

// ItemResult is what became of one item, and how things stand after it.
//
// The items of one pull request share its notes and its post. What the last of
// them says is kept.
type ItemResult struct {
	Outcome Outcome
	// Why says why the item was refused, for the log.
	Why string
	// EditOnly is whether what was refused is the edit of an earlier message, and
	// there was nothing else to do for the item.
	EditOnly bool
	// Notes are the notes as they are now, whether or not they changed.
	Notes map[string]string
	// State is the state that the channel's post shows now. It is
	// records.PostUnknown after an edit that may or may not have been made, and
	// empty if there is no post of the pull request's own.
	State records.PostState
	// Approved is whether the message that told a first post says in words that the
	// pull request is approved. Its approval is then not told as well.
	Approved bool
}

// Result is what a delivery made of a job.
type Result struct {
	// Items has one element for each of the job's items, in their order, whether
	// or not the job has to be tried again.
	Items []ItemResult
	// Again is whether the job has to be tried again, because the service did not
	// take something or gave no answer. No item is then recorded as told.
	Again bool
	// Wait is how long the service asked PullCue to wait before that, if it did.
	Wait time.Duration
	// Why says why the job has to be tried again, such as the service's answer.
	Why string
	// Reached is whether the service took a request of the job's. That alone
	// shows that it is working. The job's next try must not make that request
	// again, for which the notes and the state are kept: a job that reaches the
	// service at every try is tried often, until nothing is left to do.
	Reached bool
	// Sent is whether a new message was sent, so that the next one waits a
	// moment.
	Sent bool
	// Err is a failure of PullCue's own that kept the delivery from finishing the
	// job, such as of the data store, or of the job's time. The job is then tried
	// again, whether or not Again is set, and the service is not blamed.
	Err error
}
