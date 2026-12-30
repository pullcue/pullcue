// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package records holds PullCue's typed records over the key-value store.
// Every key in the product is built here and nowhere else, and so is the
// order in which a record and its pointer are written and how a claim is
// made.
package records

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

// InstallationID is a GitHub App installation's numeric ID.
type InstallationID int64

// RepositoryID is a GitHub repository's numeric ID.
type RepositoryID int64

// TeamID is a GitHub team's numeric ID.
type TeamID int64

// GitHubUserID is a GitHub user's numeric ID. Logins can be renamed, so
// records hold this.
type GitHubUserID int64

func (id InstallationID) String() string { return strconv.FormatInt(int64(id), 10) }
func (id RepositoryID) String() string   { return strconv.FormatInt(int64(id), 10) }
func (id TeamID) String() string         { return strconv.FormatInt(int64(id), 10) }
func (id GitHubUserID) String() string   { return strconv.FormatInt(int64(id), 10) }

// PRRef names a pull request by its installation, repository and number.
type PRRef struct {
	Installation InstallationID
	Repository   RepositoryID
	Number       int
}

// DB reads and writes typed records in a Store.
type DB struct {
	s store.Store
}

// New returns a DB over s.
func New(s store.Store) *DB {
	return &DB{s: s}
}

// expiringPrefixes returns the prefixes of every kind of record that can carry
// an expiry, which are the ones the sweep reads: used linking states, retried
// deliveries, removed installations, the setup progress, the queue's entries, the
// records of its destinations, the failures that 0.1.0 kept, pull requests, and
// repositories that were looked at. No other record is ever given an expiry.
func expiringPrefixes() []string {
	return []string{linkStatesPrefix, retriesPrefix, uninstalledPrefix, setupPrefix, queuePrefix, destPrefix, unmatchedPrefix, prsPrefix, looksPrefix}
}

// Sweep deletes the records whose expiry has passed. The rest of what is stored
// about a pull request has no expiry of its own, and goes with its record.
func (db *DB) Sweep(ctx context.Context, now time.Time) error {
	heads := map[string][]store.Record{}
	return store.Sweep(ctx, db.s, now, expiringPrefixes(), func(ctx context.Context, key string) error {
		switch {
		case strings.HasPrefix(key, prsPrefix):
			return db.sweepPR(ctx, key, now, heads)
		case strings.HasPrefix(key, looksPrefix):
			return db.sweepLook(ctx, key, now)
		}
		return db.s.Delete(ctx, key)
	})
}

// stillExpired reads a record that the sweep found expired. expired is false if it
// has gone, or has been given another expiry or none since.
func (db *DB) stillExpired(ctx context.Context, key string, now time.Time) (r store.Record, expired bool, err error) {
	r, err = db.s.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return store.Record{}, false, nil
	}
	if err != nil {
		return store.Record{}, false, err
	}
	return r, !r.Expires.IsZero() && r.Expires.Before(now), nil
}

// deleteAll deletes every record whose key starts with prefix, or as many as it can until
// ctx is done. A file and a map take no notice of ctx.
func (db *DB) deleteAll(ctx context.Context, prefix string) error {
	recs, err := db.s.List(ctx, prefix)
	if err != nil {
		return err
	}
	for _, r := range recs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := db.s.Delete(ctx, r.Key); err != nil {
			return err
		}
	}
	return nil
}

// emptyValue is the document of a record whose key is its content.
var emptyValue = json.RawMessage(`{}`)

// segment makes a value from outside PullCue, such as a chat user ID, safe to
// use as one segment of a key: it cannot contain a slash.
func segment(s string) string { return url.PathEscape(s) }

// unescape reads back a value that segment made safe.
func unescape(s string) (string, error) { return url.PathUnescape(s) }

// get reads the record with the key into v. found is false if there is none.
func (db *DB) get(ctx context.Context, key string, v any) (found bool, err error) {
	r, err := db.s.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := decode(key, r, v); err != nil {
		return false, err
	}
	return true, nil
}

// put writes v under the key, replacing any record there.
func (db *DB) put(ctx context.Context, key string, v any) error {
	r, err := record(key, v)
	if err != nil {
		return err
	}
	_, err = db.s.Put(ctx, r)
	return err
}

// save writes a record that is changed, with the version it was read at, or one
// that has none only if there is none. Losing the race either way is ErrConflict.
func (db *DB) save(ctx context.Context, r store.Record) (store.Version, error) {
	if r.Version == "" {
		return db.create(ctx, r)
	}
	return db.s.Put(ctx, r)
}

// createIfAbsent writes v as the record with the key, unless a record with the
// key exists, which is then left as it is. The record may be removed after
// expires. Zero means never.
func (db *DB) createIfAbsent(ctx context.Context, key string, v any, expires time.Time) error {
	r, err := record(key, v)
	if err != nil {
		return err
	}
	r.Expires = expires
	if _, err := db.s.Create(ctx, r); err != nil && !errors.Is(err, store.ErrExists) {
		return err
	}
	return nil
}

// record encodes v as the record with the key, with no version and no
// expiry.
func record(key string, v any) (store.Record, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return store.Record{}, fmt.Errorf("encoding the record %q: %w", key, err)
	}
	return store.Record{Key: key, Value: b}, nil
}

// DamagedError is a record that is not what PullCue writes. Reading it again does
// not help.
type DamagedError struct {
	Key string
	Err error
}

// Error implements error.
func (e *DamagedError) Error() string { return fmt.Sprintf("reading the record %q: %v", e.Key, e.Err) }

// Unwrap gives what is wrong with the record.
func (e *DamagedError) Unwrap() error { return e.Err }

// decode reads the document of r, whose key is key, into v. The error is a
// DamagedError.
func decode(key string, r store.Record, v any) error {
	if err := json.Unmarshal(r.Value, v); err != nil {
		return &DamagedError{Key: key, Err: err}
	}
	return nil
}
