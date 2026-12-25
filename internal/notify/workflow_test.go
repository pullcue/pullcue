package notify

import (
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/settings"
)

const (
	mergeSHA   = "mmm0000111122223333444455556666777788889"
	workflowDM = "A workflow failed after PR 5 merged" + prCardText + "\nThe post-merge workflow failed on main at mmm0000."
	runKey     = "sent/7/100/5/dm/workflow/900"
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

// merged returns an engine whose pull request has merged, with nothing sent.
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
	if err := e.engine.WorkflowRunFinished(ctx, run, time.Time{}); err != nil {
		t.Fatalf("WorkflowRunFinished: %v", err)
	}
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
	s, found, err := e.db.Sent(ctx, records.WorkflowDM(ref, 900))
	if err != nil || !found || s.Ref != calls[0].Ref {
		t.Fatalf("sent record = %+v, found %v, err %v; want the DM's ref", s, found, err)
	}
	// The pull request has merged, so the claim expires with its records
	// rather than being kept for ever.
	r, err := e.mem.Get(ctx, runKey)
	if err != nil {
		t.Fatal(err)
	}
	if want := closedAt.Add(router.Retention); !r.Expires.Equal(want) {
		t.Errorf("claim expires %v, want %v", r.Expires, want)
	}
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
			if got := e.keys(t, "sent/"); len(got) != 0 {
				t.Errorf("sent records = %q, want none claimed", got)
			}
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
			e.engine.now = func() time.Time { return clock.Add(7 * 24 * time.Hour) }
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
	want := []string{runKey, "sent/7/100/5/dm/workflow/901"}
	if got := e.keys(t, "sent/"); !slices.Equal(got, want) {
		t.Errorf("sent records = %q, want %q", got, want)
	}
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
			if got := e.keys(t, "sent/"); len(got) != 0 {
				t.Errorf("sent records = %q, want none claimed", got)
			}
		})
	}
}

func TestRunBeforeTheMergeIsSavedFailsTheWebhook(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	// The merge pointer is written, and the record not yet saved as merged.
	if err := e.db.PutMerge(ctx, ref, mergeSHA); err != nil {
		t.Fatal(err)
	}
	if err := e.engine.WorkflowRunFinished(ctx, failedRun(time.Minute), time.Time{}); err == nil {
		t.Fatal("WorkflowRunFinished returned nil, want an error so that the run comes again")
	}
	if got := e.dms(); len(got) != 0 {
		t.Errorf("DMs = %q, want none", got)
	}

	// The merge's webhook finishes, and the run comes again.
	e.deliver(t, mergedPR())
	e.run(t, failedRun(time.Minute))
	if got := e.dms(); !slices.Equal(got, []string{workflowDM}) {
		t.Errorf("DMs = %q, want one", got)
	}
}

func TestRetryableRunDMFailure(t *testing.T) {
	e := merged(t)
	e.chat.Fail(chattest.ErrRetryable)
	if err := e.engine.WorkflowRunFinished(ctx, failedRun(time.Minute), time.Time{}); err == nil {
		t.Fatal("WorkflowRunFinished returned nil, want the send's error")
	}
	if got := e.keys(t, "sent/"); len(got) != 0 {
		t.Errorf("sent records = %q, want the claim released", got)
	}
	e.chat.Fail(nil)
	e.run(t, failedRun(time.Minute))
	e.run(t, failedRun(time.Minute))
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}
}

func TestPermanentRunDMFailure(t *testing.T) {
	e := merged(t)
	e.chat.Fail(chattest.ErrPermanent)
	e.run(t, failedRun(time.Minute))
	e.chat.Fail(nil)
	e.run(t, failedRun(time.Minute))
	if got := len(e.dms()); got != 0 {
		t.Errorf("%d DMs, want none after a permanent failure", got)
	}
	if got := e.keys(t, "sent/"); !slices.Equal(got, []string{runKey}) {
		t.Errorf("sent records = %q, want the claim kept", got)
	}
}

// seedOther stores a pull request with a head pointer, a merge pointer and a
// sent notification under another ref.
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
	if _, _, err := e.db.Claim(ctx, records.WorkflowDM(other, 1), clock, time.Time{}); err != nil {
		t.Fatal(err)
	}
}

// stored returns the keys of everything about pull requests.
func (e *env) stored(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, p := range []string{"prs/", "heads/", "merges/", "sent/"} {
		out = append(out, e.keys(t, p)...)
	}
	return out
}

func TestRemovals(t *testing.T) {
	otherRepo := records.PRRef{Installation: 7, Repository: 200, Number: 1}
	otherInst := records.PRRef{Installation: 8, Repository: 100, Number: 5}
	otherRepoKeys := []string{"prs/7/200/1", "heads/7/200/hhh/1", "merges/7/200/mmm", "sent/7/200/1/dm/workflow/1"}
	otherInstKeys := []string{"prs/8/100/5", "heads/8/100/hhh/5", "merges/8/100/mmm", "sent/8/100/5/dm/workflow/1"}
	for _, tc := range []struct {
		name   string
		remove func(*Engine) error
		want   []string
	}{
		{"repository", func(en *Engine) error {
			return en.RepositoryRemoved(ctx, 7, []records.RepositoryID{100})
		}, append(slices.Clone(otherRepoKeys), otherInstKeys...)},
		{"installation", func(en *Engine) error {
			return en.InstallationRemoved(ctx, 7)
		}, otherInstKeys},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := merged(t)
			e.run(t, failedRun(time.Minute))
			seedOther(t, e, otherRepo)
			seedOther(t, e, otherInst)
			if err := tc.remove(e.engine); err != nil {
				t.Fatal(err)
			}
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
