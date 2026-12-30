// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// runPages serves pages of the runs on a commit of pullcue/outage-test, and counts the
// calls.
func runPages(f *fakeGitHub, sha string, pages ...string) *int {
	calls := 0
	f.handle("GET /repos/pullcue/outage-test/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		calls++
		q := r.URL.Query()
		if q.Get("head_sha") != sha || q.Get("per_page") != "100" {
			f.t.Errorf("asked with %s", r.URL.RawQuery)
		}
		n, err := strconv.Atoi(q.Get("page"))
		if err != nil {
			n = 1
		}
		if n < len(pages) {
			// GitHub names the repository by its ID here.
			w.Header().Set("Link", fmt.Sprintf(`<%s/repositories/1516768902/actions/runs?head_sha=%s&per_page=100&page=%d>; rel="next", <%s/x>; rel="last"`, f.srv.URL, sha, n+1, f.srv.URL))
		}
		_, _ = io.WriteString(w, pages[n-1])
	})
	f.handle("GET /repositories/1516768902/actions/runs", f.routes["GET /repos/pullcue/outage-test/actions/runs"])
	return &calls
}

func finishedRuns(f *fakeGitHub, sha string) ([]WorkflowRunEvent, bool, error) {
	runs, ok, err := f.app().Client(sandboxInstallation).FinishedRuns(context.Background(), "pullcue", "outage-test", sha, "")
	return runs.Runs, ok, err
}

// The list gives a run as its webhook did. Both were recorded for the same run.
func TestFinishedRunIsAsItsWebhook(t *testing.T) {
	f := newFake(t)
	runPages(f, mergeCommitRun.HeadSHA, apiFixture(t, "workflow_runs.merge_commit.json"))
	runs, ok, err := finishedRuns(f, mergeCommitRun.HeadSHA)
	if err != nil || !ok || !reflect.DeepEqual(runs, []WorkflowRunEvent{mergeCommitRun}) {
		t.Errorf("runs %+v, ok %v, err %v; want %+v", runs, ok, err, mergeCommitRun)
	}
}

func TestFinishedRunsPages(t *testing.T) {
	const sha = "450a0958d197427425f04d24a22e35eb68ea5977"
	f := newFake(t)
	calls := runPages(f, sha, apiFixture(t, "workflow_runs.page1.json"), apiFixture(t, "workflow_runs.page2.json"))
	runs, ok, err := finishedRuns(f, sha)
	if err != nil || !ok || len(runs) != 2 || *calls != 2 {
		t.Fatalf("runs %+v in %d calls, ok %v, err %v", runs, *calls, ok, err)
	}
	for i, name := range []string{"ci", "build"} {
		if r := runs[i]; r.Name != name || r.HeadSHA != sha || r.HeadBranch != "v-10" || r.Conclusion != "success" {
			t.Errorf("run %d: %+v", i, r)
		}
	}

	// A commit with several hundred runs.
	page := func(first, n int) string {
		var runs []string
		for i := range n {
			runs = append(runs, fmt.Sprintf(`{"id":%d,"status":"completed","conclusion":"failure"}`, first+i))
		}
		return `{"workflow_runs":[` + strings.Join(runs, ",") + `]}`
	}
	f = newFake(t)
	calls = runPages(f, sha, page(1, 100), page(101, 100), page(201, 50))
	runs, ok, err = finishedRuns(f, sha)
	if err != nil || !ok || len(runs) != 250 || runs[249].RunID != 250 || *calls != 3 {
		t.Errorf("%d runs in %d calls, ok %v, err %v", len(runs), *calls, ok, err)
	}

	// Part of a list is not taken for all of it.
	f = newFake(t)
	runPages(f, sha, page(1, 100), `{"workflow_runs":`)
	if runs, ok, err := finishedRuns(f, sha); err == nil || ok || runs != nil {
		t.Errorf("a second page that fails: %d runs, ok %v, err %v", len(runs), ok, err)
	}
}

// GitHub says that a list is the same as the one that an ETag came with, and does not
// send it again.
func TestFinishedRunsNotModified(t *testing.T) {
	const run = `{"workflow_runs":[{"id":%d,"status":%q,"conclusion":"failure"}]}`
	f := newFake(t)
	body, tag := fmt.Sprintf(run, 1, "completed"), `W/"one"`
	var sent []string
	f.handle("GET /repos/pullcue/outage-test/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Header.Get("If-None-Match"))
		w.Header().Set("ETag", tag)
		if r.Header.Get("If-None-Match") == tag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, body)
	})
	a := f.app()
	var calls []string
	a.Observe = func(operation, outcome string, _ time.Duration) { calls = append(calls, operation+" "+outcome) }
	ask := func(etag string) FinishedRuns {
		t.Helper()
		runs, ok, err := a.Client(sandboxInstallation).FinishedRuns(context.Background(), "pullcue", "outage-test", "abc", etag)
		if err != nil || !ok {
			t.Fatalf("ok %v, err %v", ok, err)
		}
		return runs
	}
	if got := ask(""); got.NotModified || got.ETag != `W/"one"` || len(got.Runs) != 1 {
		t.Errorf("the first call: %+v", got)
	}
	if got := ask(`W/"one"`); !got.NotModified || got.ETag != `W/"one"` || len(got.Runs) != 0 {
		t.Errorf("nothing has changed: %+v", got)
	}
	body, tag = fmt.Sprintf(run, 2, "completed"), `W/"two"`
	if got := ask(`W/"one"`); got.NotModified || got.ETag != `W/"two"` || len(got.Runs) != 1 || got.Runs[0].RunID != 2 {
		t.Errorf("another run: %+v", got)
	}
	// One that is still going leads to an ETag too, and its end to another answer.
	body, tag = fmt.Sprintf(run, 3, "in_progress"), `W/"three"`
	if got := ask(`W/"two"`); got.NotModified || got.ETag != `W/"three"` || len(got.Runs) != 0 {
		t.Errorf("a run that is going: %+v", got)
	}
	if want := []string{"", `W/"one"`, `W/"one"`, `W/"two"`}; !slices.Equal(sent, want) {
		t.Errorf("If-None-Match %q, want %q", sent, want)
	}
	// A call that needs no answer has succeeded.
	if want := []string{"create_installation_token ok", "list_workflow_runs ok", "list_workflow_runs ok", "list_workflow_runs ok", "list_workflow_runs ok"}; !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}

	// GitHub has no reason to say so when it was given no ETag.
	f.handle("GET /repos/pullcue/outage-test/actions/runs", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotModified) })
	if runs, ok, err := finishedRuns(f, "abc"); err == nil || ok || runs != nil {
		t.Errorf("not modified, without an ETag: %+v, ok %v, err %v", runs, ok, err)
	}
}

// The ETag of the first page says nothing of the others, so there is none for a list of
// several, and only the first is asked for with one.
func TestFinishedRunsNoETagForSeveralPages(t *testing.T) {
	f := newFake(t)
	calls := runPages(f, "abc", `{"workflow_runs":[{"id":1,"status":"completed"}]}`, `{"workflow_runs":[{"id":2,"status":"completed"}]}`)
	serve := f.routes["GET /repos/pullcue/outage-test/actions/runs"]
	var sent []string
	tagged := func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Header.Get("If-None-Match"))
		w.Header().Set("ETag", fmt.Sprintf(`"page %d"`, len(sent)))
		serve(w, r)
	}
	f.handle("GET /repos/pullcue/outage-test/actions/runs", tagged)
	f.handle("GET /repositories/1516768902/actions/runs", tagged)
	runs, ok, err := f.app().Client(sandboxInstallation).FinishedRuns(context.Background(), "pullcue", "outage-test", "abc", `"from when there was one page"`)
	if err != nil || !ok || runs.NotModified || len(runs.Runs) != 2 || *calls != 2 || runs.ETag != "" {
		t.Errorf("%+v in %d calls, ok %v, err %v; want both runs and no ETag", runs, *calls, ok, err)
	}
	if want := []string{`"from when there was one page"`, ""}; !slices.Equal(sent, want) {
		t.Errorf("If-None-Match %q, want %q", sent, want)
	}
}

// A run that is still going, or has been run again and is going, has no conclusion.
// GitHub can also leave out its workflow's name and its branch.
func TestFinishedRunsLeavesOutThoseGoing(t *testing.T) {
	f := newFake(t)
	runPages(f, "abc", `{"total_count":5,"workflow_runs":[
		{"id":1,"status":"in_progress","conclusion":null,"run_attempt":2},{"id":2,"status":"queued","conclusion":null},
		{"id":3,"status":"waiting","conclusion":null},{"id":4,"status":null,"conclusion":null},
		{"id":5,"name":null,"head_branch":null,"status":"completed","conclusion":"timed_out","run_attempt":2,"created_at":"2026-12-28T23:03:51Z","run_started_at":"2026-12-28T23:09:31Z"}]}`)
	runs, ok, err := finishedRuns(f, "abc")
	if err != nil || !ok || len(runs) != 1 || runs[0].RunID != 5 || runs[0].Action != "completed" || runs[0].Conclusion != "timed_out" {
		t.Fatalf("runs %+v, ok %v, err %v", runs, ok, err)
	}
	// The start of the last attempt, as in a webhook.
	if got := runs[0].StartedAt.Format("15:04:05"); got != "23:09:31" {
		t.Errorf("started at %s", got)
	}

	runPages(f, "abc", `{"total_count":0,"workflow_runs":[]}`)
	if runs, ok, err := finishedRuns(f, "abc"); err != nil || !ok || len(runs) != 0 {
		t.Errorf("none: %+v, ok %v, err %v", runs, ok, err)
	}
}

func TestFinishedRunsRefused(t *testing.T) {
	for _, tt := range []struct {
		name    string
		status  int
		message string
		failed  bool
		limited bool
		// denied is whether the permission is what is missing.
		denied bool
	}{
		{"no such repository", 404, "Not Found", false, false, false},
		{"no permission to read Actions", 403, "Resource not accessible by integration", true, false, true},
		{"a rate limit", 403, "API rate limit exceeded for installation ID 7.", true, true, false},
		{"suspended", 403, "This installation has been suspended", true, false, false},
		{"an allow list of addresses", 403, "Although you appear to have the correct authorization credentials, the organization has an IP allow list enabled", true, false, false},
		{"GitHub fails", 502, "Server Error", true, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.handle("GET /repos/pullcue/outage-test/actions/runs", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = fmt.Fprintf(w, `{"message":%q}`, tt.message)
			})
			runs, ok, err := finishedRuns(f, "abc")
			if ok || runs != nil || (err != nil) != tt.failed || IsRateLimited(err) != tt.limited || errors.Is(err, ErrNoPermission) != tt.denied {
				t.Errorf("runs %+v, ok %v, err %v", runs, ok, err)
			}
		})
	}
}
