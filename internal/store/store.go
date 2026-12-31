// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package store is PullCue's key-value store: the interface every backend
// implements, the backends, and the sweep that removes expired records.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"
)

// The errors a Store reports. Test for them with errors.Is.
var (
	// ErrNotFound means Get found no record with the key.
	ErrNotFound = errors.New("record not found")
	// ErrExists means Create found a record with the key already.
	ErrExists = errors.New("record already exists")
	// ErrConflict means Put was given a version and the record is absent or
	// has another version.
	ErrConflict = errors.New("record has changed")
)

// Version identifies one write of a record. It is opaque: compare versions
// for equality only. Every write gives a record a new version, and a record
// that is deleted and created again never repeats one. The zero Version means
// no version.
type Version string

// Record is one stored record.
type Record struct {
	// Key is the record's key.
	Key string
	// Value is the record's JSON document.
	Value json.RawMessage
	// Version is the version the record was read at. Given to Put, it is the
	// version the stored record must still have.
	Version Version
	// Expires is when the record may be removed. Zero means never. It is
	// kept to the microsecond: anything finer is dropped. It is housekeeping
	// only: an expired record is read like any other until the sweep deletes
	// it.
	Expires time.Time
}

// Store is a key-value store of JSON records.
//
// Create and Put with a version are atomic. Nothing else is: there are no
// transactions across records.
type Store interface {
	// Get reads the record with the key, or returns ErrNotFound.
	Get(ctx context.Context, key string) (Record, error)
	// Put writes r.Value and r.Expires under r.Key, replacing any record
	// there, and returns the new version. If r.Version is set, Put writes
	// only if the stored record exists and has that version, and otherwise
	// returns ErrConflict.
	Put(ctx context.Context, r Record) (Version, error)
	// Create writes r.Value and r.Expires under r.Key only if no record has
	// the key, and returns the new version. Otherwise it returns ErrExists.
	// r.Version is ignored.
	Create(ctx context.Context, r Record) (Version, error)
	// Delete removes the record with the key. Removing an absent key
	// succeeds.
	Delete(ctx context.Context, key string) error
	// List returns the records whose keys start with prefix, in key order.
	List(ctx context.Context, prefix string) ([]Record, error)
	// Close releases the store. It must not be used afterwards.
	Close() error
}

// Expirer is implemented by a backend that can find its expired records
// without reading every record.
type Expirer interface {
	// Expired returns the keys of the records whose expiry is before the time.
	Expired(ctx context.Context, before time.Time) ([]string, error)
}

// The prefixes of the URLs Open understands.
const (
	schemeFile       = "file:"
	schemeMem        = "mem:"
	schemeFirestore  = "firestore://"
	schemePostgres   = "postgres://"
	schemePostgresql = "postgresql://"
)

// DefaultFile is the file the default store uses, relative to the working
// directory.
const DefaultFile = "pullcue.db"

// Options are the settings Open passes to a backend. The file and the map
// ignore them.
type Options struct {
	// GoogleCredentialsFile is the path of a Google credentials file, for
	// the Firestore backend. Empty means Google's standard discovery.
	GoogleCredentialsFile string
	// TokenTimeout limits each request to Google for a token made with a
	// credentials file. Zero means 10 seconds.
	TokenTimeout time.Duration
	// PostgresPassword is the database user's password, for the Postgres
	// backend. Empty means that the server is expected to ask for none.
	PostgresPassword string
	// PostgresGoogleIAM makes the Postgres backend sign in with a Google access
	// token in place of the password, as Cloud SQL's IAM login asks.
	PostgresGoogleIAM bool
	// PostgresGoogleCredentialsFile is the path of a Google credentials file for
	// that token. Empty means Google's standard discovery.
	PostgresGoogleCredentialsFile string
	// Log receives the backend's warnings. Nil discards them.
	Log *slog.Logger
}

func (o Options) log() *slog.Logger {
	if o.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return o.Log
}

// Open opens the store a URL names. An empty URL means the bbolt file
// DefaultFile. "file:<path>" is a bbolt file at the path, relative to the
// working directory. "mem:" is an empty in-memory store, for tests.
// "firestore://<project>" or "firestore://<project>/<database>" is a Cloud
// Firestore database in Native mode; Open writes and deletes one document
// there, so that a database PullCue cannot use is reported now.
// "postgres://<user>@<host>:<port>/<database>", or the same with postgresql://,
// is a Postgres database; Open creates PullCue's table there if it is missing,
// and checks that PullCue can use it.
func Open(ctx context.Context, url string, opts Options) (Store, error) {
	switch {
	case url == "":
		return openBolt(DefaultFile)
	case strings.HasPrefix(url, schemeFile):
		path := strings.TrimPrefix(url, schemeFile)
		if path == "" {
			return nil, errors.New("the store URL file: names no file")
		}
		return openBolt(path)
	case url == schemeMem:
		return NewMemory(), nil
	case strings.HasPrefix(url, schemeFirestore):
		return openFirestore(ctx, url, opts)
	case isPostgresURL(url):
		return openPostgres(ctx, url, opts)
	default:
		// The URL is not shown, because it can hold a password.
		return nil, errors.New("the store URL names no known backend: it has to have one of the forms file:<path>, firestore://<project>, firestore://<project>/<database> and postgres://<user>@<host>:<port>/<database>")
	}
}

// Kind is one of the kinds of store.
type Kind int

const (
	// KindUnknown is for a URL that names no store that Open understands.
	KindUnknown Kind = iota
	KindFile
	// KindMemory loses its records when PullCue stops.
	KindMemory
	KindFirestore
	KindPostgres
)

// Describe says in words what a store URL names, such as "the file
// /var/lib/pullcue/pullcue.db", for a person to read, and what kind of store
// it is. The path of a file is absolute. name is empty with KindUnknown.
func Describe(url string) (name string, kind Kind) {
	switch {
	case url == "":
		return describeFile(DefaultFile), KindFile
	case strings.HasPrefix(url, schemeFile) && url != schemeFile:
		return describeFile(strings.TrimPrefix(url, schemeFile)), KindFile
	case url == schemeMem:
		return "memory", KindMemory
	case strings.HasPrefix(url, schemeFirestore):
		project, database, err := parseFirestoreURL(url)
		if err != nil {
			return "", KindUnknown
		}
		return fmt.Sprintf("the database %s of the Google Cloud project %s", database, project), KindFirestore
	case isPostgresURL(url):
		a, err := parsePostgresURL(url)
		if err != nil {
			return "", KindUnknown
		}
		return fmt.Sprintf("the database %s on the Postgres server %s, as %s", a.database, a.host, a.user), KindPostgres
	default:
		return "", KindUnknown
	}
}

// describeFile names a file by its absolute path, or by path if the working
// directory is not known.
func describeFile(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return "the file " + path
}

// Sweep deletes the records under each prefix whose expiry is before now.
// A backend that is an Expirer is asked for its expired records, and only
// those under the prefixes are deleted. Any other backend is listed prefix by
// prefix. del deletes the record with a key and whatever goes with it, and may be
// nil if nothing does. Sweep stops at the first error, and the next sweep carries
// on.
func Sweep(ctx context.Context, s Store, now time.Time, prefixes []string, del func(ctx context.Context, key string) error) error {
	if del == nil {
		del = s.Delete
	}
	remove := func(key string) error {
		if err := del(ctx, key); err != nil {
			return fmt.Errorf("deleting %q: %w", key, err)
		}
		return nil
	}
	if e, ok := s.(Expirer); ok {
		keys, err := e.Expired(ctx, now)
		if err != nil {
			return fmt.Errorf("finding expired records: %w", err)
		}
		for _, key := range keys {
			if !hasAnyPrefix(key, prefixes) {
				continue
			}
			if err := remove(key); err != nil {
				return err
			}
		}
		return nil
	}
	for _, prefix := range prefixes {
		recs, err := s.List(ctx, prefix)
		if err != nil {
			return fmt.Errorf("listing %q: %w", prefix, err)
		}
		for _, r := range recs {
			if r.Expires.IsZero() || !r.Expires.Before(now) {
				continue
			}
			if err := remove(r.Key); err != nil {
				return err
			}
		}
	}
	return nil
}

// hasAnyPrefix reports whether key starts with one of prefixes.
func hasAnyPrefix(key string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// normalExpiry gives an expiry in the form every backend returns it: UTC,
// truncated to the microsecond, with no monotonic clock reading.
func normalExpiry(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.Round(0).UTC().Truncate(time.Microsecond)
}
