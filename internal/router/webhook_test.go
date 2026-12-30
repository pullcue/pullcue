// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package router

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
)

func TestHappened(t *testing.T) {
	first, given, received := start, start.Add(time.Hour), start.Add(2*time.Hour)
	for _, tc := range []struct {
		name  string
		event githubapp.Event
		want  time.Time
	}{
		{"pull_request", githubapp.PullRequestEvent{Action: "opened", UpdatedAt: given}, given},
		{"a review submitted", githubapp.PullRequestReviewEvent{Action: "submitted", SubmittedAt: given}, given},
		{"a review dismissed", githubapp.PullRequestReviewEvent{Action: "dismissed", SubmittedAt: given}, received},
		{"a review edited", githubapp.PullRequestReviewEvent{Action: "edited", SubmittedAt: given}, received},
		{"check_run", githubapp.CheckRunEvent{Action: "completed"}, received},
		{"status", githubapp.StatusEvent{UpdatedAt: given}, given},
		{"workflow_run", githubapp.WorkflowRunEvent{UpdatedAt: given}, given},
		{"no time in the payload", githubapp.PullRequestEvent{}, received},
	} {
		if got := Happened(time.Time{}, tc.event, received); !got.Equal(tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
		if got := Happened(first, tc.event, received); !got.Equal(first) {
			t.Errorf("%s, sent again: %v, want the first attempt %v", tc.name, got, first)
		}
	}
}

func TestFinishedChecks(t *testing.T) {
	repo := githubapp.RepoRef{ID: 100, Owner: "acme", Name: "api"}
	run := func(action, conclusion string) FinishedCheck {
		return CheckRun(githubapp.CheckRunEvent{Action: action, InstallationID: 7, Repository: repo, HeadSHA: "aaa", Name: "lint", Conclusion: conclusion})
	}
	status := func(state string) FinishedCheck {
		return Status(githubapp.StatusEvent{InstallationID: 7, Repository: repo, SHA: "aaa", Context: "lint", State: state})
	}
	for _, tc := range []struct {
		name             string
		got              FinishedCheck
		finished, failed bool
	}{
		{"created", run("created", ""), false, false},
		{"success", run("completed", "success"), true, false},
		{"cancelled", run("completed", "cancelled"), true, false},
		{"failure", run("completed", "failure"), true, true},
		{"timed out", run("completed", "timed_out"), true, true},
		{"failed to start", run("completed", "startup_failure"), true, true},
		{"status pending", status("pending"), false, false},
		{"status success", status("success"), true, false},
		{"status failure", status("failure"), true, true},
		{"status error", status("error"), true, true},
	} {
		want := FinishedCheck{Installation: 7, Repository: 100, SHA: "aaa", Name: "lint", Finished: tc.finished, Failed: tc.failed}
		if tc.got != want {
			t.Errorf("%s: %+v, want %+v", tc.name, tc.got, want)
		}
	}
}

func TestCheckCounts(t *testing.T) {
	author := newBench(t).in.Author
	failed := FinishedCheck{Installation: 7, Repository: 100, SHA: "aaa", Name: "lint", Finished: true, Failed: true}
	passed := failed
	passed.Failed = false
	pr := *recorded(nil)
	has := *recorded(func(pr *records.PullRequest) {
		pr.Checks = records.HeadChecks{Head: "aaa", Failed: []records.FailedCheck{{Name: "lint"}}}
	})
	filtered, unticked, off := author, author, author
	filtered.Repo.Filters.RequireLabels = []string{"backend"}
	unticked.Repo.Boxes = map[records.DeliveryName]records.Boxes{slack: {settings.ChecksFailed: false}}
	off.Repo.State = records.RepoIgnored
	for _, tc := range []struct {
		name   string
		check  FinishedCheck
		pr     records.PullRequest
		author Author
		want   bool
	}{
		{"failed", failed, pr, author, true},
		{"failed, and the record has it", failed, has, author, true},
		{"failed, with labels left to the pass", failed, pr, filtered, true},
		{"failed, not ticked", failed, pr, unticked, false},
		{"failed, not subscribed", failed, pr, off, false},
		{"failed, not linked", failed, pr, Author{}, false},
		{"failed, a deleted author", failed, *recorded(func(pr *records.PullRequest) { pr.AuthorID = 0 }), author, false},
		{"failed after the merge", failed, *recorded(func(pr *records.PullRequest) { pr.State = records.PRMerged }), author, false},
		{"failed on another commit than the head", failed, *recorded(func(pr *records.PullRequest) { pr.HeadSHA = "bbb" }), author, false},
		{"passed", passed, pr, author, false},
		{"passed on a re-run", passed, has, author, true},
		{"passed on a re-run, no longer ticked", passed, has, unticked, true},
		{"another check passed", FinishedCheck{Installation: 7, Repository: 100, SHA: "aaa", Name: "test", Finished: true}, has, author, false},
		{"passed on another commit", FinishedCheck{Installation: 7, Repository: 100, SHA: "bbb", Name: "lint", Finished: true}, has, author, false},
	} {
		if got := CheckCounts(tc.check, tc.pr, tc.author); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A pull request can be opened on a commit whose checks have failed already, or be
// pushed to one or opened again on it. The pass tells of them then, as of the time of
// that change.
func TestACheckThatFailedBeforeThePullRequestHadItsCommit(t *testing.T) {
	const told = "U1 checks_failed aaa"
	failing := checked(waiting(), "lint")
	b := newBench(t)
	b.steps([]step{
		{name: "opened", gh: failing, want: []string{told}},
		{name: "pushed", gh: pushed("bbb", waiting())},
		{name: "pushed back", gh: failing, want: []string{told}},
	})
	if e := b.last.Record.Owed[0]; !e.Happened.Equal(b.in.Happened) {
		t.Errorf("the entry happened at %v, want %v", e.Happened, b.in.Happened)
	}
	b = newBench(t)
	b.steps([]step{
		{name: "opened", gh: waiting()},
		{name: "closed", gh: closedPR(waiting(), closedAt)},
		{name: "fails while it is closed", gh: closedPR(failing, closedAt)},
		{name: "reopened", gh: failing, want: []string{told}},
	})
}

func TestRunCounts(t *testing.T) {
	run := records.FailedRun{ID: 77, Commit: "mmm"}
	for _, tc := range []struct {
		name  string
		state records.PRState
		merge string
		want  bool
	}{
		{"on the merge", records.PRMerged, "mmm", true},
		{"on another commit", records.PRMerged, "nnn", false},
		{"on the merge, whose record does not say so yet", records.PROpen, "", false},
		{"on the merge commit of one that is open", records.PROpen, "mmm", false},
	} {
		pr := *recorded(func(pr *records.PullRequest) { pr.State, pr.MergeSHA = tc.state, tc.merge })
		if got := RunCounts(run, pr); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestARunThatFailsAfterItsMerge(t *testing.T) {
	b := newBench(t)
	happened := closedAt.Add(time.Minute)
	e := githubapp.WorkflowRunEvent{Action: "completed", InstallationID: 7, Repository: githubapp.RepoRef{ID: 100}, RunID: 77, Name: "Deploy",
		HeadSHA: "mmm", HeadBranch: "main", Conclusion: "failure", StartedAt: closedAt, URL: "https://ci/77"}
	if !RunFailed(e) {
		t.Fatal("the run has not failed")
	}
	b.steps([]step{{name: "opened", gh: waiting()}})
	run := RunOf(e)

	gh := mergedPR(waiting())
	b.pass(&gh, nil)
	if b.last.Merge != run.Commit {
		t.Fatalf("the pass writes a pointer for %q, want %q", b.last.Merge, run.Commit)
	}
	if !RunCounts(run, *b.record()) {
		t.Fatal("the run calls for no pass")
	}
	got := b.pass(nil, func(in *Input) { in.Run, in.Happened = &run, happened })
	if want := []string{"U1 workflow_failed run/77"}; !slices.Equal(got, want) {
		t.Errorf("queued %q, want %q", got, want)
	}
	if e := b.last.Record.Owed[0]; e.Run != 77 || !e.Happened.Equal(happened) {
		t.Errorf("the entry is about the run %d at %v, want 77 at %v", e.Run, e.Happened, happened)
	}
	want := []records.FailedRun{{ID: 77, Workflow: "Deploy", Branch: "main", Commit: "mmm", URL: "https://ci/77"}}
	if got := b.record().Runs; !reflect.DeepEqual(got, want) {
		t.Errorf("runs %+v, want %+v", got, want)
	}
}

func TestRunFailed(t *testing.T) {
	for _, tc := range []struct {
		action, conclusion string
		want               bool
	}{
		{"completed", "failure", true}, {"completed", "timed_out", true}, {"completed", "startup_failure", true},
		{"completed", "success", false}, {"completed", "cancelled", false}, {"completed", "skipped", false}, {"requested", "failure", false},
	} {
		if got := RunFailed(githubapp.WorkflowRunEvent{Action: tc.action, Conclusion: tc.conclusion}); got != tc.want {
			t.Errorf("%s, %s: %v, want %v", tc.action, tc.conclusion, got, tc.want)
		}
	}
}
