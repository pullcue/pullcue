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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/postgrestest"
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

func TestPostgresRounds(t *testing.T) {
	for _, tt := range roundsTests {
		t.Run(tt.name, func(t *testing.T) {
			db := postgrestest.New(t)
			s, err := store.Open(testCtx, db.URL(db.User, ""), store.Options{PostgresPassword: db.Password})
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
	{"removing", testRoundsRemoving},
	{"marking the catch-up record", testChangeCatchUp},
}

// roundsFixture is a store with the record of rounds of one installation, 7.
type roundsFixture struct {
	*testing.T
	s store.Store
}

// at is a time some minutes after linked.
func at(minutes int) time.Time { return linked.Add(time.Duration(minutes) * time.Minute) }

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
	return Rounds{Installation: 7, App: 1, FirstSeen: at(0), FinishedStart: at(0), FinishedAt: at(0), BeganAt: at(0), CompareAt: at(24 * 60)}
}

// roundWrites are the writes that need a claim.
func roundWrites(f roundsFixture, r Rounds) map[string]func() error {
	return map[string]func() error{
		"RenewRound": func() error { return f.db().RenewRound(testCtx, r, at(500)) },
		"EndRound":   func() error { return f.db().EndRound(testCtx, r, true, at(500)) },
	}
}

// refused checks that the claim in r is lost, that CheckRound says so, and that nothing
// is written with it.
func (f roundsFixture) refused(r Rounds) {
	f.Helper()
	before, err := f.s.List(testCtx, "")
	if err != nil {
		f.Fatal(err)
	}
	calls := roundWrites(f, r)
	calls["CheckRound"] = func() error { return f.db().CheckRound(testCtx, r) }
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrConflict) {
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
	want := Rounds{Installation: 70, App: 2, FirstSeen: at(-5000), FinishedStart: at(-20), FinishedAt: at(-20), BeganAt: at(0), CompareAt: at(24*60 - 20),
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
	first.NoteFailure(f.pr(100, 5), "acme/api", at(0))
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
	r.CompareAt = at(12).In(abroad)
	f.end(r, true, at(13))
	want.BeganAt, want.FinishedStart, want.FinishedAt, want.CompareAt = at(10), at(10), at(13), at(12)
	f.is(want)

	f.end(f.claim("a", at(15), true), false, at(16))
	want.BeganAt = at(15)
	f.is(want)
}

// pr is a pull request of 7.
func (f roundsFixture) pr(repo RepositoryID, number int) PRRef {
	return PRRef{Installation: 7, Repository: repo, Number: number}
}

func testRoundFailures(f roundsFixture) {
	f.add(7, at(0))
	bad, other := f.pr(100, 5), f.pr(100, 6)
	failing := func(want ...FailingPR) {
		f.Helper()
		if got := f.listed().Failing; !slices.Equal(got, want) {
			f.Errorf("failing %+v, want %+v", got, want)
		}
	}
	note := func(r *Rounds, ref PRRef, name string, happened, want int) {
		f.Helper()
		if got := r.NoteFailure(ref, name, at(happened).In(abroad)); got != want {
			f.Errorf("NoteFailure of %v = %d, want %d", ref, got, want)
		}
	}

	// The failures are written whether or not the round finishes, and another copy goes
	// on from them. One that a round notes nothing of keeps its count.
	r := f.claim("a", at(5), true)
	note(&r, bad, "acme/api", 0, 1)
	note(&r, other, "acme/api", 0, 1)
	f.end(r, false, at(6))
	r = f.claim("b", at(10), true)
	note(&r, other, "acme/api", 5, 2)
	note(&r, f.pr(200, 5), "acme/web", 5, 1)
	f.end(r, true, at(11))
	failing(FailingPR{100, "acme/api", 5, at(0), at(5), 1}, FailingPR{100, "acme/api", 6, at(0), at(5), 2}, FailingPR{200, "acme/web", 5, at(5), at(10), 1})

	// The repository was renamed. A success is noted of one that failed, and of one that
	// did not.
	r = f.claim("a", at(15), true)
	r.NoteSuccess(other)
	r.NoteSuccess(f.pr(200, 6))
	note(&r, bad, "acme/api-2", 10, 2)
	f.end(r, false, at(16))
	failing(FailingPR{100, "acme/api-2", 5, at(0), at(5), 2}, FailingPR{200, "acme/web", 5, at(5), at(10), 1})

	// After a success the count and the times start again, and so they do after the last
	// failure.
	r = f.claim("a", at(20), true)
	r.NoteSuccess(bad)
	r.NoteSuccess(f.pr(200, 5))
	for i := 1; i <= FailsToForget; i++ {
		note(&r, bad, "acme/api", 14+i, i)
		if i == FailsToForget-1 && !slices.Equal(r.Failing, []FailingPR{{100, "acme/api", 5, at(15), at(20), i}}) {
			f.Errorf("before the last failure %+v", r.Failing)
		}
	}
	f.end(r, true, at(21))
	failing()
	note(&r, bad, "acme/api", 500, 1)
	if want := []FailingPR{{100, "acme/api", 5, at(500), at(20), 1}}; !slices.Equal(r.Failing, want) {
		f.Errorf("failing again after the last failure %+v, want %+v", r.Failing, want)
	}
}

// A record with as many failing pull requests as it can have is stored, and stays
// under the limit of a Firestore document.
func testRoundsFull(f roundsFixture) {
	f.add(7, at(0))
	// GitHub allows an owner 39 characters and a repository 100.
	name := strings.Repeat("o", 39) + "/" + strings.Repeat("r", 100)
	const big = 1 << 62
	r := f.claim("a", at(5), true)
	for i := range maxFailing {
		r.NoteFailure(f.pr(big, big+i), name, at(1).Add(123456789))
		r.Failing[i].Fails = FailsToForget - 1
	}
	// Another has no room, and does not push one out.
	more := f.pr(100, 5)
	if got := r.NoteFailure(more, name, at(1)); got != 0 || len(r.Failing) != maxFailing {
		f.Errorf("NoteFailure of one more = %d, with %d failing; want 0 and %d", got, len(r.Failing), maxFailing)
	}
	f.end(r, false, at(6))
	rec, err := f.s.Get(testCtx, "polls/7")
	if err != nil || len(rec.Value) > 1000+350*maxFailing {
		f.Errorf("the record has %d bytes, %v; want at most 350 for each pull request", len(rec.Value), err)
	}
	if got := f.listed(); !slices.Equal(got.Failing, r.Failing) {
		f.Error("the failing pull requests were not read as they were written")
	}

	// One that goes makes room.
	r.NoteSuccess(f.pr(big, big))
	if got := r.NoteFailure(more, name, at(1)); got != 1 || len(r.Failing) != maxFailing {
		f.Errorf("NoteFailure after another had gone = %d, with %d failing; want 1 and %d", got, len(r.Failing), maxFailing)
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

// The webhook of a removal ends the round, so that no other pass begins. The record stays,
// and leads to what a pass in hand writes afterwards. The next claim can be made once such
// a pass has ended.
func testRoundsRemoving(f roundsFixture) {
	f.add(7, at(0))
	f.add(70, at(0))
	seedPR(f.T, f.db(), pr5)
	r := f.claim("a", at(5), true)
	if err := f.db().InstallationRemoved(testCtx, 7, at(6).In(abroad)); err != nil {
		f.Fatal(err)
	}
	f.refused(r)
	if got := keys(f.T, f.s, ""); !slices.Equal(got, []string{"polls/7", "polls/70"}) {
		f.Errorf("left %v, want the records of rounds", got)
	}
	want := newRounds()
	want.BeganAt, want.CompareAt = at(6), time.Time{}
	f.is(want)

	mustSavePR(f.T, f.db(), samplePR(pr5))
	f.claim("b", at(10).Add(-time.Second), false)
	f.claim("b", at(10), true)
	if err := f.db().DeleteInstallation(testCtx, 7); err != nil {
		f.Fatal(err)
	}
	if got := keys(f.T, f.s, ""); !slices.Equal(got, []string{"polls/70"}) {
		f.Errorf("left %v, want polls/70", got)
	}

	// One that has no record of rounds gets none.
	if err := f.db().InstallationRemoved(testCtx, 7, at(20)); err != nil {
		f.Fatal(err)
	}
	if got := keys(f.T, f.s, ""); !slices.Equal(got, []string{"polls/70"}) {
		f.Errorf("left %v after a second webhook, want polls/70", got)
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
	if err := f.db().CheckRound(testCtx, r); err != nil {
		t.Errorf("CheckRound of a round that is being made = %v", err)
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

// A removal that loses against a renewal is made on the record as it is then. A damaged
// record leads to nothing, and is deleted with the rest.
func TestARemovalAgainstAnotherWrite(t *testing.T) {
	s := &lateStore{Memory: store.NewMemory()}
	f, other := roundsFixture{t, s}, roundsFixture{t, s.Memory}
	f.add(7, at(0))
	r := f.claim("a", at(5), true)
	s.before = func() {
		if err := other.db().RenewRound(testCtx, r, at(6)); err != nil {
			t.Error(err)
		}
	}
	if err := f.db().InstallationRemoved(testCtx, 7, at(6)); err != nil {
		t.Fatal(err)
	}
	f.refused(r)

	if _, err := s.Put(testCtx, store.Record{Key: "polls/7", Value: []byte(`[]`)}); err != nil {
		t.Fatal(err)
	}
	seedPR(t, f.db(), pr5)
	if err := f.db().InstallationRemoved(testCtx, 7, at(6)); err != nil {
		t.Fatal(err)
	}
	if got := keys(t, s, ""); len(got) != 0 {
		t.Errorf("left %v, want nothing", got)
	}
	if err := New(brokenStore{s.Memory, true}).InstallationRemoved(testCtx, 7, at(6)); !errors.Is(err, errBroken) {
		t.Errorf("InstallationRemoved when a read fails = %v", err)
	}
}

// The claim is taken away before anything is deleted, so that the round begins no pass that
// would find a pull request's record gone and make it anew.
func TestARemovalEndsTheRoundFirst(t *testing.T) {
	m := &onDelete{Memory: store.NewMemory()}
	f := roundsFixture{t, m}
	f.add(7, at(0))
	seedPR(t, f.db(), pr5)
	r := f.claim("a", at(5), true)
	m.before = func(key string) {
		if err := f.db().CheckRound(testCtx, r); !errors.Is(err, ErrConflict) {
			t.Errorf("CheckRound as %s is deleted = %v, want a conflict", key, err)
		}
	}
	if err := f.db().InstallationRemoved(testCtx, 7, at(6)); err != nil {
		t.Fatal(err)
	}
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
		`"finished_at":"2026-12-17T10:00:00Z","began_at":"2026-12-17T10:00:00Z","compare_at":"2026-12-18T10:00:00Z"}`)

	r := f.claim("a", at(5), true)
	for _, number := range []int{5, 6, 5} {
		r.NoteFailure(f.pr(100, number), "acme/api", at(number))
	}
	r.CompareAt = at(5)
	f.end(r, true, at(6))
	f.claim("b", at(10), true)
	is(`{"installation_id":7,"app_id":1,"first_seen":"2026-12-17T10:00:00Z","finished_start":"2026-12-17T10:05:00Z",` +
		`"finished_at":"2026-12-17T10:06:00Z","began_at":"2026-12-17T10:10:00Z","holder":"b","claimed_at":"2026-12-17T10:10:00Z",` +
		`"failing":[{"repository_id":100,"repository":"acme/api","number":5,"happened":"2026-12-17T10:05:00Z","since":"2026-12-17T10:05:00Z","fails":2},{"repository_id":100,"repository":"acme/api","number":6,"happened":"2026-12-17T10:06:00Z","since":"2026-12-17T10:05:00Z","fails":1}],"compare_at":"2026-12-17T10:05:00Z"}`)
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

// Two changes of the catch-up record at once, of which one marks that the rounds have
// begun, are both kept.
func testChangeCatchUp(f roundsFixture) {
	db := f.db()
	begun := func(c *CatchUp) { c.RoundsBegun = true }
	if err := db.ChangeCatchUp(testCtx, begun); !errors.Is(err, store.ErrNotFound) {
		f.Errorf("a change of a record that is not there = %v", err)
	}
	want := CatchUp{ReadTo: at(0), FinishedAt: at(0), FirstStart: at(-5), SetupPending: true}
	if err := db.PutCatchUp(testCtx, want); err != nil {
		f.Fatal(err)
	}
	calls := 0
	if err := db.ChangeCatchUp(testCtx, func(c *CatchUp) {
		// The other change is made after this one has read the record.
		if calls++; calls == 1 {
			if err := db.ChangeCatchUp(testCtx, begun); err != nil {
				f.Error(err)
			}
		}
		c.FinishedAt, c.SetupPending = at(5), false
	}); err != nil {
		f.Fatal(err)
	}
	want.FinishedAt, want.SetupPending, want.RoundsBegun = at(5), false, true
	if got, _, err := db.CatchUp(testCtx); err != nil || got != want || calls != 2 {
		f.Errorf("after %d calls the record is %+v, %v; want %+v after 2", calls, got, err, want)
	}
}

func TestBegun(t *testing.T) {
	for _, tt := range []struct {
		name                               string
		finishedStart, finishedAt, beganAt int
		want                               bool
	}{
		{"no round yet", 0, 0, 0, false},
		{"in the first round", 0, 0, 5, true},
		{"after a round", 5, 6, 5, true},
		{"in a later round", 5, 6, 10, true},
	} {
		r := Rounds{FinishedStart: at(tt.finishedStart), FinishedAt: at(tt.finishedAt), BeganAt: at(tt.beganAt)}
		if got := r.Begun(); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}
