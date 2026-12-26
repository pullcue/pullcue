package records

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"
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
		"queue/slack/%zz/2026-12-24T10:15:02.123Z/7/100/5/000"} {
		if got, err := parseQueueKey(bad); err == nil {
			t.Errorf("%q names %+v, want an error", bad, got)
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
