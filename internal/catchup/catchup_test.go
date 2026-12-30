// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package catchup

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// The real app is what the runner reads in production.
var _ GitHub = (*githubapp.App)(nil)

var (
	ctx = context.Background()
	// t0 is when the catch-up record of most tests says the log was read to.
	t0 = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
)

// fakeLog is a delivery log. It serves its attempts newest first, pageSize at
// a time, and records what it is asked.
type fakeLog struct {
	attempts []githubapp.Attempt
	pageSize int
	// failPage makes that page (counting from 1 in each pass) fail.
	failPage int
	// failRedeliver makes asking for these attempts fail.
	failRedeliver map[int64]bool
	// onRedeliver, if set, runs after a successful request, to add the
	// attempt GitHub would make.
	onRedeliver func(id int64)

	pages       int
	redelivered []int64
	nextID      int64
}

func (f *fakeLog) Deliveries(_ context.Context, cursor string) ([]githubapp.Attempt, string, error) {
	f.pages++
	if f.pages == f.failPage {
		return nil, "", errors.New("GitHub GET /app/hook/deliveries: 502")
	}
	all := slices.Clone(f.attempts)
	slices.SortFunc(all, func(a, b githubapp.Attempt) int {
		if earlier(a, b) {
			return 1
		}
		if earlier(b, a) {
			return -1
		}
		return 0
	})
	start := 0
	if cursor != "" {
		start, _ = strconv.Atoi(cursor)
	}
	size := f.pageSize
	if size == 0 {
		size = 100
	}
	end := min(start+size, len(all))
	next := ""
	if end < len(all) {
		next = strconv.Itoa(end)
	}
	return all[start:end], next, nil
}

func (f *fakeLog) Redeliver(ctx context.Context, id int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.failRedeliver[id] {
		return errors.New("GitHub POST /app/hook/deliveries/attempts: 502")
	}
	f.redelivered = append(f.redelivered, id)
	if f.onRedeliver != nil {
		f.onRedeliver(id)
	}
	return nil
}

// add appends an attempt and returns its ID. IDs rise with each call. An event
// such as installation.created names its action too. Those that GitHub names a
// repository for are of the repository 100 in the installation 7.
func (f *fakeLog) add(guid, event string, at time.Time, status string, code int) int64 {
	f.nextID++
	event, action, _ := strings.Cut(event, ".")
	a := githubapp.Attempt{
		ID: f.nextID, GUID: guid, DeliveredAt: at, Redelivery: slices.ContainsFunc(f.attempts, func(a githubapp.Attempt) bool { return a.GUID == guid }),
		Status: status, StatusCode: code, Event: event, Action: action, InstallationID: 7, RepositoryID: 100,
	}
	switch event {
	case "organization", "installation", "installation_repositories", "ping":
		a.InstallationID, a.RepositoryID = 0, 0
	case "check_run", "workflow_run":
		a.Action = cmp.Or(action, "completed")
	}
	f.attempts = append(f.attempts, a)
	return f.nextID
}

func (f *fakeLog) ok(guid, event string, at time.Time) int64 {
	return f.add(guid, event, at, "OK", 200)
}

func (f *fakeLog) fail(guid, event string, at time.Time) int64 {
	return f.add(guid, event, at, "502 ", 502)
}

// clock is a settable time.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

type fixture struct {
	log   *fakeLog
	clock *clock
	db    *records.DB
	run   *Runner
	// logged is what the runner logs, from DEBUG up.
	logged *bytes.Buffer
	// woken counts how often the looker was woken.
	woken int
	// slept is each time the runner waited, which moves the clock on.
	slept []time.Duration
}

// newFixture returns a runner whose catch-up record says the log was read
// to t0, and whose clock is 15 minutes later.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := bare(t)
	if err := f.db.PutCatchUp(ctx, records.CatchUp{ReadTo: t0, FinishedAt: t0, RoundsBegun: true}); err != nil {
		t.Fatal(err)
	}
	return f
}

// bare returns a runner with no catch-up record.
func bare(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{log: &fakeLog{}, clock: &clock{t: t0.Add(15 * time.Minute)}, db: records.New(store.NewMemory()), logged: &bytes.Buffer{}}
	log := slog.New(slog.NewTextHandler(f.logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f.run = NewRunner(Deps{Records: f.db, GitHub: f.log, Now: f.clock.now, Log: log, Wake: func() { f.woken++ },
		Sleep: func(_ context.Context, d time.Duration) {
			f.slept = append(f.slept, d)
			f.clock.t = f.clock.t.Add(d)
		}})
	return f
}

func (f *fixture) pass(t *testing.T) {
	t.Helper()
	if err := f.run.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}
}

func (f *fixture) record(t *testing.T) records.CatchUp {
	t.Helper()
	c, found, err := f.db.CatchUp(ctx)
	if err != nil || !found {
		t.Fatalf("CatchUp: found %v, %v", found, err)
	}
	return c
}

func (f *fixture) wantAsked(t *testing.T, ids ...int64) {
	t.Helper()
	if !slices.Equal(f.log.redelivered, ids) {
		t.Errorf("redelivered %v, want %v", f.log.redelivered, ids)
	}
}

// look gives the look that waits at a repository.
func (f *fixture) look(t *testing.T, installation, repository int64) (l records.Look, waits bool) {
	t.Helper()
	looks, damaged, err := f.db.Looks(ctx)
	if err != nil || len(damaged) > 0 {
		t.Fatalf("Looks: %v, %v", damaged, err)
	}
	for _, l := range looks {
		if int64(l.Installation) == installation && int64(l.Repository) == repository {
			return l, true
		}
	}
	return records.Look{}, false
}

// wantLook checks that a repository waits to be looked at, by the times of the first
// and the newest webhook that it missed.
func (f *fixture) wantLook(t *testing.T, installation, repository int64, first, newest time.Time) {
	t.Helper()
	l, waits := f.look(t, installation, repository)
	if !waits || !l.FirstMissed.Equal(first) || !l.NewestMissed.Equal(newest) {
		t.Errorf("the look at %d is %+v, waits %v; want %v to %v", repository, l, waits, first, newest)
	}
}

// wantNoLook checks that no repository waits to be looked at.
func (f *fixture) wantNoLook(t *testing.T) {
	t.Helper()
	if looks, damaged, err := f.db.Looks(ctx); err != nil || len(looks)+len(damaged) > 0 {
		t.Errorf("to be looked at: %+v, %v, %v", looks, damaged, err)
	}
}

// looked marks a repository as looked at, or given up, which is the same.
func (f *fixture) looked(t *testing.T, installation, repository int64) {
	t.Helper()
	l, waits := f.look(t, installation, repository)
	if !waits {
		t.Fatalf("the repository %d does not wait", repository)
	}
	l, claimed, err := f.db.ClaimLook(ctx, l, "a", l.NewestMissed.Add(time.Hour))
	if err != nil || !claimed {
		t.Fatalf("ClaimLook: %v, %v", claimed, err)
	}
	if ended, err := f.db.EndLook(ctx, l); err != nil || !ended {
		t.Fatalf("EndLook: %v, %v", ended, err)
	}
}

// At its first start PullCue waits a minute, and then asks for the webhooks
// that installing the GitHub App sent, which setup mode refused, however old
// they are. Of the others it takes only those in the overlap, and for one about a pull
// request it records that the repository is to be looked at.
func TestFirstStart(t *testing.T) {
	f := bare(t)
	started := f.clock.t
	const refused = "Service Unavailable"
	installed := f.log.add("installed", "installation.created", started.Add(-2*24*time.Hour), refused, 503)
	f.log.add("uninstalled", "installation.deleted", started.Add(-24*time.Hour), refused, 503)
	f.log.add("removed", "installation_repositories.removed", started.Add(-20*time.Minute), refused, 503)
	f.log.add("old", "pull_request", started.Add(-15*time.Minute), refused, 503)
	added := f.log.add("added", "installation_repositories.added", started.Add(-10*time.Minute), refused, 503)
	f.log.fail("taken later", "installation.created", started.Add(-9*time.Minute))
	f.log.ok("taken later", "installation.created", started.Add(-8*time.Minute))
	f.log.fail("ping", "ping", started.Add(-time.Minute))
	recent := f.log.fail("recent", "organization", started.Add(-time.Minute))
	f.log.fail("change", "pull_request", started.Add(-2*time.Minute))
	f.pass(t)
	f.wantAsked(t, installed, added, recent)
	f.wantLook(t, 7, 100, started.Add(-2*time.Minute), started.Add(-2*time.Minute))
	if !slices.Equal(f.slept, []time.Duration{SetupWait}) {
		t.Errorf("waited %v, want %v once", f.slept, SetupWait)
	}
	read := started.Add(SetupWait)
	if c, want := f.record(t), (records.CatchUp{ReadTo: read, FinishedAt: read, FirstStart: started, RoundsBegun: true}); c != want {
		t.Errorf("record %+v, want %+v", c, want)
	}

	// The next pass starts from the record, and neither waits nor looks
	// further back.
	f.log.redelivered = nil
	f.log.ok("recent", "organization", read.Add(time.Second))
	f.clock.t = f.clock.t.Add(Interval)
	f.pass(t)
	f.wantAsked(t)
	if len(f.slept) != 1 {
		t.Errorf("waited %v", f.slept)
	}
	if c := f.record(t); !c.FirstStart.Equal(started) || c.SetupPending {
		t.Errorf("record %+v, want the first start at %v and nothing pending", c, started)
	}
}

// Someone who starts with an empty store can have a long log. The first pass
// reads no more of it than any other.
func TestFirstStartOnALongLog(t *testing.T) {
	f := bare(t)
	f.log.pageSize = 2
	for i := range 20 {
		f.log.ok("g"+strconv.Itoa(i), "pull_request", f.clock.t.Add(-time.Duration(i+1)*time.Hour))
	}
	f.pass(t)
	if f.log.pages != 1 {
		t.Errorf("read %d pages, want 1", f.log.pages)
	}
}

// A pass that PullCue's own stop cuts short is not a failure. It says so in one
// line, however many webhooks are left, and the next pass asks for those.
func TestStoppedWhileAsking(t *testing.T) {
	f := newFixture(t)
	var ids []int64
	for i := range 20 {
		ids = append(ids, f.log.fail("g"+strconv.Itoa(i), "organization", t0.Add(time.Duration(i+1)*time.Second)))
	}
	before := f.record(t)
	stopping, cancel := context.WithCancel(ctx)
	defer cancel()
	f.log.onRedeliver = func(int64) {
		if len(f.log.redelivered) == 3 {
			cancel()
		}
	}
	if err := f.run.Pass(stopping); err != nil {
		t.Errorf("Pass: %v", err)
	}
	if n := len(f.log.redelivered); n != 3 {
		t.Errorf("asked for %d webhooks, want 3", n)
	}
	logged := f.logged.String()
	if strings.Contains(logged, "level=WARN") || strings.Contains(logged, "level=ERROR") ||
		strings.Count(logged, "catch-up was cut short, because PullCue is shutting down") != 1 {
		t.Errorf("logged:\n%s", logged)
	}
	if got := f.record(t); got != before {
		t.Errorf("record %+v, want %+v as before", got, before)
	}

	f.log.onRedeliver, f.log.redelivered = nil, nil
	f.pass(t)
	got := slices.Clone(f.log.redelivered)
	slices.Sort(got)
	if !slices.Equal(got, ids) {
		t.Errorf("the next pass asked for %v, want %v", got, ids)
	}
}

// The timer's pass asks for what setup mode refused if the one at startup
// could not, without another wait.
func TestFirstStartTriedAgain(t *testing.T) {
	f := bare(t)
	started := f.clock.t
	id := f.log.fail("installed", "installation.created", started.Add(-time.Hour))
	f.log.failPage = 1
	if err := f.run.Pass(ctx); err == nil {
		t.Fatal("the pass succeeded without the log")
	}
	if c, want := f.record(t), (records.CatchUp{ReadTo: started, FinishedAt: started, FirstStart: started, SetupPending: true, RoundsBegun: true}); c != want {
		t.Errorf("record %+v, want %+v", c, want)
	}
	f.log.failPage = 0
	f.clock.t = f.clock.t.Add(Interval)
	if err := f.run.TimedPass(ctx); err != nil {
		t.Fatal(err)
	}
	f.wantAsked(t, id)
	if len(f.slept) != 1 {
		t.Errorf("waited %v, want once", f.slept)
	}
}

// PullCue stopped during the wait asks for nothing. It waits again at the next
// start, however much later that is, since setup mode may have run in between.
func TestStoppedDuringTheFirstWait(t *testing.T) {
	f := bare(t)
	started := f.clock.t
	id := f.log.fail("installed", "installation.created", started.Add(-time.Hour))
	stopping, stop := context.WithCancel(ctx)
	wait := f.run.sleep
	f.run.sleep = func(context.Context, time.Duration) { stop() }
	if err := f.run.Pass(stopping); err != nil {
		t.Fatal(err)
	}
	f.wantAsked(t)
	if c := f.record(t); !c.SetupPending || !c.ReadTo.Equal(started) {
		t.Errorf("record %+v", c)
	}

	f.clock.t = started.Add(10 * time.Minute)
	f.run.sleep = wait
	f.pass(t)
	f.wantAsked(t, id)
	if !slices.Equal(f.slept, []time.Duration{SetupWait}) {
		t.Errorf("waited %v, want %v once", f.slept, SetupWait)
	}
}

// A copy whose wait is over leaves alone what another has asked for meanwhile.
func TestFirstPassByAnotherCopy(t *testing.T) {
	f := bare(t)
	started := f.clock.t
	f.log.fail("installed", "installation.created", started.Add(-time.Hour))
	f.run.sleep = func(_ context.Context, d time.Duration) {
		f.clock.t = f.clock.t.Add(d)
		if err := f.db.PutCatchUp(ctx, records.CatchUp{ReadTo: f.clock.t, FinishedAt: f.clock.t, FirstStart: started, RoundsBegun: true}); err != nil {
			t.Fatal(err)
		}
	}
	f.pass(t)
	f.wantAsked(t)
}

// The wait ends when its time is over or PullCue stops.
func TestSleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		sleep(t.Context(), time.Minute)
		if d := time.Since(start); d != time.Minute {
			t.Errorf("waited %v, want a minute", d)
		}
		stopped, stop := context.WithCancel(t.Context())
		stop()
		sleep(stopped, time.Hour)
		if d := time.Since(start); d != time.Minute {
			t.Errorf("waited on after the stop, %v in all", d)
		}
	})
}

func TestSuccessesNeedNothing(t *testing.T) {
	f := newFixture(t)
	f.log.ok("a", "pull_request", t0.Add(time.Minute))
	f.log.ok("b", "check_run", t0.Add(2*time.Minute))
	start := f.clock.t
	f.pass(t)
	f.wantAsked(t)
	if c := f.record(t); !c.ReadTo.Equal(start) {
		t.Errorf("read to %v, want the pass's start %v", c.ReadTo, start)
	}
}

func TestFailedDeliveryAskedOnce(t *testing.T) {
	f := newFixture(t)
	id := f.log.fail("a", "organization", t0.Add(time.Minute))
	f.pass(t)
	f.wantAsked(t, id)

	first, err := f.db.FirstRetry(ctx, "a", t0, f.clock.t.Add(time.Hour), time.Time{})
	if err != nil || !first.Equal(t0.Add(15*time.Minute)) {
		t.Errorf("retried delivery first asked %v, %v; want the pass's time", first, err)
	}
	if got, found, err := f.db.Retry(ctx, "a"); err != nil || !found || !got.Equal(t0.Add(time.Minute)) {
		t.Errorf("retried delivery first attempted %v, %v, %v; want the attempt's time", got, found, err)
	}
}

// The record keeps the time of a delivery's first attempt, not of the attempt
// that is asked for, and a later pass does not change it.
func TestFirstAttemptKept(t *testing.T) {
	f := newFixture(t)
	first := t0.Add(time.Minute)
	f.log.fail("a", "organization", first)
	f.log.fail("a", "organization", t0.Add(10*time.Minute))
	for range 2 {
		f.pass(t)
		if got, found, err := f.db.Retry(ctx, "a"); err != nil || !found || !got.Equal(first) {
			t.Errorf("first attempted %v, %v, %v; want %v", got, found, err, first)
		}
		f.clock.t = f.clock.t.Add(Interval)
		f.log.fail("a", "organization", f.clock.t.Add(-time.Minute))
	}
}

func TestLaterSuccessNeedsNothing(t *testing.T) {
	f := newFixture(t)
	f.log.fail("a", "pull_request", t0.Add(time.Minute))
	f.log.ok("a", "pull_request", t0.Add(2*time.Minute))
	f.pass(t)
	f.wantAsked(t)
}

func TestSuccessBeforeTheWindowCounts(t *testing.T) {
	// The original succeeded before the window, and someone asked for it
	// again by hand, which failed. It was handled once, so it needs nothing.
	f := newFixture(t)
	f.log.ok("a", "pull_request", t0.Add(-time.Hour))
	f.log.fail("a", "pull_request", t0.Add(time.Minute))
	f.pass(t)
	f.wantAsked(t)
}

func TestTwoFailedAttemptsOneRequest(t *testing.T) {
	f := newFixture(t)
	f.log.fail("a", "organization", t0.Add(time.Minute))
	latest := f.log.fail("a", "organization", t0.Add(3*time.Minute))
	f.pass(t)
	f.wantAsked(t, latest)
}

func TestOldestFirst(t *testing.T) {
	f := newFixture(t)
	c := f.log.fail("c", "installation.deleted", t0.Add(3*time.Minute))
	a := f.log.fail("a", "organization", t0.Add(time.Minute))
	f.log.fail("b", "installation_repositories.removed", t0.Add(2*time.Minute))
	b := f.log.fail("b", "installation_repositories.removed", t0.Add(4*time.Minute))
	// Same second: the attempt GitHub made first goes first.
	d := f.log.fail("d", "organization", t0.Add(5*time.Minute))
	e := f.log.fail("e", "organization", t0.Add(5*time.Minute))
	f.pass(t)
	// b's first attempt is older than c's, so b goes before c, by its
	// latest attempt.
	f.wantAsked(t, a, b, c, d, e)
}

func TestPagingStopsAtTheRecord(t *testing.T) {
	f := newFixture(t)
	f.log.pageSize = 2
	// Newest first: page 1 is e and d, page 2 is c and b (b reaches back
	// past the record less the overlap), page 3 is a.
	f.log.ok("a", "pull_request", t0.Add(-2*time.Hour))
	f.log.ok("b", "pull_request", t0.Add(-time.Hour))
	f.log.ok("c", "pull_request", t0.Add(time.Minute))
	f.log.ok("d", "pull_request", t0.Add(2*time.Minute))
	f.log.ok("e", "pull_request", t0.Add(3*time.Minute))
	f.pass(t)
	if f.log.pages != 2 {
		t.Errorf("read %d pages, want 2", f.log.pages)
	}
}

func TestPagingReadsToTheEnd(t *testing.T) {
	f := newFixture(t)
	f.log.pageSize = 2
	var want []int64
	for i := range 5 {
		want = append(want, f.log.fail("g"+strconv.Itoa(i), "organization", t0.Add(time.Duration(i+1)*time.Minute)))
	}
	f.pass(t)
	if f.log.pages != 3 {
		t.Errorf("read %d pages, want 3", f.log.pages)
	}
	f.wantAsked(t, want...)
}

func TestOverlap(t *testing.T) {
	f := newFixture(t)
	inside := f.log.fail("inside", "organization", t0.Add(-Overlap+time.Second))
	f.log.fail("before", "organization", t0.Add(-Overlap-time.Second))
	f.log.fail("edge", "organization", t0.Add(-Overlap))
	f.pass(t)
	f.wantAsked(t, inside)
}

func TestNoFurtherThanTheLog(t *testing.T) {
	f := newFixture(t)
	f.clock.t = t0.Add(10 * 24 * time.Hour)
	f.log.pageSize = 1
	kept := f.log.fail("kept", "organization", f.clock.t.Add(-LogLife+time.Hour))
	f.log.fail("dropped", "organization", f.clock.t.Add(-LogLife-time.Hour))
	f.log.fail("older", "organization", f.clock.t.Add(-LogLife-2*time.Hour))
	f.pass(t)
	f.wantAsked(t, kept)
	if f.log.pages != 2 {
		t.Errorf("read %d pages, want 2", f.log.pages)
	}
}

func TestRetryLimit(t *testing.T) {
	f := newFixture(t)
	old := f.clock.t.Add(-RetryLimit - time.Minute)
	if _, err := f.db.FirstRetry(ctx, "a", old, old, time.Time{}); err != nil {
		t.Fatal(err)
	}
	f.log.fail("a", "organization", t0.Add(time.Minute))
	b := f.log.fail("b", "organization", t0.Add(2*time.Minute))
	f.pass(t)
	f.wantAsked(t, b)
	if c := f.record(t); !c.ReadTo.Equal(t0.Add(15 * time.Minute)) {
		t.Errorf("giving up stopped the record moving: %+v", c)
	}
}

// TestADeliveryNotedAndNotAskedFor covers a pass that stopped between its records
// and its requests, on a machine that then stayed down for longer than RetryLimit.
func TestADeliveryNotedAndNotAskedFor(t *testing.T) {
	f := newFixture(t)
	a := f.log.fail("a", "organization", t0.Add(time.Minute))
	if _, err := f.db.FirstRetry(ctx, "a", t0.Add(time.Minute), f.clock.t, f.clock.t.Add(RetryRecordLife)); err != nil {
		t.Fatal(err)
	}
	f.clock.t = f.clock.t.Add(RetryLimit + time.Hour)
	f.pass(t)
	f.wantAsked(t, a)

	// GitHub sent it again and it failed, which is the end of it.
	f.log.fail("a", "organization", f.clock.t.Add(5*time.Second))
	f.clock.t = f.clock.t.Add(Interval)
	f.pass(t)
	f.wantAsked(t, a)
}

func TestDeliveryThatKeepsFailing(t *testing.T) {
	f := newFixture(t)
	f.log.fail("a", "organization", t0.Add(time.Minute))
	// Each redelivery fails again a few seconds after it is asked for.
	f.log.onRedeliver = func(int64) { f.log.fail("a", "organization", f.clock.t.Add(5*time.Second)) }

	firstAsk := f.clock.t
	passes := 0
	for f.clock.t.Sub(firstAsk) <= RetryLimit+2*Interval {
		f.pass(t)
		passes++
		f.clock.t = f.clock.t.Add(Interval)
	}
	// Asked at every pass up to and including 24 hours after the first, and
	// never after.
	want := int(RetryLimit/Interval) + 1
	if len(f.log.redelivered) != want {
		t.Errorf("asked %d times in %d passes, want %d", len(f.log.redelivered), passes, want)
	}
	// Each request names the newest attempt.
	for i, id := range f.log.redelivered {
		if i > 0 && id <= f.log.redelivered[i-1] {
			t.Errorf("request %d names attempt %d, not the newest", i, id)
		}
	}
}

// Every missed delivery has its record before GitHub is asked for the first, so
// that late notifications wait for them all.
func TestRecordsBeforeTheFirstRequest(t *testing.T) {
	f := newFixture(t)
	guids := []string{"a", "b", "c"}
	for i, guid := range guids {
		f.log.fail(guid, "organization", t0.Add(time.Duration(i+1)*time.Minute))
	}
	f.log.onRedeliver = func(id int64) {
		for _, guid := range guids {
			if _, found, err := f.db.Retry(ctx, guid); err != nil || !found {
				t.Errorf("%s has a record %v, %v when attempt %d is asked for", guid, found, err, id)
			}
		}
	}
	f.pass(t)
	f.wantAsked(t, 1, 2, 3)
}

// unwritten fails to create the record under its key.
type unwritten struct {
	*store.Memory
	key string
}

func (s *unwritten) Create(ctx context.Context, r store.Record) (store.Version, error) {
	if r.Key == s.key {
		return "", errors.New("the store is down")
	}
	return s.Memory.Create(ctx, r)
}

// A delivery whose record cannot be written is not asked for, and the next pass
// reads the same stretch again.
func TestADeliveryWithoutItsRecordIsNotAskedFor(t *testing.T) {
	f := newFixture(t)
	s := &unwritten{Memory: store.NewMemory(), key: "retries/a"}
	f.db = records.New(s)
	f.run.db = f.db
	if err := f.db.PutCatchUp(ctx, records.CatchUp{ReadTo: t0, FinishedAt: t0, RoundsBegun: true}); err != nil {
		t.Fatal(err)
	}
	a := f.log.fail("a", "organization", t0.Add(time.Minute))
	b := f.log.fail("b", "organization", t0.Add(2*time.Minute))
	if err := f.run.Pass(ctx); err == nil {
		t.Error("Pass succeeded without a record")
	}
	f.wantAsked(t, b)
	if c := f.record(t); !c.ReadTo.Equal(t0) {
		t.Errorf("record moved to %v", c.ReadTo)
	}
	s.key = ""
	f.pass(t)
	f.wantAsked(t, b, a, b)
}

func TestFailedRedeliveryKeepsTheRecord(t *testing.T) {
	f := newFixture(t)
	a := f.log.fail("a", "organization", t0.Add(time.Minute))
	b := f.log.fail("b", "organization", t0.Add(2*time.Minute))
	f.log.failRedeliver = map[int64]bool{a: true}
	if err := f.run.Pass(ctx); err == nil {
		t.Fatal("Pass succeeded with a failed request")
	}
	// The other delivery is still asked for.
	f.wantAsked(t, b)
	if c := f.record(t); !c.ReadTo.Equal(t0) {
		t.Errorf("record moved to %v after a failed request", c.ReadTo)
	}

	// The next pass reads the same stretch again and asks for a.
	f.log.failRedeliver = nil
	f.clock.t = f.clock.t.Add(Interval)
	f.pass(t)
	f.wantAsked(t, b, a, b)
	if c := f.record(t); !c.ReadTo.Equal(f.clock.t) {
		t.Errorf("record at %v, want %v", c.ReadTo, f.clock.t)
	}
}

func TestFailedListKeepsTheRecord(t *testing.T) {
	f := newFixture(t)
	f.log.pageSize = 1
	f.log.failPage = 2
	f.log.fail("a", "organization", t0.Add(time.Minute))
	f.log.fail("b", "organization", t0.Add(2*time.Minute))
	if err := f.run.Pass(ctx); err == nil {
		t.Fatal("Pass succeeded with a failed list")
	}
	f.wantAsked(t)
	if c := f.record(t); !c.ReadTo.Equal(t0) {
		t.Errorf("record moved to %v after a failed list", c.ReadTo)
	}
}

func TestOnlyHandledEvents(t *testing.T) {
	f := newFixture(t)
	f.log.fail("ping", "ping", t0.Add(time.Minute))
	f.log.fail("push", "push", t0.Add(2*time.Minute))
	org := f.log.fail("org", "organization", t0.Add(3*time.Minute))
	f.pass(t)
	f.wantAsked(t, org)
}

func TestUndecodablePayloadNotAsked(t *testing.T) {
	f := newFixture(t)
	f.log.add("bad", "organization", t0.Add(time.Minute), "Invalid HTTP Response: 400", 400)
	// Answered 400 once and later failed another way: the latest decides.
	f.log.add("then502", "organization", t0.Add(2*time.Minute), "Invalid HTTP Response: 400", 400)
	later := f.log.fail("then502", "organization", t0.Add(3*time.Minute))
	f.log.fail("then400", "organization", t0.Add(4*time.Minute))
	f.log.add("then400", "organization", t0.Add(5*time.Minute), "Invalid HTTP Response: 400", 400)
	f.pass(t)
	f.wantAsked(t, later)
}

func TestHandlerFailureAsked(t *testing.T) {
	// A webhook PullCue answered 500 so that it is sent again.
	f := newFixture(t)
	id := f.log.add("a", "organization", t0.Add(time.Minute), "Invalid HTTP Response: 500", 500)
	f.pass(t)
	f.wantAsked(t, id)
}

func TestEventsCoverTheSpec(t *testing.T) {
	want := append(slices.Clone(githubapp.CurrentSpec().Events), "installation", "installation_repositories")
	slices.Sort(want)
	got := slices.Sorted(slices.Values(events))
	if !slices.Equal(got, want) {
		t.Errorf("events %v, want %v", got, want)
	}
}

func TestGroupsInAnyOrder(t *testing.T) {
	// GitHub lists newest first, but grouping does not rely on it.
	at := func(id int64, minutes int, status string) githubapp.Attempt {
		return githubapp.Attempt{ID: id, GUID: "a", Event: "pull_request", DeliveredAt: t0.Add(time.Duration(minutes) * time.Minute), Status: status}
	}
	gs := groups([]githubapp.Attempt{at(1, 1, "502 "), at(3, 3, "502 "), at(2, 2, "502 ")}, t0)
	if len(gs) != 1 || gs[0].first.ID != 1 || gs[0].latest.ID != 3 || gs[0].ok {
		t.Errorf("groups = %+v", gs)
	}
}

func TestTimedPass(t *testing.T) {
	tests := []struct {
		name string
		// finished is how long before the clock the last pass finished.
		finished time.Duration
		wantRun  bool
	}{
		{"this replica's own pass, one interval ago", Interval, true},
		{"its own pass, a little under an interval ago because it took a while", Interval - time.Minute, true},
		{"exactly the recent limit ago", Recent, true},
		{"another replica's pass, a minute ago", time.Minute, false},
		{"another replica's pass, just under the recent limit ago", Recent - time.Second, false},
		{"a pass with a time ahead of this replica's clock", -time.Minute, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := bare(t)
			before := records.CatchUp{ReadTo: t0, FinishedAt: f.clock.t.Add(-tt.finished), RoundsBegun: true}
			if err := f.db.PutCatchUp(ctx, before); err != nil {
				t.Fatal(err)
			}
			id := f.log.fail("missed", "organization", t0.Add(time.Minute))
			if err := f.run.TimedPass(ctx); err != nil {
				t.Fatalf("TimedPass: %v", err)
			}
			c := f.record(t)
			if tt.wantRun {
				f.wantAsked(t, id)
				if !c.ReadTo.Equal(f.clock.t) || !c.FinishedAt.Equal(f.clock.t) {
					t.Errorf("record %+v, want both times %v", c, f.clock.t)
				}
				return
			}
			if f.log.pages != 0 {
				t.Errorf("a skipped pass read %d pages", f.log.pages)
			}
			f.wantAsked(t)
			if !c.ReadTo.Equal(before.ReadTo) || !c.FinishedAt.Equal(before.FinishedAt) {
				t.Errorf("a skipped pass changed the record to %+v", c)
			}
		})
	}
}

// With no record yet, the timer's pass starts catch-up as the startup pass
// would, taking no notice of an old webhook about a pull request.
func TestTimedPassFirstStart(t *testing.T) {
	f := bare(t)
	f.log.fail("old", "pull_request", t0)
	if err := f.run.TimedPass(ctx); err != nil {
		t.Fatal(err)
	}
	f.wantAsked(t)
	f.wantNoLook(t)
	if c := f.record(t); !c.ReadTo.Equal(f.clock.t) || c.FirstStart.IsZero() {
		t.Errorf("record %+v, want read to %v", c, f.clock.t)
	}
}

// Finished is told when a pass last succeeded, by any copy, and not of a pass that
// failed.
func TestFinished(t *testing.T) {
	f := bare(t)
	var told []time.Time
	f.run.finished = func(at time.Time) { told = append(told, at) }
	want := func(when string, times ...time.Time) {
		t.Helper()
		if !slices.EqualFunc(told, times, time.Time.Equal) {
			t.Errorf("%s: told %v, want %v", when, told, times)
		}
		told = nil
	}
	first := f.clock.t
	f.pass(t)
	want("the first pass", first, first.Add(SetupWait))
	f.clock.t = first.Add(Interval)
	f.pass(t)
	want("the second", first.Add(SetupWait), f.clock.t)
	second := f.clock.t
	f.clock.t = second.Add(time.Minute)
	if err := f.run.TimedPass(ctx); err != nil {
		t.Fatal(err)
	}
	want("a pass that is skipped", second)
	f.log.failPage = f.log.pages + 1
	if err := f.run.Pass(ctx); err == nil {
		t.Fatal("the pass succeeded")
	}
	want("a pass that fails", second)
}

// After an upgrade the passes leave the time to which the log had been read until the
// first rounds have used it. That a pass finished is recorded all the same.
func TestAPassBeforeTheRoundsBegin(t *testing.T) {
	f := bare(t)
	if err := f.db.PutCatchUp(ctx, records.CatchUp{ReadTo: t0, FinishedAt: t0, FirstStart: t0}); err != nil {
		t.Fatal(err)
	}
	f.pass(t)
	want := records.CatchUp{ReadTo: t0, FinishedAt: f.clock.t, FirstStart: t0}
	if got := f.record(t); got != want {
		t.Errorf("the record is %+v, want %+v", got, want)
	}

	if err := f.db.ChangeCatchUp(ctx, func(c *records.CatchUp) { c.RoundsBegun = true }); err != nil {
		t.Fatal(err)
	}
	f.clock.t = f.clock.t.Add(Interval)
	f.pass(t)
	want = records.CatchUp{ReadTo: f.clock.t, FinishedAt: f.clock.t, FirstStart: t0, RoundsBegun: true}
	if got := f.record(t); got != want {
		t.Errorf("after the rounds began, the record is %+v, want %+v", got, want)
	}
}
