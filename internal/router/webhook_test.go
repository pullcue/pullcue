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

// A check fails before the push it ran on is seen, and is told when it is.
func TestACheckThatFailsBeforeItsPullRequest(t *testing.T) {
	b := newBench(t)
	happened := start.Add(-time.Hour)
	c := CheckRun(githubapp.CheckRunEvent{Action: "completed", InstallationID: 7, Repository: githubapp.RepoRef{ID: 100},
		HeadSHA: "aaa", Name: "lint", Conclusion: "failure"})
	kept := KeepCheck(c, happened)
	if want := (records.Unmatched{Installation: 7, Repository: 100, Commit: "aaa", Happened: happened}); kept != want {
		t.Fatalf("kept %+v, want %+v", kept, want)
	}

	b.steps([]step{{name: "opened", gh: waiting()}})
	if b.last.Head != kept.Commit {
		t.Fatalf("the pass writes a pointer for %q, want %q", b.last.Head, kept.Commit)
	}
	if !KeptCounts(kept, *b.record(), b.in.Author) {
		t.Fatal("the kept check calls for no pass")
	}
	b.steps([]step{{name: "the kept check", gh: checked(waiting(), "lint"), want: []string{"U1 checks_failed aaa"},
		change: func(in *Input) { in.Happened, in.Kept = kept.Happened, true }}})
	if got := b.last.Record.Owed[0].Happened; !got.Equal(happened) {
		t.Errorf("the entry happened at %v, want %v", got, happened)
	}
}

// A record names the commits whose kept failures are still to be looked up, so
// that a pass which stops after its save leaves the lookup to the next.
func TestTheCommitsToLookUp(t *testing.T) {
	b := newBench(t)
	pending := func(name string, want ...string) {
		t.Helper()
		if got := b.last.Look; !slices.Equal(got, want) {
			t.Errorf("%s: the pass looks up %q, want %q", name, got, want)
		}
		if got := b.record().Look; !slices.Equal(got, want) {
			t.Errorf("%s: %q still to be looked up, want %q", name, got, want)
		}
	}
	gh := waiting()
	b.pass(&gh, nil)
	pending("opened", "aaa")
	b.pass(&gh, nil)
	pending("the same again", "aaa")
	gh = labelled(checked(waiting(), "lint"), "x")
	b.pass(&gh, nil)
	pending("another change", "aaa")
	gh = pushed("bbb", waiting())
	b.pass(&gh, nil)
	pending("a push", "bbb")
	gh = mergedPR(gh)
	b.pass(&gh, nil)
	pending("merged", "bbb", "mmm")
	b.pass(nil, func(in *Input) {
		in.Run = &records.FailedRun{ID: 77, Branch: "main", Commit: "mmm", StartedAt: closedAt}
	})
	pending("a workflow run", "bbb", "mmm")

	gh.MergeSHA = ""
	b.pass(&gh, nil)
	pending("read with no merge commit", "bbb", "mmm")

	b = newBench(t)
	gh = mergedPR(pushed("mmm", waiting()))
	b.pass(&gh, nil)
	pending("a merge commit that is the head as well", "mmm")
}

// A pass that handles a kept failure leaves the lookup to the pass that found it,
// and adds to it if it finds a new head itself.
func TestAKeptFailureLeavesTheLookupAlone(t *testing.T) {
	b := newBench(t)
	kept := func(in *Input) { in.Kept = true }
	for _, s := range []struct {
		name string
		gh   githubapp.PullRequest
		kept bool
		want []string
	}{
		{"opened", waiting(), false, []string{"aaa"}},
		{"the kept check", checked(waiting(), "lint"), true, []string{"aaa"}},
		{"the kept check, after a push", pushed("bbb", checked(waiting(), "lint")), true, []string{"bbb"}},
	} {
		change := func(*Input) {}
		if s.kept {
			change = kept
		}
		b.pass(&s.gh, change)
		if got := b.record().Look; !slices.Equal(got, s.want) {
			t.Errorf("%s: %q still to be looked up, want %q", s.name, got, s.want)
		}
		if looks := len(b.last.Look) > 0; looks == s.kept {
			t.Errorf("%s: the pass looks up %q", s.name, b.last.Look)
		}
	}
	// The pass that looked up the first head finishes, and the push is left.
	done, save := Queued(*b.record(), []string{"aaa"})
	if save || !slices.Equal(done.Look, []string{"bbb"}) {
		t.Errorf("save %v with %q still to be looked up, want no save and the push", save, done.Look)
	}
}

func TestFinishingAPass(t *testing.T) {
	owed := []records.Entry{{Event: records.EventMerged}}
	for _, tc := range []struct {
		name        string
		owed        []records.Entry
		look, given []string
		left        []string
		save        bool
	}{
		{name: "nothing to do"},
		{name: "owed alone", owed: owed, save: true},
		{name: "a commit looked up", look: []string{"aaa"}, given: []string{"aaa"}, save: true},
		{name: "a commit still to be handled", owed: owed, look: []string{"aaa"}, left: []string{"aaa"}, save: true},
		{name: "one of two", look: []string{"aaa", "mmm"}, given: []string{"aaa"}, left: []string{"mmm"}, save: true},
		{name: "one of two, with entries owed", owed: owed, look: []string{"aaa", "mmm"}, given: []string{"aaa"}, left: []string{"mmm"}, save: true},
		{name: "a commit that another pass has cleared", look: []string{"mmm"}, given: []string{"aaa"}, left: []string{"mmm"}},
	} {
		got, save := Queued(records.PullRequest{Ref: ref, Owed: tc.owed, Look: tc.look}, tc.given)
		if save != tc.save || len(got.Owed) != 0 || !slices.Equal(got.Look, tc.left) {
			t.Errorf("%s: Queued gives %+v, save %v", tc.name, got, save)
		}
	}
}

func TestKeptCounts(t *testing.T) {
	author := newBench(t).in.Author
	check := records.Unmatched{Installation: 7, Repository: 100, Commit: "aaa"}
	run := records.Unmatched{Installation: 7, Repository: 100, Commit: "mmm", Run: &records.FailedRun{ID: 77, Commit: "mmm"}}
	own := records.Unmatched{Installation: 7, Repository: 100, Commit: "aaa", Run: &records.FailedRun{ID: 77, Commit: "aaa"}}
	pr := *recorded(nil)
	merged := *recorded(func(pr *records.PullRequest) { pr.State, pr.MergeSHA = records.PRMerged, "mmm" })
	for _, tc := range []struct {
		name   string
		kept   records.Unmatched
		pr     records.PullRequest
		author Author
		want   bool
	}{
		{"a check", check, pr, author, true},
		{"a check nobody asked for", check, pr, Author{}, false},
		{"a check, pushed since", check, *recorded(func(pr *records.PullRequest) { pr.HeadSHA = "bbb" }), author, false},
		{"a check, merged since", check, merged, author, false},
		{"a run on the merge", run, merged, author, true},
		{"a run on the merge, whose record does not say so yet", run, pr, author, false},
		{"a run on the merge commit of one that is open", run, *recorded(func(pr *records.PullRequest) { pr.MergeSHA = "mmm" }), author, false},
		{"a run on the head", own, pr, author, false},
		{"a run on the head, merged since", own, merged, author, false},
	} {
		if got := KeptCounts(tc.kept, tc.pr, tc.author); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestARunThatFailsBeforeItsMerge(t *testing.T) {
	b := newBench(t)
	happened := closedAt.Add(time.Minute)
	e := githubapp.WorkflowRunEvent{Action: "completed", InstallationID: 7, Repository: githubapp.RepoRef{ID: 100}, RunID: 77, Name: "Deploy",
		HeadSHA: "mmm", HeadBranch: "main", Conclusion: "failure", StartedAt: closedAt, URL: "https://ci/77"}
	if !RunFailed(e) {
		t.Fatal("the run has not failed")
	}
	b.steps([]step{{name: "opened", gh: waiting()}})
	run := RunOf(e)
	kept := KeepRun(7, 100, run, happened)

	gh := mergedPR(waiting())
	b.pass(&gh, nil)
	if b.last.Merge != kept.Commit {
		t.Fatalf("the pass writes a pointer for %q, want %q", b.last.Merge, kept.Commit)
	}
	if !KeptCounts(kept, *b.record(), b.in.Author) {
		t.Fatal("the kept run calls for no pass")
	}
	got := b.pass(nil, func(in *Input) { in.Run, in.Happened, in.Kept = kept.Run, kept.Happened, true })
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
