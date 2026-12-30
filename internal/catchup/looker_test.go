// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package catchup

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/pass"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

// The passes that a look makes in production.
var _ Passes = (*pass.Runner)(nil)

const (
	owner     = 1
	desk      = records.DeliveryName("desk")
	mergeSHA  = "mmm"
	author    = 42
	theAuthor = "U42"
)

// outage is GitHub, a store and any number of copies of PullCue, on the clock of a
// synctest bubble.
type outage struct {
	*testing.T
	begun time.Time
	mem   store.Store
	db    *records.DB
	gh    *fakeGitHub
	// logged is what every copy logs, from DEBUG up.
	logged *lockedBuffer
}

type lockedBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

// lines gives the lines of a level, without their time and level.
func (b *lockedBuffer) lines(level string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for line := range strings.Lines(b.String()) {
		if _, rest, ok := strings.Cut(line, "level="+level+" "); ok {
			out = append(out, strings.TrimSpace(rest))
		}
	}
	return out
}

// inOutage runs a test in a bubble, whose clock begins at at(0) and stands still
// while anything works.
func inOutage(t *testing.T, s store.Store, test func(*outage)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		o := &outage{T: t, begun: time.Now(), mem: s, db: records.New(s), logged: &lockedBuffer{}}
		o.gh = &fakeGitHub{o: o, repos: map[int64]*fakeRepo{}, covers: map[int64]int64{}}
		test(o)
	})
}

func (o *outage) now() time.Time { return t0.Add(time.Since(o.begun)) }

// until lets the time pass.
func (o *outage) until(t time.Time) {
	o.Helper()
	d := t.Sub(o.now())
	if d < 0 {
		o.Fatalf("it is after %v already", t)
	}
	time.Sleep(d)
}

// missed records that a repository of an installation missed webhooks. The installation
// covers the repository, unless the test has said otherwise.
func (o *outage) missed(installation, repo int64, times ...time.Time) {
	o.Helper()
	if _, err := o.db.AddMissed(ctx, records.InstallationID(installation), records.RepositoryID(repo), times, o.now()); err != nil {
		o.Fatal(err)
	}
	if _, said := o.gh.covers[repo]; !said {
		o.gh.covers[repo] = installation
	}
}

// waits reads the record of a repository that is still to be looked at. found is
// false if there is none.
func (o *outage) waits(repo int64) (l records.Look, found bool) {
	o.Helper()
	looks, damaged, err := o.db.Looks(ctx)
	if err != nil || len(damaged) > 0 {
		o.Fatalf("Looks: %v, %v", damaged, err)
	}
	for _, l := range looks {
		if int64(l.Repository) == repo {
			return l, true
		}
	}
	return records.Look{}, false
}

// waiting is waits for a repository that must be waiting, with no claim on it.
func (o *outage) waiting(repo int64) records.Look {
	o.Helper()
	l, found := o.waits(repo)
	if !found || l.Holder != "" {
		o.Fatalf("the record of %d is %+v, found %v; want it to wait, with no claim", repo, l, found)
	}
	return l
}

func (o *outage) wantLooked(repos ...int64) {
	o.Helper()
	for _, repo := range repos {
		if l, found := o.waits(repo); found {
			o.Errorf("the repository %d is still to be looked at: %+v", repo, l)
		}
	}
}

func (o *outage) wantLines(level string, want ...string) {
	o.Helper()
	if got := o.logged.lines(level); !slices.Equal(got, want) {
		o.Errorf("%s lines are\n%s\nwant\n%s", level, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// entries gives what is queued, as its destination, event and pull request, with the
// time it happened.
func (o *outage) entries() []string {
	o.Helper()
	entries, _, err := o.db.Entries(ctx)
	if err != nil {
		o.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, fmt.Sprintf("%s %s #%d %s", e.Destination, e.Event, e.PR.Number, e.Happened.Format("15:04")))
	}
	slices.Sort(out)
	return out
}

// fakeRepo is a repository on GitHub. Its pull requests are kept with the times at
// which they were last updated.
type fakeRepo struct {
	id      int64
	name    string
	prs     map[int]githubapp.PullRequest
	updated map[int]time.Time
	// runs are the workflow runs that have finished, by their commit.
	runs map[string][]githubapp.WorkflowRunEvent
}

// put opens or changes a pull request, at a time.
func (r *fakeRepo) put(at time.Time, pr githubapp.PullRequest) {
	pr.RepositoryID, pr.Repository = r.id, r.name
	r.prs[pr.Number], r.updated[pr.Number] = pr, at
}

// fakeGitHub answers every call that a look and its passes make.
type fakeGitHub struct {
	o  *outage
	mu sync.Mutex
	// repos are the repositories by ID.
	repos map[int64]*fakeRepo
	// covers is the installation that covers each repository, by their IDs, or 0 for
	// none.
	covers map[int64]int64
	// before runs before each call, by the name of the operation, and can refuse it.
	// n is the number of the pull request, for a read of one.
	before func(op string, installation int64, n int) error
	// takes is how long the read of a pull request takes.
	takes time.Duration
	// slow is how long the reads of some pull requests take instead.
	slow map[int]time.Duration

	calls []string
	// lists is the time that each list went back to.
	lists []time.Time
	// reading counts the reads in hand, and most how many there were at once.
	reading, most int
}

// repo makes a repository, which every installation can read.
func (f *fakeGitHub) repo(id int64) *fakeRepo {
	r := &fakeRepo{id: id, name: fmt.Sprintf("acme/r%d", id), prs: map[int]githubapp.PullRequest{}, updated: map[int]time.Time{}, runs: map[string][]githubapp.WorkflowRunEvent{}}
	f.repos[id] = r
	return r
}

func (f *fakeGitHub) call(op string, installation int64, n int) error {
	f.mu.Lock()
	what := op
	if n != 0 {
		what = fmt.Sprintf("%s %d", op, n)
	}
	f.calls = append(f.calls, what)
	before := f.before
	f.mu.Unlock()
	if before != nil {
		return before(op, installation, n)
	}
	return nil
}

func (f *fakeGitHub) RepositoryByID(ctx context.Context, installation, id int64) (githubapp.Repository, bool, error) {
	if err := errors.Join(f.call("repository", installation, 0), ctx.Err()); err != nil {
		return githubapp.Repository{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.repos[id]
	if !ok {
		return githubapp.Repository{}, false, nil
	}
	return githubapp.Repository{ID: r.id, FullName: r.name}, true, nil
}

func (f *fakeGitHub) RepositoryInstallationByID(ctx context.Context, id int64) (githubapp.Installation, bool, error) {
	if err := errors.Join(f.call("installation", 0, 0), ctx.Err()); err != nil {
		return githubapp.Installation{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.repos[id] == nil || f.covers[id] == 0 {
		return githubapp.Installation{}, false, nil
	}
	return githubapp.Installation{ID: f.covers[id]}, true, nil
}

func (f *fakeGitHub) named(name string) *fakeRepo {
	for _, r := range f.repos {
		if r.name == name {
			return r
		}
	}
	return nil
}

func (f *fakeGitHub) PullRequestsUpdatedSince(ctx context.Context, installation int64, owner, name string, since time.Time) (githubapp.UpdatedPullRequests, bool, error) {
	if err := errors.Join(f.call("list", installation, 0), ctx.Err()); err != nil {
		return githubapp.UpdatedPullRequests{}, false, err
	}
	f.mu.Lock()
	f.lists = append(f.lists, since)
	r := f.named(owner + "/" + name)
	f.mu.Unlock()
	if r == nil {
		return githubapp.UpdatedPullRequests{}, false, nil
	}
	list := githubapp.UpdatedPullRequests{RepositoryID: r.id}
	for {
		page := f.page(r, list.PullRequests)
		for _, pr := range page {
			if pr.UpdatedAt.Before(since) {
				return list, true, nil
			}
			list.PullRequests = append(list.PullRequests, pr)
		}
		if len(page) < listPage {
			return list, true, nil
		}
		if err := errors.Join(f.call("page", installation, 0), ctx.Err()); err != nil {
			return githubapp.UpdatedPullRequests{}, false, err
		}
	}
}

// page gives the pull requests that come after those of the pages before it, as they
// are at present, the one that was updated last at the front.
func (f *fakeGitHub) page(r *fakeRepo, before []githubapp.UpdatedPullRequest) []githubapp.UpdatedPullRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	order := func(a, b githubapp.UpdatedPullRequest) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.Number, b.Number))
	}
	var page []githubapp.UpdatedPullRequest
	for n, at := range r.updated {
		pr := githubapp.UpdatedPullRequest{Number: n, UpdatedAt: at, State: r.prs[n].State, ClosedAt: r.prs[n].ClosedAt}
		if len(before) == 0 || order(pr, before[len(before)-1]) > 0 {
			page = append(page, pr)
		}
	}
	slices.SortFunc(page, order)
	return page[:min(len(page), listPage)]
}

func (f *fakeGitHub) PullRequest(ctx context.Context, installation int64, owner, name string, number int, _ bool) (githubapp.PullRequest, bool, error) {
	f.mu.Lock()
	f.reading++
	f.most = max(f.most, f.reading)
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.reading--
		f.mu.Unlock()
	}()
	if err := f.call("read", installation, number); err != nil {
		return githubapp.PullRequest{}, false, err
	}
	if takes := cmp.Or(f.slow[number], f.takes); takes > 0 {
		select {
		case <-time.After(takes):
		case <-ctx.Done():
			return githubapp.PullRequest{}, false, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return githubapp.PullRequest{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.named(owner + "/" + name)
	if r == nil {
		return githubapp.PullRequest{}, false, nil
	}
	pr, ok := r.prs[number]
	return pr, ok, nil
}

func (f *fakeGitHub) FinishedRuns(ctx context.Context, installation int64, owner, name, sha string) ([]githubapp.WorkflowRunEvent, bool, error) {
	if err := errors.Join(f.call("runs "+sha, installation, 0), ctx.Err()); err != nil {
		return nil, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.named(owner + "/" + name)
	if r == nil || r.runs == nil {
		return nil, false, nil
	}
	return r.runs[sha], true, nil
}

// made gives the calls since the last time it was asked.
func (f *fakeGitHub) made() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := f.calls
	f.calls = nil
	return calls
}

// reads gives the pull requests read since the last time the calls were asked for, in
// order of their numbers.
func (f *fakeGitHub) reads() []int {
	var out []int
	for _, c := range f.made() {
		var n int
		if _, err := fmt.Sscanf(c, "read %d", &n); err == nil {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

func (o *outage) wantReads(when string, want ...int) {
	o.Helper()
	if got := o.gh.reads(); !slices.Equal(got, want) {
		o.Errorf("%s: read %v, want %v", when, got, want)
	}
}

// copyOf starts a copy of PullCue, with the real passes.
func (o *outage) copyOf() *Looker {
	log := slog.New(slog.NewTextHandler(o.logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return NewLooker(LookerDeps{Records: o.db, GitHub: o.gh, Passes: o.passes(), Now: o.now, Log: log})
}

func (o *outage) passes() *pass.Runner {
	return pass.NewRunner(pass.Deps{
		Records: o.db, GitHub: o.gh, Deliveries: []pass.Delivery{toDesk{}},
		Settings: settings.Deliveries{First: records.Boxes{settings.ChecksFailed: true, settings.ReviewsComplete: true, settings.WorkflowFailed: true},
			All: []settings.Delivery{{Name: desk, Connected: func(context.Context, records.GitHubUserID) (bool, error) { return true, nil }}}},
		Channels: desk, Wake: func([]records.Entry) {}, Now: o.now, Log: slog.New(slog.DiscardHandler),
	})
}

// toDesk is a delivery that everyone is on.
type toDesk struct{}

func (toDesk) Name() records.DeliveryName { return desk }

func (toDesk) Destination(context.Context, records.GitHubUserID) (string, bool, error) {
	return theAuthor, true, nil
}

func (o *outage) run(k *Looker) {
	o.Helper()
	if err := k.Run(ctx); err != nil {
		o.Fatalf("Run: %v", err)
	}
}

func open(number int) githubapp.PullRequest {
	return githubapp.PullRequest{Number: number, Title: "Add a thing", URL: "https://github.com/acme/r/pull/1", State: githubapp.PROpen,
		Author: githubapp.Account{ID: author, Login: "octocat", Type: "User"}, BaseBranch: "main", HeadSHA: "aaa", ReadyAt: at(-600),
		ReviewDecision: githubapp.ReviewRequired, Labels: []string{}, Checks: []githubapp.Check{}}
}

func failing(pr githubapp.PullRequest) githubapp.PullRequest {
	pr.Checks = []githubapp.Check{{Name: "required", Result: "FAILURE", Required: true}}
	return pr
}

func closed(pr githubapp.PullRequest, at time.Time) githubapp.PullRequest {
	pr.State, pr.ClosedAt = githubapp.PRClosed, at
	return pr
}

func merged(pr githubapp.PullRequest, at time.Time) githubapp.PullRequest {
	pr.State, pr.ClosedAt, pr.MergedAt, pr.MergeSHA = githubapp.PRMerged, at, at, mergeSHA
	return pr
}

// subscribe has the author told about a repository, and a channel sent its pull
// requests that need a review.
func (o *outage) subscribe(repo int64) {
	o.Helper()
	name := o.gh.repos[repo].name
	if _, err := o.db.CreatePersonRepo(ctx, records.PersonRepo{Person: author, Repository: records.RepositoryID(repo), RepositoryName: name,
		State: records.RepoOn, Filters: settings.DefaultFilters(), ChangedAt: t0}); err != nil {
		o.Fatal(err)
	}
	if _, err := o.db.AddRule(ctx, records.Rule{Repositories: []records.RuleRepository{{ID: records.RepositoryID(repo), Name: name}},
		Channel: chat.Channel{ID: "C1"}, OnApproval: records.ModeNone, OnMerge: records.ModeNone, OnClose: records.ModeNone}); err != nil {
		o.Fatal(err)
	}
}

// errBad is a failure of the work of one pull request.
var errBad = errors.New("GitHub GraphQL: something went wrong")

// refusedLimit is GitHub's refusal of a call for a rate limit that holds until a time.
func refusedLimit(until time.Time) error {
	return fmt.Errorf("reading: %w", &githubapp.Error{Method: "GET", Path: "/x", Status: 403, Message: "API rate limit exceeded", RateLimited: true, LimitedUntil: until})
}

func TestALookReadsWhatChanged(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		r := o.gh.repo(100)
		o.subscribe(100)
		r.put(at(-61), failing(open(1)))
		r.put(at(-60), failing(open(2))) // The mark, which is read.
		r.put(at(-30), failing(open(3)))
		r.put(at(20), failing(open(4)))
		r.put(at(25), closed(open(5), at(-61)))
		r.put(at(26), closed(open(6), at(-59)))
		r.put(at(27), merged(open(7), at(10)))
		o.until(at(30))
		o.missed(7, 100, at(0), at(28))
		k := o.copyOf()
		o.run(k)
		o.wantReads("the look", 2, 3, 4, 6, 7)
		o.wantLooked(100)
		if got, want := o.entries(), []string{
			"C1 needs_review #2 10:00", "C1 needs_review #3 10:00", "C1 needs_review #4 10:00",
			"U42 checks_failed #2 10:00", "U42 checks_failed #3 10:00", "U42 checks_failed #4 10:00",
		}; !slices.Equal(got, want) {
			t.Errorf("queued\n%q\nwant\n%q", got, want)
		}
		o.wantLines("INFO", `msg="looked at what changed in a repository that missed webhooks" installation=7 repository=acme/r100 repository_id=100 since=2026-12-17T09:00:00.000Z pull_requests=5`)
		o.wantLines("WARN")
		if got := o.logged.lines("DEBUG"); len(got) != 5 || !slices.Contains(got, `msg="looked at a pull request" installation=7 repository=acme/r100 repository_id=100 pr=4`) {
			t.Errorf("DEBUG lines %q, want one for each pull request", got)
		}

		// Nothing is left to look at.
		o.run(k)
		if got := o.gh.made(); len(got) != 0 {
			t.Errorf("a later run made the calls %q", got)
		}
	})
}

// A look begins no sooner than a minute after the newest missed webhook.
func TestALookWaitsForTheMinute(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).put(at(1), open(1))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		o.until(at(1))
		o.run(k)
		o.wantReads("a minute after")
		o.until(at(1).Add(time.Second))
		o.run(k)
		o.wantReads("later", 1)
	})
}

// PullCue has no record of the pull requests, which no webhook would have shown it.
func TestALookFindsPullRequestsNeverSeen(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		r := o.gh.repo(100)
		o.subscribe(100)
		r.put(at(5), failing(open(1)))
		r.put(at(6), closed(failing(open(2)), at(-20)))
		r.put(at(7), merged(failing(open(3)), at(-20)))
		o.until(at(30))
		o.missed(7, 100, at(0))
		o.run(o.copyOf())
		o.wantReads("the look", 1, 2, 3)
		if got, want := o.entries(), []string{"C1 needs_review #1 10:00", "U42 checks_failed #1 10:00"}; !slices.Equal(got, want) {
			t.Errorf("queued %q, want %q", got, want)
		}
		for n, state := range map[int]records.PRState{1: records.PROpen, 2: records.PRClosed, 3: records.PRMerged} {
			pr, found, err := o.db.PR(ctx, records.PRRef{Installation: 7, Repository: 100, Number: n})
			if err != nil || !found || pr.State != state {
				t.Errorf("the record of #%d is %s, found %v, %v; want %s", n, pr.State, found, err, state)
			}
		}
	})
}

// many opens n pull requests, numbered in the order of their updates, which are step
// apart from a time on.
func (r *fakeRepo) many(n int, from time.Time, step time.Duration) {
	for i := range n {
		r.put(from.Add(time.Duration(i)*step), open(i+1))
	}
}

// failOn fails the reads of some pull requests.
func (f *fakeGitHub) failOn(prs ...int) {
	f.before = func(op string, _ int64, n int) error {
		if op == "read" && slices.Contains(prs, n) {
			return errBad
		}
		return nil
	}
}

func TestTheMarkOfALook(t *testing.T) {
	second := time.Second
	for _, tt := range []struct {
		name string
		n    int
		from time.Time
		step time.Duration
		fail []int
		// reads is how many pull requests the look reads, and mark its mark.
		reads int
		mark  time.Time
	}{
		{"the first one fails", 9, at(0), second, []int{1}, 9, at(-60)},
		{"one fails and the later ones do not", 9, at(0), second, []int{4}, 9, at(0).Add(2 * second)},
		{"the last one of the hundred fails", 150, at(0), second, []int{100}, 100, at(0).Add(98 * second)},
		{"the first one of the next hundred fails", 150, at(0), second, []int{101}, 150, at(0).Add(99 * second)},
		{"two fail", 150, at(0), second, []int{30, 7}, 100, at(0).Add(5 * second)},
		// The list was made at at(30).
		{"updated in the last minutes", 150, at(26), second, []int{120}, 150, at(25)},
		{"all updated at the same time", 9, at(3), 0, []int{5}, 9, at(3)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inOutage(t, store.NewMemory(), func(o *outage) {
				r := o.gh.repo(100)
				r.many(tt.n, tt.from, tt.step)
				o.gh.failOn(tt.fail...)
				o.until(at(30))
				o.missed(7, 100, at(0))
				k := o.copyOf()
				o.run(k)
				if got := len(o.gh.reads()); got != tt.reads {
					t.Errorf("read %d, want %d", got, tt.reads)
				}
				l := o.waiting(100)
				if tt.step > 0 && !l.Mark.Equal(tt.mark) {
					t.Errorf("the mark is %v, want %v", l.Mark, tt.mark)
				}
				if l.Fails != 1 || l.FailedPR != slices.Min(tt.fail) && tt.step > 0 || l.PRFails != 1 || !l.RetryAt.Equal(at(31)) {
					t.Errorf("the record is %+v, want one failure, of the first that failed, and another try in a minute", l)
				}

				// The next look goes on from the mark, and reads the rest.
				o.gh.before = nil
				o.until(at(31))
				o.run(k)
				o.wantLooked(100)
				read := o.gh.reads()
				for n := slices.Min(tt.fail); n <= tt.n; n++ {
					if !slices.Contains(read, n) {
						t.Errorf("the next look did not read %d", n)
					}
				}
			})
		})
	}
}

func TestAFailedLookIsLogged(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(9, at(0), time.Second)
		o.gh.failOn(4, 6)
		o.until(at(30))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		o.run(k)
		const failed = `msg="the look at a repository that missed webhooks failed; trying again later" installation=7 `
		o.wantLines("WARN", failed+`repository=acme/r100 repository_id=100 since=2026-12-17T09:00:00.000Z pull_requests=7 pr=4 next_in=1m0s err="GitHub GraphQL: something went wrong"`)
		o.wantLines("INFO")

		// A failure before the repository's name is known names it by its ID.
		o.logged.Reset()
		o.gh.before = func(string, int64, int) error { return errBad }
		o.until(at(31))
		o.run(k)
		o.wantLines("WARN", failed+`repository_id=100 since=2026-12-17T10:00:02.000Z pull_requests=0 next_in=2m0s err="GitHub GraphQL: something went wrong"`)
	})
}

// everyMinute runs a copy each minute, as the timer does, until a time.
func (o *outage) everyMinute(k *Looker, end time.Time) {
	o.Helper()
	for o.now().Before(end) {
		o.run(k)
		time.Sleep(time.Minute)
	}
}

// Two pull requests that fail at every look are each left out after five, and the look
// then ends.
func TestPullRequestsThatAlwaysFail(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		r := o.gh.repo(100)
		r.many(20, at(0), 0)
		// They were updated at nearly the same time, and the others are read each time.
		for n := range 20 {
			r.updated[n+1] = at(0).Add(time.Duration(n) * time.Millisecond)
		}
		tries := map[int][]time.Time{}
		o.gh.before = func(op string, _ int64, n int) error {
			if op == "read" && (n == 5 || n == 6) {
				o.gh.mu.Lock()
				defer o.gh.mu.Unlock()
				tries[n] = append(tries[n], o.now())
				return errBad
			}
			return nil
		}
		o.until(at(30))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		o.everyMinute(k, at(60))
		// The first is left out at its fifth look, 1, 2, 4 and 8 minutes after the one
		// before, and the look ends there for the second one's first failure. The first
		// look moves the mark as far as the fourth pull request, so the count of failed
		// looks begins with it.
		if got, want := tries[5], []time.Time{at(30), at(31), at(33), at(37), at(45)}; !slices.EqualFunc(got, want, time.Time.Equal) {
			t.Errorf("the first was tried at %v, want %v", got, want)
		}
		if l := o.waiting(100); !slices.Equal(l.LeftOut, []int{5}) || l.FailedPR != 6 {
			t.Errorf("the record is %+v, want the first left out and the second failing", l)
		}
		o.everyMinute(k, at(120))
		o.wantLooked(100)
		if got := len(tries[5]); got != 5 {
			t.Errorf("the first was tried %d times after it was left out", got-5)
		}
		// Its failures count from the look at which it was the first to fail.
		if got := len(tries[6]); got != 9 {
			t.Errorf("the second was tried %d times, want 9", got)
		}
		const left = `msg="a pull request is left out after it failed at 5 looks at its repository, so what changed there may not have been told" installation=7 repository=acme/r100 repository_id=100 pr=`
		o.wantLines("ERROR", left+`5 err="GitHub GraphQL: something went wrong"`, left+`6 err="GitHub GraphQL: something went wrong"`)
		if got := o.logged.lines("INFO"); len(got) != 1 {
			t.Errorf("INFO lines %q, want the one for the look that was done", got)
		}
	})
}

// GitHub answers lists and refuses every read for 3 hours. No pull request is to blame
// for that, so none is left out.
func TestAnOutageOfReads(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(40, at(0), time.Second)
		o.gh.before = func(op string, _ int64, _ int) error {
			if op == "read" {
				return errBad
			}
			return nil
		}
		o.until(at(30))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		o.everyMinute(k, at(30+3*60))
		if l := o.waiting(100); len(l.LeftOut) != 0 || l.PRFails != 0 || l.Fails < 10 {
			t.Errorf("the record is %+v, want the failures of the look and none of a pull request", l)
		}
		o.gh.before = nil
		o.gh.made()
		o.until(at(30 + 4*60))
		o.run(k)
		o.wantLooked(100)
		if got := len(o.gh.reads()); got != 40 {
			t.Errorf("read %d after the outage, want all 40", got)
		}
		o.wantLines("ERROR")
	})
}

// The last try of a pull request falls in an outage of all reads. It is not left out for
// that, and is once the others are read again.
func TestALastTryInAnOutageOfReads(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(9, at(0), time.Second)
		o.gh.failOn(1)
		o.until(at(30))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		o.everyMinute(k, at(40))
		o.gh.failOn(1, 2, 3, 4, 5, 6, 7, 8, 9)
		o.everyMinute(k, at(100))
		if l := o.waiting(100); l.PRFails != 4 || l.Fails < 5 || len(l.LeftOut) != 0 {
			t.Errorf("the record is %+v, want the 4 failures from before the outage", l)
		}
		o.gh.failOn(1)
		o.everyMinute(k, at(120))
		o.wantLooked(100)
		if got := o.logged.lines("ERROR"); len(got) != 1 || !strings.Contains(got[0], "is left out") {
			t.Errorf("ERROR lines %q, want the one for the pull request", got)
		}
	})
}

// The only pull request of a repository fails each time. It is never left out, because
// nothing says that it is to blame, and the log names it all the same.
func TestTheOnlyPullRequestAlwaysFails(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(1, at(0), 0)
		o.gh.failOn(1)
		o.until(at(30))
		o.missed(7, 100, at(0))
		o.everyMinute(o.copyOf(), at(2*24*60))
		o.wantLooked(100)
		warned, failed := o.logged.lines("WARN"), o.logged.lines("ERROR")
		if len(warned) != 99 || len(failed) != 1 || !strings.Contains(failed[0], "is given up") {
			t.Errorf("%d WARN lines and the ERROR lines %q, want 99 failures and the look given up", len(warned), failed)
		}
		for _, line := range append(warned, failed...) {
			if !strings.Contains(line, " pr=1 ") {
				t.Errorf("logged %q, want the pull request named", line)
			}
		}
	})
}

// What ends a look at the first list ends it at the second as well.
func TestTheSecondList(t *testing.T) {
	const prs = 150
	// The first list's work is done, up to the last pull request on it.
	first := at(0).Add((prs - 1) * time.Second)
	for _, tt := range []struct {
		name string
		// during runs at the read of the one pull request that the second list has.
		during func(o *outage) error
		looks  func(l records.Look) bool
		line   string
	}{
		{"a failure", func(*outage) error { return errBad },
			func(l records.Look) bool {
				return l.Fails == 1 && l.FailedPR == prs && l.PRFails == 1 && l.Mark.Equal(first)
			}, "failed; trying again later"},
		{"a rate limit", func(*outage) error { return refusedLimit(at(50)) },
			func(l records.Look) bool { return l.Fails == 0 && l.Mark.Equal(first) }, "GitHub's rate limit is reached"},
		{"an addition", func(o *outage) error { o.missed(7, 100, at(29)); return nil },
			func(l records.Look) bool { return l.Fails == 0 && l.NewestMissed.Equal(at(29)) }, "missed more webhooks while PullCue looked at it"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inOutage(t, store.NewMemory(), func(o *outage) {
				r := o.gh.repo(100)
				r.many(prs, at(0), time.Second)
				lists := 0
				o.gh.before = func(op string, _ int64, n int) error {
					o.gh.mu.Lock()
					if op == "list" {
						lists++
					}
					if lists == 2 && op == "list" {
						// It has changed since the first list, so the second has it.
						r.updated[prs] = at(30)
					}
					second := lists == 2 && op == "read"
					o.gh.mu.Unlock()
					if second && n == prs {
						return tt.during(o)
					}
					return nil
				}
				o.until(at(30))
				o.missed(7, 100, at(0))
				k := o.copyOf()
				o.run(k)
				if l := o.waiting(100); !tt.looks(l) {
					t.Errorf("the record is %+v", l)
				}
				lines := append(o.logged.lines("INFO"), o.logged.lines("WARN")...)
				if len(lines) != 1 || !strings.Contains(lines[0], tt.line) || !strings.Contains(lines[0], fmt.Sprintf("pull_requests=%d", prs)) {
					t.Errorf("logged %q, want one line with %q", lines, tt.line)
				}
				o.gh.before = nil
				o.until(at(51))
				o.run(k)
				o.wantLooked(100)
			})
		})
	}
}

// Others that were read in an earlier hundred of the same look count, so the failure of
// a pull request that is alone in its hundred counts against it.
func TestAFailureAloneInItsHundred(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(101, at(0), time.Second)
		o.gh.failOn(101)
		o.until(at(30))
		o.missed(7, 100, at(0))
		o.run(o.copyOf())
		if l := o.waiting(100); l.FailedPR != 101 || l.PRFails != 1 {
			t.Errorf("the record is %+v, want the pull request's failure", l)
		}
	})
}

// A pull request that is updated while GitHub's list is read moves to the front, and is
// on none of the pages. A second list has it.
func TestAPullRequestThatMovesInTheList(t *testing.T) {
	for _, tt := range []struct {
		name string
		n    int
		from time.Time
		// moves is updated before the second page is read, if there is one.
		moves int
		// lists is how many lists are made, and reads how many reads. read is how many
		// pull requests the log says were read.
		lists, reads, read int
	}{
		{"one page", 99, at(0), 0, 1, 99, 99},
		{"one page that is full", 100, at(0), 0, 2, 100, 100},
		{"the only one of the second page", 101, at(0), 1, 2, 101, 101},
		{"one of three pages", 250, at(0), 20, 2, 250, 250},
		{"all updated in the last minutes", 250, at(25), 0, 2, 500, 250},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inOutage(t, store.NewMemory(), func(o *outage) {
				r := o.gh.repo(100)
				r.many(tt.n, tt.from, time.Second)
				moved := false
				o.gh.before = func(op string, _ int64, _ int) error {
					if op == "page" && tt.moves != 0 && !moved {
						moved = true
						o.gh.mu.Lock()
						defer o.gh.mu.Unlock()
						r.updated[tt.moves] = at(30)
					}
					return nil
				}
				o.until(at(30))
				o.missed(7, 100, at(0))
				o.run(o.copyOf())
				o.wantLooked(100)
				want := []time.Time{at(-60), at(25)}[:tt.lists]
				if got := o.gh.lists; !slices.EqualFunc(got, want, time.Time.Equal) {
					t.Errorf("listed back to %v, want %v", got, want)
				}
				reads := o.gh.reads()
				if len(reads) != tt.reads || tt.moves != 0 && !slices.Contains(reads, tt.moves) {
					t.Errorf("read %v, want %d, with #%d", reads, tt.reads, tt.moves)
				}
				if got := o.logged.lines("INFO"); len(got) != 1 || !strings.HasSuffix(got[0], fmt.Sprintf(" pull_requests=%d", tt.read)) {
					t.Errorf("INFO lines %q, want %d pull requests", got, tt.read)
				}
			})
		})
	}
}

// A look that always fails, but not at a pull request, is given up at the hundredth
// failure in a row.
func TestALookThatAlwaysFails(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100)
		var tries []time.Time
		o.gh.before = func(op string, installation int64, _ int) error {
			if op != "list" {
				return nil
			}
			tries = append(tries, o.now())
			switch len(tries) {
			case 50, 51:
				// A wait for the allowance is not a failure, and does not start the count
				// again.
				return refusedLimit(o.now().Add(time.Minute))
			}
			return errBad
		}
		o.until(at(30))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		o.everyMinute(k, at(3*24*60))
		o.wantLooked(100)
		if len(tries) != 102 {
			t.Errorf("tried %d times, want 100 and the 2 that were refused", len(tries))
		}
		for i, minutes := range []int{1, 2, 4, 8, 15, 15} {
			if got := tries[i+1].Sub(tries[i]); got != time.Duration(minutes)*time.Minute {
				t.Errorf("the wait after failure %d was %v, want %d minutes", i+1, got, minutes)
			}
		}
		if took := tries[len(tries)-1].Sub(tries[0]); took < 23*time.Hour || took > 26*time.Hour {
			t.Errorf("it was given up after %v, want about a day", took)
		}
		o.wantLines("ERROR", `msg="the look at a repository is given up after it failed 100 times in a row, so what changed there may not have been told" installation=7 repository=acme/r100 repository_id=100 since=2026-12-17T09:00:00.000Z err="GitHub GraphQL: something went wrong"`)
	})
}

// The count starts again when the mark moves, so a look that gets on is not given up.
func TestALookThatGetsOnIsNotGivenUp(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		r := o.gh.repo(100)
		r.many(130, at(0), time.Second)
		// Each look fails at the pull request after the one before it failed at.
		next := 1
		o.gh.before = func(op string, _ int64, n int) error {
			switch {
			case op == "repository":
				next++
			case op == "read" && n >= next:
				return errBad
			}
			return nil
		}
		o.until(at(30))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		o.everyMinute(k, at(4*60))
		o.wantLooked(100)
		o.wantLines("ERROR")
	})
}

// A record that nobody has added to for more than 4 days is given up, whatever GitHub
// allows, and is not looked at.
func TestAnOldRecordIsGivenUp(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).put(at(0), open(1))
		o.until(at(10))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		k.ObserveLimit(githubapp.Limit{Installation: 7, Resource: "core", Remaining: 0, Total: 5000, Reset: at(100 * 24 * 60)})
		o.until(at(10 + 4*24*60))
		o.run(k)
		o.waiting(100)
		o.until(at(11 + 4*24*60))
		o.run(k)
		o.wantLooked(100)
		if got := o.gh.made(); len(got) != 0 {
			t.Errorf("calls %q, want none", got)
		}
		o.wantLines("ERROR", `msg="the look at a repository is given up after 4 days, so what changed there may not have been told" installation=7 repository_id=100 since=2026-12-17T09:00:00.000Z`)
	})
}

// A webhook that is added while a look runs is not covered by it.
func TestAnAdditionDuringALook(t *testing.T) {
	for _, tt := range []struct {
		name string
		n    int
		// at is the pull request during whose read the webhook is added, or 0 if that is
		// during the list.
		at    int
		reads int
	}{
		{"with nothing to read", 0, 0, 0},
		{"in the last hundred", 9, 5, 9},
		{"before the last hundred", 350, 105, 200},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inOutage(t, store.NewMemory(), func(o *outage) {
				r := o.gh.repo(100)
				r.many(tt.n, at(0), time.Second)
				o.until(at(30))
				o.missed(7, 100, at(0))
				o.gh.before = func(op string, _ int64, n int) error {
					if (op == "read" || op == "list") && n == tt.at {
						// A check has finished on a pull request that this look has read.
						o.missed(7, 100, at(20))
					}
					return nil
				}
				k := o.copyOf()
				o.run(k)
				if got := len(o.gh.reads()); got != tt.reads {
					t.Errorf("read %d, want %d", got, tt.reads)
				}
				if l := o.waiting(100); !l.NewestMissed.Equal(at(20)) || l.Mark.After(at(-40)) || l.Fails != 0 {
					t.Errorf("the record is %+v, want it to wait from the new webhook's hour on, with no failure", l)
				}
				if got := o.logged.lines("INFO"); len(got) != 1 || !strings.Contains(got[0], `"a repository missed more webhooks while PullCue looked at it, so it is looked at again"`) {
					t.Errorf("INFO lines %q", got)
				}

				o.gh.before = nil
				o.run(k)
				if got := len(o.gh.reads()); got != tt.n {
					t.Errorf("the next look read %d, want all %d again", got, tt.n)
				}
				o.wantLooked(100)
			})
		})
	}
}

// A check's webhook is added after the mark has passed its pull request, whose update
// time a check does not move. The look that goes on tells of the check.
func TestALookGoesBackForACheck(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		r := o.gh.repo(100)
		o.subscribe(100)
		r.put(at(0), open(1))
		r.put(at(10), open(2))
		o.gh.failOn(2)
		o.until(at(30))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		o.run(k)
		if l := o.waiting(100); !l.Mark.Equal(at(0)) {
			t.Fatalf("the mark is %v, want it past the first", l.Mark)
		}
		r.updated[1] = at(-1) // It is before the mark, and stays there.
		r.prs[1] = failing(r.prs[1])
		o.gh.before = nil
		o.until(at(32))
		o.missed(7, 100, at(29))
		o.gh.made()
		o.run(k)
		o.wantReads("the next look", 1, 2)
		if got := o.entries(); !slices.Contains(got, "U42 checks_failed #1 10:00") {
			t.Errorf("queued %q, want the failed check", got)
		}
	})
}

// failures are the answers that say something about an installation, by the call that
// gives them.
func TestWhatEndsALook(t *testing.T) {
	uninstalled := fmt.Errorf("GitHub gives no token: %w", githubapp.ErrInstallationGone)
	frozen := fmt.Errorf("reading: %w", &githubapp.Error{Method: "POST", Path: "/x", Status: 403, Message: "This installation has been suspended"})
	queried := &githubapp.GraphQLError{Errors: []githubapp.GraphQLMessage{{Type: "RATE_LIMITED", Message: "API rate limit exceeded"}}, LimitedUntil: at(50)}
	const (
		attrs   = " installation=7 repository_id=100"
		notSeen = `msg="a repository that missed webhooks is not looked at" installation=7 `
		reason  = `repository_id=100 reason="it has been deleted, or the GitHub App does not cover it any more, or PullCue does not serve the account that owns it"`
		gone    = notSeen + reason
		taken   = notSeen + `repository=acme/r100 ` + reason
	)
	for _, tt := range []struct {
		name  string
		setup func(*outage, *fakeRepo)
		// op is the call that err answers.
		op  string
		err error
		// looked is whether the record is then marked as looked at. Otherwise retry is
		// when another copy may look, or zero for at once, and fails the failures.
		looked bool
		retry  time.Time
		fails  int
		line   string
	}{
		{name: "the repository is gone", setup: func(o *outage, _ *fakeRepo) { delete(o.gh.repos, 100) }, looked: true,
			line: gone},
		{name: "the repository goes after the installation has read it", setup: func(o *outage, _ *fakeRepo) {
			o.gh.before = func(op string, _ int64, _ int) error {
				if op == "installation" {
					delete(o.gh.repos, 100)
				}
				return nil
			}
		}, looked: true, line: taken},
		// The installation can still read it, if it is public.
		{name: "taken out of the installation", setup: func(o *outage, _ *fakeRepo) { o.gh.covers[100] = 0 }, looked: true, line: taken},
		{name: "in another installation", setup: func(o *outage, _ *fakeRepo) { o.gh.covers[100] = 8 }, looked: true, line: taken},
		{name: "uninstalled", op: "repository", err: uninstalled, looked: true,
			line: notSeen + `repository_id=100 reason="the GitHub App is not installed there any more"`},
		{name: "uninstalled during the look", op: "read", err: uninstalled, looked: true,
			line: notSeen + `repository=acme/r100 repository_id=100 reason="the GitHub App is not installed there any more"`},

		// The app may be told that there is no installation.
		{name: "suspended", setup: func(o *outage, _ *fakeRepo) { o.gh.covers[100] = 0 }, op: "repository", err: frozen, retry: at(45), line: "because the GitHub App is suspended there"},
		{name: "suspended during the look", op: "read", err: frozen, retry: at(45), line: "because the GitHub App is suspended there"},
		{name: "a rate limit on the installation of the repository", op: "installation", err: refusedLimit(at(50)), line: "because GitHub's rate limit is reached\" installation=7 repository=acme/r100 repository_id=100"},
		{name: "a rate limit on the repository", op: "repository", err: refusedLimit(at(50)), line: "because GitHub's rate limit is reached\"" + attrs},
		{name: "a rate limit on the list", op: "list", err: queried, line: "because GitHub's rate limit is reached"},
		{name: "a rate limit on a pull request", op: "read", err: queried, line: "until=2026-12-17T10:50:00.000Z"},

		{name: "a 403 that names no limit", op: "list", err: &githubapp.Error{Status: 403, Message: "Resource not accessible by integration"},
			retry: at(31), fails: 1, line: "failed; trying again later"},
		{name: "which installation covers it is not known", op: "installation", err: errBad, retry: at(31), fails: 1, line: "failed; trying again later"},
		// The next look finds the repository by its ID again.
		{name: "renamed before the list", op: "list", setup: func(o *outage, r *fakeRepo) {
			o.gh.before = func(op string, _ int64, _ int) error {
				if op == "list" {
					r.name = "acme/new"
				}
				return nil
			}
		}, retry: at(31), fails: 1, line: "GitHub has no repository acme/r100, which it has just named"},
		{name: "another repository has the name", setup: func(o *outage, r *fakeRepo) {
			o.gh.before = func(op string, _ int64, _ int) error {
				if op == "list" {
					r.name = "acme/new"
					o.gh.repos[200].name = "acme/r100"
				}
				return nil
			}
		}, retry: at(31), fails: 1, line: "another repository, 200, has come to be acme/r100"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inOutage(t, store.NewMemory(), func(o *outage) {
				r := o.gh.repo(100)
				r.many(9, at(0), time.Second)
				o.gh.repo(200)
				if tt.setup != nil {
					tt.setup(o, r)
				}
				if tt.err != nil {
					o.gh.before = func(op string, _ int64, _ int) error {
						if op == tt.op {
							return tt.err
						}
						return nil
					}
				}
				o.until(at(30))
				o.missed(7, 100, at(0))
				k := o.copyOf()
				o.run(k)
				if tt.op == "read" {
					// Those that were in hand at once, and no more.
					if got := len(o.gh.reads()); got > atOnce {
						t.Errorf("%d pull requests were read after the refusal, want no more", got)
					}
				}
				if tt.looked {
					o.wantLooked(100)
				} else if l := o.waiting(100); !l.RetryAt.Equal(tt.retry) || l.Fails != tt.fails || l.PRFails != 0 || !l.Mark.Equal(at(-60)) {
					t.Errorf("the record is %+v, want another try at %v and %d failures, none of a pull request, and the mark as it was", l, tt.retry, tt.fails)
				}
				lines := append(o.logged.lines("INFO"), o.logged.lines("WARN")...)
				if len(lines) != 1 || !strings.Contains(lines[0], tt.line) {
					t.Errorf("logged %q, want one line with %q", lines, tt.line)
				}
				o.wantLines("ERROR")

				// All is well later on.
				o.gh.before, o.gh.covers[100] = nil, 7
				o.gh.made()
				o.until(at(51))
				o.run(k)
				o.wantLooked(100)
				if got := len(o.gh.reads()); !tt.looked && got != 9 {
					t.Errorf("read %d afterwards, want all 9", got)
				}
			})
		})
	}
}

// Everything else about an installation waits with the look that met the limit, and
// another installation does not.
func TestARateLimitStopsTheInstallation(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		for _, id := range []int64{100, 101, 102} {
			o.gh.repo(id).many(3, at(0), time.Second)
		}
		o.until(at(30))
		o.missed(7, 100, at(0))
		o.missed(7, 101, at(0))
		o.missed(8, 102, at(0))
		limited := true
		o.gh.before = func(op string, installation int64, _ int) error {
			if limited && op == "list" && installation == 7 {
				return &githubapp.GraphQLError{Errors: []githubapp.GraphQLMessage{{Type: "RATE_LIMITED"}}, LimitedUntil: at(40)}
			}
			return nil
		}
		k := o.copyOf()
		o.run(k)
		if got, want := o.gh.made(), []string{"repository", "installation", "list", "repository", "installation", "list"}; !slices.Equal(got[:len(want)], want) || len(got) != len(want)+3 {
			t.Errorf("calls %q, want one look to meet the limit and the other installation's to be made", got)
		}
		o.wantLooked(102)
		o.until(at(40).Add(-time.Second))
		o.run(k)
		if got := o.gh.made(); len(got) != 0 {
			t.Errorf("calls %q before the limit's end", got)
		}

		// Refused again at once, it waits longer than GitHub says.
		o.until(at(40))
		o.gh.before = func(op string, _ int64, _ int) error {
			if op == "repository" {
				return refusedLimit(at(41))
			}
			return nil
		}
		o.run(k)
		o.until(at(41))
		o.gh.before = nil
		o.gh.made()
		o.run(k)
		if got := o.gh.made(); len(got) != 0 {
			t.Errorf("calls %q a minute after the second refusal, want it to wait for two", got)
		}
		o.until(at(42))
		o.run(k)
		o.wantLooked(100, 101)
	})
}

// A pull request fails beside one that meets a rate limit. The failure counts, and the
// log says until when the installation waits, and why.
func TestAFailureBesideARateLimit(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(3, at(0), time.Second)
		o.gh.before = func(op string, _ int64, n int) error {
			switch {
			case op == "read" && n == 2:
				return errBad
			case op == "read" && n == 3:
				// After the other has failed, or it might not be asked for.
				synctest.Wait()
				return refusedLimit(at(80))
			}
			return nil
		}
		o.until(at(30))
		o.missed(7, 100, at(0))
		o.run(o.copyOf())
		if l := o.waiting(100); l.FailedPR != 2 || l.PRFails != 1 || !l.RetryAt.Equal(at(31)) {
			t.Errorf("the record is %+v, want the failure, and a minute for the copies that GitHub does not refuse", l)
		}
		const at100 = ` installation=7 repository=acme/r100 repository_id=100 since=2026-12-17T09:00:00.000Z pull_requests=1 `
		o.wantLines("WARN",
			`msg="the looks at an account's repositories wait, because GitHub's rate limit is reached"`+at100+`until=2026-12-17T11:20:00.000Z err="reading: GitHub GET /x: 403 Forbidden: API rate limit exceeded"`,
			`msg="the look at a repository that missed webhooks failed; trying again later"`+at100+`pr=2 next_in=50m0s err="GitHub GraphQL: something went wrong"`)
	})
}

// A suspended installation is tried every 15 minutes, and logged when that begins.
func TestASuspensionIsLoggedOnce(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(9, at(0), time.Second)
		tries, on := 0, "read"
		o.gh.before = func(op string, _ int64, _ int) error {
			if op == "repository" {
				tries++
			}
			if op == on {
				return &githubapp.Error{Method: "POST", Path: "/x", Status: 403, Message: "This installation has been suspended"}
			}
			return nil
		}
		o.until(at(30))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		// It is met by four reads at once, and then by the first call of each look.
		o.run(k)
		on = "repository"
		o.everyMinute(k, at(30+24*60))
		if tries != 4*24 {
			t.Errorf("tried %d times in a day, want every 15 minutes", tries)
		}
		const line = `msg="the looks at an account's repositories wait, because the GitHub App is suspended there; trying again every 15 minutes" installation=7 repository=acme/r100 repository_id=100 since=2026-12-17T09:00:00.000Z pull_requests=0 err="GitHub POST /x: 403 Forbidden: This installation has been suspended"`
		o.wantLines("WARN", line)

		// The installation comes back, and is suspended again later on.
		on = ""
		o.until(at(50 + 24*60))
		o.run(k)
		o.wantLooked(100)
		o.logged.Reset()
		o.missed(7, 100, at(40+24*60))
		on = "repository"
		o.run(k)
		if got := o.logged.lines("WARN"); len(got) != 1 {
			t.Errorf("WARN lines %q, want one for the new suspension", got)
		}
	})
}

// A stretch of calls with no refusal makes the next refusal the first again. One that a
// few calls come before does not.
func TestWhenARefusalIsTheFirstAgain(t *testing.T) {
	for _, tt := range []struct {
		name string
		prs  int
		// second is the pull request whose read is refused at the second look, or 0 if
		// the look is done.
		second int
		wait   time.Duration
	}{
		{"refused again in the same hundred", 150, 50, 2 * time.Minute},
		{"refused again in the next hundred", 150, 110, time.Minute},
		{"after a look with nothing to read", 0, 0, time.Minute},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inOutage(t, store.NewMemory(), func(o *outage) {
				o.gh.repo(100).many(tt.prs, at(0), time.Second)
				o.until(at(30))
				o.missed(7, 100, at(0))
				refuse := func(op string, pr int) {
					o.gh.before = func(this string, _ int64, n int) error {
						if this == op && n == pr {
							return refusedLimit(o.now())
						}
						return nil
					}
				}
				k := o.copyOf()
				refuse("list", 0)
				o.run(k)
				o.until(at(31))
				refuse("read", tt.second)
				o.run(k)
				if tt.second == 0 {
					o.wantLooked(100)
					o.missed(7, 100, at(20))
					refuse("list", 0)
					o.run(k)
				}
				checkWaits(t, k.allowances, 7, o.now(), refused, at(31).Add(tt.wait))
			})
		})
	}
}

// A read that was begun beside the refused one can take longer than the wait. That one
// has gone through does not make the next refusal the first.
func TestARefusalBesideASlowRead(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(2, at(0), time.Second)
		slow := true
		o.gh.before = func(op string, _ int64, n int) error {
			switch {
			case op == "read" && n == 1 && slow:
				time.Sleep(90 * time.Second)
			case op == "read" && n == 2:
				return refusedLimit(o.now())
			}
			return nil
		}
		o.until(at(30))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		o.run(k)
		slow = false
		o.until(at(33))
		o.run(k)
		checkWaits(t, k.allowances, 7, o.now(), refused, at(35))
	})
}

// GitHub's list lacks what was updated after the first page was asked for, however long
// the rest takes.
func TestTheMarkOfASlowList(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(150, at(27), time.Second)
		o.gh.before = func(op string, _ int64, n int) error {
			if op == "list" {
				time.Sleep(10 * time.Minute)
			}
			if n == 120 {
				return errBad
			}
			return nil
		}
		o.until(at(30))
		o.missed(7, 100, at(0))
		o.run(o.copyOf())
		if l := o.waiting(100); !l.Mark.Equal(at(25)) {
			t.Errorf("the mark is %v, want 5 minutes before the list was asked for, %v", l.Mark, at(25))
		}
	})
}

// A stop during what would be the last try of a pull request does not leave it out.
func TestAStopIsNotAPullRequestsFailure(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(2, at(0), time.Second)
		o.gh.failOn(1)
		o.until(at(30))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		o.everyMinute(k, at(40))
		before := o.waiting(100)
		if before.PRFails != 4 {
			t.Fatalf("the record is %+v, want 4 failures", before)
		}
		o.until(at(50))
		running, stop := context.WithCancel(ctx)
		o.gh.before = func(op string, _ int64, n int) error {
			if op != "read" {
				return nil
			}
			if n == 1 {
				// The other one is done by then.
				time.Sleep(time.Second)
				stop()
				return errBad
			}
			return nil
		}
		if err := k.Run(running); err != nil {
			t.Fatal(err)
		}
		if l := o.waiting(100); l.PRFails != 4 || l.Fails != 4 || len(l.LeftOut) != 0 {
			t.Errorf("the record is %+v, want the 4 failures from before", l)
		}
	})
}

// A look stops while a fifth of either allowance is left, and goes on when it starts
// again.
func TestALookLeavesTheReserve(t *testing.T) {
	for _, resource := range []string{"core", "graphql"} {
		t.Run(resource, func(t *testing.T) {
			inOutage(t, store.NewMemory(), func(o *outage) {
				r := o.gh.repo(100)
				r.many(300, at(0), time.Second)
				o.gh.repo(101).many(3, at(0), time.Second)
				left := map[string]int{"core": 3000, "graphql": 3000}
				left[resource] = 1140
				k := o.copyOf()
				var mu sync.Mutex
				o.gh.before = func(op string, _ int64, _ int) error {
					mu.Lock()
					defer mu.Unlock()
					for _, which := range []string{"core", "graphql"} {
						if op == "read" {
							left[which]--
						}
						k.ObserveLimit(githubapp.Limit{Installation: 7, Resource: which, Remaining: left[which], Total: 5000, Reset: at(45)})
					}
					return nil
				}
				o.until(at(30))
				o.missed(7, 100, at(0))
				o.missed(7, 101, at(0))
				o.run(k)
				done := o.gh.reads()
				read := len(done)
				// 141 calls bring it under a thousand, and those in hand are let finish.
				if read < 141 || read >= 141+atOnce {
					t.Errorf("read %d, want it to stop at the reserve", read)
				}
				// One of those that were begun at once can be the first to stop.
				last := 1
				for slices.Contains(done, last+1) {
					last++
				}
				if l := o.waiting(100); !l.Mark.Equal(r.updated[last]) || l.Fails != 0 || !l.RetryAt.IsZero() {
					t.Errorf("the record is %+v, want the mark at the last one before those not read, %v, and no failure", l, r.updated[last])
				}
				if got := o.waiting(101); !got.Mark.Equal(at(-60)) {
					t.Errorf("the other repository was looked at: %+v", got)
				}
				o.wantLines("INFO", fmt.Sprintf(`msg="the looks at an account's repositories wait, because less than a fifth of its hourly calls to GitHub is left, which is kept for webhooks" installation=7 repository=acme/r100 repository_id=100 since=2026-12-17T09:00:00.000Z pull_requests=%d until=2026-12-17T10:45:00.000Z`, read))
				o.until(at(44))
				o.run(k)
				o.wantReads("before the allowance starts again")

				o.until(at(45))
				o.gh.before = nil
				o.run(k)
				o.wantLooked(100, 101)
				if got := len(o.gh.reads()); got != 300-last+1+3 {
					t.Errorf("read %d afterwards, want the rest, the one at the mark again and the other repository's", got)
				}
			})
		})
	}
}

// A repository whose look uses up the allowance each time, or always fails, does not
// keep the others waiting.
func TestTheOthersGetTheirTurn(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		for _, id := range []int64{100, 101, 102} {
			o.gh.repo(id).many(1, at(0), 0)
		}
		o.until(at(29))
		o.missed(7, 100, at(0)) // It has waited the longest.
		o.until(at(30))
		o.missed(7, 101, at(0))
		o.missed(7, 102, at(0))
		k := o.copyOf()
		// The look at 100 meets a rate limit each time.
		var turns []int
		k.github = named{o.gh, func(repo int64) error {
			turns = append(turns, int(repo))
			if repo == 100 {
				return refusedLimit(o.now().Add(time.Minute))
			}
			return nil
		}}
		o.run(k)
		o.until(at(31))
		o.run(k)
		if want := []int{100, 101, 102, 100}; !slices.Equal(turns, want) {
			t.Errorf("the turns were %v, want %v", turns, want)
		}
		o.wantLooked(101, 102)
	})
}

// named asks about each repository that is looked for.
type named struct {
	*fakeGitHub
	ask func(repo int64) error
}

func (n named) RepositoryByID(ctx context.Context, installation, id int64) (githubapp.Repository, bool, error) {
	if err := n.ask(id); err != nil {
		return githubapp.Repository{}, false, err
	}
	return n.fakeGitHub.RepositoryByID(ctx, installation, id)
}

func TestReadsAtOnceAndTheirLimit(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(12, at(0), time.Second)
		o.gh.takes = 10 * time.Second
		o.until(at(30))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		o.run(k)
		if o.gh.most != 4 {
			t.Errorf("%d pull requests were read at once, want 4", o.gh.most)
		}
		if took := o.now().Sub(at(30)); took != 30*time.Second {
			t.Errorf("12 reads of 10 seconds took %v, want 30 seconds", took)
		}
		o.wantLooked(100)

		// One that takes longer than a webhook may is cut off, and has failed.
		o.gh.slow = map[int]time.Duration{1: time.Hour}
		o.until(at(40))
		o.gh.repo(101).many(2, at(35), time.Second)
		o.missed(7, 101, at(35))
		o.run(k)
		if took := o.now().Sub(at(40)); took != 2*time.Minute {
			t.Errorf("a pass took %v, want it cut off after 2 minutes", took)
		}
		if l := o.waiting(101); l.FailedPR != 1 || l.PRFails != 1 {
			t.Errorf("the record is %+v, want the pull request's failure", l)
		}
	})
}

// A pass that panics fails like any other, so that PullCue does not stop at it after
// each start.
func TestAPassThatPanics(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(3, at(0), time.Second)
		o.gh.before = func(op string, _ int64, n int) error {
			if op == "read" && n == 2 {
				panic("no such thing")
			}
			return nil
		}
		o.until(at(30))
		o.missed(7, 100, at(0))
		o.run(o.copyOf())
		if l := o.waiting(100); l.FailedPR != 2 || !l.Mark.Equal(at(0)) {
			t.Errorf("the record is %+v, want the failure and the mark before it", l)
		}
		if got := o.logged.lines("ERROR"); len(got) != 1 || !strings.Contains(got[0], `msg="a look at a pull request panicked"`) || !strings.Contains(got[0], "pr=2") {
			t.Errorf("ERROR lines %q", got)
		}
	})
}

func TestADamagedRecordIsLoggedOnce(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(1, at(0), 0)
		if _, err := o.mem.Put(ctx, store.Record{Key: "looks/7/1", Value: []byte(`[]`)}); err != nil {
			t.Fatal(err)
		}
		o.until(at(30))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		o.run(k)
		o.run(k)
		o.wantReads("the other repository", 1)
		if got := o.logged.lines("ERROR"); len(got) != 1 || !strings.Contains(got[0], "looks/7/1") {
			t.Errorf("ERROR lines %q, want one, with the record's key", got)
		}
	})
}

// stopping is a store that calls a function before each write.
type stopping struct {
	store.Store
	before func(key string) error
}

func (s *stopping) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if s.before != nil {
		if err := s.before(r.Key); err != nil {
			return "", err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return s.Store.Put(ctx, r)
}

// listed is a store that counts the lists of the looks' records, and fails them while
// broken is set. after is called once a list has been read, if it is set.
type listed struct {
	store.Store
	n      int
	broken error
	after  func()
}

func (s *listed) List(ctx context.Context, prefix string) ([]store.Record, error) {
	if prefix != "looks/" {
		return s.Store.List(ctx, prefix)
	}
	s.n++
	if s.broken != nil {
		return nil, s.broken
	}
	recs, err := s.Store.List(ctx, prefix)
	if s.after != nil {
		s.after()
	}
	return recs, err
}

// lists gives how often a copy that runs each minute until a time lists the records.
func (s *listed) lists(o *outage, k *Looker, end time.Time) int {
	o.Helper()
	before := s.n
	o.everyMinute(k, end)
	return s.n - before
}

// While no repository waits, the records are listed every 15 minutes and at a wake.
func TestAnIdleLookerListsSeldom(t *testing.T) {
	s := &listed{Store: store.NewMemory()}
	inOutage(t, s, func(o *outage) {
		o.gh.repo(100).many(1, at(0), 0)
		o.until(at(30))
		o.missed(7, 100, at(0))
		k := o.copyOf()
		o.run(k)
		o.wantLooked(100)
		// A record that was looked at stays, and does not count as one that waits. The
		// lists are at minutes 31, 46, 61 and 76.
		o.until(at(31))
		if got := s.lists(o, k, at(91)); got != 4 {
			t.Errorf("an idle copy listed the records %d times in an hour, want 4", got)
		}

		// The list at minute 91 is the last before the wake.
		o.run(k)
		before := s.n
		o.until(at(95))
		o.run(k)
		if got := s.n - before; got != 0 {
			t.Errorf("%d lists 4 minutes after the last, want none", got)
		}
		o.missed(7, 100, at(92))
		k.Wake()
		o.run(k)
		o.wantLooked(100)
		if got := s.lists(o, k, at(110)); got != 1 {
			t.Errorf("%d lists in the 15 minutes after the look, want the one that finds nothing", got)
		}
	})
}

// A pass adds a record and wakes the copy just after a list was read, which does not
// have the record. The next run lists again.
func TestAWakeDuringAList(t *testing.T) {
	s := &listed{Store: store.NewMemory()}
	inOutage(t, s, func(o *outage) {
		o.gh.repo(100).many(1, at(0), 0)
		o.until(at(30))
		k := o.copyOf()
		s.after = func() {
			s.after = nil
			o.missed(7, 100, at(0))
			k.Wake()
		}
		o.run(k)
		o.waiting(100)
		o.run(k)
		o.wantLooked(100)
	})
}

// A copy that starts lists the records at once, and one that runs finds a record that
// another copy added within 15 minutes.
func TestARecordOfAnotherCopy(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(1, at(0), 0)
		o.until(at(30))
		k := o.copyOf()
		o.run(k)
		o.missed(7, 100, at(0))
		o.until(at(31))
		o.everyMinute(k, at(45))
		o.waiting(100)
		o.run(k)
		o.wantLooked(100)

		o.missed(7, 100, at(40))
		o.run(o.copyOf())
		o.wantLooked(100)
	})
}

// A repository that waits is listed each minute until it has been looked at, whatever
// it waits for.
func TestAWaitingRepositoryIsListedEachMinute(t *testing.T) {
	for name, tt := range map[string]struct {
		missed time.Time
		before func(o *outage) error
	}{
		"for the minute after its webhook": {at(39), nil},
		"for a limit": {at(0), func(o *outage) error {
			if o.now().Before(at(40)) {
				return refusedLimit(at(40))
			}
			return nil
		}},
		"for its time to try again": {at(0), func(o *outage) error {
			if o.now().Before(at(35)) {
				return errBad
			}
			return nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := &listed{Store: store.NewMemory()}
			inOutage(t, s, func(o *outage) {
				o.gh.repo(100).many(1, at(0), 0)
				if tt.before != nil {
					o.gh.before = func(string, int64, int) error { return tt.before(o) }
				}
				o.until(at(30))
				o.missed(7, 100, tt.missed)
				k := o.copyOf()
				for minute := 30; ; minute++ {
					if _, found := o.waits(100); !found {
						if minute < 37 {
							t.Errorf("the look ended at minute %d already", minute)
						}
						break
					}
					if minute == 60 {
						t.Fatal("the repository still waits")
					}
					before := s.n
					o.run(k)
					if got := s.n - before; got != 1 {
						t.Errorf("%d lists at minute %d, want 1", got, minute)
					}
					time.Sleep(time.Minute)
				}
				if got := s.lists(o, k, o.now().Add(15*time.Minute)); got != 1 {
					t.Errorf("%d lists in the 15 minutes afterwards, want 1", got)
				}
			})
		})
	}
}

// A list that fails says nothing of what waits, so the next run lists again.
func TestAFailedListIsNotIdle(t *testing.T) {
	s := &listed{Store: store.NewMemory()}
	inOutage(t, s, func(o *outage) {
		o.gh.repo(100).many(1, at(0), 0)
		o.until(at(30))
		k := o.copyOf()
		o.run(k)
		o.missed(7, 100, at(0))
		k.Wake()
		s.broken = errors.New("the store is down")
		for range 2 {
			before := s.n
			if err := k.Run(ctx); !errors.Is(err, s.broken) || s.n != before+1 {
				t.Errorf("Run: %v after %d lists, want one list and its error", err, s.n-before)
			}
			time.Sleep(time.Minute)
		}
		s.broken = nil
		o.run(k)
		o.wantLooked(100)
	})
}

// PullCue stops at each call to GitHub and at each write in turn. The record waits
// with its claim given up and with a mark that nothing unread is before. The next
// start does the rest, and nothing is queued twice.
func TestAStopAtEachPoint(t *testing.T) {
	const prs = 104
	want := func() (out []string) {
		for n := range prs - 1 {
			out = append(out, fmt.Sprintf("C1 needs_review #%d 10:00", n+1))
		}
		out = append(out, "U42 workflow_failed #104 10:00")
		slices.Sort(out)
		return out
	}()
	stops := 0
	for point := 1; ; point++ {
		stopped := false
		inOutage(t, &stopping{Store: store.NewMemory()}, func(o *outage) {
			r := o.gh.repo(100)
			r.many(prs, at(0), time.Second)
			// The last one has merged, and a workflow has failed since.
			r.put(at(20), merged(open(prs), at(20)))
			r.runs[mergeSHA] = []githubapp.WorkflowRunEvent{runOn(r, mergeSHA, "main", "failure", at(21))}
			o.subscribe(100)
			o.until(at(30))
			o.missed(7, 100, at(0))
			running, stop := context.WithCancel(ctx)
			defer stop()
			var mu sync.Mutex
			points := 0
			reached := func() {
				mu.Lock()
				defer mu.Unlock()
				if points++; points == point {
					stopped = true
					stop()
				}
			}
			o.gh.before = func(string, int64, int) error { reached(); return nil }
			o.mem.(*stopping).before = func(key string) error {
				if strings.HasPrefix(key, "looks/") {
					reached()
				}
				return nil
			}
			if err := o.copyOf().Run(running); err != nil {
				t.Fatalf("stopped at point %d, Run: %v", point, err)
			}
			if !stopped {
				return
			}
			stops++
			o.gh.before, o.mem.(*stopping).before = nil, nil
			if l, found := o.waits(100); found {
				o.waiting(100)
				if l.Fails != 0 || l.PRFails != 0 {
					t.Errorf("stopped at point %d, which counts as a failure: %+v", point, l)
				}
				for n, updated := range r.updated {
					_, seen, err := o.db.PR(ctx, records.PRRef{Installation: 7, Repository: 100, Number: n})
					if err != nil {
						t.Fatal(err)
					}
					if !seen && updated.Before(l.Mark) {
						t.Errorf("stopped at point %d, the mark %v is past #%d, which was not read", point, l.Mark, n)
					}
				}
				lines := o.logged.lines("INFO")
				if len(lines) != 1 || !strings.Contains(lines[0], "because PullCue is shutting down") {
					t.Errorf("stopped at point %d, logged %q", point, lines)
				}
			}
			if bad := append(o.logged.lines("WARN"), o.logged.lines("ERROR")...); len(bad) > 0 {
				t.Errorf("stopped at point %d, logged %q", point, bad)
			}
			o.run(o.copyOf())
			o.wantLooked(100)
			// A failed run that is handled again is queued again, and the queue's worker
			// tells it once.
			if got := slices.Compact(o.entries()); !slices.Equal(got, want) {
				t.Errorf("stopped at point %d, %d entries are queued, want %d", point, len(got), len(want))
			}
		})
		if !stopped {
			break
		}
	}
	// The claim, two marks and the ending are written. The repository, who owns it, the
	// two pages of the list, the second list and the runs are read, and each pull
	// request.
	if stops != 4+6+prs {
		t.Errorf("there were %d points to stop at, want %d", stops, 4+6+prs)
	}
}

// stuck is a data store that gives no answer once stop has been called: each call goes
// on until its context is done.
type stuck struct {
	store.Store
	stopped chan struct{}
}

func (s stuck) answers(ctx context.Context) error {
	select {
	case <-s.stopped:
		<-ctx.Done()
		return ctx.Err()
	default:
		return nil
	}
}

func (s stuck) Get(ctx context.Context, key string) (store.Record, error) {
	if err := s.answers(ctx); err != nil {
		return store.Record{}, err
	}
	return s.Store.Get(ctx, key)
}

func (s stuck) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if err := s.answers(ctx); err != nil {
		return "", err
	}
	return s.Store.Put(ctx, r)
}

// Requests have 30 seconds when PullCue stops. A look ends within them even if the data store gives
// no answer any more, wherever the stop comes.
func TestAStopWhileTheStoreIsStuck(t *testing.T) {
	const prs = 6
	for point := 1; ; point++ {
		stopped := false
		s := stuck{Store: store.NewMemory(), stopped: make(chan struct{})}
		inOutage(t, &stopping{Store: s}, func(o *outage) {
			o.gh.repo(100).many(prs, at(0), time.Second)
			o.until(at(30))
			o.missed(7, 100, at(0))
			running, stop := context.WithCancel(ctx)
			defer stop()
			var mu sync.Mutex
			points := 0
			var at time.Time
			reached := func() {
				mu.Lock()
				defer mu.Unlock()
				if points++; points == point {
					stopped, at = true, time.Now()
					close(s.stopped)
					stop()
				}
			}
			o.gh.before = func(string, int64, int) error { reached(); return nil }
			o.mem.(*stopping).before = func(key string) error {
				if strings.HasPrefix(key, "looks/") {
					reached()
				}
				return nil
			}
			_ = o.copyOf().Run(running)
			if took := time.Since(at); stopped && took >= 30*time.Second {
				t.Errorf("stopped at point %d, the look went on for %v", point, took)
			}
		})
		if !stopped {
			if want := 3 + 3 + prs; point != want+1 {
				t.Errorf("there were %d points to stop at, want %d", point-1, want)
			}
			return
		}
	}
}

// Two copies share the repositories. Each run is on both at once.
func TestTwoCopies(t *testing.T) {
	for name, open := range map[string]func(t *testing.T) store.Store{
		"memory": func(*testing.T) store.Store { return store.NewMemory() },
		"file": func(t *testing.T) store.Store {
			s, err := store.Open(ctx, "file:"+filepath.Join(t.TempDir(), "pullcue.db"), store.Options{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			return s
		},
	} {
		t.Run(name, func(t *testing.T) {
			inOutage(t, open(t), func(o *outage) {
				o.gh.takes = 2 * time.Second
				var repos []int64
				for id := int64(100); id < 110; id++ {
					o.gh.repo(id).many(8, at(0), time.Second)
					repos = append(repos, id)
				}
				o.until(at(30))
				for _, id := range repos {
					o.missed(7, id, at(0))
				}
				a, b := o.copyOf(), o.copyOf()
				var running sync.WaitGroup
				running.Go(func() { o.run(a) })
				running.Go(func() { o.run(b) })
				running.Wait()
				o.wantLooked(repos...)
				if got := len(o.gh.reads()); got != 80 {
					t.Errorf("%d pull requests were read, want each of 80 once", got)
				}
				if len(a.looked) == 0 || len(b.looked) == 0 || len(a.looked)+len(b.looked) != 10 {
					t.Errorf("the copies looked at %d and %d repositories, want 10 between them", len(a.looked), len(b.looked))
				}
				if got := len(o.logged.lines("INFO")); got != 10 {
					t.Errorf("%d INFO lines, want one for each repository", got)
				}
			})
		})
	}
}

// A long look keeps its claim, however often another copy asks for it.
func TestALongLookKeepsItsClaim(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		o.gh.repo(100).many(40, at(0), time.Second)
		o.gh.takes = 100 * time.Second
		o.until(at(30))
		o.missed(7, 100, at(0))
		a, b := o.copyOf(), o.copyOf()
		var running sync.WaitGroup
		running.Go(func() { o.run(a) })
		time.Sleep(time.Second)
		o.everyMinute(b, at(46))
		if len(b.looked) != 0 {
			t.Error("another copy took a look that is going on")
		}
		running.Wait()
		if got := len(o.gh.reads()); got != 40 {
			t.Errorf("%d pull requests were read, want each of 40 once", got)
		}
		o.wantLooked(100)
	})
}

// A look that has lost its claim stops, and writes nothing more.
func TestALookThatLosesItsClaim(t *testing.T) {
	for name, tt := range map[string]struct {
		lose func(*outage, *Looker)
		// left is whether the record is still there.
		left bool
	}{
		"another copy has it": {func(o *outage, other *Looker) {
			l, _ := o.waits(100)
			if _, claimed, err := o.db.ClaimLook(ctx, l, other.id, o.now().Add(3*time.Minute)); err != nil || !claimed {
				o.Errorf("claimed %v, %v", claimed, err)
			}
		}, true},
		"the record is removed": {func(o *outage, _ *Looker) {
			if err := o.db.DeleteRepository(ctx, 7, 100); err != nil {
				o.Error(err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			inOutage(t, store.NewMemory(), func(o *outage) {
				o.gh.repo(100).many(300, at(0), time.Second)
				o.gh.takes = 30 * time.Second
				o.until(at(30))
				o.missed(7, 100, at(0))
				a, b := o.copyOf(), o.copyOf()
				var running sync.WaitGroup
				running.Go(func() { o.run(a) })
				time.Sleep(75 * time.Second)
				tt.lose(o, b)
				before, found := o.waits(100)
				if found != tt.left {
					t.Errorf("the record is there: %v", found)
				}
				running.Wait()
				// The next renewal finds it out, and what is in hand is cut short.
				if now := o.now(); !now.Equal(at(32)) {
					t.Errorf("the look ended at %v, want %v", now, at(32))
				}
				if after, found := o.waits(100); found != tt.left || !after.Mark.Equal(before.Mark) || after.Holder != before.Holder || !after.ClaimedAt.Equal(before.ClaimedAt) {
					t.Errorf("the record became %+v, want it as it was, %+v", after, before)
				}
				o.wantLines("INFO", `msg="the look at a repository ended, because its record was removed or another copy of PullCue has taken the look over" installation=7 repository=acme/r100 repository_id=100`)
				o.wantLines("WARN")
			})
		})
	}
}

// The data store fails at each write of a look's record in turn. The look is made
// again, and nothing is lost.
func TestAStoreThatFails(t *testing.T) {
	// The claim, the first mark, the second mark and the ending.
	for point := range 4 {
		t.Run(fmt.Sprint(point), func(t *testing.T) {
			s := &stopping{Store: store.NewMemory()}
			inOutage(t, s, func(o *outage) {
				o.gh.repo(100).many(104, at(0), time.Second)
				o.until(at(30))
				o.missed(7, 100, at(0))
				broken, n := errors.New("the store is down"), 0
				s.before = func(key string) error {
					if !strings.HasPrefix(key, "looks/") {
						return nil
					}
					if n++; n-1 == point {
						return broken
					}
					return nil
				}
				k := o.copyOf()
				if err := k.Run(ctx); (point == 0) != errors.Is(err, broken) {
					t.Errorf("Run: %v", err)
				}
				s.before = nil
				if l, found := o.waits(100); !found || l.PRFails != 0 {
					t.Errorf("the record is %+v, found %v; want it to wait, and no failure of a pull request", l, found)
				}
				if got := o.logged.lines("WARN"); point > 0 && (len(got) != 1 || !strings.Contains(got[0], "the store is down")) {
					t.Errorf("WARN lines %q, want one", got)
				}
				o.until(at(31))
				o.run(k)
				o.wantLooked(100)
			})
		})
	}
}

// A renewal that fails is tried again, and does not stop the look.
func TestARenewalThatFails(t *testing.T) {
	s := &stopping{Store: store.NewMemory()}
	inOutage(t, s, func(o *outage) {
		o.gh.repo(100).many(4, at(0), time.Second)
		o.gh.takes = 110 * time.Second
		o.until(at(30))
		o.missed(7, 100, at(0))
		n := 0
		s.before = func(key string) error {
			if strings.HasPrefix(key, "looks/") {
				if n++; n == 2 {
					return errors.New("the store is down")
				}
			}
			return nil
		}
		o.run(o.copyOf())
		o.wantLooked(100)
		o.wantLines("WARN", `msg="could not record that a look at a repository is still going on; trying again" installation=7 repository_id=100 next_in=1m0s err="the store is down"`)
	})
}

func TestRunSaysThatTheStoreFails(t *testing.T) {
	inOutage(t, unlisted{store.NewMemory()}, func(o *outage) {
		if err := o.copyOf().Run(ctx); !errors.Is(err, errUnlisted) {
			t.Errorf("Run: %v, want the store's error", err)
		}
	})
}

type unlisted struct{ store.Store }

var errUnlisted = errors.New("no list")

func (unlisted) List(context.Context, string) ([]store.Record, error) { return nil, errUnlisted }
