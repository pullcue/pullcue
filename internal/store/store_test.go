// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// testStore exercises every operation and error of a Store. Each backend's
// test calls it with a function that returns a new, empty store.
func testStore(t *testing.T, newStore func(t *testing.T) Store) {
	ctx := context.Background()

	t.Run("get missing", func(t *testing.T) {
		s := newStore(t)
		if _, err := s.Get(ctx, "nope"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Get of a missing key: got %v, want ErrNotFound", err)
		}
	})

	t.Run("create then get", func(t *testing.T) {
		s := newStore(t)
		v, err := s.Create(ctx, Record{Key: "a", Value: json.RawMessage(`{"n":1}`)})
		if err != nil {
			t.Fatal(err)
		}
		if v == "" {
			t.Fatal("Create returned no version")
		}
		r, err := s.Get(ctx, "a")
		if err != nil {
			t.Fatal(err)
		}
		if r.Key != "a" || string(r.Value) != `{"n":1}` || r.Version != v || !r.Expires.IsZero() {
			t.Fatalf("Get gave %+v, want key a, value {\"n\":1}, version %q, no expiry", r, v)
		}
	})

	t.Run("create twice", func(t *testing.T) {
		s := newStore(t)
		if _, err := s.Create(ctx, Record{Key: "a", Value: json.RawMessage(`1`)}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Create(ctx, Record{Key: "a", Value: json.RawMessage(`2`)}); !errors.Is(err, ErrExists) {
			t.Fatalf("second Create: got %v, want ErrExists", err)
		}
		if r := mustGet(t, s, "a"); string(r.Value) != `1` {
			t.Fatalf("second Create changed the value to %s", r.Value)
		}
	})

	t.Run("put without a version", func(t *testing.T) {
		s := newStore(t)
		v1, err := s.Put(ctx, Record{Key: "a", Value: json.RawMessage(`1`)})
		if err != nil {
			t.Fatal(err)
		}
		v2, err := s.Put(ctx, Record{Key: "a", Value: json.RawMessage(`2`)})
		if err != nil {
			t.Fatal(err)
		}
		if v1 == v2 {
			t.Fatalf("two writes gave the same version %q", v1)
		}
		if r := mustGet(t, s, "a"); string(r.Value) != `2` || r.Version != v2 {
			t.Fatalf("Get gave %+v, want value 2 at version %q", r, v2)
		}
	})

	t.Run("put with the current version", func(t *testing.T) {
		s := newStore(t)
		mustCreate(t, s, "a", `1`)
		r := mustGet(t, s, "a")
		r.Value = json.RawMessage(`2`)
		v, err := s.Put(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if v == r.Version {
			t.Fatal("Put kept the old version")
		}
		if got := mustGet(t, s, "a"); string(got.Value) != `2` || got.Version != v {
			t.Fatalf("Get gave %+v, want value 2 at version %q", got, v)
		}
	})

	t.Run("put with a stale version", func(t *testing.T) {
		s := newStore(t)
		mustCreate(t, s, "a", `1`)
		stale := mustGet(t, s, "a")
		if _, err := s.Put(ctx, Record{Key: "a", Value: json.RawMessage(`2`)}); err != nil {
			t.Fatal(err)
		}
		stale.Value = json.RawMessage(`3`)
		if _, err := s.Put(ctx, stale); !errors.Is(err, ErrConflict) {
			t.Fatalf("Put with a stale version: got %v, want ErrConflict", err)
		}
		if r := mustGet(t, s, "a"); string(r.Value) != `2` {
			t.Fatalf("a refused Put changed the value to %s", r.Value)
		}
	})

	t.Run("put with a version on a missing record", func(t *testing.T) {
		s := newStore(t)
		mustCreate(t, s, "a", `1`)
		r := mustGet(t, s, "a")
		r.Key = "b"
		if _, err := s.Put(ctx, r); !errors.Is(err, ErrConflict) {
			t.Fatalf("Put with a version on a missing key: got %v, want ErrConflict", err)
		}
		if _, err := s.Get(ctx, "b"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a refused Put wrote the record: Get gave %v", err)
		}
	})

	t.Run("version changes on every write", func(t *testing.T) {
		s := newStore(t)
		seen := map[Version]bool{}
		v, err := s.Create(ctx, Record{Key: "a", Value: json.RawMessage(`0`)})
		if err != nil {
			t.Fatal(err)
		}
		seen[v] = true
		for i := 1; i <= 5; i++ {
			v, err = s.Put(ctx, Record{Key: "a", Value: json.RawMessage(`0`), Version: v})
			if err != nil {
				t.Fatal(err)
			}
			if seen[v] {
				t.Fatalf("write %d repeated version %q", i, v)
			}
			seen[v] = true
		}
		// A write to another key does not change this one's version.
		mustCreate(t, s, "b", `0`)
		if r := mustGet(t, s, "a"); r.Version != v {
			t.Fatalf("a write to b changed a's version from %q to %q", v, r.Version)
		}
	})

	t.Run("deleted and recreated gets a new version", func(t *testing.T) {
		s := newStore(t)
		v1 := mustCreate(t, s, "a", `1`)
		if err := s.Delete(ctx, "a"); err != nil {
			t.Fatal(err)
		}
		v2 := mustCreate(t, s, "a", `1`)
		if v1 == v2 {
			t.Fatalf("the recreated record repeated version %q", v1)
		}
		if _, err := s.Put(ctx, Record{Key: "a", Value: json.RawMessage(`2`), Version: v1}); !errors.Is(err, ErrConflict) {
			t.Fatalf("Put with the deleted record's version: got %v, want ErrConflict", err)
		}
	})

	t.Run("delete", func(t *testing.T) {
		s := newStore(t)
		mustCreate(t, s, "a", `1`)
		if err := s.Delete(ctx, "a"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(ctx, "a"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Get after Delete: got %v, want ErrNotFound", err)
		}
		if err := s.Delete(ctx, "a"); err != nil {
			t.Fatalf("Delete of an absent key: %v", err)
		}
	})

	t.Run("expiry", func(t *testing.T) {
		s := newStore(t)
		// The expiry is kept to the microsecond: the 7 nanoseconds are dropped.
		given := time.Date(2020, 1, 2, 3, 4, 5, 6007, time.FixedZone("x", 3600))
		past := time.Date(2020, 1, 2, 3, 4, 5, 6000, time.FixedZone("x", 3600))
		v, err := s.Create(ctx, Record{Key: "a", Value: json.RawMessage(`1`), Expires: given})
		if err != nil {
			t.Fatal(err)
		}
		// An expired record is still read, with its expiry.
		r := mustGet(t, s, "a")
		if !r.Expires.Equal(past) {
			t.Fatalf("Get gave expiry %v, want %v", r.Expires, past)
		}
		if r.Expires.Location() != time.UTC {
			t.Fatalf("Get gave expiry in %v, want UTC", r.Expires.Location())
		}
		// A Put keeps the expiry it is given.
		r.Value = json.RawMessage(`2`)
		if _, err := s.Put(ctx, r); err != nil {
			t.Fatalf("Put with the version of an expired record: %v", err)
		}
		if got := mustGet(t, s, "a"); !got.Expires.Equal(past) || got.Version == v {
			t.Fatalf("after Put: %+v, want expiry %v and a new version", got, past)
		}
		// A Put with no expiry clears it.
		if _, err := s.Put(ctx, Record{Key: "a", Value: json.RawMessage(`3`)}); err != nil {
			t.Fatal(err)
		}
		if got := mustGet(t, s, "a"); !got.Expires.IsZero() {
			t.Fatalf("Put with no expiry left %v", got.Expires)
		}
		// List returns the expiry too.
		mustPut(t, s, Record{Key: "b", Value: json.RawMessage(`1`), Expires: given})
		recs := mustList(t, s, "b")
		if len(recs) != 1 || !recs[0].Expires.Equal(past) {
			t.Fatalf("List gave %+v, want b with expiry %v", recs, past)
		}
	})

	t.Run("list order and prefixes", func(t *testing.T) {
		s := newStore(t)
		keys := []string{"a/10/x", "a/1/y", "b/1", "a/1/x", "a", "a/10", "a/2"}
		for _, k := range keys {
			mustCreate(t, s, k, `"`+k+`"`)
		}
		tests := []struct {
			prefix string
			want   []string
		}{
			{"", []string{"a", "a/1/x", "a/1/y", "a/10", "a/10/x", "a/2", "b/1"}},
			{"a/", []string{"a/1/x", "a/1/y", "a/10", "a/10/x", "a/2"}},
			{"a/1/", []string{"a/1/x", "a/1/y"}},
			{"a/10/", []string{"a/10/x"}},
			{"a/10", []string{"a/10", "a/10/x"}},
			{"a/1/x", []string{"a/1/x"}},
			{"c/", nil},
			{"a/1/x/", nil},
		}
		for _, tt := range tests {
			recs := mustList(t, s, tt.prefix)
			var got []string
			for _, r := range recs {
				got = append(got, r.Key)
				if string(r.Value) != `"`+r.Key+`"` || r.Version == "" {
					t.Errorf("List(%q) gave %+v for %s", tt.prefix, r, r.Key)
				}
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("List(%q) = %v, want %v", tt.prefix, got, tt.want)
			}
		}
	})

	t.Run("keys with escapes", func(t *testing.T) {
		s := newStore(t)
		// Keys hold percent-escaped segments, such as a chat user's ID.
		keys := []string{"links_by_chat/T1/U%40x/42", "a/%2F/b", "a/%25/c", "a/ b+c~/d"}
		for _, k := range keys {
			mustCreate(t, s, k, `1`)
			if r := mustGet(t, s, k); r.Key != k {
				t.Fatalf("Get(%q) gave the key %q", k, r.Key)
			}
		}
		var got []string
		for _, r := range mustList(t, s, "") {
			got = append(got, r.Key)
		}
		want := slices.Clone(keys)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("List gave %q, want %q", got, want)
		}
		if recs := mustList(t, s, "links_by_chat/T1/U%40x/"); len(recs) != 1 {
			t.Fatalf("List of an escaped prefix gave %d records, want 1", len(recs))
		}
		for _, k := range keys {
			if err := s.Delete(ctx, k); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Get(ctx, k); !errors.Is(err, ErrNotFound) {
				t.Fatalf("Get(%q) after Delete: %v", k, err)
			}
		}
	})

	t.Run("values are copied", func(t *testing.T) {
		s := newStore(t)
		in := json.RawMessage(`"abc"`)
		mustCreate(t, s, "a", string(in))
		mustPut(t, s, Record{Key: "b", Value: in})
		in[1] = 'X'
		r := mustGet(t, s, "b")
		if string(r.Value) != `"abc"` {
			t.Fatalf("changing the caller's slice changed the stored value to %s", r.Value)
		}
		r.Value[1] = 'Y'
		if got := mustGet(t, s, "b"); string(got.Value) != `"abc"` {
			t.Fatalf("changing a returned slice changed the stored value to %s", got.Value)
		}
	})

	t.Run("concurrent create has one winner", func(t *testing.T) {
		s := newStore(t)
		const n = 50
		var wg sync.WaitGroup
		errs := make([]error, n)
		for i := range n {
			wg.Go(func() {
				_, errs[i] = s.Create(ctx, Record{Key: "claim", Value: json.RawMessage(strconv.Itoa(i))})
			})
		}
		wg.Wait()
		wins := 0
		for _, err := range errs {
			switch {
			case err == nil:
				wins++
			case errors.Is(err, ErrExists):
			default:
				t.Fatalf("Create: %v", err)
			}
		}
		if wins != 1 {
			t.Fatalf("%d Creates succeeded, want 1", wins)
		}
	})

	t.Run("concurrent versioned updates lose nothing", func(t *testing.T) {
		s := newStore(t)
		mustCreate(t, s, "counter", `0`)
		const n = 50
		var wg sync.WaitGroup
		errs := make([]error, n)
		for i := range n {
			wg.Go(func() { errs[i] = increment(ctx, s, "counter") })
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		if r := mustGet(t, s, "counter"); string(r.Value) != strconv.Itoa(n) {
			t.Fatalf("counter is %s, want %d", r.Value, n)
		}
	})
}

// increment adds one to the number stored at key, reading and writing it
// with its version until no other writer gets in between.
func increment(ctx context.Context, s Store, key string) error {
	for {
		r, err := s.Get(ctx, key)
		if err != nil {
			return err
		}
		n, err := strconv.Atoi(string(r.Value))
		if err != nil {
			return err
		}
		r.Value = json.RawMessage(strconv.Itoa(n + 1))
		_, err = s.Put(ctx, r)
		if errors.Is(err, ErrConflict) {
			continue
		}
		return err
	}
}

func TestMemory(t *testing.T) {
	testStore(t, func(*testing.T) Store { return NewMemory() })
}

func TestBolt(t *testing.T) {
	testStore(t, func(t *testing.T) Store {
		s, err := openBolt(filepath.Join(t.TempDir(), "test.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestBoltSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := openBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	v := mustCreate(t, s, "a", `{"kept":true}`)
	mustPut(t, s, Record{Key: "b", Value: json.RawMessage(`1`), Expires: exp})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = openBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	r := mustGet(t, s, "a")
	if string(r.Value) != `{"kept":true}` || r.Version != v {
		t.Fatalf("after reopening: %+v, want the value at version %q", r, v)
	}
	if r := mustGet(t, s, "b"); !r.Expires.Equal(exp) {
		t.Fatalf("after reopening: expiry %v, want %v", r.Expires, exp)
	}
	// Versions keep counting after a reopen, so none is repeated.
	if err := s.Delete(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if v2 := mustCreate(t, s, "a", `1`); v2 == v {
		t.Fatalf("the recreated record repeated version %q after a reopen", v)
	}
}

func TestBoltSecondOpenFailsFast(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := openBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	start := time.Now()
	s2, err := openBolt(path)
	if err == nil {
		_ = s2.Close()
		t.Fatal("a second open of the same file succeeded")
	}
	if !strings.Contains(err.Error(), "another PullCue process has this file open") {
		t.Fatalf("second open: got %q, want it to say another process has the file", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the second open took %v", d)
	}
}

func TestOpen(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	s, err := Open(context.Background(), "", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.(*Bolt); !ok {
		t.Fatalf("Open(\"\") gave %T, want *Bolt", s)
	}
	_ = s.Close()
	s, err = Open(context.Background(), "file:"+DefaultFile, Options{})
	if err != nil {
		t.Fatalf("Open of the default file by URL: %v", err)
	}
	_ = s.Close()

	s, err = Open(context.Background(), "file:sub.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.(*Bolt); !ok {
		t.Fatalf("Open(file:) gave %T, want *Bolt", s)
	}
	_ = s.Close()
	s, err = Open(context.Background(), "file:"+filepath.Join(dir, "sub.db"), Options{})
	if err != nil {
		t.Fatalf("Open of an absolute path: %v", err)
	}
	_ = s.Close()

	s, err = Open(context.Background(), "mem:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.(*Memory); !ok {
		t.Fatalf("Open(mem:) gave %T, want *Memory", s)
	}

	for _, url := range []string{"file:", "mysql://x", "postgres://x", "mem:x"} {
		if s, err := Open(context.Background(), url, Options{}); err == nil {
			_ = s.Close()
			t.Errorf("Open(%q) succeeded", url)
		}
	}
}

// TestSweep runs the sweep over the map, which is an Expirer, and over the
// file, which is listed.
func TestSweep(t *testing.T) {
	stores := map[string]func(t *testing.T) Store{
		"memory": func(*testing.T) Store { return NewMemory() },
		"bolt": func(t *testing.T) Store {
			b, err := openBolt(filepath.Join(t.TempDir(), "sweep.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = b.Close() })
			return b
		},
	}
	for name, newStore := range stores {
		t.Run(name, func(t *testing.T) { testSweep(t, newStore(t)) })
	}
}

// testSweep checks that Sweep deletes exactly the expired records under the
// prefixes it is given.
func testSweep(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, r := range []Record{
		{Key: "prs/1", Expires: now.Add(-time.Hour)},
		{Key: "prs/2", Expires: now.Add(time.Hour)},
		{Key: "prs/3"},
		{Key: "prs/4", Expires: now},
		{Key: "states/1", Expires: now.Add(-time.Minute)},
		{Key: "links/1", Expires: now.Add(-time.Hour)},
	} {
		r.Value = json.RawMessage(`{}`)
		mustPut(t, s, r)
	}

	var deleted []string
	err := Sweep(ctx, s, now, []string{"prs/", "states/"}, func(ctx context.Context, key string) error {
		deleted = append(deleted, key)
		return s.Delete(ctx, key)
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"prs/1", "states/1"}; !slices.Equal(deleted, want) {
		t.Errorf("Sweep deleted %v, want %v", deleted, want)
	}
	var got []string
	for _, r := range mustList(t, s, "") {
		got = append(got, r.Key)
	}
	want := []string{"links/1", "prs/2", "prs/3", "prs/4"}
	if !slices.Equal(got, want) {
		t.Fatalf("after Sweep: %v, want %v", got, want)
	}
}

func mustGet(t *testing.T, s Store, key string) Record {
	t.Helper()
	r, err := s.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("Get(%q): %v", key, err)
	}
	return r
}

func mustCreate(t *testing.T, s Store, key, value string) Version {
	t.Helper()
	v, err := s.Create(context.Background(), Record{Key: key, Value: json.RawMessage(value)})
	if err != nil {
		t.Fatalf("Create(%q): %v", key, err)
	}
	return v
}

func mustPut(t *testing.T, s Store, r Record) Version {
	t.Helper()
	v, err := s.Put(context.Background(), r)
	if err != nil {
		t.Fatalf("Put(%q): %v", r.Key, err)
	}
	return v
}

func mustList(t *testing.T, s Store, prefix string) []Record {
	t.Helper()
	recs, err := s.List(context.Background(), prefix)
	if err != nil {
		t.Fatalf("List(%q): %v", prefix, err)
	}
	return recs
}

func TestDescribe(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	// The working directory as the system names it, which may differ from
	// dir by a symbolic link.
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		url, name string
		kind      Kind
	}{
		{"", "the file " + filepath.Join(dir, "pullcue.db"), KindFile},
		{"file:data/pullcue.db", "the file " + filepath.Join(dir, "data", "pullcue.db"), KindFile},
		{"file:/srv/pullcue.db", "the file /srv/pullcue.db", KindFile},
		{"mem:", "memory", KindMemory},
		{"firestore://example", "the database (default) of the Google Cloud project example", KindFirestore},
		{"firestore://example/pullcue", "the database pullcue of the Google Cloud project example", KindFirestore},
		{"firestore://", "", KindUnknown},
		{"file:", "", KindUnknown},
		{"postgres://pullcue%40my-project.iam@10.20.0.5/pullcue?sslmode=verify-ca", "the database pullcue on the Postgres server 10.20.0.5, as pullcue@my-project.iam", KindPostgres},
		{"postgresql://pullcue@db.example.com:5433/apps", "the database apps on the Postgres server db.example.com:5433, as pullcue", KindPostgres},
		{"postgres://user:password@db.example.com/pullcue", "", KindUnknown},
		{"postgres://db.example.com/pullcue", "", KindUnknown},
		{"mysql://user:password@db.example.com/pullcue", "", KindUnknown},
	}
	for _, tt := range tests {
		if name, kind := Describe(tt.url); name != tt.name || kind != tt.kind {
			t.Errorf("Describe(%q) = %q, kind %d, want %q, kind %d", tt.url, name, kind, tt.name, tt.kind)
		}
	}
}

// A URL meant for another database can hold a password, which the error must
// not.
func TestOpenUnknownBackend(t *testing.T) {
	for _, url := range []string{"mysql://user:hunter2@db.example.com/pullcue", "host=db.example.com user=user password=hunter2", "user:hunter2@db.example.com/pullcue"} {
		_, err := Open(context.Background(), url, Options{})
		if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "the store URL names no known backend: it has to have one of the forms file:<path>,") {
			t.Errorf("Open(%q): %v", url, err)
		}
	}
}
