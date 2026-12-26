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
	schemeFile      = "file:"
	schemeMem       = "mem:"
	schemeFirestore = "firestore://"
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
	// credentials file. Zero means no limit.
	TokenTimeout time.Duration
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
	default:
		// A URL meant for another database can hold a password.
		if scheme, _, ok := strings.Cut(url, "://"); ok {
			url = scheme + "://..."
		}
		return nil, fmt.Errorf("the store URL %q names no known backend", url)
	}
}

// Describe says in words what a store URL names, such as "the file
// /var/lib/pullcue/pullcue.db", for a person to read. The path of a file is
// absolute. lasting is false for a store that loses its records when PullCue
// stops. name is empty if the URL names no store that Open understands.
func Describe(url string) (name string, lasting bool) {
	switch {
	case url == "":
		return describeFile(DefaultFile), true
	case strings.HasPrefix(url, schemeFile) && url != schemeFile:
		return describeFile(strings.TrimPrefix(url, schemeFile)), true
	case url == schemeMem:
		return "memory", false
	case strings.HasPrefix(url, schemeFirestore):
		project, database, err := parseFirestoreURL(url)
		if err != nil {
			return "", true
		}
		return fmt.Sprintf("the database %s of the Google Cloud project %s", database, project), true
	default:
		return "", true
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
// prefix. first is called with the key of each record before it is deleted, to
// delete what goes with it, and may be nil. Sweep stops at the first error, and
// the next sweep carries on.
func Sweep(ctx context.Context, s Store, now time.Time, prefixes []string, first func(ctx context.Context, key string) error) error {
	remove := func(key string) error {
		if first != nil {
			if err := first(ctx, key); err != nil {
				return fmt.Errorf("deleting what goes with %q: %w", key, err)
			}
		}
		if err := s.Delete(ctx, key); err != nil {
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
