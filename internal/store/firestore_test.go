// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// emulatorHost returns the Firestore emulator's address, or skips the test
// when none is set.
func emulatorHost(t *testing.T) string {
	t.Helper()
	host := os.Getenv(EmulatorVariable)
	if host == "" {
		t.Skip(EmulatorVariable + " is not set")
	}
	return host
}

// newProject gives a project name no test has used, so that its store is
// empty.
func newProject(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "test-" + hex.EncodeToString(b)
}

// openEmulator opens a Firestore store on the emulator, in project.
func openEmulator(t *testing.T, project string) *Firestore {
	t.Helper()
	emulatorHost(t)
	f, err := openFirestore(context.Background(), "firestore://"+project, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestFirestore(t *testing.T) {
	emulatorHost(t)
	testStore(t, func(t *testing.T) Store { return openEmulator(t, newProject(t)) })
}

func TestFirestoreSweep(t *testing.T) {
	testSweep(t, openEmulator(t, newProject(t)))
}

func TestFirestoreListPages(t *testing.T) {
	f := openEmulator(t, newProject(t))
	ctx := context.Background()
	const n = 1203
	want := make([]string, n)
	for i := range want {
		want[i] = fmt.Sprintf("big/%d", i)
	}
	var wg sync.WaitGroup
	errs := make(chan error, n)
	sem := make(chan struct{}, 32)
	for _, k := range want {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if _, err := f.Create(ctx, Record{Key: k, Value: json.RawMessage(`1`)}); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	mustPut(t, f, Record{Key: "bigger", Value: json.RawMessage(`1`)})
	slices.Sort(want)
	var got []string
	for _, r := range mustList(t, f, "big/") {
		got = append(got, r.Key)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("List gave %d keys, want %d in key order", len(got), len(want))
	}
}

func TestFirestoreListOrder(t *testing.T) {
	f := openEmulator(t, newProject(t))
	keys := []string{"a.b", "a/b", "a-b", "a", "a/a/c", "b"}
	for _, k := range keys {
		mustPut(t, f, Record{Key: k, Value: json.RawMessage(`1`)})
	}
	var got []string
	for _, r := range mustList(t, f, "a") {
		got = append(got, r.Key)
	}
	if want := []string{"a", "a-b", "a.b", "a/a/c", "a/b"}; !slices.Equal(got, want) {
		t.Fatalf("List gave %v, want %v", got, want)
	}
}

func TestFirestoreExpired(t *testing.T) {
	f := openEmulator(t, newProject(t))
	f.pageSize = 3
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	var want []string
	for i := range 8 {
		k := fmt.Sprintf("old/%d", i)
		// Two records share each expiry, so that a page ends between two
		// records with the same expiry.
		mustPut(t, f, Record{Key: k, Value: json.RawMessage(`1`), Expires: now.Add(-time.Duration(i/2+1) * time.Hour)})
		want = append(want, k)
	}
	mustPut(t, f, Record{Key: "new/1", Value: json.RawMessage(`1`), Expires: now.Add(time.Hour)})
	mustPut(t, f, Record{Key: "new/2", Value: json.RawMessage(`1`), Expires: now})
	mustPut(t, f, Record{Key: "never", Value: json.RawMessage(`1`)})
	got, err := f.Expired(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Expired gave %v, want %v", got, want)
	}
}

func TestFirestoreTwoCopies(t *testing.T) {
	p := newProject(t)
	a, b := openEmulator(t, p), openEmulator(t, p)
	ctx := context.Background()
	v, err := a.Create(ctx, Record{Key: "k", Value: json.RawMessage(`1`)})
	if err != nil {
		t.Fatal(err)
	}
	if r := mustGet(t, b, "k"); r.Version != v || string(r.Value) != "1" {
		t.Fatalf("the second copy read %+v", r)
	}
	if _, err := b.Create(ctx, Record{Key: "k", Value: json.RawMessage(`2`)}); !errors.Is(err, ErrExists) {
		t.Fatalf("Create on the second copy: %v, want ErrExists", err)
	}
	// The startup check's document is not a record.
	if recs := mustList(t, a, ""); len(recs) != 1 {
		t.Fatalf("List of everything gave %d records, want 1", len(recs))
	}
}

func TestFirestoreKeysRefused(t *testing.T) {
	f := openEmulator(t, newProject(t))
	ctx := context.Background()
	for _, k := range []string{"", "..", "__x__"} {
		if _, err := f.Create(ctx, Record{Key: k, Value: json.RawMessage(`1`)}); err == nil {
			t.Errorf("Create(%q) succeeded", k)
		}
		if _, err := f.Get(ctx, k); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q): %v", k, err)
		}
	}
}

// scriptServer answers each request with the next of its answers, the last
// one again once they run out, and records the requests.
type scriptServer struct {
	mu      sync.Mutex
	answers []answer
	calls   int
	paths   []string
	bodies  []string
}

type answer struct {
	status int
	body   string
}

func (s *scriptServer) store(t *testing.T) *Firestore {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.paths = append(s.paths, r.Method+" "+r.URL.EscapedPath())
		body, _ := io.ReadAll(r.Body)
		s.bodies = append(s.bodies, string(body))
		a := s.answers[min(s.calls, len(s.answers)-1)]
		s.calls++
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	}))
	t.Cleanup(srv.Close)
	f := newFirestore(&fsClient{http: srv.Client(), base: srv.URL + "/v1/"}, "p", "(default)")
	f.newWrite = func() string { return "0000000000000000" }
	return f
}

const (
	abortedBody = `{"error":{"code":409,"message":"Transaction lock timeout.","status":"ABORTED"}}`
	commitBody  = `{"writeResults":[{"updateTime":"2026-12-18T04:15:55.165307Z"}],"commitTime":"2026-12-18T04:15:55.165307Z"}`
)

func TestFirestoreAbortedVersionedPut(t *testing.T) {
	s := &scriptServer{answers: []answer{{409, abortedBody}}}
	f := s.store(t)
	var log bytes.Buffer
	f.log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f.wait = func(context.Context, time.Duration) error { t.Error("a versioned Put waited to repeat"); return nil }
	_, err := f.Put(context.Background(), Record{Key: "a/b", Value: json.RawMessage(`1`), Version: "2026-12-18T04:15:55.165307Z"})
	if !errors.Is(err, ErrConflict) || s.calls != 1 {
		t.Fatalf("got %v after %d calls, want ErrConflict after 1", err, s.calls)
	}
	if !strings.Contains(log.String(), "ABORTED") || !strings.Contains(log.String(), "key=a/b") {
		t.Errorf("log %q", log.String())
	}
}

func TestFirestoreAbortedCreate(t *testing.T) {
	s := &scriptServer{answers: []answer{{409, abortedBody}, {409, abortedBody}, {200, commitBody}}}
	f := s.store(t)
	var log bytes.Buffer
	f.log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var waits []time.Duration
	f.wait = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	v, err := f.Create(context.Background(), Record{Key: "a%b", Value: json.RawMessage(`1`)})
	if err != nil || v != "2026-12-18T04:15:55.165307Z" || s.calls != 3 {
		t.Fatalf("got %q, %v after %d calls", v, err, s.calls)
	}
	if n := strings.Count(log.String(), "store_key=a%b repeat="); n != 2 {
		t.Errorf("%d repeat lines in log %q, want 2", n, log.String())
	}
	if !slices.Equal(waits, []time.Duration{20 * time.Millisecond, 40 * time.Millisecond}) {
		t.Fatalf("waits %v", waits)
	}

	s = &scriptServer{answers: []answer{{409, abortedBody}}}
	f = s.store(t)
	waits = nil
	f.wait = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	_, err = f.Create(context.Background(), Record{Key: "a", Value: json.RawMessage(`1`)})
	if err == nil || errors.Is(err, ErrExists) || errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound) {
		t.Fatalf("after six ABORTED answers: %v", err)
	}
	want := []time.Duration{20, 40, 80, 160, 320}
	for i := range want {
		want[i] *= time.Millisecond
	}
	if s.calls != 6 || !slices.Equal(waits, want) {
		t.Fatalf("%d calls, waits %v; want 6 calls, waits %v", s.calls, waits, want)
	}
}

func TestFirestoreAbortedPutAndDelete(t *testing.T) {
	s := &scriptServer{answers: []answer{{409, abortedBody}, {200, commitBody}}}
	f := s.store(t)
	f.wait = func(context.Context, time.Duration) error { return nil }
	if _, err := f.Put(context.Background(), Record{Key: "a", Value: json.RawMessage(`1`)}); err != nil || s.calls != 2 {
		t.Fatalf("Put: %v after %d calls", err, s.calls)
	}
	s = &scriptServer{answers: []answer{{409, abortedBody}, {200, `{"writeResults":[{}],"commitTime":"2026-12-18T04:16:01.536114Z"}`}}}
	f = s.store(t)
	f.wait = func(context.Context, time.Duration) error { return nil }
	if err := f.Delete(context.Background(), "a"); err != nil || s.calls != 2 {
		t.Fatalf("Delete: %v after %d calls", err, s.calls)
	}
}

func TestFirestoreJitterWait(t *testing.T) {
	start := time.Now()
	if err := jitterWait(context.Background(), 10*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 10*time.Millisecond {
		t.Fatalf("waited %v", d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := jitterWait(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestFirestoreCannedAnswers(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		status int
		file   string
		op     func(f *Firestore) error
		want   error
	}{
		"get missing": {200, "batch_get_missing.json", func(f *Firestore) error { _, err := f.Get(ctx, "missing"); return err }, ErrNotFound},
		"create exists": {409, "commit_already_exists.json", func(f *Firestore) error {
			_, err := f.Create(ctx, Record{Key: "a", Value: json.RawMessage(`1`)})
			return err
		}, ErrExists},
		"put stale": {400, "commit_failed_precondition.json", func(f *Firestore) error {
			_, err := f.Put(ctx, Record{Key: "a", Value: json.RawMessage(`1`), Version: "x"})
			return err
		}, ErrConflict},
		"put missing": {404, "get_not_found.json", func(f *Firestore) error {
			_, err := f.Put(ctx, Record{Key: "a", Value: json.RawMessage(`1`), Version: "x"})
			return err
		}, ErrConflict},
	} {
		// The saved bodies name the project "testdata", and the store here
		// is in project "p".
		body := strings.ReplaceAll(string(readTestdata(t, c.file)), "projects/testdata/", "projects/p/")
		s := &scriptServer{answers: []answer{{c.status, body}}}
		if err := c.op(s.store(t)); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}

	// An answer that holds neither the document nor its absence is an
	// error, never a record.
	s := &scriptServer{answers: []answer{{200, "[]"}}}
	if r, err := s.store(t).Get(ctx, "a"); err == nil {
		t.Errorf("an empty answer gave %+v", r)
	}

	// A 404 is an error, not ErrNotFound: batchGet reports a missing
	// document in its body, and a 404 means the database is missing.
	s = &scriptServer{answers: []answer{{404, string(readTestdata(t, "get_not_found.json"))}}}
	if _, err := s.store(t).Get(ctx, "a"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("a 404 gave %v", err)
	}

	// The document is named in the body, with the ID escaped once.
	s = &scriptServer{answers: []answer{{200, string(readTestdata(t, "batch_get_found.json"))}}}
	f := s.store(t)
	f.db = "projects/testdata/databases/(default)"
	f.coll = testCollection
	r, err := f.Get(ctx, "pulls/o/r/1")
	if err != nil || string(r.Value) != `{"a":1}` {
		t.Fatalf("got %+v, %v", r, err)
	}
	if want := "POST /v1/projects/testdata/databases/(default)/documents:batchGet"; s.paths[0] != want {
		t.Errorf("path %q, want %q", s.paths[0], want)
	}
	if want := `{"documents":["` + testCollection + `/pulls%2Fo%2Fr%2F1"]}`; s.bodies[0] != want {
		t.Errorf("body %s, want %s", s.bodies[0], want)
	}

	// A refused write names the operation and the key.
	s = &scriptServer{answers: []answer{{400, string(readTestdata(t, "commit_too_large.json"))}}}
	_, err = s.store(t).Put(ctx, Record{Key: "a/b", Value: json.RawMessage(`1`)})
	if err == nil || !strings.Contains(err.Error(), `writing "a/b"`) || !strings.Contains(err.Error(), "INVALID_ARGUMENT") {
		t.Errorf("got %v", err)
	}
}

func TestFirestoreQueryPages(t *testing.T) {
	// A full page of two documents, then an empty page.
	s := &scriptServer{answers: []answer{
		{200, strings.ReplaceAll(string(readTestdata(t, "query_two.json")), "projects/testdata/", "projects/p/")},
		{200, string(readTestdata(t, "query_empty.json"))},
	}}
	f := s.store(t)
	f.pageSize = 2
	recs, err := f.List(context.Background(), "pulls/")
	if err != nil || len(recs) != 2 || s.calls != 2 {
		t.Fatalf("got %d records, %v, after %d calls", len(recs), err, s.calls)
	}
}

func TestOpenFirestoreStartupCheck(t *testing.T) {
	// The body Firestore sends for a project that does not exist. An
	// account without the role gets the same status.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":403,"message":"Permission denied on resource project p.","status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"CONSUMER_INVALID","domain":"googleapis.com"}]}}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv(EmulatorVariable, strings.TrimPrefix(srv.URL, "http://"))
	_, err := Open(context.Background(), "firestore://p", Options{})
	if err == nil || !strings.Contains(err.Error(), firestoreRole) || !strings.Contains(err.Error(), "project ID") ||
		!strings.Contains(err.Error(), "projects/p/databases/(default)") {
		t.Fatalf("got %v, want the role, the project ID and the database named", err)
	}
}

func TestOpenFirestoreURLs(t *testing.T) {
	ctx := context.Background()
	t.Setenv(EmulatorVariable, "")
	// No credentials anywhere: Google's variable names a missing file, so
	// that the machine's own credentials are not found either.
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "missing.json"))
	if _, err := Open(ctx, "firestore://p", Options{}); err == nil || !strings.Contains(err.Error(), credentialsVariable) {
		t.Errorf("with no credentials: %v, want an error that names %s", err, credentialsVariable)
	}
	for _, u := range []string{"firestore://", "firestore://p/db/x", "firestore://p/"} {
		if s, err := Open(ctx, u, Options{}); err == nil {
			_ = s.Close()
			t.Errorf("Open(%q) succeeded", u)
		}
	}
}

func TestOpenFirestoreEmulator(t *testing.T) {
	emulatorHost(t)
	s, err := Open(context.Background(), "firestore://"+newProject(t)+"/second", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, ok := s.(*Firestore); !ok {
		t.Fatalf("Open gave %T", s)
	}
}
