// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/store"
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

// ParseCheckFailedKey reads back a key that CheckFailedKey gave. ok is false for
// any other event key.
func ParseCheckFailedKey(key string) (head, check string, ok bool) {
	rest, ok := strings.CutPrefix(key, "check/")
	if !ok {
		return "", "", false
	}
	return strings.Cut(rest, "/")
}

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
	// GitHubDelivery is GitHub's ID of that webhook, for the log. It is empty if it
	// is not known.
	GitHubDelivery string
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

	GitHubDelivery string `json:"github_delivery,omitempty"`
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
		Reviewer: e.Reviewer, Head: e.Head, Run: e.Run, Queued: e.Queued.UTC(), Happened: e.Happened.UTC(), GitHubDelivery: e.GitHubDelivery}
}

func (d entryDoc) entry(at QueuePlace) Entry {
	return Entry{QueuePlace: at, Event: d.Event, Key: d.Key, Life: d.Life, Account: d.Account, Rule: d.Rule,
		Reviewer: d.Reviewer, Head: d.Head, Run: d.Run, Queued: d.Queued, Happened: d.Happened, GitHubDelivery: d.GitHubDelivery}
}

const (
	queuePrefix     = "queue/"
	destPrefix      = "dest/"
	shownPrefix     = "shown/"
	unmatchedPrefix = "unmatched/"
)

// savedLayout writes the time in an entry's key so that it sorts as text.
const savedLayout = "2006-01-02T15:04:05.000Z"

// destinationPart names a destination within a key.
func destinationPart(d DeliveryName, destination string) string {
	return segment(string(d)) + "/" + segment(destination)
}

// parseDestinationPart reads back what destinationPart gave.
func parseDestinationPart(part string) (d DeliveryName, destination string, err error) {
	delivery, name, _ := strings.Cut(part, "/")
	if delivery, err = unescape(delivery); err != nil {
		return "", "", err
	}
	if name, err = unescape(name); err != nil {
		return "", "", err
	}
	return DeliveryName(delivery), name, nil
}

// key is the entry's key. N is padded, so that the entries of one save sort as
// text in their order.
func (p QueuePlace) key() string {
	return queuePrefix + destinationPart(p.Delivery, p.Destination) + "/" + p.Saved.UTC().Format(savedLayout) + "/" +
		prPart(p.PR) + "/" + fmt.Sprintf("%03d", p.N)
}

// parseQueueKey reads back a key that QueuePlace.key gave. The error is a
// DamagedError.
func parseQueueKey(key string) (QueuePlace, error) {
	bad := func(err error) (QueuePlace, error) {
		return QueuePlace{}, &DamagedError{Key: key, Err: fmt.Errorf("its key names no entry: %w", err)}
	}
	parts := strings.Split(strings.TrimPrefix(key, queuePrefix), "/")
	if len(parts) != 7 {
		return bad(fmt.Errorf("it has %d parts", len(parts)))
	}
	delivery, destination, err := parseDestinationPart(parts[0] + "/" + parts[1])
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
	place := QueuePlace{Delivery: delivery, Destination: destination, Saved: saved,
		PR: PRRef{Installation: InstallationID(ids[0]), Repository: RepositoryID(ids[1]), Number: int(ids[2])}, N: int(ids[3])}
	if place.key() != key {
		// DeleteEntry would delete that one.
		return bad(fmt.Errorf("its entry's key is %q", place.key()))
	}
	return place, nil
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

	version store.Version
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

func (d shownDoc) shown(pr PRRef, to DeliveryName, destination string, v store.Version) Shown {
	return Shown{PR: pr, Delivery: to, Destination: destination, Life: d.Life, Told: d.Told, State: d.State, Rule: d.Rule, Notes: d.Notes, version: v}
}

// Unmatched is a failure that is kept under its commit, for a pull request whose
// record does not have the commit yet as its head or as its merge.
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

// entryLife is how long after Entry.Queued the queue's record of an entry is
// kept, if no worker has deleted it by then.
const entryLife = 25 * time.Hour

// Queue puts an entry in the queue, unless it is there already.
func (db *DB) Queue(ctx context.Context, e Entry) error {
	if e.Delivery == "" || e.Destination == "" || e.Saved.IsZero() || e.PR.Installation <= 0 || e.PR.Repository <= 0 || e.PR.Number <= 0 {
		return errors.New("an entry needs a delivery, a destination, the time it was saved and a pull request")
	}
	return db.createIfAbsent(ctx, e.key(), e.doc(), e.Queued.Add(entryLife))
}

// Entries returns every entry in the queue, those of each destination together
// and in order, and apart from them the damaged records there.
func (db *DB) Entries(ctx context.Context) (entries []Entry, damaged []*DamagedError, err error) {
	return db.entries(ctx, queuePrefix)
}

// EntriesFor returns the entries for one destination, in order. It leaves out the
// damaged ones, which Entries gives.
func (db *DB) EntriesFor(ctx context.Context, d DeliveryName, destination string) ([]Entry, error) {
	entries, _, err := db.entries(ctx, queuePrefix+destinationPart(d, destination)+"/")
	return entries, err
}

func (db *DB) entries(ctx context.Context, prefix string) (entries []Entry, damaged []*DamagedError, err error) {
	recs, err := db.s.List(ctx, prefix)
	if err != nil {
		return nil, nil, err
	}
	entries = make([]Entry, 0, len(recs))
	for _, r := range recs {
		place, err := parseQueueKey(r.Key)
		var d entryDoc
		if err == nil {
			err = decode(r.Key, r, &d)
		}
		if bad, ok := errors.AsType[*DamagedError](err); ok {
			damaged = append(damaged, bad)
			continue
		}
		entries = append(entries, d.entry(place))
	}
	return entries, damaged, nil
}

// DeleteDamagedEntry takes a damaged record that Entries gave out of the queue.
func (db *DB) DeleteDamagedEntry(ctx context.Context, d *DamagedError) error {
	return db.s.Delete(ctx, d.Key)
}

// DeleteEntry takes an entry out of the queue. Deleting one that is not there
// succeeds.
func (db *DB) DeleteEntry(ctx context.Context, e Entry) error { return db.s.Delete(ctx, e.key()) }

// Dest is the record of a destination that has had an entry: which copy of
// PullCue may send to it, and when.
//
// One read with DB.Dest remembers its version, so a copy that is changed and
// passed to SaveDest is written only if the record has not changed since.
type Dest struct {
	Delivery DeliveryName
	Name     string
	// Holder is the copy that may send to the destination, until Until. It is
	// empty if none may.
	Holder string
	Until  time.Time
	// After is a time before which no copy sends to the destination.
	After time.Time
	// Fails counts the tries that have failed in a row, and RetryAt is the time
	// of the next.
	Fails   int
	RetryAt time.Time

	version store.Version
}

// destDoc is a destination's record as stored.
type destDoc struct {
	Holder  string    `json:"holder"`
	Until   time.Time `json:"until,omitzero"`
	After   time.Time `json:"after,omitzero"`
	Fails   int       `json:"fails,omitempty"`
	RetryAt time.Time `json:"retry_at,omitzero"`
}

func destKey(d DeliveryName, name string) string { return destPrefix + destinationPart(d, name) }

// Dest reads a destination's record. A destination that has none is returned
// with only its name. So is one whose record is damaged, beside the
// DamagedError, and SaveDest then writes over the record.
func (db *DB) Dest(ctx context.Context, d DeliveryName, name string) (Dest, error) {
	key := destKey(d, name)
	r, err := db.s.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return Dest{Delivery: d, Name: name}, nil
	}
	if err != nil {
		return Dest{}, err
	}
	var doc destDoc
	if err := decode(key, r, &doc); err != nil {
		return Dest{Delivery: d, Name: name, version: r.Version}, err
	}
	return Dest{Delivery: d, Name: name, Holder: doc.Holder, Until: doc.Until, After: doc.After, Fails: doc.Fails, RetryAt: doc.RetryAt, version: r.Version}, nil
}

// SaveDest writes a destination's record and returns it as stored. It returns
// ErrConflict if the record has changed since it was read, or if there is one
// now and there was none. The record may be removed after expires.
func (db *DB) SaveDest(ctx context.Context, d Dest, expires time.Time) (Dest, error) {
	if d.Delivery == "" || d.Name == "" {
		return Dest{}, errors.New("a destination's record needs a delivery and a name")
	}
	rec, err := record(destKey(d.Delivery, d.Name), destDoc{Holder: d.Holder, Until: d.Until.UTC(), After: d.After.UTC(), Fails: d.Fails, RetryAt: d.RetryAt.UTC()})
	if err != nil {
		return Dest{}, err
	}
	rec.Version, rec.Expires = d.version, expires
	d.version, err = db.save(ctx, rec)
	if err != nil {
		return Dest{}, err
	}
	return d, nil
}

// Shown reads what a destination has been told and shown about a pull request.
// A destination that has been shown nothing is returned with only what names it.
func (db *DB) Shown(ctx context.Context, pr PRRef, d DeliveryName, destination string) (Shown, error) {
	s := Shown{PR: pr, Delivery: d, Destination: destination}
	key := s.key()
	r, err := db.s.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return s, nil
	}
	if err != nil {
		return Shown{}, err
	}
	var doc shownDoc
	if err := decode(key, r, &doc); err != nil {
		return Shown{}, err
	}
	return doc.shown(pr, d, destination, r.Version), nil
}

// ShownOf returns what every destination has been told and shown about a pull
// request.
func (db *DB) ShownOf(ctx context.Context, pr PRRef) ([]Shown, error) {
	recs, err := db.s.List(ctx, shownOf(pr))
	if err != nil {
		return nil, err
	}
	out := make([]Shown, 0, len(recs))
	for _, r := range recs {
		delivery, destination, err := parseDestinationPart(strings.TrimPrefix(r.Key, shownOf(pr)))
		if err != nil {
			return nil, &DamagedError{Key: r.Key, Err: fmt.Errorf("its key names no destination: %w", err)}
		}
		if key := (Shown{PR: pr, Delivery: delivery, Destination: destination}).key(); key != r.Key {
			return nil, &DamagedError{Key: r.Key, Err: fmt.Errorf("the key of what it names is %q", key)}
		}
		var doc shownDoc
		if err := decode(r.Key, r, &doc); err != nil {
			return nil, err
		}
		out = append(out, doc.shown(pr, delivery, destination, r.Version))
	}
	return out, nil
}

// Stored reports whether the record was read from the store or written to it.
func (s Shown) Stored() bool { return s.version != "" }

// SaveShown writes what a destination has been told and shown, and returns it as
// stored. It returns ErrConflict as SaveDest does. The record has no expiry: it
// is deleted with the pull request's.
func (db *DB) SaveShown(ctx context.Context, s Shown) (Shown, error) {
	if s.Life == "" || s.Delivery == "" || s.Destination == "" {
		return Shown{}, errors.New("a shown record needs a delivery, a destination and the life of a pull request's record")
	}
	rec, err := record(s.key(), s.doc())
	if err != nil {
		return Shown{}, err
	}
	rec.Version = s.version
	s.version, err = db.save(ctx, rec)
	if err != nil {
		return Shown{}, err
	}
	return s, nil
}

// DeleteShown deletes the record of what a destination has been told and shown.
func (db *DB) DeleteShown(ctx context.Context, s Shown) error { return db.s.Delete(ctx, s.key()) }

// keptAtOnce is how much longer a new failure must be kept than the one there is
// for it to be written. Many checks can fail on a commit at the same moment.
const keptAtOnce = time.Minute

// Keep keeps a failure under its commit until expires. It takes the place of an
// earlier one, unless that was kept less than keptAtOnce before.
func (db *DB) Keep(ctx context.Context, u Unmatched, expires time.Time) error {
	if u.Installation <= 0 || u.Repository <= 0 || u.Commit == "" {
		return errors.New("a failure to keep needs a repository and a commit")
	}
	r, err := record(u.key(), u.doc())
	if err != nil {
		return err
	}
	r.Expires = expires
	for {
		if _, err := db.s.Create(ctx, r); !errors.Is(err, store.ErrExists) {
			return err
		}
		old, err := db.s.Get(ctx, r.Key)
		if err == nil {
			if old.Expires.Add(keptAtOnce).After(expires) {
				return nil
			}
			r.Version = old.Version
			_, err = db.s.Put(ctx, r)
		}
		// Another can have written the record meanwhile, or the sweep deleted it.
		if !errors.Is(err, store.ErrConflict) && !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
}

// Kept returns the failures that are kept for a commit, without those that have
// expired and are still to be swept.
func (db *DB) Kept(ctx context.Context, inst InstallationID, repo RepositoryID, commit string, now time.Time) ([]Unmatched, error) {
	recs, err := db.s.List(ctx, unmatchedOn(inst, repo, commit))
	if err != nil {
		return nil, err
	}
	out := make([]Unmatched, 0, len(recs))
	for _, r := range recs {
		if r.Expires.Before(now) {
			continue
		}
		var d unmatchedDoc
		if err := decode(r.Key, r, &d); err != nil {
			return nil, err
		}
		out = append(out, d.unmatched(inst, repo, commit))
	}
	return out, nil
}
