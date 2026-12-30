// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

func TestCatchUpRecord(t *testing.T) {
	db, _ := newDB(t)
	if _, found, err := db.CatchUp(testCtx); found || err != nil {
		t.Fatalf("CatchUp on an empty store: found %v, %v", found, err)
	}
	if err := db.PutCatchUp(testCtx, CatchUp{}); err == nil {
		t.Error("PutCatchUp took a record with no time")
	}
	want := CatchUp{ReadTo: linked, FinishedAt: linked.Add(3 * time.Second)}
	if err := db.PutCatchUp(testCtx, want); err != nil {
		t.Fatal(err)
	}
	got, found, err := db.CatchUp(testCtx)
	if err != nil || !found || !got.ReadTo.Equal(want.ReadTo) || !got.FinishedAt.Equal(want.FinishedAt) {
		t.Errorf("CatchUp = %+v, %v, %v; want %+v", got, found, err, want)
	}
}

// Two changes at once are both kept.
func TestChangeCatchUp(t *testing.T) {
	s := &lateStore{Memory: store.NewMemory()}
	db, other := New(s), New(s.Memory)
	change := func(db *DB, f func(*CatchUp)) error { return db.ChangeCatchUp(testCtx, f) }
	begun := func(c *CatchUp) { c.RoundsBegun = true }
	if err := change(db, begun); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a change of a record that is not there = %v", err)
	}
	want := CatchUp{ReadTo: linked, FinishedAt: linked, FirstStart: linked, SetupPending: true}
	if err := db.PutCatchUp(testCtx, want); err != nil {
		t.Fatal(err)
	}
	s.before = func() {
		if err := change(other, begun); err != nil {
			t.Error(err)
		}
	}
	later := linked.Add(time.Hour)
	if err := change(db, func(c *CatchUp) { c.FinishedAt, c.SetupPending = later, false }); err != nil {
		t.Fatal(err)
	}
	want.FinishedAt, want.SetupPending, want.RoundsBegun = later, false, true
	if got, _, err := db.CatchUp(testCtx); err != nil || got != want {
		t.Errorf("the record is %+v, %v; want %+v", got, err, want)
	}
}

// Every kind of record that is given an expiry is under one of the prefixes
// the sweep reads, and the sweep over them leaves only the records that never
// expire.
func TestExpiringPrefixes(t *testing.T) {
	db, m := newDB(t)
	// Records that never expire.
	if _, _, err := db.PutLink(testCtx, link(1, "octocat", alice)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreatePerson(testCtx, samplePerson(1)); err != nil {
		t.Fatal(err)
	}
	mustCreatePersonRepo(t, db, samplePersonRepo(1, 100))
	if _, err := db.AddRule(testCtx, sampleRule()); err != nil {
		t.Fatal(err)
	}
	if err := db.PutCatchUp(testCtx, CatchUp{ReadTo: linked, FinishedAt: linked}); err != nil {
		t.Fatal(err)
	}
	mustCreateAlert(t, db, sampleAlert("webhooks"))
	if err := db.PutAlertCheck(testCtx, AlertCheck{FinishedAt: linked}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimAlertHello(testCtx, "C1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SavePeopleCheck(testCtx, PeopleCheck{ChatFinishedAt: linked}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddMissed(testCtx, 7, 200, []time.Time{linked}, linked); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddRounds(testCtx, 7, 1, linked, linked); err != nil {
		t.Fatal(err)
	}
	// Records that expire.
	if _, err := db.ClaimLinkState(testCtx, "state-1", linked.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.FirstRetry(testCtx, "guid-1", linked, linked, linked.Add(96*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateUninstalled(testCtx, Uninstalled{Installation: 77, AccountID: 5, Login: "other", At: linked}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutSetupProgress(testCtx, SetupProgress{}, linked); err != nil {
		t.Fatal(err)
	}
	if err := db.Queue(testCtx, sampleEntry(pr5, "C1", queuedAt)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveDest(testCtx, Dest{Delivery: "slack", Name: "C1"}, linked); err != nil {
		t.Fatal(err)
	}
	if err := db.Keep(testCtx, Unmatched{Installation: 7, Repository: 100, Commit: "aaa"}, linked); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddMissed(testCtx, 7, 100, []time.Time{linked}, linked); err != nil {
		t.Fatal(err)
	}
	looks, _, err := db.Looks(testCtx)
	if err != nil || len(looks) != 2 {
		t.Fatalf("Looks = %+v, %v", looks, err)
	}
	l, _, err := db.ClaimLook(testCtx, looks[0], "a", linked.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.EndLook(testCtx, l); err != nil {
		t.Fatal(err)
	}
	// These go with their pull request.
	seedPR(t, db, pr5)
	merged := mustPR(t, db, pr5)
	merged.MergeSHA = mergeOf(pr5)
	mustSavePR(t, db, merged.ExpiringAt(closed))
	ofPR := func(key string) bool {
		return strings.HasPrefix(key, headsPrefix) || strings.HasPrefix(key, mergePrefix) || strings.HasPrefix(key, shownPrefix)
	}

	all, err := m.List(testCtx, "")
	if err != nil {
		t.Fatal(err)
	}
	var expiring, kept []string
	for _, r := range all {
		under := slices.ContainsFunc(expiringPrefixes(), func(p string) bool { return strings.HasPrefix(r.Key, p) })
		switch {
		case !r.Expires.IsZero() && !under:
			t.Errorf("%s expires but is under no prefix the sweep reads", r.Key)
		case ofPR(r.Key):
			expiring = append(expiring, r.Key)
		case r.Expires.IsZero():
			kept = append(kept, r.Key)
		default:
			expiring = append(expiring, r.Key)
		}
	}
	if len(expiring) != 13 {
		t.Errorf("records that go %v, want 13", expiring)
	}

	if err := db.Sweep(testCtx, linked.Add(1000*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if left := keys(t, m, ""); !slices.Equal(left, kept) {
		t.Errorf("after the sweep %v, want %v", left, kept)
	}
}

func TestRetrying(t *testing.T) {
	db, _ := newDB(t)
	is := func(since time.Time, want bool) {
		t.Helper()
		if got, err := db.Retrying(testCtx, since); err != nil || got != want {
			t.Errorf("Retrying since %v = %v, %v; want %v", since, got, err, want)
		}
	}
	is(linked, false)
	for guid, asked := range map[string]time.Time{"a": linked.Add(-time.Hour), "b": linked} {
		if _, err := db.FirstRetry(testCtx, guid, linked, asked, linked.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	is(linked.Add(-time.Second), true)
	is(linked, false)

	// So does a repository that is still to be looked at, by the last addition.
	for _, now := range []time.Time{linked.Add(5 * time.Minute), linked.Add(20 * time.Minute)} {
		if _, err := db.AddMissed(testCtx, 7, 100, []time.Time{now.Add(-time.Minute)}, now); err != nil {
			t.Fatal(err)
		}
	}
	is(linked.Add(19*time.Minute), true)
	is(linked.Add(20*time.Minute), false)
	looks, _, err := db.Looks(testCtx)
	if err != nil || len(looks) != 1 {
		t.Fatalf("Looks = %+v, %v", looks, err)
	}
	l, claimed, err := db.ClaimLook(testCtx, looks[0], "a", linked.Add(21*time.Minute))
	if err != nil || !claimed {
		t.Fatalf("ClaimLook = %v, %v", claimed, err)
	}
	is(linked.Add(19*time.Minute), true)
	if _, err := db.EndLook(testCtx, l); err != nil {
		t.Fatal(err)
	}
	is(linked.Add(19*time.Minute), false)
}

func TestFirstRetry(t *testing.T) {
	db, m := newDB(t)
	delivered := linked.Add(-time.Hour)
	expires := linked.Add(96 * time.Hour)
	first, err := db.FirstRetry(testCtx, "guid/1", delivered, linked, expires)
	if err != nil || !first.Equal(linked) {
		t.Fatalf("first FirstRetry = %v, %v", first, err)
	}
	again, err := db.FirstRetry(testCtx, "guid/1", delivered.Add(time.Minute), linked.Add(time.Hour), linked.Add(100*time.Hour))
	if err != nil || !again.Equal(linked) {
		t.Errorf("second FirstRetry = %v, %v; want the first time", again, err)
	}
	r, err := m.Get(testCtx, "retries/guid%2F1")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Expires.Equal(expires) {
		t.Errorf("expires %v, want %v", r.Expires, expires)
	}
	if got, found, err := db.Retry(testCtx, "guid/1"); err != nil || !found || !got.Equal(delivered) {
		t.Errorf("Retry = %v, %v, %v; want the first attempt %v", got, found, err, delivered)
	}
	if _, err := db.FirstRetry(testCtx, "", delivered, linked, expires); err == nil {
		t.Error("FirstRetry took an empty GUID")
	}
}

func TestFirstDelivered(t *testing.T) {
	db, m := newDB(t)
	if got, err := db.FirstDelivered(testCtx); err != nil || len(got) != 0 {
		t.Errorf("on an empty store: %v, %v", got, err)
	}
	for guid, delivered := range map[string]time.Time{"guid/1": linked, "guid-2": linked.Add(time.Hour), "early": {}} {
		if _, err := db.FirstRetry(testCtx, guid, delivered, linked.Add(2*time.Hour), linked.Add(96*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Create(testCtx, store.Record{Key: "retries/bad", Value: []byte(`[]`)}); err != nil {
		t.Fatal(err)
	}
	got, err := db.FirstDelivered(testCtx)
	if err != nil || len(got) != 2 || !got["guid/1"].Equal(linked) || !got["guid-2"].Equal(linked.Add(time.Hour)) {
		t.Errorf("FirstDelivered = %v, %v; want the two that have a time", got, err)
	}
}

func TestDeleteRetry(t *testing.T) {
	db, m := newDB(t)
	for _, guid := range []string{"guid/1", "guid/2"} {
		if _, err := db.FirstRetry(testCtx, guid, linked, linked, linked.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := db.DeleteRetry(testCtx, "guid/1"); err != nil {
			t.Fatal(err)
		}
	}
	if got := keys(t, m, ""); !slices.Equal(got, []string{"retries/guid%2F2"}) {
		t.Errorf("left %v, want the other delivery's", got)
	}
}

func TestRetryNotFound(t *testing.T) {
	db, m := newDB(t)
	// An early build wrote only the time it first asked.
	if _, err := m.Create(testCtx, store.Record{Key: "retries/early", Value: []byte(`{"first_asked":"2026-12-17T10:00:00Z"}`)}); err != nil {
		t.Fatal(err)
	}
	if got, found, err := db.Retry(testCtx, "early"); err != nil || !found || !got.IsZero() {
		t.Errorf("Retry of an early record = %v, %v, %v; want it found, with no time", got, found, err)
	}
	for _, guid := range []string{"never-asked", ""} {
		if got, found, err := db.Retry(testCtx, guid); err != nil || found || !got.IsZero() {
			t.Errorf("Retry(%q) = %v, %v, %v; want nothing found", guid, got, found, err)
		}
	}
	if first, err := db.FirstRetry(testCtx, "early", linked, linked, linked); err != nil || first.Hour() != 10 {
		t.Errorf("FirstRetry over an early record = %v, %v; want its own time", first, err)
	}
	if _, err := m.Create(testCtx, store.Record{Key: "retries/bad", Value: []byte(`[]`)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Retry(testCtx, "bad"); err == nil {
		t.Error("Retry read a record it cannot decode")
	}
}

func TestUninstalled(t *testing.T) {
	db, m := newDB(t)
	if _, found, err := db.Uninstalled(testCtx, 77); found || err != nil {
		t.Fatalf("on an empty store: found %v, %v", found, err)
	}
	first := Uninstalled{Installation: 77, AccountID: 5, Login: "other", At: linked}
	again := first
	again.At = linked.Add(time.Hour)
	for _, u := range []Uninstalled{first, again} {
		if err := db.CreateUninstalled(testCtx, u); err != nil {
			t.Fatal(err)
		}
	}
	if got, found, err := db.Uninstalled(testCtx, 77); err != nil || !found || got.Login != "other" || got.AccountID != 5 || !got.At.Equal(linked) {
		t.Errorf("Uninstalled = %+v, %v, %v; want the first", got, found, err)
	}
	if r, err := m.Get(testCtx, "uninstalled/77"); err != nil || !r.Expires.Equal(linked.Add(30*24*time.Hour)) {
		t.Errorf("record %+v, %v; want it to expire after 30 days", r, err)
	}
}
