// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

var changedAt = time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)

func samplePerson(id GitHubUserID) Person {
	return Person{
		ID:    id,
		Login: "alice",
		Deliveries: map[DeliveryName]PersonDelivery{
			"slack": {ConnectedAt: linked, Defaults: Boxes{"reviews_complete": true, "checks_failed": false}},
			"phone": {ConnectedAt: linked.Add(time.Hour), Defaults: Boxes{}},
		},
		ChangedAt: changedAt,
	}
}

func samplePersonRepo(id GitHubUserID, repo RepositoryID) PersonRepo {
	return PersonRepo{
		Person:         id,
		Repository:     repo,
		RepositoryName: "acme/api",
		State:          RepoOn,
		Silenced:       []DeliveryName{"phone"},
		Boxes:          map[DeliveryName]Boxes{"slack": {"checks_failed": true, "workflow_failed": false}},
		Filters: RepoFilters{
			RequireLabels:      []string{"backend"},
			ExcludeLabels:      []string{"wontfix"},
			RequiredChecksOnly: true,
			IgnoreChecks:       []string{"test (*)", "ci/circleci: build"},
			IgnoreWorkflows:    []string{"deploy, staging"},
		},
		Offer:     "D1/1700000000.000100",
		ChangedAt: changedAt,
	}
}

func mustCreatePersonRepo(t *testing.T, db *DB, r PersonRepo) PersonRepo {
	t.Helper()
	created, err := db.CreatePersonRepo(testCtx, r)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func mustRepoPeople(t *testing.T, db *DB, repo RepositoryID) []GitHubUserID {
	t.Helper()
	ids, err := db.RepoPeople(testCtx, repo)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestPersonRoundTrip(t *testing.T) {
	db, s := newDB(t)
	if _, found, err := db.Person(testCtx, 42); err != nil || found {
		t.Fatalf("Person with none stored = found %v, %v", found, err)
	}
	want := samplePerson(42)
	created, err := db.CreatePerson(testCtx, want)
	if err != nil {
		t.Fatal(err)
	}
	if created.Version == "" {
		t.Fatal("created with no version")
	}
	want.Version = created.Version
	if !reflect.DeepEqual(created, want) {
		t.Errorf("created =\n%+v\nwant\n%+v", created, want)
	}
	got, found, err := db.Person(testCtx, 42)
	if err != nil || !found {
		t.Fatalf("Person = found %v, %v", found, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read =\n%+v\nwant\n%+v", got, want)
	}
	if got := keys(t, s, ""); !slices.Equal(got, []string{"people/42"}) {
		t.Errorf("keys = %v", got)
	}

	// Empty maps come back empty, not nil, so that they can be written to.
	bare, err := db.CreatePerson(testCtx, Person{ID: 43, Deliveries: map[DeliveryName]PersonDelivery{"slack": {}}})
	if err != nil {
		t.Fatal(err)
	}
	got, _, _ = db.Person(testCtx, 43)
	for _, p := range []Person{bare, got} {
		if p.Deliveries == nil || p.Deliveries["slack"].Defaults == nil {
			t.Errorf("bare person is %+v", p)
		}
	}
}

func TestPersonVersions(t *testing.T) {
	db, _ := newDB(t)
	first, err := db.CreatePerson(testCtx, samplePerson(42))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreatePerson(testCtx, samplePerson(42)); !errors.Is(err, ErrConflict) {
		t.Errorf("second Create = %v, want ErrConflict", err)
	}
	changed := first
	changed.Login = "alice-renamed"
	saved, err := db.PutPerson(testCtx, changed)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Version == "" || saved.Version == first.Version {
		t.Errorf("version after Put = %q, was %q", saved.Version, first.Version)
	}
	if _, err := db.PutPerson(testCtx, first); !errors.Is(err, ErrConflict) {
		t.Errorf("stale Put = %v, want ErrConflict", err)
	}
	if got, _, _ := db.Person(testCtx, 42); got.Login != "alice-renamed" || got.Version != saved.Version {
		t.Errorf("read after the stale Put = %+v", got)
	}
	if err := db.DeletePerson(testCtx, 42); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutPerson(testCtx, saved); !errors.Is(err, ErrConflict) {
		t.Errorf("Put after Delete = %v, want ErrConflict", err)
	}
	if _, err := db.PutPerson(testCtx, samplePerson(43)); err == nil || errors.Is(err, ErrConflict) {
		t.Errorf("Put with no version = %v", err)
	}
}

func TestPersonRefused(t *testing.T) {
	db, s := newDB(t)
	for name, p := range map[string]Person{
		"no ID":               {},
		"a nameless delivery": {ID: 42, Deliveries: map[DeliveryName]PersonDelivery{"": {}}},
	} {
		if _, err := db.CreatePerson(testCtx, p); err == nil || errors.Is(err, ErrConflict) {
			t.Errorf("%s: Create = %v", name, err)
		}
		p.Version = "1"
		if _, err := db.PutPerson(testCtx, p); err == nil || errors.Is(err, ErrConflict) {
			t.Errorf("%s: Put = %v", name, err)
		}
	}
	if got := keys(t, s, ""); len(got) != 0 {
		t.Errorf("keys = %v", got)
	}

	// A record whose key and ID disagree is refused.
	if _, err := s.Put(testCtx, store.Record{Key: "people/5", Value: json.RawMessage(`{"github_user_id":6}`)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Person(testCtx, 5); err == nil {
		t.Error("read a person whose key and ID disagree")
	}
}

func TestPersonRepoRoundTrip(t *testing.T) {
	db, s := newDB(t)
	if _, found, err := db.PersonRepo(testCtx, 42, 100); err != nil || found {
		t.Fatalf("PersonRepo with none stored = found %v, %v", found, err)
	}
	want := samplePersonRepo(42, 100)
	created := mustCreatePersonRepo(t, db, want)
	if created.Version == "" {
		t.Fatal("created with no version")
	}
	want.Version = created.Version
	if !reflect.DeepEqual(created, want) {
		t.Errorf("created =\n%+v\nwant\n%+v", created, want)
	}
	got, found, err := db.PersonRepo(testCtx, 42, 100)
	if err != nil || !found {
		t.Fatalf("PersonRepo = found %v, %v", found, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read =\n%+v\nwant\n%+v", got, want)
	}
	if got := keys(t, s, ""); !slices.Equal(got, []string{"people_repos/42/100", "repo_people/100/42"}) {
		t.Errorf("keys = %v", got)
	}

	// An offered record reads back with empty lists and maps, not nil, and
	// with no offer. A delivery with no box set is not stored.
	bare := mustCreatePersonRepo(t, db, PersonRepo{Person: 42, Repository: 200, State: RepoOffered, Boxes: map[DeliveryName]Boxes{"slack": {}}})
	got, _, _ = db.PersonRepo(testCtx, 42, 200)
	if !reflect.DeepEqual(bare, got) {
		t.Errorf("created =\n%+v\nread =\n%+v", bare, got)
	}
	if got.Silenced == nil || got.Boxes == nil || len(got.Boxes) != 0 || got.Filters.RequireLabels == nil || got.Filters.IgnoreWorkflows == nil {
		t.Errorf("bare record read as %+v", got)
	}
	r, err := s.Get(testCtx, "people_repos/42/200")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(r.Value, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["offer_message_ref"]; ok || doc["state"] != "offered" || doc["repository_id"] != float64(200) {
		t.Errorf("stored %s", r.Value)
	}
}

func TestPersonRepoVersions(t *testing.T) {
	db, _ := newDB(t)
	first := mustCreatePersonRepo(t, db, samplePersonRepo(42, 100))
	if _, err := db.CreatePersonRepo(testCtx, samplePersonRepo(42, 100)); !errors.Is(err, ErrConflict) {
		t.Errorf("second Create = %v, want ErrConflict", err)
	}
	// Another person, or another repository, is another record.
	mustCreatePersonRepo(t, db, samplePersonRepo(43, 100))
	mustCreatePersonRepo(t, db, samplePersonRepo(42, 101))

	changed := first
	changed.State = RepoIgnored
	saved, err := db.PutPersonRepo(testCtx, changed)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Version == "" || saved.Version == first.Version {
		t.Errorf("version after Put = %q, was %q", saved.Version, first.Version)
	}
	if _, err := db.PutPersonRepo(testCtx, first); !errors.Is(err, ErrConflict) {
		t.Errorf("stale Put = %v, want ErrConflict", err)
	}
	if got, _, _ := db.PersonRepo(testCtx, 42, 100); got.State != RepoIgnored || got.Version != saved.Version {
		t.Errorf("read after the stale Put = %+v", got)
	}
	if err := db.DeletePersonRepo(testCtx, 42, 100); err != nil {
		t.Fatal(err)
	}
	if err := db.DeletePersonRepo(testCtx, 42, 100); err != nil {
		t.Errorf("deleting again = %v", err)
	}
	if _, err := db.PutPersonRepo(testCtx, saved); !errors.Is(err, ErrConflict) {
		t.Errorf("Put after Delete = %v, want ErrConflict", err)
	}
	if _, err := db.PutPersonRepo(testCtx, samplePersonRepo(42, 300)); err == nil || errors.Is(err, ErrConflict) {
		t.Errorf("Put with no version = %v", err)
	}
}

func TestPersonRepoRefused(t *testing.T) {
	db, s := newDB(t)
	for name, f := range map[string]func(*PersonRepo){
		"no person":     func(r *PersonRepo) { r.Person = 0 },
		"no repository": func(r *PersonRepo) { r.Repository = 0 },
		"no state":      func(r *PersonRepo) { r.State = "" },
		"unknown state": func(r *PersonRepo) { r.State = "maybe" },
	} {
		r := samplePersonRepo(42, 100)
		f(&r)
		if _, err := db.CreatePersonRepo(testCtx, r); err == nil || errors.Is(err, ErrConflict) {
			t.Errorf("%s: Create = %v", name, err)
		}
		r.Version = "1"
		if _, err := db.PutPersonRepo(testCtx, r); err == nil || errors.Is(err, ErrConflict) {
			t.Errorf("%s: Put = %v", name, err)
		}
	}
	if got := keys(t, s, ""); len(got) != 0 {
		t.Errorf("keys = %v", got)
	}

	// A record whose key and repository disagree is refused.
	if _, err := s.Put(testCtx, store.Record{Key: "people_repos/42/5", Value: json.RawMessage(`{"repository_id":6,"state":"on"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.PersonRepo(testCtx, 42, 5); err == nil {
		t.Error("read a record whose key and repository disagree")
	}
	if _, err := db.PersonRepos(testCtx, 42); err == nil {
		t.Error("listed a record whose key and repository disagree")
	}
}

func TestPersonRepos(t *testing.T) {
	db, _ := newDB(t)
	ignored := samplePersonRepo(4, 1000)
	ignored.State = RepoIgnored
	for _, r := range []PersonRepo{samplePersonRepo(4, 9), samplePersonRepo(4, 10), ignored, samplePersonRepo(42, 9)} {
		mustCreatePersonRepo(t, db, r)
	}
	got, err := db.PersonRepos(testCtx, 4)
	if err != nil {
		t.Fatal(err)
	}
	// In order of ID, though 10 sorts before 9 as text, and not reaching
	// the person whose ID starts with the same digit.
	var repos []RepositoryID
	for _, r := range got {
		repos = append(repos, r.Repository)
		if r.Person != 4 || r.Version == "" {
			t.Errorf("listed %+v", r)
		}
	}
	if want := []RepositoryID{9, 10, 1000}; !slices.Equal(repos, want) {
		t.Errorf("repositories = %v, want %v", repos, want)
	}
	// A listed record can be written back with its version.
	if _, err := db.PutPersonRepo(testCtx, got[0]); err != nil {
		t.Errorf("Put of a listed record = %v", err)
	}
	if got, err := db.PersonRepos(testCtx, 5); err != nil || len(got) != 0 {
		t.Errorf("a person with none has %v, %v", got, err)
	}
}

func TestRepoPeopleFollowsTheState(t *testing.T) {
	db, _ := newDB(t)
	r := samplePersonRepo(42, 10)
	r.State = RepoOffered
	r = mustCreatePersonRepo(t, db, r)
	mustCreatePersonRepo(t, db, samplePersonRepo(9, 10))
	mustCreatePersonRepo(t, db, samplePersonRepo(42, 100))

	set := func(state RepoState) {
		t.Helper()
		r.State = state
		var err error
		if r, err = db.PutPersonRepo(testCtx, r); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		state RepoState
		want  []GitHubUserID
	}{
		{RepoOffered, []GitHubUserID{9}},
		{RepoOn, []GitHubUserID{9, 42}},
		{RepoOn, []GitHubUserID{9, 42}},
		{RepoIgnored, []GitHubUserID{9}},
		{RepoIgnored, []GitHubUserID{9}},
		{RepoOn, []GitHubUserID{9, 42}},
	} {
		set(tt.state)
		if got := mustRepoPeople(t, db, 10); !slices.Equal(got, tt.want) {
			t.Errorf("people with the record %s = %v, want %v", tt.state, got, tt.want)
		}
	}
	if err := db.DeletePersonRepo(testCtx, 42, 10); err != nil {
		t.Fatal(err)
	}
	if got := mustRepoPeople(t, db, 10); !slices.Equal(got, []GitHubUserID{9}) {
		t.Errorf("people after the record was deleted = %v", got)
	}
	if got := mustRepoPeople(t, db, 1); len(got) != 0 {
		t.Errorf("people of a repository nobody has on = %v", got)
	}
}

// failingWrites fails the writes and deletes of one key, and notes every key
// written or deleted, in order.
type failingWrites struct {
	store.Store
	fail string
	log  []string
}

var errWrite = errors.New("the store is down")

func (f *failingWrites) note(op, key string) error {
	f.log = append(f.log, op+" "+key)
	if key == f.fail {
		return errWrite
	}
	return nil
}

func (f *failingWrites) Create(ctx context.Context, r store.Record) (store.Version, error) {
	if err := f.note("create", r.Key); err != nil {
		return "", err
	}
	return f.Store.Create(ctx, r)
}

func (f *failingWrites) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if err := f.note("put", r.Key); err != nil {
		return "", err
	}
	return f.Store.Put(ctx, r)
}

func (f *failingWrites) Delete(ctx context.Context, key string) error {
	if err := f.note("delete", key); err != nil {
		return err
	}
	return f.Store.Delete(ctx, key)
}

func TestPersonRepoPointerOrder(t *testing.T) {
	const rec, pointer = "people_repos/42/100", "repo_people/100/42"
	s := &failingWrites{Store: store.NewMemory()}
	db := New(s)
	took := func(want ...string) {
		t.Helper()
		if !slices.Equal(s.log, want) {
			t.Errorf("writes = %v, want %v", s.log, want)
		}
		s.log = nil
	}

	r := mustCreatePersonRepo(t, db, samplePersonRepo(42, 100))
	took("put "+pointer, "create "+rec, "put "+pointer)
	if _, err := db.PutPersonRepo(testCtx, r); err != nil {
		t.Fatal(err)
	}
	took("put "+pointer, "put "+rec, "put "+pointer)
	// A write that loses to another, of a repository that stays on, leaves the
	// pointer where it is.
	if _, err := db.PutPersonRepo(testCtx, r); !errors.Is(err, ErrConflict) {
		t.Errorf("stale Put = %v, want ErrConflict", err)
	}
	took("put "+pointer, "put "+rec)
	r, _, _ = db.PersonRepo(testCtx, 42, 100)
	r.State = RepoIgnored
	if _, err := db.PutPersonRepo(testCtx, r); err != nil {
		t.Fatal(err)
	}
	took("put "+rec, "delete "+pointer)

	// Turning the repository on fails before the record is written if the
	// pointer cannot be.
	r, _, _ = db.PersonRepo(testCtx, 42, 100)
	r.State = RepoOn
	s.fail = pointer
	if _, err := db.PutPersonRepo(testCtx, r); !errors.Is(err, errWrite) {
		t.Errorf("Put = %v", err)
	}
	if got, _, _ := db.PersonRepo(testCtx, 42, 100); got.State != RepoIgnored {
		t.Errorf("the record is %s with no pointer", got.State)
	}
	// If the record is the one that fails, its pointer is left behind, and
	// the record says that the repository is not on.
	s.fail = rec
	if _, err := db.PutPersonRepo(testCtx, r); !errors.Is(err, errWrite) {
		t.Errorf("Put = %v", err)
	}
	if got := mustRepoPeople(t, db, 100); !slices.Equal(got, []GitHubUserID{42}) {
		t.Errorf("people = %v", got)
	}
	if got, _, _ := db.PersonRepo(testCtx, 42, 100); got.State != RepoIgnored {
		t.Errorf("the record is %s", got.State)
	}
	s.fail = ""

	// If it is the pointer's delete that fails, the change was made, and the
	// record comes back beside the error.
	if r, err := db.PutPersonRepo(testCtx, r); err != nil || r.State != RepoOn {
		t.Fatalf("Put = %+v, %v", r, err)
	}
	r, _, _ = db.PersonRepo(testCtx, 42, 100)
	r.State = RepoIgnored
	s.fail = pointer
	saved, err := db.PutPersonRepo(testCtx, r)
	if !errors.Is(err, errWrite) || saved.State != RepoIgnored || saved.Version == r.Version {
		t.Errorf("Put = %+v, %v", saved, err)
	}
	if got, _, _ := db.PersonRepo(testCtx, 42, 100); !reflect.DeepEqual(got, saved) {
		t.Errorf("stored %+v, returned %+v", got, saved)
	}
	s.fail, s.log = "", nil

	if err := db.DeletePersonRepo(testCtx, 42, 100); err != nil {
		t.Fatal(err)
	}
	took("delete "+rec, "delete "+pointer)

	// A first record that is not on has no pointer to remove, so nothing can
	// fail once it is written.
	offered := samplePersonRepo(42, 100)
	offered.State = RepoOffered
	mustCreatePersonRepo(t, db, offered)
	took("create " + rec)
}

// before runs a function once, just before the first write or delete of a key.
type before struct {
	store.Store
	op, key string
	run     func()
}

func (b *before) at(op, key string) {
	if run := b.run; run != nil && op == b.op && key == b.key {
		b.run = nil
		run()
	}
}

func (b *before) Put(ctx context.Context, r store.Record) (store.Version, error) {
	b.at("put", r.Key)
	return b.Store.Put(ctx, r)
}

func (b *before) Delete(ctx context.Context, key string) error {
	b.at("delete", key)
	return b.Store.Delete(ctx, key)
}

// Two writers at once, such as two copies of PullCue, leave no repository on
// with no pointer.
func TestPersonRepoTwoWriters(t *testing.T) {
	const rec, pointer = "people_repos/42/100", "repo_people/100/42"
	start := func(t *testing.T, state RepoState) (*before, *DB, PersonRepo) {
		b := &before{Store: store.NewMemory()}
		db := New(b)
		r := samplePersonRepo(42, 100)
		r.State = state
		return b, db, mustCreatePersonRepo(t, db, r)
	}
	turnOn := func(t *testing.T, db *DB) {
		t.Helper()
		r, found, err := db.PersonRepo(testCtx, 42, 100)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			mustCreatePersonRepo(t, db, samplePersonRepo(42, 100))
			return
		}
		r.State = RepoOn
		if _, err := db.PutPersonRepo(testCtx, r); err != nil {
			t.Fatal(err)
		}
	}
	onWithPointer := func(t *testing.T, db *DB) {
		t.Helper()
		if r, _, _ := db.PersonRepo(testCtx, 42, 100); r.State != RepoOn {
			t.Errorf("the record is %q", r.State)
		}
		if got := mustRepoPeople(t, db, 100); !slices.Equal(got, []GitHubUserID{42}) {
			t.Errorf("people = %v", got)
		}
	}

	t.Run("turned on as a write that is not on deletes the pointer", func(t *testing.T) {
		b, db, r := start(t, RepoOffered)
		b.op, b.key, b.run = "delete", pointer, func() { turnOn(t, db) }
		if _, err := db.PutPersonRepo(testCtx, r); err != nil {
			t.Fatal(err)
		}
		onWithPointer(t, db)
	})
	t.Run("recorded again as it is deleted", func(t *testing.T) {
		b, db, _ := start(t, RepoOn)
		b.op, b.key, b.run = "delete", pointer, func() { turnOn(t, db) }
		if err := db.DeletePersonRepo(testCtx, 42, 100); err != nil {
			t.Fatal(err)
		}
		onWithPointer(t, db)
	})
	t.Run("the pointer deleted between its write and the record's", func(t *testing.T) {
		b, db, r := start(t, RepoIgnored)
		r.State = RepoOn
		b.op, b.key, b.run = "put", rec, func() {
			if err := b.Store.Delete(testCtx, pointer); err != nil {
				t.Error(err)
			}
		}
		if _, err := db.PutPersonRepo(testCtx, r); err != nil {
			t.Fatal(err)
		}
		onWithPointer(t, db)
	})
	t.Run("the person deleted as their repository is turned on", func(t *testing.T) {
		b, db, r := start(t, RepoIgnored)
		r.State = RepoOn
		b.op, b.key, b.run = "put", rec, func() {
			if err := db.DeletePerson(testCtx, 42); err != nil {
				t.Error(err)
			}
		}
		if _, err := db.PutPersonRepo(testCtx, r); !errors.Is(err, ErrConflict) {
			t.Errorf("Put = %v, want ErrConflict", err)
		}
		if got := keys(t, b, ""); len(got) != 0 {
			t.Errorf("keys = %v", got)
		}
	})
	t.Run("a repository turned on just before its record is deleted with the person", func(t *testing.T) {
		b, db, _ := start(t, RepoIgnored)
		b.op, b.key, b.run = "delete", rec, func() { turnOn(t, db) }
		if err := db.DeletePerson(testCtx, 42); err != nil {
			t.Fatal(err)
		}
		if got := keys(t, b, ""); len(got) != 0 {
			t.Errorf("keys = %v", got)
		}
	})
	t.Run("a repository recorded as the person is deleted", func(t *testing.T) {
		b, db, _ := start(t, RepoOn)
		b.op, b.key, b.run = "delete", rec, func() {
			mustCreatePersonRepo(t, db, samplePersonRepo(42, 101))
		}
		if err := db.DeletePerson(testCtx, 42); err != nil {
			t.Fatal(err)
		}
		if got := keys(t, b, ""); len(got) != 0 {
			t.Errorf("keys = %v", got)
		}
	})
}

func TestRepoPeoplePointerWithNoRecord(t *testing.T) {
	db, s := newDB(t)
	if _, err := s.Put(testCtx, store.Record{Key: "repo_people/100/42", Value: emptyValue}); err != nil {
		t.Fatal(err)
	}
	// The pointer alone names the person, and reading their record is what
	// says that they chose nothing.
	if got := mustRepoPeople(t, db, 100); !slices.Equal(got, []GitHubUserID{42}) {
		t.Errorf("people = %v", got)
	}
	if _, found, err := db.PersonRepo(testCtx, 42, 100); found || err != nil {
		t.Errorf("PersonRepo = found %v, %v", found, err)
	}

	if _, err := s.Put(testCtx, store.Record{Key: "repo_people/100/alice", Value: emptyValue}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RepoPeople(testCtx, 100); err == nil {
		t.Error("a pointer that names no GitHub user was read")
	}
}

func TestAccountsWithSettings(t *testing.T) {
	db, s := newDB(t)
	is := func(want ...Account) {
		t.Helper()
		if got, err := db.AccountsWithSettings(testCtx); err != nil || !slices.Equal(got, want) {
			t.Errorf("AccountsWithSettings = %+v, %v; want %+v", got, err, want)
		}
	}
	is()
	// A link alone is not a setting.
	if _, _, err := db.PutLink(testCtx, link(5, "linked", alice)); err != nil {
		t.Fatal(err)
	}
	is()
	// Account 100 has a person alone, 42 has a person and two repositories, and 9
	// has repositories alone.
	for id, login := range map[GitHubUserID]string{100: "bob", 42: "alice"} {
		p := samplePerson(id)
		p.Login = login
		if _, err := db.CreatePerson(testCtx, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, repo := range []RepositoryID{1, 2} {
		mustCreatePersonRepo(t, db, samplePersonRepo(42, repo))
		mustCreatePersonRepo(t, db, samplePersonRepo(9, repo))
	}
	is(Account{ID: 9}, Account{ID: 42, Login: "alice"}, Account{ID: 100, Login: "bob"})
	for _, id := range []GitHubUserID{9, 42} {
		if err := db.DeletePerson(testCtx, id); err != nil {
			t.Fatal(err)
		}
	}
	is(Account{ID: 100, Login: "bob"})

	for key, value := range map[string]string{
		"people/7":         `{"github_user_id":8}`,
		"people/8":         `"damaged"`,
		"people_repos/x/1": `{}`,
	} {
		if _, err := s.Put(testCtx, store.Record{Key: key, Value: []byte(value)}); err != nil {
			t.Fatal(err)
		}
		if got, err := db.AccountsWithSettings(testCtx); !isDamaged(err, key) {
			t.Errorf("AccountsWithSettings with %s holding %s = %+v, %v; want a damaged record", key, value, got, err)
		}
		if err := s.Delete(testCtx, key); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeletePerson(t *testing.T) {
	s := &failingWrites{Store: store.NewMemory()}
	db := New(s)
	for _, id := range []GitHubUserID{4, 42} {
		if _, err := db.CreatePerson(testCtx, samplePerson(id)); err != nil {
			t.Fatal(err)
		}
		mustCreatePersonRepo(t, db, samplePersonRepo(id, 100))
		ignored := samplePersonRepo(id, 101)
		ignored.State = RepoIgnored
		mustCreatePersonRepo(t, db, ignored)
	}
	s.log = nil

	// Failing part way leaves the person, and calling it again finishes.
	s.fail = "people_repos/4/101"
	if err := db.DeletePerson(testCtx, 4); !errors.Is(err, errWrite) {
		t.Errorf("DeletePerson = %v", err)
	}
	if _, found, _ := db.Person(testCtx, 4); !found {
		t.Error("the person went before their repositories")
	}
	s.fail, s.log = "", nil
	if err := db.DeletePerson(testCtx, 4); err != nil {
		t.Fatal(err)
	}
	if want := []string{"delete repo_people/101/4", "delete people_repos/4/101", "delete repo_people/101/4", "delete people/4"}; !slices.Equal(s.log, want) {
		t.Errorf("writes = %v, want %v", s.log, want)
	}
	if got, want := keys(t, s, ""), []string{"people/42", "people_repos/42/100", "people_repos/42/101", "repo_people/100/42"}; !slices.Equal(got, want) {
		t.Errorf("keys = %v, want %v", got, want)
	}
	if err := db.DeletePerson(testCtx, 4); err != nil {
		t.Errorf("deleting again = %v", err)
	}
}
