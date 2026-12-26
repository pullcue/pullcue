package records

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Event is one thing that happened to a pull request and that somebody is told
// about, as an entry of the queue names it.
type Event string

// The events that the author of a pull request is told about.
const (
	// EventReviewsComplete is a pull request that has every review it needs.
	EventReviewsComplete Event = "reviews_complete"
	// EventChangesRequested is a reviewer who requested changes.
	EventChangesRequested Event = "changes_requested"
	// EventChecksFailed is a check that failed on the head commit.
	EventChecksFailed Event = "checks_failed"
	// EventWorkflowFailed is a workflow run that failed after the merge.
	EventWorkflowFailed Event = "workflow_failed"
	// EventOffer is a repository to offer the author notifications about.
	EventOffer Event = "offer"
)

// The events that a channel is told about.
const (
	// EventNeedsReview is a pull request to post in the channel.
	EventNeedsReview Event = "needs_review"
	// EventApproved is the approval of the rule's team, or of the pull request
	// as a whole.
	EventApproved Event = "approved"
	// EventReviewAgain is such an approval that was lost and is needed again.
	EventReviewAgain Event = "review_again"
	// EventMerged is a pull request that has merged.
	EventMerged Event = "merged"
	// EventClosed is a pull request closed without merging.
	EventClosed Event = "closed"
	// EventChanged tells nothing. It brings the channel's post up to date.
	EventChanged Event = "changed"
)

// An event key names exactly what an entry tells: two entries for one
// destination and pull request with the same key tell the same thing.

// PostKey is the event key of a pull request's first post in a channel.
const PostKey = "post"

// MergedKey is the event key of a merge.
const MergedKey = "merged"

// ReviewsCompleteKey is the event key of the count'th time a pull request came
// to have every review it needs.
func ReviewsCompleteKey(count int) string { return "complete/" + strconv.Itoa(count) }

// ChangesRequestedKey is the event key of a reviewer's request for changes in a
// round. reviewer is as ChangeRequest.Reviewer gives it.
func ChangesRequestedKey(reviewer string, round int) string {
	return "changes/" + reviewer + "/" + strconv.Itoa(round)
}

// CheckFailedKey is the event key of a check that failed on a head commit.
func CheckFailedKey(head, check string) string { return "check/" + head + "/" + check }

// WorkflowFailedKey is the event key of a failed workflow run.
func WorkflowFailedKey(run int64) string { return "run/" + strconv.FormatInt(run, 10) }

// ApprovedKey is the event key of the count'th approval of a team, or with team
// zero of the pull request as a whole.
func ApprovedKey(team TeamID, count int) string {
	return "approved/" + team.String() + "/" + strconv.Itoa(count)
}

// ReviewAgainKey is the event key of the loss of the count'th approval of a team,
// or with team zero of the pull request as a whole.
func ReviewAgainKey(team TeamID, count int) string {
	return "again/" + team.String() + "/" + strconv.Itoa(count)
}

// ClosedKey is the event key of a pull request closed at a time, so that closing
// it again after a reopen is another.
func ClosedKey(at time.Time) string { return "closed/" + strconv.FormatInt(at.Unix(), 10) }

// QueuePlace is an entry's place in the queue, which is its key: the entries of
// one destination are together, in the order in which the pull requests' records
// were saved.
type QueuePlace struct {
	Delivery DeliveryName
	// Destination is the delivery's own name for the place: one person's direct
	// messages, or one channel.
	Destination string
	// Saved is PullRequest.Saved of the save that decided the entry.
	Saved time.Time
	PR    PRRef
	// N is the entry's place among those that save decided for the destination,
	// from 0.
	N int
}

// Entry is one event for one destination, as the queue holds it. It never
// changes once it is written.
type Entry struct {
	QueuePlace
	Event Event
	// Key is the event key. It is empty for an event whose key is not fixed until
	// the entry is handled, which are EventChangesRequested and
	// EventChecksFailed, and for one that has none, which are EventOffer and
	// EventChanged.
	Key string
	// Life is PullRequest.Life of the record the entry was decided for.
	Life string
	// Account is the GitHub account a person's entry is for, and Rule the number
	// of the rule a channel's entry is for.
	Account GitHubUserID
	Rule    int
	// Reviewer is who requested changes, as ChangeRequest.Reviewer gives it.
	Reviewer string
	// Head is the head commit that checks failed on.
	Head string
	// Run is the workflow run that failed.
	Run int64
	// Queued is when the entry was decided. It expires by this time.
	Queued time.Time
	// Happened is when the event took place, as far as the webhook that led to
	// the entry says. It is late by this time.
	Happened time.Time
}

// entryDoc is an entry as stored. Its place is in its key.
type entryDoc struct {
	Event    Event        `json:"event"`
	Key      string       `json:"key,omitempty"`
	Life     string       `json:"life"`
	Account  GitHubUserID `json:"account,omitempty"`
	Rule     int          `json:"rule,omitempty"`
	Reviewer string       `json:"reviewer,omitempty"`
	Head     string       `json:"head,omitempty"`
	Run      int64        `json:"run,omitempty"`
	Queued   time.Time    `json:"queued"`
	Happened time.Time    `json:"happened"`
}

// owedDoc is an entry as the record of its pull request holds it.
type owedDoc struct {
	Delivery    DeliveryName `json:"delivery"`
	Destination string       `json:"destination"`
	Saved       time.Time    `json:"saved"`
	N           int          `json:"n"`
	entryDoc
}

func (e Entry) doc() entryDoc {
	return entryDoc{Event: e.Event, Key: e.Key, Life: e.Life, Account: e.Account, Rule: e.Rule,
		Reviewer: e.Reviewer, Head: e.Head, Run: e.Run, Queued: e.Queued.UTC(), Happened: e.Happened.UTC()}
}

func (d entryDoc) entry(at QueuePlace) Entry {
	return Entry{QueuePlace: at, Event: d.Event, Key: d.Key, Life: d.Life, Account: d.Account, Rule: d.Rule,
		Reviewer: d.Reviewer, Head: d.Head, Run: d.Run, Queued: d.Queued, Happened: d.Happened}
}

const (
	queuePrefix     = "queue/"
	shownPrefix     = "shown/"
	unmatchedPrefix = "unmatched/"
)

// savedLayout writes the time in an entry's key so that it sorts as text.
const savedLayout = "2006-01-02T15:04:05.000Z"

// destinationPart names a destination within a key.
func destinationPart(d DeliveryName, destination string) string {
	return segment(string(d)) + "/" + segment(destination)
}

// key is the entry's key. N is padded, so that the entries of one save sort as
// text in their order.
func (p QueuePlace) key() string {
	return queuePrefix + destinationPart(p.Delivery, p.Destination) + "/" + p.Saved.UTC().Format(savedLayout) + "/" +
		prPart(p.PR) + "/" + fmt.Sprintf("%03d", p.N)
}

// parseQueueKey reads back a key that QueuePlace.key gave.
func parseQueueKey(key string) (QueuePlace, error) {
	bad := func(err error) (QueuePlace, error) {
		return QueuePlace{}, fmt.Errorf("the queue's key %q names no entry: %w", key, err)
	}
	parts := strings.Split(strings.TrimPrefix(key, queuePrefix), "/")
	if len(parts) != 7 {
		return bad(fmt.Errorf("it has %d parts", len(parts)))
	}
	delivery, err := unescape(parts[0])
	if err != nil {
		return bad(err)
	}
	destination, err := unescape(parts[1])
	if err != nil {
		return bad(err)
	}
	saved, err := time.Parse(savedLayout, parts[2])
	if err != nil {
		return bad(err)
	}
	var ids [4]int64
	for i, p := range parts[3:] {
		if ids[i], err = strconv.ParseInt(p, 10, 64); err != nil {
			return bad(err)
		}
	}
	return QueuePlace{Delivery: DeliveryName(delivery), Destination: destination, Saved: saved,
		PR: PRRef{Installation: InstallationID(ids[0]), Repository: RepositoryID(ids[1]), Number: int(ids[2])}, N: int(ids[3])}, nil
}

// Shown is what one destination has been told and shown about one pull request.
type Shown struct {
	PR          PRRef
	Delivery    DeliveryName
	Destination string
	// Life is PullRequest.Life of the record it was made for. One with another
	// life than the record's counts as empty.
	Life string
	// Told are the event keys the destination has been told.
	Told []string
	// State is the state that a channel's post shows. It is empty for a person,
	// and for a pull request that has no post of its own in the channel.
	State PostState
	// Rule is the number of the rule whose entry made the channel's first post.
	// While the channel has the post, that rule decides for it. It is zero for a
	// person.
	Rule int
	// Notes are what the delivery has to remember about what it showed. Only the
	// delivery reads them.
	Notes map[string]string
}

// HasTold reports whether the destination has been told what an event key names.
func (s Shown) HasTold(key string) bool { return slices.Contains(s.Told, key) }

// shownDoc is a shown record as stored.
type shownDoc struct {
	Life  string            `json:"life"`
	Told  []string          `json:"told"`
	State PostState         `json:"state,omitempty"`
	Rule  int               `json:"rule,omitempty"`
	Notes map[string]string `json:"notes,omitempty"`
}

// shownOf is the prefix of the shown records of a pull request.
func shownOf(pr PRRef) string { return shownPrefix + prPart(pr) + "/" }

func (s Shown) key() string { return shownOf(s.PR) + destinationPart(s.Delivery, s.Destination) }

func (s Shown) doc() shownDoc {
	return shownDoc{Life: s.Life, Told: nonNil(s.Told), State: s.State, Rule: s.Rule, Notes: s.Notes}
}

// Unmatched is a failure on a commit that led to no pull request, kept until the
// pull request is seen.
type Unmatched struct {
	Installation InstallationID
	Repository   RepositoryID
	Commit       string
	// Run is the workflow run that failed. It is nil for a check or a commit
	// status, whose name does not matter: the checks are read from GitHub.
	Run *FailedRun
	// Happened is as in Entry.
	Happened time.Time
}

// unmatchedDoc is an unmatched failure as stored. Its commit is in its key.
type unmatchedDoc struct {
	*FailedRun
	Happened time.Time `json:"happened"`
}

// unmatchedOn is the prefix of the failures on a commit.
func unmatchedOn(inst InstallationID, repo RepositoryID, commit string) string {
	return unmatchedPrefix + repoPart(inst, repo) + segment(commit) + "/"
}

func (u Unmatched) key() string {
	on := unmatchedOn(u.Installation, u.Repository, u.Commit)
	if u.Run == nil {
		return on + "checks"
	}
	return on + "run/" + strconv.FormatInt(u.Run.ID, 10)
}

func (u Unmatched) doc() unmatchedDoc {
	d := unmatchedDoc{Happened: u.Happened.UTC()}
	if u.Run != nil {
		run := *u.Run
		run.Commit = ""
		run.StartedAt = run.StartedAt.UTC()
		d.FailedRun = &run
	}
	return d
}

func (d unmatchedDoc) unmatched(inst InstallationID, repo RepositoryID, commit string) Unmatched {
	u := Unmatched{Installation: inst, Repository: repo, Commit: commit, Happened: d.Happened}
	if d.FailedRun != nil {
		run := *d.FailedRun
		run.Commit = commit
		u.Run = &run
	}
	return u
}
