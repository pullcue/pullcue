// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

// The tests of looks run on every kind of store.
func TestLooks(t *testing.T) {
	for _, tt := range lookTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Run("memory", func(t *testing.T) { tt.run(lookFixture{t, store.NewMemory()}) })
			t.Run("file", func(t *testing.T) {
				s, err := store.Open(testCtx, "file:"+filepath.Join(t.TempDir(), "pullcue.db"), store.Options{})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = s.Close() })
				tt.run(lookFixture{t, s})
			})
		})
	}
}

func TestFirestoreLooks(t *testing.T) {
	if os.Getenv(store.EmulatorVariable) == "" {
		t.Skip(store.EmulatorVariable + " is not set")
	}
	for _, tt := range lookTests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := store.Open(testCtx, fmt.Sprintf("firestore://looks-%d", time.Now().UnixNano()), store.Options{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			tt.run(lookFixture{t, s})
		})
	}
}

var lookTests = []struct {
	name string
	run  func(lookFixture)
}{
	{"adding", testLookAdding},
	{"what the last look covered", testLookCovered},
	{"claiming", testLookClaiming},
	{"the mark", testLookMark},
	{"failing", testLookFailing},
	{"ending", testLookEnding},
	{"deleting", testLookDeleting},
	{"sweeping", testLookSweeping},
}

// lookFixture is a store with the record of one repository, 7/100.
type lookFixture struct {
	*testing.T
	s store.Store
}

// at is a time some minutes after the first missed webhook of most tests.
func at(minutes int) time.Time { return linked.Add(time.Duration(minutes) * time.Minute) }

func (f lookFixture) db() *DB { return New(f.s) }

// add adds webhooks missed at some minutes, and checks whether they changed
// anything.
func (f lookFixture) add(now time.Time, want bool, missed ...int) {
	f.Helper()
	var times []time.Time
	for _, m := range missed {
		times = append(times, at(m).In(abroad))
	}
	if added, err := f.db().AddMissed(testCtx, 7, 100, times, now.In(abroad)); err != nil || added != want {
		f.Errorf("AddMissed %v = %v, %v; want %v", missed, added, err, want)
	}
}

// stored reads the record, without its version.
func (f lookFixture) stored() Look {
	f.Helper()
	l, err := f.db().look(testCtx, 7, 100)
	if err != nil {
		f.Fatal(err)
	}
	if l.version == "" {
		f.Fatal("there is no record")
	}
	l.version = ""
	return l
}

// is checks the record, and that it expires only if it was looked at.
func (f lookFixture) is(want Look) {
	f.Helper()
	want.Installation, want.Repository, want.version = 7, 100, ""
	if got := f.stored(); !reflect.DeepEqual(got, want) {
		f.Errorf("the record is\n%+v\nwant\n%+v", got, want)
	}
	r, err := f.s.Get(testCtx, "looks/7/100")
	if err != nil {
		f.Fatal(err)
	}
	var expires time.Time
	if want.FirstMissed.IsZero() {
		expires = want.LookedAt.Add(4 * 24 * time.Hour)
	}
	if !r.Expires.Equal(expires) {
		f.Errorf("it expires %v, want %v", r.Expires, expires)
	}
}

// waiting gives the repositories that Looks lists.
func (f lookFixture) waiting() []Look {
	f.Helper()
	looks, damaged, err := f.db().Looks(testCtx)
	if err != nil || len(damaged) > 0 {
		f.Fatalf("Looks: damaged %v, %v", damaged, err)
	}
	return looks
}

// claim claims the look for a copy, and checks whether it could.
func (f lookFixture) claim(holder string, now time.Time, want bool) Look {
	f.Helper()
	looks := f.waiting()
	if len(looks) != 1 {
		f.Fatalf("%d repositories wait, want 1", len(looks))
	}
	l, claimed, err := f.db().ClaimLook(testCtx, looks[0], holder, now.In(abroad))
	if err != nil || claimed != want {
		f.Fatalf("ClaimLook for %s at %v = %v, %v; want %v", holder, now, claimed, err, want)
	}
	return l
}

func (f lookFixture) move(l Look, mark time.Time, want bool) Look {
	f.Helper()
	l, current, err := f.db().MoveLookMark(testCtx, l, mark.In(abroad))
	if err != nil || current != want {
		f.Fatalf("MoveLookMark = %v, %v; want %v", current, err, want)
	}
	return l
}

func (f lookFixture) fail(l Look, pr int, retryAt time.Time) {
	f.Helper()
	if err := f.db().FailLook(testCtx, l, pr, retryAt.In(abroad)); err != nil {
		f.Fatal(err)
	}
}

func (f lookFixture) end(l Look, began time.Time, want bool) {
	f.Helper()
	if ended, err := f.db().EndLook(testCtx, l, began.In(abroad)); err != nil || ended != want {
		f.Errorf("EndLook = %v, %v; want %v", ended, err, want)
	}
}

func testLookAdding(f lookFixture) {
	f.add(at(30), false)
	if got := keys(f.T, f.s, ""); len(got) != 0 {
		f.Errorf("adding nothing made %v", got)
	}
	f.add(at(30), true, 5, 0, 10)
	want := Look{FirstMissed: at(0), NewestMissed: at(10), Mark: at(-60), WaitingSince: at(30), Count: 1, AddedAt: at(30)}
	f.is(want)

	// What the record has already, and what lies between, changes nothing.
	f.add(at(31), false, 0, 7, 10)
	f.is(want)

	f.add(at(32), true, 5, 11)
	want.NewestMissed, want.Count, want.AddedAt = at(11), 2, at(32)
	f.is(want)

	f.add(at(33), true, -5)
	want.FirstMissed, want.Mark, want.Count, want.AddedAt = at(-5), at(-65), 3, at(33)
	f.is(want)

	if got := f.waiting(); len(got) != 1 || got[0].Installation != 7 || got[0].Repository != 100 || !got[0].WaitingSince.Equal(at(30)) {
		f.Errorf("Looks = %+v", got)
	}
}

func testLookCovered(f lookFixture) {
	f.add(at(30), true, 0)
	f.end(f.claim("a", at(30), true), at(30), true)
	looked := Look{Count: 1, LookedAt: at(30), AddedAt: at(30)}
	f.is(looked)
	if got := f.waiting(); len(got) != 0 {
		f.Errorf("Looks = %+v, want none", got)
	}

	// A later pass reads the same stretch of the log again.
	f.add(at(45), false, 0, 28)
	f.is(looked)

	// The record starts again from the first webhook that the look did not cover.
	f.add(at(300), true, 0, 28, 29, 290)
	want := Look{FirstMissed: at(29), NewestMissed: at(290), Mark: at(-31), WaitingSince: at(300), Count: 2, LookedAt: at(30), AddedAt: at(300)}
	f.is(want)

	// The rule holds while the record waits too.
	f.add(at(301), false, 0, 28)
	f.is(want)
	f.end(f.claim("a", at(302), true), at(302), true)

	// The sweep can be late, so a look that began more than 4 days ago covers
	// nothing.
	const days4 = 4 * 24 * 60
	f.add(at(302+days4), false, 0)
	f.add(at(303+days4), true, 0)
}

func testLookClaiming(f lookFixture) {
	f.add(at(10), true, 0, 9)
	added := Look{FirstMissed: at(0), NewestMissed: at(9), Mark: at(-60), WaitingSince: at(10), Count: 1, AddedAt: at(10)}

	// Not before a minute after the newest missed webhook.
	f.claim("a", at(10), false)
	f.is(added)
	first := f.claim("a", at(11), true)
	held := added
	held.Holder, held.ClaimedAt = "a", at(11)
	f.is(held)

	// Renewed, it is the copy's for another 3 minutes.
	f.claim("b", at(13), false)
	if err := f.db().RenewLook(testCtx, first, at(13).In(abroad)); err != nil {
		f.Fatal(err)
	}
	f.claim("b", at(16).Add(-time.Second), false)
	held.ClaimedAt = at(13)
	f.is(held)

	// After that another takes it over, and nothing that the first writes counts.
	second := f.claim("b", at(16), true)
	held.Holder, held.ClaimedAt = "b", at(16)
	for name, write := range lookWrites(f, first) {
		if err := write(); !errors.Is(err, ErrConflict) {
			f.Errorf("%s after the claim was lost = %v, want a conflict", name, err)
		}
	}
	f.is(held)

	// Given up, it can be taken at once.
	if err := f.db().ReleaseLook(testCtx, second, time.Time{}); err != nil {
		f.Fatal(err)
	}
	f.is(added)
	for name, write := range lookWrites(f, Look{Installation: 7, Repository: 100}) {
		if err := write(); !errors.Is(err, ErrConflict) {
			f.Errorf("%s with no claim = %v, want a conflict", name, err)
		}
	}
	f.is(added)
	third := f.claim("c", at(16), true)

	// A copy that starts again has another ID. The same copy need not wait for its
	// own claim.
	f.claim("c2", at(17), false)
	f.claim("c", at(17), true)

	if err := f.db().ReleaseLook(testCtx, third, at(30).In(abroad)); err != nil {
		f.Fatal(err)
	}
	f.claim("a", at(30).Add(-time.Second), false)
	f.claim("a", at(30), true)
}

// lookWrites are the writes that need a claim.
func lookWrites(f lookFixture, l Look) map[string]func() error {
	db := f.db()
	return map[string]func() error{
		"RenewLook":    func() error { return db.RenewLook(testCtx, l, at(500)) },
		"MoveLookMark": func() error { _, _, err := db.MoveLookMark(testCtx, l, at(500)); return err },
		"LeaveOutPR":   func() error { _, err := db.LeaveOutPR(testCtx, l); return err },
		"FailLook":     func() error { return db.FailLook(testCtx, l, 5, at(500)) },
		"ReleaseLook":  func() error { return db.ReleaseLook(testCtx, l, at(500)) },
		"EndLook":      func() error { _, err := db.EndLook(testCtx, l, at(500)); return err },
	}
}

func testLookMark(f lookFixture) {
	f.add(at(10), true, 0)
	l := f.claim("a", at(10), true)
	l = f.move(l, at(-20), true)
	if got := f.stored(); !got.Mark.Equal(at(-20)) || !l.Mark.Equal(at(-20)) {
		f.Errorf("the mark is %v and was given as %v, want %v", got.Mark, l.Mark, at(-20))
	}
	l = f.move(l, at(-30), true)
	if got := f.stored(); !got.Mark.Equal(at(-20)) {
		f.Errorf("the mark went back to %v", got.Mark)
	}

	// An addition sets it back to an hour before the earliest webhook that it adds,
	// and no further than it was.
	f.add(at(45), true, 35, 40)
	if got := f.stored(); !got.Mark.Equal(at(-25)) || !got.FirstMissed.Equal(at(0)) {
		f.Errorf("after an addition %+v, want the mark at %v", got, at(-25))
	}
	before := f.stored()
	// The look noted the count from before the addition, and so do its later writes.
	for range 2 {
		l = f.move(l, at(30), false)
	}
	f.is(before)

	if err := f.db().ReleaseLook(testCtx, l, time.Time{}); err != nil {
		f.Fatal(err)
	}
	f.add(at(110), true, 100)
	if got := f.stored(); !got.Mark.Equal(at(-25)) {
		f.Errorf("the mark is %v after a much later webhook, want it to stay at %v", got.Mark, at(-25))
	}
	f.move(f.claim("a", at(110), true), at(70), true)
}

func testLookFailing(f lookFixture) {
	f.add(at(10), true, 0)
	want := Look{FirstMissed: at(0), NewestMissed: at(0), Mark: at(-60), WaitingSince: at(10), Count: 1, AddedAt: at(10)}
	// A list that fails, a pull request twice, the list once more, and another pull
	// request.
	for i, tt := range []struct{ pr, failedPR, prFails int }{{0, 0, 0}, {5, 5, 1}, {5, 5, 2}, {0, 5, 2}, {6, 6, 1}} {
		now := at(10 + 10*i)
		f.fail(f.claim("a", now, true), tt.pr, now.Add(5*time.Minute))
		want.Fails, want.FailedPR, want.PRFails, want.RetryAt = i+1, tt.failedPR, tt.prFails, now.Add(5*time.Minute)
		f.is(want)
		f.claim("a", now.Add(5*time.Minute-time.Second), false)
	}

	// The count starts again when the mark moves, and only then.
	l := f.claim("a", at(100), true)
	if l = f.move(l, at(-60), true); l.Fails != 5 {
		f.Errorf("%d failures after a mark that did not move, want 5", l.Fails)
	}
	if l = f.move(l, at(-50), true); l.Fails != 0 || l.FailedPR != 6 || l.PRFails != 1 {
		f.Errorf("after the mark moved %+v, want no failures but the pull request's", l)
	}
	f.fail(l, 6, at(101))
	want.Mark, want.Fails, want.PRFails, want.RetryAt = at(-50), 1, 2, at(101)
	f.is(want)

	// And when a pull request is left out. An addition meanwhile changes neither
	// that nor what a failure writes.
	l = f.claim("a", at(110), true)
	f.add(at(110), true, 105)
	l, err := f.db().LeaveOutPR(testCtx, l)
	if err != nil {
		f.Fatal(err)
	}
	if l.Fails != 0 || l.FailedPR != 0 || l.PRFails != 0 {
		f.Errorf("after a pull request was left out %+v, want no failures", l)
	}
	f.move(l, at(0), false)
	f.fail(l, 7, at(111))
	want.NewestMissed, want.Count, want.AddedAt = at(105), 2, at(110)
	want.Fails, want.FailedPR, want.PRFails, want.RetryAt = 1, 7, 1, at(111)
	f.is(want)
}

func testLookEnding(f lookFixture) {
	f.add(at(10), true, 0)
	f.fail(f.claim("a", at(10), true), 5, at(11))
	l := f.move(f.claim("a", at(20), true), at(-20), true)

	// A pass adds something while the look runs, so the record goes on waiting, with
	// nothing changed but the claim.
	f.add(at(25), true, 24)
	want := f.stored()
	want.Holder, want.ClaimedAt = "", time.Time{}
	f.end(l, at(20), false)
	f.is(want)

	// Nothing but the count and the times of the look and the addition stay. A look
	// that is given up ends in the same way.
	f.end(f.claim("b", at(30), true), at(30), true)
	f.is(Look{Count: 2, LookedAt: at(30), AddedAt: at(25)})
	f.add(at(45), false, 0, 24)
}

func testLookDeleting(f lookFixture) {
	db := f.db()
	add := func(inst InstallationID, repo RepositoryID) {
		f.Helper()
		if _, err := db.AddMissed(testCtx, inst, repo, []time.Time{at(0)}, at(10)); err != nil {
			f.Fatal(err)
		}
	}
	are := func(want ...string) {
		f.Helper()
		if got := keys(f.T, f.s, ""); !slices.Equal(got, want) {
			f.Errorf("left %v, want %v", got, want)
		}
	}
	add(7, 100)
	l := f.claim("a", at(10), true)
	add(7, 1000)
	add(70, 100)
	if err := db.DeleteRepository(testCtx, 7, 100); err != nil {
		f.Fatal(err)
	}
	are("looks/7/1000", "looks/70/100")
	// The look in flight does not bring the record back.
	for name, write := range lookWrites(f, l) {
		if err := write(); !errors.Is(err, ErrConflict) {
			f.Errorf("%s after the record was deleted = %v, want a conflict", name, err)
		}
	}
	are("looks/7/1000", "looks/70/100")
	add(7, 100)
	if err := db.DeleteInstallation(testCtx, 7); err != nil {
		f.Fatal(err)
	}
	are("looks/70/100")
}

func testLookSweeping(f lookFixture) {
	const day = 24 * 60
	sweep := func(now time.Time, left int) {
		f.Helper()
		if err := f.db().Sweep(testCtx, now); err != nil {
			f.Fatal(err)
		}
		if got := keys(f.T, f.s, "looks/"); len(got) != left {
			f.Errorf("a sweep at %v left %v, want %d", now, got, left)
		}
	}
	f.add(at(10), true, 0)
	sweep(at(100*day), 1)
	f.end(f.claim("a", at(20), true), at(20), true)
	sweep(at(20+4*day), 1)

	// It starts again between the sweep's listing and its turn.
	f.add(at(3*day), true, 3*day-1)
	if err := f.db().sweepLook(testCtx, "looks/7/100", at(100*day)); err != nil {
		f.Fatal(err)
	}
	sweep(at(100*day), 1)

	f.end(f.claim("a", at(3*day+1), true), at(3*day+1), true)
	sweep(at(7*day+2), 0)
	if err := f.db().sweepLook(testCtx, "looks/7/100", at(100*day)); err != nil {
		f.Errorf("sweeping a record that has gone: %v", err)
	}
}

// The sweep reads the record again. The state of a link goes first here, and the
// repository misses a webhook then.
func TestSweepLookStartedAgain(t *testing.T) {
	m := &onDelete{Memory: store.NewMemory(), before: func(string) {}}
	f := lookFixture{t, m}
	f.add(at(10), true, 0)
	f.end(f.claim("a", at(10), true), at(10), true)
	if _, err := f.db().ClaimLinkState(testCtx, "state-1", at(10)); err != nil {
		t.Fatal(err)
	}
	const later = 5 * 24 * 60
	m.before = func(key string) {
		if key != "link_states/state-1" {
			t.Errorf("deleted %s", key)
			return
		}
		f.add(at(later), true, later-1)
	}
	if err := f.db().Sweep(testCtx, at(later)); err != nil {
		t.Fatal(err)
	}
	if got := f.waiting(); len(got) != 1 {
		t.Errorf("%d repositories wait after the sweep, want 1", len(got))
	}
}

// lateStore calls a function before one write, which then loses the race.
type lateStore struct {
	*store.Memory
	before func()
}

func (s *lateStore) race() {
	if f := s.before; f != nil {
		s.before = nil
		f()
	}
}

func (s *lateStore) Put(ctx context.Context, r store.Record) (store.Version, error) {
	s.race()
	return s.Memory.Put(ctx, r)
}

func (s *lateStore) Create(ctx context.Context, r store.Record) (store.Version, error) {
	s.race()
	return s.Memory.Create(ctx, r)
}

// Each write that loses against another judges the record again as it is then.
func TestLookWritesThatLose(t *testing.T) {
	s := &lateStore{Memory: store.NewMemory()}
	f, other := lookFixture{t, s}, lookFixture{t, s.Memory}

	// Two passes add at once.
	s.before = func() { other.add(at(10), true, 5) }
	f.add(at(10), true, 0)
	if got := f.stored(); !got.FirstMissed.Equal(at(0)) || !got.NewestMissed.Equal(at(5)) || got.Count != 2 {
		t.Errorf("after two additions at once %+v", got)
	}
	s.before = func() { other.add(at(10), true, -1) }
	f.add(at(10), false, -1)

	// Two copies claim at once.
	s.before = func() { other.claim("b", at(10), true) }
	f.claim("a", at(10), false)

	// A webhook is added between the read and the claim, and the look has to wait
	// for it.
	if err := f.db().ReleaseLook(testCtx, Look{Installation: 7, Repository: 100, Holder: "b"}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	s.before = func() { other.add(at(11), true, 10) }
	f.claim("a", at(11), false)
	// One that it need not wait for is in the count that it notes.
	s.before = func() { other.add(at(20), true, 15) }
	l := f.claim("a", at(20), true)
	if l.Count != f.stored().Count {
		t.Errorf("noted the count %d, want %d", l.Count, f.stored().Count)
	}

	// A renewal between the read and the write does not stop the mark, and an
	// addition does.
	s.before = func() {
		if err := other.db().RenewLook(testCtx, l, at(21)); err != nil {
			t.Error(err)
		}
	}
	l = f.move(l, at(-10), true)
	if got := f.stored(); !got.Mark.Equal(at(-10)) || !got.ClaimedAt.Equal(at(21)) {
		t.Errorf("after a renewal and a mark at once %+v, want both", got)
	}
	s.before = func() { other.add(at(25), true, 24) }
	l = f.move(l, at(0), false)
	if got := f.stored(); !got.Mark.Equal(at(-36)) {
		t.Errorf("the mark is %v, want it an hour before the addition", got.Mark)
	}

	// An addition while the look ends leaves the record waiting.
	if err := f.db().ReleaseLook(testCtx, l, time.Time{}); err != nil {
		t.Fatal(err)
	}
	l = f.claim("a", at(30), true)
	s.before = func() { other.add(at(31), true, 29) }
	f.end(l, at(30), false)
	if got := f.waiting(); len(got) != 1 || got[0].Holder != "" {
		t.Errorf("after an addition at the end %+v, want it to wait, with no claim", got)
	}
}

// A record that is deleted between the read and the write of a look stays away.
func TestLookWritesAsTheRecordGoes(t *testing.T) {
	for name := range lookWrites(lookFixture{t, nil}, Look{}) {
		s := &lateStore{Memory: store.NewMemory()}
		f := lookFixture{t, s}
		f.add(at(10), true, 0)
		write := lookWrites(f, f.claim("a", at(10), true))[name]
		s.before = func() {
			if err := f.db().DeleteRepository(testCtx, 7, 100); err != nil {
				t.Error(err)
			}
		}
		if err := write(); !errors.Is(err, ErrConflict) {
			t.Errorf("%s of a record that is being deleted = %v, want a conflict", name, err)
		}
		if got := keys(t, s, ""); len(got) != 0 {
			t.Errorf("%s left %v", name, got)
		}
	}
}

func TestLookStored(t *testing.T) {
	db, m := newDB(t)
	f := lookFixture{t, m}
	f.add(at(10), true, 0, 5)
	f.end(f.claim("a", at(10), true), at(10), true)
	f.add(at(70), true, 60, 65)
	f.fail(f.claim("a", at(70), true), 5, at(71))
	f.claim("b", at(72), true)
	is := func(want string) {
		t.Helper()
		r, err := m.Get(testCtx, "looks/7/100")
		if err != nil || string(r.Value) != want {
			t.Errorf("stored as\n%s, %v\nwant\n%s", r.Value, err, want)
		}
	}
	is(`{"installation_id":7,"repository_id":100,"first_missed":"2026-12-17T11:00:00Z","newest_missed":"2026-12-17T11:05:00Z",` +
		`"mark":"2026-12-17T10:00:00Z","waiting_since":"2026-12-17T11:10:00Z","retry_at":"2026-12-17T11:11:00Z","fails":1,"failed_pr":5,"pr_fails":1,` +
		`"holder":"b","claimed_at":"2026-12-17T11:12:00Z","count":2,"looked_at":"2026-12-17T10:10:00Z","added_at":"2026-12-17T11:10:00Z"}`)
	if _, err := db.EndLook(testCtx, Look{Installation: 7, Repository: 100, Holder: "b", Count: 2}, at(72)); err != nil {
		t.Fatal(err)
	}
	is(`{"installation_id":7,"repository_id":100,"count":2,"looked_at":"2026-12-17T11:12:00Z","added_at":"2026-12-17T11:10:00Z"}`)
}

func TestLookRefusals(t *testing.T) {
	db, m := newDB(t)
	for _, ids := range [][2]int64{{0, 100}, {7, 0}} {
		if _, err := db.AddMissed(testCtx, InstallationID(ids[0]), RepositoryID(ids[1]), []time.Time{linked}, linked); err == nil {
			t.Errorf("AddMissed took %v", ids)
		}
	}
	f := lookFixture{t, m}
	f.add(at(10), true, 0)
	if _, _, err := db.ClaimLook(testCtx, f.waiting()[0], "", at(10)); err == nil {
		t.Error("ClaimLook took a claim with no holder")
	}
	if _, _, err := db.ClaimLook(testCtx, f.stored(), "a", at(10)); err == nil {
		t.Error("ClaimLook took a record that was not read")
	}
}

// A damaged record does not hold up the others, and the next addition repairs it.
func TestLookDamaged(t *testing.T) {
	db, m := newDB(t)
	f := lookFixture{t, m}
	f.add(at(10), true, 0)
	l := f.claim("a", at(10), true)
	if _, err := db.AddMissed(testCtx, 7, 200, []time.Time{at(0)}, at(10)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Put(testCtx, store.Record{Key: "looks/7/100", Value: []byte(`[]`)}); err != nil {
		t.Fatal(err)
	}
	looks, damaged, err := db.Looks(testCtx)
	if err != nil || len(looks) != 1 || looks[0].Repository != 200 || len(damaged) != 1 || damaged[0].Key != "looks/7/100" {
		t.Errorf("Looks = %+v, %v, %v; want the other, and the damaged one apart", looks, damaged, err)
	}
	if err := db.RenewLook(testCtx, l, at(11)); !isDamaged(err, "looks/7/100") {
		t.Errorf("RenewLook = %v, want a damaged record", err)
	}
	f.add(at(20), true, 15)
	f.is(Look{FirstMissed: at(15), NewestMissed: at(15), Mark: at(-45), WaitingSince: at(20), Count: 1, AddedAt: at(20)})
}
