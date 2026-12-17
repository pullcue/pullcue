package records

import (
	"testing"
	"time"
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
