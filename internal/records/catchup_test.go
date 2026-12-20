package records

import (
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
	// Records that expire.
	if _, err := db.ClaimLinkState(testCtx, "state-1", linked.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.FirstRetry(testCtx, "guid-1", linked, linked.Add(96*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.PutSetupProgress(testCtx, SetupProgress{}, linked); err != nil {
		t.Fatal(err)
	}
	mustSavePR(t, db, samplePR(pr5))
	if err := db.PutHead(testCtx, pr5, "abc123"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutMerge(testCtx, pr5, "def456"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Claim(testCtx, ApprovedDM(pr5, 1), linked, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ClaimPost(testCtx, pr5, devChannel, 1, linked, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetPRExpiry(testCtx, pr5, closed); err != nil {
		t.Fatal(err)
	}

	all, err := m.List(testCtx, "")
	if err != nil {
		t.Fatal(err)
	}
	var expiring, kept []string
	for _, r := range all {
		under := slices.ContainsFunc(ExpiringPrefixes(), func(p string) bool { return strings.HasPrefix(r.Key, p) })
		switch {
		case !r.Expires.IsZero() && !under:
			t.Errorf("%s expires but is under no prefix the sweep reads", r.Key)
		case r.Expires.IsZero():
			kept = append(kept, r.Key)
		default:
			expiring = append(expiring, r.Key)
		}
	}
	if len(expiring) != 8 {
		t.Errorf("records with an expiry %v, want 8", expiring)
	}

	if err := store.Sweep(testCtx, m, linked.Add(1000*time.Hour), ExpiringPrefixes()); err != nil {
		t.Fatal(err)
	}
	if left := keys(t, m, ""); !slices.Equal(left, kept) {
		t.Errorf("after the sweep %v, want %v", left, kept)
	}
}

func TestFirstRetry(t *testing.T) {
	db, m := newDB(t)
	expires := linked.Add(96 * time.Hour)
	first, err := db.FirstRetry(testCtx, "guid/1", linked, expires)
	if err != nil || !first.Equal(linked) {
		t.Fatalf("first FirstRetry = %v, %v", first, err)
	}
	again, err := db.FirstRetry(testCtx, "guid/1", linked.Add(time.Hour), linked.Add(100*time.Hour))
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
	if _, err := db.FirstRetry(testCtx, "", linked, expires); err == nil {
		t.Error("FirstRetry took an empty GUID")
	}
}
