// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package catchup

import (
	"bytes"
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
	// t0 is when the last pass of most tests finished.
	t0 = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
)

// pageSize is how many attempts GitHub puts on a page of its log.
const pageSize = 100

// fakeLog is a delivery log, whose attempts are added in the order of their time. It
// serves the first page alone, and records what it is asked.
type fakeLog struct {
	t        *testing.T
	attempts []githubapp.Attempt
	// down makes the next read of the log fail.
	down bool
	// failRedeliver makes asking for these attempts fail.
	failRedeliver map[int64]bool
	// onRedeliver, if set, runs after a successful request, to add the
	// attempt GitHub would make.
	onRedeliver func(id int64)

	reads int
	// asked are the attempts that GitHub was asked to send again, by GUID and ID.
	asked []string
}

func (f *fakeLog) Deliveries(_ context.Context, cursor string) ([]githubapp.Attempt, string, error) {
	if cursor != "" {
		f.t.Errorf("asked for the page %q", cursor)
	}
	f.reads++
	if f.down {
		f.down = false
		return nil, "", errors.New("GitHub GET /app/hook/deliveries: 502")
	}
	page := slices.Clone(f.attempts[max(0, len(f.attempts)-pageSize):])
	slices.Reverse(page)
	return page, "more", nil
}

func (f *fakeLog) Redeliver(ctx context.Context, id int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.failRedeliver[id] {
		return errors.New("GitHub POST /app/hook/deliveries/attempts: 502")
	}
	f.asked = append(f.asked, f.attempts[id-1].GUID+" "+strconv.FormatInt(id, 10))
	if f.onRedeliver != nil {
		f.onRedeliver(id)
	}
	return nil
}

// add appends an attempt, and returns its ID. IDs rise with each call. An event such as
// installation.created names its action too.
func (f *fakeLog) add(guid, event string, at time.Time, status string, code int) int64 {
	event, action, _ := strings.Cut(event, ".")
	f.attempts = append(f.attempts, githubapp.Attempt{
		ID: int64(len(f.attempts) + 1), GUID: guid, DeliveredAt: at, Event: event, Action: action, Status: status, StatusCode: code,
		Redelivery: slices.ContainsFunc(f.attempts, func(a githubapp.Attempt) bool { return a.GUID == guid }),
	})
	return int64(len(f.attempts))
}

func (f *fakeLog) ok(guid, event string, at time.Time) int64 {
	return f.add(guid, event, at, "OK", 200)
}

func (f *fakeLog) fail(guid, event string, at time.Time) int64 {
	return f.add(guid, event, at, "502 ", 502)
}

type fixture struct {
	log *fakeLog
	now time.Time
	db  *records.DB
	run *Runner
	// logged is what the runner logs, from DEBUG up.
	logged *bytes.Buffer
	// slept is each time the runner waited, which moves the clock on.
	slept []time.Duration
}

// newFixture returns a runner whose catch-up record says that a pass finished at t0, and
// whose clock is 15 minutes later.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := bare(t)
	f.put(t, records.CatchUp{ReadTo: t0, FinishedAt: t0, FirstStart: t0.Add(-24 * time.Hour), RoundsBegun: true})
	return f
}

// bare returns a runner with no catch-up record.
func bare(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{log: &fakeLog{t: t}, now: t0.Add(Interval), db: records.New(store.NewMemory()), logged: &bytes.Buffer{}}
	log := slog.New(slog.NewTextHandler(f.logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f.run = NewRunner(Deps{Records: f.db, GitHub: f.log, Now: func() time.Time { return f.now }, Log: log,
		Sleep: func(_ context.Context, d time.Duration) {
			f.slept = append(f.slept, d)
			f.now = f.now.Add(d)
		}})
	return f
}

func (f *fixture) put(t *testing.T, c records.CatchUp) {
	t.Helper()
	if err := f.db.PutCatchUp(ctx, c); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) pass(t *testing.T) {
	t.Helper()
	if err := f.run.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}
}

func (f *fixture) wantRecord(t *testing.T, when string, want records.CatchUp) {
	t.Helper()
	if c, found, err := f.db.CatchUp(ctx); err != nil || !found || c != want {
		t.Errorf("%s: the record is %+v, %v, %v; want %+v", when, c, found, err, want)
	}
}

// wantAsked checks what GitHub was asked to send again since the last time it was checked,
// each as the webhook's GUID and the attempt's ID.
func (f *fixture) wantAsked(t *testing.T, when string, want ...string) {
	t.Helper()
	if !slices.Equal(f.log.asked, want) {
		t.Errorf("%s: asked for %q, want %q", when, f.log.asked, want)
	}
	f.log.asked = nil
}

// At its first start PullCue waits a minute, and then asks for the webhooks that
// installing the GitHub App sent, which setup mode refused, however old they are. It asks
// for no other, whatever the log has, since nothing from before the start is told.
func TestFirstStart(t *testing.T) {
	f := bare(t)
	started := f.now
	const refused = "Service Unavailable"
	f.log.add("installed", "installation.created", started.Add(-2*24*time.Hour), refused, 503)
	f.log.add("uninstalled", "installation.deleted", started.Add(-24*time.Hour), refused, 503)
	f.log.add("removed", "installation_repositories.removed", started.Add(-20*time.Minute), refused, 503)
	f.log.add("added", "installation_repositories.added", started.Add(-10*time.Minute), refused, 503)
	f.log.fail("taken later", "installation.created", started.Add(-9*time.Minute))
	f.log.ok("taken later", "installation.created", started.Add(-8*time.Minute))
	f.log.fail("change", "pull_request", started.Add(-2*time.Minute))
	f.log.fail("ping", "ping", started.Add(-time.Minute))
	f.log.fail("since", "organization", started.Add(time.Second))
	f.pass(t)
	f.wantAsked(t, "the first pass", "installed 1", "added 4")
	if !slices.Equal(f.slept, []time.Duration{SetupWait}) {
		t.Errorf("waited %v, want %v once", f.slept, SetupWait)
	}
	read := started.Add(SetupWait)
	f.wantRecord(t, "after the first pass", records.CatchUp{ReadTo: read, FinishedAt: read, FirstStart: started, RoundsBegun: true})

	// The next one waits for nothing, and goes by the newest webhook.
	f.now = f.now.Add(Interval)
	f.pass(t)
	f.wantAsked(t, "the next", "since 9")
	if len(f.slept) != 1 {
		t.Errorf("waited %v", f.slept)
	}
	f.wantRecord(t, "after the next", records.CatchUp{ReadTo: f.now, FinishedAt: f.now, FirstStart: started, RoundsBegun: true})
}

// A pass that PullCue's own stop cuts short is not a failure. The next one asks for the
// rest.
func TestStoppedWhileAsking(t *testing.T) {
	f := bare(t)
	started := f.now
	for i := range 5 {
		f.log.fail("g"+strconv.Itoa(i), "installation.created", started.Add(-time.Hour))
	}
	stopping, cancel := context.WithCancel(ctx)
	defer cancel()
	f.log.onRedeliver = func(id int64) {
		f.log.ok(f.log.attempts[id-1].GUID, "installation.created", f.now)
		if len(f.log.asked) == 3 {
			cancel()
		}
	}
	if err := f.run.Pass(stopping); err != nil {
		t.Errorf("Pass: %v", err)
	}
	f.wantAsked(t, "before the stop", "g0 1", "g1 2", "g2 3")
	if logged := f.logged.String(); strings.Contains(logged, "level=WARN") || strings.Contains(logged, "level=ERROR") {
		t.Errorf("logged:\n%s", logged)
	}
	f.wantRecord(t, "after the stop", records.CatchUp{ReadTo: started, FinishedAt: started, FirstStart: started, SetupPending: true, RoundsBegun: true})
	f.pass(t)
	f.wantAsked(t, "after the next start", "g3 4", "g4 5")
}

// The timer's pass asks for what setup mode refused if the one at startup
// could not, without another wait.
func TestFirstStartTriedAgain(t *testing.T) {
	f := bare(t)
	started := f.now
	f.log.fail("installed", "installation.created", started.Add(-time.Hour))
	f.log.fail("added", "installation_repositories.added", started.Add(-time.Hour))
	pending := records.CatchUp{ReadTo: started, FinishedAt: started, FirstStart: started, SetupPending: true, RoundsBegun: true}
	f.log.down = true
	if err := f.run.Pass(ctx); err == nil {
		t.Error("the pass succeeded without the log")
	}
	f.wantRecord(t, "without the log", pending)

	// One of them cannot be asked for.
	f.log.failRedeliver = map[int64]bool{1: true}
	f.now = f.now.Add(Interval)
	if err := f.run.TimedPass(ctx); err == nil {
		t.Error("the pass succeeded with a request that failed")
	}
	f.wantAsked(t, "while one cannot be asked for", "added 2")
	f.wantRecord(t, "while one cannot be asked for", pending)

	f.log.failRedeliver = nil
	f.now = f.now.Add(Interval)
	if err := f.run.TimedPass(ctx); err != nil {
		t.Error(err)
	}
	f.wantAsked(t, "once both can", "installed 1", "added 2")
	if len(f.slept) != 1 {
		t.Errorf("waited %v, want once", f.slept)
	}
}

// PullCue stopped during the wait asks for nothing. It waits again at the next
// start, however much later that is, since setup mode may have run in between.
func TestStoppedDuringTheFirstWait(t *testing.T) {
	f := bare(t)
	started := f.now
	f.log.fail("installed", "installation.created", started.Add(-time.Hour))
	stopping, stop := context.WithCancel(ctx)
	wait := f.run.Sleep
	f.run.Sleep = func(context.Context, time.Duration) { stop() }
	if err := f.run.Pass(stopping); err != nil {
		t.Fatal(err)
	}
	f.wantAsked(t, "before the stop")
	f.wantRecord(t, "after the stop", records.CatchUp{ReadTo: started, FinishedAt: started, FirstStart: started, SetupPending: true, RoundsBegun: true})

	f.now = started.Add(10 * time.Minute)
	f.run.Sleep = wait
	f.pass(t)
	f.wantAsked(t, "after the next start", "installed 1")
	if !slices.Equal(f.slept, []time.Duration{SetupWait}) {
		t.Errorf("waited %v, want %v once", f.slept, SetupWait)
	}
}

// A copy whose wait is over leaves alone what another has asked for meanwhile.
func TestFirstPassByAnotherCopy(t *testing.T) {
	f := bare(t)
	started := f.now
	f.log.fail("installed", "installation.created", started.Add(-time.Hour))
	f.run.Sleep = func(_ context.Context, d time.Duration) {
		f.now = f.now.Add(d)
		f.log.ok("installed", "installation.created", f.now)
		f.put(t, records.CatchUp{ReadTo: f.now, FinishedAt: f.now, FirstStart: started, RoundsBegun: true})
	}
	f.pass(t)
	f.wantAsked(t, "after the other copy")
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

// GitHub is asked to send the newest webhook again if none of its attempts was accepted,
// and never one from before the first start, unless installing the GitHub App sent it.
func TestTheNewestWebhook(t *testing.T) {
	at := func(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }
	const undecodable = "Invalid HTTP Response: 400"
	for _, tt := range []struct {
		name string
		log  func(*fakeLog)
		// want is the webhook that is asked for and its attempt, or empty for none.
		want string
	}{
		{"an empty log", func(*fakeLog) {}, ""},
		{"accepted", func(l *fakeLog) {
			l.fail("a", "pull_request", at(1))
			l.ok("b", "pull_request", at(2))
		}, ""},
		{"not accepted", func(l *fakeLog) {
			l.fail("a", "check_run", at(1))
			l.ok("b", "pull_request", at(2))
			l.fail("c", "status", at(3))
		}, "c 3"},
		{"PullCue answered 500", func(l *fakeLog) { l.add("a", "organization", at(1), "Invalid HTTP Response: 500", 500) }, "a 1"},
		{"one that a pass would leave alone", func(l *fakeLog) { l.fail("a", "check_run.created", at(1)) }, "a 1"},
		{"hours before the pass", func(l *fakeLog) { l.fail("a", "pull_request", at(-300)) }, "a 1"},
		{"accepted when it was sent again", func(l *fakeLog) {
			l.fail("a", "pull_request", at(1))
			l.ok("a", "pull_request", at(2))
		}, ""},
		{"accepted, and someone had it sent again", func(l *fakeLog) {
			l.ok("a", "pull_request", at(1))
			l.fail("a", "pull_request", at(2))
		}, ""},
		{"by its latest attempt", func(l *fakeLog) {
			l.fail("a", "pull_request", at(1))
			l.fail("a", "pull_request", at(2))
		}, "a 2"},
		{"an older one was sent again since, and accepted", func(l *fakeLog) {
			l.fail("a", "pull_request", at(1))
			l.fail("b", "pull_request", at(2))
			l.ok("a", "pull_request", at(3))
		}, "b 2"},
		{"an older one was sent again since, and not accepted", func(l *fakeLog) {
			l.fail("a", "pull_request", at(1))
			l.ok("b", "pull_request", at(2))
			l.fail("a", "pull_request", at(3))
		}, ""},
		// The status page and the alerts do not count these three.
		{"a ping is newer, and accepted", func(l *fakeLog) {
			l.fail("a", "pull_request", at(1))
			l.fail("ping", "ping", at(2))
			l.ok("ping", "ping", at(3))
		}, "a 1"},
		{"a ping is newer, and not accepted", func(l *fakeLog) {
			l.ok("a", "pull_request", at(1))
			l.fail("ping", "ping", at(2))
		}, ""},
		{"PullCue could not decode a newer one", func(l *fakeLog) {
			l.fail("a", "pull_request", at(1))
			l.add("b", "pull_request", at(2), undecodable, 400)
		}, "a 1"},
		{"PullCue could not decode it, and then failed at it", func(l *fakeLog) {
			l.add("a", "pull_request", at(1), undecodable, 400)
			l.fail("a", "pull_request", at(2))
		}, "a 2"},
		{"only one that PullCue does not use", func(l *fakeLog) { l.fail("a", "push", at(1)) }, ""},
		{"from before the first start", func(l *fakeLog) { l.fail("a", "pull_request", at(-25*60)) }, ""},
		{"from before the first start, and someone had it sent again", func(l *fakeLog) {
			l.fail("a", "pull_request", at(-25*60))
			l.fail("a", "pull_request", at(1))
		}, ""},
		{"at the first start", func(l *fakeLog) { l.fail("a", "pull_request", at(-24*60)) }, "a 1"},
		{"from before the first start, and installing the GitHub App sent it", func(l *fakeLog) {
			l.fail("a", "installation.created", at(-25*60))
			l.fail("a", "installation.created", at(1))
		}, "a 2"},
		{"from before the first start, and it says that the GitHub App was uninstalled", func(l *fakeLog) {
			l.fail("a", "installation.deleted", at(-25*60))
		}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			tt.log(f.log)
			f.pass(t)
			var want []string
			if tt.want != "" {
				want = []string{tt.want}
			}
			f.wantAsked(t, "the pass", want...)
			f.wantRecord(t, "after it", records.CatchUp{ReadTo: f.now, FinishedAt: f.now, FirstStart: t0.Add(-24 * time.Hour), RoundsBegun: true})
			if f.log.reads != 1 {
				t.Errorf("read the log %d times", f.log.reads)
			}
		})
	}
}

// On a quiet deployment whose webhooks do not arrive, PullCue asks for the same one at
// each pass until it is accepted, also once its first attempt has left the page.
func TestTheNewestWebhookKeepsFailing(t *testing.T) {
	f := newFixture(t)
	f.log.fail("older", "pull_request", t0.Add(time.Minute))
	f.log.fail("a", "pull_request", t0.Add(2*time.Minute))
	f.log.onRedeliver = func(int64) { f.log.fail("a", "pull_request", f.now.Add(5*time.Second)) }
	for i := range pageSize + 10 {
		f.pass(t)
		f.wantAsked(t, "a pass", "a "+strconv.Itoa(i+2))
		f.now = f.now.Add(Interval)
	}
	f.log.onRedeliver = nil
	f.log.ok("a", "pull_request", f.now)
	f.pass(t)
	f.wantAsked(t, "once it is accepted")
}

// A pass that fails says so, and the next one does the same again.
func TestAPassThatFails(t *testing.T) {
	f := newFixture(t)
	before := records.CatchUp{ReadTo: t0, FinishedAt: t0, FirstStart: t0.Add(-24 * time.Hour), RoundsBegun: true}
	f.log.fail("a", "pull_request", t0.Add(time.Minute))
	f.log.down = true
	if err := f.run.Pass(ctx); err == nil {
		t.Error("the pass succeeded without the log")
	}
	f.wantRecord(t, "without the log", before)
	f.log.failRedeliver = map[int64]bool{1: true}
	if err := f.run.Pass(ctx); err == nil {
		t.Error("the pass succeeded with a request that failed")
	}
	f.wantRecord(t, "with a request that failed", before)
	f.wantAsked(t, "while GitHub fails")
	f.log.failRedeliver = nil
	f.pass(t)
	f.wantAsked(t, "afterwards", "a 1")
}

func TestAsksAgain(t *testing.T) {
	want := append(slices.Clone(githubapp.CurrentSpec().Events), "installation", "installation_repositories")
	slices.Sort(want)
	if got := slices.Sorted(slices.Values(events)); !slices.Equal(got, want) {
		t.Errorf("events %v, want %v", got, want)
	}
	for _, tt := range []struct {
		event, action    string
		code             int
		want, afterSetup bool
	}{
		{"pull_request", "opened", 502, true, false},
		{"pull_request", "opened", 400, false, false},
		{"ping", "", 502, false, false},
		{"push", "", 502, false, false},
		{"installation", "created", 503, true, true},
		{"installation", "deleted", 503, true, false},
		{"installation_repositories", "added", 503, true, true},
		{"installation_repositories", "removed", 503, true, false},
	} {
		a := githubapp.Attempt{Event: tt.event, Action: tt.action, StatusCode: tt.code}
		if got := AsksAgain(a); got != tt.want {
			t.Errorf("AsksAgain(%s.%s, %d) = %v", tt.event, tt.action, tt.code, got)
		}
		if got := AsksAfterSetup(a); got != tt.afterSetup {
			t.Errorf("AsksAfterSetup(%s.%s) = %v", tt.event, tt.action, got)
		}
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
			record := records.CatchUp{ReadTo: t0, FinishedAt: f.now.Add(-tt.finished), RoundsBegun: true}
			f.put(t, record)
			f.log.fail("a", "organization", t0.Add(time.Minute))
			if err := f.run.TimedPass(ctx); err != nil {
				t.Fatalf("TimedPass: %v", err)
			}
			var asked []string
			if tt.wantRun {
				asked = []string{"a 1"}
				record.ReadTo, record.FinishedAt = f.now, f.now
			}
			f.wantAsked(t, "the timer's pass", asked...)
			f.wantRecord(t, "after it", record)
			if f.log.reads != len(asked) {
				t.Errorf("read the log %d times", f.log.reads)
			}
		})
	}
}

// With no record yet, the timer's pass does what the one at startup would.
func TestTimedPassFirstStart(t *testing.T) {
	f := bare(t)
	started := f.now
	f.log.fail("old", "pull_request", t0)
	f.log.fail("installed", "installation.created", t0)
	if err := f.run.TimedPass(ctx); err != nil {
		t.Fatal(err)
	}
	f.wantAsked(t, "the timer's pass", "installed 2")
	f.wantRecord(t, "after it", records.CatchUp{ReadTo: f.now, FinishedAt: f.now, FirstStart: started, RoundsBegun: true})
}

// After an upgrade the passes leave the time to which the log had been read until the
// first rounds have used it. That a pass finished is recorded all the same.
func TestAPassBeforeTheRoundsBegin(t *testing.T) {
	f := bare(t)
	f.put(t, records.CatchUp{ReadTo: t0, FinishedAt: t0, FirstStart: t0})
	f.pass(t)
	f.wantRecord(t, "before", records.CatchUp{ReadTo: t0, FinishedAt: f.now, FirstStart: t0})

	if err := f.db.ChangeCatchUp(ctx, func(c *records.CatchUp) { c.RoundsBegun = true }); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(Interval)
	f.pass(t)
	f.wantRecord(t, "afterwards", records.CatchUp{ReadTo: f.now, FinishedAt: f.now, FirstStart: t0, RoundsBegun: true})
}
