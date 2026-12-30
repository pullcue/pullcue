// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"errors"
	"time"
)

// CatchUp is the catch-up record: when GitHub's delivery log was last read, and when
// PullCue first started.
type CatchUp struct {
	// ReadTo is when the last complete pass over the log started. PullCue 0.1.0 found out
	// from the log what it had missed, so in a record of its this is the time up to which
	// it had. The first rounds after the upgrade go on from there.
	ReadTo time.Time `json:"read_to"`
	// FinishedAt is when that pass finished.
	FinishedAt time.Time `json:"finished_at"`
	// FirstStart is when PullCue first started normally with this store, so
	// when the record was made. A record that an early build made has none.
	FirstStart time.Time `json:"first_start,omitzero"`
	// SetupPending is whether the webhooks that installing the GitHub App sent
	// before the first start have still to be asked for.
	SetupPending bool `json:"setup_pending,omitempty"`
	// RoundsBegun is whether every installation that PullCue served when it first ran
	// with rounds has its record of them. Until then ReadTo says from when on those
	// records are to be made, so a pass leaves it as it is.
	RoundsBegun bool `json:"rounds_begun,omitempty"`
}

const catchUpKey = "catchup"

// The prefixes of two kinds of record that PullCue 0.1.0 wrote and that nothing writes any
// more: the webhooks that it asked GitHub for again, by GUID, and the repositories that had
// missed webhooks, by installation and repository.
const (
	retriesPrefix = "retries/"
	looksPrefix   = "looks/"
)

// CatchUp reads the catch-up record. found is false if there is none, which
// means that PullCue has never started normally with this store.
func (db *DB) CatchUp(ctx context.Context) (c CatchUp, found bool, err error) {
	found, err = db.get(ctx, catchUpKey, &c)
	return c, found, err
}

// PutCatchUp writes the catch-up record, replacing any there.
func (db *DB) PutCatchUp(ctx context.Context, c CatchUp) error {
	if c.ReadTo.IsZero() {
		return errors.New("the catch-up record needs the time it has read to")
	}
	return db.put(ctx, catchUpKey, c)
}

// ChangeCatchUp changes the catch-up record, which must exist. If something else writes
// it at the same time, change is called again with what that wrote.
func (db *DB) ChangeCatchUp(ctx context.Context, change func(*CatchUp)) error {
	for {
		rec, err := db.s.Get(ctx, catchUpKey)
		if err != nil {
			return err
		}
		var c CatchUp
		if err := decode(catchUpKey, rec, &c); err != nil {
			return err
		}
		change(&c)
		changed, err := record(catchUpKey, c)
		if err != nil {
			return err
		}
		changed.Version = rec.Version
		if _, err := db.s.Put(ctx, changed); !errors.Is(err, ErrConflict) {
			return err
		}
	}
}

// MissedBefore gives, for each installation, when GitHub first sent the oldest webhook that
// a repository of it had missed and that PullCue 0.1.0 had not made good. 0.1.0 noted that
// in the record of the repository, and moved ReadTo on. A record of a repository that was
// made good has no time, and a damaged one is left out.
func (db *DB) MissedBefore(ctx context.Context) (map[InstallationID]time.Time, error) {
	recs, err := db.s.List(ctx, looksPrefix)
	if err != nil {
		return nil, err
	}
	out := map[InstallationID]time.Time{}
	for _, rec := range recs {
		var l struct {
			Installation InstallationID `json:"installation_id"`
			FirstMissed  time.Time      `json:"first_missed"`
		}
		if decode(rec.Key, rec, &l) != nil || l.FirstMissed.IsZero() {
			continue
		}
		if at, ok := out[l.Installation]; !ok || l.FirstMissed.Before(at) {
			out[l.Installation] = l.FirstMissed
		}
	}
	return out, nil
}

// ForgetMissed deletes the records that MissedBefore reads. Those of repositories that
// were not made good have no expiry.
func (db *DB) ForgetMissed(ctx context.Context) error { return db.deleteAll(ctx, looksPrefix) }
