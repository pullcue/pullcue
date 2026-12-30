// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package catchup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// The tests in this file are of what a pass does with each webhook that was missed.

func TestTodoFor(t *testing.T) {
	covered := map[string]bool{}
	for _, tt := range []struct {
		// event is with its action, if it has one.
		event string
		want  todo
	}{
		{"installation.created", askAgain},
		{"installation.deleted", askAgain},
		{"installation_repositories.added", askAgain},
		{"installation_repositories.removed", askAgain},
		{"organization.member_removed", askAgain},
		{"pull_request.opened", lookLater},
		{"pull_request.synchronize", lookLater},
		{"pull_request_review.submitted", lookLater},
		{"pull_request_review.dismissed", lookLater},
		{"status", lookLater},
		{"check_run.completed", lookLater},
		{"workflow_run.completed", lookLater},
		{"check_run.created", nothing},
		{"check_run.rerequested", nothing},
		{"workflow_run.requested", nothing},
		{"workflow_run.in_progress", nothing},
		{"ping", nothing},
		{"push", nothing},
	} {
		event, action, _ := strings.Cut(tt.event, ".")
		covered[event] = true
		a := githubapp.Attempt{Event: event, Action: action, StatusCode: 502, InstallationID: 7, RepositoryID: 100}
		if got := todoFor(a); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.event, got, tt.want)
		}
		// The status page and the alerts count one that started too.
		if got, want := AsksAgain(a), slices.Contains(events, event); got != want {
			t.Errorf("AsksAgain(%s) = %v, want %v", tt.event, got, want)
		}
		// PullCue could not decode it.
		refused := a
		refused.StatusCode = 400
		if got := todoFor(refused); got != nothing {
			t.Errorf("%s answered 400: %v, want nothing", tt.event, got)
		}
		// GitHub can leave out the installation and the repository.
		want := tt.want
		if want == lookLater {
			want = askAgain
		}
		for _, ids := range [][2]int64{{0, 0}, {7, 0}, {0, 100}} {
			a.InstallationID, a.RepositoryID = ids[0], ids[1]
			if got := todoFor(a); got != want {
				t.Errorf("%s with the installation %d and the repository %d: %v, want %v", tt.event, ids[0], ids[1], got, want)
			}
		}
	}
	for _, event := range events {
		if !covered[event] {
			t.Errorf("what is done with %s is not tested", event)
		}
	}
}

// Each repository that missed a change gets one record, with the times of the first and
// the newest, and the looker is woken once. The webhooks are not asked for.
func TestMissedChangesLeadToLooks(t *testing.T) {
	f := newFixture(t)
	at := func(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }
	in := func(installation, repository int64) {
		last := &f.log.attempts[len(f.log.attempts)-1]
		last.InstallationID, last.RepositoryID = installation, repository
	}
	f.log.fail("started", "check_run.created", at(1))
	f.log.fail("asked", "workflow_run.requested", at(1))
	f.log.fail("a", "check_run", at(2))
	f.log.fail("b", "pull_request.opened", at(3))
	in(7, 101)
	f.log.fail("c", "pull_request_review.submitted", at(4))
	in(8, 200)
	f.log.fail("d", "status", at(5))
	f.log.fail("e", "workflow_run", at(6))
	f.log.ok("f", "pull_request.closed", at(7))
	in(7, 102)
	f.log.fail("g", "check_run.created", at(8))
	in(7, 103)
	f.log.fail("h", "pull_request.opened", at(9))
	in(7, 104)
	f.log.ok("h", "pull_request.opened", at(10))
	in(7, 104)
	f.pass(t)
	f.wantAsked(t)
	f.wantLook(t, 7, 100, at(2), at(6))
	f.wantLook(t, 7, 101, at(3), at(3))
	f.wantLook(t, 8, 200, at(4), at(4))
	if looks, _, _ := f.db.Looks(ctx); len(looks) != 3 {
		t.Errorf("%d repositories are to be looked at, want 3: %+v", len(looks), looks)
	}
	if f.woken != 1 {
		t.Errorf("the looker was woken %d times, want once", f.woken)
	}
	if want := `level=INFO msg="catch-up pass finished" since=2026-12-17T09:55:00.000Z pages=1 attempts=11 to_look_at=3 asked=0 given_up=0 failed=0`; !strings.Contains(f.logged.String(), want) {
		t.Errorf("the log lacks %s:\n%s", want, f.logged)
	}

	// The next pass reads the last minutes again, and adds nothing.
	f.logged.Reset()
	f.clock.t = at(16)
	f.pass(t)
	f.wantAsked(t)
	if f.woken != 1 || !strings.Contains(f.logged.String(), "to_look_at=0 asked=0") {
		t.Errorf("the looker was woken %d times, and the second pass logged:\n%s", f.woken, f.logged)
	}
}

// The records are there when the looker is woken and when the first webhook is asked
// for, and the catch-up record has not moved then.
func TestLooksAreRecordedFirst(t *testing.T) {
	f := newFixture(t)
	f.log.fail("gone", "organization", t0.Add(time.Minute))
	f.log.fail("change", "pull_request", t0.Add(2*time.Minute))
	checked := 0
	check := func() {
		checked++
		f.wantLook(t, 7, 100, t0.Add(2*time.Minute), t0.Add(2*time.Minute))
		if c := f.record(t); !c.ReadTo.Equal(t0) {
			t.Errorf("the catch-up record is at %v already", c.ReadTo)
		}
	}
	f.run.wake = check
	f.log.onRedeliver = func(int64) { check() }
	f.pass(t)
	f.wantAsked(t, 1)
	if checked != 2 {
		t.Errorf("checked %d times, want at the wake and at the request", checked)
	}
}

// A look goes back to when GitHub first tried to deliver what was missed. What GitHub
// sent again does not say when that was.
func TestWhenAWebhookWasMissed(t *testing.T) {
	const left = `level=DEBUG msg="a missed webhook leads to no look at its repository, because GitHub's log does not show when it was first sent" github_delivery=a event=pull_request action="" installation=7 repository_id=100`
	at := func(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }
	// again is an attempt that GitHub made because it was asked, on a page that lacks
	// the first one.
	again := func(f *fixture, at time.Time) {
		f.log.fail("a", "pull_request", at)
		f.log.attempts[len(f.log.attempts)-1].Redelivery = true
	}
	recorded := func(t *testing.T, f *fixture, delivered time.Time) {
		if _, err := f.db.FirstRetry(ctx, "a", delivered, at(5), at(5).Add(RetryRecordLife)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name string
		log  func(t *testing.T, f *fixture)
		// want is the time of the look, which is zero if there is none.
		want time.Time
	}{
		{"the only attempt", func(_ *testing.T, f *fixture) { f.log.fail("a", "pull_request", at(1)) }, at(1)},
		{"the first of two attempts", func(_ *testing.T, f *fixture) {
			f.log.fail("a", "pull_request", at(1))
			f.log.fail("a", "pull_request", at(6))
		}, at(1)},
		{"the first attempt is before the stretch that is read", func(_ *testing.T, f *fixture) {
			f.log.fail("a", "pull_request", at(-60))
			f.log.fail("a", "pull_request", at(6))
		}, at(-60)},
		{"asked for by an earlier build, with the first attempt off the pages", func(t *testing.T, f *fixture) {
			recorded(t, f, at(-90))
			again(f, at(6))
		}, at(-90)},
		{"on record as earlier than on the pages", func(t *testing.T, f *fixture) {
			recorded(t, f, at(-90))
			f.log.fail("a", "pull_request", at(1))
		}, at(-90)},
		{"on record as later than on the pages", func(t *testing.T, f *fixture) {
			recorded(t, f, at(5))
			f.log.fail("a", "pull_request", at(1))
			f.log.fail("a", "pull_request", at(6))
		}, at(1)},
		{"sent again, with no record", func(_ *testing.T, f *fixture) { again(f, at(6)) }, time.Time{}},
		{"sent again, with a record that has no time", func(t *testing.T, f *fixture) {
			recorded(t, f, time.Time{})
			again(f, at(6))
		}, time.Time{}},
		{"on the pages, with a record that has no time", func(t *testing.T, f *fixture) {
			recorded(t, f, time.Time{})
			f.log.fail("a", "pull_request", at(1))
		}, at(1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			// The endpoint is proven.
			f.log.ok("ok", "check_run.created", at(10))
			tt.log(t, f)
			f.pass(t)
			f.wantAsked(t)
			if tt.want.IsZero() {
				f.wantNoLook(t)
				if f.woken != 0 {
					t.Error("the looker was woken")
				}
				if !strings.Contains(f.logged.String(), left) {
					t.Errorf("the log lacks %s:\n%s", left, f.logged)
				}
				return
			}
			if strings.Contains(f.logged.String(), left) {
				t.Errorf("the log has %s", left)
			}
			f.wantLook(t, 7, 100, tt.want, tt.want)
		})
	}
}

// One webhook is asked for when no other is and the newest attempt in the log failed.
func TestProvingTheEndpoint(t *testing.T) {
	at := func(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }
	for _, tt := range []struct {
		name string
		log  func(t *testing.T, f *fixture)
		// want is the GUID of the webhook that is asked for, or empty for none.
		want string
	}{
		{"the newest that was missed", func(_ *testing.T, f *fixture) {
			f.log.fail("b", "pull_request", at(2))
			f.log.fail("c", "status", at(3))
			f.log.fail("a", "check_run", at(1))
		}, "c"},
		{"one that leads to nothing by itself", func(_ *testing.T, f *fixture) {
			f.log.fail("a", "pull_request", at(1))
			f.log.fail("b", "check_run.created", at(2))
		}, "b"},
		{"the newest attempt was accepted", func(_ *testing.T, f *fixture) {
			f.log.fail("a", "pull_request", at(1))
			f.log.ok("b", "check_run.created", at(2))
		}, ""},
		// The status page and the alerts do not count it.
		{"someone tests the endpoint with a ping, which is accepted", func(_ *testing.T, f *fixture) {
			f.log.fail("b", "pull_request", at(1))
			f.log.fail("ping", "ping", at(2))
			f.log.ok("ping", "ping", at(3))
		}, "b"},
		{"a ping is accepted after a newer webhook was", func(_ *testing.T, f *fixture) {
			f.log.fail("a", "pull_request", at(1))
			f.log.ok("b", "pull_request", at(2))
			f.log.ok("ping", "ping", at(3))
		}, ""},
		{"an older attempt was accepted", func(_ *testing.T, f *fixture) {
			f.log.ok("b", "check_run.created", at(1))
			f.log.fail("a", "pull_request", at(2))
		}, "a"},
		{"another is asked for", func(_ *testing.T, f *fixture) {
			f.log.fail("gone", "organization", at(1))
			f.log.fail("a", "pull_request", at(2))
		}, "gone"},
		{"the newest attempt is of one that is not asked for", func(_ *testing.T, f *fixture) {
			f.log.fail("a", "pull_request", at(1))
			f.log.add("bad", "pull_request", at(2), "Invalid HTTP Response: 400", 400)
			f.log.fail("ping", "ping", at(3))
		}, "a"},
		{"nothing that was missed is asked for again", func(_ *testing.T, f *fixture) {
			f.log.add("bad", "pull_request", at(2), "Invalid HTTP Response: 400", 400)
			f.log.fail("ping", "ping", at(3))
		}, ""},
		{"nothing was missed in the stretch that is read", func(_ *testing.T, f *fixture) {
			f.log.fail("a", "pull_request", at(-6))
		}, ""},
		{"the newest attempt is of a webhook that was accepted before", func(_ *testing.T, f *fixture) {
			f.log.fail("a", "pull_request", at(1))
			f.log.ok("b", "pull_request", at(2))
			f.log.fail("b", "pull_request", at(3))
		}, "a"},
		{"by when it was missed, and not by its newest attempt", func(_ *testing.T, f *fixture) {
			f.log.fail("a", "pull_request", at(1))
			f.log.fail("b", "pull_request", at(2))
			f.log.fail("a", "pull_request", at(3))
		}, "b"},
		{"sent again, and nothing says since when it is missed", func(_ *testing.T, f *fixture) {
			f.log.fail("a", "pull_request", at(1))
			f.log.attempts[0].Redelivery = true
		}, ""},
		{"from before the first start", func(t *testing.T, f *fixture) {
			if err := f.db.PutCatchUp(ctx, records.CatchUp{ReadTo: t0, FinishedAt: t0, FirstStart: at(-1), RoundsBegun: true}); err != nil {
				t.Fatal(err)
			}
			f.log.fail("a", "pull_request", at(-2))
			// Someone asked for it on the GitHub App's page.
			f.log.fail("b", "pull_request", at(-24*60))
			f.log.fail("b", "pull_request", at(3))
		}, ""},
		{"from after the first start", func(t *testing.T, f *fixture) {
			if err := f.db.PutCatchUp(ctx, records.CatchUp{ReadTo: t0, FinishedAt: t0, FirstStart: at(-1), RoundsBegun: true}); err != nil {
				t.Fatal(err)
			}
			f.log.fail("a", "pull_request", at(-1))
		}, "a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			tt.log(t, f)
			f.pass(t)
			var asked []string
			for _, id := range f.log.redelivered {
				i := slices.IndexFunc(f.log.attempts, func(a githubapp.Attempt) bool { return a.ID == id })
				asked = append(asked, f.log.attempts[i].GUID)
			}
			if got := strings.Join(asked, " "); got != tt.want {
				t.Errorf("asked for %q, want %q", got, tt.want)
			}
			if tt.want != "" {
				if _, found, err := f.db.Retry(ctx, tt.want); err != nil || !found {
					t.Errorf("the request is on record: %v, %v", found, err)
				}
			}
		})
	}
}

// At a first start nothing is asked for to prove the endpoint, however the log looks.
func TestNoProofAtTheFirstStart(t *testing.T) {
	f := bare(t)
	started := f.clock.t
	f.log.fail("old", "pull_request", started.Add(-time.Hour))
	f.log.fail("recent", "pull_request", started.Add(-2*time.Minute))
	f.log.fail("new", "check_run.created", started.Add(30*time.Second))
	f.pass(t)
	f.wantAsked(t)
	// The next pass reads some of that again. Only what came after the start counts.
	f.clock.t = f.clock.t.Add(Interval)
	f.pass(t)
	f.wantAsked(t, 3)
}

// The webhook that proves the endpoint is asked for at each pass while it fails, for 24
// hours. The look that it led to at first is the only one.
func TestAProofThatKeepsFailing(t *testing.T) {
	f := newFixture(t)
	f.log.pageSize = 1
	f.log.fail("a", "pull_request", t0.Add(time.Minute))
	f.log.onRedeliver = func(int64) { f.log.fail("a", "pull_request", f.clock.t.Add(5*time.Second)) }
	first := f.clock.t
	for f.clock.t.Sub(first) <= RetryLimit+4*Interval {
		f.pass(t)
		if f.clock.t.Equal(first) {
			f.wantLook(t, 7, 100, t0.Add(time.Minute), t0.Add(time.Minute))
			f.looked(t, 7, 100)
		} else {
			f.wantNoLook(t)
		}
		f.clock.t = f.clock.t.Add(Interval)
	}
	if want := int(RetryLimit/Interval) + 1; len(f.log.redelivered) != want {
		t.Errorf("asked %d times, want %d", len(f.log.redelivered), want)
	}
	if n := strings.Count(f.logged.String(), "a missed webhook is given up after 24 hours"); n != 1 {
		t.Errorf("given up %d times, want once", n)
	}
	if n := strings.Count(f.logged.String(), "asked=0 given_up=1 failed=0"); n != 1 {
		t.Errorf("%d passes logged that they gave one up, want one", n)
	}
	if f.woken != 1 {
		t.Errorf("the looker was woken %d times, want once", f.woken)
	}
}

// A webhook that is given up is not asked for again to prove the endpoint. Another that
// was missed is.
func TestAProofBesideAWebhookThatIsGivenUp(t *testing.T) {
	for _, another := range []bool{false, true} {
		f := newFixture(t)
		old := f.clock.t.Add(-RetryLimit - time.Minute)
		if _, err := f.db.FirstRetry(ctx, "gone", old, old, old.Add(RetryRecordLife)); err != nil {
			t.Fatal(err)
		}
		f.log.fail("gone", "organization", t0.Add(2*time.Minute))
		want := "asked=0 given_up=1 failed=0"
		var asked []int64
		if another {
			asked = append(asked, f.log.fail("a", "check_run.created", t0.Add(time.Minute)))
			want = "asked=1 given_up=1 failed=0"
		}
		f.pass(t)
		f.wantAsked(t, asked...)
		if !strings.Contains(f.logged.String(), want) || strings.Count(f.logged.String(), "level=ERROR") != 1 {
			t.Errorf("logged:\n%s", f.logged)
		}
	}
}

// on has the fixture use a store, with a catch-up record that says the log was read to
// t0.
func (f *fixture) on(t *testing.T, st store.Store) {
	t.Helper()
	f.db = records.New(st)
	f.run.db = f.db
	if err := f.db.PutCatchUp(ctx, records.CatchUp{ReadTo: t0, FinishedAt: t0, RoundsBegun: true}); err != nil {
		t.Fatal(err)
	}
}

// If the record of one repository cannot be written, the pass fails and the stretch is
// read again. The rest is done all the same, and that is not done twice.
func TestALookThatCannotBeRecorded(t *testing.T) {
	f := newFixture(t)
	st := &unwritten{Memory: store.NewMemory(), key: "looks/7/100"}
	f.on(t, st)
	f.log.fail("a", "pull_request", t0.Add(time.Minute))
	f.log.fail("b", "pull_request", t0.Add(2*time.Minute))
	f.log.attempts[1].RepositoryID = 101
	gone := f.log.fail("gone", "installation_repositories.removed", t0.Add(3*time.Minute))
	if err := f.run.Pass(ctx); err == nil || !strings.Contains(err.Error(), "the repository 100") {
		t.Errorf("Pass = %v, want the failure at the repository 100", err)
	}
	if c := f.record(t); !c.ReadTo.Equal(t0) {
		t.Errorf("the catch-up record moved to %v", c.ReadTo)
	}
	f.wantLook(t, 7, 101, t0.Add(2*time.Minute), t0.Add(2*time.Minute))
	f.wantAsked(t)
	if f.woken != 1 {
		t.Errorf("the looker was woken %d times, want once", f.woken)
	}
	for _, want := range []string{`level=WARN msg="could not record that a repository missed webhooks" installation=7 repository_id=100 err="the store is down"`,
		`level=WARN msg="catch-up pass failed"`, "to_look_at=1 asked=0 given_up=0 failed=1"} {
		if !strings.Contains(f.logged.String(), want) {
			t.Errorf("the log lacks %s:\n%s", want, f.logged)
		}
	}

	f.looked(t, 7, 101)
	st.key = ""
	f.clock.t = f.clock.t.Add(Interval)
	f.pass(t)
	f.wantLook(t, 7, 100, t0.Add(time.Minute), t0.Add(time.Minute))
	f.wantAsked(t, gone)
	if l, waits := f.look(t, 7, 101); waits {
		t.Errorf("the repository 101 is to be looked at a second time: %+v", l)
	}
	if f.woken != 2 {
		t.Errorf("the looker was woken %d times, want once more", f.woken)
	}
}

// A pass that has failed asks for nothing to prove the endpoint, since the next one reads
// the stretch again.
func TestNoProofInAPassThatFails(t *testing.T) {
	f := newFixture(t)
	st := &unwritten{Memory: store.NewMemory(), key: "looks/7/100"}
	f.on(t, st)
	a := f.log.fail("a", "pull_request", t0.Add(time.Minute))
	if err := f.run.Pass(ctx); err == nil {
		t.Error("Pass succeeded")
	}
	f.wantAsked(t)
	st.key = ""
	f.pass(t)
	f.wantAsked(t, a)
}

// With no answer from the store about earlier requests, the pass fails and has done
// nothing.
func TestTheEarlierRequestsCannotBeRead(t *testing.T) {
	f := newFixture(t)
	f.on(t, unlisted{store.NewMemory()})
	f.log.fail("a", "pull_request", t0.Add(time.Minute))
	f.log.fail("gone", "organization", t0.Add(2*time.Minute))
	if err := f.run.Pass(ctx); err == nil {
		t.Error("Pass succeeded")
	}
	f.wantAsked(t)
	if c := f.record(t); !c.ReadTo.Equal(t0) || f.woken != 0 {
		t.Errorf("the catch-up record is at %v, and the looker was woken %d times", c.ReadTo, f.woken)
	}
}

// A short outage a few hours after a long one is dated at the short one, and a catch-up
// record from a week ago leads to a look at 3 days.
func TestOneOutageAfterAnother(t *testing.T) {
	f := newFixture(t)
	f.clock.t = t0.Add(7 * 24 * time.Hour)
	since := f.clock.t.Add(-LogLife)
	f.log.fail("lost", "pull_request", since.Add(-time.Minute))
	f.log.fail("a", "pull_request", since.Add(time.Minute))
	last := f.log.fail("b", "check_run", f.clock.t.Add(-time.Minute))
	f.pass(t)
	f.wantLook(t, 7, 100, since.Add(time.Minute), f.clock.t.Add(-time.Minute))
	f.wantAsked(t, last)
	f.looked(t, 7, 100)

	// The webhook that proves the endpoint arrives, and so do others for some hours.
	f.log.ok("b", "check_run", f.clock.t.Add(5*time.Second))
	for range 12 {
		f.clock.t = f.clock.t.Add(Interval)
		f.log.ok("ok"+f.clock.t.String(), "pull_request", f.clock.t.Add(-time.Minute))
		f.pass(t)
	}
	f.wantNoLook(t)
	short := f.clock.t.Add(time.Minute)
	f.log.fail("c", "pull_request", short)
	f.clock.t = f.clock.t.Add(3 * time.Minute)
	f.pass(t)
	f.wantLook(t, 7, 100, short, short)
}

// Two copies that read the log at the same moment add to one record, and what one of
// them adds late starts no second look.
func TestTwoCopiesPassAtOnce(t *testing.T) {
	f := newFixture(t)
	other := *f.run
	woken := 0
	other.wake = func() { woken++ }
	f.log.fail("a", "pull_request", t0.Add(time.Minute))
	f.log.fail("b", "check_run", t0.Add(2*time.Minute))
	f.run.github = &between{fakeLog: f.log, then: func() {
		if err := other.Pass(ctx); err != nil {
			t.Error(err)
		}
		f.looked(t, 7, 100)
	}}
	f.pass(t)
	f.wantNoLook(t)
	if woken != 1 || f.woken != 0 {
		t.Errorf("the lookers were woken %d and %d times, want the first alone", woken, f.woken)
	}
	// Each asked for the same webhook.
	f.wantAsked(t, 2, 2)
}

// between is the log for a copy that is overtaken after it has read it.
type between struct {
	*fakeLog
	then func()
}

func (b *between) Deliveries(ctx context.Context, cursor string) ([]githubapp.Attempt, string, error) {
	page, next, err := b.fakeLog.Deliveries(ctx, cursor)
	b.then()
	return page, next, err
}

// dying is a store that fails for good after some writes. The write that it fails at is
// made first, or not.
type dying struct {
	*store.Memory
	left  int
	after bool
	dead  bool
}

func (s *dying) write(f func() (store.Version, error)) (store.Version, error) {
	if s.dead {
		return "", errors.New("PullCue has stopped")
	}
	if s.left > 0 {
		s.left--
		return f()
	}
	s.dead = true
	if s.after {
		_, _ = f()
	}
	return "", errors.New("PullCue has stopped")
}

func (s *dying) Create(ctx context.Context, r store.Record) (store.Version, error) {
	return s.write(func() (store.Version, error) { return s.Memory.Create(ctx, r) })
}

func (s *dying) Put(ctx context.Context, r store.Record) (store.Version, error) {
	return s.write(func() (store.Version, error) { return s.Memory.Put(ctx, r) })
}

// PullCue stops at each write of a pass, and the next pass does the rest: every
// repository is to be looked at, from the first webhook it missed, and each webhook that
// says that something has gone is asked for.
func TestAPassThatIsCutOffAtEachWrite(t *testing.T) {
	stops := 0
	for _, after := range []bool{false, true} {
		for n, done := 0, false; !done; n++ {
			t.Run(fmt.Sprintf("after %d writes, the last made %v", n, after), func(t *testing.T) {
				f := newFixture(t)
				st := &dying{Memory: store.NewMemory(), left: n + 1, after: after}
				f.on(t, st)
				f.log.fail("a", "pull_request", t0.Add(time.Minute))
				f.log.fail("b", "check_run", t0.Add(2*time.Minute))
				f.log.fail("c", "pull_request", t0.Add(3*time.Minute))
				f.log.attempts[2].RepositoryID = 101
				x, y := f.log.fail("x", "organization", t0.Add(4*time.Minute)), f.log.fail("y", "organization", t0.Add(5*time.Minute))
				err := f.run.Pass(ctx)
				if (err != nil) != st.dead {
					t.Fatalf("Pass = %v, with the store dead: %v", err, st.dead)
				}
				if done = !st.dead; done {
					return
				}
				stops++
				// The next start.
				f.db = records.New(st.Memory)
				f.run.db = f.db
				f.clock.t = f.clock.t.Add(time.Minute)
				f.pass(t)
				f.wantLook(t, 7, 100, t0.Add(time.Minute), t0.Add(2*time.Minute))
				f.wantLook(t, 7, 101, t0.Add(3*time.Minute), t0.Add(3*time.Minute))
				for _, id := range []int64{x, y} {
					if !slices.Contains(f.log.redelivered, id) {
						t.Errorf("the attempt %d was not asked for: %v", id, f.log.redelivered)
					}
				}
				if first, err := f.db.FirstDelivered(ctx); err != nil || len(first) != 2 {
					t.Errorf("on record as asked for: %v, %v", first, err)
				}
			})
		}
	}
	if stops != 10 {
		t.Errorf("%d stops, want one before and one after each of 5 writes", stops)
	}
}

// PullCue is told to stop once a pass has written down what is to be looked at. It asks
// for nothing, and the next pass goes on from there.
func TestStoppedBeforeAsking(t *testing.T) {
	f := newFixture(t)
	f.log.fail("a", "pull_request", t0.Add(time.Minute))
	gone := f.log.fail("gone", "organization", t0.Add(2*time.Minute))
	stopping, stop := context.WithCancel(ctx)
	f.run.wake = stop
	if err := f.run.Pass(stopping); err != nil {
		t.Errorf("Pass: %v", err)
	}
	f.wantAsked(t)
	if want := "level=INFO msg=\"catch-up was cut short, because PullCue is shutting down; the next pass does the rest\" since=2026-12-17T09:55:00.000Z missed=2 to_look_at=1 asked=0\n"; !strings.HasSuffix(f.logged.String(), want) || strings.Count(f.logged.String(), "\n") != 1 {
		t.Errorf("logged:\n%s", f.logged)
	}
	if c := f.record(t); !c.ReadTo.Equal(t0) {
		t.Errorf("the catch-up record moved to %v", c.ReadTo)
	}
	f.looked(t, 7, 100)
	f.pass(t)
	f.wantAsked(t, gone)
	f.wantNoLook(t)
}

// Late notifications wait while a look or a webhook that was asked for is still to come,
// for whichever ends last.
func TestLateNotificationsWaitForBoth(t *testing.T) {
	for _, lookFirst := range []bool{true, false} {
		f := newFixture(t)
		f.log.fail("a", "pull_request", t0.Add(time.Minute))
		f.log.fail("gone", "organization", t0.Add(2*time.Minute))
		waits := func(want bool) {
			t.Helper()
			if got, err := f.db.Retrying(ctx, f.clock.t.Add(-10*time.Minute)); err != nil || got != want {
				t.Errorf("Retrying = %v, %v; want %v", got, err, want)
			}
		}
		waits(false)
		f.pass(t)
		waits(true)
		ends := []func(){func() { f.looked(t, 7, 100) }, func() {
			if err := f.db.DeleteRetry(ctx, "gone"); err != nil {
				t.Fatal(err)
			}
		}}
		if !lookFirst {
			slices.Reverse(ends)
		}
		ends[0]()
		waits(true)
		ends[1]()
		waits(false)
	}
}
