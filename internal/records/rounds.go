// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

const (
	// roundGap is how long after a round of an installation began the next one can
	// begin. It is less than the 5 minutes between two rounds of one copy, so that a
	// copy does not leave out its own next round.
	roundGap = 4 * time.Minute
	// roundClaimLife is how long after a copy last claimed or renewed a round another
	// may take it over.
	roundClaimLife = 3 * time.Minute
	// enoughFails is at how many rounds the work of a pull request fails before it no
	// longer holds a round up.
	enoughFails = 5
	// maxFailing is how many pull requests that fail a record has at most. They are
	// less than 100 bytes each, and a Firestore document can have 1 MiB.
	maxFailing = 1000
)

// pollsPrefix is followed by the installation.
const pollsPrefix = "polls/"

func pollKey(inst InstallationID) string { return pollsPrefix + inst.String() }

// Rounds is the record of the rounds of an installation. In a round, PullCue asks
// GitHub which pull requests of the installation's account were updated, and brings
// itself up to date with them. The record never expires. It goes when the
// installation does.
//
// The copy that has claimed a round changes Failing and ComparedAt in the Rounds that
// ClaimRound gave it, and EndRound writes them. The methods of DB set every other
// field.
type Rounds struct {
	Installation InstallationID `json:"installation_id"`
	// App is the ID of the GitHub App as which the record was made.
	App int64 `json:"app_id"`
	// FirstSeen is when PullCue first saw the installation.
	FirstSeen time.Time `json:"first_seen"`

	// FinishedStart is when the last round that finished began, and FinishedAt when it
	// ended. In a record with which no round has finished, they are the time that
	// AddRounds was given.
	FinishedStart time.Time `json:"finished_start"`
	FinishedAt    time.Time `json:"finished_at"`
	// BeganAt is when the last round began, whether or not it finished.
	BeganAt time.Time `json:"began_at"`

	// Holder is the copy that is making a round, and ClaimedAt when it last said so.
	// Holder is empty if none is.
	Holder    string    `json:"holder,omitempty"`
	ClaimedAt time.Time `json:"claimed_at,omitzero"`

	// Failing are the pull requests whose work fails, up to maxFailing of them.
	Failing []FailingPR `json:"failing,omitempty"`

	// ComparedAt is when the installation's repositories were last compared with what
	// is stored. It is zero if they never were.
	ComparedAt time.Time `json:"compared_at,omitzero"`

	version store.Version
}

// FailingPR is a pull request whose work failed when a round last did it.
type FailingPR struct {
	Repository RepositoryID `json:"repository_id"`
	Number     int          `json:"number"`
	// Fails counts the rounds at which it failed since its work last succeeded.
	Fails int `json:"fails"`
}

// NoteFailures brings Failing up to date at the end of a round. failed are the pull
// requests whose work failed at the round, but for failures that do not count, and each
// has its count raised by one. Of the others, those for which stays is true keep the
// count that they have, and the rest are forgotten. A count stays if the failure does
// not count, if the round did not get to the pull request, or if GitHub's answer lacks
// it and is not whole.
//
// fifth are those that failed for the fifth time, which is when the log is to name them.
//
// If the record has as many failing pull requests as it can have, no other is added.
// With so many the cause is not in the pull requests.
func (r *Rounds) NoteFailures(failed []PRRef, stays func(PRRef) bool) (fifth []PRRef) {
	var failing []FailingPR
	known := map[PRRef]bool{}
	for _, f := range r.Failing {
		ref := PRRef{Installation: r.Installation, Repository: f.Repository, Number: f.Number}
		known[ref] = true
		if slices.Contains(failed, ref) {
			if f.Fails++; f.Fails == enoughFails {
				fifth = append(fifth, ref)
			}
		} else if !stays(ref) {
			continue
		}
		failing = append(failing, f)
	}
	for _, ref := range failed {
		if !known[ref] && len(failing) < maxFailing {
			known[ref] = true
			failing = append(failing, FailingPR{Repository: ref.Repository, Number: ref.Number, Fails: 1})
		}
	}
	r.Failing = failing
	return fifth
}

// HoldsUp reports whether a round at which the work of a pull request failed ends
// unfinished for it. It does until the pull request has failed at five rounds, the
// present one included once NoteFailures has it. Later rounds still do its work.
func (r Rounds) HoldsUp(ref PRRef) bool {
	return !slices.ContainsFunc(r.Failing, func(f FailingPR) bool {
		return f.Repository == ref.Repository && f.Number == ref.Number && f.Fails >= enoughFails
	})
}

// within reports whether less than d lies between two times, whichever is the earlier.
// So a time that a wrong clock put far in the future does not hold up the rounds until
// it comes. Copies whose clocks are 3 minutes or more apart take over each other's
// rounds.
func within(d time.Duration, a, b time.Time) bool { return a.Sub(b).Abs() < d }

// claimable reports whether a copy may begin a round.
func (r Rounds) claimable(holder string, now time.Time) bool {
	if within(roundGap, now, r.BeganAt) {
		return false
	}
	return r.Holder == "" || r.Holder == holder || !within(roundClaimLife, now, r.ClaimedAt)
}

// AddRounds makes the record of an installation that has none. It says that PullCue,
// running as the GitHub App with the ID app, first saw the installation at firstSeen,
// and that a round began and finished at finished. Both are the present time for an
// installation that PullCue did not know. added is false if there is a record already,
// which is then left as it is. A damaged one is written over, because no round could be
// made otherwise.
func (db *DB) AddRounds(ctx context.Context, inst InstallationID, app int64, firstSeen, finished time.Time) (added bool, err error) {
	if inst <= 0 || app <= 0 || firstSeen.IsZero() || finished.IsZero() {
		return false, errors.New("a record of rounds needs an installation, a GitHub App and two times")
	}
	firstSeen, finished = firstSeen.UTC(), finished.UTC()
	for {
		old, found, err := db.roundsOf(ctx, inst)
		if _, damaged := errors.AsType[*DamagedError](err); err != nil && !damaged {
			return false, err
		}
		if found && err == nil {
			return false, nil
		}
		_, err = db.saveRounds(ctx, Rounds{Installation: inst, App: app, FirstSeen: firstSeen,
			FinishedStart: finished, FinishedAt: finished, BeganAt: finished, version: old.version})
		if !errors.Is(err, ErrConflict) {
			return err == nil, err
		}
	}
}

// Rounds returns the records of the rounds of every installation, and apart from them
// the damaged ones.
func (db *DB) Rounds(ctx context.Context) (rounds []Rounds, damaged []*DamagedError, err error) {
	recs, err := db.s.List(ctx, pollsPrefix)
	if err != nil {
		return nil, nil, err
	}
	for _, rec := range recs {
		r := Rounds{version: rec.Version}
		if bad, ok := errors.AsType[*DamagedError](decode(rec.Key, rec, &r)); ok {
			damaged = append(damaged, bad)
			continue
		}
		rounds = append(rounds, r)
	}
	return rounds, damaged, nil
}

// ClaimRound claims a round of an installation for the copy named holder, from a
// record that DB.Rounds gave, and returns the record as claimed. RenewRound and
// EndRound take what it returned. claimed is false if no round may begin: another
// began less than 4 minutes ago, another copy is making one and has said so in the
// last 3 minutes, or the record has gone.
//
// The record is read again only if it has changed since it was listed, and is then
// judged again, so the caller has no conflict to deal with.
func (db *DB) ClaimRound(ctx context.Context, r Rounds, holder string, now time.Time) (_ Rounds, claimed bool, err error) {
	if holder == "" || r.version == "" {
		return Rounds{}, false, errors.New("claiming a round needs a holder and a record that was read")
	}
	for {
		if !r.claimable(holder, now) {
			return Rounds{}, false, nil
		}
		r.Holder, r.ClaimedAt, r.BeganAt = holder, now.UTC(), now.UTC()
		saved, err := db.saveRounds(ctx, r)
		if err == nil {
			return saved, true, nil
		}
		if !errors.Is(err, ErrConflict) {
			return Rounds{}, false, err
		}
		var found bool
		if r, found, err = db.roundsOf(ctx, r.Installation); err != nil || !found {
			return Rounds{}, false, err
		}
	}
}

// RenewRound says that the copy which claimed the round is still making it. Like
// EndRound, it returns ErrConflict and writes nothing if the claim is not that copy's
// any more: another has taken the round over, the round has ended, or the record was
// deleted. The copy then stops the round.
func (db *DB) RenewRound(ctx context.Context, r Rounds, now time.Time) error {
	return db.changeRounds(ctx, r, func(stored *Rounds) { stored.ClaimedAt = now.UTC() })
}

// EndRound ends a round and gives the claim up. It writes Failing and ComparedAt as
// they are in r. finished says whether the round did all it had to, but for pull
// requests that do not hold it up. If it did not, the record of the last finished round
// does not change.
func (db *DB) EndRound(ctx context.Context, r Rounds, finished bool, now time.Time) error {
	return db.changeRounds(ctx, r, func(stored *Rounds) {
		stored.Failing, stored.ComparedAt = r.Failing, r.ComparedAt.UTC()
		if finished {
			stored.FinishedStart, stored.FinishedAt = stored.BeganAt, now.UTC()
		}
		stored.Holder, stored.ClaimedAt = "", time.Time{}
	})
}

// changeRounds changes the record of a round that r claimed. The claim is known by its
// holder and by when the round began, so that a copy cannot end a later round of its
// own with an earlier one. A write that loses against another is made again on the
// record as it is then, because the claim is renewed while the round goes on. Only a
// record that exists and has the claim is written.
func (db *DB) changeRounds(ctx context.Context, r Rounds, change func(*Rounds)) error {
	for {
		stored, found, err := db.roundsOf(ctx, r.Installation)
		if err != nil {
			return err
		}
		if !found || stored.Holder == "" || stored.Holder != r.Holder || !stored.BeganAt.Equal(r.BeganAt) {
			return ErrConflict
		}
		change(&stored)
		if _, err := db.saveRounds(ctx, stored); !errors.Is(err, ErrConflict) {
			return err
		}
	}
}

// roundsOf reads the record of an installation. found is false if there is none. One
// that is damaged is found, and is returned with nothing but its version, beside the
// DamagedError.
func (db *DB) roundsOf(ctx context.Context, inst InstallationID) (r Rounds, found bool, err error) {
	key := pollKey(inst)
	rec, err := db.s.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return Rounds{}, false, nil
	}
	if err != nil {
		return Rounds{}, false, err
	}
	if err := decode(key, rec, &r); err != nil {
		return Rounds{version: rec.Version}, true, err
	}
	r.version = rec.Version
	return r, true, nil
}

// saveRounds writes the record of an installation and returns it as stored. It returns
// ErrConflict if the record has changed since it was read, or if there is one and there
// was none.
func (db *DB) saveRounds(ctx context.Context, r Rounds) (Rounds, error) {
	rec, err := record(pollKey(r.Installation), r)
	if err != nil {
		return Rounds{}, err
	}
	rec.Version = r.version
	if r.version, err = db.save(ctx, rec); err != nil {
		return Rounds{}, err
	}
	return r, nil
}
