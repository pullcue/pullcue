// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package poll

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/githubapp/githubtest"
	"github.com/pullcue/pullcue/internal/pass"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

// The passes that a round makes in production.
var _ Passes = (*pass.Runner)(nil)

const (
	desk = records.DeliveryName("desk")
	day  = 24 * 60
)

var (
	ctx                           = context.Background()
	open, failing, closed, merged = githubtest.Open, githubtest.Failing, githubtest.Closed, githubtest.Merged
)

// fixture is GitHub, a store and any number of copies of PullCue, on the clock of a
// synctest bubble. GitHub has one installation, 7, on the whole account acme.
type fixture struct {
	*testing.T
	begun time.Time
	mem   *store.Memory
	db    *records.DB
	gh    *githubtest.GitHub

	mu sync.Mutex
	// logged is what every copy logs, from DEBUG up, and made each pass, as its pull
	// request and the time at which it dates what it finds.
	logged bytes.Buffer
	made   []string
}

func (f *fixture) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.logged.Write(p)
}

// inBubble runs a test in a bubble, whose clock begins at at(0) and stands still while
// anything works.
func inBubble(t *testing.T, test func(*fixture)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		mem := store.NewMemory()
		f := &fixture{T: t, begun: time.Now(), mem: mem, db: records.New(mem), gh: githubtest.NewGitHub()}
		f.gh.Accounts = []githubapp.Installation{account(7, "acme")}
		test(f)
	})
}

func account(id int64, login string) githubapp.Installation {
	return githubapp.Installation{ID: id, Account: githubapp.Account{ID: id * 100, Login: login, Type: "Organization"}, RepositorySelection: "all"}
}

func (f *fixture) now() time.Time { return t0.Add(time.Since(f.begun)) }

// until lets the time pass.
func (f *fixture) until(t time.Time) {
	f.Helper()
	d := t.Sub(f.now())
	if d < 0 {
		f.Fatalf("it is after %v already", t)
	}
	time.Sleep(d)
}

// repo makes a repository of acme that the installation covers. The author is told of
// its pull requests, and a channel is sent those that need a review.
func (f *fixture) repo(id int64) *githubtest.Repo {
	f.Helper()
	r := f.gh.Repo(id)
	f.gh.Covers[id] = 7
	if _, err := f.db.CreatePersonRepo(ctx, records.PersonRepo{Person: githubtest.Author, Repository: records.RepositoryID(id), RepositoryName: r.Name,
		State: records.RepoOn, Filters: settings.DefaultFilters(), ChangedAt: t0}); err != nil {
		f.Fatal(err)
	}
	if _, err := f.db.AddRule(ctx, records.Rule{Repositories: []records.RuleRepository{{ID: records.RepositoryID(id), Name: r.Name}},
		Channel: chat.Channel{ID: "C1"}, OnApproval: records.ModeNone, OnMerge: records.ModeNone, OnClose: records.ModeNone}); err != nil {
		f.Fatal(err)
	}
	return r
}

// toDesk is a delivery that everyone is on.
type toDesk struct{}

func (toDesk) Name() records.DeliveryName { return desk }

func (toDesk) Destination(context.Context, records.GitHubUserID) (string, bool, error) {
	return "U42", true, nil
}

// noted makes the real passes, and notes each.
type noted struct {
	*pass.Runner
	f *fixture
}

func (n noted) RoundPass(ctx context.Context, ref records.PRRef, owner, name string, happened time.Time) (string, error) {
	n.f.mu.Lock()
	n.f.made = append(n.f.made, fmt.Sprintf("%s#%d %s", name, ref.Number, happened.Format("02 15:04")))
	n.f.mu.Unlock()
	return n.Runner.RoundPass(ctx, ref, owner, name, happened)
}

func (n noted) RoundChecksPass(ctx context.Context, ref records.PRRef, owner, name, head string, happened time.Time) (bool, error) {
	asked, err := n.Runner.RoundChecksPass(ctx, ref, owner, name, head, happened)
	n.f.mu.Lock()
	defer n.f.mu.Unlock()
	n.f.made = append(n.f.made, fmt.Sprintf("%s#%d %s checks, asked %v", name, ref.Number, happened.Format("02 15:04"), asked))
	return asked, err
}

// copyOf starts a copy of PullCue.
func (f *fixture) copyOf() *Poller {
	quiet := slog.New(slog.DiscardHandler)
	passes := pass.NewRunner(pass.Deps{
		Records: f.db, GitHub: f.gh, Deliveries: []pass.Delivery{toDesk{}},
		Settings: settings.Deliveries{First: records.Boxes{settings.ChecksFailed: true, settings.ReviewsComplete: true, settings.WorkflowFailed: true},
			All: []settings.Delivery{{Name: desk, Connected: func(context.Context, records.GitHubUserID) (bool, error) { return true, nil }}}},
		Channels: desk, Wake: func([]records.Entry) {}, Now: f.now, Log: quiet,
	})
	return NewPoller(Deps{Records: f.db, GitHub: f.gh, Passes: noted{passes, f}, Allowances: NewAllowances(), App: 1, Now: f.now,
		Log: slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: slog.LevelDebug}))})
}

func (f *fixture) run(p *Poller) {
	f.Helper()
	if err := p.Run(ctx); err != nil {
		f.Fatalf("Run: %v", err)
	}
}

// begin has a copy make the installation's record at at(0), and lets the first 5 minutes
// pass, in which nothing changes. The first round is then the next run.
func (f *fixture) begin() *Poller {
	f.Helper()
	p := f.copyOf()
	f.run(p)
	f.until(f.now().Add(Interval))
	return p
}

// wantPasses checks which passes were made since the last time it was asked, in any
// order.
func (f *fixture) wantPasses(when string, want ...string) {
	f.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	slices.Sort(f.made)
	if !slices.Equal(f.made, want) {
		f.Errorf("%s: passes %q, want %q", when, f.made, want)
	}
	f.made = nil
}

// lines gives the lines of a level since the last time any were asked for, without
// their time and level.
func (f *fixture) lines(level string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for line := range strings.Lines(f.logged.String()) {
		if _, rest, ok := strings.Cut(line, "level="+level+" "); ok {
			out = append(out, strings.TrimSpace(rest))
		}
	}
	return out
}

// wantLines checks the lines from INFO up, and forgets them. Each begins as given,
// after its message's key.
func (f *fixture) wantLines(when string, want ...string) {
	f.Helper()
	got := slices.Concat(f.lines("INFO"), f.lines("WARN"), f.lines("ERROR"))
	f.mu.Lock()
	f.logged.Reset()
	f.mu.Unlock()
	if !slices.EqualFunc(got, want, func(g, w string) bool { return strings.HasPrefix(strings.TrimPrefix(g, "msg="), w) }) {
		f.Errorf("%s: logged\n%s\nwant\n%s", when, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// record gives the record of rounds of an installation, which must exist.
func (f *fixture) record(inst records.InstallationID) records.Rounds {
	f.Helper()
	rounds, damaged, err := f.db.Rounds(ctx)
	if err != nil || len(damaged) > 0 {
		f.Fatalf("Rounds: %v, %v", damaged, err)
	}
	for _, r := range rounds {
		if r.Installation == inst {
			return r
		}
	}
	f.Fatalf("no record of the rounds of %d", inst)
	return records.Rounds{}
}

// wantFinished checks when the last finished round of the installation began, and that
// no copy has a claim.
func (f *fixture) wantFinished(when string, start time.Time) {
	f.Helper()
	if r := f.record(7); !r.FinishedStart.Equal(start) || r.Holder != "" {
		f.Errorf("%s: the last finished round began at %v, held by %q; want %v, and no claim", when, r.FinishedStart, r.Holder, start)
	}
}

// wantFailing checks which pull requests fail, as their numbers with how often each did.
func (f *fixture) wantFailing(when string, want ...string) {
	f.Helper()
	var got []string
	for _, x := range f.record(7).Failing {
		got = append(got, fmt.Sprintf("#%d %d", x.Number, x.Fails))
	}
	if !slices.Equal(got, want) {
		f.Errorf("%s: failing %q, want %q", when, got, want)
	}
}

// entries gives what is queued, as its destination, event and pull request, with the
// time it happened.
func (f *fixture) entries() []string {
	f.Helper()
	entries, _, err := f.db.Entries(ctx)
	if err != nil {
		f.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, fmt.Sprintf("%s %s #%d %s", e.Destination, e.Event, e.PR.Number, e.Happened.Format("02 15:04")))
	}
	slices.Sort(out)
	return out
}

const (
	beginsLine    = `"PullCue begins to ask GitHub which pull requests of an account changed" installation=`
	doneLine      = `"asked GitHub what changed in an account, and brought PullCue up to date" installation=`
	unfinished    = `"a round of an account did not finish; the next one asks for the same again" installation=7 account=acme `
	fifthLine     = `"PullCue could not bring a pull request up to date in 5 rounds`
	givenUpLine   = `"PullCue could not bring a pull request up to date in 300 rounds and gives it up`
	endedLine     = `"a round of an account ended, because the GitHub App was uninstalled there, its record was removed or another copy of PullCue has taken the round over" installation=7`
	cutLine       = `"a round of an account was cut short, because PullCue is shutting down`
	reserveLine   = `"the rounds of an account wait, because less than a fifth of its hourly calls to GitHub is left, which is kept for webhooks" installation=7 account=acme until=`
	limitLine     = `"the rounds of an account wait, because GitHub's rate limit is reached" installation=7 account=acme until=`
	suspendLine   = `"the rounds of an account wait, because the GitHub App is suspended there" installation=7 account=acme`
	leftOutLine   = `"GitHub's search may not have given every pull request that changed in an account; the next round asks again" installation=7 account=acme `
	damagedLine   = `"the record of the rounds of an account was damaged and has been written over`
	uncountedLine = `"GitHub counts another number of failed checks on a pull request than PullCue knows of, and did not give them; the next round asks again" installation=7 account=acme repository=acme/r100 repository_id=100 pr=`
	uninstalled   = `"a round of an account ended, because the GitHub App is not installed there any more" installation=7`
	panickedLine  = `"the pass over a pull request panicked" installation=7 account=acme repository=acme/r100 repository_id=100 pr=1`
)

// The first run of a new store only makes the record. The rounds after it make one pass
// for each pull request that has changed since then, and none for the others.
func TestRounds(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		r.Put(at(-1), failing(open(1)))
		p := f.copyOf()
		f.run(p)
		if got := f.gh.Made(); !slices.Equal(got, []string{"installations"}) {
			t.Errorf("the first run made the calls %q", got)
		}
		f.wantLines("the first run", beginsLine+"7 account=acme since=2026-12-17T10:00:00.000Z")

		f.until(at(5))
		f.run(p)
		f.wantPasses("with nothing changed")
		if got := f.gh.Lists; len(got) != 1 || !got[0].Equal(at(0)) {
			t.Errorf("searched back to %v, want the time PullCue first saw the installation", got)
		}
		f.wantFinished("with nothing changed", at(5))
		f.wantLines("with nothing changed")

		r.Put(at(6), failing(open(2)))
		r.Put(at(7), open(3))
		f.until(at(10))
		f.run(p)
		f.wantPasses("two are new", "r100#2 17 10:05", "r100#3 17 10:05")
		f.wantFinished("two are new", at(10))
		f.wantLines("two are new", doneLine+"7 account=acme since=2026-12-17T10:00:00.000Z found=2 passes=2 runs=0 failed=0")
		if got, want := f.entries(), []string{"C1 needs_review #2 17 10:05", "C1 needs_review #3 17 10:05", "U42 checks_failed #2 17 10:05"}; !slices.Equal(got, want) {
			t.Errorf("queued %q, want %q", got, want)
		}

		r.Put(at(11), closed(open(3), at(11)))
		f.until(at(15))
		f.run(p)
		f.wantPasses("one is closed", "r100#3 17 10:10")

		// Another copy compares each once more, and finds nothing to do.
		f.until(at(20))
		f.run(p)
		f.until(at(25))
		f.run(f.copyOf())
		f.wantPasses("nothing has changed since")
		f.wantFinished("nothing has changed since", at(25))
	})
}

// What changes while a round goes on is found by the next one, and dated at the start of
// that round and not at its end.
func TestASlowRound(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		r.Many(12, at(1), time.Second)
		f.gh.Takes = time.Minute
		time.AfterFunc(time.Minute, func() {
			f.gh.Mu.Lock()
			defer f.gh.Mu.Unlock()
			r.Put(at(6), open(50))
		})
		f.run(p)
		if got := f.now(); !got.Equal(at(8)) {
			t.Fatalf("the round ended at %v, want it to take 3 minutes", got)
		}
		f.wantFinished("the slow round", at(5))
		f.made = nil
		f.until(at(10))
		f.run(p)
		f.wantPasses("the next round", "r100#50 17 10:05")
	})
}

// readsOf is a store that counts the reads of pull requests' records.
type readsOf struct {
	*store.Memory
	n int
}

func (s *readsOf) Get(ctx context.Context, key string) (store.Record, error) {
	if strings.HasPrefix(key, "prs/") {
		s.n++
	}
	return s.Memory.Get(ctx, key)
}

// An answer that led to nothing is remembered for an hour. A copy that starts finds a
// record that owes entries at once.
func TestTheMemory(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		counted := &readsOf{Memory: f.mem}
		f.db = records.New(counted)
		p := f.begin()
		r.Put(at(4), open(1))
		f.run(p) // It makes the pass,
		f.until(at(10))
		f.run(p) // and then remembers the answer.
		f.wantPasses("the first pass", "r100#1 17 10:00")
		counted.n = 0
		f.until(at(15))
		f.run(p)
		if counted.n != 0 {
			t.Errorf("the record of a pull request was read %d times while the answer was the same", counted.n)
		}

		// A pass stops between the save and the queue.
		ref := records.PRRef{Installation: 7, Repository: 100, Number: 1}
		owe := func() {
			pr, _, err := f.db.PR(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			pr.Owed = []records.Entry{{QueuePlace: records.QueuePlace{Delivery: desk, Destination: "C1", Saved: f.now(), PR: ref}, Event: records.EventNeedsReview, Happened: f.now()}}
			if _, err := f.db.SavePR(ctx, pr); err != nil {
				t.Fatal(err)
			}
		}
		owe()
		f.until(at(20))
		f.run(f.copyOf())
		f.wantPasses("another copy", "r100#1 17 10:15")

		owe()
		for n := 25; n <= 55; n += 5 {
			f.until(at(n))
			f.run(p)
		}
		f.wantPasses("within the hour")
		f.until(at(60))
		f.run(p)
		f.wantPasses("after an hour", "r100#1 17 10:55")
	})
}

func TestDiffers(t *testing.T) {
	last := at(0)
	found := func(state githubapp.PRState, updated, closedAt int, head string) githubapp.FoundPullRequest {
		f := githubapp.FoundPullRequest{State: state, UpdatedAt: at(updated), HeadSHA: head}
		if state != githubapp.PROpen {
			f.ClosedAt = at(closedAt)
		}
		return f
	}
	record := func(state records.PRState, updated int, head string) *records.PullRequest {
		return &records.PullRequest{State: state, UpdatedAt: at(updated), HeadSHA: head}
	}
	owing := record(records.PRMerged, 5, "a")
	owing.Owed = make([]records.Entry, 1)
	before := record(records.PROpen, 5, "a")
	before.UpdatedAt = time.Time{}
	for _, tt := range []struct {
		name string
		f    githubapp.FoundPullRequest
		old  *records.PullRequest
		want bool
	}{
		{"it owes entries", found(githubapp.PRMerged, 5, 5, "a"), owing, true},
		{"not known, and closed before the last round", found(githubapp.PRClosed, 5, -1, "a"), nil, false},
		{"not known, and merged before the last round", found(githubapp.PRMerged, 5, -1, "a"), nil, false},
		{"not known, and closed since the last round", found(githubapp.PRClosed, 5, 0, "a"), nil, true},
		{"not known, and open", found(githubapp.PROpen, -500, 0, "a"), nil, true},
		{"merged, as the record says", found(githubapp.PRMerged, 9, 1, "a"), record(records.PRMerged, 5, "a"), false},
		{"closed, as the record says", found(githubapp.PRClosed, 9, 1, "a"), record(records.PRClosed, 5, "a"), false},
		{"merged after it was closed", found(githubapp.PRMerged, 9, 1, "a"), record(records.PRClosed, 5, "a"), true},
		{"closed", found(githubapp.PRClosed, 9, 9, "a"), record(records.PROpen, 5, "a"), true},
		{"closed in the second of the last read", found(githubapp.PRClosed, 5, 5, "a"), record(records.PROpen, 5, "a"), true},
		{"opened again", found(githubapp.PROpen, 9, 0, "a"), record(records.PRClosed, 5, "a"), true},
		{"updated", found(githubapp.PROpen, 6, 0, "a"), record(records.PROpen, 5, "a"), true},
		{"another head commit", found(githubapp.PROpen, 5, 0, "b"), record(records.PROpen, 5, "a"), true},
		{"a record from before the update time was kept", found(githubapp.PROpen, 5, 0, "a"), before, true},
		{"nothing changed", found(githubapp.PROpen, 5, 0, "a"), record(records.PROpen, 5, "a"), false},
		{"a pass has read it later", found(githubapp.PROpen, 4, 0, "a"), record(records.PROpen, 5, "a"), false},
	} {
		var old records.PullRequest
		if tt.old != nil {
			old = *tt.old
		}
		if got := differs(tt.f, old, tt.old != nil, last); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestChecksDiffer(t *testing.T) {
	record := func(state records.PRState, failed ...string) records.PullRequest {
		pr := records.PullRequest{State: state}
		for _, name := range failed {
			pr.Checks.Failed = append(pr.Checks.Failed, records.FailedCheck{Name: name})
		}
		return pr
	}
	for _, tt := range []struct {
		name   string
		failed int
		err    error
		old    records.PullRequest
		want   bool
	}{
		{"none, and none on record", 0, nil, record(records.PROpen), false},
		{"as many as on record", 2, nil, record(records.PROpen, "a", "b"), false},
		{"more", 2, nil, record(records.PROpen, "a"), true},
		{"fewer", 0, nil, record(records.PROpen, "a"), true},
		{"GitHub did not say", 0, githubtest.ErrBad, record(records.PROpen, "a"), false},
		{"closed", 1, nil, record(records.PRClosed), false},
		{"merged", 1, nil, record(records.PRMerged), false},
	} {
		f := githubapp.FoundPullRequest{FailedChecks: tt.failed, ChecksErr: tt.err}
		if got := checksDiffer(f, tt.old); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

// A finished check does not change when its pull request was last updated. The next round
// finds that another number of checks has failed, and tells of it as on time.
func TestACheckFailsWithNoUpdate(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		r.Put(at(4), open(1))
		f.run(p)
		f.until(at(10))
		f.run(p)
		f.wantPasses("once it is open", "r100#1 17 10:00")
		f.wantLines("once it is open", beginsLine, doneLine)

		f.until(at(48))
		r.Put(at(4), failing(open(1)))
		f.until(at(50))
		f.run(p)
		f.wantPasses("after the failure", "r100#1 17 10:10 checks, asked true")
		f.wantLines("after the failure", doneLine+"7 account=acme since=2026-12-17T10:00:00.000Z found=1 passes=1 runs=0 failed=0")
		if got, want := f.entries(), []string{"C1 needs_review #1 17 10:00", "U42 checks_failed #1 17 10:10"}; !slices.Equal(got, want) {
			t.Errorf("queued %q, want %q", got, want)
		}

		// It is run again and passes, and the record follows.
		r.Put(at(4), open(1))
		f.until(at(55))
		f.run(p)
		f.wantPasses("once it has passed", "r100#1 17 10:50 checks, asked true")
		if pr, _, err := f.db.PR(ctx, records.PRRef{Installation: 7, Repository: 100, Number: 1}); err != nil || len(pr.Checks.Failed) != 0 {
			t.Errorf("the record has %+v as failed, %v; want none", pr.Checks.Failed, err)
		}
		f.until(at(60))
		f.run(f.copyOf())
		f.wantPasses("afterwards")
	})
}

// An author who is not told of failed checks costs no call to GitHub. The record then
// keeps its number, so each round finds the same difference.
func TestAFailedCheckOfAnAuthorWhoIsNotTold(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		mine, _, err := f.db.PersonRepo(ctx, githubtest.Author, 100)
		if err != nil {
			t.Fatal(err)
		}
		mine.State = records.RepoIgnored
		if _, err := f.db.PutPersonRepo(ctx, mine); err != nil {
			t.Fatal(err)
		}
		p := f.begin()
		r.Put(at(4), open(1))
		f.run(p)
		f.wantPasses("once it is open", "r100#1 17 10:00")
		f.wantLines("once it is open", beginsLine, doneLine)
		f.gh.Made()

		r.Put(at(4), failing(open(1)))
		f.until(at(10))
		f.run(p)
		f.wantPasses("after the failure", "r100#1 17 10:05 checks, asked false")
		f.wantLines("after the failure")
		for n := 15; n <= 55; n += 5 {
			f.until(at(n))
			f.run(p)
		}
		f.wantPasses("within the hour")
		f.until(at(60))
		f.run(p)
		f.wantPasses("after an hour", "r100#1 17 10:55 checks, asked false")
		if got := f.gh.Reads(); len(got) != 0 {
			t.Errorf("pull requests %v were read, want none", got)
		}
	})
}

// GitHub's search can count in another way than the read of a pull request does, so that
// no pass removes the difference. It leads to one pass an hour.
func TestANumberThatNoPassReaches(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		more, unread := 1, error(nil)
		f.gh.Found = func(_ string, s *githubapp.PullRequestSearch) error {
			for i := range s.PullRequests {
				s.PullRequests[i].FailedChecks += more
				s.PullRequests[i].ChecksErr = unread
			}
			return nil
		}
		p := f.begin()
		r.Put(at(4), failing(open(1)))
		f.run(p)
		f.wantPasses("once it is open", "r100#1 17 10:00")
		for n := 10; n <= 55; n += 5 {
			f.until(at(n))
			f.run(p)
		}
		f.wantPasses("within the hour", "r100#1 17 10:05 checks, asked true")
		f.until(at(60))
		f.run(p)
		f.wantPasses("after an hour", "r100#1 17 10:55 checks, asked true")

		// A number that GitHub does not give is not compared.
		more, unread = -1, githubtest.ErrBad
		f.until(at(65))
		f.run(p)
		f.wantPasses("without the number")
	})
}

// A pass about the number of failed checks that fails is made again by the next round.
func TestAPassAboutChecksThatFails(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		r.Put(at(4), open(1))
		f.run(p)
		f.wantPasses("once it is open", "r100#1 17 10:00")
		r.Put(at(4), failing(open(1)))
		f.gh.FailOn(1)
		f.until(at(10))
		f.run(p)
		f.wantPasses("while GitHub fails", "r100#1 17 10:05 checks, asked true")
		f.wantFailing("while GitHub fails", "#1 1")
		f.gh.FailOn()
		f.until(at(15))
		f.run(p)
		f.wantPasses("afterwards", "r100#1 17 10:05")
		f.wantFailing("afterwards")
	})
}

// GitHub stops giving the number of failed checks, and gives it again. The answer without
// a number is not taken for one with none, so the pass is made at once.
func TestTheNumberIsMissingForARound(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		r.Put(at(4), failing(open(1)))
		f.run(p)
		f.wantPasses("once it is open", "r100#1 17 10:00")
		unknown := open(1)
		unknown.ChecksErr = githubtest.ErrBad
		r.Put(at(4), unknown)
		f.until(at(10))
		f.run(p)
		f.wantPasses("without the number")
		r.Put(at(4), open(1))
		f.until(at(15))
		f.run(p)
		f.wantPasses("with a number again", "r100#1 17 10:10 checks, asked true")
	})
}

// A push comes while GitHub does not give the pull request's checks. The record then has
// none as failed on the new commit, so a round finds the number different and tells of
// the check once GitHub gives them.
func TestAPushWhoseChecksCannotBeRead(t *testing.T) {
	for _, counted := range []bool{false, true} {
		t.Run(fmt.Sprintf("the search counts them %v", counted), func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				r := f.repo(100)
				p := f.begin()
				r.Put(at(4), open(1))
				f.run(p)
				f.wantPasses("once it is open", "r100#1 17 10:00")

				r.Put(at(6), unreadAt("bbb"))
				if counted {
					f.countUnread()
				}
				f.until(at(10))
				f.run(p)
				f.wantPasses("the push", "r100#1 17 10:05")
				f.until(at(15))
				f.run(p)
				if counted {
					f.wantPasses("while the checks cannot be read", "r100#1 17 10:10 checks, asked true")
				} else {
					f.wantPasses("while the checks cannot be read")
				}
				f.wantFailing("while the checks cannot be read")

				given := failing(open(1))
				given.HeadSHA = "bbb"
				r.Put(at(6), given)
				f.until(at(20))
				f.run(p)
				f.wantPasses("once they can", "r100#1 17 10:15 checks, asked true")
				if got, want := f.entries(), []string{"C1 needs_review #1 17 10:00", "U42 checks_failed #1 17 10:15"}; !slices.Equal(got, want) {
					t.Errorf("queued %q, want %q", got, want)
				}
			})
		})
	}
}

// unreadAt is pull request 1 at a head commit of which GitHub does not give the checks.
func unreadAt(head string) githubapp.PullRequest {
	pr := open(1)
	pr.HeadSHA, pr.ChecksErr = head, githubtest.ErrBad
	return pr
}

// countUnread has the search count one failed check on each pull request whose checks
// GitHub does not give.
func (f *fixture) countUnread() {
	f.gh.Found = func(_ string, s *githubapp.PullRequestSearch) error {
		for i := range s.PullRequests {
			if p := &s.PullRequests[i]; p.ChecksErr != nil {
				p.FailedChecks, p.ChecksErr = 1, nil
			}
		}
		return nil
	}
}

// GitHub counts the failed checks of two pull requests, pushed to one round apart, and
// does not give them. Every round asks again, says so once for each, and finishes.
func TestChecksThatAreCountedAndNotGiven(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		f.countUnread()
		p := f.begin()
		second := unreadAt("ccc")
		second.Number = 2
		r.Put(at(4), unreadAt("bbb"))
		f.run(p)
		r.Put(at(6), second)
		f.until(at(10))
		f.run(p)
		f.wantPasses("the two pushes", "r100#1 17 10:00", "r100#1 17 10:05 checks, asked true", "r100#2 17 10:05")
		f.wantLines("the two pushes", beginsLine, doneLine, doneLine, uncountedLine+"1 ")

		for n := 15; n <= 180; n += 5 {
			f.until(at(n))
			f.run(p)
			when, last := fmt.Sprintf("minute %d", n), at(n-5).Format("02 15:04")
			f.wantPasses(when, "r100#1 "+last+" checks, asked true", "r100#2 "+last+" checks, asked true")
			f.wantFinished(when, at(n))
			f.wantFailing(when)
			// The two are worked on at once, so their lines come in any order.
			for _, pr := range []string{"1 ", "2 "} {
				if got := strings.Count(f.logged.String(), "level=WARN msg="+uncountedLine+pr); got != 1 {
					t.Errorf("%s: %d warnings about pull request %s, want one", when, got, pr)
				}
			}
			if strings.Contains(f.logged.String(), "could not bring") {
				t.Errorf("%s: logged as a failure:\n%s", when, f.logged.String())
			}
			f.logged.Reset()
		}
	})
}

func TestSince(t *testing.T) {
	for _, tt := range []struct {
		name                 string
		firstSeen, last, now int
		want                 int
	}{
		{"on an ordinary day", -100 * day, 0, 5, -day},
		{"in the first day", -60, 0, 5, -60},
		{"after a week", -100 * day, 0, 7 * day, -day},
		{"after 29 days and a half", -100 * day, 0, 29*day + day/2, -day / 2},
		{"after 40 days", -100 * day, 0, 40 * day, 10 * day},
	} {
		r := records.Rounds{FirstSeen: at(tt.firstSeen), FinishedStart: at(tt.last)}
		if got := since(r, at(tt.now)); !got.Equal(at(tt.want)) {
			t.Errorf("%s: %v, want %v", tt.name, got, at(tt.want))
		}
	}
}

// A pass that fails keeps the round from finishing, so the next one asks for the same.
// What is done is not done again. From its fifth failure on the pull request does not
// hold the rounds up, and each still tries it, also once no answer has it. What it finds
// in the end is dated as in the first round that failed.
func TestAPassThatFails(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		for n := 1; n <= 3; n++ {
			r.Put(at(n), failing(open(n)))
		}
		f.gh.FailOn(2)
		f.wantLines("the start", beginsLine)
		f.run(p)
		f.wantPasses("the first round", "r100#1 17 10:00", "r100#2 17 10:00", "r100#3 17 10:00")
		f.wantFinished("the first round", at(0))
		f.wantLines("the first round", unfinished+`since=2026-12-17T10:00:00.000Z found=3 passes=2 runs=0 failed=1 repository=acme/r100 repository_id=100 pr=2 next_in=5m0s err="`)
		for n := 2; n <= 4; n++ {
			f.until(at(5 * n))
			f.run(p)
			f.wantPasses("a later round", "r100#2 17 10:00")
			f.wantLines("a later round", unfinished)
		}
		f.wantFinished("the fourth round", at(0))
		f.until(at(25))
		f.run(p)
		f.wantFinished("the fifth round", at(25))
		f.wantLines("the fifth round", fifthLine+`, so what changed there is told late; each round tries it again" installation=7 account=acme repository=acme/r100 repository_id=100 pr=2 since=2026-12-17T10:00:00.000Z err="`)
		f.wantPasses("the fifth round", "r100#2 17 10:00")

		// No answer has it any more.
		f.gh.Lists = nil
		f.until(at(24*60 + 60))
		f.run(p)
		f.until(at(24*60 + 65))
		f.run(p)
		if from := f.gh.Lists[1]; !from.After(r.Updated[2]) {
			t.Fatalf("the round asked from %v, want a time when the answer lacks the pull request", from)
		}
		f.wantPasses("with no answer that has it", "r100#2 17 10:00", "r100#2 17 10:00")
		f.wantFailing("with no answer that has it", "#2 7")
		f.wantLines("with no answer that has it")

		f.gh.Before = nil
		f.until(at(24*60 + 70))
		f.run(p)
		f.wantPasses("once it works", "r100#2 17 10:00")
		f.wantFailing("once it works")
		if got := f.entries(); !slices.Contains(got, "U42 checks_failed #2 17 10:00") {
			t.Errorf("queued %q, want the failed check, dated before the first failure", got)
		}
		f.until(at(24*60 + 75))
		f.run(p)
		f.wantPasses("afterwards")
	})
}

// A pull request that has failed in 300 rounds is given up.
func TestAPullRequestGivenUp(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.begin()
		f.repo(100).Put(at(1), open(1))
		f.gh.FailOn(1)
		f.wantLines("the start", beginsLine)
		for range 300 {
			f.run(p)
			time.Sleep(Interval)
		}
		f.wantFailing("after 300 rounds")
		if got := f.lines("ERROR"); len(got) != 2 || !strings.HasPrefix(got[0], "msg="+fifthLine) || !strings.HasPrefix(got[1], "msg="+givenUpLine) {
			t.Errorf("ERROR lines %q", got)
		}
		f.made = nil
		f.run(p)
		f.wantPasses("afterwards")
	})
}

// brokenPasses panics at a pull request.
type brokenPasses struct{ Passes }

func (brokenPasses) RoundPass(context.Context, records.PRRef, string, string, time.Time) (string, error) {
	panic("no such thing")
}

func TestAPassThatPanics(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.begin()
		f.repo(100).Put(at(1), open(1))
		p.passes = brokenPasses{}
		f.wantLines("the start", beginsLine)
		f.run(p)
		f.wantFailing("the round", "#1 1")
		f.wantLines("the round", unfinished, panickedLine)
	})
}

// A search that fails gives what it had found, which is worked on. The next round asks
// for the same.
func TestASearchThatFails(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		r.Put(at(1), open(1))
		r.Put(at(2), open(2))
		f.gh.Found = func(_ string, s *githubapp.PullRequestSearch) error {
			s.PullRequests = s.PullRequests[:1]
			return errors.New("GitHub GraphQL: 502")
		}
		f.wantLines("the start", beginsLine)
		f.run(p)
		f.wantPasses("the first round", "r100#2 17 10:00")
		f.wantFinished("the first round", at(0))
		f.wantLines("the first round", unfinished+`since=2026-12-17T10:00:00.000Z found=1 passes=1 runs=0 failed=0 next_in=5m0s err="searching for the pull requests: GitHub GraphQL: 502"`)
		f.gh.Found = nil
		f.until(at(10))
		f.run(p)
		f.wantPasses("the next round", "r100#1 17 10:00")
		f.wantFinished("the next round", at(10))
	})
}

// What the search left out is logged once for each round, which finishes.
func TestWhatTheSearchLeftOut(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.begin()
		f.wantLines("the start", beginsLine)
		var left githubapp.PullRequestSearch
		f.gh.Found = func(_ string, s *githubapp.PullRequestSearch) error {
			s.LeftOut, s.LeftOutErr, s.Crowded = left.LeftOut, left.LeftOutErr, left.Crowded
			return nil
		}
		for _, tt := range []struct {
			s    githubapp.PullRequestSearch
			want string
		}{
			{githubapp.PullRequestSearch{LeftOut: 2, LeftOutErr: errors.New("acme/r1 #3: no access")}, `left_out=2 crowded_seconds=0 err="acme/r1 #3: no access"`},
			{githubapp.PullRequestSearch{LeftOut: 1, Crowded: []time.Time{at(1), at(2)}}, `left_out=1 crowded_seconds=2`},
		} {
			left = tt.s
			f.run(p)
			f.wantLines("a round", leftOutLine+tt.want)
			f.wantFinished("a round", f.now())
			time.Sleep(Interval)
		}
	})
}

// After a stop the first round finds everything that changed meanwhile, and dates it at
// the last round before.
func TestAWeekWithoutPullCue(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		r.Put(at(1), open(1))
		f.run(p)
		f.wantPasses("before", "r100#1 17 10:00")
		r.Put(at(day), failing(r.PRs[1]))
		r.Put(at(6*day), open(2))
		r.Put(at(3*day), merged(open(3), at(3*day)))
		f.until(at(7 * day))
		f.gh.Lists = nil
		f.run(f.copyOf())
		f.wantPasses("after a week", "r100#1 17 10:05", "r100#2 17 10:05", "r100#3 17 10:05")
		f.wantFinished("after a week", at(7*day))
		if got := f.gh.Lists; len(got) != 1 || !got[0].Equal(at(0)) {
			t.Errorf("searched back to %v", got)
		}
	})
}

// After more than 30 days PullCue goes back 30 days, and no further.
func TestMoreThan30DaysWithoutPullCue(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		f.run(f.begin())
		r.Put(at(9*day), open(1))
		r.Put(at(11*day), open(2))
		f.until(at(40 * day))
		f.run(f.copyOf())
		f.wantPasses("after 40 days", "r100#2 17 10:05")
		f.wantFinished("after 40 days", at(40*day))
	})
}

// An installation that is added later is looked back on to the time it was first seen,
// and one that has gone gets no rounds.
func TestInstallationsComeAndGo(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.begin()
		late := f.gh.Repo(200)
		late.Name = "other/r200"
		late.Put(at(4), open(1))
		f.gh.Accounts = append(f.gh.Accounts, account(8, "Other"), githubapp.Installation{ID: 9, Account: githubapp.Account{ID: 9, Type: "Enterprise"}})
		f.run(p)
		f.wantLines("at first", beginsLine+"7", beginsLine+"8 account=Other since=2026-12-17T10:05:00.000Z")
		f.until(at(10))
		late.Put(at(8), open(2))
		f.run(p)
		f.wantPasses("its first round", "r200#2 17 10:05")
		if rounds, _, err := f.db.Rounds(ctx); err != nil || len(rounds) != 2 {
			t.Errorf("the records are %+v, %v; want none for the enterprise", rounds, err)
		}

		f.gh.Accounts = f.gh.Accounts[:1]
		late.Put(at(11), open(3))
		f.until(at(15))
		f.gh.Made()
		f.run(p)
		if got := f.gh.Made(); !slices.Equal(got, []string{"installations", "search"}) {
			t.Errorf("calls %q, want a round of the one that is left", got)
		}
	})
}

// The installation whose last finished round is the oldest has the first turn.
func TestTheOrderOfTheRounds(t *testing.T) {
	inBubble(t, func(f *fixture) {
		f.gh.Accounts = append(f.gh.Accounts, account(8, "beta"), account(9, "gamma"))
		p := f.begin()
		var order []int64
		var fails int64
		f.gh.Before = func(op string, inst int64, _ int) error {
			if op != "search" {
				return nil
			}
			order = append(order, inst)
			time.Sleep(time.Second)
			if inst == fails {
				return githubtest.ErrBad
			}
			return nil
		}
		for i, tt := range []struct {
			fails int64
			want  []int64
		}{{8, []int64{7, 8, 9}}, {0, []int64{8, 7, 9}}, {0, []int64{8, 7, 9}}} {
			order, fails = nil, tt.fails
			f.run(p)
			if !slices.Equal(order, tt.want) {
				t.Errorf("run %d: %v, want %v", i, order, tt.want)
			}
			f.until(at(5 * (i + 2)))
		}
	})
}

// The first start with a store of 0.1.0 goes on from where its catch-up passes had read
// to, once.
func TestAnUpgrade(t *testing.T) {
	for _, tt := range []struct {
		name             string
		firstStart, seen time.Time
	}{
		{"with a first start", at(-3 * day), at(-3 * day)},
		{"from before the first start was kept", time.Time{}, at(-90)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				if err := f.db.PutCatchUp(ctx, records.CatchUp{ReadTo: at(-90), FinishedAt: at(-89), FirstStart: tt.firstStart}); err != nil {
					t.Fatal(err)
				}
				r := f.repo(100)
				r.Put(at(-100), open(1))
				r.Put(at(-50), open(2))
				p := f.copyOf()
				f.run(p)
				f.wantLines("the first run", beginsLine+"7 account=acme since=2026-12-17T08:30:00.000Z", doneLine)
				if tt.firstStart.IsZero() {
					f.wantPasses("the first run", "r100#2 17 08:30")
				} else {
					f.wantPasses("the first run", "r100#1 17 08:20", "r100#2 17 08:30")
				}
				if got := f.record(7); !got.FirstSeen.Equal(tt.seen) || got.App != 1 {
					t.Errorf("the record is %+v, want the first sight at %v", got, tt.seen)
				}
				c, _, err := f.db.CatchUp(ctx)
				if want := (records.CatchUp{ReadTo: at(-90), FinishedAt: at(-89), FirstStart: tt.firstStart, RoundsBegun: true}); err != nil || c != want {
					t.Errorf("the catch-up record is %+v, %v; want %+v", c, err, want)
				}

				// An installation that a later copy finds is new.
				f.gh.Accounts = append(f.gh.Accounts, account(8, "beta"))
				f.until(at(5))
				f.run(f.copyOf())
				if got := f.record(8); !got.FirstSeen.Equal(at(5)) || !got.FinishedStart.Equal(at(5)) {
					t.Errorf("the record of an installation added later is %+v", got)
				}
			})
		})
	}
}

// missedBy010 writes the record that 0.1.0 kept of a repository of the installation from
// which it had missed webhooks, the first of them at the time.
func (f *fixture) missedBy010(inst, repo int64, first time.Time) {
	f.Helper()
	value := fmt.Sprintf(`{"installation_id":%d,"repository_id":%d,"first_missed":%q,"missed":[%[3]q],"waiting_since":%[3]q,"added_at":%[3]q}`,
		inst, repo, first.Format(time.RFC3339))
	if _, err := f.mem.Create(ctx, store.Record{Key: fmt.Sprintf("looks/%d/%d", inst, repo), Value: []byte(value)}); err != nil {
		f.Fatal(err)
	}
}

// 0.1.0 had read the log further than it had made good what it found there, for example
// because GitHub limited its calls or an installation was suspended. The first round of
// that installation goes back to the first webhook that was missed, and only of that one.
func TestAnUpgradeWithRepositoriesStillToBeLookedAt(t *testing.T) {
	inBubble(t, func(f *fixture) {
		if err := f.db.PutCatchUp(ctx, records.CatchUp{ReadTo: at(-10), FinishedAt: at(-9), FirstStart: at(-9 * day)}); err != nil {
			t.Fatal(err)
		}
		f.gh.Accounts = append(f.gh.Accounts, account(8, "beta"))
		f.missedBy010(7, 100, at(-2*day))
		f.missedBy010(7, 101, at(-3*day))
		r := f.repo(100)
		r.Put(at(-4*day-60), open(1))
		r.Put(at(-3*day+60), open(2))
		full := &noCreate{Memory: f.mem, key: "polls/8"}
		f.db = records.New(full)
		p := f.copyOf()
		if err := p.Run(ctx); err == nil {
			t.Error("Run gave no error while the store failed")
		}
		if left, err := f.db.MissedBefore(ctx); err != nil || len(left) != 1 {
			t.Errorf("0.1.0's records give %v, %v; want them there until every record of rounds is made", left, err)
		}
		full.key = ""
		if got := f.record(7); !got.FinishedStart.Equal(at(-3 * day)) {
			t.Errorf("the first round goes back to %v, want %v", got.FinishedStart, at(-3*day))
		}
		f.run(p)
		f.wantPasses("the first round", "r100#2 14 10:00")
		if left, err := f.db.MissedBefore(ctx); err != nil || len(left) != 0 {
			t.Errorf("0.1.0's records give %v, %v; want them deleted", left, err)
		}
		if got := f.record(8); !got.FirstSeen.Equal(at(-9 * day)) {
			t.Errorf("the other record is %+v", got)
		}
		lines := f.lines("INFO")
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "account=beta since=2026-12-17T09:50:00.000Z") }) {
			t.Errorf("the rounds of the other account do not go on from where 0.1.0 had read to:\n%s", strings.Join(lines, "\n"))
		}
	})
}

// If the store fails before every record is there, the next run does the rest with the
// same times.
func TestAnUpgradeInTwoGoes(t *testing.T) {
	inBubble(t, func(f *fixture) {
		if err := f.db.PutCatchUp(ctx, records.CatchUp{ReadTo: at(-90), FinishedAt: at(-90), FirstStart: at(-90)}); err != nil {
			t.Fatal(err)
		}
		f.gh.Accounts = append(f.gh.Accounts, account(8, "beta"))
		full := &noCreate{Memory: f.mem, key: "polls/8"}
		f.db = records.New(full)
		p := f.copyOf()
		if err := p.Run(ctx); err == nil {
			t.Error("Run gave no error while the store failed")
		}
		if c, _, _ := f.db.CatchUp(ctx); c.RoundsBegun {
			t.Error("the catch-up record says that the rounds have begun")
		}
		full.key = ""
		f.until(at(5))
		f.run(p)
		if got := f.record(8); !got.FirstSeen.Equal(at(-90)) {
			t.Errorf("the second record is %+v", got)
		}
		if c, _, _ := f.db.CatchUp(ctx); !c.RoundsBegun {
			t.Error("the catch-up record does not say that the rounds have begun")
		}
	})
}

// In an upgrade with several copies, one of 0.1.0 writes the catch-up record without the
// mark while the rounds go on. It is marked again, and an installation that is added
// meanwhile is new all the same.
func TestAnOldCopyDuringAnUpgrade(t *testing.T) {
	inBubble(t, func(f *fixture) {
		old := records.CatchUp{ReadTo: at(-90), FinishedAt: at(-90), FirstStart: at(-3 * day)}
		if err := f.db.PutCatchUp(ctx, old); err != nil {
			t.Fatal(err)
		}
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "search" {
				time.Sleep(time.Second)
			}
			return nil
		}
		p := f.copyOf()
		f.run(p)
		// It also notes what it missed, which the rounds have found or are about to.
		old.ReadTo, old.FinishedAt = at(3), at(3)
		if err := f.db.PutCatchUp(ctx, old); err != nil {
			t.Fatal(err)
		}
		f.missedBy010(8, 200, at(-60))
		f.gh.Accounts = append(f.gh.Accounts, account(8, "beta"))
		f.until(at(5))
		f.run(p)
		if got := f.record(8); !got.FirstSeen.Equal(at(5)) || !got.FinishedStart.Equal(at(5)) {
			t.Errorf("the record of the installation added is %+v, want it new", got)
		}
		old.RoundsBegun = true
		if c, _, err := f.db.CatchUp(ctx); err != nil || c != old {
			t.Errorf("the catch-up record is %+v, %v; want %+v", c, err, old)
		}
		if left, err := f.db.MissedBefore(ctx); err != nil || len(left) != 0 {
			t.Errorf("0.1.0's records give %v, %v; want them deleted", left, err)
		}
	})
}

// noCreate fails to create one record.
type noCreate struct {
	*store.Memory
	key string
}

func (s *noCreate) Create(ctx context.Context, r store.Record) (store.Version, error) {
	if r.Key == s.key {
		return "", errors.New("the disk is full")
	}
	return s.Memory.Create(ctx, r)
}

// A damaged record is written over and begins again from now, and the log says so.
func TestADamagedRecord(t *testing.T) {
	inBubble(t, func(f *fixture) {
		if _, err := f.mem.Create(ctx, store.Record{Key: "polls/7", Value: []byte(`"damaged"`)}); err != nil {
			t.Fatal(err)
		}
		f.run(f.copyOf())
		f.wantLines("the run", damagedLine+`, so what changed there before may not have been told" installation=7 account=acme since=2026-12-17T10:00:00.000Z err="reading the record \"polls/7\": `)
		f.wantFinished("the run", at(0))
	})
}

// GitHub's search gives the pull requests of public repositories that the installation
// does not cover. None gets a pass, before its repository joins or after it has left.
func TestAnUncoveredRepository(t *testing.T) {
	inBubble(t, func(f *fixture) {
		in, out := f.repo(100), f.repo(200)
		f.gh.Covers[200] = 0
		f.gh.Accounts[0].RepositorySelection = "selected"
		p := f.begin()
		lists := func() (n int) {
			for _, c := range f.gh.Made() {
				if c == "repositories" {
					n++
				}
			}
			return n
		}
		f.run(p)
		if got := lists(); got != 0 {
			t.Errorf("the repositories were listed %d times with nothing to compare", got)
		}
		in.Put(at(6), open(1))
		out.Put(at(7), open(2))
		f.until(at(10))
		f.run(p)
		f.wantPasses("one of two is covered", "r100#1 17 10:05")
		if got := lists(); got != 1 {
			t.Errorf("the repositories were listed %d times, want once", got)
		}

		// It joins. Its pull request is dated at its own time.
		f.gh.Covers[200] = 7
		f.until(at(15))
		f.run(p)
		f.wantPasses("after it joined", "r200#2 17 10:07")

		// A pull request fails, and its repository leaves.
		f.gh.FailOn(2, 3)
		out.Put(at(16), open(2))
		out.Put(at(17), open(3))
		f.until(at(20))
		f.run(p)
		f.wantFailing("while both fail", "#2 1", "#3 1")
		f.gh.Covers[200], f.gh.Before = 0, nil
		f.made = nil
		f.until(at(25))
		f.run(p)
		f.wantPasses("after it left")
		f.wantFailing("after it left")
		f.wantFinished("after it left", at(25))
	})
}

// leave takes a repository out of the installation, and deletes what is stored of its
// pull requests as the webhook that says so does.
func (f *fixture) leave(id int64) {
	f.gh.Mu.Lock()
	f.gh.Covers[id] = 0
	f.gh.Mu.Unlock()
	if err := f.db.DeleteRepository(ctx, 7, records.RepositoryID(id)); err != nil {
		f.Error(err)
	}
}

// A repository leaves after the round has listed those that are covered. The passes in
// hand end, and no other of its pull requests is taken for a new one, nor is one that
// failed before.
func TestARepositoryThatLeavesDuringARound(t *testing.T) {
	inBubble(t, func(f *fixture) {
		f.gh.Accounts[0].RepositorySelection = selected
		r := f.repo(100)
		p := f.begin()
		r.Put(at(4), open(9))
		f.gh.FailOn(9)
		f.run(p)
		f.wantPasses("the first round", "r100#9 17 10:00")
		f.wantFailing("the first round", "#9 1")

		r.Many(8, at(6), time.Second)
		r.Put(at(8), open(9))
		f.gh.Takes = time.Second
		var once sync.Once
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "read" {
				once.Do(func() { time.AfterFunc(500*time.Millisecond, func() { f.leave(100) }) })
			}
			return nil
		}
		f.until(at(10))
		f.run(p)
		f.wantPasses("the round", "r100#1 17 10:00", "r100#2 17 10:00", "r100#3 17 10:00", "r100#4 17 10:00")
		f.wantFailing("the round")
		f.wantFinished("the round", at(10))
	})
}

// If GitHub does not say whether a new pull request's repository is covered, there is no
// pass, and the next round asks again.
func TestTheCoverCannotBeRead(t *testing.T) {
	inBubble(t, func(f *fixture) {
		f.gh.Accounts[0].RepositorySelection = selected
		f.repo(100).Put(at(1), open(1))
		p := f.begin()
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "installation" {
				return githubtest.ErrBad
			}
			return nil
		}
		f.wantLines("the start", beginsLine)
		f.run(p)
		f.wantPasses("the first round")
		f.wantFailing("the first round", "#1 1")
		f.wantLines("the first round", unfinished)
		f.gh.Before = nil
		f.until(at(10))
		f.run(p)
		f.wantPasses("the next round", "r100#1 17 10:00")
		f.wantFinished("the next round", at(10))
	})
}

// A rate limit on the question whether a repository is covered ends the round. It is no
// failure of the pull requests, and they are not asked about before the wait is over.
func TestTheCoverMeetsARateLimit(t *testing.T) {
	inBubble(t, func(f *fixture) {
		f.gh.Accounts[0].RepositorySelection = selected
		f.repo(100).Many(40, at(1), time.Second)
		p := f.begin()
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "installation" {
				return githubtest.RefusedLimit(at(12))
			}
			return nil
		}
		f.wantLines("the start", beginsLine)
		f.gh.Made()
		f.run(p)
		f.until(at(10))
		f.run(p)
		asked := 0
		for _, c := range f.gh.Made() {
			if c == "installation" {
				asked++
			}
		}
		if asked == 0 || asked > atOnce {
			t.Errorf("asked %d times who covers the repository, want no more than the %d at once", asked, atOnce)
		}
		f.wantPasses("the limit")
		f.wantFailing("the limit")
		f.wantFinished("the limit", at(0))
		f.wantLines("the limit", limitLine+"2026-12-17T10:12:00.000Z err=")

		f.gh.Before = nil
		f.until(at(15))
		f.run(p)
		if got := f.entries(); len(got) != 40 {
			t.Errorf("queued %d after the wait, want all 40", len(got))
		}
		f.wantFinished("after the wait", at(15))
	})
}

// If the repositories cannot be listed, no pass is made, and the next round does it all.
func TestTheRepositoriesCannotBeListed(t *testing.T) {
	inBubble(t, func(f *fixture) {
		f.repo(100).Put(at(1), open(1))
		f.gh.Accounts[0].RepositorySelection = "selected"
		p := f.begin()
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "repositories" {
				return githubtest.ErrBad
			}
			return nil
		}
		f.wantLines("the start", beginsLine)
		f.run(p)
		f.wantPasses("the first round")
		f.wantFinished("the first round", at(0))
		f.wantLines("the first round", unfinished+`since=2026-12-17T10:00:00.000Z found=1 passes=0 runs=0 failed=0 next_in=5m0s err="listing the repositories: `)
		f.gh.Before = nil
		f.until(at(10))
		f.run(p)
		f.wantPasses("the next round", "r100#1 17 10:00")
	})
}

// Two copies that run at the same moment make one round between them, however long it
// takes.
func TestTwoCopies(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		a, b := f.begin(), f.copyOf()
		r.Many(40, at(1), time.Second)
		f.gh.Takes = time.Minute // So the round takes 10 minutes.
		var working sync.WaitGroup
		for _, p := range []*Poller{a, b} {
			working.Go(func() {
				for range 3 {
					f.run(p)
					time.Sleep(4 * time.Minute)
				}
			})
		}
		working.Wait()
		if got := len(f.gh.Reads()); got != 40 {
			t.Errorf("%d pull requests were read, want each of the 40 once", got)
		}
		if f.gh.Most != atOnce {
			t.Errorf("%d were read at once, want %d", f.gh.Most, atOnce)
		}
		if got := f.entries(); len(got) != 40 {
			t.Errorf("queued %d, want 40", len(got))
		}
		if got := slices.Concat(f.lines("WARN"), f.lines("ERROR")); len(got) != 0 {
			t.Errorf("logged %q", got)
		}
	})
}

// Once the claim is lost no further pass begins, and the round writes nothing.
func TestALostClaim(t *testing.T) {
	for _, tt := range []struct {
		name string
		lose func(f *fixture) error
		// left is who holds the record afterwards, or "none" if there is no record.
		left string
	}{
		{"the installation is deleted", func(f *fixture) error { return f.db.DeleteInstallation(ctx, 7) }, "none"},
		{"the webhook of a removal comes", func(f *fixture) error { return f.db.InstallationRemoved(ctx, 7, at(60)) }, ""},
		{"another copy takes over", func(f *fixture) error {
			_, claimed, err := f.db.ClaimRound(ctx, f.record(7), "other", at(60))
			if !claimed {
				return fmt.Errorf("not taken over: %w", err)
			}
			return err
		}, "other"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				p := f.begin()
				f.repo(100).Many(20, at(1), time.Second)
				f.gh.Takes = time.Second
				var once sync.Once
				f.gh.Before = func(op string, _ int64, n int) error {
					if op == "read" && n == 6 {
						once.Do(func() {
							if err := tt.lose(f); err != nil {
								t.Error(err)
							}
						})
					}
					return nil
				}
				f.wantLines("the start", beginsLine)
				f.run(p)
				// Four at a time: those beside the sixth had begun.
				if got := f.gh.Reads(); slices.Max(got) > 8 {
					t.Errorf("read %v, want none begun after the claim was lost", got)
				}
				f.wantLines("the round", endedLine)
				rounds, _, err := f.db.Rounds(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if tt.left == "none" {
					if len(rounds) != 0 {
						t.Errorf("the records are %+v, want none", rounds)
					}
				} else if r := f.record(7); r.Holder != tt.left || !r.BeganAt.Equal(at(60)) || len(r.Failing) != 0 {
					t.Errorf("the record is %+v, want the other copy's", r)
				}
			})
		})
	}
}

// A renewal finds that the claim is lost while the search is under way.
func TestALostClaimDuringTheSearch(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.begin()
		f.repo(100).Put(at(1), open(1))
		f.wantLines("the start", beginsLine)
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "search" {
				if err := f.db.DeleteInstallation(ctx, 7); err != nil {
					t.Error(err)
				}
				time.Sleep(2 * time.Minute)
			}
			return nil
		}
		f.run(p)
		f.wantPasses("the round")
		f.wantLines("the round", endedLine)
	})
}

// Once the claim is lost the reads in hand are cut short, whether a renewal finds it or
// the next pull request's turn.
func TestALostClaimCutsTheReads(t *testing.T) {
	for _, tt := range []struct {
		name string
		// slow is how long the read of the first pull request takes. Those of the others
		// take 100 seconds.
		slow, ends time.Duration
	}{
		{"at a renewal", 100 * time.Second, time.Minute},
		{"at the next turn", 40 * time.Second, 40 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				p := f.begin()
				f.repo(100).Many(8, at(1), time.Second)
				f.gh.Takes, f.gh.Slow = 100*time.Second, map[int]time.Duration{1: tt.slow}
				time.AfterFunc(30*time.Second, func() {
					if err := f.db.DeleteInstallation(ctx, 7); err != nil {
						t.Error(err)
					}
				})
				f.wantLines("the start", beginsLine)
				f.run(p)
				if took := f.now().Sub(at(5)); took != tt.ends {
					t.Errorf("the round took %v, want %v", took, tt.ends)
				}
				if got := f.gh.Reads(); !slices.Equal(got, []int{1, 2, 3, 4}) {
					t.Errorf("read %v, want the first four", got)
				}
				f.wantLines("the round", endedLine)
			})
		})
	}
}

// strict is a store that tells a caller whose context is done that a write failed,
// although it was made. before runs before each write.
type strict struct {
	*store.Memory
	before func()
}

func (s *strict) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if s.before != nil {
		s.before()
	}
	v, err := s.Memory.Put(ctx, r)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return v, err
}

// A stop at the moment of the claim, or during the work, does not leave a claim that
// would keep every copy away.
func TestAStopGivesTheClaimUp(t *testing.T) {
	for _, when := range []string{"claim", "read"} {
		t.Run(when, func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				st := &strict{Memory: f.mem}
				f.db = records.New(st)
				p := f.begin()
				f.repo(100).Put(at(1), open(1))
				running, stop := context.WithCancel(ctx)
				defer stop()
				if when == "claim" {
					st.before = stop
				} else {
					f.gh.Before = func(op string, _ int64, _ int) error {
						if op == "read" {
							stop()
						}
						return nil
					}
				}
				f.wantLines("the start", beginsLine)
				if err := p.Run(running); err != nil {
					t.Errorf("Run: %v", err)
				}
				f.wantFinished("the stop", at(0))
				f.wantLines("the stop", cutLine)
			})
		})
	}
}

// A stop cuts the round short. The claim is given up, no failure is counted, and the
// next start does the rest.
func TestAStopDuringARound(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.begin()
		f.repo(100).Many(20, at(1), time.Second)
		f.gh.Takes = time.Minute
		f.wantLines("the start", beginsLine)
		running, stop := context.WithCancel(ctx)
		time.AfterFunc(90*time.Second, stop)
		began := f.now()
		if err := p.Run(running); err != nil {
			t.Errorf("Run: %v", err)
		}
		if took := f.now().Sub(began); took != 90*time.Second {
			t.Errorf("the stop took until %v after the start, want it at once", took)
		}
		f.wantLines("the stop", cutLine+`; the first one after the next start does the rest" installation=7 account=acme since=2026-12-17T10:00:00.000Z found=20 passes=4 runs=0 failed=0`)
		f.wantFinished("the stop", at(0))
		f.wantFailing("the stop")
		f.gh.Reads()

		f.until(at(10))
		f.run(f.copyOf())
		if got := f.gh.Reads(); len(got) != 16 || got[0] != 5 {
			t.Errorf("the next start read %v, want the other 16", got)
		}
		f.wantFinished("the next start", at(10))
	})
}

// The round stops when a fifth of the calls is left, and at a rate limit. What it had no
// turn for is no failure, and the first round after the wait does it.
func TestTheRoundWaits(t *testing.T) {
	for _, tt := range []struct {
		name string
		// meet has the read of a pull request meet the wait.
		meet func(f *fixture, p *Poller) error
		line string
	}{
		{"the reserve", func(_ *fixture, p *Poller) error {
			p.allowances.Observe(githubapp.Limit{Installation: 7, Resource: "graphql", Remaining: 999, Total: 5000, Reset: at(43)})
			return nil
		}, reserveLine + "2026-12-17T10:43:00.000Z"},
		{"a rate limit", func(*fixture, *Poller) error { return githubtest.RefusedLimit(at(43)) }, limitLine + "2026-12-17T10:43:00.000Z err="},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				p := f.begin()
				f.repo(100).Many(20, at(1), time.Second)
				f.gh.Takes = time.Second
				f.gh.Before = func(op string, _ int64, n int) error {
					if op == "read" && n == 6 {
						return tt.meet(f, p)
					}
					return nil
				}
				f.wantLines("the start", beginsLine)
				f.run(p)
				if got := f.gh.Reads(); slices.Max(got) > 8 {
					t.Errorf("read %v, want no more than those in hand", got)
				}
				f.wantFinished("the wait", at(0))
				f.wantFailing("the wait")
				f.gh.Before = nil
				for n := 10; n <= 40; n += 5 {
					f.until(at(n))
					f.run(p)
				}
				if got := f.gh.Made(); len(got) != 7 {
					t.Errorf("calls %q during the wait, want the lists of installations alone", got)
				}
				f.wantLines("the wait", tt.line)
				f.until(at(45))
				f.run(p)
				f.wantFinished("after the wait", at(45))
				if got := f.entries(); len(got) != 20 {
					t.Errorf("queued %d, want all 20", len(got))
				}
				for _, e := range f.entries() {
					if !strings.HasSuffix(e, " 17 10:00") {
						t.Errorf("queued %q, want it dated at the last finished round", e)
					}
				}
			})
		})
	}
}

// Each refusal in a row doubles the wait. A round that makes a pass ends the row, and one
// with nothing to do does not.
func TestTheWaitsGrow(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		refused := false
		f.gh.Before = func(op string, _ int64, _ int) error {
			if refused && op == "search" {
				return githubtest.RefusedLimit(f.now())
			}
			return nil
		}
		for i, tt := range []struct {
			refused, changed bool
			// waits is how many minutes the rounds wait afterwards.
			waits int
		}{{true, false, 1}, {true, false, 2}, {false, false, 0}, {true, false, 4}, {false, true, 0}, {true, false, 1}} {
			f.until(at(5 * (i + 1)))
			if refused = tt.refused; tt.changed {
				r.Put(f.now(), open(i))
			}
			f.run(p)
			until := f.now()
			if w := p.allowances.held(7, f.now()); w != nil {
				until = w.Until
			}
			if got := until.Sub(f.now()); got != time.Duration(tt.waits)*time.Minute {
				t.Errorf("run %d: a wait of %v, want %d minutes", i, got, tt.waits)
			}
		}
	})
}

// A suspended installation is skipped, and the log says it once.
func TestASuspendedInstallation(t *testing.T) {
	inBubble(t, func(f *fixture) {
		f.repo(100).Put(at(1), open(1))
		p := f.begin()
		f.wantLines("the start", beginsLine)
		// GitHub's list does not say it yet.
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "search" {
				return &githubapp.Error{Method: "POST", Path: "/x", Status: 403, Message: "This installation has been suspended"}
			}
			return nil
		}
		f.run(p)
		f.gh.Accounts[0].SuspendedAt = at(4)
		f.gh.Made()
		for n := 10; n <= 40; n += 5 {
			f.until(at(n))
			f.run(p)
		}
		if got := f.gh.Made(); len(got) != 7 {
			t.Errorf("calls %q while suspended, want the lists of installations alone", got)
		}
		f.wantLines("while suspended", suspendLine)

		f.gh.Accounts[0].SuspendedAt, f.gh.Before = time.Time{}, nil
		f.until(at(45))
		f.run(p)
		f.wantPasses("afterwards", "r100#1 17 10:00")
		f.wantLines("afterwards", doneLine)
	})
}

// The GitHub App is uninstalled while a round goes on.
func TestUninstalledDuringARound(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.begin()
		f.repo(100).Many(20, at(1), time.Second)
		f.gh.Takes = time.Second
		f.gh.Before = func(op string, _ int64, n int) error {
			if op == "read" && n >= 6 {
				return fmt.Errorf("GitHub gives no token: %w", githubapp.ErrInstallationGone)
			}
			return nil
		}
		f.wantLines("the start", beginsLine)
		f.run(p)
		if got := f.gh.Reads(); slices.Max(got) > 8 {
			t.Errorf("read %v, want no more than those in hand", got)
		}
		f.wantFinished("the round", at(0))
		f.wantFailing("the round")
		f.wantLines("the round", uninstalled)
	})
}

// A webhook's pass that saves a pull request's record before its turn leaves nothing to
// do for the round.
func TestAWebhookBeforeTheTurn(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.begin()
		r := f.repo(100)
		r.Many(5, at(1), time.Second)
		f.gh.Takes, f.gh.Slow = time.Second, map[int]time.Duration{2: time.Minute, 3: time.Minute, 4: time.Minute}
		passes := p.passes.(noted).Runner
		var once sync.Once
		f.gh.Before = func(op string, _ int64, n int) error {
			if op == "read" && n == 1 {
				once.Do(func() {
					e := githubapp.PullRequestEvent{InstallationID: 7, Repository: githubapp.RepoRef{ID: 100, Owner: "acme", Name: "r100"}, Number: 5, Action: "opened"}
					if err := passes.Handle(ctx, githubapp.Delivery{GUID: "g", Event: e}, f.now()); err != nil {
						t.Error(err)
					}
				})
			}
			return nil
		}
		f.run(p)
		f.wantPasses("the round", "r100#1 17 10:00", "r100#2 17 10:00", "r100#3 17 10:00", "r100#4 17 10:00")
		if got := f.entries(); len(got) != 5 {
			t.Errorf("queued %q, want one for each", got)
		}
		f.wantFinished("the round", at(5))
	})
}

// If the installations cannot be listed, the run fails, and the timer logs it.
func TestTheInstallationsCannotBeListed(t *testing.T) {
	inBubble(t, func(f *fixture) {
		f.gh.Before = func(string, int64, int) error { return githubtest.ErrBad }
		if err := f.copyOf().Run(ctx); !errors.Is(err, githubtest.ErrBad) {
			t.Errorf("Run = %v, want GitHub's error", err)
		}
	})
}
