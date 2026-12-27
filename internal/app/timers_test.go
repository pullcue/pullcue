package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/catchup"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/pass"
	"github.com/pullcue/pullcue/internal/peopleleft"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// fakeTickers hands out one channel per interval, which the test ticks by
// hand, and records which tickers were started and stopped.
type fakeTickers struct {
	mu      sync.Mutex
	chans   map[time.Duration]chan time.Time
	started []time.Duration
	stopped []time.Duration
}

func newFakeTickers(intervals ...time.Duration) *fakeTickers {
	f := &fakeTickers{chans: make(map[time.Duration]chan time.Time)}
	for _, d := range intervals {
		f.chans[d] = make(chan time.Time)
	}
	return f
}

func (f *fakeTickers) start(d time.Duration) (<-chan time.Time, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, d)
	return f.chans[d], func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.stopped = append(f.stopped, d)
	}
}

func (f *fakeTickers) tick(d time.Duration) { f.chans[d] <- time.Time{} }

// run is one call of a timer's work.
type run struct {
	what string
	err  error
}

// observed wraps a timer's work so that each call is reported on runs once it
// has returned.
func observed(what string, f func(context.Context) error, runs chan<- run) func(context.Context) error {
	return func(ctx context.Context) error {
		err := f(ctx)
		runs <- run{what, err}
		return err
	}
}

func next(t *testing.T, runs <-chan run, want string) error {
	t.Helper()
	r := <-runs
	if r.what != want {
		t.Fatalf("ran %s, want %s", r.what, want)
	}
	return r.err
}

// Each timer runs once at startup and once per tick, never without a tick, and
// a failed run is tried again at the next tick. Shutdown stops every timer
// and its ticker.
func TestTimerSchedule(t *testing.T) {
	const a, b = time.Minute, time.Hour
	tickers := newFakeTickers(a, b)
	runs := make(chan run)
	failNext := errors.New("GitHub is down")
	var calls sync.Map
	count := func(what string, err error) func(context.Context) error {
		return func(context.Context) error {
			n, _ := calls.LoadOrStore(what, new(int))
			*n.(*int)++
			return err
		}
	}
	ts := []timer{
		{what: "a", interval: a, first: observed("a first", count("a first", nil), runs), next: observed("a next", count("a next", failNext), runs)},
		{what: "b", interval: b, first: observed("b first", count("b first", nil), runs), next: observed("b next", count("b next", nil), runs)},
	}
	ctx, cancel := context.WithCancel(context.Background())
	wait := startTimers(ctx, quietLog(), tickers.start, ts)

	got := []string{(<-runs).what, (<-runs).what}
	slices.Sort(got)
	if !slices.Equal(got, []string{"a first", "b first"}) {
		t.Fatalf("at startup ran %v", got)
	}
	tickers.tick(a)
	if err := next(t, runs, "a next"); !errors.Is(err, failNext) {
		t.Fatalf("a next returned %v", err)
	}
	// The failure did not stop the timer: the next tick runs it again.
	tickers.tick(a)
	_ = next(t, runs, "a next")
	tickers.tick(b)
	_ = next(t, runs, "b next")

	cancel()
	wait()
	for what, want := range map[string]int{"a first": 1, "a next": 2, "b first": 1, "b next": 1} {
		n, _ := calls.Load(what)
		if n == nil || *n.(*int) != want {
			t.Errorf("%s ran %v times, want %d", what, n, want)
		}
	}
	slices.Sort(tickers.started)
	slices.Sort(tickers.stopped)
	if want := []time.Duration{a, b}; !slices.Equal(tickers.started, want) || !slices.Equal(tickers.stopped, want) {
		t.Errorf("tickers started %v and stopped %v, want %v", tickers.started, tickers.stopped, want)
	}
}

// Shutdown waits for a run in flight, and a timer whose context is already
// done runs nothing.
func TestTimersStopOnShutdown(t *testing.T) {
	tickers := newFakeTickers(time.Minute)
	entered := make(chan struct{})
	release := make(chan struct{})
	var returned bool
	ts := []timer{{what: "slow", interval: time.Minute,
		first: func(context.Context) error {
			close(entered)
			<-release
			returned = true
			return nil
		},
		next: func(context.Context) error { t.Error("ran on a tick after shutdown"); return nil },
	}}
	ctx, cancel := context.WithCancel(context.Background())
	wait := startTimers(ctx, quietLog(), tickers.start, ts)
	<-entered
	cancel()
	done := make(chan struct{})
	go func() { wait(); close(done) }()
	select {
	case <-done:
		t.Fatal("wait returned while a run was in flight")
	default:
	}
	close(release)
	<-done
	if !returned {
		t.Error("wait returned before the run")
	}

	cancelled, stop := context.WithCancel(context.Background())
	stop()
	ts[0].first = func(context.Context) error { t.Error("ran with its context done"); return nil }
	startTimers(cancelled, quietLog(), newFakeTickers(time.Minute).start, ts)()
}

// fakeDeliveries is an empty delivery log that counts the pages read.
type fakeDeliveries struct{ pages int }

func (f *fakeDeliveries) Deliveries(context.Context, string) ([]githubapp.Attempt, string, error) {
	f.pages++
	return nil, "", nil
}

func (f *fakeDeliveries) Redeliver(context.Context, int64) error { return nil }

// The app's timers: the catch-up pass at startup starts catch-up, a pass on
// the timer one interval later runs, and one shortly after another replica's
// pass is skipped. The sweep at startup removes expired records and keeps the
// rest.
func TestAppTimers(t *testing.T) {
	a := testAppOn(t, ownedApp(t, orgOwner, map[string]string{"/app/installations": "[]"}))
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	now := t0
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	setClock := func(t time.Time) { mu.Lock(); defer mu.Unlock(); now = t }
	log := &fakeDeliveries{}
	a.now = clock
	a.CatchUp = catchup.NewRunner(catchup.Deps{Records: a.Records, GitHub: log, Now: clock, Log: quietLog()})

	ctx := context.Background()
	if _, err := a.Records.ClaimLinkState(ctx, "expired", t0.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Records.ClaimLinkState(ctx, "current", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	runs := make(chan run)
	ts := a.timers()
	if len(ts) != 5 || ts[0].interval != catchup.Interval || ts[1].interval != 24*time.Hour || ts[2].interval != uninstallInterval || ts[3].interval != pass.WaitInterval || ts[4].interval != peopleleft.Interval {
		t.Fatalf("timers %+v", ts)
	}
	for i := range ts {
		ts[i].first = observed(ts[i].what+" first", ts[i].first, runs)
		ts[i].next = observed(ts[i].what+" next", ts[i].next, runs)
	}
	tickers := newFakeTickers(catchup.Interval, 24*time.Hour, uninstallInterval, pass.WaitInterval, peopleleft.Interval)
	ctx, cancel := context.WithCancel(ctx)
	wait := startTimers(ctx, quietLog(), tickers.start, ts)
	defer func() { cancel(); wait() }()

	for range len(ts) {
		if r := <-runs; r.err != nil {
			t.Fatalf("%s: %v", r.what, r.err)
		}
	}
	c, found, err := a.Records.CatchUp(ctx)
	if err != nil || !found || !c.ReadTo.Equal(t0) {
		t.Fatalf("after startup the catch-up record is %+v, found %v, %v", c, found, err)
	}
	if log.pages != 0 {
		t.Errorf("the first start read %d pages", log.pages)
	}
	if ks := keys(t, a.Store, "link_states/"); !slices.Equal(ks, []string{"link_states/current"}) {
		t.Errorf("after the sweep %v", ks)
	}

	// One interval later this replica's own pass is not recent: it runs.
	setClock(t0.Add(catchup.Interval))
	tickers.tick(catchup.Interval)
	if err := next(t, runs, "catch-up next"); err != nil {
		t.Fatal(err)
	}
	if log.pages != 1 {
		t.Errorf("the pass on the timer read %d pages, want 1", log.pages)
	}

	// Another replica finishes a pass; the next tick, a minute later, skips.
	other := records.CatchUp{ReadTo: t0.Add(catchup.Interval + 4*time.Minute), FinishedAt: t0.Add(catchup.Interval + 4*time.Minute)}
	if err := a.Records.PutCatchUp(ctx, other); err != nil {
		t.Fatal(err)
	}
	setClock(other.FinishedAt.Add(time.Minute))
	tickers.tick(catchup.Interval)
	if err := next(t, runs, "catch-up next"); err != nil {
		t.Fatal(err)
	}
	if log.pages != 1 {
		t.Errorf("a pass just after another replica's read the log")
	}
	if c, _, _ := a.Records.CatchUp(ctx); !c.FinishedAt.Equal(other.FinishedAt) {
		t.Errorf("a skipped pass changed the record to %+v", c)
	}

	// The daily sweep removes what has expired since.
	setClock(t0.Add(24 * time.Hour))
	tickers.tick(24 * time.Hour)
	if err := next(t, runs, "sweep next"); err != nil {
		t.Fatal(err)
	}
	if ks := keys(t, a.Store, "link_states/"); len(ks) != 0 {
		t.Errorf("after the daily sweep %v", ks)
	}
}

// The timer's check for people who have left runs at startup, through the app's own
// GitHub client and Linker. It removes someone who left the organisation while
// PullCue was stopped.
func TestPeopleLeftTimer(t *testing.T) {
	a := testAppOn(t, ownedAppOn(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app":
			_, _ = io.WriteString(w, `{"slug":"pullcue","owner":`+orgOwner+`}`)
		case "/app/installations":
			// The installation on another account is not PullCue's to serve.
			_, _ = io.WriteString(w, "["+installJSON(7, accountJSON(370073078, "pullcue"))+","+installJSON(8, strangerJSON)+"]")
		case "/app/installations/7/access_tokens":
			_, _ = io.WriteString(w, `{"token":"t","expires_at":"2099-01-01T00:00:00Z"}`)
		case "/orgs/pullcue/members":
			_, _ = io.WriteString(w, "["+`{"id":1,"login":"alice","type":"User"}`+"]")
		case "/orgs/pullcue/memberships/bob":
			w.WriteHeader(http.StatusNotFound)
		case "/user/2":
			_, _ = io.WriteString(w, `{"id":2,"login":"bob","type":"User"}`)
		default:
			t.Errorf("GitHub: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	ctx := t.Context()
	for id, login := range map[records.GitHubUserID]string{1: "alice", 2: "bob"} {
		if _, err := a.Records.CreatePerson(ctx, records.Person{ID: id, Login: login}); err != nil {
			t.Fatal(err)
		}
	}
	ts := a.timers()
	i := slices.IndexFunc(ts, func(tm timer) bool { return tm.what == "checking for people who have left" })
	if err := ts[i].first(ctx); err != nil {
		t.Fatal(err)
	}
	if got := keys(t, a.Store, "people"); !slices.Equal(got, []string{"people/1", "people_check"}) {
		t.Errorf("stored %v, want alice and the record of the check", got)
	}
}

func keys(t *testing.T, s store.Store, prefix string) []string {
	t.Helper()
	recs, err := s.List(context.Background(), prefix)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		out = append(out, r.Key)
	}
	return out
}
