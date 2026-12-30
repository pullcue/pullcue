// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

const (
	mergeSHA   = "mmm0000111122223333444455556666777788889"
	workflowDM = "A workflow failed after PR 5 merged" + prCardText + "\nThe post-merge workflow failed on main at mmm0000."
)

// mergedPR is the pull request of open(), approved and merged at closedAt.
func mergedPR() githubapp.PullRequest {
	pr := approvedPR()
	pr.State = githubapp.PRMerged
	pr.MergeSHA, pr.MergedAt, pr.ClosedAt = mergeSHA, closedAt, closedAt
	return pr
}

// failedRun is a failed run of the post-merge workflow on the merge commit,
// started d after the merge.
func failedRun(d time.Duration) githubapp.WorkflowRunEvent {
	return githubapp.WorkflowRunEvent{
		Action: "completed", InstallationID: 7, Repository: repoRef, RunID: 900, Name: "post-merge",
		HeadSHA: mergeSHA, HeadBranch: "main", Conclusion: "failure", StartedAt: closedAt.Add(d),
		URL: "https://github.com/acme/api/actions/runs/900",
	}
}

// merged returns an env whose pull request has merged, with nothing sent.
func merged(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.deliver(t, open())
	e.deliver(t, mergedPR())
	if got := e.dms(); len(got) != 0 {
		t.Fatalf("DMs before the run = %q", got)
	}
	return e
}

func (e *env) run(t *testing.T, run githubapp.WorkflowRunEvent) {
	t.Helper()
	e.t = t
	e.event(run)
}

func TestFailedRunAfterMergeSendsOneDM(t *testing.T) {
	e := merged(t)
	reads, _ := e.gh.counts()
	e.run(t, failedRun(2*time.Minute))

	calls := e.chat.CallsOf(chattest.OpDM)
	if len(calls) != 1 || calls[0].User != author {
		t.Fatalf("DMs = %+v, want one to the author", calls)
	}
	if got := calls[0].Message.PlainText(); got != workflowDM {
		t.Errorf("DM =\n%s\nwant\n%s", got, workflowDM)
	}
	if after, _ := e.gh.counts(); after != reads {
		t.Errorf("%d reads of GitHub for the run, want none", after-reads)
	}
	e.wantTold(t, records.WorkflowFailedKey(900))
}

func TestRunsThatSendNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*githubapp.WorkflowRunEvent)
	}{
		{"succeeded", func(r *githubapp.WorkflowRunEvent) { r.Conclusion = "success" }},
		{"cancelled", func(r *githubapp.WorkflowRunEvent) { r.Conclusion = "cancelled" }},
		{"skipped", func(r *githubapp.WorkflowRunEvent) { r.Conclusion = "skipped" }},
		{"not completed", func(r *githubapp.WorkflowRunEvent) { r.Action = "in_progress"; r.Conclusion = "" }},
		{"another branch", func(r *githubapp.WorkflowRunEvent) { r.HeadBranch = "release" }},
		{"a commit with no merge pointer", func(r *githubapp.WorkflowRunEvent) { r.HeadSHA = "ccc" }},
		{"the PR's old head", func(r *githubapp.WorkflowRunEvent) { r.HeadSHA = "aaa" }},
		{"another repository", func(r *githubapp.WorkflowRunEvent) { r.Repository.ID = 101 }},
		{"another installation", func(r *githubapp.WorkflowRunEvent) { r.InstallationID = 8 }},
		{"started 25 hours after the merge", func(r *githubapp.WorkflowRunEvent) { r.StartedAt = closedAt.Add(25 * time.Hour) }},
		{"no start time", func(r *githubapp.WorkflowRunEvent) { r.StartedAt = time.Time{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := merged(t)
			run := failedRun(time.Minute)
			tc.run(&run)
			e.run(t, run)
			if got := e.dms(); len(got) != 0 {
				t.Errorf("DMs = %q, want none", got)
			}
			e.wantTold(t)
		})
	}
}

func TestTheWindowGoesByTheRunsStartNotTheClock(t *testing.T) {
	for _, tc := range []struct {
		name    string
		started time.Duration
		want    int
	}{
		{"started 23 hours after", 23 * time.Hour, 1},
		{"started 24 hours after", router.PostMergeWindow, 1},
		{"started 25 hours after", 25 * time.Hour, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := merged(t)
			// The webhook is handled a week later, as a redelivery could be.
			e.now = clock.Add(7 * 24 * time.Hour)
			e.run(t, failedRun(tc.started))
			if got := len(e.dms()); got != tc.want {
				t.Errorf("%d DMs, want %d", got, tc.want)
			}
		})
	}
}

func TestTheSameRunTwiceSendsOnce(t *testing.T) {
	e := merged(t)
	e.run(t, failedRun(time.Minute))
	e.run(t, failedRun(time.Minute))
	if got := e.dms(); !slices.Equal(got, []string{workflowDM}) {
		t.Errorf("DMs = %q, want one", got)
	}
}

func TestASecondAttemptOfTheRunSendsNothing(t *testing.T) {
	e := merged(t)
	e.run(t, failedRun(time.Minute))
	// A re-run keeps the run's ID and starts again later.
	e.run(t, failedRun(30*time.Minute))
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}
}

func TestAnotherFailedRunOnTheMergeSendsAnother(t *testing.T) {
	e := merged(t)
	e.run(t, failedRun(time.Minute))
	deploy := failedRun(time.Minute)
	deploy.RunID, deploy.Name = 901, "deploy"
	e.run(t, deploy)
	if got := len(e.dms()); got != 2 {
		t.Errorf("%d DMs, want one per run", got)
	}
	e.wantTold(t, records.WorkflowFailedKey(900), records.WorkflowFailedKey(901))
}

func TestFailedRunWithNoDM(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *env)
	}{
		{"switched off", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { setBox(r, settings.WorkflowFailed, false) })
		}},
		{"offered", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.State = records.RepoOffered })
		}},
		{"declined", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.State = records.RepoIgnored })
		}},
		{"no record", func(t *testing.T, e *env) { e.noRecord(t) }},
		{"a required label missing", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.Filters.RequireLabels = []string{"release"} })
		}},
		{"not linked", func(t *testing.T, e *env) {
			if err := e.db.DeleteLink(ctx, author, 42); err != nil {
				t.Fatal(err)
			}
		}},
		{"the workflow ignored", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.Filters.IgnoreWorkflows = []string{"post-merge"} })
		}},
		{"the workflow ignored in another case", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.Filters.IgnoreWorkflows = []string{"deploy", "POST-Merge"} })
		}},
		{"the workflow ignored by a pattern", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.Filters.IgnoreWorkflows = []string{"post-*"} })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := merged(t)
			tc.setup(t, e)
			e.run(t, failedRun(time.Minute))
			if got := e.dms(); len(got) != 0 {
				t.Errorf("DMs = %q, want none", got)
			}
			e.wantTold(t)
		})
	}
}

// A run that fails while the merge's webhook is being handled is told once the
// merge is saved, and its webhook does not fail.
func TestARunBeforeTheMergeIsSaved(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	// The merge pointer is written, and the record not yet saved as merged.
	if err := e.db.PutMerge(ctx, ref, mergeSHA); err != nil {
		t.Fatal(err)
	}
	e.run(t, failedRun(time.Minute))
	if got := e.dms(); len(got) != 0 {
		t.Errorf("DMs = %q, want none before the merge is saved", got)
	}

	e.deliver(t, mergedPR())
	e.deliver(t, mergedPR())
	e.run(t, failedRun(time.Minute))
	if got := e.dms(); !slices.Equal(got, []string{workflowDM}) {
		t.Errorf("DMs = %q, want one", got)
	}
}

func TestARunsDMThatFails(t *testing.T) {
	// One that is refused is not told, so the webhook that GitHub delivers again
	// has a DM.
	for name, fail := range map[string]error{"tried again": chattest.ErrRetryable, "refused": chattest.ErrPermanent} {
		t.Run(name, func(t *testing.T) {
			e := merged(t)
			e.chat.Fail(fail)
			if err := e.handle(failedRun(time.Minute)); err != nil {
				t.Fatal(err)
			}
			e.settle()
			e.wantTold(t)
			e.chat.Fail(nil)
			e.catchUp(t)
			e.run(t, failedRun(time.Minute))
			if got := len(e.dms()); got != 1 {
				t.Errorf("%d DMs, want 1", got)
			}
		})
	}
}

// seedOther stores a pull request with a head pointer, a merge pointer, what the
// author has been told and a failure on an unknown commit under another ref.
func seedOther(t *testing.T, e *env, other records.PRRef) {
	t.Helper()
	pr := records.PullRequest{Ref: other, State: records.PRMerged, HeadSHA: "hhh", MergeSHA: "mmm"}
	if _, err := e.db.SavePR(ctx, pr); err != nil {
		t.Fatal(err)
	}
	if err := e.db.PutHead(ctx, other, "hhh"); err != nil {
		t.Fatal(err)
	}
	if err := e.db.PutMerge(ctx, other, "mmm"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.SaveShown(ctx, records.Shown{PR: other, Delivery: desk, Destination: "C1", Life: "life"}); err != nil {
		t.Fatal(err)
	}
	keep(t, e, other)
}

// keep keeps a failure on a commit that no pull request is known for.
func keep(t *testing.T, e *env, ref records.PRRef) {
	t.Helper()
	u := records.Unmatched{Installation: ref.Installation, Repository: ref.Repository, Commit: "ccc", Happened: clock}
	if err := e.db.Keep(ctx, u, clock.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
}

// stored returns the keys of everything about pull requests.
func (e *env) stored(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, p := range []string{"prs/", "heads/", "merges/", "shown/", "unmatched/"} {
		out = append(out, e.keys(t, p)...)
	}
	return out
}

func TestRemovals(t *testing.T) {
	otherRepo := records.PRRef{Installation: 7, Repository: 200, Number: 1}
	otherInst := records.PRRef{Installation: 8, Repository: 100, Number: 5}
	otherRepoKeys := []string{"prs/7/200/1", "heads/7/200/hhh/1", "merges/7/200/mmm", "shown/7/200/1/desk/C1", "unmatched/7/200/ccc/checks"}
	otherInstKeys := []string{"prs/8/100/5", "heads/8/100/hhh/5", "merges/8/100/mmm", "shown/8/100/5/desk/C1", "unmatched/8/100/ccc/checks"}
	for _, tc := range []struct {
		name   string
		remove githubapp.Event
		want   []string
	}{
		{"repository", githubapp.InstallationRepositoriesEvent{Action: "removed", InstallationID: 7, RemovedRepositoryIDs: []int64{0, 100}}, append(slices.Clone(otherRepoKeys), otherInstKeys...)},
		{"installation", githubapp.InstallationEvent{Action: "deleted", InstallationID: 7}, otherInstKeys},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := merged(t)
			e.run(t, failedRun(time.Minute))
			seedOther(t, e, otherRepo)
			seedOther(t, e, otherInst)
			keep(t, e, ref)
			e.event(tc.remove)
			got := e.stored(t)
			want := slices.Clone(tc.want)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("left after the removal:\n%q\nwant\n%q", got, want)
			}
			// The link and the subscriptions are not about pull requests.
			if _, found, err := e.db.Link(ctx, 42); err != nil || !found {
				t.Errorf("link: found %v, err %v; want it kept", found, err)
			}
		})
	}
}

// The webhook of a removal that was missed arrives after the look at the repository has
// begun. GitHub says whether the repository was given back since. It is asked only about
// one that has a record of a look, and not if the removal is live.
func TestARemovalAfterALook(t *testing.T) {
	const other = 200
	errNoAnswer := errors.New("no answer")
	for _, tc := range []struct {
		name   string
		covers map[int64]int64
		err    error
		looked bool
		// ago is how long ago the removal took place, half an hour if it is zero, and
		// added how long ago the look's record was last added to, an hour if it is.
		ago, added time.Duration
		// unasked is whether GitHub is not asked.
		unasked bool
		// keep is whether what is stored about the repository stays.
		keep bool
		line string
	}{
		{name: "given back", covers: map[int64]int64{100: 7}, keep: true, line: `msg="repository removed and given back since, so its pull requests are kept" installation=7 repository_id=100`},
		{name: "given back, and looked at already", covers: map[int64]int64{100: 7}, looked: true, keep: true, line: "given back since"},
		{name: "gone", line: `msg="repository removed, so its pull requests are forgotten" installation=7 repository_id=100`},
		{name: "gone, and looked at already", looked: true, line: "are forgotten"},
		{name: "another installation has it", covers: map[int64]int64{100: 8}, line: "are forgotten"},
		{name: "GitHub does not say", err: errNoAnswer, keep: true},
		{name: "live, and GitHub still names the installation", covers: map[int64]int64{100: 7}, ago: time.Minute, unasked: true, line: "are forgotten"},
		{name: "a second after that, and given back", covers: map[int64]int64{100: 7}, ago: time.Minute + time.Second, keep: true, line: "given back since"},
		// Another copy asked for it too, and the first to arrive took the record of that.
		{name: "seems live while PullCue catches up", covers: map[int64]int64{100: 7}, ago: time.Second, added: 10 * time.Minute, keep: true, line: "given back since"},
		{name: "live a while after the look", covers: map[int64]int64{100: 7}, looked: true, ago: time.Second, added: 10*time.Minute + time.Second, unasked: true, line: "are forgotten"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			var logged bytes.Buffer
			e.log = slog.New(slog.NewTextHandler(&logged, nil))
			e.r = e.runner()
			e.deliver(t, open())
			seedOther(t, e, records.PRRef{Installation: 7, Repository: other, Number: 1})
			ago, added := cmp.Or(tc.ago, 30*time.Minute), cmp.Or(tc.added, time.Hour)
			if _, err := e.db.AddMissed(ctx, 7, 100, []time.Time{clock.Add(-2 * time.Hour)}, clock.Add(-added)); err != nil {
				t.Fatal(err)
			}
			if tc.looked {
				looks, _, err := e.db.Looks(ctx)
				if err != nil || len(looks) != 1 {
					t.Fatalf("Looks = %v, %v", looks, err)
				}
				l, _, err := e.db.ClaimLook(ctx, looks[0], "a", clock.Add(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				if ended, err := e.db.EndLook(ctx, l); err != nil || !ended {
					t.Fatalf("EndLook = %v, %v", ended, err)
				}
			}
			of := func(repo string) (keys []string) {
				for _, k := range append(e.stored(t), e.keys(t, "looks/")...) {
					if strings.Contains(k, "/7/"+repo) {
						keys = append(keys, k)
					}
				}
				return keys
			}
			before := of("100")
			if len(before) < 3 {
				t.Fatalf("only %q is stored", before)
			}
			e.gh.covers, e.gh.coversErr = tc.covers, tc.err

			logged.Reset()
			removed := githubapp.InstallationRepositoriesEvent{Action: "removed", InstallationID: 7, RemovedRepositoryIDs: []int64{other, 100}}
			err := e.r.Handle(ctx, githubapp.Delivery{GUID: guid, Event: removed}, clock.Add(-ago))
			if !errors.Is(err, tc.err) {
				t.Errorf("handling it = %v, want %v", err, tc.err)
			}
			asked := []int64{100}
			if tc.unasked {
				asked = nil
			}
			if !slices.Equal(e.gh.asked, asked) {
				t.Errorf("asked about %v, want %v", e.gh.asked, asked)
			}
			if left := of("200"); len(left) != 0 {
				t.Errorf("left of the other repository: %q", left)
			}
			want := before
			if !tc.keep {
				want = nil
			}
			if got := of("100"); !slices.Equal(got, want) {
				t.Errorf("left %q, want %q", got, want)
			}
			if !strings.Contains(logged.String(), tc.line) {
				t.Errorf("the log lacks %s:\n%s", tc.line, &logged)
			}
		})
	}
}

// Whether a repository has a record of a look cannot be read.
func TestARemovalWithNoAnswerAboutALook(t *testing.T) {
	s := &unreadable{}
	e := newEnvOver(t, store.NewMemory(), func(mem store.Store) store.Store { s.Store = mem; return s })
	e.deliver(t, open())
	before := e.stored(t)
	s.prefix = "looks/"
	removed := githubapp.InstallationRepositoriesEvent{Action: "removed", InstallationID: 7, RemovedRepositoryIDs: []int64{100}}
	if err := e.r.Handle(ctx, githubapp.Delivery{GUID: guid, Event: removed}, clock.Add(-time.Hour)); !errors.Is(err, errUnlistable) {
		t.Errorf("handling it = %v, want %v", err, errUnlistable)
	}
	if got := e.stored(t); !slices.Equal(got, before) {
		t.Errorf("left %q, want %q", got, before)
	}
}

// unreadable is a store that does not read the keys that begin with prefix.
type unreadable struct {
	store.Store
	prefix string
}

func (s *unreadable) Get(ctx context.Context, key string) (store.Record, error) {
	if s.prefix != "" && strings.HasPrefix(key, s.prefix) {
		return store.Record{}, errUnlistable
	}
	return s.Store.Get(ctx, key)
}

// unlistable is a store that does not list the keys that begin with prefix.
type unlistable struct {
	store.Store
	prefix string
}

var errUnlistable = errors.New("the store is down")

func (s *unlistable) List(ctx context.Context, prefix string) ([]store.Record, error) {
	if s.prefix != "" && strings.HasPrefix(prefix, s.prefix) {
		return nil, errUnlistable
	}
	return s.Store.List(ctx, prefix)
}

// GitHub delivers the webhook of a removal again if the removal failed.
func TestARemovalThatFails(t *testing.T) {
	for _, ev := range []githubapp.Event{
		githubapp.InstallationRepositoriesEvent{Action: "removed", InstallationID: 7, RemovedRepositoryIDs: []int64{100}},
		githubapp.InstallationEvent{Action: "deleted", InstallationID: 7},
	} {
		s := &unlistable{}
		e := newEnvOver(t, store.NewMemory(), func(mem store.Store) store.Store { s.Store = mem; return s })
		e.deliver(t, open())
		s.prefix = "heads/"
		if err := e.handle(ev); !errors.Is(err, errUnlistable) {
			t.Errorf("%T: %v, want %v", ev, err, errUnlistable)
		}
	}
}

// A pass over a pull request with no record does not read what was shown of it, as
// there is nothing that it could be about.
func TestAFirstPassReadsNothingShown(t *testing.T) {
	s := &unlistable{prefix: "shown/"}
	e := newEnvOver(t, store.NewMemory(), func(mem store.Store) store.Store { s.Store = mem; return s })
	e.gh.set(approvedPR())
	if err := e.handle(aboutPR); err != nil {
		t.Errorf("the first pass: %v", err)
	}
	if err := e.handle(aboutPR); !errors.Is(err, errUnlistable) {
		t.Errorf("the second pass: %v, want %v", err, errUnlistable)
	}
}

// A post-merge failure is judged by the labels the pull request had when it
// merged, which its record holds, and not by any GitHub has now.
func TestFailedRunUsesTheLabelsAtMerge(t *testing.T) {
	labelled := func(pr githubapp.PullRequest) githubapp.PullRequest {
		pr.Labels = []string{"WontFix"}
		return pr
	}
	for _, tc := range []struct {
		name string
		subs func(*records.PersonRepo)
		want int
	}{
		{"a skip label at merge", func(r *records.PersonRepo) { r.Filters.ExcludeLabels = []string{"wontfix"} }, 0},
		{"a required label at merge", func(r *records.PersonRepo) { r.Filters.RequireLabels = []string{"wontfix"} }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.deliver(t, labelled(open()))
			e.deliver(t, labelled(mergedPR()))
			e.choose(t, tc.subs)
			// GitHub has the label removed now, which changes nothing.
			e.gh.set(mergedPR())
			e.run(t, failedRun(time.Minute))
			if got := len(e.dms()); got != tc.want {
				t.Errorf("%d DMs, want %d", got, tc.want)
			}
		})
	}
}

// An ignored workflow is named exactly, so the run of a workflow with
// another name is sent.
func TestFailedRunOfAWorkflowNotIgnored(t *testing.T) {
	for _, ignored := range [][]string{{"deploy"}, {"post"}, {"post-merge-*"}} {
		e := merged(t)
		e.choose(t, func(r *records.PersonRepo) { r.Filters.IgnoreWorkflows = ignored })
		e.run(t, failedRun(time.Minute))
		if got := e.dms(); !slices.Equal(got, []string{workflowDM}) {
			t.Errorf("ignoring %q: DMs = %q, want the run's DM", ignored, got)
		}
	}
}

// afterPut is a store that calls a function after each write to a pull request's
// record.
type afterPut struct {
	store.Store
	f func()
}

func (s *afterPut) Put(ctx context.Context, r store.Record) (store.Version, error) {
	v, err := s.Store.Put(ctx, r)
	if err == nil && strings.HasPrefix(r.Key, "prs/") {
		s.f()
	}
	return v, err
}

// Two webhooks about a merge arrive together, after a run that failed on the merge
// commit. The pass of the first has handled the run that was kept, and is about to
// clear the commit from the record. At that moment the pass of the second, which
// handles the run too, saves the record with the entry owed. The two saves that
// clear something then get in each other's way, and nothing may be left.
func TestTwoPassesHandleAKeptFailure(t *testing.T) {
	st := &afterPut{f: func() {}}
	e := newEnvOver(t, store.NewMemory(), func(s store.Store) store.Store { st.Store = s; return st })
	e.deliver(t, open())
	e.run(t, failedRun(2*time.Minute))
	e.gh.set(mergedPR())

	owing, finished, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	second := *e.r
	second.Wake = func([]records.Entry) {
		second.Wake = func([]records.Entry) {}
		close(owing)
		<-finished
	}
	e.r.Wake = func([]records.Entry) {
		e.r.Wake = func([]records.Entry) {}
		// The kept run is in the queue. The next save clears it from what is owed.
		st.f = func() {
			st.f = func() {}
			go func() { done <- second.Handle(ctx, githubapp.Delivery{GUID: "guid-2", Event: aboutPR}, e.now) }()
			select {
			case <-owing:
			case err := <-done:
				t.Fatalf("the second pass queued nothing: %v", err)
			}
			if pr, _ := e.record(t); len(pr.Owed) != 1 || len(pr.Look) != 1 {
				t.Errorf("the record owes %+v and looks for %q, want one of each", pr.Owed, pr.Look)
			}
		}
	}
	if err := e.handle(aboutPR); err != nil {
		t.Fatal(err)
	}
	close(finished)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	e.wantNothingLeft(t)
	e.settle()
	if got := e.dms(); !slices.Equal(got, []string{workflowDM}) {
		t.Errorf("DMs = %q, want one", got)
	}
}

// The pass of a webhook has handled a check that failed on the head commit before
// the pull request was opened. Then the pass of another webhook, about what has
// happened since, saves the record, which names another commit to look up. The first
// finishes before the second goes on. Each knows only its own commit, and nothing may
// be left of either.
func TestTwoPassesLookUpDifferentCommits(t *testing.T) {
	pushed, approved := open(), approvedPR()
	pushed.HeadSHA, approved.HeadSHA = "bbb", "bbb"
	for _, tc := range []struct {
		name string
		pr   githubapp.PullRequest
		// owed is how many entries the second pass's record owes, and look what it
		// has to look up.
		owed int
		look []string
	}{
		{"a push", pushed, 0, []string{"bbb"}},
		{"a push, and approved", approved, 1, []string{"bbb"}},
		{"merged", mergedPR(), 0, []string{"aaa", mergeSHA}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &afterPut{f: func() {}}
			e := newEnvOver(t, store.NewMemory(), func(s store.Store) store.Store { st.Store = s; return st })
			e.t = t
			if err := e.handle(failedOn("aaa")); err != nil {
				t.Fatal(err)
			}
			e.gh.set(withChecks(requiredFailed))

			saved, finished, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			e.r.Wake = func([]records.Entry) {
				e.r.Wake = func([]records.Entry) {}
				// The kept check is in the queue, and the next save clears it from what
				// is owed. The one after that is the second pass's.
				st.f = func() {
					st.f = func() {
						st.f = func() {}
						close(saved)
						<-finished
					}
					e.gh.set(tc.pr)
					go func() { done <- e.handle(aboutPR) }()
					select {
					case <-saved:
					case err := <-done:
						t.Fatalf("the second pass saved nothing: %v", err)
					}
					if pr, _ := e.record(t); len(pr.Owed) != tc.owed || !slices.Equal(pr.Look, tc.look) {
						t.Errorf("the record owes %+v and looks for %q, want %d entries and %q", pr.Owed, pr.Look, tc.owed, tc.look)
					}
				}
			}
			if err := e.handle(aboutPR); err != nil {
				t.Fatal(err)
			}
			close(finished)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			e.wantNothingLeft(t)
		})
	}
}

// wantNothingLeft checks that the pull request's record owes nothing and names no
// commit to look up.
func (e *env) wantNothingLeft(t *testing.T) {
	t.Helper()
	if pr, _ := e.record(t); len(pr.Owed)+len(pr.Look) > 0 {
		t.Errorf("the record owes %+v and looks for %q, want nothing left", pr.Owed, pr.Look)
	}
}
