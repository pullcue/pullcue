// Package store is Pull Cue's key-value store: the interface every backend
// implements, the backends, and the sweep that removes expired records.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	// housekeeping only: an expired record is read like any other until the
	// sweep deletes it.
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

// SelfExpiring is implemented by a backend that deletes expired records
// itself. Sweep leaves such a backend alone.
type SelfExpiring interface {
	ExpiresRecords() bool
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

// Open opens the store a URL names. An empty URL means the bbolt file
// DefaultFile. "file:<path>" is a bbolt file at the path, relative to the
// working directory. "mem:" is an empty in-memory store, for tests.
func Open(url string) (Store, error) {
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
		return nil, errors.New("the Firestore store is not built yet")
	default:
		return nil, fmt.Errorf("the store URL %q names no known backend", url)
	}
}

// Sweep deletes the records under each prefix whose expiry is before now. It
// does nothing for a backend that expires records itself. It stops at the
// first error, and the next sweep carries on.
func Sweep(ctx context.Context, s Store, now time.Time, prefixes []string) error {
	if se, ok := s.(SelfExpiring); ok && se.ExpiresRecords() {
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
			if err := s.Delete(ctx, r.Key); err != nil {
				return fmt.Errorf("deleting %q: %w", r.Key, err)
			}
		}
	}
	return nil
}

// normalExpiry gives an expiry in the form every backend returns it: UTC,
// with no monotonic clock reading.
func normalExpiry(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.Round(0).UTC()
}
