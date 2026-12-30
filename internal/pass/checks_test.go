// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

var (
	requiredFailed = githubapp.Check{Name: "required", Result: "FAILURE", Required: true, URL: "https://github.com/acme/api/runs/1"}
	optionalFailed = githubapp.Check{Name: "optional", Result: "FAILURE", URL: "https://github.com/acme/api/runs/2"}
	buildPassed    = githubapp.Check{Name: "build", Result: "SUCCESS", Required: true, URL: "https://github.com/acme/api/runs/3"}
	statusError    = githubapp.Check{Name: "test/status", Result: "ERROR", URL: "https://ci.example.com/1"}
)

// failedOn is a failed check run on a commit, as its webhook reports it.
func failedOn(sha string) githubapp.CheckRunEvent {
	return githubapp.CheckRunEvent{
		Action: "completed", InstallationID: 7, Repository: repoRef, HeadSHA: sha, Name: "required", Conclusion: "failure",
	}
}

// withChecks is the open pull request with these checks on its head.
func withChecks(checks ...githubapp.Check) githubapp.PullRequest {
	pr := open()
	pr.Checks = checks
	return pr
}

// check hands the passes a finished check, with GitHub answering pr.
func (e *env) check(t *testing.T, pr githubapp.PullRequest, ev githubapp.Event) {
	t.Helper()
	e.t = t
	e.gh.set(pr)
	e.event(ev)
}

func allChecks(r *records.PersonRepo) { r.Filters.RequiredChecksOnly = false }

const (
	prLineText = "acme/api #5  Add rate limiting"
	prCardText = "\nacme/api\nAdd rate limiting" // a DM's card below its title
	failedText = "\nThe following checks failed:"
	requiredDM = "Required checks failed on PR 5" + prCardText + failedText + "\n• required: failed"
	optionalDM = "Checks failed on PR 5" + prCardText + failedText + "\n• optional: failed"
	bothDM     = "Required checks failed on PR 5" + prCardText + failedText + "\n• required: failed\n• optional: failed"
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
	e.wantTold(t, records.CheckFailedKey("aaa", "required"))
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
				e.wantTold(t)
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
			e.wantTold(t)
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
	reads := e.gh.counts()
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	if after := e.gh.counts(); after != reads {
		t.Errorf("%d reads of GitHub, want none", after-reads)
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
	e.wantTold(t, records.CheckFailedKey("aaa", "required"), records.CheckFailedKey("aaa", "optional"))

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
	e.atOnce(8, failedOn("aaa"))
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
		check githubapp.Event
		// read is whether GitHub should have been asked.
		read bool
	}{
		{"a check that passed", nil, withChecks(requiredFailed), githubapp.CheckRunEvent{
			Action: "completed", InstallationID: 7, Repository: repoRef, HeadSHA: "aaa", Conclusion: "success",
		}, false},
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
			pr := open()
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
		{"a failing status not required", nil, withChecks(statusError), githubapp.StatusEvent{
			InstallationID: 7, Repository: repoRef, SHA: "aaa", Context: "test/status", State: "error",
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.deliver(t, open())
			if tc.setup != nil {
				tc.setup(t, e)
			}
			reads := e.gh.counts()
			e.check(t, tc.pr, tc.check)
			if got := e.dms(); len(got) != 0 {
				t.Errorf("DMs = %q, want none", got)
			}
			e.wantTold(t)
			if got := e.gh.counts() - reads; (got > 0) != tc.read {
				t.Errorf("%d reads of GitHub, want read %v", got, tc.read)
			}
		})
	}
}

func TestFailedStatusWithAllChecks(t *testing.T) {
	e := newEnv(t)
	e.choose(t, allChecks)
	e.deliver(t, open())
	e.check(t, withChecks(buildPassed, statusError), githubapp.StatusEvent{
		InstallationID: 7, Repository: repoRef, SHA: "aaa", Context: "test/status", State: "error",
	})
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
	e.event(githubapp.PullRequestEvent{InstallationID: 7, Repository: repoRef, Number: 6})
	other.Checks = []githubapp.Check{requiredFailed}
	e.gh.others[6] = other
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))

	want := []string{requiredDM, "Required checks failed on PR 6\nacme/api\nSame branch, other base" + failedText + "\n• required: failed"}
	if got := e.dms(); !slices.Equal(got, want) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
	if got := e.keys(t, "shown/"); len(got) != 2 {
		t.Errorf("shown records = %q, want one for each pull request", got)
	}
}

func TestAnEditOfTheChecksDMThatFails(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		e := newEnv(t)
		e.choose(t, allChecks)
		e.deliver(t, open())
		e.check(t, withChecks(requiredFailed), failedOn("aaa"))
		e.chat.Fail(chattest.ErrPermanent)
		e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))
		e.chat.Fail(nil)
		e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))
		if got := e.edits(); len(got) != 0 {
			t.Errorf("edits = %q, want the refused edit not tried again", got)
		}
	})
	t.Run("tried again", func(t *testing.T) {
		e := newEnv(t)
		e.choose(t, allChecks)
		e.deliver(t, open())
		e.check(t, withChecks(requiredFailed), failedOn("aaa"))
		e.chat.Fail(chattest.ErrRetryable)
		e.gh.set(withChecks(requiredFailed, optionalFailed))
		if err := e.handle(failedOn("aaa")); err != nil {
			t.Fatal(err)
		}
		e.settle()
		e.wantTold(t, records.CheckFailedKey("aaa", "required"))
		e.chat.Fail(nil)
		e.catchUp(t)
		if got := e.edits(); !slices.Equal(got, []string{bothDM}) {
			t.Errorf("edits = %q, want one once the platform works", got)
		}
		if got := len(e.dms()); got != 1 {
			t.Errorf("%d DMs, want 1", got)
		}
	})
}

// A checks failed DM that waited lists the checks that are failing when it goes
// out, and is not sent if none is.
func TestAChecksDMThatWaited(t *testing.T) {
	wait := func(t *testing.T, checks ...githubapp.Check) *env {
		e := newEnv(t)
		e.choose(t, allChecks)
		e.deliver(t, open())
		e.chat.Fail(chattest.ErrRetryable)
		e.gh.set(withChecks(requiredFailed, optionalFailed))
		if err := e.handle(failedOn("aaa")); err != nil {
			t.Fatal(err)
		}
		e.settle()
		e.gh.set(withChecks(checks...))
		if err := e.handle(githubapp.CheckRunEvent{Action: "completed", InstallationID: 7, Repository: repoRef, HeadSHA: "aaa", Name: "required", Conclusion: "success"}); err != nil {
			t.Fatal(err)
		}
		e.chat.Fail(nil)
		e.catchUp(t)
		return e
	}
	passed := func(c githubapp.Check) githubapp.Check { c.Result = "SUCCESS"; return c }
	if got := wait(t, passed(requiredFailed), optionalFailed).dms(); !slices.Equal(got, []string{optionalDM}) {
		t.Errorf("DMs = %q, want one that leaves out the check that passed", got)
	}
	if got := wait(t, passed(requiredFailed), passed(optionalFailed)).dms(); len(got) != 0 {
		t.Errorf("DMs = %q, want none once both have passed", got)
	}
}

// savesCounter counts the saves of pull requests' records.
type savesCounter struct {
	store.Store
	saves atomic.Int64
}

func (s *savesCounter) Put(ctx context.Context, r store.Record) (store.Version, error) {
	v, err := s.Store.Put(ctx, r)
	if err == nil && strings.HasPrefix(r.Key, "prs/") {
		s.saves.Add(1)
	}
	return v, err
}

// GitHub's update time has moved, as after a comment, when several checks finish. The
// record gets it once, and the passes of the other checks write nothing.
func TestChecksSaveAnUpdateTimeOnce(t *testing.T) {
	s := &savesCounter{}
	e := newEnvOver(t, store.NewMemory(), func(mem store.Store) store.Store { s.Store = mem; return s })
	e.deliver(t, open())
	pr := withChecks(requiredFailed)
	pr.UpdatedAt = clock
	e.check(t, pr, failedOn("aaa"))
	pr.UpdatedAt = clock.Add(time.Minute)
	e.gh.set(pr)
	s.saves.Store(0)
	e.atOnce(8, failedOn("aaa"))
	if got, _ := e.record(t); !got.UpdatedAt.Equal(pr.UpdatedAt) {
		t.Errorf("the record's update time is %v, want %v", got.UpdatedAt, pr.UpdatedAt)
	}
	if n := s.saves.Load(); n != 1 {
		t.Errorf("saved %d times, want once", n)
	}
	if got := e.dms(); !slices.Equal(got, []string{requiredDM}) {
		t.Errorf("DMs = %q, want the one of the first check", got)
	}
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
	// What was told about the commit before is forgotten.
	e.wantTold(t, records.CheckFailedKey("bbb", "required"))
}

// A failure on a commit that is no longer the head is told to nobody, and costs no
// read of GitHub. If the commit comes back, the pass of that push finds it.
func TestAFailureOnAnEarlierCommit(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	pushed := pushedTo("bbb")
	e.deliver(t, pushed)
	before, _ := e.record(t)
	reads := e.gh.counts()
	e.check(t, pushed, failedOn("aaa"))
	if after := e.gh.counts(); after != reads {
		t.Errorf("%d reads of GitHub, want none", after-reads)
	}
	if after, _ := e.record(t); !after.Same(before) {
		t.Errorf("the record is now %+v, want %+v", after, before)
	}
	if got := len(e.chat.Calls()); got != 0 {
		t.Errorf("%d calls of the platform, want none", got)
	}

	e.deliver(t, withChecks(requiredFailed))
	if got := e.dms(); !slices.Equal(got, []string{requiredDM}) {
		t.Errorf("DMs = %q, want one once the commit is the head again", got)
	}
}

// foundLater are the changes of a pull request that make it concern a check that failed
// on aaa before them. before is what was seen of it by then.
var foundLater = []struct {
	name   string
	before []githubapp.PullRequest
}{
	{"opened", nil},
	{"pushed back", []githubapp.PullRequest{open(), pushedTo("bbb")}},
	{"reopened", []githubapp.PullRequest{open(), closedPR(open(), closedAt)}},
}

func pushedTo(sha string) githubapp.PullRequest {
	pr := open()
	pr.HeadSHA = sha
	return pr
}

// Nobody can be told of a failure before a pull request has the commit. So the
// notification is not late if the failure is older than that.
func TestAnOldFailureIsNotLate(t *testing.T) {
	for _, tc := range foundLater {
		for _, age := range []time.Duration{40 * time.Minute, 5 * 24 * time.Hour} {
			t.Run(tc.name+" after "+age.String(), func(t *testing.T) {
				e := newEnv(t)
				for _, pr := range tc.before {
					e.deliver(t, pr)
				}
				e.event(failedOn("aaa"))
				if got := e.dms(); len(got) != 0 {
					t.Fatalf("DMs = %q before the change", got)
				}
				e.now = e.now.Add(age)
				for range 2 {
					e.deliver(t, withChecks(requiredFailed))
				}
				if got := e.dms(); !slices.Equal(got, []string{requiredDM}) {
					t.Errorf("DMs = %q, want %q", got, requiredDM)
				}
			})
		}
	}
}

// After an outage the notification says that it is late, whichever webhook comes
// first, and also if the failure is older than the change.
func TestAnOldFailureAfterAnOutage(t *testing.T) {
	for _, tc := range foundLater {
		for _, older := range []time.Duration{-5 * time.Minute, 40 * time.Minute} {
			for _, failureFirst := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, a failure %s older, first %v", tc.name, older, failureFirst), func(t *testing.T) {
					e := newEnv(t)
					for _, pr := range tc.before {
						e.deliver(t, pr)
					}
					e.gh.set(withChecks(requiredFailed))
					fail := func() error {
						return e.r.Handle(ctx, githubapp.Delivery{GUID: guid, Event: failedOn("aaa")}, missed.Add(-older))
					}
					change := func() error { return e.r.Handle(ctx, githubapp.Delivery{GUID: guid, Event: aboutPR}, missed) }
					both := []func() error{fail, change}
					if !failureFirst {
						slices.Reverse(both)
					}
					for _, handle := range both {
						if err := handle(); err != nil {
							t.Fatal(err)
						}
					}
					e.settle()
					if got := e.dms(); len(got) != 1 || !strings.HasPrefix(got[0], requiredDM) || !strings.Contains(got[0], lateLine) {
						t.Errorf("DMs = %q, want one that is late", got)
					}
				})
			}
		}
	}
}

// A check fails after an outage, on a pull request that was opened during it, before the
// webhook of the opening comes. The pass of that one finds the failure and dates it as
// the opening.
func TestANewFailureBeforeALateOpening(t *testing.T) {
	e := newEnv(t)
	e.event(failedOn("aaa"))
	e.gh.set(withChecks(requiredFailed))
	e.eventAt(aboutPR, missed)
	if got := e.dms(); !slices.Equal(got, []string{requiredDM + lateLine}) {
		t.Errorf("DMs = %q, want one that is late", got)
	}
}

// What a pass left undone is done by the next webhook, also if nothing else follows
// from that one.
func TestAWebhookThatCallsForNothingFinishesTheRecord(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   githubapp.Event
		// gone is a pull request that GitHub no longer has. No check on it counts.
		gone bool
	}{
		{name: "a failure on an earlier commit", ev: failedOn("aaa")},
		{name: "a check that passed", ev: githubapp.CheckRunEvent{Action: "completed", InstallationID: 7, Repository: repoRef, HeadSHA: "aaa", Name: "x", Conclusion: "success"}},
		{name: "a pull request that is gone", ev: aboutPR, gone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.deliver(t, open())
			pr, _ := e.record(t)
			pr.HeadSHA = "bbb"
			pr.Owed = []records.Entry{{Event: records.EventReviewsComplete, Key: "complete/1", Life: pr.Life, Account: 42, Queued: clock, Happened: clock,
				QueuePlace: records.QueuePlace{Delivery: desk, Destination: authorDMs, Saved: pr.Saved, PR: ref}}}
			if _, err := e.db.SavePR(ctx, pr); err != nil {
				t.Fatal(err)
			}
			e.gh.found = !tc.gone
			if err := e.handle(tc.ev); err != nil {
				t.Fatal(err)
			}
			if got := len(e.queued()); got != 1 {
				t.Errorf("%d entries in the queue, want the one that the record owed", got)
			}
			e.wantNothingOwed(t)
		})
	}
}

// The record has a check as failed whether or not the author was told. When it
// fails again they are, if nothing stands in the way by then.
func TestACheckThatFailsAgain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first func(t *testing.T, e *env)
	}{
		{"refused", func(t *testing.T, e *env) {
			e.chat.Fail(chattest.ErrPermanent)
			e.check(t, withChecks(requiredFailed), failedOn("aaa"))
			e.chat.Fail(nil)
		}},
		{"ruled out by a label", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.Filters.RequireLabels = []string{"frontend"} })
			e.check(t, withChecks(requiredFailed), failedOn("aaa"))
			e.choose(t, func(r *records.PersonRepo) { r.Filters.RequireLabels = nil })
		}},
		{"ignored", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.Filters.IgnoreChecks = []string{"required"} })
			e.check(t, withChecks(requiredFailed), failedOn("aaa"))
			e.choose(t, func(r *records.PersonRepo) { r.Filters.IgnoreChecks = nil })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.deliver(t, open())
			tc.first(t, e)
			before := len(e.dms())
			e.now = e.now.Add(5 * time.Minute)
			for range 2 {
				e.check(t, withChecks(requiredFailed), failedOn("aaa"))
				e.now = e.now.Add(5 * time.Minute)
			}
			if got := e.dms()[before:]; !slices.Equal(got, []string{requiredDM}) {
				t.Errorf("DMs once it failed again = %q, want one", got)
			}
		})
	}
}

// While the platform fails, a check that is run again and fails adds one entry each
// time. A webhook that comes twice adds none, and neither does one of a check that
// an entry is about already.
func TestFailuresWhileThePlatformFails(t *testing.T) {
	e := newEnv(t)
	e.choose(t, allChecks)
	e.deliver(t, open())
	e.chat.Fail(chattest.ErrRetryable)
	e.gh.set(withChecks(requiredFailed, optionalFailed))
	optional := failedOn("aaa")
	optional.Name = optionalFailed.Name
	handle := func(ev githubapp.Event, happened time.Time, want int) {
		t.Helper()
		if err := e.r.Handle(ctx, githubapp.Delivery{GUID: guid, Event: ev}, happened); err != nil {
			t.Fatal(err)
		}
		if got := len(e.queued()); got != want {
			t.Errorf("%d entries, want %d", got, want)
		}
	}
	failed := e.now.Add(-2 * time.Second)
	for range 10 {
		handle(failedOn("aaa"), failed, 1)
		handle(optional, failed, 1)
		e.now = e.now.Add(time.Second)
	}
	for n := range 3 {
		e.now = e.now.Add(time.Minute)
		handle(failedOn("aaa"), e.now, n+2)
	}
	e.settle()
	e.chat.Fail(nil)
	e.catchUp(t)
	if got := e.dms(); !slices.Equal(got, []string{bothDM}) {
		t.Errorf("DMs once the platform works = %q, want one", got)
	}
	if got := len(e.edits()); got != 0 {
		t.Errorf("%d edits, want none", got)
	}
}

func TestAPassedCheckIsNotReadForOnAHeadWithNoFailure(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	reads := e.gh.counts()
	e.check(t, withChecks(requiredFailed), githubapp.StatusEvent{InstallationID: 7, Repository: repoRef, SHA: "aaa", State: "success"})
	if after := e.gh.counts(); after != reads {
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
				e.wantTold(t)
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
	e.wantTold(t, records.CheckFailedKey("aaa", "required"))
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
	e.wantTold(t, records.CheckFailedKey("aaa", "required"), records.CheckFailedKey("aaa", "optional"))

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
