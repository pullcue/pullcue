// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

// The tests of rounds run on every kind of store.
func TestRounds(t *testing.T) {
	for _, tt := range roundsTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Run("memory", func(t *testing.T) { tt.run(roundsFixture{t, store.NewMemory()}) })
			t.Run("file", func(t *testing.T) {
				s, err := store.Open(testCtx, "file:"+filepath.Join(t.TempDir(), "pullcue.db"), store.Options{})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = s.Close() })
				tt.run(roundsFixture{t, s})
			})
		})
	}
}

func TestFirestoreRounds(t *testing.T) {
	if os.Getenv(store.EmulatorVariable) == "" {
		t.Skip(store.EmulatorVariable + " is not set")
	}
	for _, tt := range roundsTests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := store.Open(testCtx, fmt.Sprintf("firestore://rounds-%d", time.Now().UnixNano()), store.Options{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			tt.run(roundsFixture{t, s})
		})
	}
}

var roundsTests = []struct {
	name string
	run  func(roundsFixture)
}{
	{"adding", testRoundsAdding},
	{"claiming", testRoundClaiming},
	{"claiming at once", testRoundClaimingAtOnce},
	{"taking over", testRoundTakingOver},
	{"ending", testRoundEnding},
	{"failures", testRoundFailures},
	{"a full record", testRoundsFull},
	{"deleting", testRoundsDeleting},
}

// roundsFixture is a store with the record of rounds of one installation, 7.
type roundsFixture struct {
	*testing.T
	s store.Store
}

func (f roundsFixture) db() *DB { return New(f.s) }

// add makes the record of an installation that PullCue first sees at now.
func (f roundsFixture) add(inst InstallationID, now time.Time) {
	f.Helper()
	if added, err := f.db().AddRounds(testCtx, inst, 1, now.In(abroad), now.In(abroad)); err != nil || !added {
		f.Fatalf("AddRounds of %d = %v, %v; want it added", inst, added, err)
	}
}

// listed gives the record of 7 as DB.Rounds lists it.
func (f roundsFixture) listed() Rounds {
	f.Helper()
	rounds, damaged, err := f.db().Rounds(testCtx)
	if err != nil || len(damaged) > 0 {
		f.Fatalf("Rounds: damaged %v, %v", damaged, err)
	}
	i := slices.IndexFunc(rounds, func(r Rounds) bool { return r.Installation == 7 })
	if i < 0 {
		f.Fatal("there is no record")
	}
	return rounds[i]
}

// is checks the record, and that it does not expire.
func (f roundsFixture) is(want Rounds) {
	f.Helper()
	got := f.listed()
	got.version, want.version = "", ""
	if !reflect.DeepEqual(got, want) {
		f.Errorf("the record is\n%+v\nwant\n%+v", got, want)
	}
	if r, err := f.s.Get(testCtx, "polls/7"); err != nil || !r.Expires.IsZero() {
		f.Errorf("it expires %v, %v; want never", r.Expires, err)
	}
}

// claim claims a round for a copy, and checks whether it could.
func (f roundsFixture) claim(holder string, now time.Time, want bool) Rounds {
	f.Helper()
	r, claimed, err := f.db().ClaimRound(testCtx, f.listed(), holder, now.In(abroad))
	if err != nil || claimed != want {
		f.Fatalf("ClaimRound for %s at %v = %v, %v; want %v", holder, now, claimed, err, want)
	}
	return r
}

func (f roundsFixture) end(r Rounds, finished bool, now time.Time) {
	f.Helper()
	if err := f.db().EndRound(testCtx, r, finished, now.In(abroad)); err != nil {
		f.Fatal(err)
	}
}

// newRounds is the record of 7 as add makes it at the time at(0).
func newRounds() Rounds {
	return Rounds{Installation: 7, App: 1, FirstSeen: at(0), FinishedStart: at(0), FinishedAt: at(0), BeganAt: at(0)}
}

// roundWrites are the writes that need a claim.
func roundWrites(f roundsFixture, r Rounds) map[string]func() error {
	return map[string]func() error{
		"RenewRound": func() error { return f.db().RenewRound(testCtx, r, at(500)) },
		"EndRound":   func() error { return f.db().EndRound(testCtx, r, true, at(500)) },
	}
}

// refused checks that the claim in r is lost, and that nothing is written with it.
func (f roundsFixture) refused(r Rounds) {
	f.Helper()
	before, err := f.s.List(testCtx, "")
	if err != nil {
		f.Fatal(err)
	}
	for name, write := range roundWrites(f, r) {
		if err := write(); !errors.Is(err, ErrConflict) {
			f.Errorf("%s with no claim = %v, want a conflict", name, err)
		}
	}
	if after, err := f.s.List(testCtx, ""); err != nil || !reflect.DeepEqual(after, before) {
		f.Errorf("the store went from\n%v to\n%v, %v", before, after, err)
	}
}

func testRoundsAdding(f roundsFixture) {
	f.add(7, at(0))
	f.is(newRounds())

	// The record is there already, and stays as it is.
	if added, err := f.db().AddRounds(testCtx, 7, 2, at(9), at(9)); added || err != nil {
		f.Errorf("AddRounds of a record that is there = %v, %v; want nothing added", added, err)
	}
	f.is(newRounds())

	// The times that an upgrade gives are both earlier, and a round can begin at once.
	if added, err := f.db().AddRounds(testCtx, 70, 2, at(-5000), at(-20)); !added || err != nil {
		f.Errorf("AddRounds with earlier times = %v, %v; want it added", added, err)
	}
	rounds, _, err := f.db().Rounds(testCtx)
	if err != nil || len(rounds) != 2 {
		f.Fatalf("Rounds = %+v, %v; want two", rounds, err)
	}
	got, claimed, err := f.db().ClaimRound(testCtx, rounds[1], "a", at(0))
	if err != nil || !claimed {
		f.Fatalf("ClaimRound after an upgrade = %v, %v", claimed, err)
	}
	got.version = ""
	want := Rounds{Installation: 70, App: 2, FirstSeen: at(-5000), FinishedStart: at(-20), FinishedAt: at(-20), BeganAt: at(0),
		Holder: "a", ClaimedAt: at(0)}
	if !reflect.DeepEqual(got, want) {
		f.Errorf("claimed\n%+v\nwant\n%+v", got, want)
	}
	f.is(newRounds())
}

func testRoundClaiming(f roundsFixture) {
	f.add(7, at(0))
	// No round is made at the time that the installation is first seen.
	f.claim("a", at(0), false)
	f.is(newRounds())

	// The next one can begin 4 minutes after that, and so can each after it, whether or
	// not it finished and whichever copy made it.
	want := newRounds()
	f.claim("a", at(4).Add(-time.Second), false)
	r := f.claim("a", at(4), true)
	want.BeganAt, want.Holder, want.ClaimedAt = at(4), "a", at(4)
	f.is(want)
	f.end(r, false, at(5))
	for _, holder := range []string{"a", "b"} {
		f.claim(holder, at(8).Add(-time.Second), false)
	}
	f.end(f.claim("b", at(8), true), true, at(11))

	// The 4 minutes count from when the round began and not from when it ended.
	f.end(f.claim("b", at(12), true), true, at(12))

	// A copy need not wait for its own claim, which stays if the end of its round could
	// not be written.
	f.claim("a", at(16), true)
	if err := f.db().RenewRound(testCtx, f.listed(), at(19)); err != nil {
		f.Fatal(err)
	}
	f.claim("b", at(20), false)
	f.claim("a", at(20), true)
}

func testRoundClaimingAtOnce(f roundsFixture) {
	f.add(7, at(0))
	listed := f.listed()
	var claims atomic.Int32
	var working sync.WaitGroup
	for i := range 5 {
		working.Go(func() {
			_, claimed, err := f.db().ClaimRound(testCtx, listed, fmt.Sprint("copy-", i), at(5))
			if err != nil {
				f.Error(err)
			}
			if claimed {
				claims.Add(1)
			}
		})
	}
	working.Wait()
	if n := claims.Load(); n != 1 {
		f.Errorf("%d copies claimed the round, want 1", n)
	}
}

func testRoundTakingOver(f roundsFixture) {
	f.add(7, at(0))
	first := f.claim("a", at(10), true)
	want := newRounds()
	want.BeganAt, want.Holder, want.ClaimedAt = at(10), "a", at(10)

	// Renewed, the round is the copy's for another 3 minutes, however long ago it began.
	for m := 11; m <= 20; m++ {
		if err := f.db().RenewRound(testCtx, first, at(m).In(abroad)); err != nil {
			f.Fatal(err)
		}
	}
	want.ClaimedAt = at(20)
	f.is(want)
	f.claim("b", at(23).Add(-time.Second), false)
	f.is(want)

	// After that another takes it over, and nothing that the first writes counts.
	second := f.claim("b", at(23), true)
	want.BeganAt, want.Holder, want.ClaimedAt = at(23), "b", at(23)
	f.is(want)
	first.NoteFailures([]PRRef{f.pr(100, 5)}, gone)
	f.refused(first)
	f.is(want)

	// A copy that stops soon after it began is not followed before the 4 minutes.
	f.claim("c", at(27).Add(-time.Second), false)
	third := f.claim("c", at(27), true)
	f.refused(second)

	// Once the round has ended, its claim is of no use either.
	f.end(third, true, at(28))
	f.refused(third)
	f.refused(Rounds{Installation: 7})
	f.refused(Rounds{Installation: 8, Holder: "c"})

	// Nor is it for a later round of the same copy.
	fourth := f.claim("c", at(31), true)
	f.refused(third)
	f.end(fourth, true, at(32))
}

func testRoundEnding(f roundsFixture) {
	f.add(7, at(0))
	want := newRounds()

	// A round that does not finish leaves the last finished one as it was.
	f.end(f.claim("a", at(5), true), false, at(6))
	want.BeganAt = at(5)
	f.is(want)

	// One that finishes counts from when it began. A renewal does not change that.
	r := f.claim("a", at(10), true)
	if err := f.db().RenewRound(testCtx, r, at(11)); err != nil {
		f.Fatal(err)
	}
	r.ComparedAt = at(12).In(abroad)
	f.end(r, true, at(13))
	want.BeganAt, want.FinishedStart, want.FinishedAt, want.ComparedAt = at(10), at(10), at(13), at(12)
	f.is(want)

	f.end(f.claim("a", at(15), true), false, at(16))
	want.BeganAt = at(15)
	f.is(want)
}

// pr is a pull request of 7.
func (f roundsFixture) pr(repo RepositoryID, number int) PRRef {
	return PRRef{Installation: 7, Repository: repo, Number: number}
}

// gone and stay are what NoteFailures is told of every pull request that did not fail.
func gone(PRRef) bool { return false }
func stay(PRRef) bool { return true }

func testRoundFailures(f roundsFixture) {
	f.add(7, at(0))
	bad, other := f.pr(100, 5), f.pr(100, 6)
	failing := func(want ...FailingPR) {
		f.Helper()
		if got := f.listed().Failing; !slices.Equal(got, want) {
			f.Errorf("failing %+v, want %+v", got, want)
		}
	}

	// 100/5 fails at each round, and 100/6 at each but the third.
	for i := 1; i <= 7; i++ {
		r := f.claim("a", at(5*i), true)
		if got := r.HoldsUp(bad); got != (i <= 5) {
			f.Errorf("before round %d is noted, 100/5 holds it up: %v", i, got)
		}
		failed, fifth := []PRRef{bad, other}, []PRRef(nil)
		if i == 3 {
			failed = failed[:1]
		}
		if i == 5 {
			fifth = []PRRef{bad}
		}
		if got := r.NoteFailures(failed, gone); !slices.Equal(got, fifth) {
			f.Errorf("at round %d, %v failed for the fifth time, want %v", i, got, fifth)
		}
		if got := r.HoldsUp(bad); got != (i < 5) {
			f.Errorf("100/5 holds up round %d: %v", i, got)
		}
		if !r.HoldsUp(other) || !r.HoldsUp(f.pr(200, 5)) {
			f.Errorf("at round %d another pull request does not hold it up", i)
		}
		// The failures are written whether or not the round finishes.
		f.end(r, i >= 5, at(5*i+1))
	}
	failing(FailingPR{100, 5, 7}, FailingPR{100, 6, 4})

	// A count stays as it is where the round says so, and another copy goes on from it.
	r := f.claim("b", at(40), true)
	if fifth := r.NoteFailures([]PRRef{f.pr(200, 5)}, stay); len(fifth) != 0 {
		f.Errorf("%v failed for the fifth time, want none", fifth)
	}
	f.end(r, false, at(41))
	failing(FailingPR{100, 5, 7}, FailingPR{100, 6, 4}, FailingPR{200, 5, 1})

	// One that is forgotten starts again.
	r = f.claim("a", at(45), true)
	r.NoteFailures(nil, func(ref PRRef) bool { return ref != bad })
	f.end(r, true, at(46))
	failing(FailingPR{100, 6, 4}, FailingPR{200, 5, 1})
	r = f.claim("a", at(50), true)
	r.NoteFailures([]PRRef{bad}, gone)
	if !r.HoldsUp(bad) {
		f.Error("100/5 does not hold up the round at its first failure after a success")
	}
	f.end(r, false, at(51))
	failing(FailingPR{100, 5, 1})

	r = f.claim("a", at(55), true)
	r.NoteFailures(nil, gone)
	f.end(r, true, at(56))
	failing()
}

// A record with as many failing pull requests as it can have is stored, and stays
// under the limit of a Firestore document.
func testRoundsFull(f roundsFixture) {
	f.add(7, at(0))
	const big = 1 << 62
	var failed []PRRef
	for i := range maxFailing {
		failed = append(failed, f.pr(big, big+i))
	}
	r := f.claim("a", at(5), true)
	r.NoteFailures(failed, gone)
	// Another has no room, holds the round up, and does not push one out.
	more := f.pr(100, 5)
	for range 5 {
		r.NoteFailures(append([]PRRef{more}, failed...), gone)
	}
	if len(r.Failing) != maxFailing || r.HoldsUp(failed[0]) || r.HoldsUp(failed[maxFailing-1]) || !r.HoldsUp(more) {
		f.Errorf("%d are failing, want the first %d, and one more to hold the round up", len(r.Failing), maxFailing)
	}
	f.end(r, false, at(6))
	rec, err := f.s.Get(testCtx, "polls/7")
	if err != nil || len(rec.Value) > 1000+100*maxFailing {
		f.Errorf("the record has %d bytes, %v; want at most 100 for each pull request", len(rec.Value), err)
	}
	if got := f.listed(); !slices.Equal(got.Failing, r.Failing) {
		f.Error("the failing pull requests were not read as they were written")
	}

	// One that goes makes room at the same round.
	r.NoteFailures(append([]PRRef{more}, failed[1:]...), gone)
	if len(r.Failing) != maxFailing || r.Failing[maxFailing-1] != (FailingPR{100, 5, 1}) {
		f.Error("one more was not counted after another had gone")
	}
}

func testRoundsDeleting(f roundsFixture) {
	for _, inst := range []InstallationID{7, 70} {
		f.add(inst, at(0))
	}
	r := f.claim("a", at(5), true)
	listed := f.listed()

	// A repository that goes changes nothing here.
	if err := f.db().DeleteRepository(testCtx, 7, 100); err != nil {
		f.Fatal(err)
	}
	f.is(r)

	if err := f.db().DeleteInstallation(testCtx, 7); err != nil {
		f.Fatal(err)
	}
	// The round that goes on makes no new record, and neither does a copy that listed
	// the record before.
	f.refused(r)
	if _, claimed, err := f.db().ClaimRound(testCtx, listed, "b", at(20)); claimed || err != nil {
		f.Errorf("ClaimRound of a record that has gone = %v, %v; want no claim", claimed, err)
	}
	if got := keys(f.T, f.s, ""); !slices.Equal(got, []string{"polls/70"}) {
		f.Errorf("left %v, want polls/70", got)
	}
}

// Each write that loses against another judges the record again as it is then.
func TestRoundWritesThatLose(t *testing.T) {
	s := &lateStore{Memory: store.NewMemory()}
	f, other := roundsFixture{t, s}, roundsFixture{t, s.Memory}

	// Two copies add the record at once.
	s.before = func() { other.add(7, at(0)) }
	if added, err := f.db().AddRounds(testCtx, 7, 1, at(1), at(1)); added || err != nil {
		t.Errorf("AddRounds against another = %v, %v; want nothing added", added, err)
	}
	f.is(newRounds())

	// Another copy makes a whole round between the list and the claim.
	s.before = func() { other.end(other.claim("b", at(5), true), true, at(5)) }
	f.claim("a", at(5), false)
	// One that began long enough ago does not hold up the claim, and what it wrote
	// stays.
	s.before = func() { other.end(other.claim("b", at(9), true), true, at(9)) }
	r := f.claim("a", at(13), true)
	if !r.FinishedStart.Equal(at(9)) {
		t.Errorf("claimed with the last finished round at %v, want %v", r.FinishedStart, at(9))
	}

	// The claim is renewed between the read and the write of the end.
	s.before = func() {
		if err := other.db().RenewRound(testCtx, r, at(14)); err != nil {
			t.Error(err)
		}
	}
	f.end(r, true, at(15))
	want := newRounds()
	want.FinishedStart, want.FinishedAt, want.BeganAt = at(13), at(15), at(13)
	f.is(want)

	// The round is taken over there.
	r = f.claim("a", at(20), true)
	s.before = func() { other.claim("b", at(30), true) }
	if err := f.db().EndRound(testCtx, r, true, at(30)); !errors.Is(err, ErrConflict) {
		t.Errorf("EndRound of a round that is being taken over = %v, want a conflict", err)
	}
	want.BeganAt, want.Holder, want.ClaimedAt = at(30), "b", at(30)
	f.is(want)
}

// A record that is deleted between the read and the write stays away.
func TestRoundWritesAsTheRecordGoes(t *testing.T) {
	for name := range roundWrites(roundsFixture{t, nil}, Rounds{}) {
		s := &lateStore{Memory: store.NewMemory()}
		f := roundsFixture{t, s}
		f.add(7, at(0))
		write := roundWrites(f, f.claim("a", at(5), true))[name]
		s.before = func() {
			if err := f.db().DeleteInstallation(testCtx, 7); err != nil {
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

// If the pull requests of an installation cannot all be deleted, its record of rounds
// stays, so that the next comparison of the lists finds that there is something left.
func TestRoundsGoLast(t *testing.T) {
	var deleted []string
	m := &onDelete{Memory: store.NewMemory(), before: func(key string) { deleted = append(deleted, key) }}
	db := New(m)
	roundsFixture{t, m}.add(7, at(0))
	seedPR(t, db, pr5)
	if err := db.DeleteInstallation(testCtx, 7); err != nil {
		t.Fatal(err)
	}
	if i := slices.Index(deleted, "polls/7"); i < 1 || i != len(deleted)-1 {
		t.Errorf("deleted in the order %v, want polls/7 last", deleted)
	}
}

// A time that a wrong clock put far ahead does not stop the rounds until it comes. A
// copy whose clock is a little behind another's still leaves that one's round alone.
func TestRoundsAfterAWrongClock(t *testing.T) {
	const day = 24 * 60
	_, m := newDB(t)
	f := roundsFixture{t, m}
	f.add(7, at(3*day))
	f.claim("a", at(0), true)
	f.claim("b", at(-1), false)

	_, m = newDB(t)
	f = roundsFixture{t, m}
	f.add(7, at(0))
	f.claim("a", at(3*day), true)
	f.claim("b", at(5), true)
}

func TestRoundsStored(t *testing.T) {
	_, m := newDB(t)
	f := roundsFixture{t, m}
	is := func(want string) {
		t.Helper()
		if r, err := m.Get(testCtx, "polls/7"); err != nil || string(r.Value) != want {
			t.Errorf("stored as\n%s, %v\nwant\n%s", r.Value, err, want)
		}
	}
	f.add(7, at(0))
	is(`{"installation_id":7,"app_id":1,"first_seen":"2026-12-17T10:00:00Z","finished_start":"2026-12-17T10:00:00Z",` +
		`"finished_at":"2026-12-17T10:00:00Z","began_at":"2026-12-17T10:00:00Z"}`)

	r := f.claim("a", at(5), true)
	r.NoteFailures([]PRRef{f.pr(100, 5), f.pr(100, 6)}, gone)
	r.NoteFailures([]PRRef{f.pr(100, 5)}, stay)
	r.ComparedAt = at(5)
	f.end(r, true, at(6))
	f.claim("b", at(10), true)
	is(`{"installation_id":7,"app_id":1,"first_seen":"2026-12-17T10:00:00Z","finished_start":"2026-12-17T10:05:00Z",` +
		`"finished_at":"2026-12-17T10:06:00Z","began_at":"2026-12-17T10:10:00Z","holder":"b","claimed_at":"2026-12-17T10:10:00Z",` +
		`"failing":[{"repository_id":100,"number":5,"fails":2},{"repository_id":100,"number":6,"fails":1}],"compared_at":"2026-12-17T10:05:00Z"}`)
}

func TestRoundsRefusals(t *testing.T) {
	db, m := newDB(t)
	for _, tt := range []struct {
		inst                InstallationID
		app                 int64
		firstSeen, finished time.Time
	}{{0, 1, at(0), at(0)}, {7, 0, at(0), at(0)}, {7, 1, time.Time{}, at(0)}, {7, 1, at(0), time.Time{}}} {
		if _, err := db.AddRounds(testCtx, tt.inst, tt.app, tt.firstSeen, tt.finished); err == nil {
			t.Errorf("AddRounds took %+v", tt)
		}
	}
	f := roundsFixture{t, m}
	f.add(7, at(0))
	if _, _, err := db.ClaimRound(testCtx, f.listed(), "", at(10)); err == nil {
		t.Error("ClaimRound took a claim with no holder")
	}
	if _, _, err := db.ClaimRound(testCtx, newRounds(), "a", at(10)); err == nil {
		t.Error("ClaimRound took a record that was not read")
	}
}

// A damaged record does not hold up the others, and AddRounds writes over it.
func TestRoundsDamaged(t *testing.T) {
	db, m := newDB(t)
	f := roundsFixture{t, m}
	f.add(7, at(0))
	f.add(8, at(0))
	r := f.claim("a", at(5), true)
	if _, err := m.Put(testCtx, store.Record{Key: "polls/7", Value: []byte(`[]`)}); err != nil {
		t.Fatal(err)
	}
	rounds, damaged, err := db.Rounds(testCtx)
	if err != nil || len(rounds) != 1 || rounds[0].Installation != 8 || len(damaged) != 1 || damaged[0].Key != "polls/7" {
		t.Errorf("Rounds = %+v, %v, %v; want the other, and the damaged one apart", rounds, damaged, err)
	}
	for name, write := range roundWrites(f, r) {
		if err := write(); !isDamaged(err, "polls/7") {
			t.Errorf("%s = %v, want a damaged record", name, err)
		}
	}
	f.add(7, at(0))
	f.is(newRounds())
	f.refused(r)
}

func TestRoundsStoreFails(t *testing.T) {
	_, m := newDB(t)
	f := roundsFixture{t, m}
	f.add(7, at(0))
	listed := f.listed()
	for name, s := range map[string]store.Store{"a write": brokenStore{m, false}, "a read": brokenStore{m, true}} {
		db := New(s)
		if _, claimed, err := db.ClaimRound(testCtx, listed, "a", at(5)); claimed || !errors.Is(err, errBroken) {
			t.Errorf("ClaimRound when %s fails = %v, %v", name, claimed, err)
		}
	}
	r := f.claim("a", at(5), true)
	for name, s := range map[string]store.Store{"a write": brokenStore{m, false}, "a read": brokenStore{m, true}} {
		for write, do := range roundWrites(roundsFixture{t, s}, r) {
			if err := do(); !errors.Is(err, errBroken) {
				t.Errorf("%s when %s fails = %v", write, name, err)
			}
		}
	}
	if _, err := New(brokenStore{m, true}).AddRounds(testCtx, 9, 1, at(0), at(0)); !errors.Is(err, errBroken) {
		t.Errorf("AddRounds when a read fails = %v", err)
	}
}
