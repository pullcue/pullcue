package records

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

var queuedAt = time.Date(2026, 12, 24, 10, 15, 2, 123_000_000, time.UTC)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestQueueKeys(t *testing.T) {
	east := queuedAt.In(time.FixedZone("", 3*3600))
	for _, tc := range []struct {
		place QueuePlace
		want  string
	}{
		{QueuePlace{Delivery: "slack", Destination: "C1", Saved: queuedAt, PR: pr5}, "queue/slack/C1/2026-12-24T10:15:02.123Z/7/100/5/000"},
		{QueuePlace{Delivery: "slack", Destination: "T1/U1", Saved: queuedAt, PR: pr15, N: 12}, "queue/slack/T1%2FU1/2026-12-24T10:15:02.123Z/7/100/15/012"},
		{QueuePlace{Delivery: "slack", Destination: "C1", Saved: east.Truncate(time.Second), PR: pr5, N: 1}, "queue/slack/C1/2026-12-24T10:15:02.000Z/7/100/5/001"},
	} {
		key := tc.place.key()
		if key != tc.want {
			t.Errorf("key %q, want %q", key, tc.want)
		}
		tc.place.Saved = tc.place.Saved.UTC()
		if got, err := parseQueueKey(key); err != nil || got != tc.place {
			t.Errorf("%q names %+v, err %v; want %+v", key, got, err, tc.place)
		}
	}
	for _, bad := range []string{"queue/", "queue/slack/C1", "queue/slack/C1/now/7/100/5/000", "queue/slack/C1/2026-12-24T10:15:02.123Z/7/100/x/000",
		"queue/slack/%zz/2026-12-24T10:15:02.123Z/7/100/5/000",
		// These read as an entry whose key is another.
		"queue/slack/C1/2026-12-24T10:15:02.123Z/7/100/5/0", "queue/slack/C1/2026-12-24T10:15:02.123Z/7/0100/5/000",
		"queue/slack/%431/2026-12-24T10:15:02.123Z/7/100/5/000", "queue/slack/C1/2026-12-24T10:15:02,123Z/7/100/5/000"} {
		got, err := parseQueueKey(bad)
		if !isDamaged(err, bad) {
			t.Errorf("%q names %+v, err %v; want it damaged", bad, got, err)
		}
	}
}

// The keys of a destination's entries sort as text in the order in which their
// records were saved, and those of one save in the order they were decided.
func TestQueueKeysSortInOrder(t *testing.T) {
	at := func(d time.Duration, n int) string {
		return QueuePlace{Delivery: "slack", Destination: "C1", Saved: queuedAt.Truncate(time.Second).Add(d), PR: pr5, N: n}.key()
	}
	keys := []string{at(0, 0), at(0, 2), at(0, 10), at(time.Millisecond, 0), at(20*time.Millisecond, 0), at(time.Second, 0), at(time.Minute, 0)}
	if !slices.IsSorted(keys) {
		t.Errorf("not in order: %q", keys)
	}
}

func TestEntryDocs(t *testing.T) {
	happened := time.Date(2026, 12, 24, 10, 15, 1, 0, time.UTC)
	entry := func(e Entry) Entry {
		e.QueuePlace = QueuePlace{Delivery: "slack", Destination: "X1", Saved: queuedAt, PR: pr5}
		e.Life, e.Queued, e.Happened = "9f3k2c", queuedAt, happened
		return e
	}
	const times = `"queued":"2026-12-24T10:15:02.123Z","happened":"2026-12-24T10:15:01Z"}`
	for _, tc := range []struct {
		entry Entry
		want  string
	}{
		{entry(Entry{Event: EventApproved, Key: ApprovedKey(0, 3), Rule: 55}), `{"event":"approved","key":"approved/0/3","life":"9f3k2c","rule":55,` + times},
		{entry(Entry{Event: EventChangesRequested, Account: 42, Reviewer: "bob"}), `{"event":"changes_requested","life":"9f3k2c","account":42,"reviewer":"bob",` + times},
		{entry(Entry{Event: EventChecksFailed, Account: 42, Head: "aaa"}), `{"event":"checks_failed","life":"9f3k2c","account":42,"head":"aaa",` + times},
		{entry(Entry{Event: EventWorkflowFailed, Key: WorkflowFailedKey(77), Account: 42, Run: 77}), `{"event":"workflow_failed","key":"run/77","life":"9f3k2c","account":42,"run":77,` + times},
	} {
		got := mustJSON(t, tc.entry.doc())
		if got != tc.want {
			t.Errorf("stored as\n%s\nwant\n%s", got, tc.want)
		}
		var d entryDoc
		if err := json.Unmarshal([]byte(got), &d); err != nil {
			t.Fatal(err)
		}
		if back := d.entry(tc.entry.QueuePlace); back != tc.entry {
			t.Errorf("read back %+v, want %+v", back, tc.entry)
		}
	}
}

func TestEventKeys(t *testing.T) {
	for got, want := range map[string]string{
		ReviewsCompleteKey(2):         "complete/2",
		ChangesRequestedKey("bob", 3): "changes/bob/3",
		CheckFailedKey("aaa", "ci/x"): "check/aaa/ci/x",
		WorkflowFailedKey(77):         "run/77",
		PostKey:                       "post",
		ApprovedKey(9, 1):             "approved/9/1",
		ReviewAgainKey(0, 4):          "again/0/4",
		MergedKey:                     "merged",
		ClosedKey(closed):             "closed/1797508800",
	} {
		if got != want {
			t.Errorf("key %q, want %q", got, want)
		}
	}
}

func TestParseCheckFailedKey(t *testing.T) {
	if head, check, ok := ParseCheckFailedKey(CheckFailedKey("aaa", "ci/x")); head != "aaa" || check != "ci/x" || !ok {
		t.Errorf("read back %q, %q, %v", head, check, ok)
	}
	for _, key := range []string{PostKey, ReviewsCompleteKey(1), ""} {
		if _, _, ok := ParseCheckFailedKey(key); ok {
			t.Errorf("%q is read as a check's key", key)
		}
	}
}

func TestShownDoc(t *testing.T) {
	s := Shown{PR: pr5, Delivery: "slack", Destination: "T1/C1", Life: "9f3k2c", Told: []string{"post", "approved/0/3"}, State: PostApproved, Rule: 55,
		Notes: map[string]string{"post": "C0123ABC/1766571302.000100"}}
	if got, want := s.key(), "shown/7/100/5/slack/T1%2FC1"; got != want {
		t.Errorf("key %q, want %q", got, want)
	}
	if got, want := mustJSON(t, s.doc()), `{"life":"9f3k2c","told":["post","approved/0/3"],"state":"approved","rule":55,"notes":{"post":"C0123ABC/1766571302.000100"}}`; got != want {
		t.Errorf("stored as\n%s\nwant\n%s", got, want)
	}
	if !s.HasTold("post") || s.HasTold("approved/0/4") {
		t.Error("HasTold is wrong")
	}
	if got, want := mustJSON(t, Shown{Life: "9f3k2c"}.doc()), `{"life":"9f3k2c","told":[]}`; got != want {
		t.Errorf("stored as %s, want %s", got, want)
	}
}

func TestUnmatchedDoc(t *testing.T) {
	check := Unmatched{Installation: 7, Repository: 100, Commit: "aaa", Happened: closed}
	run := check
	run.Run = &FailedRun{ID: 77, Workflow: "Deploy", Branch: "main", Commit: "aaa", URL: "https://ci/77", StartedAt: closed.Add(-time.Minute)}
	for _, tc := range []struct {
		u         Unmatched
		key, want string
	}{
		{check, "unmatched/7/100/aaa/checks", `{"happened":"2026-12-17T12:00:00Z"}`},
		{run, "unmatched/7/100/aaa/run/77",
			`{"run":77,"workflow":"Deploy","branch":"main","url":"https://ci/77","started_at":"2026-12-17T11:59:00Z","happened":"2026-12-17T12:00:00Z"}`},
	} {
		if got := tc.u.key(); got != tc.key {
			t.Errorf("key %q, want %q", got, tc.key)
		}
		got := mustJSON(t, tc.u.doc())
		if got != tc.want {
			t.Errorf("stored as\n%s\nwant\n%s", got, tc.want)
		}
		var d unmatchedDoc
		if err := json.Unmarshal([]byte(got), &d); err != nil {
			t.Fatal(err)
		}
		if back := d.unmatched(7, 100, "aaa"); !reflect.DeepEqual(back, tc.u) {
			t.Errorf("read back %+v, want %+v", back, tc.u)
		}
	}
}

func TestReviewer(t *testing.T) {
	if got := (ChangeRequest{Login: "bob", Review: "R1"}).Reviewer(); got != "bob" {
		t.Errorf("reviewer %q, want the login", got)
	}
	if got := (ChangeRequest{Review: "R1"}).Reviewer(); got != "R1" {
		t.Errorf("a deleted account's reviewer %q, want the review", got)
	}
}

func sampleEntry(pr PRRef, channel string, saved time.Time) Entry {
	return Entry{QueuePlace: QueuePlace{Delivery: "slack", Destination: channel, Saved: saved, PR: pr}, Event: EventMerged, Key: MergedKey, Life: "x", Rule: 1,
		Queued: saved, Happened: saved}
}

func mustSaveShown(t *testing.T, db *DB, s Shown) Shown {
	t.Helper()
	saved, err := db.SaveShown(testCtx, s)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func TestQueue(t *testing.T) {
	db, m := newDB(t)
	if err := db.Queue(testCtx, Entry{Event: EventMerged}); err == nil {
		t.Error("Queue took an entry with no place")
	}
	first, second := sampleEntry(pr5, "C1", queuedAt), sampleEntry(pr15, "C1", queuedAt.Add(time.Millisecond))
	other := sampleEntry(pr5, "C10", queuedAt)
	for _, e := range []Entry{second, other, first} {
		if err := db.Queue(testCtx, e); err != nil {
			t.Fatal(err)
		}
	}
	changed := first
	changed.Queued = queuedAt.Add(time.Hour)
	if err := db.Queue(testCtx, changed); err != nil {
		t.Errorf("queueing an entry that is there: %v", err)
	}
	if got, err := db.EntriesFor(testCtx, "slack", "C1"); err != nil || !slices.Equal(got, []Entry{first, second}) {
		t.Errorf("EntriesFor = %+v, %v; want %+v", got, err, []Entry{first, second})
	}
	if got, damaged, err := db.Entries(testCtx); err != nil || len(damaged) > 0 || !slices.Equal(got, []Entry{first, second, other}) {
		t.Errorf("Entries = %+v, %v", got, err)
	}
	if r, _ := m.Get(testCtx, first.key()); !r.Expires.Equal(queuedAt.Add(25 * time.Hour)) {
		t.Errorf("the entry expires %v", r.Expires)
	}
	for range 2 {
		if err := db.DeleteEntry(testCtx, first); err != nil {
			t.Fatal(err)
		}
	}
	if got, _, _ := db.Entries(testCtx); !slices.Equal(got, []Entry{second, other}) {
		t.Errorf("after deleting one: %+v", got)
	}
}

func TestDamagedEntries(t *testing.T) {
	db, m := newDB(t)
	good := sampleEntry(pr5, "C1", queuedAt)
	if err := db.Queue(testCtx, good); err != nil {
		t.Fatal(err)
	}
	bad := []string{"queue/nonsense", sampleEntry(pr15, "C1", queuedAt).key()}
	for _, key := range bad {
		if _, err := m.Put(testCtx, store.Record{Key: key, Value: []byte(`"damaged"`)}); err != nil {
			t.Fatal(err)
		}
	}
	got, damaged, err := db.Entries(testCtx)
	if err != nil || !slices.Equal(got, []Entry{good}) || len(damaged) != 2 {
		t.Fatalf("Entries = %+v, %v, %v", got, damaged, err)
	}
	if got, err := db.EntriesFor(testCtx, "slack", "C1"); err != nil || !slices.Equal(got, []Entry{good}) {
		t.Errorf("EntriesFor = %+v, %v", got, err)
	}
	for _, d := range damaged {
		if !slices.Contains(bad, d.Key) {
			t.Errorf("%s is said to be damaged", d.Key)
		}
		if err := db.DeleteDamagedEntry(testCtx, d); err != nil {
			t.Fatal(err)
		}
	}
	if left := keys(t, m, "queue/"); !slices.Equal(left, []string{good.key()}) {
		t.Errorf("left: %v", left)
	}
}

// TestMisplaced reads records that hold what belongs under another key.
func TestMisplaced(t *testing.T) {
	db, m := newDB(t)
	for _, tc := range []struct {
		key, value string
		read       func() error
	}{
		{"rules/1", `{"number":9}`, func() error { _, _, err := db.Rule(testCtx, 1); return err }},
		{"people/42", `{"github_user_id":43}`, func() error { _, _, err := db.Person(testCtx, 42); return err }},
		{"people_repos/42/100", `{"repository_id":101}`, func() error { _, _, err := db.PersonRepo(testCtx, 42, 100); return err }},
	} {
		if _, err := m.Put(testCtx, store.Record{Key: tc.key, Value: []byte(tc.value)}); err != nil {
			t.Fatal(err)
		}
		if err := tc.read(); !isDamaged(err, tc.key) {
			t.Errorf("%s: %v, want it damaged", tc.key, err)
		}
	}
}

func TestDamagedDest(t *testing.T) {
	db, m := newDB(t)
	if _, err := m.Put(testCtx, store.Record{Key: "dest/slack/C1", Value: []byte(`"damaged"`)}); err != nil {
		t.Fatal(err)
	}
	d, err := db.Dest(testCtx, "slack", "C1")
	if !isDamaged(err, "dest/slack/C1") {
		t.Fatalf("Dest = %+v, %v", d, err)
	}
	d.Holder = "copy"
	if _, err := db.SaveDest(testCtx, d, queuedAt); err != nil {
		t.Fatal(err)
	}
	if d, err = db.Dest(testCtx, "slack", "C1"); err != nil || d.Holder != "copy" {
		t.Errorf("written over: %+v, %v", d, err)
	}
}

func TestDest(t *testing.T) {
	db, m := newDB(t)
	fresh, err := db.Dest(testCtx, "slack", "T1/U1")
	if err != nil || fresh != (Dest{Delivery: "slack", Name: "T1/U1"}) {
		t.Fatalf("a destination with no record = %+v, %v", fresh, err)
	}
	held := fresh
	held.Holder, held.Until, held.After, held.Fails, held.RetryAt = "copy", queuedAt, queuedAt.Add(time.Second), 2, queuedAt.Add(time.Minute)
	saved, err := db.SaveDest(testCtx, held, queuedAt.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveDest(testCtx, held, queuedAt); !errors.Is(err, ErrConflict) {
		t.Errorf("a second first write: %v, want a conflict", err)
	}
	r, err := m.Get(testCtx, "dest/slack/T1%2FU1")
	if err != nil || !r.Expires.Equal(queuedAt.Add(time.Hour)) {
		t.Fatalf("stored %+v, %v", r, err)
	}
	if want := `{"holder":"copy","until":"2026-12-24T10:15:02.123Z","after":"2026-12-24T10:15:03.123Z","fails":2,"retry_at":"2026-12-24T10:16:02.123Z"}`; string(r.Value) != want {
		t.Errorf("stored as\n%s\nwant\n%s", r.Value, want)
	}
	if got, err := db.Dest(testCtx, "slack", "T1/U1"); err != nil || got != saved {
		t.Errorf("Dest = %+v, %v; want %+v", got, err, saved)
	}
	given := saved
	given.Holder, given.Until = "", time.Time{}
	if _, err := db.SaveDest(testCtx, given, queuedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveDest(testCtx, saved, queuedAt); !errors.Is(err, ErrConflict) {
		t.Errorf("a write with an old version: %v, want a conflict", err)
	}
}

// isDamaged says whether an error is about the damaged record with the key.
func isDamaged(err error, key string) bool {
	d, ok := errors.AsType[*DamagedError](err)
	return ok && d.Key == key
}

func TestShown(t *testing.T) {
	db, m := newDB(t)
	none, err := db.Shown(testCtx, pr5, "slack", "C1")
	if err != nil || none.Stored() || !reflect.DeepEqual(none, Shown{PR: pr5, Delivery: "slack", Destination: "C1"}) {
		t.Fatalf("nothing shown = %+v, %v", none, err)
	}
	if _, err := db.SaveShown(testCtx, none); err == nil {
		t.Error("SaveShown took a record with no life")
	}
	s := none
	s.Life, s.Told, s.State, s.Rule, s.Notes = "x", []string{PostKey}, PostOpen, 3, map[string]string{"post": "C1/1"}
	saved := mustSaveShown(t, db, s)
	if _, err := db.SaveShown(testCtx, s); !errors.Is(err, ErrConflict) {
		t.Errorf("a second first write: %v, want a conflict", err)
	}
	person := mustSaveShown(t, db, Shown{PR: pr5, Delivery: "slack", Destination: "T1/U1", Life: "x", Told: []string{"merged"}})
	mustSaveShown(t, db, Shown{PR: pr15, Delivery: "slack", Destination: "C1", Life: "x"})
	if got, err := db.Shown(testCtx, pr5, "slack", "C1"); err != nil || !reflect.DeepEqual(got, saved) {
		t.Errorf("Shown = %+v, %v; want %+v", got, err, saved)
	}
	if got, err := db.ShownOf(testCtx, pr5); err != nil || !reflect.DeepEqual(got, []Shown{saved, person}) {
		t.Errorf("ShownOf = %+v, %v", got, err)
	}
	const odd = "shown/7/100/5/slack/%431"
	if _, err := m.Put(testCtx, store.Record{Key: odd, Value: []byte("{}")}); err != nil {
		t.Fatal(err)
	}
	if got, err := db.ShownOf(testCtx, pr5); !isDamaged(err, odd) {
		t.Errorf("ShownOf beside a key that PullCue does not write = %+v, %v", got, err)
	}
	next := saved
	next.State = PostUnknown
	mustSaveShown(t, db, next)
	if _, err := db.SaveShown(testCtx, saved); !errors.Is(err, ErrConflict) {
		t.Errorf("a write with an old version: %v, want a conflict", err)
	}
	if err := db.DeleteShown(testCtx, saved); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveShown(testCtx, next); !errors.Is(err, ErrConflict) {
		t.Errorf("a write of one that has gone: %v, want a conflict", err)
	}
}

func TestKept(t *testing.T) {
	db, _ := newDB(t)
	check := Unmatched{Installation: 7, Repository: 100, Commit: "aaa", Happened: closed}
	run := check
	run.Run = &FailedRun{ID: 77, Workflow: "Deploy", Branch: "main", Commit: "aaa", StartedAt: closed}
	later := check
	later.Happened = closed.Add(time.Hour)
	other := check
	other.Commit = "aaab"
	for _, u := range []Unmatched{check, run, later, other} {
		if err := db.Keep(testCtx, u, closed); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Keep(testCtx, Unmatched{Installation: 7, Repository: 100}, closed); err == nil {
		t.Error("Keep took a failure with no commit")
	}
	if got, err := db.Kept(testCtx, 7, 100, "aaa"); err != nil || !reflect.DeepEqual(got, []Unmatched{check, run}) {
		t.Errorf("Kept = %+v, %v; want the first check and the run", got, err)
	}
}

// writesBetween is a store in which a worker writes a shown record just after
// those of its pull request were listed.
type writesBetween struct {
	*store.Memory
	write store.Record
}

func (w *writesBetween) List(ctx context.Context, prefix string) ([]store.Record, error) {
	recs, err := w.Memory.List(ctx, prefix)
	if r := w.write; r.Key != "" && strings.HasPrefix(r.Key, prefix) {
		w.write = store.Record{}
		if _, err := w.Create(ctx, r); err != nil {
			return nil, err
		}
	}
	return recs, err
}

func TestSweepShownWrittenMeanwhile(t *testing.T) {
	m := store.NewMemory()
	at := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	if _, err := m.Create(testCtx, store.Record{Key: "prs/7/100/5", Value: []byte("{}"), Expires: at}); err != nil {
		t.Fatal(err)
	}
	db := New(&writesBetween{Memory: m, write: store.Record{Key: "shown/7/100/5/slack/C1", Value: []byte("{}")}})
	if err := db.Sweep(testCtx, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if left := keys(t, m, ""); len(left) != 0 {
		t.Errorf("left after the sweep: %v", left)
	}
}
