// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
)

// convert writes the format record as a later version of PullCue does.
func convert(t *testing.T, s store.Store) {
	t.Helper()
	if _, err := s.Put(t.Context(), store.Record{Key: "format", Value: json.RawMessage(`{"format":3,"version":"0.3.0"}`)}); err != nil {
		t.Fatal(err)
	}
}

// PullCue does not start on a store that a later version has converted, and
// calls neither GitHub nor Slack before it stops.
func TestStartStoreNewer(t *testing.T) {
	cfg := fullConfig(t)
	cfg.StoreURL = "file:" + filepath.Join(t.TempDir(), "pullcue.db")
	st, err := store.Open(t.Context(), cfg.StoreURL, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	convert(t, st)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	gh := ownedAppOn(t, func(_ http.ResponseWriter, r *http.Request) { t.Errorf("GitHub: %s %s", r.Method, r.URL.Path) })
	slack := slackStandIn(t, func(_ http.ResponseWriter, r *http.Request) bool {
		t.Errorf("Slack: %s", r.URL.Path)
		return false
	})
	err = start(t.Context(), quietLog(), "dev", cfg, gh, slack)
	if _, ok := errors.AsType[*records.NewerError](err); !ok || !strings.Contains(err.Error(), "Run PullCue 0.3.0 or later") {
		t.Errorf("err = %v, want a NewerError that names 0.3.0", err)
	}
	// It has let go of the file.
	if st, err = store.Open(t.Context(), cfg.StoreURL, store.Options{}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
}

// In setup mode the store counts as one that cannot be opened.
func TestSetupStoreNewer(t *testing.T) {
	url := "file:" + filepath.Join(t.TempDir(), "pullcue.db")
	st, err := store.Open(t.Context(), url, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	convert(t, st)
	_ = st.Close()
	s := newSetupStore(setupConfig(url), quietLog())
	defer func() { _ = s.close() }()
	if _, err := s.progress(t.Context()); err == nil || !strings.Contains(err.Error(), "newer than this version of PullCue") {
		t.Errorf("progress = %v, want the reason", err)
	}
}

// The timer stops PullCue once the store is converted, and not when the
// format cannot be read.
func TestFormatTimer(t *testing.T) {
	mem := store.NewMemory()
	ctx, stop := context.WithCancelCause(t.Context())
	defer stop(nil)
	timer := formatTimer(records.New(mem), stop)
	if err := timer.first(ctx); err != nil || ctx.Err() != nil {
		t.Fatalf("a store of this format: %v, %v", err, ctx.Err())
	}
	broken := formatTimer(records.New(brokenStore{mem}), stop)
	if err := broken.next(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("an unread format: %v, %v, want an error and no stop", err, ctx.Err())
	}
	convert(t, mem)
	if err := timer.next(ctx); err != nil {
		t.Error(err)
	}
	if _, ok := errors.AsType[*records.NewerError](context.Cause(ctx)); !ok {
		t.Errorf("cause = %v, want a NewerError", context.Cause(ctx))
	}
}

// brokenStore fails every Get.
type brokenStore struct{ store.Store }

func (brokenStore) Get(context.Context, string) (store.Record, error) {
	return store.Record{}, errors.New("no answer")
}

// A running PullCue stops with the error once another copy, of a later
// version, converts the Firestore database they share.
func TestFirestoreConvertedWhileRunning(t *testing.T) {
	if os.Getenv(store.EmulatorVariable) == "" {
		t.Skip(store.EmulatorVariable + " is not set")
	}
	old := formatInterval
	formatInterval = 50 * time.Millisecond
	defer func() { formatInterval = old }()
	gh, slack, key := standIns(t, http.StatusOK)
	cfg := fullConfig(t)
	cfg.GitHub.PrivateKey = config.NewSecret(key)
	cfg.StoreURL = fmt.Sprintf("firestore://format-%d", time.Now().UnixNano())
	if err := runUntilConverted(t, cfg, gh, slack); err == nil ||
		!strings.HasPrefix(err.Error(), "the data store is newer than this version of PullCue") {
		t.Errorf("stopped with %v, want a NewerError first", err)
	}
}

func runUntilConverted(t *testing.T, cfg config.Config, gh *githubapp.App, slack *slackapp.Client) error {
	t.Helper()
	logs := newWaitLog("expired records deleted from the data store")
	done := make(chan error, 1)
	go func() { done <- start(t.Context(), slog.New(slog.NewTextHandler(logs, nil)), "dev", cfg, gh, slack) }()
	select {
	case <-logs.seen:
	case err := <-done:
		t.Fatalf("stopped before the store was converted: %v\n%s", err, logs)
	case <-time.After(30 * time.Second):
		t.Fatalf("not running after 30 seconds:\n%s", logs)
	}
	st, err := store.Open(t.Context(), cfg.StoreURL, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	convert(t, st)
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatalf("still running after 30 seconds:\n%s", logs)
		return nil
	}
}
