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
	{"giving up late", testLookGivenUpLate},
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
		expires = want.CoveredTo.Add(4 * 24 * time.Hour)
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

// claimOf claims the look at one of several repositories.
func (f lookFixture) claimOf(repo RepositoryID, holder string, now time.Time) Look {
	f.Helper()
	for _, l := range f.waiting() {
		if l.Repository != repo {
			continue
		}
		l, claimed, err := f.db().ClaimLook(testCtx, l, holder, now)
		if err != nil || !claimed {
			f.Fatalf("ClaimLook of %d = %v, %v", repo, claimed, err)
		}
		return l
	}
	f.Fatalf("%d does not wait", repo)
	return Look{}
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

func (f lookFixture) end(l Look, want bool) {
	f.Helper()
	if ended, err := f.db().EndLook(testCtx, l); err != nil || ended != want {
		f.Errorf("EndLook = %v, %v; want %v", ended, err, want)
	}
}

func testLookAdding(f lookFixture) {
	f.add(at(30), false)
	if added, err := f.db().AddMissed(testCtx, 7, 100, []time.Time{{}}, at(30)); added || err != nil {
		f.Errorf("AddMissed of no time = %v, %v; want nothing added", added, err)
	}
	if got := keys(f.T, f.s, ""); len(got) != 0 {
		f.Errorf("adding nothing made %v", got)
	}
	// A time that is missing does not hold back the others. It comes last here, where
	// it would otherwise be taken for the first.
	if added, err := f.db().AddMissed(testCtx, 7, 100, []time.Time{at(5), at(0), at(10), {}}, at(30)); !added || err != nil {
		f.Errorf("AddMissed = %v, %v; want it added", added, err)
	}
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
	f.add(at(30), true, 0, 20)
	f.end(f.claim("a", at(30), true), true)
	looked := Look{Count: 1, CoveredTo: at(20), AddedAt: at(30)}
	f.is(looked)
	if got := f.waiting(); len(got) != 0 {
		f.Errorf("Looks = %+v, want none", got)
	}

	// A later pass reads the same stretch of the log again.
	f.add(at(45), false, 0, 7, 20)
	f.is(looked)

	// The record starts again from the first webhook that is newer, also if that one
	// was missed before the look and no pass had added it.
	f.add(at(300), true, 0, 20, 25, 290)
	want := Look{FirstMissed: at(25), NewestMissed: at(290), Mark: at(-35), WaitingSince: at(300), Count: 2, CoveredTo: at(20), AddedAt: at(300)}
	f.is(want)

	// The rule holds while the record waits too.
	f.add(at(301), false, 0, 20)
	f.is(want)
	f.end(f.claim("a", at(302), true), true)
	f.is(Look{Count: 2, CoveredTo: at(290), AddedAt: at(300)})

	// GitHub gives times to the second, and one second newer is not covered.
	next := at(290).Add(time.Second)
	if added, err := f.db().AddMissed(testCtx, 7, 100, []time.Time{next}, at(303)); !added || err != nil {
		f.Errorf("AddMissed of a webhook a second newer = %v, %v; want it added", added, err)
	}
	f.is(Look{FirstMissed: next, NewestMissed: next, Mark: next.Add(-time.Hour), WaitingSince: at(303), Count: 3, CoveredTo: at(290), AddedAt: at(303)})
}

// PullCue stops while a repository waits, and starts days later. The record is
// given up before a pass has read the log, and the new outage still counts.
func testLookGivenUpLate(f lookFixture) {
	const day = 24 * 60
	f.add(at(10), true, 0)
	f.end(f.claim("a", at(5*day), true), true)
	// Its expiry has passed already.
	f.is(Look{Count: 1, CoveredTo: at(0), AddedAt: at(10)})
	f.add(at(5*day+1), true, 4*day, 5*day-1)
	want := Look{FirstMissed: at(4 * day), NewestMissed: at(5*day - 1), Mark: at(4*day - 60), WaitingSince: at(5*day + 1),
		Count: 2, CoveredTo: at(0), AddedAt: at(5*day + 1)}
	f.is(want)
	if err := f.db().Sweep(testCtx, at(5*day+2)); err != nil {
		f.Fatal(err)
	}
	f.is(want)

	// The sweep may come first, and leaves nothing to go by. The log has nothing from
	// before that by then.
	f.end(f.claim("a", at(10*day), true), true)
	if err := f.db().Sweep(testCtx, at(10*day)); err != nil {
		f.Fatal(err)
	}
	if got := keys(f.T, f.s, ""); len(got) != 0 {
		f.Errorf("the sweep left %v", got)
	}
	f.add(at(10*day+1), true, 9*day)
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
		"LeaveOutPR":   func() error { _, err := db.LeaveOutPR(testCtx, l, 5); return err },
		"FailLook":     func() error { return db.FailLook(testCtx, l, 5, at(500)) },
		"ReleaseLook":  func() error { return db.ReleaseLook(testCtx, l, at(500)) },
		"EndLook":      func() error { _, err := db.EndLook(testCtx, l); return err },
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
	for _, pr := range []int{6, 9, 6} {
		var err error
		if l, err = f.db().LeaveOutPR(testCtx, l, pr); err != nil {
			f.Fatal(err)
		}
	}
	if !slices.Equal(l.LeftOut, []int{6, 9}) {
		f.Errorf("left out %v, want each once", l.LeftOut)
	}
	if l.Fails != 0 || l.FailedPR != 0 || l.PRFails != 0 {
		f.Errorf("after a pull request was left out %+v, want no failures", l)
	}
	f.move(l, at(0), false)
	f.fail(l, 7, at(111))
	want.NewestMissed, want.Count, want.AddedAt = at(105), 2, at(110)
	want.Fails, want.FailedPR, want.PRFails, want.RetryAt = 1, 7, 1, at(111)
	want.LeftOut = []int{6, 9}
	f.is(want)

	// They stay left out in later looks, after an addition too, until the record is
	// marked as looked at.
	f.add(at(120), true, 115)
	l = f.claim("b", at(120), true)
	if !slices.Equal(l.LeftOut, []int{6, 9}) {
		f.Errorf("the next look leaves out %v, want the same", l.LeftOut)
	}
	f.end(l, true)
	f.is(Look{Count: 3, CoveredTo: at(115), AddedAt: at(120)})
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
	f.end(l, false)
	f.is(want)

	// Nothing but the count, the time of the addition and what was covered stay. A
	// look that is given up ends in the same way.
	f.end(f.claim("b", at(30), true), true)
	f.is(Look{Count: 2, CoveredTo: at(24), AddedAt: at(25)})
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
	has := func(inst InstallationID, repo RepositoryID, want bool) {
		f.Helper()
		var added time.Time
		if want {
			added = at(10)
		}
		if got, found, err := db.LookAddedAt(testCtx, inst, repo); found != want || !got.Equal(added) || err != nil {
			f.Errorf("LookAddedAt(%d, %d) = %v, %v, %v; want %v, %v", inst, repo, got, found, err, added, want)
		}
	}
	has(7, 100, false)
	add(7, 100)
	has(7, 100, true)
	l := f.claim("a", at(10), true)
	add(7, 1000)
	has(70, 100, false)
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
	has(7, 100, false)
	add(7, 100)
	f.end(f.claimOf(100, "a", at(10)), true)
	has(7, 100, true)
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
	f.end(f.claim("a", at(20), true), true)
	sweep(at(4*day), 1)

	// It starts again between the sweep's listing and its turn.
	f.add(at(3*day), true, 3*day-1)
	if err := f.db().sweepLook(testCtx, "looks/7/100", at(100*day)); err != nil {
		f.Fatal(err)
	}
	sweep(at(100*day), 1)

	f.end(f.claim("a", at(3*day+1), true), true)
	sweep(at(7*day-1), 1)
	sweep(at(7*day), 0)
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
	f.end(f.claim("a", at(10), true), true)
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
	f.end(l, false)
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

// brokenStore fails its writes, or its reads too.
type brokenStore struct {
	*store.Memory
	reads bool
}

var errBroken = errors.New("no answer")

func (s brokenStore) Get(ctx context.Context, key string) (store.Record, error) {
	if s.reads {
		return store.Record{}, errBroken
	}
	return s.Memory.Get(ctx, key)
}

func (s brokenStore) Put(context.Context, store.Record) (store.Version, error) {
	return "", errBroken
}

// A look goes on with the record it has when a write fails, and gives it back to
// end the look.
func TestLookKeptAfterAnError(t *testing.T) {
	db, m := newDB(t)
	f := lookFixture{t, m}
	f.add(at(10), true, 0)
	l := f.claim("a", at(10), true)
	check := func(what string, db *DB, want error) {
		t.Helper()
		if got, current, err := db.MoveLookMark(testCtx, l, at(0)); !errors.Is(err, want) || current || !reflect.DeepEqual(got, l) {
			t.Errorf("%s: MoveLookMark = %+v, %v, %v; want the look it was given", what, got, current, err)
		}
		if got, err := db.LeaveOutPR(testCtx, l, 5); !errors.Is(err, want) || !reflect.DeepEqual(got, l) {
			t.Errorf("%s: LeaveOutPR = %+v, %v; want the look it was given", what, got, err)
		}
		if ended, err := db.EndLook(testCtx, l); !errors.Is(err, want) || ended {
			t.Errorf("%s: EndLook = %v, %v; want it not ended", what, ended, err)
		}
	}
	check("a write that fails", New(brokenStore{m, false}), errBroken)
	check("a read that fails", New(brokenStore{m, true}), errBroken)
	if err := db.DeleteRepository(testCtx, 7, 100); err != nil {
		t.Fatal(err)
	}
	check("a claim that is lost", db, ErrConflict)
}

func TestLookStored(t *testing.T) {
	db, m := newDB(t)
	f := lookFixture{t, m}
	f.add(at(10), true, 0, 5)
	f.end(f.claim("a", at(10), true), true)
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
		`"holder":"b","claimed_at":"2026-12-17T11:12:00Z","count":2,"covered_to":"2026-12-17T10:05:00Z","added_at":"2026-12-17T11:10:00Z"}`)
	if _, err := db.EndLook(testCtx, Look{Installation: 7, Repository: 100, Holder: "b", Count: 2}); err != nil {
		t.Fatal(err)
	}
	is(`{"installation_id":7,"repository_id":100,"count":2,"covered_to":"2026-12-17T11:05:00Z","added_at":"2026-12-17T11:10:00Z"}`)
}

// A copy goes through its list one repository after another, so the record can have
// changed since it was listed.
func TestClaimLookFromAnOldList(t *testing.T) {
	for _, tt := range []struct {
		name string
		// meanwhile is what happens between the list and the claim.
		meanwhile func(lookFixture)
		// left is how many records there are afterwards.
		left int
	}{
		{"claimed", func(f lookFixture) { f.claim("b", at(10), true) }, 1},
		{"looked at", func(f lookFixture) { f.end(f.claim("b", at(10), true), true) }, 1},
		{"failed", func(f lookFixture) { f.fail(f.claim("b", at(10), true), 0, at(12)) }, 1},
		{"deleted", func(f lookFixture) {
			if err := f.db().DeleteRepository(testCtx, 7, 100); err != nil {
				f.Fatal(err)
			}
		}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, m := newDB(t)
			f := lookFixture{t, m}
			f.add(at(10), true, 0)
			listed := f.waiting()[0]
			tt.meanwhile(f)
			before, err := db.look(testCtx, 7, 100)
			if err != nil {
				t.Fatal(err)
			}
			if _, claimed, err := db.ClaimLook(testCtx, listed, "a", at(11)); claimed || err != nil {
				t.Errorf("ClaimLook = %v, %v; want no claim", claimed, err)
			}
			if after, err := db.look(testCtx, 7, 100); err != nil || !reflect.DeepEqual(after, before) {
				t.Errorf("the record is %+v, %v; want it as it was, %+v", after, err, before)
			}
			if got := keys(t, m, ""); len(got) != tt.left {
				t.Errorf("records %v, want %d", got, tt.left)
			}
		})
	}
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
	if added, found, err := db.LookAddedAt(testCtx, 7, 100); !added.IsZero() || !found || err != nil {
		t.Errorf("LookAddedAt = %v, %v, %v; want it found, with no time", added, found, err)
	}
	if err := db.RenewLook(testCtx, l, at(11)); !isDamaged(err, "looks/7/100") {
		t.Errorf("RenewLook = %v, want a damaged record", err)
	}
	f.add(at(20), true, 15)
	f.is(Look{FirstMissed: at(15), NewestMissed: at(15), Mark: at(-45), WaitingSince: at(20), Count: 1, AddedAt: at(20)})
}
