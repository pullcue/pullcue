// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package settings

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

var (
	ctx   = context.Background()
	now   = time.Date(2026, 12, 19, 9, 30, 0, 0, time.UTC)
	later = now.Add(time.Hour)
	alice = Account{ID: 42, Login: "alice"}
)

// firstBoxes leave one kind off, so that a test can tell them from a list that
// settings had of its own.
var firstBoxes = boxes(true, true, false, true)

// connections says which deliveries are connected, and can fail.
type connections struct {
	on    map[records.DeliveryName]bool
	err   error
	asked int
}

func (c *connections) deliveries() Deliveries {
	ds := Deliveries{First: firstBoxes}
	for _, n := range []records.DeliveryName{desk, pocket} {
		ds.All = append(ds.All, Delivery{Name: n, Connected: func(context.Context, records.GitHubUserID) (bool, error) {
			c.asked++
			return c.on[n], c.err
		}})
	}
	return ds
}

func mustRepo(t *testing.T, db *records.DB, r records.PersonRepo) records.PersonRepo {
	t.Helper()
	r, err := db.CreatePersonRepo(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestEnsureFirstDelivery(t *testing.T) {
	db := records.New(store.NewMemory())
	c := &connections{on: map[records.DeliveryName]bool{}}
	ds := c.deliveries()

	// With nothing connected, nothing is stored.
	p, err := ds.Person(ctx, db, alice, now)
	if err != nil || p.ID != 42 || p.Login != "alice" || len(p.Deliveries) != 0 {
		t.Fatalf("Person = %+v, %v", p, err)
	}
	if _, found, _ := db.Person(ctx, 42); found {
		t.Error("a person with nothing connected was stored")
	}

	c.on[desk] = true
	p, err = ds.Person(ctx, db, alice, now)
	if err != nil {
		t.Fatal(err)
	}
	want := map[records.DeliveryName]records.PersonDelivery{desk: {ConnectedAt: now, Defaults: firstBoxes}}
	if !reflect.DeepEqual(p.Deliveries, want) || p.Login != "alice" || !p.ChangedAt.Equal(now) {
		t.Errorf("Person = %+v", p)
	}
	if rec, _, _ := db.Person(ctx, 42); !reflect.DeepEqual(rec, p) {
		t.Errorf("stored %+v, returned %+v", rec, p)
	}

	// Reading it again writes nothing, and a disconnected delivery keeps its
	// boxes.
	for _, on := range []bool{true, false} {
		c.on[desk] = on
		again, err := ds.Person(ctx, db, alice, later)
		if err != nil || !reflect.DeepEqual(again, p) {
			t.Errorf("with the delivery connected %v: Person = %+v, %v", on, again, err)
		}
	}
}

func TestEnsureLaterDelivery(t *testing.T) {
	db := records.New(store.NewMemory())
	c := &connections{on: map[records.DeliveryName]bool{desk: true}}
	ds := c.deliveries()
	p, err := ds.Person(ctx, db, alice, now)
	if err != nil {
		t.Fatal(err)
	}
	p.Deliveries[desk].Defaults[ReviewsComplete] = false
	if _, err := db.PutPerson(ctx, p); err != nil {
		t.Fatal(err)
	}
	set := records.Boxes{ChecksFailed: true, WorkflowFailed: false}
	mustRepo(t, db, records.PersonRepo{Person: 42, Repository: 100, State: records.RepoOn, Silenced: []records.DeliveryName{desk},
		Boxes: map[records.DeliveryName]records.Boxes{desk: set}})
	plain := mustRepo(t, db, records.PersonRepo{Person: 42, Repository: 101, State: records.RepoOn})
	mustRepo(t, db, records.PersonRepo{Person: 42, Repository: 102, State: records.RepoIgnored,
		Boxes: map[records.DeliveryName]records.Boxes{desk: set}})

	c.on[pocket] = true
	p, err = ds.Person(ctx, db, Account{ID: 42, Login: "alice-renamed"}, later)
	if err != nil {
		t.Fatal(err)
	}
	if p.Login != "alice-renamed" || !p.ChangedAt.Equal(later) {
		t.Errorf("Person = %+v", p)
	}
	// The boxes of the first delivery as they are now, not those it started
	// with.
	if d := p.Deliveries[pocket]; !maps.Equal(d.Defaults, boxes(false, true, false, true)) || !d.ConnectedAt.Equal(later) {
		t.Errorf("the second delivery is %+v", d)
	}
	for _, id := range []records.RepositoryID{100, 102} {
		r, _, _ := db.PersonRepo(ctx, 42, id)
		if !maps.Equal(r.Boxes[pocket], set) || !maps.Equal(r.Boxes[desk], set) || slices.Contains(r.Silenced, pocket) || !r.ChangedAt.Equal(later) {
			t.Errorf("repository %d is %+v", id, r)
		}
	}
	if r, _, _ := db.PersonRepo(ctx, 42, 100); !slices.Equal(r.Silenced, []records.DeliveryName{desk}) {
		t.Errorf("the silence of the first delivery is %v", r.Silenced)
	}
	if r, _, _ := db.PersonRepo(ctx, 42, 101); !reflect.DeepEqual(r, plain) {
		t.Errorf("a repository with no box set was written: %+v", r)
	}

	// From then on they are separate.
	p.Deliveries[desk].Defaults[ChangesRequested] = false
	if _, err := db.PutPerson(ctx, p); err != nil {
		t.Fatal(err)
	}
	p, err = ds.Person(ctx, db, alice, later)
	if err != nil || !p.Deliveries[pocket].Defaults[ChangesRequested] || p.Deliveries[desk].Defaults[ChangesRequested] {
		t.Errorf("Person = %+v, %v", p, err)
	}
}

func TestEnsureBothAtOnce(t *testing.T) {
	db := records.New(store.NewMemory())
	c := &connections{on: map[records.DeliveryName]bool{desk: true, pocket: true}}
	p, err := c.deliveries().Person(ctx, db, alice, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []records.DeliveryName{desk, pocket} {
		if !maps.Equal(p.Deliveries[d].Defaults, firstBoxes) {
			t.Errorf("%s is %+v", d, p.Deliveries[d])
		}
	}
	// The two do not share a map.
	p.Deliveries[desk].Defaults[ReviewsComplete] = false
	if !p.Deliveries[pocket].Defaults[ReviewsComplete] || !firstBoxes[ReviewsComplete] {
		t.Error("a change to one delivery changed another")
	}
}

func TestEnsureFails(t *testing.T) {
	db := records.New(store.NewMemory())
	c := &connections{on: map[records.DeliveryName]bool{desk: true}, err: errors.New("cannot tell")}
	if _, err := c.deliveries().Person(ctx, db, alice, now); !errors.Is(err, c.err) {
		t.Errorf("err = %v", err)
	}
	if _, found, _ := db.Person(ctx, 42); found {
		t.Error("a person was stored")
	}
}

// hookStore runs a function before the nth call, counting from 1, that writes
// the record at key or lists that prefix, and fails the call if the function
// says so. With "get " before the key, it is the calls that read it.
type hookStore struct {
	store.Store
	key  string
	n    int
	hook func() error
}

func (h *hookStore) at(key string) error {
	if h.hook == nil || key != h.key {
		return nil
	}
	if h.n--; h.n > 0 {
		return nil
	}
	hook := h.hook
	h.hook = nil
	return hook()
}

func (h *hookStore) Get(ctx context.Context, key string) (store.Record, error) {
	if err := h.at("get " + key); err != nil {
		return store.Record{}, err
	}
	return h.Store.Get(ctx, key)
}

func (h *hookStore) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if err := h.at(r.Key); err != nil {
		return "", err
	}
	return h.Store.Put(ctx, r)
}

func (h *hookStore) Create(ctx context.Context, r store.Record) (store.Version, error) {
	if err := h.at(r.Key); err != nil {
		return "", err
	}
	return h.Store.Create(ctx, r)
}

func (h *hookStore) List(ctx context.Context, prefix string) ([]store.Record, error) {
	if err := h.at(prefix); err != nil {
		return nil, err
	}
	return h.Store.List(ctx, prefix)
}

// secondDelivery is a person with the desk, one repository with a box set, and
// the pocket just connected.
func secondDelivery(t *testing.T) (*hookStore, *records.DB, Deliveries) {
	t.Helper()
	h := &hookStore{Store: store.NewMemory()}
	db := records.New(h)
	c := &connections{on: map[records.DeliveryName]bool{desk: true}}
	ds := c.deliveries()
	if _, err := ds.Person(ctx, db, alice, now); err != nil {
		t.Fatal(err)
	}
	mustRepo(t, db, records.PersonRepo{Person: 42, Repository: 100, State: records.RepoOn,
		Boxes: map[records.DeliveryName]records.Boxes{desk: {ChecksFailed: true}}})
	c.on[pocket] = true
	return h, db, ds
}

func TestEnsureAfterAFailurePartWay(t *testing.T) {
	h, db, ds := secondDelivery(t)
	down := errors.New("the store is down")
	h.key, h.n, h.hook = "people/42", 1, func() error { return down }
	if _, err := ds.Person(ctx, db, alice, later); !errors.Is(err, down) {
		t.Fatalf("err = %v", err)
	}
	// The repository has the copied boxes, and the person not yet the
	// delivery. The first delivery's box is then returned to the default.
	r, _, _ := db.PersonRepo(ctx, 42, 100)
	if len(r.Boxes[pocket]) == 0 {
		t.Fatal("the person was written before the repository")
	}
	delete(r.Boxes, desk)
	if _, err := db.PutPersonRepo(ctx, r); err != nil {
		t.Fatal(err)
	}
	p, err := ds.Person(ctx, db, alice, later)
	if err != nil || len(p.Deliveries) != 2 {
		t.Fatalf("Person = %+v, %v", p, err)
	}
	if r, _, _ := db.PersonRepo(ctx, 42, 100); len(r.Boxes) != 0 {
		t.Errorf("the copy is out of date: %+v", r.Boxes)
	}
}

// Another copy of PullCue adds the delivery at the same moment, and the person
// changes a box of it before this one has finished: before it lists the
// repositories, before it writes one, and before it writes the person.
func TestEnsureTwoAtOnce(t *testing.T) {
	for _, key := range []string{"people_repos/42/", "people_repos/42/100", "people/42"} {
		t.Run(key, func(t *testing.T) {
			h, db, ds := secondDelivery(t)
			h.key, h.n, h.hook = key, 1, func() error {
				p, err := ds.Person(ctx, db, alice, later)
				if err != nil {
					t.Fatal(err)
				}
				p.Deliveries[pocket].Defaults[ReviewsComplete] = false
				if _, err := db.PutPerson(ctx, p); err != nil {
					t.Fatal(err)
				}
				r, _, _ := db.PersonRepo(ctx, 42, 100)
				r.Boxes[pocket][ChecksFailed] = false
				if _, err := db.PutPersonRepo(ctx, r); err != nil {
					t.Fatal(err)
				}
				return nil
			}
			p, err := ds.Person(ctx, db, alice, later)
			if err != nil {
				t.Fatal(err)
			}
			if p.Deliveries[pocket].Defaults[ReviewsComplete] {
				t.Error("the changed default was lost")
			}
			if r, _, _ := db.PersonRepo(ctx, 42, 100); r.Boxes[pocket][ChecksFailed] {
				t.Error("the changed box was lost")
			}
		})
	}
}

// busyStore refuses every write of one record, as if it changed each time.
type busyStore struct {
	store.Store
	key    string
	writes int
}

func (b *busyStore) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if r.Key == b.key {
		b.writes++
		return "", store.ErrConflict
	}
	return b.Store.Put(ctx, r)
}

func TestEnsureGivesUp(t *testing.T) {
	h, _, ds := secondDelivery(t)
	busy := &busyStore{Store: h.Store, key: "people/42"}
	if _, err := ds.Person(ctx, records.New(busy), alice, later); !errors.Is(err, records.ErrConflict) {
		t.Errorf("err = %v, want a conflict", err)
	}
	if busy.writes != maxTries {
		t.Errorf("%d tries, want %d", busy.writes, maxTries)
	}
}

func TestWithDeliveryCopiesTheFirstConnected(t *testing.T) {
	p := records.Person{ID: 42, Deliveries: map[records.DeliveryName]records.PersonDelivery{
		"a":    {ConnectedAt: later, Defaults: boxes(false, false, false, false)},
		pocket: {ConnectedAt: now, Defaults: boxes(true, false, true, false)},
		"z":    {ConnectedAt: now, Defaults: boxes(false, true, false, true)},
	}}
	repo := records.PersonRepo{Person: 42, Repository: 100, State: records.RepoOn, Boxes: map[records.DeliveryName]records.Boxes{
		"a": {ChecksFailed: false}, pocket: {ReviewsComplete: false},
	}}
	next, repos, copied := withDelivery(p, []records.PersonRepo{repo}, desk, firstBoxes, later)
	if got := next.Deliveries[desk]; !maps.Equal(got.Defaults, boxes(true, false, true, false)) {
		t.Errorf("defaults %+v", got)
	}
	if !maps.Equal(repos[0].Boxes[desk], records.Boxes{ReviewsComplete: false}) || !slices.Equal(copied, []records.RepositoryID{100}) {
		t.Errorf("boxes %+v, copied %v", repos[0].Boxes, copied)
	}
	// The arguments are left as they were.
	if _, ok := p.Deliveries[desk]; ok || len(repo.Boxes) != 2 {
		t.Errorf("the arguments changed: %+v, %+v", p, repo)
	}
}
