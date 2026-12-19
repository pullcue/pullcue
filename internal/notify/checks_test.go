package notify

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
)

var (
	repoRef        = githubapp.RepoRef{ID: 100, Owner: "acme", Name: "api"}
	requiredFailed = githubapp.Check{Name: "required", Result: "FAILURE", Required: true, URL: "https://github.com/acme/api/runs/1"}
	optionalFailed = githubapp.Check{Name: "optional", Result: "FAILURE", URL: "https://github.com/acme/api/runs/2"}
	buildPassed    = githubapp.Check{Name: "build", Result: "SUCCESS", Required: true, URL: "https://github.com/acme/api/runs/3"}
	statusError    = githubapp.Check{Name: "test/status", Result: "ERROR", URL: "https://ci.example.com/1"}
)

// failedOn is a failed check run on a commit, as its webhook reports it.
func failedOn(sha string) FinishedCheck {
	return CheckRun(githubapp.CheckRunEvent{
		Action: "completed", InstallationID: 7, Repository: repoRef, HeadSHA: sha, Name: "required", Conclusion: "failure",
	})
}

// withChecks is the open pull request with these checks on its head.
func withChecks(checks ...githubapp.Check) githubapp.PullRequest {
	pr := open()
	pr.Checks = checks
	return pr
}

// check hands the engine a finished check, with GitHub answering pr.
func (e *env) check(t *testing.T, pr githubapp.PullRequest, c FinishedCheck) {
	t.Helper()
	e.gh.set(pr)
	if err := e.engine.CheckFinished(ctx, c); err != nil {
		t.Fatalf("CheckFinished: %v", err)
	}
}

func (e *env) edits() []string {
	var out []string
	for _, c := range e.chat.CallsOf(chattest.OpEdit) {
		out = append(out, c.Message.PlainText())
	}
	return out
}

func allChecks(r *records.PersonRepo) { r.Filters.RequiredChecksOnly = false }

const (
	prLineText  = "acme/api #5  Add rate limiting"
	prCardText  = "\nacme/api\nAdd rate limiting" // a DM's card below its title
	failedText  = "\nThe following checks failed:"
	requiredDM  = "Required checks failed on PR 5" + prCardText + failedText + "\n• required: failed"
	optionalDM  = "Checks failed on PR 5" + prCardText + failedText + "\n• optional: failed"
	bothDM      = "Required checks failed on PR 5" + prCardText + failedText + "\n• required: failed\n• optional: failed"
	requiredKey = "sent/7/100/5/dm/checks/aaa"
)

func TestFailedRequiredCheckSendsOneDM(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.check(t, withChecks(buildPassed, requiredFailed, optionalFailed), failedOn("aaa"))

	calls := e.chat.CallsOf(chattest.OpDM)
	if len(calls) != 1 || calls[0].User != author {
		t.Fatalf("DMs = %+v, want one to the author", calls)
	}
	if got := calls[0].Message.PlainText(); got != requiredDM {
		t.Errorf("DM =\n%s\nwant\n%s", got, requiredDM)
	}
	if got := calls[0].Message.Card.Body[2][1]; got.URL != requiredFailed.URL {
		t.Errorf("the check links to %q, want its page", got.URL)
	}
	s, found, err := e.db.Sent(ctx, records.ChecksDM(ref, "aaa"))
	if err != nil || !found {
		t.Fatalf("sent record: found %v, err %v", found, err)
	}
	if s.Ref != calls[0].Ref || !slices.Equal(s.Checks, []string{"required"}) {
		t.Errorf("sent record = %+v, want the DM's ref and the check it lists", s)
	}
	if got := e.keys(t, "sent/"); !slices.Equal(got, []string{requiredKey}) {
		t.Errorf("sent records = %q", got)
	}
}

func TestFailedOptionalCheck(t *testing.T) {
	for _, tc := range []struct {
		name string
		subs func(*records.PersonRepo)
		want []string
	}{
		{"required only", func(*records.PersonRepo) {}, nil},
		{"all checks", allChecks, []string{optionalDM}},
		{"checks failed off", func(r *records.PersonRepo) {
			setBox(r, settings.ChecksFailed, false)
			r.Filters.RequiredChecksOnly = false
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.choose(t, tc.subs)
			e.deliver(t, open())
			e.check(t, withChecks(buildPassed, optionalFailed), failedOn("aaa"))
			if got := e.dms(); !slices.Equal(got, tc.want) {
				t.Errorf("DMs = %q, want %q", got, tc.want)
			}
			if tc.want == nil {
				if got := e.keys(t, "sent/"); len(got) != 0 {
					t.Errorf("sent records = %q, want none claimed", got)
				}
			}
		})
	}
}

func TestFailedCheckWithNoDM(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *env)
		pr    githubapp.PullRequest
	}{
		{"offered", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.State = records.RepoOffered })
		}, withChecks(requiredFailed)},
		{"declined", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.State = records.RepoIgnored })
		}, withChecks(requiredFailed)},
		{"a required label missing", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.Filters.RequireLabels = []string{"frontend"} })
		}, withChecks(requiredFailed)},
		{"a skip label, read from GitHub", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.Filters.ExcludeLabels = []string{"wontfix"} })
		}, func() githubapp.PullRequest {
			pr := withChecks(requiredFailed)
			pr.Labels = []string{"WontFix"}
			return pr
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.deliver(t, open())
			tc.setup(t, e)
			e.check(t, tc.pr, failedOn("aaa"))
			if got := e.dms(); len(got) != 0 {
				t.Errorf("DMs = %q, want none", got)
			}
			if got := e.keys(t, "sent/"); len(got) != 0 {
				t.Errorf("sent records = %q, want none claimed", got)
			}
		})
	}
}

// The labels GitHub gives now decide, not those in the record.
func TestFailedCheckWithARequiredLabelAddedSince(t *testing.T) {
	e := newEnv(t)
	e.choose(t, func(r *records.PersonRepo) { r.Filters.RequireLabels = []string{"frontend"} })
	e.deliver(t, open())
	pr := withChecks(requiredFailed)
	pr.Labels = []string{"frontend"}
	e.check(t, pr, failedOn("aaa"))
	if got := e.dms(); !slices.Equal(got, []string{requiredDM}) {
		t.Errorf("DMs = %q, want the checks failed DM", got)
	}
}

func TestUnsubscribedAuthorCostsNoGitHubCall(t *testing.T) {
	e := newEnv(t)
	e.choose(t, func(r *records.PersonRepo) { setBox(r, settings.ChecksFailed, false) })
	e.deliver(t, open())
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	if _, checkReads := e.gh.counts(); checkReads != 0 {
		t.Errorf("%d reads of the checks, want none", checkReads)
	}
}

func TestASecondFailureEditsTheDM(t *testing.T) {
	e := newEnv(t)
	e.choose(t, allChecks)
	e.deliver(t, open())
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))

	if got := e.dms(); !slices.Equal(got, []string{requiredDM}) {
		t.Errorf("DMs = %q, want only the first", got)
	}
	edits := e.chat.CallsOf(chattest.OpEdit)
	if len(edits) != 1 {
		t.Fatalf("%d edits, want 1", len(edits))
	}
	dm := e.chat.CallsOf(chattest.OpDM)[0]
	if edits[0].Ref != dm.Ref {
		t.Errorf("edited %q, want the DM %q", edits[0].Ref, dm.Ref)
	}
	if m, _ := e.chat.Message(dm.Ref); m.PlainText() != bothDM {
		t.Errorf("DM now =\n%s\nwant\n%s", m.PlainText(), bothDM)
	}
	s, _, _ := e.db.Sent(ctx, records.ChecksDM(ref, "aaa"))
	if !slices.Equal(s.Checks, []string{"required", "optional"}) {
		t.Errorf("listed checks = %q, want both", s.Checks)
	}

	// The second failure's webhook again, and the first's: nothing new.
	e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))
	e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))
	if got := len(e.chat.Calls()); got != 2 {
		t.Errorf("%d calls after repeats, want the DM and one edit", got)
	}
}

func TestTheSameFailureTwiceSendsOnce(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	if got := e.dms(); !slices.Equal(got, []string{requiredDM}) {
		t.Errorf("DMs = %q, want one", got)
	}
	if got := e.edits(); len(got) != 0 {
		t.Errorf("edits = %q, want none", got)
	}
}

func TestFailuresAtOnceSendOnce(t *testing.T) {
	e := newEnv(t)
	e.choose(t, allChecks)
	e.deliver(t, open())
	e.gh.set(withChecks(requiredFailed, optionalFailed))

	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() { errs <- e.engine.CheckFinished(ctx, failedOn("aaa")) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		// A webhook that finds the DM still being sent after its wait fails,
		// and GitHub sends it again. That is allowed; a second DM is not.
		if err != nil && !strings.Contains(err.Error(), "still being sent") {
			t.Errorf("CheckFinished: %v", err)
		}
	}
	e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))
	if got := e.dms(); !slices.Equal(got, []string{bothDM}) {
		t.Errorf("DMs = %q, want one", got)
	}
	if got := e.edits(); len(got) != 0 {
		t.Errorf("edits = %q, want none", got)
	}
}

func TestNoChecksDM(t *testing.T) {
	merged := withChecks(requiredFailed)
	merged.State = githubapp.PRMerged
	merged.MergeSHA, merged.MergedAt, merged.ClosedAt = "mmm", closedAt, closedAt

	for _, tc := range []struct {
		name string
		// setup runs after the pull request has been seen open with head aaa.
		setup func(t *testing.T, e *env)
		// pr is what GitHub answers when the check finishes.
		pr    githubapp.PullRequest
		check FinishedCheck
		// read is whether the checks should have been read.
		read bool
	}{
		{"a check that passed", nil, withChecks(requiredFailed), CheckRun(githubapp.CheckRunEvent{
			Action: "completed", InstallationID: 7, Repository: repoRef, HeadSHA: "aaa", Conclusion: "success",
		}), false},
		{"a failure on an old commit after a push", func(t *testing.T, e *env) {
			pushed := open()
			pushed.HeadSHA = "bbb"
			e.deliver(t, pushed)
		}, func() githubapp.PullRequest {
			pr := withChecks(requiredFailed)
			pr.HeadSHA = "bbb"
			return pr
		}(), failedOn("aaa"), false},
		{"a commit that is no pull request's head", nil, withChecks(requiredFailed), failedOn("ccc"), false},
		{"pushed since, and the push not yet seen", nil, func() githubapp.PullRequest {
			pr := withChecks(requiredFailed)
			pr.HeadSHA = "bbb"
			return pr
		}(), failedOn("aaa"), true},
		{"a failure that has since passed on a re-run", nil, withChecks(githubapp.Check{Name: "required", Result: "SUCCESS", Required: true}), failedOn("aaa"), true},
		{"merged, as the record says", func(t *testing.T, e *env) { e.deliver(t, merged) }, merged, failedOn("aaa"), false},
		{"merged since the record was saved", nil, merged, failedOn("aaa"), true},
		{"author not linked", func(t *testing.T, e *env) {
			if err := e.db.DeleteLink(ctx, author, 42); err != nil {
				t.Fatal(err)
			}
		}, withChecks(requiredFailed), failedOn("aaa"), false},
		{"another repository under the name", nil, func() githubapp.PullRequest {
			pr := withChecks(requiredFailed)
			pr.RepositoryID = 999
			return pr
		}(), failedOn("aaa"), true},
		{"a failing status not required", nil, withChecks(statusError), Status(githubapp.StatusEvent{
			InstallationID: 7, Repository: repoRef, SHA: "aaa", Context: "test/status", State: "error",
		}), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.deliver(t, open())
			if tc.setup != nil {
				tc.setup(t, e)
			}
			e.check(t, tc.pr, tc.check)
			if got := e.dms(); len(got) != 0 {
				t.Errorf("DMs = %q, want none", got)
			}
			if got := e.keys(t, "sent/"); len(got) != 0 {
				t.Errorf("sent records = %q, want none claimed", got)
			}
			if _, checkReads := e.gh.counts(); (checkReads > 0) != tc.read {
				t.Errorf("%d reads of the checks, want read %v", checkReads, tc.read)
			}
		})
	}
}

func TestFailedStatusWithAllChecks(t *testing.T) {
	e := newEnv(t)
	e.choose(t, allChecks)
	e.deliver(t, open())
	e.check(t, withChecks(buildPassed, statusError), Status(githubapp.StatusEvent{
		InstallationID: 7, Repository: repoRef, SHA: "aaa", Context: "test/status", State: "error",
	}))
	want := "Checks failed on PR 5" + prCardText + failedText + "\n• test/status: error"
	if got := e.dms(); !slices.Equal(got, []string{want}) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
}

func TestTwoPullRequestsWithTheSameHead(t *testing.T) {
	e := newEnv(t)
	other := open()
	other.Number, other.Title, other.URL, other.BaseBranch = 6, "Same branch, other base", "https://github.com/acme/api/pull/6", "release"
	e.gh.others = map[int]githubapp.PullRequest{6: other}
	e.deliver(t, open())
	e.gh.set(open())
	if err := e.engine.PullRequestChanged(ctx, PR{Ref: records.PRRef{Installation: 7, Repository: 100, Number: 6}, Owner: "acme", Name: "api"}, Hint{}); err != nil {
		t.Fatal(err)
	}
	other.Checks = []githubapp.Check{requiredFailed}
	e.gh.others[6] = other
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))

	want := []string{requiredDM, "Required checks failed on PR 6\nacme/api\nSame branch, other base" + failedText + "\n• required: failed"}
	if got := e.dms(); !slices.Equal(got, want) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
	if got, want := e.keys(t, "sent/"), []string{"sent/7/100/5/dm/checks/aaa", "sent/7/100/6/dm/checks/aaa"}; !slices.Equal(got, want) {
		t.Errorf("sent records = %q, want %q", got, want)
	}
}

func TestEditFailures(t *testing.T) {
	t.Run("permanent", func(t *testing.T) {
		e := newEnv(t)
		e.choose(t, allChecks)
		e.deliver(t, open())
		e.check(t, withChecks(requiredFailed), failedOn("aaa"))
		e.chat.Fail(chattest.ErrPermanent)
		e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))
		e.chat.Fail(nil)

		s, _, _ := e.db.Sent(ctx, records.ChecksDM(ref, "aaa"))
		if !slices.Equal(s.Checks, []string{"required", "optional"}) {
			t.Errorf("listed checks = %q, want the list stored although the edit failed", s.Checks)
		}
		e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))
		if got := e.edits(); len(got) != 0 {
			t.Errorf("edits = %q, want the failed edit not tried again", got)
		}
	})
	t.Run("retryable", func(t *testing.T) {
		e := newEnv(t)
		e.choose(t, allChecks)
		e.deliver(t, open())
		e.check(t, withChecks(requiredFailed), failedOn("aaa"))
		e.chat.Fail(chattest.ErrRetryable)
		e.gh.set(withChecks(requiredFailed, optionalFailed))
		if err := e.engine.CheckFinished(ctx, failedOn("aaa")); !errors.Is(err, chattest.ErrRetryable) {
			t.Fatalf("CheckFinished = %v, want the edit's error", err)
		}
		e.chat.Fail(nil)
		s, _, _ := e.db.Sent(ctx, records.ChecksDM(ref, "aaa"))
		if !slices.Equal(s.Checks, []string{"required"}) {
			t.Errorf("listed checks = %q, want them unchanged after a failed edit", s.Checks)
		}
		e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))
		if got := e.edits(); !slices.Equal(got, []string{bothDM}) {
			t.Errorf("edits = %q, want one on the redelivery", got)
		}
		if got := len(e.dms()); got != 1 {
			t.Errorf("%d DMs, want 1", got)
		}
	})
}

func TestRetryableSendFailureReleasesTheClaim(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.chat.Fail(chattest.ErrRetryable)
	e.gh.set(withChecks(requiredFailed))
	if err := e.engine.CheckFinished(ctx, failedOn("aaa")); !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("CheckFinished = %v, want the send's error", err)
	}
	if got := e.keys(t, "sent/"); len(got) != 0 {
		t.Errorf("sent records = %q, want the claim released", got)
	}
	e.chat.Fail(nil)
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	if got := e.dms(); !slices.Equal(got, []string{requiredDM}) {
		t.Errorf("DMs = %q, want one on the redelivery", got)
	}
}

func TestADMStillBeingSent(t *testing.T) {
	// claimPending claims the DM as another webhook would before sending it.
	claimPending := func(t *testing.T, e *env, at time.Time) records.Sent {
		t.Helper()
		s, claimed, err := e.db.Claim(ctx, records.ChecksDM(ref, "aaa"), at, time.Time{})
		if err != nil || !claimed {
			t.Fatalf("claim: %v, %v", claimed, err)
		}
		return s
	}

	t.Run("sent during the wait", func(t *testing.T) {
		e := newEnv(t)
		e.choose(t, allChecks)
		e.deliver(t, open())
		s := claimPending(t, e, clock.Add(-time.Second))
		e.onWait = func() {
			// The other webhook sends its DM, listing the one check it saw.
			ref, err := e.chat.DM(ctx, author, ChecksFailedMessage(records.PullRequest{}, []githubapp.Check{requiredFailed}))
			if err != nil {
				t.Error(err)
			}
			s.Ref, s.Checks = ref, []string{"required"}
			if _, err := e.db.PutSent(ctx, s); err != nil {
				t.Error(err)
			}
		}
		e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))
		if !slices.Equal(e.waits, []time.Duration{pendingWait}) {
			t.Errorf("waits = %v, want one of %v", e.waits, pendingWait)
		}
		if got := e.edits(); !slices.Equal(got, []string{bothDM}) {
			t.Errorf("edits = %q, want the DM edited to list both", got)
		}
		if got := len(e.dms()); got != 1 {
			t.Errorf("%d DMs, want only the other webhook's", got)
		}
	})
	t.Run("still not sent after the wait", func(t *testing.T) {
		e := newEnv(t)
		e.deliver(t, open())
		claimPending(t, e, clock.Add(-time.Second))
		e.gh.set(withChecks(requiredFailed))
		err := e.engine.CheckFinished(ctx, failedOn("aaa"))
		if err == nil || !strings.Contains(err.Error(), "still being sent") {
			t.Errorf("CheckFinished = %v, want the webhook failed so it comes again", err)
		}
		if len(e.waits) != 1 {
			t.Errorf("waits = %v, want one", e.waits)
		}
		if got := len(e.chat.Calls()); got != 0 {
			t.Errorf("%d chat calls, want none", got)
		}
	})
	t.Run("released during the wait", func(t *testing.T) {
		e := newEnv(t)
		e.deliver(t, open())
		claimPending(t, e, clock.Add(-time.Second))
		e.onWait = func() {
			if err := e.db.Release(ctx, records.ChecksDM(ref, "aaa")); err != nil {
				t.Error(err)
			}
		}
		// The other webhook's send failed; its redelivery sends the DM.
		e.check(t, withChecks(requiredFailed), failedOn("aaa"))
		if got := len(e.chat.Calls()); got != 0 {
			t.Errorf("%d chat calls, want none", got)
		}
	})
	t.Run("claimed more than a minute ago", func(t *testing.T) {
		e := newEnv(t)
		e.deliver(t, open())
		claimPending(t, e, clock.Add(-pendingLost))
		e.check(t, withChecks(requiredFailed), failedOn("aaa"))
		if len(e.waits) != 0 {
			t.Errorf("waits = %v, want none for a lost DM", e.waits)
		}
		if got := len(e.chat.Calls()); got != 0 {
			t.Errorf("%d chat calls, want none", got)
		}
	})
}

func TestAPushStartsAgain(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	pushed := withChecks(requiredFailed)
	pushed.HeadSHA = "bbb"
	e.deliver(t, pushed)
	e.check(t, pushed, failedOn("bbb"))
	if got := e.dms(); !slices.Equal(got, []string{requiredDM, requiredDM}) {
		t.Errorf("DMs = %q, want one per commit", got)
	}
	if got, want := e.keys(t, "sent/"), []string{"sent/7/100/5/dm/checks/aaa", "sent/7/100/5/dm/checks/bbb"}; !slices.Equal(got, want) {
		t.Errorf("sent records = %q, want %q", got, want)
	}
}

func TestFinishedCheckFromWebhooks(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  FinishedCheck
		want bool
	}{
		{"check run failure", CheckRun(githubapp.CheckRunEvent{Action: "completed", Conclusion: "failure"}), true},
		{"check run timed out", CheckRun(githubapp.CheckRunEvent{Action: "completed", Conclusion: "timed_out"}), true},
		{"check run failed to start", CheckRun(githubapp.CheckRunEvent{Action: "completed", Conclusion: "startup_failure"}), true},
		{"check run success", CheckRun(githubapp.CheckRunEvent{Action: "completed", Conclusion: "success"}), false},
		{"check run cancelled", CheckRun(githubapp.CheckRunEvent{Action: "completed", Conclusion: "cancelled"}), false},
		{"check run skipped", CheckRun(githubapp.CheckRunEvent{Action: "completed", Conclusion: "skipped"}), false},
		{"check run created", CheckRun(githubapp.CheckRunEvent{Action: "created"}), false},
		{"check run re-requested", CheckRun(githubapp.CheckRunEvent{Action: "rerequested", Conclusion: "failure"}), false},
		{"status failure", Status(githubapp.StatusEvent{State: "failure"}), true},
		{"status error", Status(githubapp.StatusEvent{State: "error"}), true},
		{"status pending", Status(githubapp.StatusEvent{State: "pending"}), false},
		{"status success", Status(githubapp.StatusEvent{State: "success"}), false},
	} {
		if tc.got.Failed != tc.want {
			t.Errorf("%s: failed = %v, want %v", tc.name, tc.got.Failed, tc.want)
		}
	}
	got := CheckRun(githubapp.CheckRunEvent{Action: "completed", InstallationID: 7, Repository: repoRef, HeadSHA: "aaa", Conclusion: "failure"})
	want := FinishedCheck{Installation: 7, Repository: 100, Owner: "acme", Name: "api", SHA: "aaa", Failed: true}
	if got != want {
		t.Errorf("CheckRun = %+v, want %+v", got, want)
	}
}

func TestAPassedCheckCostsNothing(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	reads, _ := e.gh.counts()
	e.check(t, withChecks(requiredFailed), Status(githubapp.StatusEvent{InstallationID: 7, Repository: repoRef, SHA: "aaa", State: "success"}))
	if after, _ := e.gh.counts(); after != reads {
		t.Errorf("%d GitHub reads for a check that passed, want none", after-reads)
	}
}

var (
	matrixLinux = githubapp.Check{Name: "test (ubuntu-latest, 1.27)", Result: "FAILURE", URL: "https://github.com/acme/api/runs/4"}
	matrixMac   = githubapp.Check{Name: "test (macos-latest, 1.27)", Result: "FAILURE", URL: "https://github.com/acme/api/runs/5"}
)

func TestIgnoredChecks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		subs   func(*records.PersonRepo)
		checks []githubapp.Check
		want   []string
	}{
		{"a matrix ignored by a pattern", func(r *records.PersonRepo) {
			r.Filters.RequiredChecksOnly = false
			r.Filters.IgnoreChecks = []string{"test (*)"}
		}, []githubapp.Check{matrixLinux, matrixMac}, nil},
		{"the only failure ignored", func(r *records.PersonRepo) {
			r.Filters.IgnoreChecks = []string{"REQUIRED"}
		}, []githubapp.Check{requiredFailed}, nil},
		{"required only, the required one ignored", func(r *records.PersonRepo) {
			r.Filters.IgnoreChecks = []string{"req*"}
		}, []githubapp.Check{requiredFailed, optionalFailed}, nil},
		{"all checks, the required one ignored", func(r *records.PersonRepo) {
			r.Filters.RequiredChecksOnly = false
			r.Filters.IgnoreChecks = []string{"req*"}
		}, []githubapp.Check{requiredFailed, optionalFailed}, []string{optionalDM}},
		{"required only, an optional one ignored", func(r *records.PersonRepo) {
			r.Filters.IgnoreChecks = []string{"optional"}
		}, []githubapp.Check{requiredFailed, optionalFailed}, []string{requiredDM}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.choose(t, tc.subs)
			e.deliver(t, open())
			e.check(t, withChecks(tc.checks...), failedOn("aaa"))
			if got := e.dms(); !slices.Equal(got, tc.want) {
				t.Errorf("DMs = %q, want %q", got, tc.want)
			}
			if tc.want == nil {
				if got := e.keys(t, "sent/"); len(got) != 0 {
					t.Errorf("sent records = %q, want none claimed", got)
				}
			}
		})
	}
}

// A check that is ignored and fails after the DM was sent adds no line to it.
func TestAnIgnoredCheckDoesNotEditTheDM(t *testing.T) {
	e := newEnv(t)
	e.choose(t, func(r *records.PersonRepo) {
		r.Filters.RequiredChecksOnly = false
		r.Filters.IgnoreChecks = []string{"opt*"}
	})
	e.deliver(t, open())
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))

	if got := e.dms(); !slices.Equal(got, []string{requiredDM}) {
		t.Errorf("DMs = %q, want only the first", got)
	}
	if got := e.edits(); len(got) != 0 {
		t.Errorf("edits = %q, want none", got)
	}
	s, _, _ := e.db.Sent(ctx, records.ChecksDM(ref, "aaa"))
	if !slices.Equal(s.Checks, []string{"required"}) {
		t.Errorf("listed checks = %q, want the first only", s.Checks)
	}
}

// A check the DM lists stays listed if the user ignores it afterwards, and
// stays when a later failure edits the DM.
func TestACheckIgnoredAfterItWasListedStaysListed(t *testing.T) {
	e := newEnv(t)
	e.choose(t, allChecks)
	e.deliver(t, open())
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))

	e.choose(t, func(r *records.PersonRepo) { r.Filters.IgnoreChecks = []string{"required"} })
	// Nothing new: the DM is left as it is.
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	if got := e.edits(); len(got) != 0 {
		t.Fatalf("edits = %q, want none", got)
	}

	// A check not ignored fails: the edit lists both.
	e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))
	if got := e.dms(); !slices.Equal(got, []string{requiredDM}) {
		t.Errorf("DMs = %q, want only the first", got)
	}
	if got := e.edits(); !slices.Equal(got, []string{bothDM}) {
		t.Errorf("edits = %q, want one listing both", got)
	}
	s, _, _ := e.db.Sent(ctx, records.ChecksDM(ref, "aaa"))
	if !slices.Equal(s.Checks, []string{"required", "optional"}) {
		t.Errorf("listed checks = %q, want both", s.Checks)
	}

	// Another ignored check fails after the edit: nothing.
	other := githubapp.Check{Name: "required-too", Result: "FAILURE", Required: true}
	e.choose(t, func(r *records.PersonRepo) { r.Filters.IgnoreChecks = []string{"required*"} })
	e.check(t, withChecks(requiredFailed, optionalFailed, other), failedOn("aaa"))
	if got := len(e.edits()); got != 1 {
		t.Errorf("%d edits, want still 1", got)
	}
}

// Checks failed goes by its own box, before the checks are read and after.
func TestFailedCheckWithOnlyItsBoxTicked(t *testing.T) {
	e := newEnv(t)
	e.choose(t, func(r *records.PersonRepo) {
		for _, k := range settings.Kinds() {
			setBox(r, k, k == settings.ChecksFailed)
		}
	})
	e.deliver(t, open())
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	if got := e.dms(); !slices.Equal(got, []string{requiredDM}) {
		t.Errorf("DMs = %q, want the checks failed DM", got)
	}
}
