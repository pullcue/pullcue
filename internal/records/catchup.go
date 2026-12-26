package records

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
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
}

const (
	catchUpKey    = "catchup"
	retriesPrefix = "retries/"
	latePrefix    = "late/"
	// lateChannelsPrefix cannot be a person's key, which is a number.
	lateChannelsPrefix = latePrefix + "channels/"
)

func retryKey(guid string) string { return retriesPrefix + segment(guid) }

func lateKey(person GitHubUserID) string { return latePrefix + person.String() }

func lateChannelKey(c chat.Channel) string { return lateChannelsPrefix + segment(c.ID) }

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

// Retry reads when GitHub first attempted a delivery that PullCue has asked
// for again. found is false if PullCue has not asked for it, or if the record
// has no such time.
func (db *DB) Retry(ctx context.Context, guid string) (firstDelivered time.Time, found bool, err error) {
	if guid == "" {
		return time.Time{}, false, nil
	}
	var r retry
	found, err = db.get(ctx, retryKey(guid), &r)
	if err != nil || !found || r.FirstDelivered.IsZero() {
		return time.Time{}, false, err
	}
	return r.FirstDelivered, true, nil
}

// Retrying reports whether there is a delivery that PullCue first asked GitHub
// for again after the time since.
func (db *DB) Retrying(ctx context.Context, since time.Time) (bool, error) {
	recs, err := db.s.List(ctx, retriesPrefix)
	if err != nil {
		return false, err
	}
	for _, rec := range recs {
		var r retry
		if err := decode(rec.Key, rec, &r); err != nil {
			return false, err
		}
		if r.FirstAsked.After(since) {
			return true, nil
		}
	}
	return false, nil
}

// lateNoticeTries is how many times claimLate starts again when the record
// changes while it works.
const lateNoticeTries = 3

// lateNotice is the document of a late notice.
type lateNotice struct {
	ClaimedAt time.Time `json:"claimed_at"`
}

// ClaimLateNotice claims the one late DM that a person, by their GitHub
// account, is sent after an outage. from is when GitHub first attempted the
// webhook that the DM is about. claimed is false if the late DM was claimed
// at from or later, which means that it has been sent, or is being sent, for the
// outage that the webhook was missed in. One claimed before from was for an
// earlier outage, and is claimed afresh. The record may be removed after expires.
func (db *DB) ClaimLateNotice(ctx context.Context, person GitHubUserID, from, now, expires time.Time) (claimed bool, err error) {
	if person <= 0 {
		return false, errors.New("a late notice needs a GitHub account")
	}
	return db.claimLate(ctx, lateKey(person), from, now, expires)
}

// ClaimLatePost claims the one late post that a channel is sent after an
// outage, as ClaimLateNotice does for a person's late DM.
func (db *DB) ClaimLatePost(ctx context.Context, c chat.Channel, from, now, expires time.Time) (claimed bool, err error) {
	if c.ID == "" {
		return false, errors.New("a late post needs a channel")
	}
	return db.claimLate(ctx, lateChannelKey(c), from, now, expires)
}

func (db *DB) claimLate(ctx context.Context, key string, from, now, expires time.Time) (claimed bool, err error) {
	rec, err := record(key, lateNotice{ClaimedAt: now.UTC()})
	if err != nil {
		return false, err
	}
	rec.Expires = expires
	for range lateNoticeTries {
		_, err = db.s.Create(ctx, rec)
		if !errors.Is(err, store.ErrExists) {
			return err == nil, err
		}
		old, err := db.s.Get(ctx, key)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		var n lateNotice
		if err := decode(key, old, &n); err != nil {
			return false, err
		}
		if !n.ClaimedAt.Before(from) {
			return false, nil
		}
		renewed := rec
		renewed.Version = old.Version
		// A conflict means that another webhook has claimed it, or that the
		// sweep has removed it. The next try finds out which.
		if _, err = db.s.Put(ctx, renewed); !errors.Is(err, store.ErrConflict) {
			return err == nil, err
		}
	}
	return false, fmt.Errorf("the late notice %q kept changing while it was claimed", key)
}

// LateNotice reports whether a person's late DM is claimed.
func (db *DB) LateNotice(ctx context.Context, person GitHubUserID) (claimed bool, err error) {
	return db.get(ctx, lateKey(person), &struct{}{})
}

// ReleaseLateNotice gives up the claim on a person's late DM, so that another
// can be sent.
func (db *DB) ReleaseLateNotice(ctx context.Context, person GitHubUserID) error {
	return db.s.Delete(ctx, lateKey(person))
}

// ReleaseLatePost gives up the claim on a channel's late post, so that another
// can be sent.
func (db *DB) ReleaseLatePost(ctx context.Context, c chat.Channel) error {
	return db.s.Delete(ctx, lateChannelKey(c))
}
