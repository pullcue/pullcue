// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package catchup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/githubapp/githubtest"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// runOn is the end of a workflow run on a commit of a repository.
func runOn(r *githubtest.Repo, sha, branch, conclusion string, started time.Time) githubapp.WorkflowRunEvent {
	owner, name, _ := strings.Cut(r.Name, "/")
	return githubapp.WorkflowRunEvent{Action: "completed", InstallationID: 7, Repository: githubapp.RepoRef{ID: r.ID, Owner: owner, Name: name, OwnerType: "Organization"},
		RunID: 900, Name: "deploy", HeadSHA: sha, HeadBranch: branch, Conclusion: conclusion, StartedAt: started, UpdatedAt: started.Add(time.Minute),
		URL: "https://github.com/" + r.Name + "/actions/runs/900"}
}

// mergedAs is a pull request that merged as a commit, into a branch.
func mergedAs(number int, at time.Time, sha, base string) githubapp.PullRequest {
	pr := merged(open(number), at)
	pr.MergeSHA, pr.BaseBranch = sha, base
	return pr
}

// teller is the delivery that toDesk stands for, as the queue's worker uses it. It
// notes what it is given to tell. The worker gives it the jobs of several destinations at
// once.
type teller struct {
	toDesk
	mu   sync.Mutex
	told []string
}

func (d *teller) Handle(_ context.Context, job queue.Job) (res queue.Result) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, it := range job.Items {
		r := queue.ItemResult{Notes: it.Notes, State: it.State}
		if it.Level == queue.Tell {
			r.Outcome = queue.Told
			d.told = append(d.told, fmt.Sprintf("%s #%d of %s, late %v", it.Entry.Event, it.Entry.PR.Number, it.Entry.Happened.Format("15:04"), it.Late))
		}
		res.Items = append(res.Items, r)
	}
	res.Reached = true
	return res
}

func (*teller) Diagnose(context.Context) string { return "" }

// tell has the queue's worker tell what is queued. What is late waits for a while for
// more to come.
func (o *outage) tell(d *teller) {
	o.Helper()
	w := queue.NewWorker(queue.Deps{Records: o.db, Deliveries: []queue.Delivery{d}, Name: "a", Now: o.now, Log: slog.New(slog.DiscardHandler)})
	running, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() { w.Run(running); close(stopped) }()
	time.Sleep(20 * time.Minute)
	stop()
	<-stopped
	if left := o.entries(); len(left) != 0 {
		o.Errorf("left in the queue: %q", left)
	}
}

func TestALookTellsOfAFailedRunOnce(t *testing.T) {
	const late = "workflow_failed #1 of 10:00, late true"
	for _, tt := range []struct {
		name string
		pr   githubapp.PullRequest
		// before runs before the outage, at at(-20).
		before func(o *outage, r *githubtest.Repo, d *teller)
		run    func(r *githubtest.Repo) githubapp.WorkflowRunEvent
		want   []string
	}{
		{"merged and failed during the outage", mergedAs(1, at(10), "m1", "main"), nil,
			func(r *githubtest.Repo) githubapp.WorkflowRunEvent { return runOn(r, "m1", "main", "failure", at(11)) }, []string{late}},
		{"merged in the hour before the outage", mergedAs(1, at(-40), "m1", "main"), func(o *outage, r *githubtest.Repo, _ *teller) {
			r.Put(at(-40), mergedAs(1, at(-40), "m1", "main"))
			o.webhook(githubapp.PullRequestEvent{InstallationID: 7, Repository: runOn(r, "", "", "", t0).Repository, Number: 1, Action: "closed"})
		}, func(r *githubtest.Repo) githubapp.WorkflowRunEvent {
			return runOn(r, "m1", "main", "timed_out", at(-39))
		}, []string{late}},
		{"told before the outage", mergedAs(1, at(-40), "m1", "main"), func(o *outage, r *githubtest.Repo, d *teller) {
			r.Put(at(-40), mergedAs(1, at(-40), "m1", "main"))
			o.webhook(githubapp.PullRequestEvent{InstallationID: 7, Repository: runOn(r, "", "", "", t0).Repository, Number: 1, Action: "closed"})
			o.webhook(runOn(r, "m1", "main", "failure", at(-39)))
			o.tell(d)
		}, func(r *githubtest.Repo) githubapp.WorkflowRunEvent { return runOn(r, "m1", "main", "failure", at(-39)) },
			[]string{"workflow_failed #1 of 09:40, late false"}},
		{"failed again after it was told, when it was run again", mergedAs(1, at(-40), "m1", "main"), func(o *outage, r *githubtest.Repo, d *teller) {
			r.Put(at(-40), mergedAs(1, at(-40), "m1", "main"))
			o.webhook(githubapp.PullRequestEvent{InstallationID: 7, Repository: runOn(r, "", "", "", t0).Repository, Number: 1, Action: "closed"})
			o.webhook(runOn(r, "m1", "main", "failure", at(-39)))
			o.tell(d)
		}, func(r *githubtest.Repo) githubapp.WorkflowRunEvent { return runOn(r, "m1", "main", "failure", at(20)) },
			[]string{"workflow_failed #1 of 09:40, late false"}},
		{"on the branch that it merged into, which is not the default", mergedAs(1, at(10), "m1", "release"), nil,
			func(r *githubtest.Repo) githubapp.WorkflowRunEvent {
				return runOn(r, "m1", "release", "failure", at(11))
			}, []string{late}},
		{"on another branch", mergedAs(1, at(10), "m1", "main"), nil,
			func(r *githubtest.Repo) githubapp.WorkflowRunEvent {
				return runOn(r, "m1", "gh-readonly-queue/main/pr-1", "failure", at(9))
			}, nil},
		{"on another commit", mergedAs(1, at(10), "m1", "main"), nil,
			func(r *githubtest.Repo) githubapp.WorkflowRunEvent { return runOn(r, "m2", "main", "failure", at(11)) }, nil},
		{"succeeded", mergedAs(1, at(10), "m1", "main"), nil,
			func(r *githubtest.Repo) githubapp.WorkflowRunEvent { return runOn(r, "m1", "main", "success", at(11)) }, nil},
		{"cancelled", mergedAs(1, at(10), "m1", "main"), nil,
			func(r *githubtest.Repo) githubapp.WorkflowRunEvent {
				return runOn(r, "m1", "main", "cancelled", at(11))
			}, nil},
		// The start is that of the last attempt.
		{"run again more than a day after the merge", mergedAs(1, at(-40), "m1", "main"), nil,
			func(r *githubtest.Repo) githubapp.WorkflowRunEvent {
				return runOn(r, "m1", "main", "failure", at(24*60-39))
			}, nil},
		{"closed and not merged", closed(open(1), at(10)), nil,
			func(r *githubtest.Repo) githubapp.WorkflowRunEvent { return runOn(r, "m1", "main", "failure", at(11)) }, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inOutage(t, store.NewMemory(), func(o *outage) {
				o.begun = o.begun.Add(20 * time.Minute) // It begins at at(-20).
				r := o.gh.Repo(100)
				o.subscribe(100)
				d := &teller{}
				if tt.before != nil {
					tt.before(o, r, d)
				}
				run := tt.run(r)
				r.Put(at(10), tt.pr)
				r.Runs[run.HeadSHA] = []githubapp.WorkflowRunEvent{run}
				o.until(at(50))
				o.missed(7, 100, at(0))
				k := o.copyOf()
				o.run(k)
				o.wantLooked(100)
				// The webhook can still come, before what the look found is told and after.
				o.webhook(run)
				o.tell(d)
				if !slices.Equal(d.told, tt.want) {
					t.Errorf("told %q, want %q", d.told, tt.want)
				}
				// So can another look at the same pull request.
				o.missed(7, 100, at(40))
				o.until(at(75))
				o.run(k)
				o.wantLooked(100)
				o.webhook(run)
				o.tell(d)
				if !slices.Equal(d.told, tt.want) {
					t.Errorf("after another look, told %q, want %q", d.told, tt.want)
				}
			})
		})
	}
}

// webhook handles a webhook that comes now.
func (o *outage) webhook(e githubapp.Event) {
	o.Helper()
	if err := o.passes().Handle(ctx, githubapp.Delivery{GUID: "g", Event: e}, o.now()); err != nil {
		o.Fatalf("Handle(%T): %v", e, err)
	}
}

// Runs are asked for on the merge commit of each pull request that has merged, and of
// no other.
func TestWhichRunsAreAskedFor(t *testing.T) {
	inOutage(t, store.NewMemory(), func(o *outage) {
		r := o.gh.Repo(100)
		r.Put(at(1), open(1))
		r.Put(at(2), mergedAs(2, at(2), "m2", "main"))
		r.Put(at(3), closed(open(3), at(3)))
		r.Put(at(4), mergedAs(4, at(4), "m4", "main"))
		r.Put(at(5), mergedAs(5, at(5), "", "main"))
		o.until(at(30))
		o.missed(7, 100, at(0))
		o.run(o.copyOf())
		o.wantLooked(100)
		var asked []string
		for _, c := range o.gh.Made() {
			if strings.HasPrefix(c, "runs") {
				asked = append(asked, c)
			}
		}
		slices.Sort(asked)
		if want := []string{"runs m2", "runs m4"}; !slices.Equal(asked, want) {
			t.Errorf("asked for %q, want %q", asked, want)
		}
	})
}

// The runs are part of the pull request's own work, so what goes wrong there holds the
// mark before it and counts as its failure.
func TestRunsThatCannotBeRead(t *testing.T) {
	// Five pull requests that have merged, a second apart.
	five := func(o *outage) *githubtest.Repo {
		r := o.gh.Repo(100)
		for n := 1; n <= 5; n++ {
			r.Put(at(0).Add(time.Duration(n)*time.Second), mergedAs(n, at(0), fmt.Sprintf("m%d", n), "main"))
		}
		o.until(at(30))
		o.missed(7, 100, at(0))
		return r
	}
	refuse := func(o *outage, err error) {
		o.gh.Before = func(op string, _ int64, _ int) error {
			if op == "runs m3" {
				return err
			}
			return nil
		}
	}

	t.Run("a failure", func(t *testing.T) {
		inOutage(t, store.NewMemory(), func(o *outage) {
			r := five(o)
			refuse(o, errBad)
			k := o.copyOf()
			o.run(k)
			if l := o.waiting(100); !l.Mark.Equal(r.Updated[2]) || l.FailedPR != 3 || l.PRFails != 1 {
				t.Errorf("the record is %+v, want the mark before the third, and its failure", l)
			}
			if got := o.logged.lines("WARN"); len(got) != 1 || !strings.Contains(got[0], `pr=3 next_in=1m0s err="listing the workflow runs on the merge commit: `) {
				t.Errorf("WARN lines %q", got)
			}
			o.everyMinute(k, at(60))
			o.wantLooked(100)
			if got := o.logged.lines("ERROR"); len(got) != 1 || !strings.Contains(got[0], "is left out") || !strings.Contains(got[0], "pr=3") {
				t.Errorf("ERROR lines %q, want the pull request left out", got)
			}
		})
	})
	t.Run("a rate limit", func(t *testing.T) {
		inOutage(t, store.NewMemory(), func(o *outage) {
			r := five(o)
			refuse(o, refusedLimit(at(50)))
			k := o.copyOf()
			o.run(k)
			if l := o.waiting(100); !l.Mark.Equal(r.Updated[2]) || l.Fails != 0 || l.PRFails != 0 {
				t.Errorf("the record is %+v, want the mark before the third, and no failure", l)
			}
			checkRefused(t, k.allowances, o.now(), at(50))
		})
	})
	t.Run("too slow", func(t *testing.T) {
		inOutage(t, store.NewMemory(), func(o *outage) {
			five(o)
			o.gh.Slow = map[int]time.Duration{3: 90 * time.Second}
			o.gh.Before = func(op string, _ int64, _ int) error {
				if op == "runs m3" {
					time.Sleep(time.Minute)
				}
				return nil
			}
			o.run(o.copyOf())
			if l := o.waiting(100); l.FailedPR != 3 {
				t.Errorf("the record is %+v, want the third cut off 2 minutes after its read began", l)
			}
		})
	})
	t.Run("none can be seen", func(t *testing.T) {
		inOutage(t, store.NewMemory(), func(o *outage) {
			five(o).Runs = nil
			o.run(o.copyOf())
			o.wantLooked(100)
			o.wantLines("WARN")
			o.wantLines("ERROR")
		})
	})
	t.Run("no permission", func(t *testing.T) {
		inOutage(t, store.NewMemory(), func(o *outage) {
			five(o)
			for i, id := range []int64{101, 102} {
				o.gh.Repo(id).Put(at(1), mergedAs(1, at(1), "m1", "main"))
				o.missed(int64(7+i), id, at(0))
			}
			o.gh.Before = func(op string, _ int64, _ int) error {
				if strings.HasPrefix(op, "runs") {
					return fmt.Errorf("GitHub: %w", githubapp.ErrNoPermission)
				}
				return nil
			}
			k := o.copyOf()
			o.run(k)
			o.wantLooked(100, 101, 102)
			// Another look at the same account's repositories does not say it again.
			o.missed(7, 100, at(20))
			o.run(k)
			o.wantLooked(100)
			o.wantLines("ERROR")
			line := func(installation, repository int) string {
				return fmt.Sprintf(`msg="the GitHub App lacks the Actions permission in an account, so nobody is told of a workflow that fails there after a merge; `+
					`what to do is at https://pullcue.dev/docs/installation/maintenance/#new-permissions-after-an-upgrade" `+
					`installation=%d repository=acme/r%d repository_id=%[2]d err="GitHub: the installation does not have the permission"`, installation, repository)
			}
			o.wantLines("WARN", line(7, 100), line(8, 102))
			// PullCue says it again after a start.
			o.missed(7, 100, at(25))
			o.run(o.copyOf())
			o.wantLines("WARN", line(7, 100), line(8, 102), line(7, 100))
		})
	})
}

// brokenHandle fails the handling of a run, and panics at another.
type brokenHandle struct {
	Passes
	fail, panics int64
}

func (b brokenHandle) Handle(ctx context.Context, d githubapp.Delivery, happened time.Time) error {
	switch d.Event.(githubapp.WorkflowRunEvent).RunID {
	case b.fail:
		return errors.New("the store is down")
	case b.panics:
		panic("no such thing")
	}
	return b.Passes.Handle(ctx, d, happened)
}

func TestARunThatCannotBeHandled(t *testing.T) {
	for name, broken := range map[string]brokenHandle{"it fails": {fail: 902}, "it panics": {panics: 902}} {
		t.Run(name, func(t *testing.T) {
			inOutage(t, store.NewMemory(), func(o *outage) {
				r := o.gh.Repo(100)
				o.subscribe(100)
				r.Put(at(1), open(1))
				r.Put(at(2), mergedAs(2, at(2), "m2", "main"))
				for id := range int64(3) {
					run := runOn(r, "m2", "main", "failure", at(3))
					run.RunID = 901 + id
					r.Runs["m2"] = append(r.Runs["m2"], run)
				}
				o.until(at(30))
				o.missed(7, 100, at(0))
				k := o.copyOf()
				sound := k.passes
				broken.Passes = sound
				k.passes = broken
				o.run(k)
				if l := o.waiting(100); l.FailedPR != 2 || !l.Mark.Equal(at(1)) {
					t.Errorf("the record is %+v, want the pull request's failure", l)
				}
				k.passes = sound
				o.until(at(31))
				o.run(k)
				o.wantLooked(100)
				d := &teller{}
				o.tell(d)
				runs := 0
				for _, s := range d.told {
					if strings.HasPrefix(s, string(records.EventWorkflowFailed)) {
						runs++
					}
				}
				if runs != 3 {
					t.Errorf("told %q, want each of the three runs once", d.told)
				}
			})
		})
	}
}
