// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

// The tests in this file run workers and passes over pull requests in random
// schedules, and check what the destinations were told.
//
// The workers are real ones, over real records. Every read and write of the
// store and every send waits until the schedule lets it go, one at a time, so
// the schedule decides who goes next. It can also stop a worker or a pass for
// good between any two steps, as a crash would. A pass that was stopped is made
// again later, as it is when GitHub delivers its webhook again, and a worker
// that was stopped is replaced. The service sometimes takes no message, asks for
// a wait or refuses one, and sometimes takes one and the answer is lost. The same
// goes for the edits of a channel's posts, which show the pull request's state. In
// some schedules a worker's calls of the store fail as well, before or after they
// have done their work.
//
// After a schedule, these must hold:
//
//  1. Every event key that a pass saved was told at least once, or refused.
//  2. An event key was told twice only if an answer was lost, or a worker was
//     stopped or the store failed after a message went and before that was
//     recorded.
//  3. For one destination and pull request, no event key was first told after a
//     later one, and the last message carried the newest. One that was refused
//     may be told later, if the event occurs again.
//  4. No two running workers held one destination at the same time.
//  5. The queue is empty, every webhook was answered, no record owes entries and
//     no running worker holds a lease.
//  6. Every post shows the state of its pull request, and is recorded as showing
//     it.
var (
	schedules     = flag.Int("schedules", 600, "how many random schedules to run, and for each broken variant how many at most")
	firstSchedule = flag.Uint64("first-schedule", 1, "the number of the first random schedule")
	countBroken   = flag.Bool("count-broken", false, "run every schedule of the broken variants, and count those that fail")
)

// broken is a way to take one rule of the queue away.
type broken string

const (
	whole               broken = ""
	noToldRecord        broken = "no-told-record"
	noHandOverOfOwed    broken = "no-hand-over-of-owed"
	entriesBeforeRecord broken = "entries-before-record"
	noLease             broken = "no-lease"
	leaseWithoutVersion broken = "lease-without-version"
	takeLiveLease       broken = "take-live-lease"
	stampFromClock      broken = "stamp-from-clock"
	toldFirstOnly       broken = "told-first-only"
	runSkipsFirst       broken = "run-skips-first"
	offerWithoutCheck   broken = "offer-without-check"
	editWithoutDoubt    broken = "edit-without-doubt"
)

// variants says what each broken variant does wrong.
var variants = []struct {
	name broken
	what string
}{
	{noToldRecord, "a worker does not read what a destination has been told"},
	{noHandOverOfOwed, "a pass does not queue what the record it reads still owes"},
	{entriesBeforeRecord, "a pass queues the entries before it saves the record"},
	{noLease, "a worker takes no lease"},
	{leaseWithoutVersion, "a lease is written without checking the record's version"},
	{takeLiveLease, "a worker takes a lease that a running worker holds"},
	{stampFromClock, "the time in an entry's key comes from the clock alone"},
	{toldFirstOnly, "a run records what was told for its first pull request alone"},
	{runSkipsFirst, "a run starts at an entry that is not the destination's first"},
	{offerWithoutCheck, "an offer is sent without reading the person's record for the repository"},
	{editWithoutDoubt, "the state of a post is not written as unknown before an edit"},
}

func TestSchedules(t *testing.T) {
	sums := &sums{}
	t.Run("run", func(t *testing.T) {
		shards(t, *schedules, func(t *testing.T, seed uint64) bool {
			problem, s := schedule(t, store.NewMemory(), seed, whole)
			sums.add(s)
			if problem != "" {
				t.Errorf("schedule %d: %s\n%s", seed, problem, strings.Join(s.trace, "\n"))
			}
			return problem == ""
		})
	})
	t.Logf("%d schedules: %d with a stop, %d with a lost answer, %d event keys told in %d messages, %d of them runs, %d repeats, %d edits, %d refusals, %d store failures",
		*schedules, sums.stopped.Load(), sums.lost.Load(), sums.told.Load(), sums.messages.Load(), sums.runs.Load(), sums.repeats.Load(), sums.edits.Load(), sums.refused.Load(), sums.failed.Load())
	if *schedules >= 500 && (sums.stopped.Load() == 0 || sums.lost.Load() == 0 || sums.runs.Load() == 0 || sums.repeats.Load() == 0 ||
		sums.edits.Load() == 0 || sums.refused.Load() == 0 || sums.failed.Load() == 0) {
		t.Error("the schedules leave out something they are for")
	}
}

// TestBrokenSchedules checks that the schedules find what goes wrong without each
// of the queue's rules.
func TestBrokenSchedules(t *testing.T) {
	for _, v := range variants {
		t.Run(string(v.name), func(t *testing.T) {
			var ran, failed atomic.Int64
			var first atomic.Pointer[string]
			t.Run("run", func(t *testing.T) {
				shards(t, *schedules, func(t *testing.T, seed uint64) bool {
					if failed.Load() > 0 && !*countBroken {
						return false
					}
					problem, _ := schedule(t, store.NewMemory(), seed, v.name)
					ran.Add(1)
					if problem != "" {
						failed.Add(1)
						found := fmt.Sprintf("schedule %d: %s", seed, problem)
						first.CompareAndSwap(nil, &found)
					}
					return true
				})
			})
			if failed.Load() == 0 {
				t.Fatalf("%d schedules did not find that %s", ran.Load(), v.what)
			}
			t.Logf("%s: %d of %d schedules failed, such as %s", v.what, failed.Load(), ran.Load(), *first.Load())
		})
	}
}

// shards runs numbered schedules on every processor, until one returns false.
func shards(t *testing.T, n int, run func(t *testing.T, seed uint64) bool) {
	var next atomic.Int64
	for i := range runtime.GOMAXPROCS(0) {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			for {
				k := next.Add(1) - 1
				if k >= int64(n) || !run(t, *firstSchedule+uint64(k)) {
					return
				}
			}
		})
	}
}

// sums adds up what the schedules did.
type sums struct {
	stopped, lost, told, messages, runs, repeats, edits, refused, failed atomic.Int64
}

func (s *sums) add(w *world) {
	if w.anyStopped {
		s.stopped.Add(1)
	}
	if w.anyLost {
		s.lost.Add(1)
	}
	s.told.Add(int64(len(w.sends)))
	s.messages.Add(int64(w.messages))
	s.runs.Add(int64(w.runs))
	s.edits.Add(int64(w.edits))
	s.refused.Add(int64(len(w.refused)))
	s.failed.Add(int64(w.failed))
	seen := map[fact]bool{}
	for _, x := range w.sends {
		if seen[x.fact] {
			s.repeats.Add(1)
		}
		seen[x.fact] = true
	}
}

const (
	// decided and undecided are the two repositories of the schedules. Every
	// author has the first turned on, and nobody has a record for the second, so
	// its authors are offered it.
	decided   records.RepositoryID = 100
	undecided records.RepositoryID = 200

	// slowest is how long a step can be kept waiting. A job's steps then fit in
	// the time that a lease has left when it starts.
	slowest = 4 * time.Second
)

// fact is one thing that one destination is told: an event key, about a pull
// request or for an offer about a repository.
type fact struct{ to, about, event string }

type send struct {
	fact
	message int
}

// world is one schedule. Its maps are used by one goroutine at a time, because
// the schedule lets one step go at a time.
type world struct {
	rng    *rand.Rand
	broken broken
	s      store.Store
	start  time.Time

	github  map[records.PRRef]int
	authors map[records.PRRef]records.GitHubUserID
	// lateness is how often a webhook is an old one, and failing how often a
	// worker's call of the store fails.
	lateness, failing float64

	mu      sync.Mutex
	pending []*step
	arrived chan struct{}
	// over is set at the end: nothing that an actor tries has any effect then.
	over bool

	actors  int
	running sync.WaitGroup
	copies  []*replica
	// left counts the webhooks that have not been answered.
	left int

	sends     []send
	messages  int
	runs      int
	edits     int
	failed    int
	committed map[fact]int
	// posts has the state that the post of each pull request in a channel shows,
	// by the key of the channel's shown record. refused is what the service
	// refused to take.
	posts   map[string]records.PostState
	refused map[fact]bool
	// holding has the running workers that hold each destination, and overlap the
	// first destination that two held at once.
	holding map[string][]*actor
	overlap string
	// excused is what may be told twice.
	excused map[fact]bool

	anyStopped, anyLost bool
	trace               []string
}

// step is something an actor waits to do.
type step struct {
	who   *actor
	what  string
	since time.Time
	leave chan struct{}
}

// actor is a worker or a pass.
type actor struct {
	w    *world
	name string
	stop context.CancelFunc
	// dead is set when it is stopped for good. Guarded by world.mu.
	dead bool

	// again has the webhook of a pass delivered again. It is nil for a worker.
	again func()
	// flight is what a worker has sent and not yet recorded as told, posted the
	// state that its new posts show until they are recorded, and unsaved the shown
	// records that a broken worker does not write. A post that is never recorded is
	// one that nothing keeps up to date.
	flight  []fact
	posted  map[string]records.PostState
	unsaved map[string]bool
}

// replica is one copy of PullCue: its worker, and how far its clock is off.
type replica struct {
	skew   time.Duration
	worker *Worker
	who    *actor
}

func (r *replica) now() time.Time { return time.Now().Add(r.skew) }

// errDead is what an actor that has been stopped gets for everything it tries.
var errDead = errors.New("stopped")

// do waits until the schedule lets the actor go on.
func (a *actor) do(what string) error {
	w := a.w
	w.mu.Lock()
	if a.dead || w.over {
		w.mu.Unlock()
		return errDead
	}
	s := &step{who: a, what: what, since: time.Now(), leave: make(chan struct{})}
	w.pending = append(w.pending, s)
	w.mu.Unlock()
	select {
	case w.arrived <- struct{}{}:
	default:
	}
	<-s.leave
	w.mu.Lock()
	defer w.mu.Unlock()
	if a.dead || w.over {
		return errDead
	}
	return nil
}

// errStore is what a call of the store that failed gives.
var errStore = errors.New("the store did not answer")

// fails decides whether a worker's call of the store fails, and whether it has
// done its work all the same. What the worker has sent and not yet recorded may
// then be told again.
func (a *actor) fails() (fails, done bool) {
	w := a.w
	w.mu.Lock()
	defer w.mu.Unlock()
	if a.again != nil || w.failing == 0 || w.rng.Float64() >= w.failing {
		return false, false
	}
	w.note("  the store fails")
	w.failed++
	for _, f := range a.flight {
		w.excused[f] = true
	}
	return true, w.rng.IntN(2) == 0
}

func (w *world) note(format string, args ...any) {
	w.trace = append(w.trace, fmt.Sprintf("%8.3f ", time.Since(w.start).Seconds())+fmt.Sprintf(format, args...))
}

// steps is the store as an actor sees it: each call is a step.
type steps struct {
	store.Store
	a *actor
	// unwritten counts the leases that a broken worker does not write.
	unwritten int
}

func destOf(key string) (to string, ok bool) { return strings.CutPrefix(key, "dest/") }

func (s *steps) Get(ctx context.Context, key string) (store.Record, error) {
	if err := s.a.do("get " + key); err != nil {
		return store.Record{}, err
	}
	if fails, _ := s.a.fails(); fails {
		return store.Record{}, errStore
	}
	r, err := s.Store.Get(ctx, key)
	if err != nil || s.a.again != nil {
		return r, err
	}
	// A worker's reads.
	switch _, dest := destOf(key); {
	case s.a.w.broken == noLease && dest:
		return store.Record{}, store.ErrNotFound
	case s.a.w.broken == takeLiveLease && dest:
		r.Value = without(r.Value, "holder", "until")
	case s.a.w.broken == noToldRecord && strings.HasPrefix(key, "shown/"):
		r.Value = without(r.Value, "told")
	case s.a.w.broken == offerWithoutCheck && strings.HasPrefix(key, "people_repos/"):
		r.Value = without(r.Value, "offer_message_ref")
	}
	return r, nil
}

// without gives a JSON object without some of its fields.
func without(v json.RawMessage, fields ...string) json.RawMessage {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(v, &m); err != nil {
		panic(err)
	}
	for _, f := range fields {
		delete(m, f)
	}
	out, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return out
}

func (s *steps) Put(ctx context.Context, r store.Record) (store.Version, error) {
	return s.write(ctx, "put", r, s.Store.Put)
}

func (s *steps) Create(ctx context.Context, r store.Record) (store.Version, error) {
	return s.write(ctx, "create", r, s.Store.Create)
}

func (s *steps) write(ctx context.Context, how string, r store.Record, to func(context.Context, store.Record) (store.Version, error)) (store.Version, error) {
	if err := s.a.do(how + " " + r.Key); err != nil {
		return "", err
	}
	w := s.a.w
	if fails, done := s.a.fails(); fails {
		if done {
			if _, err := to(ctx, r); err == nil {
				s.a.keep(r.Key)
			}
		}
		if dest, ok := destOf(r.Key); ok {
			w.held(s.a, dest, nil, errStore)
		}
		return "", errStore
	}
	if w.broken == editWithoutDoubt && strings.HasPrefix(r.Key, "shown/") && strings.Contains(string(r.Value), `"state":"unknown"`) {
		return r.Version, nil
	}
	if dest, ok := destOf(r.Key); ok {
		var v store.Version
		var err error
		switch w.broken {
		case noLease:
			s.unwritten++
			v = store.Version(fmt.Sprint(s.unwritten))
		case leaseWithoutVersion:
			r.Version = ""
			v, err = s.Store.Put(ctx, r)
		default:
			v, err = to(ctx, r)
		}
		w.held(s.a, dest, r.Value, err)
		return v, err
	}
	if s.a.again == nil && strings.HasPrefix(r.Key, "shown/") && s.a.unsaved[r.Key] {
		s.a.recorded(r.Key)
		delete(s.a.unsaved, r.Key)
		return "", nil
	}
	v, err := to(ctx, r)
	if err == nil {
		s.a.recorded(r.Key)
		s.a.keep(r.Key)
	}
	return v, err
}

func (s *steps) Delete(ctx context.Context, key string) error {
	if err := s.a.do("delete " + key); err != nil {
		return err
	}
	if fails, done := s.a.fails(); fails {
		if done {
			_ = s.Store.Delete(ctx, key)
		}
		return errStore
	}
	return s.Store.Delete(ctx, key)
}

func (s *steps) List(ctx context.Context, prefix string) ([]store.Record, error) {
	if err := s.a.do("list " + prefix); err != nil {
		return nil, err
	}
	if fails, _ := s.a.fails(); fails {
		return nil, errStore
	}
	out, err := s.Store.List(ctx, prefix)
	if s.a.w.broken == runSkipsFirst && s.a.again == nil && prefix != "queue/" && strings.HasPrefix(prefix, "queue/") && len(out) > 1 {
		var first struct{ Happened time.Time }
		if err := json.Unmarshal(out[0].Value, &first); err != nil {
			return nil, err
		}
		if time.Since(first.Happened) > lateAfter {
			out = out[1:]
		}
	}
	return out, err
}

// held notes who holds a destination after a worker wrote its record.
func (w *world) held(a *actor, dest string, value json.RawMessage, err error) {
	var d struct{ Holder string }
	if err == nil {
		if err := json.Unmarshal(value, &d); err != nil {
			panic(err)
		}
	}
	w.holding[dest] = slices.DeleteFunc(w.holding[dest], func(x *actor) bool { return x == a })
	if d.Holder == "" {
		return
	}
	w.holding[dest] = append(w.holding[dest], a)
	if len(w.holding[dest]) > 1 && w.overlap == "" {
		w.overlap = dest
	}
}

// gone takes a worker that has stopped out of those that hold destinations.
func (w *world) gone(a *actor) {
	for dest := range w.holding {
		w.holding[dest] = slices.DeleteFunc(w.holding[dest], func(x *actor) bool { return x == a })
	}
	for _, f := range a.flight {
		w.excused[f] = true
	}
}

// shownKey is the key of what a destination was shown, and offerKey that of a
// person's record for a repository.
func shownKey(e records.Entry) string {
	return fmt.Sprintf("shown/%d/%d/%d/%s/%s", e.PR.Installation, e.PR.Repository, e.PR.Number, e.Delivery, strings.ReplaceAll(e.Destination, "/", "%2F"))
}

func offerKey(e records.Entry) string {
	return fmt.Sprintf("people_repos/%d/%d", e.Account, e.PR.Repository)
}

func factOf(e records.Entry) fact {
	if e.Event == records.EventOffer {
		return fact{to: e.Destination, about: offerKey(e), event: "offer"}
	}
	return fact{to: e.Destination, about: shownKey(e), event: e.Key}
}

// recorded takes what a record holds out of what the actor has yet to record.
func (a *actor) recorded(key string) {
	if len(a.flight) > 0 {
		a.flight = slices.DeleteFunc(a.flight, func(f fact) bool { return f.about == key })
	}
}

// keep notes that a new post of the actor's has been recorded.
func (a *actor) keep(key string) {
	if state, ok := a.posted[key]; ok {
		a.w.posts[key] = state
		delete(a.posted, key)
	}
}

// service is the delivery of the schedules. It brings a channel's posts up to date,
// and then tells a job in one message. The first message about a pull request in a
// channel is its post there.
type service struct {
	a  *actor
	db *records.DB
}

func (service) Name() records.DeliveryName { return fake }

func (service) Destination(_ context.Context, id records.GitHubUserID) (string, bool, error) {
	return person(id), true, nil
}

func person(id records.GitHubUserID) string { return fmt.Sprintf("T/U%d", id) }

func (service) Diagnose(context.Context) string { return "" }

func (v service) Handle(ctx context.Context, job Job) Result {
	w := v.a.w
	// shows is the state that each post shows, as far as the service has said.
	shows := map[string]records.PostState{}
	now := func(res Result) Result {
		for i, it := range job.Items {
			if state, ok := shows[factOf(it.Entry).about]; ok {
				res.Items[i].State = state
			}
		}
		return res
	}
	var tell []fact
	for _, it := range job.Items {
		f := factOf(it.Entry)
		// A post of an earlier job that was not recorded then never will be.
		delete(v.a.posted, f.about)
		if it.Level == Tell {
			tell = append(tell, f)
		}
		if _, edited := shows[f.about]; edited || it.Shows == "" || it.Shows == it.State {
			continue
		}
		if err := v.a.do(fmt.Sprintf("edit %s from %s to %s", f.about, it.Shows, it.State)); err != nil {
			return now(failAll(job, err.Error()))
		}
		w.edits++
		answer := w.rng.Float64()
		if answer < 0.03 {
			w.note("  not taken")
			shows[f.about] = it.Shows
			return now(failAll(job, "503"))
		}
		w.posts[f.about] = it.State
		if answer < 0.06 {
			w.note("  the answer is lost")
			shows[f.about] = records.PostUnknown
			return now(failAll(job, "no answer"))
		}
		shows[f.about] = it.State
	}
	if len(tell) == 0 {
		return now(unchanged(job))
	}
	if err := v.a.do(fmt.Sprintf("send %v", tell)); err != nil {
		return now(failAll(job, err.Error()))
	}
	answer := w.rng.Float64()
	switch {
	case answer < 0.03:
		w.note("  not taken")
		return now(failAll(job, "503"))
	case answer > 0.98:
		w.note("  asked to wait")
		res := failAll(job, "429")
		res.Wait = time.Duration(1+w.rng.IntN(40)) * time.Second
		return now(res)
	case answer > 0.97:
		w.note("  refused")
		for _, f := range tell {
			w.refused[f] = true
		}
		return now(refuseAll(job, "refused"))
	}
	w.messages++
	abouts := []string{}
	for _, f := range tell {
		w.sends = append(w.sends, send{fact: f, message: w.messages})
		if !slices.Contains(abouts, f.about) {
			abouts = append(abouts, f.about)
		}
	}
	if len(tell) > 1 {
		w.runs++
	}
	if answer < 0.05 {
		w.note("  the answer is lost")
		w.anyLost = true
		for _, f := range tell {
			w.excused[f] = true
		}
		return now(failAll(job, "no answer"))
	}
	v.a.flight = append(v.a.flight, tell...)
	if w.broken == toldFirstOnly {
		for _, about := range abouts[1:] {
			v.a.unsaved[about] = true
		}
	}
	for _, it := range job.Items {
		if it.Entry.Event != records.EventOffer {
			continue
		}
		if err := noteOffer(ctx, v.db, it.Entry, fmt.Sprintf("m%d", w.messages)); err != nil && !errors.Is(err, records.ErrConflict) {
			return failAll(job, err.Error())
		}
	}
	for _, it := range job.Items {
		if about := factOf(it.Entry).about; it.Level == Tell && it.Entry.Account == 0 && it.Shows == "" {
			shows[about], v.a.posted[about] = it.State, it.State
		}
	}
	return now(takeAll(job, ""))
}

func (w *world) actor(kind string, stop context.CancelFunc) *actor {
	w.actors++
	return &actor{w: w, name: fmt.Sprintf("%s%d", kind, w.actors), stop: stop}
}

// startWorker starts a new worker for a copy.
func (w *world) startWorker(r *replica) {
	ctx, cancel := context.WithCancel(context.Background())
	a := w.actor("worker", cancel)
	a.unsaved, a.posted = map[string]bool{}, map[string]records.PostState{}
	db := records.New(&steps{Store: w.s, a: a})
	r.who = a
	r.worker = NewWorker(Deps{Records: db, Deliveries: []Delivery{service{a: a, db: db}}, Name: a.name, Now: r.now, Log: slog.New(slog.DiscardHandler)})
	r.worker.extra = func(most time.Duration) time.Duration { return most / 2 }
	worker := r.worker
	w.running.Go(func() {
		worker.Run(ctx)
		w.mu.Lock()
		defer w.mu.Unlock()
		if !a.dead {
			// It was asked to stop, and has finished what it had in hand.
			w.gone(a)
		}
	})
}

// startPass makes a pass for one webhook about a pull request, on a copy.
func (w *world) startPass(ref records.PRRef, r *replica, happened time.Time, again func()) {
	ctx, cancel := context.WithCancel(context.Background())
	a := w.actor("pass", cancel)
	a.again = again
	db := records.New(&steps{Store: w.s, a: a})
	w.running.Go(func() {
		defer cancel()
		pr, err := w.pass(ctx, a, db, ref, r, happened)
		switch {
		case errors.Is(err, errDead):
		case err != nil:
			w.note("%s failed: %v", a.name, err)
			again()
		default:
			w.left--
			r.worker.Wake(pr.Owed)
		}
	})
}

var errTooOften = errors.New("the record changed too often")

// pass is what one webhook about a pull request leads to. It returns the record
// with the entries it put in the queue.
func (w *world) pass(ctx context.Context, a *actor, db *records.DB, ref records.PRRef, r *replica, happened time.Time) (records.PullRequest, error) {
	var queued []records.Entry
	for range 8 {
		pr, found, err := db.PR(ctx, ref)
		if err != nil {
			return pr, err
		}
		owed := len(pr.Owed) > 0
		if owed && w.broken != noHandOverOfOwed {
			if err := HandOver(ctx, db, pr); err != nil {
				return pr, err
			}
			queued = append(queued, pr.Owed...)
		}
		if !found {
			pr = records.PullRequest{Ref: ref, Repository: fmt.Sprintf("acme/r%d", ref.Repository), State: records.PROpen, AuthorID: w.authors[ref], Life: "life"}
		}
		if err := a.do("read GitHub"); err != nil {
			return pr, err
		}
		// ApprovalSeq stands for the pull request's state.
		state := w.github[ref]
		_, has, err := db.PersonRepo(ctx, pr.AuthorID, ref.Repository)
		if err != nil {
			return pr, err
		}
		if state == pr.ApprovalSeq && has && !owed {
			pr.Owed = queued
			return pr, nil
		}
		before := pr.ApprovalSeq
		pr.Owed, pr.ApprovalSeq, pr.Approved = nil, state, state%2 == 1
		if state != before || !has {
			now := r.now().UTC().Truncate(time.Millisecond)
			if w.broken != stampFromClock && !now.After(pr.Saved) {
				now = pr.Saved.Add(time.Millisecond)
			}
			pr.Saved = now
			if state != before {
				pr.Owed = w.entries(pr, before, happened)
			}
			if !has {
				pr.Owed = append(pr.Owed, records.Entry{Event: records.EventOffer, Account: pr.AuthorID, QueuePlace: records.QueuePlace{Destination: person(pr.AuthorID)}})
			}
			n := map[string]int{}
			for i := range pr.Owed {
				e := &pr.Owed[i]
				e.Delivery, e.Saved, e.PR, e.N = fake, pr.Saved, ref, n[e.Destination]
				e.Life, e.Queued, e.Happened = pr.Life, r.now(), happened
				n[e.Destination]++
			}
		}
		if w.broken == entriesBeforeRecord {
			if err := HandOver(ctx, db, pr); err != nil {
				return pr, err
			}
		}
		saved, err := db.SavePR(ctx, pr)
		if errors.Is(err, records.ErrConflict) {
			continue
		}
		if err != nil {
			return pr, err
		}
		for _, e := range saved.Owed {
			if _, ok := w.committed[factOf(e)]; !ok {
				w.committed[factOf(e)] = len(w.committed)
			}
		}
		if err := HandOver(ctx, db, saved); err != nil {
			return pr, err
		}
		queued = append(queued, saved.Owed...)
		if done := saved; len(done.Owed) > 0 {
			done.Owed = nil
			// If another pass has the record, it queues what it finds owed.
			if _, err := db.SavePR(ctx, done); err != nil && !errors.Is(err, records.ErrConflict) {
				return pr, err
			}
		}
		saved.Owed = queued
		return saved, nil
	}
	return records.PullRequest{}, errTooOften
}

// entries are what a pull request's new state leads to: one event or two for each
// destination, and sometimes the event of the state before once more. All of them
// stay true whatever happens after.
func (w *world) entries(pr records.PullRequest, before int, happened time.Time) []records.Entry {
	state := pr.ApprovalSeq
	var out []records.Entry
	add := func(to string, key string) {
		e := records.Entry{Event: records.EventMerged, Key: key, Rule: 1, QueuePlace: records.QueuePlace{Destination: to}}
		if strings.HasPrefix(to, "T/") {
			e.Event, e.Rule, e.Account = records.EventWorkflowFailed, 0, pr.AuthorID
		}
		out = append(out, e)
	}
	places := []string{"C1", fmt.Sprintf("C%d", 2+pr.Ref.Number%2)}
	if pr.Ref.Repository == decided {
		places = append(places, person(pr.AuthorID))
	}
	for i, to := range places {
		add(to, fmt.Sprintf("s%d.0", state))
		if (state+i)%3 == 0 {
			add(to, fmt.Sprintf("s%d.1", state))
		}
		if before > 0 && (state+pr.Ref.Number+i)%3 == 0 {
			add(to, fmt.Sprintf("s%d.0", before))
		}
	}
	return out
}

// later is something the schedule does at a time.
type later struct {
	at   time.Time
	what func()
}

// schedule runs one schedule over an empty store, and returns what was wrong after it.
func schedule(t *testing.T, s store.Store, seed uint64, b broken) (problem string, out *world) {
	synctest.Test(t, func(t *testing.T) {
		out = newWorld(s, seed, b)
		problem = out.run()
	})
	return problem, out
}

func newWorld(s store.Store, seed uint64, b broken) *world {
	return &world{
		rng: rand.New(rand.NewPCG(seed, 1)), broken: b, s: s, start: time.Now(),
		github: map[records.PRRef]int{}, authors: map[records.PRRef]records.GitHubUserID{},
		arrived: make(chan struct{}, 1), committed: map[fact]int{}, holding: map[string][]*actor{}, excused: map[fact]bool{},
		posts: map[string]records.PostState{}, refused: map[fact]bool{},
	}
}

func pick[T any](rng *rand.Rand, from ...T) T { return from[rng.IntN(len(from))] }

func (w *world) run() string {
	rng, ctx := w.rng, context.Background()
	db := records.New(w.s)
	if _, err := db.AddRule(ctx, records.Rule{Channel: chat.Channel{ID: "C1"}, Repositories: []records.RuleRepository{{ID: decided, Name: "acme/r100"}}}); err != nil {
		return err.Error()
	}
	for id := records.GitHubUserID(1); id <= 2; id++ {
		boxes := records.Boxes{settings.WorkflowFailed: true}
		if _, err := db.CreatePerson(ctx, records.Person{ID: id, Deliveries: map[records.DeliveryName]records.PersonDelivery{fake: {Defaults: boxes}}}); err != nil {
			return err.Error()
		}
		if _, err := db.CreatePersonRepo(ctx, records.PersonRepo{Person: id, Repository: decided, State: records.RepoOn}); err != nil {
			return err.Error()
		}
	}
	var prs []records.PRRef
	for n := range 1 + rng.IntN(4) {
		ref := records.PRRef{Installation: inst, Repository: pick(rng, decided, decided, undecided), Number: n + 1}
		prs = append(prs, ref)
		w.authors[ref] = records.GitHubUserID(1 + rng.IntN(2))
	}
	w.lateness = pick(rng, 0, 0.3, 1)
	w.failing = pick(rng, 0, 0, 0.01)
	for range 1 + rng.IntN(3) {
		r := &replica{skew: pick(rng, 0, 0, -30*time.Second, 30*time.Second)}
		w.copies = append(w.copies, r)
		w.startWorker(r)
	}
	crash := pick(rng, 0, 0, 0.004, 0.02)
	sticky := pick(rng, 0, 0.5, 0.9)
	// slow is how much time goes by between two steps, at most.
	slow := pick(rng, 0, 50*time.Millisecond, time.Second)

	var plan []later
	after := func(most time.Duration, what func()) {
		plan = append(plan, later{at: time.Now().Add(rng.N(most)), what: what})
	}
	var webhook func(ref records.PRRef, happened time.Time)
	webhook = func(ref records.PRRef, happened time.Time) {
		w.startPass(ref, pick(rng, w.copies...), happened, func() {
			after(time.Minute, func() { webhook(ref, happened) })
		})
	}
	span := pick(rng, 2*time.Second, 20*time.Second, 5*time.Minute)
	for range 2 + rng.IntN(7) {
		ref := pick(rng, prs...)
		after(span, func() {
			w.github[ref]++
			w.left++
			happened := time.Now()
			if rng.Float64() < w.lateness {
				happened = happened.Add(-time.Hour)
			}
			webhook(ref, happened)
		})
	}
	if rng.IntN(4) == 0 {
		// A copy is stopped and started as an upgrade does it.
		after(2*span, func() {
			r := pick(rng, w.copies...)
			w.note("%s is asked to stop", r.who.name)
			r.who.stop()
			w.startWorker(r)
		})
	}

	deadline := time.Now().Add(12 * time.Hour)
	var last *actor
	for taken := 0; ; taken++ {
		synctest.Wait()
		if taken > 100_000 {
			break
		}
		now := time.Now()
		for i := 0; i < len(plan); i++ {
			if l := plan[i]; !now.Before(l.at) {
				plan = slices.Delete(plan, i, i+1)
				i--
				l.what()
			}
		}
		synctest.Wait()
		w.mu.Lock()
		waiting := slices.Clone(w.pending)
		w.mu.Unlock()
		if len(waiting) == 0 {
			if len(plan) == 0 && w.settled() || now.After(deadline) {
				break
			}
			// Nothing can move until some time has gone by.
			next := now.Add(time.Minute)
			for _, l := range plan {
				if l.at.Before(next) {
					next = l.at
				}
			}
			select {
			case <-w.arrived:
			case <-time.After(next.Sub(now)):
			}
			continue
		}
		slices.SortFunc(waiting, func(a, b *step) int {
			return cmp.Or(a.since.Compare(b.since), strings.Compare(a.who.name, b.who.name), strings.Compare(a.what, b.what))
		})
		s := waiting[0]
		if now.Sub(s.since) < slowest {
			s = pick(rng, waiting...)
			if rng.Float64() < sticky {
				if i := slices.IndexFunc(waiting, func(x *step) bool { return x.who == last }); i >= 0 {
					s = waiting[i]
				}
			}
			if slow > 0 && rng.IntN(4) == 0 {
				time.Sleep(rng.N(slow))
			}
		}
		last = s.who
		if crash > 0 && rng.Float64() < crash {
			w.kill(s.who)
			if s.who.again != nil {
				s.who.again()
				continue
			}
			i := slices.IndexFunc(w.copies, func(r *replica) bool { return r.who == s.who })
			if i >= 0 {
				r := w.copies[i]
				after(time.Minute, func() {
					if r.who == s.who {
						w.startWorker(r)
					}
				})
			}
			continue
		}
		w.note("%-9s %s", s.who.name, s.what)
		w.release(s)
	}
	problem := w.check()
	w.mu.Lock()
	w.over = true
	for _, s := range w.pending {
		close(s.leave)
	}
	w.pending = nil
	w.mu.Unlock()
	for _, r := range w.copies {
		r.who.stop()
	}
	w.running.Wait()
	return problem
}

func (w *world) release(s *step) {
	w.mu.Lock()
	w.pending = slices.DeleteFunc(w.pending, func(x *step) bool { return x == s })
	w.mu.Unlock()
	close(s.leave)
}

// kill stops an actor for good: nothing it tries from here on has any effect.
func (w *world) kill(a *actor) {
	w.note("%s is stopped", a.name)
	w.anyStopped = true
	w.mu.Lock()
	a.dead = true
	var its []*step
	for _, s := range w.pending {
		if s.who == a {
			its = append(its, s)
		}
	}
	w.pending = slices.DeleteFunc(w.pending, func(s *step) bool { return s.who == a })
	w.mu.Unlock()
	w.gone(a)
	a.stop()
	for _, s := range its {
		close(s.leave)
	}
}

func (w *world) list(prefix string) []store.Record {
	recs, err := w.s.List(context.Background(), prefix)
	if err != nil {
		panic(err)
	}
	return recs
}

// settled says whether there is nothing left to do.
func (w *world) settled() bool {
	for _, by := range w.holding {
		if len(by) > 0 {
			return false
		}
	}
	return w.left == 0 && len(w.list("queue/")) == 0
}

func (w *world) check() string {
	if w.left > 0 {
		return "a webhook was never answered"
	}
	if w.overlap != "" {
		return "two running workers held " + w.overlap + " at once"
	}
	if left := w.list("queue/"); len(left) > 0 {
		return "the queue is not empty: " + left[0].Key
	}
	for _, r := range w.list("prs/") {
		if strings.Contains(string(r.Value), `"owed"`) {
			return r.Key + " still owes entries"
		}
	}
	for dest, by := range w.holding {
		if len(by) > 0 {
			return dest + " is still held by " + by[0].name
		}
	}
	count := map[fact]int{}
	for _, s := range w.sends {
		count[s.fact]++
	}
	for f := range w.committed {
		if count[f] == 0 && !w.refused[f] {
			return fmt.Sprintf("never told: %v", f)
		}
	}
	type line struct{ to, about string }
	newest, last := map[line]int{}, map[line]send{}
	lastPlace := map[line]int{}
	seen := map[fact]bool{}
	for _, s := range w.sends {
		place, ok := w.committed[s.fact]
		if !ok {
			return fmt.Sprintf("told, and no pass saved it: %v", s.fact)
		}
		if n := count[s.fact]; n > 1 && !w.excused[s.fact] {
			return fmt.Sprintf("told %d times, and no lost answer or stop explains it: %v", n, s.fact)
		}
		if w.refused[s.fact] {
			continue
		}
		l := line{s.to, s.about}
		if top, ok := newest[l]; ok && !seen[s.fact] && place < top {
			return fmt.Sprintf("first told out of order: %v", s.fact)
		}
		seen[s.fact] = true
		newest[l] = max(newest[l], place)
		if last[l].message == s.message {
			place = max(place, lastPlace[l])
		}
		last[l], lastPlace[l] = s, place
	}
	for l, place := range lastPlace {
		if place != newest[l] {
			return fmt.Sprintf("the last message to %s about %s did not carry its newest event", l.to, l.about)
		}
	}
	for about, state := range w.posts {
		r, err := w.s.Get(context.Background(), about)
		if err != nil {
			return "nothing is recorded of the post " + about
		}
		if recorded := `"state":"` + string(state) + `"`; !strings.Contains(string(r.Value), recorded) {
			return fmt.Sprintf("the post %s shows %s, and is recorded as %s", about, state, r.Value)
		}
		part := strings.Split(about, "/")
		pr, err := w.s.Get(context.Background(), "prs/"+strings.Join(part[1:4], "/"))
		if err != nil {
			return "no record of the pull request of " + about
		}
		var d struct{ Approved bool }
		if err := json.Unmarshal(pr.Value, &d); err != nil {
			return err.Error()
		}
		if want := router.StateFor(records.PullRequest{State: records.PROpen, Approved: d.Approved}, 0); state != want {
			return fmt.Sprintf("the post %s shows %s, and the pull request is %s", about, state, want)
		}
	}
	return ""
}
