// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

// sampleAlert is an alert with every field set.
func sampleAlert(key string) Alert {
	return Alert{
		Key:        key,
		FirstSeen:  linked,
		GoneSince:  linked.Add(time.Hour),
		ClaimedAt:  linked.Add(10 * time.Minute),
		Ref:        "C1/1.2",
		Level:      "Error",
		Title:      "Webhooks are failing",
		Lines:      []string{"One.", "Two."},
		Footer:     "PullCue 1.0.0 at pullcue.example.com",
		Resolution: "Resolved at noon.",
		Owner:      AlertOwner{Name: "copy-1", Started: linked.Add(-time.Hour)},
		OwnerSeen:  linked.Add(30 * time.Minute),
	}
}

// abroad is a time zone other than UTC, for times that must be stored in UTC.
var abroad = time.FixedZone("abroad", 2*60*60)

func mustCreateAlert(t *testing.T, db *DB, a Alert) Alert {
	t.Helper()
	a, err := db.CreateAlert(testCtx, a)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func mustAlerts(t *testing.T, db *DB) []Alert {
	t.Helper()
	as, err := db.Alerts(testCtx)
	if err != nil {
		t.Fatal(err)
	}
	return as
}

func TestAlertRoundTrip(t *testing.T) {
	db, s := newDB(t)
	if got := mustAlerts(t, db); len(got) != 0 {
		t.Errorf("Alerts on an empty store = %+v", got)
	}

	// The other records about alerts are not listed with them.
	if err := db.PutAlertCheck(testCtx, AlertCheck{FinishedAt: linked}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimAlertHello(testCtx, "C1"); err != nil {
		t.Fatal(err)
	}
	full := mustCreateAlert(t, db, sampleAlert("webhooks"))
	// A problem only just seen has nothing else.
	bare := mustCreateAlert(t, db, Alert{Key: "catchup", FirstSeen: linked})
	odd := mustCreateAlert(t, db, Alert{Key: "a/b", FirstSeen: linked})

	if got, want := mustAlerts(t, db), []Alert{odd, bare, full}; !reflect.DeepEqual(got, want) {
		t.Errorf("Alerts = %+v\nwant %+v", got, want)
	}
	if got, want := keys(t, s, "alerts/"), []string{"alerts/a%2Fb", "alerts/catchup", "alerts/webhooks"}; !slices.Equal(got, want) {
		t.Errorf("keys = %v, want %v", got, want)
	}
}

func TestAlertDocument(t *testing.T) {
	db, s := newDB(t)
	a := sampleAlert("socket")
	for _, at := range []*time.Time{&a.FirstSeen, &a.GoneSince, &a.ClaimedAt, &a.Owner.Started, &a.OwnerSeen} {
		*at = at.In(abroad)
	}
	mustCreateAlert(t, db, a)
	mustCreateAlert(t, db, Alert{Key: "catchup", FirstSeen: linked})
	for key, want := range map[string]map[string]any{
		"alerts/socket": {
			"first_seen": "2026-12-17T10:00:00Z", "gone_since": "2026-12-17T11:00:00Z",
			"claimed_at": "2026-12-17T10:10:00Z", "message_ref": "C1/1.2",
			"level": "Error", "title": "Webhooks are failing", "lines": []any{"One.", "Two."},
			"footer":     "PullCue 1.0.0 at pullcue.example.com",
			"resolution": "Resolved at noon.",
			"owner_name": "copy-1", "owner_started": "2026-12-17T09:00:00Z", "owner_seen": "2026-12-17T10:30:00Z",
		},
		"alerts/catchup": {"first_seen": "2026-12-17T10:00:00Z"},
	} {
		r, err := s.Get(testCtx, key)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(r.Value, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v\nwant %v", key, got, want)
		}
	}
}

func TestAlertsReportsARecordItCannotRead(t *testing.T) {
	for _, r := range []store.Record{
		{Key: "alerts/webhooks", Value: json.RawMessage(`[]`)},
		{Key: "alerts/%zz", Value: json.RawMessage(`{}`)},
	} {
		db, s := newDB(t)
		if _, err := s.Create(testCtx, r); err != nil {
			t.Fatal(err)
		}
		if as, err := db.Alerts(testCtx); err == nil {
			t.Errorf("Alerts with the record %s %s = %+v, want an error", r.Key, r.Value, as)
		}
	}
}

func TestAlertRefused(t *testing.T) {
	db, s := newDB(t)
	for name, a := range map[string]Alert{
		"no key":        {FirstSeen: linked},
		"no first time": {Key: "webhooks"},
	} {
		if _, err := db.CreateAlert(testCtx, a); err == nil {
			t.Errorf("CreateAlert took an alert with %s", name)
		}
	}
	// One that was not read cannot be written over or cleared.
	stored := mustCreateAlert(t, db, sampleAlert("webhooks"))
	if _, err := db.PutAlert(testCtx, sampleAlert("webhooks")); err == nil {
		t.Error("PutAlert took an alert with no version")
	}
	if err := db.ClearAlert(testCtx, sampleAlert("webhooks")); err == nil {
		t.Error("ClearAlert took an alert with no version")
	}
	if err := db.ClearAlert(testCtx, Alert{Version: stored.Version}); err == nil {
		t.Error("ClearAlert took an alert with no key")
	}
	if got := mustAlerts(t, db); !reflect.DeepEqual(got, []Alert{stored}) {
		t.Errorf("Alerts = %+v, want %+v", got, stored)
	}
	if got := keys(t, s, ""); len(got) != 1 {
		t.Errorf("keys = %v, want one", got)
	}
}

func TestCreateAlertTwice(t *testing.T) {
	db, _ := newDB(t)
	first := mustCreateAlert(t, db, sampleAlert("webhooks"))
	if _, err := db.CreateAlert(testCtx, Alert{Key: "webhooks", FirstSeen: linked.Add(time.Hour)}); !errors.Is(err, ErrConflict) {
		t.Errorf("second CreateAlert: %v, want ErrConflict", err)
	}
	if got := mustAlerts(t, db); !reflect.DeepEqual(got, []Alert{first}) {
		t.Errorf("Alerts = %+v, want the first", got)
	}
}

// A record that cannot be read may hold a claim, so it is not written over.
func TestCreateAlertOverADamagedRecord(t *testing.T) {
	db, s := newDB(t)
	if _, err := s.Create(testCtx, store.Record{Key: "alerts/webhooks", Value: json.RawMessage(`[]`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateAlert(testCtx, sampleAlert("webhooks")); err == nil || errors.Is(err, ErrConflict) {
		t.Errorf("CreateAlert over a damaged record: %v, want an error that says so", err)
	}
	if r, err := s.Get(testCtx, "alerts/webhooks"); err != nil || string(r.Value) != "[]" {
		t.Errorf("the record is now %s, %v; want it as it was", r.Value, err)
	}
}

func TestAlertWithAStaleVersion(t *testing.T) {
	db, _ := newDB(t)
	mustCreateAlert(t, db, Alert{Key: "webhooks", FirstSeen: linked})
	read := mustAlerts(t, db)[0]

	refused := func(what string, stale, want Alert) {
		t.Helper()
		if _, err := db.PutAlert(testCtx, stale); !errors.Is(err, ErrConflict) {
			t.Errorf("PutAlert %s: %v, want ErrConflict", what, err)
		}
		if err := db.ClearAlert(testCtx, stale); !errors.Is(err, ErrConflict) {
			t.Errorf("ClearAlert %s: %v, want ErrConflict", what, err)
		}
		if got := mustAlerts(t, db); !reflect.DeepEqual(got, []Alert{want}) {
			t.Errorf("%s: Alerts = %+v, want %+v", what, got, want)
		}
	}

	// Another copy claims the message, and the claim stands.
	claimed := read
	claimed.ClaimedAt = linked.Add(time.Minute)
	claimed, err := db.PutAlert(testCtx, claimed)
	if err != nil {
		t.Fatal(err)
	}
	refused("after a claim", read, claimed)

	// It gives its claim up again.
	released := claimed
	released.ClaimedAt = time.Time{}
	released, err = db.PutAlert(testCtx, released)
	if err != nil {
		t.Fatal(err)
	}
	refused("after a release", claimed, released)
}

func TestClearAlert(t *testing.T) {
	db, s := newDB(t)
	first := mustCreateAlert(t, db, sampleAlert("webhooks"))
	other := mustCreateAlert(t, db, sampleAlert("catchup"))
	if err := db.ClearAlert(testCtx, first); err != nil {
		t.Fatal(err)
	}
	if got := mustAlerts(t, db); !reflect.DeepEqual(got, []Alert{other}) {
		t.Errorf("Alerts after ClearAlert = %+v, want %+v", got, other)
	}
	if r, err := s.Get(testCtx, "alerts/webhooks"); err != nil || string(r.Value) != "{}" || !r.Expires.IsZero() {
		t.Errorf("the cleared record = %+v, %v; want it empty and kept", r, err)
	}

	// It can be neither written nor cleared again.
	if _, err := db.PutAlert(testCtx, first); !errors.Is(err, ErrConflict) {
		t.Errorf("PutAlert after ClearAlert: %v, want ErrConflict", err)
	}
	if err := db.ClearAlert(testCtx, first); !errors.Is(err, ErrConflict) {
		t.Errorf("second ClearAlert: %v, want ErrConflict", err)
	}

	// The problem comes back as a new alert with nothing of the old one,
	// which a copy that still holds the old one cannot clear.
	later := mustCreateAlert(t, db, Alert{Key: "webhooks", FirstSeen: linked.Add(time.Hour)})
	if err := db.ClearAlert(testCtx, first); !errors.Is(err, ErrConflict) {
		t.Errorf("ClearAlert of the one before: %v, want ErrConflict", err)
	}
	if got := mustAlerts(t, db); !reflect.DeepEqual(got, []Alert{other, later}) {
		t.Errorf("Alerts = %+v, want %+v and %+v", got, other, later)
	}
	if _, err := db.CreateAlert(testCtx, first); !errors.Is(err, ErrConflict) {
		t.Errorf("CreateAlert over the new one: %v, want ErrConflict", err)
	}
	// What is returned can be written with, as any alert can.
	if err := db.ClearAlert(testCtx, later); err != nil {
		t.Errorf("ClearAlert of the new one: %v", err)
	}
}

// afterGet is a store that runs a function once, after its first Get.
type afterGet struct {
	store.Store
	once sync.Once
	do   func()
}

func (s *afterGet) Get(ctx context.Context, key string) (store.Record, error) {
	r, err := s.Store.Get(ctx, key)
	s.once.Do(s.do)
	return r, err
}

// Another copy creates the alert after this one has found the record empty.
func TestCreateAlertLosesAClearedRecord(t *testing.T) {
	db, s := newDB(t)
	if err := db.ClearAlert(testCtx, mustCreateAlert(t, db, sampleAlert("webhooks"))); err != nil {
		t.Fatal(err)
	}
	var theirs Alert
	slow := New(&afterGet{Store: s, do: func() { theirs = mustCreateAlert(t, db, sampleAlert("webhooks")) }})
	if _, err := slow.CreateAlert(testCtx, Alert{Key: "webhooks", FirstSeen: linked}); !errors.Is(err, ErrConflict) {
		t.Errorf("CreateAlert: %v, want ErrConflict", err)
	}
	if got := mustAlerts(t, db); !reflect.DeepEqual(got, []Alert{theirs}) {
		t.Errorf("Alerts = %+v, want %+v", got, theirs)
	}
}

func TestCreateAlertAtOnceOverAClearedRecord(t *testing.T) {
	db, s := newDB(t)
	last := mustCreateAlert(t, db, sampleAlert("webhooks"))
	for range 500 {
		if err := db.ClearAlert(testCtx, last); err != nil {
			t.Fatal(err)
		}
		var created [2]Alert
		var errs [2]error
		var wg sync.WaitGroup
		for i := range created {
			wg.Go(func() {
				created[i], errs[i] = New(s).CreateAlert(testCtx, Alert{Key: "webhooks", FirstSeen: linked.Add(time.Duration(i) * time.Minute)})
			})
		}
		wg.Wait()
		winner := 0
		if errs[0] != nil {
			winner = 1
		}
		if errs[winner] != nil || !errors.Is(errs[1-winner], ErrConflict) {
			t.Fatalf("CreateAlert twice at once: %v and %v, want one ErrConflict", errs[0], errs[1])
		}
		last = created[winner]
		if got := mustAlerts(t, db); !reflect.DeepEqual(got, []Alert{last}) {
			t.Fatalf("Alerts = %+v, want the winner's %+v", got, last)
		}
	}
}

func TestAlertClaimedAtOnce(t *testing.T) {
	db, _ := newDB(t)
	read := mustCreateAlert(t, db, Alert{Key: "webhooks", FirstSeen: linked})
	var wg sync.WaitGroup
	var wins atomic.Int32
	for range 20 {
		wg.Go(func() {
			a := read
			a.ClaimedAt = linked.Add(time.Minute)
			switch _, err := db.PutAlert(testCtx, a); {
			case err == nil:
				wins.Add(1)
			case !errors.Is(err, ErrConflict):
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := wins.Load(); n != 1 {
		t.Errorf("%d claims succeeded, want 1", n)
	}
}

func TestAlertOwnerEqual(t *testing.T) {
	o := AlertOwner{Name: "copy-1", Started: linked}
	for _, tc := range []struct {
		name  string
		other AlertOwner
		want  bool
	}{
		{"the same in another zone", AlertOwner{Name: "copy-1", Started: linked.In(time.FixedZone("", 3600))}, true},
		{"another copy", AlertOwner{Name: "copy-2", Started: linked}, false},
		{"another run", AlertOwner{Name: "copy-1", Started: linked.Add(time.Second)}, false},
		{"none", AlertOwner{}, false},
	} {
		if got := o.Equal(tc.other); got != tc.want {
			t.Errorf("%s: Equal = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAlertCheck(t *testing.T) {
	db, s := newDB(t)
	if _, found, err := db.AlertCheck(testCtx); found || err != nil {
		t.Fatalf("AlertCheck on an empty store: found %v, %v", found, err)
	}
	if err := db.PutAlertCheck(testCtx, AlertCheck{Complete: true, Since: linked}); err == nil {
		t.Error("PutAlertCheck took no time")
	}
	for _, want := range []AlertCheck{
		{FinishedAt: linked, Since: linked.Add(-time.Hour)},
		{FinishedAt: linked.Add(5 * time.Minute), Complete: true, Since: linked.Add(-time.Hour)},
	} {
		if err := db.PutAlertCheck(testCtx, want); err != nil {
			t.Fatal(err)
		}
		if got, found, err := db.AlertCheck(testCtx); err != nil || !found || got != want {
			t.Errorf("AlertCheck = %+v, %v, %v; want %+v", got, found, err, want)
		}
	}
	if err := db.PutAlertCheck(testCtx, AlertCheck{FinishedAt: linked.In(abroad), Since: linked.In(abroad)}); err != nil {
		t.Fatal(err)
	}
	r, err := s.Get(testCtx, "alert_check")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(r.Value), `{"finished_at":"2026-12-17T10:00:00Z","complete":false,"since":"2026-12-17T10:00:00Z"}`; got != want {
		t.Errorf("alert_check = %s, want %s", got, want)
	}
	if got := keys(t, s, ""); !slices.Equal(got, []string{"alert_check"}) {
		t.Errorf("keys = %v", got)
	}
}

// failingCreate is a store whose Create fails.
type failingCreate struct{ store.Store }

var errCreate = errors.New("no answer")

func (failingCreate) Create(context.Context, store.Record) (store.Version, error) {
	return "", errCreate
}

func TestAlertHello(t *testing.T) {
	db, s := newDB(t)
	claim := func(destination string, want bool) {
		t.Helper()
		if claimed, err := db.ClaimAlertHello(testCtx, destination); err != nil || claimed != want {
			t.Errorf("ClaimAlertHello(%q) = %v, %v; want %v", destination, claimed, err, want)
		}
	}
	claim("C1", true)
	claim("C1", false)
	claim("U/1", true)
	if got, want := keys(t, s, ""), []string{"alert_hello/C1", "alert_hello/U%2F1"}; !slices.Equal(got, want) {
		t.Errorf("keys = %v, want %v", got, want)
	}

	// Given up, it can be claimed again, and the other is left alone.
	if err := db.ReleaseAlertHello(testCtx, "C1"); err != nil {
		t.Fatal(err)
	}
	claim("U/1", false)
	claim("C1", true)

	if _, err := db.ClaimAlertHello(testCtx, ""); err == nil {
		t.Error("ClaimAlertHello took no destination")
	}
	if claimed, err := New(failingCreate{s}).ClaimAlertHello(testCtx, "C2"); claimed || !errors.Is(err, errCreate) {
		t.Errorf("ClaimAlertHello with a failing store = %v, %v", claimed, err)
	}
}
