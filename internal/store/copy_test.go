// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// copyRecords are the records the copy tests start from.
func copyRecords() []Record {
	exp := time.Date(2027, 1, 2, 3, 4, 5, 678901000, time.UTC)
	return []Record{
		{Key: "catchup", Value: json.RawMessage(`{"read_to":"2026-12-18T00:00:00Z"}`)},
		{Key: "links_by_chat/T1/U%40x/42", Value: json.RawMessage(`{}`)},
		{Key: "prs/1/2/3", Value: json.RawMessage(`{"number": 3}`), Expires: exp},
		{Key: "rule_counter", Value: json.RawMessage(`1`)},
		{Key: "rules/1", Value: json.RawMessage(`"abc"`)},
	}
}

// testCopy copies the records from one new store to another, twice, and
// checks what arrived.
func testCopy(t *testing.T, from, to Store) {
	t.Helper()
	ctx := context.Background()
	want := copyRecords()
	for _, r := range want {
		mustPut(t, from, r)
	}
	copied, present, err := Copy(ctx, from, to)
	if err != nil || copied != len(want) || present != 0 {
		t.Fatalf("Copy: %d copied, %d present, %v; want %d, 0", copied, present, err, len(want))
	}
	got := mustList(t, to, "")
	if len(got) != len(want) {
		t.Fatalf("the destination holds %d records, want %d", len(got), len(want))
	}
	for i, r := range got {
		w := want[i]
		if r.Key != w.Key || string(r.Value) != string(w.Value) || !r.Expires.Equal(w.Expires) {
			t.Errorf("record %d: %s %s %v, want %s %s %v", i, r.Key, r.Value, r.Expires, w.Key, w.Value, w.Expires)
		}
	}

	copied, present, err = Copy(ctx, from, to)
	if err != nil || copied != 0 || present != len(want) {
		t.Fatalf("second Copy: %d copied, %d present, %v; want 0, %d", copied, present, err, len(want))
	}
}

func TestCopy(t *testing.T) {
	testCopy(t, NewMemory(), NewMemory())
}

func TestCopyStopsAtAChangedRecord(t *testing.T) {
	ctx := context.Background()
	from, to := NewMemory(), NewMemory()
	for _, r := range copyRecords() {
		mustPut(t, from, r)
	}
	mustPut(t, to, Record{Key: "prs/1/2/3", Value: json.RawMessage(`{"number": 4}`)})
	copied, _, err := Copy(ctx, from, to)
	if err == nil || !strings.Contains(err.Error(), `"prs/1/2/3"`) {
		t.Fatalf("Copy: %v, want an error that names prs/1/2/3", err)
	}
	if copied != 2 {
		t.Errorf("%d copied before the stop, want 2", copied)
	}
	if r := mustGet(t, to, "prs/1/2/3"); string(r.Value) != `{"number": 4}` {
		t.Errorf("the record in the destination became %s", r.Value)
	}

	// Another expiry also stops it.
	to = NewMemory()
	mustPut(t, to, Record{Key: "prs/1/2/3", Value: json.RawMessage(`{"number": 3}`)})
	if _, _, err := Copy(ctx, from, to); err == nil {
		t.Fatal("Copy accepted a record with another expiry")
	}
}

// openTestBolt opens a new bbolt file for a test.
func openTestBolt(t *testing.T) *Bolt {
	t.Helper()
	b, err := openBolt(filepath.Join(t.TempDir(), "copy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func TestCopyFileToFirestore(t *testing.T) {
	testCopy(t, openTestBolt(t), openEmulator(t, newProject(t)))
}

func TestCopyFirestoreToFile(t *testing.T) {
	testCopy(t, openEmulator(t, newProject(t)), openTestBolt(t))
}
