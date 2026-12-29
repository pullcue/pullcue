// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/store"
)

// Alert is the record of one problem with the deployment, from when it is
// first seen until it is over: how long it has lasted, and the message that
// tells of it, once there is one.
//
// An alert returned by Alerts, CreateAlert or PutAlert carries its Version,
// so a copy that is changed and passed to PutAlert is written only if the
// record has not changed since.
type Alert struct {
	// Key names the kind of problem. There is one record for each.
	Key string
	// FirstSeen is when the problem was first seen.
	FirstSeen time.Time
	// GoneSince is when the problem was first seen to be gone, and zero while
	// it is there.
	GoneSince time.Time
	// ClaimedAt is when the message was claimed, and zero until then.
	ClaimedAt time.Time
	// Ref is the message. It is empty until the message has gone.
	Ref chat.MessageRef
	// Level, Title, Lines and Footer are what the message shows, kept so
	// that it can be written again once the problem is over. They are set with
	// the claim. Footer says which PullCue posted it, which may since have
	// been upgraded.
	Level  string
	Title  string
	Lines  []string
	Footer string
	// Resolution says when the problem was over, and is empty until that is
	// settled. From then on the message is edited to say so, whatever
	// becomes of the problem, and the alert is cleared.
	Resolution string
	// Owner is the copy of PullCue whose problem this is, and is empty for a
	// problem of the whole deployment.
	Owner AlertOwner
	// OwnerSeen is when the owner last looked at the problem.
	OwnerSeen time.Time
	Version   Version
}

// AlertOwner names one run of one copy of PullCue.
type AlertOwner struct {
	// Name is the copy's name.
	Name string
	// Started is when the copy started.
	Started time.Time
}

// Equal reports whether both name the same run of the same copy.
func (o AlertOwner) Equal(other AlertOwner) bool {
	return o.Name == other.Name && o.Started.Equal(other.Started)
}

// alertDoc is an alert as stored.
type alertDoc struct {
	FirstSeen    time.Time       `json:"first_seen"`
	GoneSince    *time.Time      `json:"gone_since,omitempty"`
	ClaimedAt    *time.Time      `json:"claimed_at,omitempty"`
	Ref          chat.MessageRef `json:"message_ref,omitempty"`
	Level        string          `json:"level,omitempty"`
	Title        string          `json:"title,omitempty"`
	Lines        []string        `json:"lines,omitempty"`
	Footer       string          `json:"footer,omitempty"`
	Resolution   string          `json:"resolution,omitempty"`
	OwnerName    string          `json:"owner_name,omitempty"`
	OwnerStarted *time.Time      `json:"owner_started,omitempty"`
	OwnerSeen    *time.Time      `json:"owner_seen,omitempty"`
}

func (a Alert) doc() alertDoc {
	return alertDoc{
		FirstSeen:    a.FirstSeen.UTC(),
		GoneSince:    timePtr(a.GoneSince),
		ClaimedAt:    timePtr(a.ClaimedAt),
		Ref:          a.Ref,
		Level:        a.Level,
		Title:        a.Title,
		Lines:        a.Lines,
		Footer:       a.Footer,
		Resolution:   a.Resolution,
		OwnerName:    a.Owner.Name,
		OwnerStarted: timePtr(a.Owner.Started),
		OwnerSeen:    timePtr(a.OwnerSeen),
	}
}

func (d alertDoc) alert(key string, v Version) Alert {
	return Alert{
		Key:        key,
		FirstSeen:  d.FirstSeen,
		GoneSince:  timeVal(d.GoneSince),
		ClaimedAt:  timeVal(d.ClaimedAt),
		Ref:        d.Ref,
		Level:      d.Level,
		Title:      d.Title,
		Lines:      d.Lines,
		Footer:     d.Footer,
		Resolution: d.Resolution,
		Owner:      AlertOwner{Name: d.OwnerName, Started: timeVal(d.OwnerStarted)},
		OwnerSeen:  timeVal(d.OwnerSeen),
		Version:    v,
	}
}

const (
	alertsPrefix     = "alerts/"
	alertCheckKey    = "alert_check"
	alertHelloPrefix = "alert_hello/"
)

func alertKey(key string) string { return alertsPrefix + segment(key) }

// alertRecord encodes an alert, refusing one that cannot be stored. The
// record has the alert's version.
func alertRecord(a Alert) (store.Record, error) {
	switch {
	case a.Key == "":
		return store.Record{}, errors.New("an alert needs a key")
	case a.FirstSeen.IsZero():
		return store.Record{}, errors.New("an alert needs the time its problem was first seen")
	}
	rec, err := record(alertKey(a.Key), a.doc())
	if err != nil {
		return store.Record{}, err
	}
	rec.Version = a.Version
	return rec, nil
}

// readAlert decodes a stored alert. found is false if the record is empty,
// which is how ClearAlert leaves one.
func readAlert(rec store.Record) (a Alert, found bool, err error) {
	key, err := unescape(strings.TrimPrefix(rec.Key, alertsPrefix))
	if err != nil {
		return Alert{}, false, fmt.Errorf("the alert %q names no problem: %w", rec.Key, err)
	}
	var d alertDoc
	if err := decode(rec.Key, rec, &d); err != nil {
		return Alert{}, false, err
	}
	// Every alert has the time its problem was first seen.
	return d.alert(key, rec.Version), !d.FirstSeen.IsZero(), nil
}

// Alerts returns every alert, in order of key, with one List. One that was
// cleared is not among them.
func (db *DB) Alerts(ctx context.Context) ([]Alert, error) {
	recs, err := db.s.List(ctx, alertsPrefix)
	if err != nil {
		return nil, err
	}
	out := make([]Alert, 0, len(recs))
	for _, rec := range recs {
		a, found, err := readAlert(rec)
		if err != nil {
			return nil, err
		}
		if found {
			out = append(out, a)
		}
	}
	return out, nil
}

// CreateAlert stores a new alert and returns it as stored. It returns
// ErrConflict if there is one with the key already, or if another copy of
// PullCue creates one at the same time. The version a carries is ignored.
func (db *DB) CreateAlert(ctx context.Context, a Alert) (Alert, error) {
	rec, err := alertRecord(a)
	if err != nil {
		return Alert{}, err
	}
	v, err := db.s.Create(ctx, rec)
	if errors.Is(err, store.ErrExists) {
		v, err = db.putOverCleared(ctx, rec)
	}
	if err != nil {
		return Alert{}, err
	}
	a.Version = v
	return a, nil
}

// putOverCleared writes the record of an alert over the empty one that
// ClearAlert left, with the version that one has. It returns ErrConflict if
// the record is not empty, or has changed since it was read.
func (db *DB) putOverCleared(ctx context.Context, rec store.Record) (Version, error) {
	old, err := db.s.Get(ctx, rec.Key)
	if err != nil {
		return "", err
	}
	_, found, err := readAlert(old)
	if err != nil {
		return "", err
	}
	if found {
		return "", ErrConflict
	}
	rec.Version = old.Version
	return db.s.Put(ctx, rec)
}

// PutAlert writes a changed alert and returns it as stored. It returns
// ErrConflict if the record has changed or been cleared since it was read.
// Setting ClaimedAt this way claims the alert's message, since only one copy
// of PullCue can write over the version both have read.
func (db *DB) PutAlert(ctx context.Context, a Alert) (Alert, error) {
	if a.Version == "" {
		return Alert{}, errors.New("an alert must be read before it is changed")
	}
	rec, err := alertRecord(a)
	if err != nil {
		return Alert{}, err
	}
	v, err := db.s.Put(ctx, rec)
	if err != nil {
		return Alert{}, err
	}
	a.Version = v
	return a, nil
}

// ClearAlert ends an alert, so that there is none with its key. It returns
// ErrConflict, and changes nothing, if the record has changed or been cleared
// since it was read: another copy of PullCue may have claimed its message, or
// the record may be of a later problem with the same key.
//
// The record is written empty and not deleted, because a store's Delete takes
// no version: it could remove a claim made since the record was read, and the
// message would then be sent twice. One empty record for each kind of problem
// is the most that stays.
func (db *DB) ClearAlert(ctx context.Context, a Alert) error {
	if a.Key == "" || a.Version == "" {
		return errors.New("an alert must be read before it is cleared")
	}
	_, err := db.s.Put(ctx, store.Record{Key: alertKey(a.Key), Value: emptyValue, Version: a.Version})
	return err
}

// AlertCheck is the alert-check record: the last time any copy of PullCue read
// the deployment's problems.
type AlertCheck struct {
	// FinishedAt is when that reading finished.
	FinishedAt time.Time `json:"finished_at"`
	// Complete is whether no other copy has to read them again soon: it read
	// everything, in a check that could act on all of it, which a copy's first
	// check cannot.
	Complete bool `json:"complete"`
	// Since is when the copy started that was the first to check after
	// PullCue had been stopped, or had never run. Some copy has checked at
	// short intervals ever since.
	Since time.Time `json:"since,omitzero"`
}

// AlertCheck reads the alert-check record. found is false if there is none,
// which means no copy has ever checked.
func (db *DB) AlertCheck(ctx context.Context) (c AlertCheck, found bool, err error) {
	found, err = db.get(ctx, alertCheckKey, &c)
	return c, found, err
}

// PutAlertCheck writes the alert-check record, replacing any there.
func (db *DB) PutAlertCheck(ctx context.Context, c AlertCheck) error {
	if c.FinishedAt.IsZero() {
		return errors.New("the alert-check record needs the time the reading finished")
	}
	c.FinishedAt, c.Since = c.FinishedAt.UTC(), c.Since.UTC()
	return db.put(ctx, alertCheckKey, c)
}

// ClaimAlertHello claims the first message to a destination of alerts, a
// channel or a user by its ID, before it is sent. claimed is false if it was
// claimed already, which means it has been sent or is being sent.
func (db *DB) ClaimAlertHello(ctx context.Context, destination string) (claimed bool, err error) {
	if destination == "" {
		return false, errors.New("the first message needs a destination")
	}
	_, err = db.s.Create(ctx, store.Record{Key: alertHelloKey(destination), Value: emptyValue})
	if errors.Is(err, store.ErrExists) {
		return false, nil
	}
	return err == nil, err
}

// ReleaseAlertHello gives up the claim on the first message to a
// destination, so that it can be sent later.
func (db *DB) ReleaseAlertHello(ctx context.Context, destination string) error {
	return db.s.Delete(ctx, alertHelloKey(destination))
}

func alertHelloKey(destination string) string { return alertHelloPrefix + segment(destination) }
