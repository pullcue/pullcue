// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

// setupEnd is when a setup progress written at linked expires.
var setupEnd = linked.Add(30 * 24 * time.Hour)

// fullSetupProgress has a value in every field.
func fullSetupProgress() SetupProgress {
	three := 3
	return SetupProgress{
		GitHubApp: &SetupGitHubApp{ID: 12, Name: "PullCue example-org", Slug: "pullcue-example-org", Owner: "example-org",
			CreatedAt: linked, SavedAt: linked.Add(time.Minute),
			Installs:  []SetupInstall{{Login: "example-org", Repositories: &three, Suspended: true}, {Login: "other-org"}},
			CheckedAt: linked.Add(2 * time.Minute), Deleted: true},
		UncheckedInstallAt: linked.Add(3 * time.Minute),
		SlackApp: &SetupSlackApp{ID: "A1", Workspace: "example", CreatedAt: linked, InstalledAt: linked.Add(time.Minute),
			SavedAt: linked.Add(2 * time.Minute), TokenCheck: SetupTokensPassed,
			Connection: &SetupConnection{Name: "Example", Organization: true, Bot: "PullCue"}},
		SlackCheck: &SetupSlackCheck{PassedAt: linked, Connection: SetupConnection{Name: "Example", Organization: true, Bot: "PullCue"},
			AppID: "A2", SavedAt: linked.Add(time.Minute)},
	}
}

func TestSetupProgress(t *testing.T) {
	db, m := newDB(t)
	if p, found, err := db.SetupProgress(testCtx, linked); found || err != nil {
		t.Fatalf("on an empty store: %+v, %v, %v", p, found, err)
	}
	for _, want := range []SetupProgress{{}, fullSetupProgress()} {
		if err := db.PutSetupProgress(testCtx, want, linked); err != nil {
			t.Fatal(err)
		}
		got, found, err := db.SetupProgress(testCtx, linked)
		if err != nil || !found || !reflect.DeepEqual(got, want) {
			t.Errorf("SetupProgress = %+v, %v, %v; want %+v", got, found, err, want)
		}
	}
	if got := keys(t, m, ""); !slices.Equal(got, []string{"setup/progress"}) {
		t.Errorf("the records are %v", got)
	}
}

// The setup progress lasts 30 days after it was last written. After that it
// is none, whether or not the sweep has deleted it.
func TestSetupProgressExpires(t *testing.T) {
	db, m := newDB(t)
	written := linked.Add(-10 * 24 * time.Hour)
	for _, at := range []time.Time{written, linked} {
		if err := db.PutSetupProgress(testCtx, fullSetupProgress(), at); err != nil {
			t.Fatal(err)
		}
		r, err := m.Get(testCtx, "setup/progress")
		if want := at.Add(30 * 24 * time.Hour); err != nil || !r.Expires.Equal(want) {
			t.Errorf("written at %v, expires %v (%v), want %v", at, r.Expires, err, want)
		}
	}
	if _, found, err := db.SetupProgress(testCtx, setupEnd); !found || err != nil {
		t.Errorf("at its expiry: %v, %v", found, err)
	}
	if p, found, err := db.SetupProgress(testCtx, setupEnd.Add(time.Second)); found || err != nil || !reflect.DeepEqual(p, SetupProgress{}) {
		t.Errorf("past its expiry: %+v, %v, %v", p, found, err)
	}
	if err := db.Sweep(testCtx, setupEnd); err != nil || len(keys(t, m, "setup/")) != 1 {
		t.Errorf("the sweep at its expiry left %v (%v)", keys(t, m, "setup/"), err)
	}
	if err := db.Sweep(testCtx, setupEnd.Add(time.Second)); err != nil || len(keys(t, m, "setup/")) != 0 {
		t.Errorf("the sweep past its expiry left %v (%v)", keys(t, m, "setup/"), err)
	}
}

func TestSetupProgressUnreadable(t *testing.T) {
	db, m := newDB(t)
	if _, err := m.Put(testCtx, store.Record{Key: "setup/progress", Value: json.RawMessage(`{"github_app":"x"}`), Expires: setupEnd}); err != nil {
		t.Fatal(err)
	}
	if p, found, err := db.SetupProgress(testCtx, linked); found || !errors.Is(err, ErrSetupProgressUnreadable) || !reflect.DeepEqual(p, SetupProgress{}) {
		t.Errorf("SetupProgress = %+v, %v, %v", p, found, err)
	}
}

// The setup progress never holds a secret. Every field it stores is listed
// here with its type, so that a new one is added only after asking what it
// can hold. A string may hold an ID or a name, and nothing that a person
// typed, that came with an error, or that lets anyone in. A field that could
// hold anything, such as a map or raw JSON, is refused.
func TestSetupProgressFields(t *testing.T) {
	want := []string{
		"github_app.id int64",
		"github_app.name string",
		"github_app.slug string",
		"github_app.owner string",
		"github_app.created_at time.Time",
		"github_app.saved_at time.Time",
		"github_app.installs.login string",
		"github_app.installs.repositories int",
		"github_app.installs.suspended bool",
		"github_app.checked_at time.Time",
		"github_app.deleted bool",
		"earlier_github_apps.id int64",
		"earlier_github_apps.name string",
		"earlier_github_apps.slug string",
		"earlier_github_apps.owner string",
		"earlier_github_apps.created_at time.Time",
		"earlier_github_apps.deleted bool",
		"unchecked_install_at time.Time",
		"slack_app.id string",
		"slack_app.workspace string",
		"slack_app.created_at time.Time",
		"slack_app.installed_at time.Time",
		"slack_app.saved_at time.Time",
		"slack_app.token_check records.SetupTokenCheck",
		"slack_app.connection.name string",
		"slack_app.connection.organization bool",
		"slack_app.connection.bot string",
		"slack_check.passed_at time.Time",
		"slack_check.connection.name string",
		"slack_check.connection.organization bool",
		"slack_check.connection.bot string",
		"slack_check.app_id string",
		"slack_check.saved_at time.Time",
	}
	if got := storedFields(t, "", reflect.TypeFor[SetupProgress]()); !slices.Equal(got, want) {
		t.Errorf("the setup progress stores\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// storedFields lists the fields of a document of type typ by their JSON
// names, each with its type.
func storedFields(t *testing.T, path string, typ reflect.Type) []string {
	t.Helper()
	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice:
		return storedFields(t, path, typ.Elem())
	case reflect.Struct:
		if typ == reflect.TypeFor[time.Time]() {
			break
		}
		var all []string
		for f := range typ.Fields() {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "" || f.Anonymous {
				t.Errorf("%s of %s has no JSON name", f.Name, typ)
			}
			all = append(all, storedFields(t, strings.TrimPrefix(path+"."+name, "."), f.Type)...)
		}
		return all
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int64:
	default:
		t.Errorf("%s is a %s, which can hold anything", path, typ)
	}
	return []string{fmt.Sprintf("%s %s", path, typ)}
}
