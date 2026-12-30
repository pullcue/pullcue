// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/catchup"
	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/metrics"
	"github.com/pullcue/pullcue/internal/pass"
	"github.com/pullcue/pullcue/internal/peopleleft"
	"github.com/pullcue/pullcue/internal/poll"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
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

// A run that fails is a warning. One that PullCue's own stop cuts short is not, and
// is in the log only at DEBUG.
func TestTimerFailuresInTheLog(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		logs := make(logLines, 2)
		ctx, cancel := context.WithCancel(context.Background())
		work := func(context.Context) error {
			if stopped {
				cancel()
			}
			return errors.New("no answer")
		}
		wait := startTimers(ctx, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})), newFakeTickers(time.Minute).start,
			[]timer{{what: "work", interval: time.Minute, first: work}})
		got := <-logs // before the stop, which would make a failure one that was cut short
		cancel()
		wait()
		want := `level=WARN msg="work failed; trying again later"`
		if stopped {
			want = `level=DEBUG msg="work was cut short, because PullCue is shutting down"`
		}
		if !strings.Contains(got, want) || len(logs) != 0 {
			t.Errorf("stopped %v: logged %s and %d more, want %s", stopped, got, len(logs), want)
		}
	}
}

// logLines receives each line of a log as it is written.
type logLines chan string

func (l logLines) Write(p []byte) (int, error) {
	l <- string(p)
	return len(p), nil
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

// Any number of wakes during a run lead to one more run after it, and one that comes
// before the timer has started is kept. The timer's ticks go on beside them.
func TestTimerWoken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		looker := catchup.NewLooker(catchup.LookerDeps{Allowances: poll.NewAllowances()})
		tickers := newFakeTickers(time.Minute)
		var ran []string
		release := make(chan struct{})
		work := func(what string) func(context.Context) error {
			return func(context.Context) error {
				ran = append(ran, what)
				<-release
				return nil
			}
		}
		// want waits until nothing goes on by itself any more.
		want := func(when string, runs ...string) {
			t.Helper()
			if synctest.Wait(); !slices.Equal(ran, runs) {
				t.Errorf("%s: ran %q, want %q", when, ran, runs)
			}
		}
		looker.Wake()
		ctx, cancel := context.WithCancel(t.Context())
		wait := startTimers(ctx, quietLog(), tickers.start, []timer{{interval: time.Minute, woken: looker.Woken(), first: work("first"), next: work("next")}})
		want("at startup", "first")
		release <- struct{}{}
		want("woken before the start", "first", "next")
		for range 3 {
			looker.Wake()
		}
		want("woken during a run", "first", "next")
		release <- struct{}{}
		want("after that run", "first", "next", "next")
		release <- struct{}{}
		want("with nothing more to do", "first", "next", "next")
		tickers.tick(time.Minute)
		want("on a tick", "first", "next", "next", "next")
		looker.Wake()
		cancel()
		release <- struct{}{}
		wait()
		want("woken before a stop", "first", "next", "next", "next")
	})
}

// waitingLook records that a repository missed a webhook at a time.
func waitingLook(t *testing.T, a *App, missed time.Time) {
	t.Helper()
	if added, err := a.Records.AddMissed(t.Context(), wholeInstallation, wholeRepository, []time.Time{missed}, time.Now()); err != nil || !added {
		t.Fatalf("AddMissed: %v, %v", added, err)
	}
}

// lookOf reads the record of the repository that waitingLook names, if it still waits.
func lookOf(t *testing.T, db *records.DB) (l records.Look, waits bool) {
	t.Helper()
	looks, damaged, err := db.Looks(t.Context())
	if err != nil || len(damaged) > 0 || len(looks) > 1 {
		t.Fatalf("Looks: %+v, %v, %v", looks, damaged, err)
	}
	if len(looks) == 0 {
		return records.Look{}, false
	}
	return looks[0], true
}

const looking = "looking at the repositories that missed webhooks"

// A look that takes long does not hold up the listing of the log. When PullCue stops,
// the look is cut short, and its record waits with no claim.
func TestALongLookBesideTheListing(t *testing.T) {
	asked := make(chan struct{})
	a := testAppOn(t, ownedAppOn(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repositories/1499947447" {
			close(asked)
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, `{"token":"t","expires_at":"2099-01-01T00:00:00Z"}`)
	}))
	deliveries := &fakeDeliveries{}
	now := time.Now()
	a.CatchUp = catchup.NewRunner(catchup.Deps{Records: a.Records, GitHub: deliveries, Now: func() time.Time { return now }, Log: quietLog(),
		Sleep: func(context.Context, time.Duration) {}})
	waitingLook(t, a, now.Add(-time.Hour))

	runs := make(chan run, 1)
	look, list := timerNamed(t, a, looking), timerNamed(t, a, "catch-up")
	look.first = observed("look", look.first, runs)
	list.first, list.next = observed("listing", list.first, runs), observed("listing", list.next, runs)
	tickers := newFakeTickers(catchup.Interval, catchup.LookInterval)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wait := startTimers(ctx, quietLog(), tickers.start, []timer{look, list})
	<-asked
	if err := next(t, runs, "listing"); err != nil {
		t.Error(err)
	}
	for range 3 {
		now = now.Add(catchup.Interval)
		tickers.tick(catchup.Interval)
		if err := next(t, runs, "listing"); err != nil {
			t.Error(err)
		}
	}
	if deliveries.pages != 4 {
		t.Errorf("the log was read %d times beside the look, want 4", deliveries.pages)
	}
	if l, waits := lookOf(t, a.Records); !waits || l.Holder == "" {
		t.Errorf("the look is %+v, waits %v; want it claimed", l, waits)
	}
	cancel()
	wait()
	if err := next(t, runs, "look"); err != nil {
		t.Error(err)
	}
	if l, waits := lookOf(t, a.Records); !waits || l.Holder != "" || l.Fails != 0 {
		t.Errorf("after the stop the look is %+v, waits %v; want it to wait, with no claim and no failure", l, waits)
	}
}

// What GitHub says of its limits reaches the metrics, and the look, which leaves a
// fifth of the calls. Here the first answer to the installation says that less is left,
// so no other call is made.
func TestLimitsReachTheLook(t *testing.T) {
	reset := time.Now().Add(20 * time.Minute)
	gh := ownedAppOn(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app":
			_, _ = io.WriteString(w, `{"slug":"pullcue","owner":`+orgOwner+`}`)
		case "/app/installations/193863221/access_tokens":
			_, _ = io.WriteString(w, `{"token":"t","expires_at":"2099-01-01T00:00:00Z"}`)
		case "/repositories/1499947447/installation":
			_, _ = io.WriteString(w, `{"id":193863221,"account":`+orgOwner+`}`)
		case "/repositories/1499947447":
			w.Header().Set("X-RateLimit-Resource", "core")
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "999")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			_, _ = io.WriteString(w, `{"id":1499947447,"name":"sandbox","full_name":"pullcue/sandbox","owner":`+orgOwner+`}`)
		default:
			t.Errorf("GitHub: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	cfg := fullConfig(t)
	m := metrics.New("dev")
	var logs bytes.Buffer
	st, err := openStore(t.Context(), cfg, storeOptions(cfg, quietLog()))
	if err != nil {
		t.Fatal(err)
	}
	a, err := build(cfg, slog.New(slog.NewTextHandler(&logs, nil)), "dev", st, gh, NewSlackClient(cfg), m)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	waitingLook(t, a, time.Now().Add(-time.Hour))
	if err := timerNamed(t, a, looking).first(t.Context()); err != nil {
		t.Fatal(err)
	}
	if l, waits := lookOf(t, a.Records); !waits || l.Holder != "" || l.Fails != 0 {
		t.Errorf("the look is %+v, waits %v; want it to wait, with no claim and no failure", l, waits)
	}
	if want := `level=INFO msg="the looks at an account's repositories wait, because less than a fifth of its hourly calls to GitHub is left, which is kept for webhooks" component=look installation=193863221 repository=pullcue/sandbox`; !strings.Contains(logs.String(), want) {
		t.Errorf("the log lacks %q:\n%s", want, logs.String())
	}
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, metrics.Path, nil))
	if want := `pullcue_github_rate_limit_remaining{installation="193863221",resource="core"} 999`; !strings.Contains(w.Body.String(), want) {
		t.Errorf("the metrics lack %s", want)
	}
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
	a.CatchUp = catchup.NewRunner(catchup.Deps{Records: a.Records, GitHub: log, Now: clock, Log: quietLog(),
		Sleep: func(context.Context, time.Duration) {}})

	ctx := context.Background()
	if _, err := a.Records.ClaimLinkState(ctx, "expired", t0.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Records.ClaimLinkState(ctx, "current", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	runs := make(chan run)
	ts := a.timers()
	var intervals []time.Duration
	for _, tm := range ts {
		intervals = append(intervals, tm.interval)
	}
	if want := []time.Duration{catchup.Interval, catchup.LookInterval, poll.Interval, 24 * time.Hour, uninstallInterval, pass.WaitInterval, peopleleft.Interval, peopleleft.Interval}; !slices.Equal(intervals, want) {
		t.Fatalf("the timers' intervals are %v, want %v", intervals, want)
	}
	for i := range ts {
		if ts[i].component == "" {
			t.Errorf("the timer %q names no component for the log", ts[i].what)
		}
		ts[i].first = observed(ts[i].what+" first", ts[i].first, runs)
		ts[i].next = observed(ts[i].what+" next", ts[i].next, runs)
	}
	tickers := newFakeTickers(catchup.Interval, catchup.LookInterval, 24*time.Hour, uninstallInterval, pass.WaitInterval, peopleleft.Interval)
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
	if log.pages != 1 {
		t.Errorf("the pass at startup read %d pages, want 1", log.pages)
	}
	if ks := keys(t, a.Store, "link_states/"); !slices.Equal(ks, []string{"link_states/current"}) {
		t.Errorf("after the sweep %v", ks)
	}

	// A wake of the look runs it without a tick.
	a.Looker.Wake()
	if err := next(t, runs, looking+" next"); err != nil {
		t.Fatal(err)
	}

	// One interval later this replica's own pass is not recent: it runs.
	setClock(t0.Add(catchup.Interval))
	tickers.tick(catchup.Interval)
	if err := next(t, runs, "catch-up next"); err != nil {
		t.Fatal(err)
	}
	if log.pages != 2 {
		t.Errorf("the pass on the timer read %d pages, want 1", log.pages-1)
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
	if log.pages != 2 {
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
// PullCue was stopped, and keeps someone in another organisation of the enterprise,
// who can read an internal repository.
func TestPeopleLeftTimer(t *testing.T) {
	const internal = `{"id":6,"full_name":"pullcue/tools","private":true,"visibility":"internal"}`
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
		case "/orgs/pullcue/memberships/bob", "/orgs/pullcue/memberships/carol":
			w.WriteHeader(http.StatusNotFound)
		case "/user/2":
			_, _ = io.WriteString(w, `{"id":2,"login":"bob","type":"User"}`)
		case "/user/3":
			_, _ = io.WriteString(w, `{"id":3,"login":"carol","type":"User"}`)
		case "/installation/repositories":
			_, _ = io.WriteString(w, `{"repositories":[{"id":5,"full_name":"pullcue/site","visibility":"public"},`+internal+`]}`)
		case "/repositories/6":
			_, _ = io.WriteString(w, internal)
		case "/repos/pullcue/tools/collaborators/bob/permission":
			_, _ = io.WriteString(w, `{"permission":"none","user":{"id":2,"login":"bob"}}`)
		case "/repos/pullcue/tools/collaborators/carol/permission":
			_, _ = io.WriteString(w, `{"permission":"read","user":{"id":3,"login":"carol"}}`)
		default:
			t.Errorf("GitHub: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	ctx := t.Context()
	for id, login := range map[records.GitHubUserID]string{1: "alice", 2: "bob", 3: "carol"} {
		if _, err := a.Records.CreatePerson(ctx, records.Person{ID: id, Login: login}); err != nil {
			t.Fatal(err)
		}
	}
	if err := timerNamed(t, a, "checking for people who have left GitHub").first(ctx); err != nil {
		t.Fatal(err)
	}
	if got := keys(t, a.Store, "people"); !slices.Equal(got, []string{"people/1", "people/3", "people_check"}) {
		t.Errorf("stored %v, want alice, carol and the record of the check", got)
	}
}

// usersInfo is a Slack that answers users.info as given, and everything else.
func usersInfo(t *testing.T, answer http.HandlerFunc) *slackapp.Client {
	return slackStandIn(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/users.info" {
			return false
		}
		answer(w, r)
		return true
	})
}

// chatLeftApp is an app with one linked Slack user, whom a rule pings.
func chatLeftApp(t *testing.T, gh *githubapp.App, slack *slackapp.Client, log *slog.Logger, alertsTo string) *App {
	t.Helper()
	cfg := fullConfig(t)
	cfg.AlertsTo.UserID = alertsTo
	a, err := buildOver(t, cfg, log, "dev", gh, slack)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	user := chat.User{Tenant: "T1", ID: "U7"}
	if _, _, err := a.Records.PutLink(t.Context(), records.Link{GitHubUserID: 1, GitHubLogin: "alice", Chat: user, Source: records.SourceSelf}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Records.AddRule(t.Context(), records.Rule{Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}},
		Channel: chat.Channel{ID: "C1"}, Ping: records.Ping{User: user}}); err != nil {
		t.Fatal(err)
	}
	return a
}

func timerNamed(t *testing.T, a *App, what string) timer {
	t.Helper()
	ts := a.timers()
	i := slices.IndexFunc(ts, func(tm timer) bool { return tm.what == what })
	if i < 0 {
		t.Fatalf("no timer for %s", what)
	}
	return ts[i]
}

// What the timer's check makes of each of Slack's answers, through the app's own
// Slack client.
func TestPeopleLeftSlackTimer(t *testing.T) {
	for name, tt := range map[string]struct {
		answer http.HandlerFunc
		// removed is whether the user goes, and stops whether the check fails.
		removed, stops bool
	}{
		"deactivated":           {says(200, `{"ok":true,"user":{"id":"U7","name":"dana","deleted":true}}`), true, false},
		"active":                {says(200, `{"ok":true,"user":{"id":"U7","name":"dana","deleted":false}}`), false, false},
		"does not say":          {says(200, `{"ok":true,"user":{"id":"U7","name":"dana"}}`), false, false},
		"user_not_found":        {code("user_not_found"), false, false},
		"user_not_visible":      {code("user_not_visible"), false, false},
		"token_revoked":         {code("token_revoked"), false, true},
		"account_inactive":      {code("account_inactive"), false, true},
		"missing_scope":         {code("missing_scope"), false, true},
		"internal_error":        {code("internal_error"), false, true},
		"a code of no meaning":  {code("something_new"), false, true},
		"an error of a gateway": {says(502, `<html>`), false, true},
		"no answer":             {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			a := chatLeftApp(t, ownedApp(t, orgOwner, nil), usersInfo(t, tt.answer), quietLog(), "")
			ctx := t.Context()
			if err := timerNamed(t, a, "checking for people who have left Slack").first(ctx); (err != nil) != tt.stops {
				t.Errorf("err = %v, want a failure: %v", err, tt.stops)
			}
			_, linked, err := a.Records.Link(ctx, 1)
			if err != nil || linked == tt.removed {
				t.Errorf("linked %v, %v", linked, err)
			}
			if r, _, err := a.Records.Rule(ctx, 1); err != nil || (r.Ping == records.Ping{}) != tt.removed {
				t.Errorf("rule %+v, %v", r, err)
			}
			if c, err := a.Records.PeopleCheck(ctx); err != nil || c.ChatFinishedAt.IsZero() != tt.stops || !c.GitHubFinishedAt.IsZero() {
				t.Errorf("record %+v, %v", c, err)
			}
		})
	}
}

// The check and the event reach the same function, which knows Slack by its name and
// the user that alerts go to.
func TestSlackUserLeavesTheApp(t *testing.T) {
	for name, leave := range map[string]func(*App) error{
		"the check": func(a *App) error { return a.PeopleLeft.CheckChat(t.Context()) },
		"the event": func(a *App) error {
			a.UI.UserChanged(t.Context(), slackapp.UserChange{User: chat.User{Tenant: "T1", ID: "U7"}, Handle: "@dana", Deactivated: true})
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			posts := make(chan string, 10)
			a := chatLeftApp(t, ownedApp(t, orgOwner, nil), slackStandIn(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch r.URL.Path {
				case "/api/users.info":
					_, _ = io.WriteString(w, `{"ok":true,"user":{"id":"U7","name":"dana","deleted":true}}`)
				case "/api/chat.postMessage":
					posts <- r.FormValue("channel") + " " + r.FormValue("text")
					_, _ = io.WriteString(w, `{"ok":true,"channel":"C1","ts":"9.9"}`)
				default:
					return false
				}
				return true
			}), slog.New(slog.NewTextHandler(&logs, nil)), "U7")
			if err := leave(a); err != nil {
				t.Fatal(err)
			}
			if got, want := <-posts, "C1 PullCue removed the ping from the channel notification for acme/api, because <@U7>'s Slack account has been deactivated."; got != want {
				t.Errorf("posted %q, want %q", got, want)
			}
			if n := strings.Count(logs.String(), `msg="the Slack user that PULLCUE_ALERTS_TO names has been deactivated, so alerts reach nobody" component=peopleleft name=@dana chat_user=U7`); n != 1 {
				t.Errorf("warned %d times:\n%s", n, logs.String())
			}
			const line = `msg="checked for people who have left Slack" component=peopleleft checked=1 left=1 links_removed=1 pings_removed=1 not_answered_for=0`
			if strings.Contains(logs.String(), line) != (name == "the check") {
				t.Errorf("log:\n%s", logs.String())
			}
		})
	}
}

// A disabled user group is taken off the rules, in whichever workspace of an
// org-level install it is. Any other install has one workspace, which is not named.
func TestPeopleLeftUserGroups(t *testing.T) {
	const duty = `{"id":"S1","handle":"payments-duty","name":"Payments on call","date_delete":1}`
	for name, tt := range map[string]struct {
		auth string
		// groups are by team_id, and list the workspaces that must be asked about.
		groups map[string]string
	}{
		"one workspace": {workspaceAuth, map[string]string{"": duty}},
		"org-level": {`{"ok":true,"user":"pull_cue","user_id":"U0BOT","bot_id":"B1","enterprise_id":"E1","is_enterprise_install":true}`,
			map[string]string{"T1": "", "T2": duty}},
	} {
		t.Run(name, func(t *testing.T) {
			posts := make(chan string, 10)
			var asked atomic.Int32
			slack := slackStandIn(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch r.URL.Path {
				case "/api/auth.test":
					_, _ = io.WriteString(w, tt.auth)
				case "/api/auth.teams.list":
					_, _ = io.WriteString(w, `{"ok":true,"teams":[{"id":"T1","name":"Alpha"},{"id":"T2","name":"Beta"}]}`)
				case "/api/usergroups.list":
					groups, ok := tt.groups[r.FormValue("team_id")]
					if !ok {
						t.Errorf("asked about the workspace %q", r.FormValue("team_id"))
					}
					asked.Add(1)
					_, _ = io.WriteString(w, `{"ok":true,"usergroups":[`+groups+`]}`)
				case "/api/chat.postMessage":
					posts <- r.FormValue("text")
					_, _ = io.WriteString(w, `{"ok":true,"channel":"C1","ts":"9.9"}`)
				default:
					return false
				}
				return true
			})
			ctx := t.Context()
			if _, err := slack.CheckInstall(ctx); err != nil {
				t.Fatal(err)
			}
			a, err := buildOver(t, fullConfig(t), quietLog(), "dev", ownedApp(t, orgOwner, nil), slack)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = a.Close() })
			if _, err := a.Records.AddRule(ctx, records.Rule{Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}},
				Channel: chat.Channel{ID: "C1"}, Ping: records.Ping{Group: chat.Group{ID: "S1"}}}); err != nil {
				t.Fatal(err)
			}
			if err := a.PeopleLeft.CheckChat(ctx); err != nil {
				t.Fatal(err)
			}
			if got, want := <-posts, "PullCue removed the ping from the channel notification for acme/api, because the user group @payments-duty has been disabled in Slack."; got != want {
				t.Errorf("posted %q, want %q", got, want)
			}
			if n := int(asked.Load()); n != len(tt.groups) {
				t.Errorf("asked %d times, want %d", n, len(tt.groups))
			}
			if r, _, err := a.Records.Rule(ctx, 1); err != nil || r.Ping != (records.Ping{}) {
				t.Errorf("rule %+v, %v", r, err)
			}
		})
	}
}

// While the check for Slack goes on, the one for GitHub finishes, and a shutdown
// does not wait for Slack.
func TestPeopleLeftHalvesRunApart(t *testing.T) {
	asked := make(chan struct{})
	a := chatLeftApp(t, ownedApp(t, orgOwner, map[string]string{
		"/app/installations": "[" + installJSON(7, accountJSON(370073078, "pullcue")) + "]", "/app/installations/7/access_tokens": `{"token":"t","expires_at":"2099-01-01T00:00:00Z"}`,
		"/orgs/pullcue/members": `[{"id":1,"login":"alice","type":"User"}]`,
	}), usersInfo(t, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(asked)
		<-r.Context().Done()
	}), quietLog(), "")
	gitHub, chatHalf := timerNamed(t, a, "checking for people who have left GitHub"), timerNamed(t, a, "checking for people who have left Slack")
	runs := make(chan run, 2)
	gitHub.first, chatHalf.first = observed("GitHub", gitHub.first, runs), observed("Slack", chatHalf.first, runs)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wait := startTimers(ctx, quietLog(), newFakeTickers(peopleleft.Interval).start, []timer{chatHalf, gitHub})
	<-asked
	if err := next(t, runs, "GitHub"); err != nil {
		t.Error(err)
	}
	cancel()
	wait()
	if err := next(t, runs, "Slack"); !errors.Is(err, context.Canceled) {
		t.Errorf("the check for Slack returned %v", err)
	}
	if c, err := a.Records.PeopleCheck(t.Context()); err != nil || c.GitHubFinishedAt.IsZero() || !c.ChatFinishedAt.IsZero() {
		t.Errorf("record %+v, %v", c, err)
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
