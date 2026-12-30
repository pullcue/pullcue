// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"maps"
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
	if _, err := db.AddRounds(testCtx, 7, 1, linked, linked); err != nil {
		t.Fatal(err)
	}
	// Records that expire.
	if _, err := db.ClaimLinkState(testCtx, "state-1", linked.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// PullCue 0.1.0 wrote one for each webhook that it asked for again.
	if _, err := m.Create(testCtx, store.Record{Key: "retries/guid-1", Value: []byte(`{"first_asked":"2026-12-17T10:00:00Z"}`), Expires: linked.Add(96 * time.Hour)}); err != nil {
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
	keepAs010(t, m, "7/100", linked)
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

// What PullCue 0.1.0 noted of the repositories that had missed webhooks, as it wrote it.
func TestMissedBefore(t *testing.T) {
	db, m := newDB(t)
	is := func(want map[InstallationID]time.Time) {
		t.Helper()
		if got, err := db.MissedBefore(testCtx); err != nil || !maps.EqualFunc(got, want, time.Time.Equal) {
			t.Errorf("MissedBefore = %v, %v; want %v", got, err, want)
		}
	}
	is(nil)
	waiting := func(ids, first string) string {
		return "{" + ids + `,"first_missed":"` + first + `","newest_missed":"2026-12-17T11:05:00Z","mark":"2026-12-17T09:00:00Z","waiting_since":"2026-12-17T11:10:00Z","count":1,"added_at":"2026-12-17T11:10:00Z"}`
	}
	keepAs010(t, m, "7/100", linked)
	for key, value := range map[string]string{
		"looks/7/200": waiting(`"installation_id":7,"repository_id":200`, "2026-12-17T11:00:00Z"),
		"looks/7/300": waiting(`"installation_id":7,"repository_id":300`, "2026-12-17T10:00:00Z"),
		"looks/7/400": waiting(`"installation_id":7,"repository_id":400`, "2026-12-17T10:30:00Z"),
		"looks/8/500": waiting(`"installation_id":8,"repository_id":500`, "2026-12-17T10:45:00Z"),
		"looks/9/600": `[]`,
	} {
		if _, err := m.Create(testCtx, store.Record{Key: key, Value: []byte(value)}); err != nil {
			t.Fatal(err)
		}
	}
	is(map[InstallationID]time.Time{7: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC), 8: time.Date(2026, 12, 17, 10, 45, 0, 0, time.UTC)})
	if err := db.ForgetMissed(testCtx); err != nil {
		t.Fatal(err)
	}
	if got := keys(t, m, ""); !slices.Equal(got, []string{"unmatched/7/100/aaa/checks"}) {
		t.Errorf("left %v, want no repository", got)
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
