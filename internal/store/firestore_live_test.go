// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

//go:build live

package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// TestLiveFirestore runs the shared store suite against a real Firestore
// database. PULLCUE_LIVE_FIRESTORE is its store URL. Credentials are found
// as PullCue finds them: PULLCUE_FIRESTORE_CREDENTIALS_FILE if it is set in
// the environment, and otherwise Google's standard discovery. Every key is
// under livetest/<random>/, and everything there is deleted at the end.
func TestLiveFirestore(t *testing.T) {
	url := os.Getenv("PULLCUE_LIVE_FIRESTORE")
	if url == "" {
		t.Skip("PULLCUE_LIVE_FIRESTORE is not set")
	}
	if os.Getenv(EmulatorVariable) != "" {
		t.Fatalf("%s is set, so the test would run against the emulator", EmulatorVariable)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	s, err := Open(ctx, url, Options{GoogleCredentialsFile: os.Getenv(credentialsVariable)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	testStore(t, func(t *testing.T) Store { return newPrefixed(t, s) })
	// The sweep asks the database for its expired records, as PullCue's
	// sweep does, rather than listing.
	t.Run("sweep", func(t *testing.T) { testSweep(t, newPrefixed(t, s)) })
}

// prefixed is a Store that keeps its records under a prefix of another
// store, so that tests share one database and never see each other's
// records.
type prefixed struct {
	s      Store
	prefix string
}

// newPrefixed gives a prefixed store under livetest/<random>/, and deletes
// everything under that prefix when the test ends.
func newPrefixed(t *testing.T, s Store) *prefixed {
	t.Helper()
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	p := &prefixed{s: s, prefix: "livetest/" + hex.EncodeToString(b) + "/"}
	t.Cleanup(func() {
		ctx := context.Background()
		recs, err := s.List(ctx, p.prefix)
		if err != nil {
			t.Errorf("listing %s to clean up: %v", p.prefix, err)
			return
		}
		for _, r := range recs {
			if err := s.Delete(ctx, r.Key); err != nil {
				t.Errorf("cleaning up %s: %v", r.Key, err)
			}
		}
	})
	return p
}

func (p *prefixed) strip(r Record) (Record, error) {
	k, ok := strings.CutPrefix(r.Key, p.prefix)
	if !ok {
		return Record{}, errors.New("a record outside the prefix: " + r.Key)
	}
	r.Key = k
	return r, nil
}

func (p *prefixed) Get(ctx context.Context, key string) (Record, error) {
	r, err := p.s.Get(ctx, p.prefix+key)
	if err != nil {
		return Record{}, err
	}
	return p.strip(r)
}

func (p *prefixed) Put(ctx context.Context, r Record) (Version, error) {
	r.Key = p.prefix + r.Key
	return p.s.Put(ctx, r)
}

func (p *prefixed) Create(ctx context.Context, r Record) (Version, error) {
	r.Key = p.prefix + r.Key
	return p.s.Create(ctx, r)
}

func (p *prefixed) Delete(ctx context.Context, key string) error {
	return p.s.Delete(ctx, p.prefix+key)
}

func (p *prefixed) List(ctx context.Context, prefix string) ([]Record, error) {
	recs, err := p.s.List(ctx, p.prefix+prefix)
	if err != nil {
		return nil, err
	}
	for i, r := range recs {
		if recs[i], err = p.strip(r); err != nil {
			return nil, err
		}
	}
	return recs, nil
}

// Expired implements Expirer, so that the sweep test runs Firestore's
// expiry query. It keeps the keys under the prefix, without the prefix.
func (p *prefixed) Expired(ctx context.Context, before time.Time) ([]string, error) {
	e, ok := p.s.(Expirer)
	if !ok {
		return nil, errors.New("the underlying store is not an Expirer")
	}
	keys, err := e.Expired(ctx, before)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, k := range keys {
		if k, ok := strings.CutPrefix(k, p.prefix); ok {
			out = append(out, k)
		}
	}
	return out, nil
}

// Close does nothing: the underlying store is closed once, by the test.
func (p *prefixed) Close() error { return nil }
