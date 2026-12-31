// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pullcue/pullcue/internal/postgrestest"
	"github.com/pullcue/pullcue/internal/store"
)

func TestCopyStoreUsage(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"--from", "file:a.db"},
		{"--to", "file:a.db"},
		{"--from", "", "--to", "file:a.db"},
		{"--from", "file:a.db", "--to", "file:a.db"},
		{"--from", "file:a.db", "--to", "file:b.db", "extra"},
		{"--frm", "file:a.db"},
	} {
		dir := t.TempDir()
		t.Chdir(dir)
		var out, errOut bytes.Buffer
		if code := copyStore(context.Background(), args, nil, &out, &errOut); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
		if !strings.Contains(errOut.String(), "usage: pullcue copy-store") {
			t.Errorf("%q: no usage in %q", args, errOut.String())
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("%q: a usage error created %d files", args, len(entries))
		}
	}
}

func TestCopyStoreFileToFile(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	src := filepath.Join(dir, "a.db")
	s, err := store.Open(ctx, "file:"+src, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"a", "b/c"} {
		if _, err := s.Create(ctx, store.Record{Key: k, Value: json.RawMessage(`1`)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	args := []string{"--from", "file:" + src, "--to", "file:" + filepath.Join(dir, "b.db"), "--config-dir", dir}
	for _, want := range []string{"copied 2 records; 0 were already there", "copied 0 records; 2 were already there"} {
		var out, errOut bytes.Buffer
		if code := copyStore(ctx, args, nil, &out, &errOut); code != 0 {
			t.Fatalf("exit %d: %s", code, errOut.String())
		}
		if got := strings.TrimSpace(out.String()); got != want {
			t.Errorf("printed %q, want %q", got, want)
		}
	}
}

// A message names a store in words, and never shows a password that somebody typed
// into an address.
func TestCopyStoreNames(t *testing.T) {
	dir := t.TempDir()
	good := "file:" + filepath.Join(dir, "a.db")
	const refused = "postgres://pullcue@127.0.0.1:1/pullcue?sslmode=disable"
	for _, tt := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"--from", good, "--to", refused}, 1, "opening the database pullcue on the Postgres server 127.0.0.1:1, as pullcue: "},
		{[]string{"--from", refused, "--to", good}, 1, "opening the database pullcue on the Postgres server 127.0.0.1:1, as pullcue: "},
		{[]string{"--from", good, "--to", "postgres://pullcue:hunter2@db.example.com/pullcue"}, 1, "opening the store that --to names: the store URL has a password in it"},
		{[]string{"--from", "postgres://pullcue:hunter2@db.example.com/pullcue", "--to", good}, 1, "opening the store that --from names: the store URL has a password in it"},
		{[]string{"--from", good, "--to", "postgres://pullcue@db.example.com/pullcue?password=hunter2"}, 1, "opening the store that --to names: the store URL has a password in it"},
		{[]string{"--from", good, "--to", "postgres://pullcue:hunt/er2@db.example.com/pullcue"}, 1, "opening the store that --to names: "},
		{[]string{"--from", good, "--to", "postgres:pullcue:hunter2@db.example.com/pullcue"}, 1, "opening the store that --to names: "},
		{[]string{"--from", good, "--to", "mysql://pullcue:hunter2@db.example.com/pullcue"}, 1, "opening the store that --to names: "},
		{[]string{"--from", good, "--to", "firestore://pullcue:hunter2@db.example.com/pullcue"}, 1, "opening the store that --to names: "},
		{[]string{"--from", good, "postgres://pullcue:hunter2@db.example.com/pullcue"}, 2, "there is an argument that belongs to no option"},
		{[]string{"--from", good, "--too=postgres://pullcue:hunter2@db.example.com/pullcue"}, 2, "an option is mistyped, or has no value"},
		{[]string{"--from", good, "--topostgres://pullcue:hunter2@db.example.com/pullcue"}, 2, "an option is mistyped, or has no value"},
		{[]string{"--from", good, "---to=postgres://pullcue:hunter2@db.example.com/pullcue"}, 2, "an option is mistyped, or has no value"},
		{[]string{"--from", "postgres://pullcue:hunter2@db.example.com/pullcue"}, 2, "are both required"},
	} {
		var out, errOut bytes.Buffer
		code := copyStore(context.Background(), append(tt.args, "--config-dir", dir), nil, &out, &errOut)
		text := out.String() + errOut.String()
		if code != tt.code || !strings.Contains(text, tt.want) {
			t.Errorf("%q: exit %d, want %d: %s", tt.args, code, tt.code, text)
		}
		for _, part := range []string{"hunt", "er2"} {
			if strings.Contains(text, part) {
				t.Errorf("%q: a part of the password is shown: %s", tt.args, text)
			}
		}
	}
}

// The credentials file is used for the copy even though PULLCUE_STORE_URL
// still names the file, as it does before a move to Firestore.
func TestCopyStoreCredentialsWithFileURL(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	env := []string{"PULLCUE_STORE_URL=file:pullcue.db", "PULLCUE_FIRESTORE_CREDENTIALS_FILE=key.json"}
	args := []string{"--from", "file:" + filepath.Join(dir, "a.db"), "--to", "file:" + filepath.Join(dir, "b.db"), "--config-dir", dir}
	var out, errOut bytes.Buffer
	if code := copyStore(ctx, args, env, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if got := strings.TrimSpace(out.String()); got != "copied 0 records; 0 were already there" {
		t.Errorf("printed %q", got)
	}
}

// The Postgres password is used for the copy even though PULLCUE_STORE_URL
// still names the file.
func TestCopyStoreToPostgres(t *testing.T) {
	db := postgrestest.New(t)
	dir := t.TempDir()
	env := []string{"PULLCUE_STORE_URL=file:pullcue.db", "PULLCUE_POSTGRES_PASSWORD=" + db.Password}
	args := []string{"--from", "file:" + filepath.Join(dir, "a.db"), "--to", db.URL(db.User, ""), "--config-dir", dir}
	var out, errOut bytes.Buffer
	if code := copyStore(context.Background(), args, env, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if got := strings.TrimSpace(out.String()); got != "copied 0 records; 0 were already there" {
		t.Errorf("printed %q", got)
	}
}

// The command signs in to Postgres with a Google token if the configuration says
// so, whatever the store URL names.
func TestCopyStorePostgresGoogleIAM(t *testing.T) {
	dir := t.TempDir()
	env := []string{"PULLCUE_STORE_URL=file:pullcue.db", "PULLCUE_POSTGRES_AUTH=google-iam", "PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE=missing.json"}
	const url = "postgres://pullcue@127.0.0.1:1/pullcue"
	for to, want := range map[string]string{
		url:                          "with PULLCUE_POSTGRES_AUTH=google-iam",
		url + "?sslmode=verify-full": filepath.Join(dir, "missing.json"),
	} {
		args := []string{"--from", "file:" + filepath.Join(dir, "a.db"), "--to", to, "--config-dir", dir}
		var out, errOut bytes.Buffer
		if code := copyStore(context.Background(), args, env, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), want) {
			t.Errorf("%s: exit %d: %s, want %q in it", to, code, errOut.String(), want)
		}
	}
}

// A store that a later version of PullCue has converted is copied neither from
// nor to, and nor is one from an earlier build.
func TestCopyStoreOfAnotherFormat(t *testing.T) {
	for _, tt := range []struct {
		db  string
		rec store.Record
		why string
	}{
		{"a.db", store.Record{Key: "format", Value: json.RawMessage(`{"format":3}`)}, "the data store is newer than this version of PullCue"},
		{"b.db", store.Record{Key: "format", Value: json.RawMessage(`{"format":3}`)}, "the data store is newer than this version of PullCue"},
		{"a.db", store.Record{Key: "prs/7/100/5", Value: json.RawMessage(`{}`)}, "the data store is from a build of PullCue before the first release"},
		{"b.db", store.Record{Key: "prs/7/100/5", Value: json.RawMessage(`{}`)}, "the data store is from a build of PullCue before the first release"},
	} {
		dir := t.TempDir()
		ctx := context.Background()
		s, err := store.Open(ctx, "file:"+filepath.Join(dir, tt.db), store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Create(ctx, tt.rec); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		args := []string{"--from", "file:" + filepath.Join(dir, "a.db"), "--to", "file:" + filepath.Join(dir, "b.db"), "--config-dir", dir}
		var out, errOut bytes.Buffer
		if code := copyStore(ctx, args, nil, &out, &errOut); code != 1 || out.Len() > 0 ||
			!strings.Contains(errOut.String(), tt.db+": "+tt.why) {
			t.Errorf("%s with %s: exit %d, printed %q and %q", tt.db, tt.rec.Key, code, out.String(), errOut.String())
		}
	}
}
