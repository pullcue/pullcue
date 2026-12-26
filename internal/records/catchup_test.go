package records

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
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
	if _, err := db.FirstRetry(testCtx, "guid-1", linked, linked, linked.Add(96*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimLateNotice(testCtx, 1, linked, linked, linked.Add(96*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimLatePost(testCtx, chat.Channel{ID: "C1"}, linked, linked, linked.Add(96*time.Hour)); err != nil {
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
	mustSavePR(t, db, samplePR(pr5))
	mustSaveShown(t, db, Shown{PR: pr5, Delivery: "slack", Destination: "C1", Life: "x"})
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
		under := slices.ContainsFunc(expiringPrefixes(), func(p string) bool { return strings.HasPrefix(r.Key, p) })
		switch {
		case !r.Expires.IsZero() && !under:
			t.Errorf("%s expires but is under no prefix the sweep reads", r.Key)
		case strings.HasPrefix(r.Key, "shown/7/100/5/"):
			// It goes with its pull request.
			expiring = append(expiring, r.Key)
		case r.Expires.IsZero():
			kept = append(kept, r.Key)
		default:
			expiring = append(expiring, r.Key)
		}
	}
	if len(expiring) != 14 {
		t.Errorf("records that go %v, want 14", expiring)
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

func TestRetryNotFound(t *testing.T) {
	db, m := newDB(t)
	// An early build wrote only the time it first asked.
	if _, err := m.Create(testCtx, store.Record{Key: "retries/early", Value: []byte(`{"first_asked":"2026-12-17T10:00:00Z"}`)}); err != nil {
		t.Fatal(err)
	}
	for _, guid := range []string{"never-asked", "early", ""} {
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

func TestLateNotice(t *testing.T) {
	db, m := newDB(t)
	expires := linked.Add(96 * time.Hour)
	claim := func(want bool) {
		t.Helper()
		if got, err := db.ClaimLateNotice(testCtx, 42, linked, linked, expires); err != nil || got != want {
			t.Errorf("ClaimLateNotice = %v, %v; want %v", got, err, want)
		}
	}
	claimed := func(want bool) {
		t.Helper()
		if got, err := db.LateNotice(testCtx, 42); err != nil || got != want {
			t.Errorf("LateNotice = %v, %v; want %v", got, err, want)
		}
	}
	claimed(false)
	claim(true)
	claimed(true)
	claim(false)
	if got, err := db.ClaimLateNotice(testCtx, 43, linked, linked, expires); err != nil || !got {
		t.Errorf("another person's ClaimLateNotice = %v, %v; want true", got, err)
	}
	if r, err := m.Get(testCtx, "late/42"); err != nil || !r.Expires.Equal(expires) {
		t.Errorf("record %+v, %v; want it to expire %v", r, err, expires)
	}
	if err := db.ReleaseLateNotice(testCtx, 42); err != nil {
		t.Fatal(err)
	}
	claimed(false)
	claim(true)
	if _, err := db.ClaimLateNotice(testCtx, 0, linked, linked, expires); err == nil {
		t.Error("ClaimLateNotice took no account")
	}
}

// A late notice counts for what was missed before it was claimed, and not for a
// later outage, whatever its expiry.
func TestALateNoticeIsForOneOutage(t *testing.T) {
	db, m := newDB(t)
	life := 96 * time.Hour
	second := linked.Add(10 * time.Hour)
	for _, tt := range []struct {
		name      string
		from, now time.Time
		want      bool
	}{
		{"the first", linked.Add(-time.Hour), linked, true},
		{"missed in the same outage", linked.Add(-time.Minute), linked.Add(time.Second), false},
		{"missed as it was claimed", linked, linked.Add(time.Hour), false},
		{"missed in a second outage", linked.Add(time.Second), second, true},
		{"missed in the second outage too", linked.Add(time.Hour), second, false},
		{"missed in the first and only now delivered", linked.Add(-time.Hour), second.Add(time.Hour), false},
	} {
		if got, err := db.ClaimLateNotice(testCtx, 42, tt.from, tt.now, tt.now.Add(life)); err != nil || got != tt.want {
			t.Errorf("%s: ClaimLateNotice = %v, %v; want %v", tt.name, got, err, tt.want)
		}
	}
	if r, err := m.Get(testCtx, "late/42"); err != nil || !r.Expires.Equal(second.Add(life)) {
		t.Errorf("record %+v, %v; want it to expire %v", r, err, second.Add(life))
	}
}

// beforePut runs f once, just before the first Put.
type beforePut struct {
	store.Store
	f func()
}

func (s *beforePut) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if f := s.f; f != nil {
		s.f = nil
		f()
	}
	return s.Store.Put(ctx, r)
}

// The late notice of an earlier outage can be swept, or claimed by another
// webhook, while it is being claimed afresh.
func TestAnOldLateNoticeThatChanges(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*store.Memory) error
		want   bool
	}{
		{"swept", func(m *store.Memory) error { return m.Delete(testCtx, "late/42") }, true},
		{"claimed", func(m *store.Memory) error {
			got, err := New(m).ClaimLateNotice(testCtx, 42, linked, linked, linked.Add(time.Hour))
			if !got {
				t.Error("the other webhook did not claim it")
			}
			return err
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := store.NewMemory()
			s := &beforePut{Store: m, f: func() {
				if err := tt.change(m); err != nil {
					t.Error(err)
				}
			}}
			db := New(s)
			if got, err := db.ClaimLateNotice(testCtx, 42, linked.Add(-3*time.Hour), linked.Add(-2*time.Hour), linked.Add(-time.Hour)); err != nil || !got {
				t.Fatalf("first claim = %v, %v", got, err)
			}
			if got, err := db.ClaimLateNotice(testCtx, 42, linked, linked, linked.Add(time.Hour)); err != nil || got != tt.want {
				t.Errorf("ClaimLateNotice = %v, %v; want %v", got, err, tt.want)
			}
			if s.f != nil {
				t.Error("nothing was put, so nothing was tested")
			}
		})
	}
}

func TestLatePost(t *testing.T) {
	db, _ := newDB(t)
	c, expires := chat.Channel{ID: "C1"}, linked.Add(time.Hour)
	claim := func(c chat.Channel, from time.Time, want bool) {
		t.Helper()
		if got, err := db.ClaimLatePost(testCtx, c, from, linked, expires); err != nil || got != want {
			t.Errorf("ClaimLatePost in %s from %v = %v, %v; want %v", c.ID, from, got, err, want)
		}
	}
	claim(c, linked, true)
	claim(c, linked, false)
	claim(chat.Channel{ID: "C2"}, linked, true)
	if err := db.ReleaseLatePost(testCtx, c); err != nil {
		t.Fatal(err)
	}
	claim(c, linked, true)
	claim(c, linked.Add(time.Minute), true)
	if _, err := db.ClaimLatePost(testCtx, chat.Channel{}, linked, linked, expires); err == nil {
		t.Error("ClaimLatePost took no channel")
	}
}
