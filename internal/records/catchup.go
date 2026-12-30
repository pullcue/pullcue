// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

// CatchUp is the catch-up record: how far GitHub's delivery log has been
// read, and when the last pass that read it finished.
type CatchUp struct {
	// ReadTo is the time up to which the delivery log has been read: the
	// time the last complete pass started.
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

const (
	catchUpKey    = "catchup"
	retriesPrefix = "retries/"
)

func retryKey(guid string) string { return retriesPrefix + segment(guid) }

// CatchUp reads the catch-up record. found is false if there is none, which
// means catch-up has never run.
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

// retry is the document of a retried-delivery record.
type retry struct {
	FirstAsked time.Time `json:"first_asked"`
	// FirstDelivered is when GitHub first attempted the delivery. A record
	// written by an early build has none.
	FirstDelivered time.Time `json:"first_delivered,omitzero"`
}

// FirstRetry records that PullCue asked GitHub, at the time at, to redeliver
// the delivery with the GUID, unless it has asked before. delivered is when
// GitHub first attempted the delivery, and is kept in the record. It returns
// the time of the first ask, which is at if this is the first. The record may
// be removed after expires.
func (db *DB) FirstRetry(ctx context.Context, guid string, delivered, at, expires time.Time) (firstAsked time.Time, err error) {
	if guid == "" {
		return time.Time{}, errors.New("a retried delivery needs a GUID")
	}
	key := retryKey(guid)
	rec, err := record(key, retry{FirstAsked: at, FirstDelivered: delivered})
	if err != nil {
		return time.Time{}, err
	}
	rec.Expires = expires
	_, err = db.s.Create(ctx, rec)
	if err == nil {
		return at, nil
	}
	if !errors.Is(err, store.ErrExists) {
		return time.Time{}, err
	}
	var r retry
	found, err := db.get(ctx, key, &r)
	if err != nil {
		return time.Time{}, err
	}
	if !found {
		// Removed between the two calls: the sweep found it expired, so
		// the first ask was long ago.
		return time.Time{}, fmt.Errorf("the retried delivery %q went while it was being read", guid)
	}
	return r.FirstAsked, nil
}

// Retry reads when GitHub first attempted a delivery that PullCue has asked for
// again, which is zero if the record does not say. found is false if PullCue has
// not asked for it.
func (db *DB) Retry(ctx context.Context, guid string) (firstDelivered time.Time, found bool, err error) {
	if guid == "" {
		return time.Time{}, false, nil
	}
	var r retry
	found, err = db.get(ctx, retryKey(guid), &r)
	if err != nil || !found {
		return time.Time{}, false, err
	}
	return r.FirstDelivered, true, nil
}

// FirstDelivered gives when GitHub first attempted each delivery that PullCue has asked
// for again, by GUID. One whose record is damaged or does not say is left out.
func (db *DB) FirstDelivered(ctx context.Context) (map[string]time.Time, error) {
	recs, err := db.s.List(ctx, retriesPrefix)
	if err != nil {
		return nil, err
	}
	out := make(map[string]time.Time, len(recs))
	for _, rec := range recs {
		var r retry
		guid, err := unescape(strings.TrimPrefix(rec.Key, retriesPrefix))
		if err != nil || decode(rec.Key, rec, &r) != nil || r.FirstDelivered.IsZero() {
			continue
		}
		out[guid] = r.FirstDelivered
	}
	return out, nil
}

// DeleteRetry deletes the record of a delivery that PullCue asked for again, once
// it has come and has been handled.
func (db *DB) DeleteRetry(ctx context.Context, guid string) error {
	return db.s.Delete(ctx, retryKey(guid))
}

// Retrying reports whether catch-up has still to bring something that it found
// missing after the time since: a delivery that PullCue first asked GitHub for again
// after it, or a repository to look at that was last added to after it. A damaged
// record says nothing of either.
func (db *DB) Retrying(ctx context.Context, since time.Time) (bool, error) {
	recs, err := db.s.List(ctx, retriesPrefix)
	if err != nil {
		return false, err
	}
	for _, rec := range recs {
		var r retry
		if decode(rec.Key, rec, &r) == nil && r.FirstAsked.After(since) {
			return true, nil
		}
	}
	looks, _, err := db.Looks(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(looks, func(l Look) bool { return l.AddedAt.After(since) }), nil
}
