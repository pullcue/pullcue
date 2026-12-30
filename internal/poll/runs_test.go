// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package poll

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/githubapp/githubtest"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// mergedAs is a pull request that merged as a commit.
func mergedAs(number int, at time.Time, sha string) githubapp.PullRequest {
	pr := merged(open(number), at)
	pr.MergeSHA = sha
	return pr
}

// ends adds a workflow run on a commit that has finished. What GitHub says of the pull
// request stays as it is.
func ends(r *githubtest.Repo, sha string, id int64, conclusion string, started time.Time) {
	owner, name, _ := strings.Cut(r.Name, "/")
	r.Runs[sha] = append(r.Runs[sha], githubapp.WorkflowRunEvent{Action: "completed", InstallationID: 7, Repository: githubapp.RepoRef{ID: r.ID, Owner: owner, Name: name},
		RunID: id, Name: "deploy", HeadSHA: sha, HeadBranch: "main", Conclusion: conclusion, StartedAt: started, UpdatedAt: started.Add(time.Minute)})
}

// known has a round record pull requests as open, which are merged a minute later. The
// next round is at at(10).
func (f *fixture) known(p *Poller, r *githubtest.Repo, numbers ...int) {
	f.Helper()
	for _, n := range numbers {
		r.Put(at(4), open(n))
	}
	f.run(p)
	for _, n := range numbers {
		r.Put(at(6), mergedAs(n, at(6), fmt.Sprintf("m%d", n)))
	}
	f.until(at(10))
	f.gh.Made()
	f.made = nil
}

// wantCalls checks what GitHub was asked since the last time, in any order.
func (f *fixture) wantCalls(when string, want ...string) {
	f.Helper()
	got := f.gh.Made()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		f.Errorf("%s: calls %q, want %q", when, got, want)
	}
}

// runs gives the entries about workflow runs that failed, as their pull request and the
// time they happened.
func (f *fixture) runs() []string {
	f.Helper()
	var out []string
	for _, e := range f.entries() {
		if rest, ok := strings.CutPrefix(e, "U42 workflow_failed "); ok {
			out = append(out, rest)
		}
	}
	return out
}

func (f *fixture) wantRuns(when string, want ...string) {
	f.Helper()
	if got := f.runs(); !slices.Equal(got, want) {
		f.Errorf("%s: queued the runs %q, want %q", when, got, want)
	}
}

// A workflow run fails after a merge, and its webhook never comes. The next round tells
// of it. As long as nothing changes, a round makes no call that GitHub counts but the
// search, and does not read the pull request's record.
func TestARunThatFailsAfterAMerge(t *testing.T) {
	inBubble(t, func(f *fixture) {
		counted := &readsOf{Memory: f.mem}
		f.db = records.New(counted)
		r := f.repo(100)
		p := f.begin()
		f.known(p, r, 1)
		ends(r, "m1", 899, "success", at(7))
		f.run(p)
		f.wantPasses("the merge", "r100#1 17 10:05")
		f.wantCalls("the merge", "installations", "search", "read 1", "runs m1")
		f.until(at(15))
		f.run(p)
		f.wantCalls("once the merge is known", "installations", "search", "runs m1 unchanged")
		counted.n = 0
		f.until(at(20))
		f.run(p)
		f.wantCalls("a quiet round", "installations", "search", "runs m1 unchanged")
		if counted.n != 0 {
			t.Errorf("a quiet round read the record %d times", counted.n)
		}
		f.wantFinished("a quiet round", at(20))
		f.wantLines("before the failure", beginsLine, doneLine, doneLine)

		ends(r, "m1", 900, "failure", at(21))
		f.until(at(25))
		f.run(p)
		f.wantRuns("the failure", "#1 17 10:20")
		f.wantPasses("the failure")
		f.wantCalls("the failure", "installations", "search", "runs m1")
		f.wantLines("the failure", doneLine+"7 account=acme since=2026-12-17T10:00:00.000Z found=1 passes=0 runs=1 failed=0")
		f.until(at(30))
		f.run(p)
		f.wantCalls("after the failure", "installations", "search", "runs m1 unchanged")
		f.wantRuns("after the failure", "#1 17 10:20")

		// Every run is handed over again with the next token. GitHub is asked nothing more,
		// and nothing is new.
		f.gh.Token++
		f.until(at(35))
		f.run(p)
		f.wantCalls("with a new token", "installations", "search", "runs m1")
		f.wantLines("with a new token")
	})
}

// The round that finds a merge tells of a run that has failed by then, although the run's
// own webhook came before the merge was on record and led to nothing.
func TestARunThatFailsBeforeTheMergeIsKnown(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		f.known(p, r, 1)
		ends(r, "m1", 900, "failure", at(7))
		if err := p.passes.Handle(ctx, githubapp.Delivery{GUID: "g", Event: r.Runs["m1"][0]}, at(8)); err != nil {
			t.Fatal(err)
		}
		f.wantRuns("the webhook")
		f.run(p)
		f.wantRuns("the round", "#1 17 10:05")
	})
}

// Runs are asked for on the merge commit of each pull request that has merged and that
// PullCue has a record of.
func TestWhichRunsAreAskedFor(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		f.known(p, r, 1, 2, 3)
		r.Put(at(6), closed(open(2), at(6)))
		r.Put(at(6), mergedAs(3, at(6), ""))
		r.Put(at(7), open(4))
		// It merged before PullCue knew of it, and someone comments on it.
		r.Put(at(8), mergedAs(5, at(-100), "m5"))
		f.run(p)
		f.wantCalls("the first round", "installations", "search", "read 1", "read 2", "read 3", "read 4", "runs m1")

		// Someone comments on one that is on record.
		r.Put(at(12), mergedAs(1, at(6), "m1"))
		for _, n := range []int{15, 20} {
			f.until(at(n))
			f.run(p)
			f.wantCalls("a later round", "installations", "search", "runs m1 unchanged")
		}
	})
}

// PullCue is down for two days. A run that failed after a merge on the first of them is
// told, dated before the outage.
func TestARunDuringAnOutageOfTwoDays(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		f.known(p, r, 1)
		f.run(p)
		r.Put(at(day/2), mergedAs(2, at(day/2), "m2"))
		ends(r, "m1", 900, "failure", at(9))
		ends(r, "m2", 901, "failure", at(day/2+1))
		f.until(at(2*day + 10))
		f.run(f.copyOf())
		f.wantRuns("the next start", "#1 17 10:10", "#2 17 10:10")
		f.wantFinished("the next start", at(2*day+10))
	})
}

// failOnRuns has GitHub fail the requests for the runs on a commit.
func (f *fixture) failOnRuns(sha string, err error) {
	f.gh.Before = func(op string, _ int64, _ int) error {
		if strings.HasPrefix(op, "runs "+sha) {
			return err
		}
		return nil
	}
}

// If the runs on a merge commit cannot be read, that is a failure of the pull request.
// The round does not finish, up to the fifth, and each tries it again, also once no answer
// has the pull request. A run is dated as in the first round that failed.
func TestRunsThatCannotBeRead(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		f.known(p, r, 1, 2)
		for _, n := range []int{10, 15} {
			f.until(at(n))
			f.run(p)
		}
		f.wantFinished("before", at(15))
		f.wantLines("before", beginsLine, doneLine, doneLine)

		f.failOnRuns("m1", githubtest.ErrBad)
		ends(r, "m1", 900, "failure", at(16))
		ends(r, "m2", 901, "failure", at(16))
		f.until(at(20))
		f.run(p)
		f.wantFailing("the first round", "#1 1")
		f.wantFinished("the first round", at(15))
		f.wantRuns("the first round", "#2 17 10:15")
		f.told(records.PRRef{Installation: 7, Repository: 100, Number: 2}, records.WorkflowFailedKey(901))
		f.wantLines("the first round", unfinished+`since=2026-12-17T10:00:00.000Z found=2 passes=0 runs=1 failed=1 repository=acme/r100 repository_id=100 pr=1 next_in=5m0s err="listing the workflow runs on the merge commit: `)
		for n := 25; n <= 40; n += 5 {
			f.until(at(n))
			f.run(p)
		}
		f.wantFailing("the fifth round", "#1 5")
		f.wantFinished("the fifth round", at(40))
		f.wantLines("the fifth round", doneLine, unfinished, unfinished, unfinished, fifthLine)

		for _, n := range []int{day + 70, day + 75} {
			f.until(at(n))
			f.run(p)
		}
		if from := f.gh.Lists[len(f.gh.Lists)-1]; !from.After(r.Updated[1]) {
			t.Fatalf("the round asked from %v, want a time when the answer lacks the pull request", from)
		}
		f.gh.Before = nil
		f.until(at(day + 80))
		f.run(p)
		f.wantFailing("once it works")
		f.wantRuns("once it works", "#1 17 10:15")
	})
}

// A repository that GitHub does not show when asked for its runs has none to tell of.
func TestRunsThatCannotBeSeen(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		r.Runs = nil
		p := f.begin()
		f.known(p, r, 1)
		f.wantLines("before", beginsLine, doneLine)
		f.run(p)
		f.wantFinished("the round", at(10))
		f.wantLines("the round", doneLine)
	})
}

// brokenRuns fails or panics at the handling of a run.
type brokenRuns struct {
	Passes
	fails, panics int64
}

func (b brokenRuns) Handle(ctx context.Context, d githubapp.Delivery, happened time.Time) error {
	switch d.Event.(githubapp.WorkflowRunEvent).RunID {
	case b.fails:
		return errors.New("the store is down")
	case b.panics:
		panic("no such thing")
	}
	return b.Passes.Handle(ctx, d, happened)
}

// A run whose pass fails is handled in the next round, although GitHub's answer is the
// same.
func TestARunThatCannotBeHandled(t *testing.T) {
	for name, broken := range map[string]brokenRuns{"it fails": {fails: 901}, "it panics": {panics: 901}} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				r := f.repo(100)
				p := f.begin()
				f.known(p, r, 1)
				f.run(p)
				f.until(at(15))
				f.run(p)
				ends(r, "m1", 901, "failure", at(16))
				sound := p.passes
				broken.Passes = sound
				p.passes = broken
				f.until(at(20))
				f.run(p)
				f.wantFailing("the round", "#1 1")
				f.wantRuns("the round")
				p.passes = sound
				f.gh.Made()
				f.until(at(25))
				f.run(p)
				f.wantCalls("the next round", "installations", "search", "read 1", "runs m1")
				f.wantFailing("the next round")
				f.wantRuns("the next round", "#1 17 10:15")
				f.wantFinished("the next round", at(25))
			})
		})
	}
}

// A rate limit, the reserve, an uninstalled GitHub App and a stop end the round at a
// request for runs as they do at a pass. None is a failure of a pull request, and a later
// round goes on.
func TestARequestForRunsThatEndsTheRound(t *testing.T) {
	const many = 20
	for name, meet := range map[string]func(p *Poller, stop func()) error{
		"a rate limit": func(*Poller, func()) error { return githubtest.RefusedLimit(at(23)) },
		"the reserve": func(p *Poller, _ func()) error {
			p.allowances.Observe(githubapp.Limit{Installation: 7, Resource: "core", Remaining: 999, Total: 5000, Reset: at(23)})
			return nil
		},
		"uninstalled": func(*Poller, func()) error { return githubapp.ErrInstallationGone },
		"a stop":      func(_ *Poller, stop func()) error { stop(); return context.Canceled },
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				r := f.repo(100)
				p := f.begin()
				var numbers []int
				for n := range many {
					numbers = append(numbers, n+1)
				}
				f.known(p, r, numbers...)
				f.run(p)
				f.until(at(15))
				f.run(p)
				for _, n := range numbers {
					ends(r, fmt.Sprintf("m%d", n), int64(900+n), "failure", at(8))
				}
				running, stop := context.WithCancel(ctx)
				defer stop()
				f.gh.Before = func(op string, _ int64, _ int) error {
					if !strings.HasPrefix(op, "runs") {
						return nil
					}
					time.Sleep(time.Second)
					if op == "runs m6" {
						return meet(p, stop)
					}
					return nil
				}
				f.until(at(20))
				f.gh.Made()
				if err := p.Run(running); err != nil {
					t.Fatal(err)
				}
				asked := 0
				for _, c := range f.gh.Made() {
					if strings.HasPrefix(c, "runs") {
						asked++
					}
				}
				if asked > 6+2*atOnce {
					t.Errorf("asked %d times for runs, want none begun after the end", asked)
				}
				f.wantFailing("the end")
				f.wantFinished("the end", at(15))
				f.gh.Before = nil
				f.until(at(25))
				f.run(p)
				f.wantFinished("a later round", at(25))
				if got := f.runs(); len(got) != many {
					t.Errorf("queued %d runs, want each of the %d once", len(got), many)
				}
			})
		})
	}
}

// Once the claim is lost no run is handled.
func TestALostClaimBeforeARun(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		f.known(p, r, 1)
		f.run(p)
		f.until(at(15))
		f.run(p)
		ends(r, "m1", 900, "failure", at(8))
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "runs m1" {
				if _, claimed, err := f.db.ClaimRound(ctx, f.record(7), "other", at(60)); !claimed {
					t.Errorf("not taken over: %v", err)
				}
			}
			return nil
		}
		f.wantLines("before", beginsLine, doneLine, doneLine)
		f.until(at(20))
		f.run(p)
		f.wantRuns("the round")
		f.wantLines("the round", endedLine)
	})
}

const noRunsLine = `"the GitHub App lacks the Actions permission in an account, so nobody is told of a workflow that fails there after a merge; ` +
	`what to do is at https://pullcue.dev/docs/installation/maintenance/#new-permissions-after-an-upgrade" installation=7 account=acme err=`

// Without the permission to read workflow runs the rounds finish all the same. The log
// says so once. A round stops asking once it is refused, because GitHub counts that. The
// first round after the permission is approved tells what there is to tell.
func TestWithoutTheActionsPermission(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		var numbers []int
		for n := range 20 {
			numbers = append(numbers, n+1)
		}
		f.failOnRuns("", githubapp.ErrNoPermission)
		f.known(p, r, numbers...)
		ends(r, "m9", 900, "failure", at(8))
		f.wantLines("before", beginsLine, doneLine)
		for n := 10; n <= 20; n += 5 {
			f.until(at(n))
			f.run(p)
			f.wantFinished("a round", at(n))
			asked := 0
			for _, c := range f.gh.Made() {
				if strings.HasPrefix(c, "runs") {
					asked++
				}
			}
			if asked == 0 || asked > atOnce {
				t.Errorf("asked %d times for runs, want no more than the %d at once", asked, atOnce)
			}
		}
		f.wantFailing("the rounds")
		f.wantLines("the rounds", doneLine, noRunsLine)
		f.gh.Before = nil
		f.until(at(25))
		f.run(p)
		f.wantRuns("once it is approved", "#9 17 10:09")
	})
}

// Requests for runs that are on their way together can all be refused. The log says it once.
func TestSeveralRunsRefusedAtOnce(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		refused := 0
		f.gh.Before = func(op string, _ int64, _ int) error {
			if !strings.HasPrefix(op, "runs") {
				return nil
			}
			f.mu.Lock()
			refused++
			f.mu.Unlock()
			time.Sleep(time.Second)
			return githubapp.ErrNoPermission
		}
		var numbers []int
		for n := range 2 * atOnce {
			numbers = append(numbers, n+1)
		}
		f.known(p, r, numbers...)
		f.wantLines("before", beginsLine, doneLine)
		f.until(at(10))
		f.run(p)
		if refused != atOnce {
			t.Errorf("%d requests were refused, want the first %d", refused, atOnce)
		}
		f.wantLines("the round", doneLine, noRunsLine)
	})
}

// In an installation on selected repositories a quiet round does not list them because of
// a merged pull request. A run is not told once its repository has left, although GitHub
// still gives it and PullCue has not heard.
func TestRunsInSelectedRepositories(t *testing.T) {
	inBubble(t, func(f *fixture) {
		f.gh.Accounts[0].RepositorySelection = selected
		r := f.repo(100)
		p := f.begin()
		f.known(p, r, 1)
		f.run(p)
		f.until(at(15))
		f.run(p)
		f.gh.Made()
		f.until(at(20))
		f.run(p)
		f.wantCalls("a quiet round", "installations", "search", "runs m1 unchanged")
		ends(r, "m1", 899, "success", at(7))
		f.until(at(25))
		f.run(p)
		f.wantCalls("a run that did not fail", "installations", "search", "runs m1")

		f.gh.Covers[100] = 0
		ends(r, "m1", 900, "failure", at(26))
		f.until(at(30))
		f.run(p)
		f.wantRuns("after it left")
		f.wantFinished("after it left", at(30))
		f.gh.Covers[100] = 7
		f.until(at(35))
		f.run(p)
		f.wantRuns("after it came back", "#1 17 10:27")
	})
}

// The memory of a merge stays for as long as GitHub's answers have it, and goes within
// two hours of when they do not, or when its installation is gone.
func TestTheMemoryOfMerges(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		f.known(p, r, 1, 2)
		f.run(p)
		r.Put(at(day-100), mergedAs(2, at(6), "m2"))
		rounds := func(from, to int) {
			for n := from; n <= to; n += 5 {
				f.until(at(n))
				f.run(p)
			}
		}
		rounds(15, day+5)
		if len(p.merges) != 2 {
			t.Fatalf("%d merges in memory, want both", len(p.merges))
		}
		counted := 0
		for _, c := range f.gh.Made() {
			if c == "runs m1" {
				counted++
			}
		}
		if counted != 1 {
			t.Errorf("GitHub counted %d requests for the same runs in a day, want the first alone", counted)
		}
		rounds(day+10, day+130)
		if _, ok := p.merges[records.PRRef{Installation: 7, Repository: 100, Number: 2}]; !ok || len(p.merges) != 1 {
			t.Errorf("the merges in memory are %v, want the one that GitHub's answers still have", p.merges)
		}
		f.gh.Accounts = nil
		rounds(day+135, day+260)
		if len(p.merges) != 0 {
			t.Errorf("the merges in memory are %v once the installation is gone, want none", p.merges)
		}
	})
}

// The memory of another copy is not needed to tell of a run once: a copy that starts asks
// for everything again, and finds the run told.
func TestARunThatWasTold(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		f.known(p, r, 1)
		ends(r, "m1", 900, "failure", at(8))
		f.run(p)
		f.wantRuns("the first round", "#1 17 10:05")
		f.told(records.PRRef{Installation: 7, Repository: 100, Number: 1}, records.WorkflowFailedKey(900))
		writes := &writesOf{Memory: f.mem}
		f.db = records.New(writes)
		f.wantLines("the first round", beginsLine, doneLine, doneLine)
		f.until(at(15))
		f.run(f.copyOf())
		f.wantCalls("another copy", "installations", "search", "read 1", "runs m1", "installations", "search", "runs m1")
		f.wantRuns("another copy")
		f.wantLines("another copy")
		if len(writes.keys) != 0 {
			t.Errorf("another copy wrote %q", writes.keys)
		}
	})
}

// drop empties the queue, as if every message were refused.
func (f *fixture) drop() {
	f.Helper()
	entries, _, err := f.db.Entries(ctx)
	if err != nil {
		f.Fatal(err)
	}
	for _, e := range entries {
		if err := f.db.DeleteEntry(ctx, e); err != nil {
			f.Fatal(err)
		}
	}
}

// told empties the queue, and notes that the author was told of something about a pull
// request.
func (f *fixture) told(pr records.PRRef, key string) {
	f.Helper()
	f.drop()
	record, _, err := f.db.PR(ctx, pr)
	if err != nil {
		f.Fatal(err)
	}
	if _, err := f.db.SaveShown(ctx, records.Shown{PR: pr, Delivery: desk, Destination: "U42", Life: record.Life, Told: []string{key}}); err != nil {
		f.Fatal(err)
	}
}

// writesOf is a store that notes what is written about pull requests and the queue.
type writesOf struct {
	*store.Memory
	keys []string
}

func (s *writesOf) note(key string) {
	if !strings.HasPrefix(key, "polls/") {
		s.keys = append(s.keys, key)
	}
}

func (s *writesOf) Put(ctx context.Context, r store.Record) (store.Version, error) {
	s.note(r.Key)
	return s.Memory.Put(ctx, r)
}

func (s *writesOf) Create(ctx context.Context, r store.Record) (store.Version, error) {
	s.note(r.Key)
	return s.Memory.Create(ctx, r)
}

// refuseRunsAfter has GitHub refuse each request for runs after the first so many of a
// round. It returns the commits whose runs it gives meanwhile.
func (f *fixture) refuseRunsAfter(many int) (given map[string]bool) {
	var mu sync.Mutex
	n := 0
	given = map[string]bool{}
	f.gh.Before = func(op string, _ int64, _ int) error {
		time.Sleep(time.Second)
		mu.Lock()
		defer mu.Unlock()
		if op == "search" {
			n = 0
		}
		rest, ok := strings.CutPrefix(op, "runs ")
		if !ok {
			return nil
		}
		if n++; n > many {
			return githubtest.RefusedLimit(f.now())
		}
		sha, _, _ := strings.Cut(rest, " ")
		given[sha] = true
		return nil
	}
	return given
}

// GitHub refuses most of a round's requests for runs, round after round. Each round makes
// its passes all the same, and the merges whose runs were asked for the longest ago come
// first, so all of them get their turn.
func TestRunsDoNotHoldUpThePasses(t *testing.T) {
	const many = 40
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		var numbers []int
		for n := range many {
			numbers = append(numbers, n+1)
		}
		f.known(p, r, numbers...)
		f.run(p)
		given := f.refuseRunsAfter(10)
		rounds := 0
		for m := 15; m <= 180; m += 5 {
			r.Put(at(m-1), open(100+m))
			f.until(at(m))
			f.gh.Made()
			f.made = nil
			f.run(p)
			if !slices.Contains(f.gh.Made(), "search") {
				continue // The round waits.
			}
			if !slices.ContainsFunc(f.made, func(s string) bool { return strings.HasPrefix(s, fmt.Sprintf("r100#%d ", 100+m)) }) {
				t.Errorf("minute %d: passes %q, want one over the new pull request", m, f.made)
			}
			if rounds++; rounds%5 != 0 {
				continue
			}
			// Four rounds can give a few twice, because several are asked for at once.
			if len(given) != many {
				t.Errorf("minute %d: GitHub gave the runs of %d merges in 5 rounds, want all %d", m, len(given), many)
			}
			clear(given)
		}
		if rounds < 10 {
			t.Errorf("made %d rounds, want more", rounds)
		}
	})
}

// A copy that has just started knows no merge. The passes of its first round come first
// too.
func TestRunsDoNotHoldUpThePassesOfANewCopy(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		var numbers []int
		for n := range 20 {
			numbers = append(numbers, n+1)
		}
		f.known(p, r, numbers...)
		f.run(p)
		f.refuseRunsAfter(0)
		r.Put(at(14), open(99))
		f.until(at(15))
		f.made = nil
		f.run(f.copyOf())
		f.wantPasses("the round", "r100#99 17 10:10")
	})
}

// A run that finished before the time that the round dates what it finds at is dated at
// its end, and any other as all that the round finds.
func TestWhenARunHappened(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		f.known(p, r, 1)
		f.run(p)
		f.until(at(15))
		f.run(p)
		ends(r, "m1", 900, "failure", at(16))
		f.until(at(20))
		f.run(p)
		f.wantRuns("since the last finished round", "#1 17 10:15")
		f.drop()

		// Nobody was told of it, and 5 hours later every run is handed over again.
		for m := 25; m < 320; m += 5 {
			f.until(at(m))
			f.run(p)
		}
		f.wantRuns("with the same token")
		f.gh.Token++
		f.until(at(320))
		f.run(p)
		f.wantRuns("5 hours after it finished", "#1 17 10:17")
		f.drop()

		// The pull request fails for some rounds, and both an older run and one from
		// meanwhile are there once it does not.
		f.gh.Token++
		f.failOnRuns("m1", githubtest.ErrBad)
		for _, m := range []int{325, 330} {
			f.until(at(m))
			f.run(p)
		}
		ends(r, "m1", 901, "failure", at(331))
		f.gh.Before = nil
		f.until(at(335))
		f.run(p)
		f.wantRuns("after failures", "#1 17 10:17", "#1 17 15:20")
	})
}

// A round whose requests for runs all go through shows that GitHub's limit has room, so
// the next refusal is the first again. A round that only searches does not.
func TestWhatShowsThatTheLimitHasRoom(t *testing.T) {
	for name, tt := range map[string]struct {
		merged []int
		until  string
	}{
		"requests for runs": {[]int{1}, "10:26"},
		"only the search":   {nil, "10:27"},
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				r := f.repo(100)
				p := f.begin()
				f.known(p, r, tt.merged...)
				refuse := func(m int) {
					f.gh.Before = func(op string, _ int64, _ int) error {
						if op == "search" {
							return githubtest.RefusedLimit(f.now())
						}
						return nil
					}
					f.until(at(m))
					f.run(p)
					f.gh.Before = nil
				}
				f.run(p)
				refuse(15)
				f.until(at(20))
				f.run(p)
				f.mu.Lock()
				f.logged.Reset()
				f.mu.Unlock()
				refuse(25)
				f.wantLines("the second refusal", limitLine+"2026-12-17T"+tt.until+":00.000Z err=")
			})
		})
	}
}
