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

// ExpiringPrefixes returns the prefixes of every kind of record that can carry
// an expiry, which are the ones the sweep reads: used linking states, retried
// deliveries, late notices, the setup progress, and everything stored about a pull request.
// No other record is ever given an expiry.
func ExpiringPrefixes() []string {
	return append([]string{linkStatesPrefix, retriesPrefix, latePrefix, setupPrefix}, prKinds...)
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

// createIfAbsent writes v as the record with the key, with no expiry, unless
// a record with the key exists, which is then left as it is.
func (db *DB) createIfAbsent(ctx context.Context, key string, v any) error {
	r, err := record(key, v)
	if err != nil {
		return err
	}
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

// decode reads the document of r, whose key is key, into v.
func decode(key string, r store.Record, v any) error {
	if err := json.Unmarshal(r.Value, v); err != nil {
		return fmt.Errorf("reading the record %q: %w", key, err)
	}
	return nil
}
