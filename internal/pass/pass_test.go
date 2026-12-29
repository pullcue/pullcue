// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/settings"
)

const approvedDM = "PR 5 is fully approved!" + prCardText + "\nApproved by @alice, @github-actions"

func TestApprovedSendsOneDM(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.deliver(t, approvedPR())

	calls := e.chat.CallsOf(chattest.OpDM)
	if len(calls) != 1 {
		t.Fatalf("%d DMs, want 1", len(calls))
	}
	if calls[0].User != author {
		t.Errorf("DM to %+v, want %+v", calls[0].User, author)
	}
	if got := calls[0].Message.PlainText(); got != approvedDM {
		t.Errorf("DM =\n%s\nwant\n%s", got, approvedDM)
	}
	e.wantTold(t, records.ReviewsCompleteKey(1))
	if pr, _ := e.record(t); !pr.Approved || pr.ApprovalSeq != 1 {
		t.Errorf("record approved %v, seq %d; want true, 1", pr.Approved, pr.ApprovalSeq)
	}
}

func TestFirstSeenAlreadyApprovedSendsOneDM(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, approvedPR())
	if got := e.dms(); !slices.Equal(got, []string{approvedDM}) {
		t.Errorf("DMs = %q", got)
	}
}

func TestTheSameEventTwiceSendsOnce(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, approvedPR())
	e.deliver(t, approvedPR())
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}
}

func TestEventsAtOnceSendOnce(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.gh.set(approvedPR())

	e.atOnce(8, aboutPR)
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}
}

// Trouble with the chat platform fails no webhook. The record is saved, and the DM
// waits in the queue until the platform takes it.
func TestADMWaitsWhileThePlatformFails(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.chat.Fail(chattest.ErrRetryable)
	e.deliverFailing(t, approvedPR())
	if pr, _ := e.record(t); !pr.Approved || pr.ApprovalSeq != 1 || len(pr.Owed) != 0 {
		t.Errorf("record approved %v, seq %d, owes %+v; want it saved as approved, owing nothing", pr.Approved, pr.ApprovalSeq, pr.Owed)
	}
	e.wantTold(t)
	e.deliverFailing(t, approvedPR())

	e.chat.Fail(nil)
	e.catchUp(t)
	e.deliver(t, approvedPR())
	if got := e.dms(); !slices.Equal(got, []string{approvedDM}) {
		t.Errorf("DMs once the platform works = %q, want one", got)
	}
}

func TestARefusedDMIsNotSentAgain(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())

	e.chat.Fail(chattest.ErrPermanent)
	e.deliver(t, approvedPR())
	if pr, _ := e.record(t); !pr.Approved || pr.ApprovalSeq != 1 {
		t.Errorf("record approved %v, seq %d; want it saved as approved", pr.Approved, pr.ApprovalSeq)
	}
	e.wantTold(t)

	e.chat.Fail(nil)
	e.deliver(t, approvedPR())
	if got := len(e.dms()); got != 0 {
		t.Errorf("%d DMs after a refusal, want 0", got)
	}
}

func TestVersionConflictOnSave(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())

	// Another webhook saves the record between this one's read and its
	// save.
	e.gh.before = func() {
		pr, _ := e.record(t)
		pr.Title = "Changed by another webhook"
		if _, err := e.db.SavePR(ctx, pr); err != nil {
			t.Error(err)
		}
	}
	e.deliver(t, approvedPR())
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}
	if pr, _ := e.record(t); !pr.Approved || pr.ApprovalSeq != 1 || pr.Title != "Add rate limiting" {
		t.Errorf("record = approved %v, seq %d, title %q; want the second try saved", pr.Approved, pr.ApprovalSeq, pr.Title)
	}
}

func TestVersionConflictOnCreate(t *testing.T) {
	e := newEnv(t)
	e.gh.before = func() {
		// Another webhook's pass creates the record first, and queues the DM.
		if err := e.handle(aboutPR); err != nil {
			t.Error(err)
		}
	}
	e.deliver(t, approvedPR())
	if got := e.dms(); !slices.Equal(got, []string{approvedDM}) {
		t.Errorf("DMs = %q, want one", got)
	}
}

func TestAConflictAtEveryTryFailsTheWebhook(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	var bump func()
	bump = func() {
		pr, _ := e.record(t)
		pr.Title += "!"
		if _, err := e.db.SavePR(ctx, pr); err != nil {
			t.Error(err)
		}
		e.gh.before = bump
	}
	e.gh.before = bump
	e.gh.set(approvedPR())
	err := e.handle(aboutPR)
	if !errors.Is(err, errBusy) || errors.Is(err, records.ErrConflict) {
		t.Errorf("Handle = %v, want %v and no conflict", err, errBusy)
	}
	if got := len(e.queued()); got != 0 {
		t.Errorf("%d entries queued by a pass that saved nothing, want none", got)
	}
	if reads, _ := e.gh.counts(); reads != 1+tries {
		t.Errorf("%d reads of GitHub, want one for each of %d tries", reads-1, tries)
	}
}

// The pass that a kept failure leads to can lose every try as well. The pass that
// found the failure does not start again for that.
func TestAConflictAtEveryTryForAKeptFailure(t *testing.T) {
	e := newEnv(t)
	e.gh.set(withChecks(requiredFailed))
	if err := e.handle(failedOn("aaa")); err != nil {
		t.Fatal(err)
	}
	var bump func()
	bump = func() {
		if pr, found := e.record(t); found {
			pr.Title += "!"
			if _, err := e.db.SavePR(ctx, pr); err != nil {
				t.Error(err)
			}
		}
		e.gh.before = bump
	}
	e.gh.before = bump
	if err := e.handle(aboutPR); !errors.Is(err, errBusy) {
		t.Errorf("Handle = %v, want %v", err, errBusy)
	}
	if reads, _ := e.gh.counts(); reads != 1+tries {
		t.Errorf("%d reads of GitHub, want one for the webhook and one for each of %d tries for the failure", reads, tries)
	}
	if pr, _ := e.record(t); !slices.Equal(pr.Look, []string{"aaa"}) {
		t.Errorf("the record looks for %q, want the commit whose failure was not handled", pr.Look)
	}
}

func TestNoDM(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, e *env)
		pr    func() githubapp.PullRequest
	}{
		{"author not linked", func(t *testing.T, e *env) {
			if err := e.db.DeleteLink(ctx, author, 42); err != nil {
				t.Fatal(err)
			}
		}, approvedPR},
		{"reviews complete switched off", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { setBox(r, settings.ReviewsComplete, false) })
		}, approvedPR},
		{"author offered", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.State = records.RepoOffered })
		}, approvedPR},
		{"author declined", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.State = records.RepoIgnored })
		}, approvedPR},
		{"a required label missing", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.Filters.RequireLabels = []string{"Frontend"} })
		}, approvedPR},
		{"a skip label", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.Filters.ExcludeLabels = []string{"WontFix"} })
		}, func() githubapp.PullRequest {
			pr := approvedPR()
			pr.Labels = []string{"wontfix"}
			return pr
		}},
		{"author's account deleted", nil, func() githubapp.PullRequest {
			pr := approvedPR()
			pr.Author = githubapp.Account{}
			return pr
		}},
		{"approved, then merged before the webhook", nil, func() githubapp.PullRequest {
			pr := approvedPR()
			pr.State = githubapp.PRMerged
			pr.MergeSHA, pr.MergedAt, pr.ClosedAt = "mmm", closedAt, closedAt
			return pr
		}},
		{"approved, then closed before the webhook", nil, func() githubapp.PullRequest {
			pr := approvedPR()
			pr.State = githubapp.PRClosed
			pr.ClosedAt = closedAt
			return pr
		}},
		{"approved draft", nil, func() githubapp.PullRequest {
			pr := approvedPR()
			pr.Draft = true
			return pr
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			if tc.setup != nil {
				tc.setup(t, e)
			}
			e.deliver(t, open())
			e.deliver(t, tc.pr())
			if got := e.dms(); len(got) != 0 {
				t.Errorf("DMs = %q, want none", got)
			}
			e.wantTold(t)
			if _, found := e.record(t); !found {
				t.Error("the record was not saved")
			}
		})
	}
}

func TestDraftApprovedThenReady(t *testing.T) {
	e := newEnv(t)
	draft := approvedPR()
	draft.Draft = true
	e.deliver(t, draft)
	e.deliver(t, draft)
	if got := len(e.dms()); got != 0 {
		t.Fatalf("%d DMs for an approved draft, want 0", got)
	}
	e.deliver(t, approvedPR())
	if got := e.dms(); !slices.Equal(got, []string{approvedDM}) {
		t.Errorf("DMs after ready for review = %q, want one", got)
	}
}

func TestApprovalDismissalApproval(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, approvedPR())
	e.deliver(t, open())
	e.deliver(t, open())
	e.deliver(t, approvedPR())
	e.deliver(t, approvedPR())
	if got := e.dms(); !slices.Equal(got, []string{approvedDM, approvedDM}) {
		t.Errorf("DMs = %q, want two", got)
	}
	e.wantTold(t, records.ReviewsCompleteKey(1), records.ReviewsCompleteKey(2))
}

func TestPointers(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	if got, want := e.keys(t, "heads/"), []string{"heads/7/100/aaa/5"}; !slices.Equal(got, want) {
		t.Errorf("head pointers = %q, want %q", got, want)
	}

	pushed := open()
	pushed.HeadSHA = "bbb"
	e.deliver(t, pushed)
	if got, want := e.keys(t, "heads/"), []string{"heads/7/100/aaa/5", "heads/7/100/bbb/5"}; !slices.Equal(got, want) {
		t.Errorf("head pointers after a push = %q, want %q", got, want)
	}
	if got := e.keys(t, "merges/"); len(got) != 0 {
		t.Errorf("merge pointers before the merge = %q", got)
	}

	merged := approvedPR()
	merged.HeadSHA = "bbb"
	merged.State = githubapp.PRMerged
	merged.MergeSHA, merged.MergedAt, merged.ClosedAt = "mmm", closedAt, closedAt
	e.deliver(t, merged)
	got, found, err := e.db.MergedPR(ctx, ref.Installation, ref.Repository, "mmm")
	if err != nil || !found || got != ref {
		t.Errorf("merge pointer = %+v, found %v, err %v; want %+v", got, found, err, ref)
	}
}

// The record of a pull request that has closed is given an expiry, and what goes
// with it is deleted by the sweep that deletes it. A reopening takes the expiry
// away.
func TestExpiry(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, approvedPR())
	closed := approvedPR()
	closed.State = githubapp.PRClosed
	closed.ClosedAt = closedAt
	expires := closedAt.Add(router.Retention)
	stored := func() []string {
		return slices.Concat(e.keys(t, "prs/"), e.keys(t, "heads/"), e.keys(t, "shown/"))
	}

	e.deliver(t, closed)
	e.deliver(t, approvedPR())
	if pr, _ := e.record(t); !pr.Expires().IsZero() {
		t.Errorf("the record expires %v after the reopening, want never", pr.Expires())
	}
	if err := e.db.Sweep(ctx, expires.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, want := stored(), []string{"prs/7/100/5", "heads/7/100/aaa/5", "shown/7/100/5/desk/T1%2FU42"}; !slices.Equal(got, want) {
		t.Errorf("stored after the reopening = %q, want %q", got, want)
	}
	// Reopened while still approved: approval is not reported again.
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}

	e.deliver(t, closed)
	if pr, _ := e.record(t); !pr.Expires().Equal(expires) {
		t.Errorf("the record expires %v after the close, want %v", pr.Expires(), expires)
	}
	if err := e.db.Sweep(ctx, expires.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := len(stored()); got != 3 {
		t.Errorf("%d records before the expiry, want 3", got)
	}
	if err := e.db.Sweep(ctx, expires.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := stored(); len(got) != 0 {
		t.Errorf("stored after the expiry = %q, want nothing", got)
	}
}

func TestNotFoundIsHandled(t *testing.T) {
	e := newEnv(t)
	if err := e.handle(aboutPR); err != nil {
		t.Errorf("Handle = %v, want nil", err)
	}
	if got := e.keys(t, ""); !slices.Equal(got, []string{"links/42", "links_by_chat/T1/U42/42", "people_repos/42/100", "repo_people/100/42"}) {
		t.Errorf("store = %q, want only the link and what the author chose", got)
	}
}

func TestAnotherRepositoryUnderTheNameIsIgnored(t *testing.T) {
	e := newEnv(t)
	pr := approvedPR()
	pr.RepositoryID = 999
	e.deliver(t, pr)
	if _, found := e.record(t); found {
		t.Error("a record was saved for a pull request of another repository")
	}
	if got := len(e.dms()); got != 0 {
		t.Errorf("%d DMs, want 0", got)
	}
}

func TestGitHubFailureFailsTheWebhook(t *testing.T) {
	e := newEnv(t)
	e.gh.err = errors.New("GitHub is down")
	e.gh.found = true
	if err := e.handle(aboutPR); err == nil {
		t.Error("Handle = nil, want GitHub's error")
	}
	if _, found := e.record(t); found {
		t.Error("a record was saved")
	}
}

func TestTheRequestedTeamIsRemembered(t *testing.T) {
	e := newEnv(t)
	e.gh.set(open())
	if err := e.handle(githubapp.PullRequestEvent{InstallationID: 7, Repository: repoRef, Number: 5, RequestedTeam: &githubapp.TeamRef{ID: testers.ID}}); err != nil {
		t.Fatal(err)
	}
	if pr, _ := e.record(t); !slices.Equal(pr.Teams, []records.TeamID{9}) {
		t.Errorf("teams = %v, want the team that the webhook names", pr.Teams)
	}
}

func TestAuthorRenamedUpdatesTheLink(t *testing.T) {
	e := newEnv(t)
	pr := open()
	pr.Author.Login = "octocat-renamed"
	e.deliver(t, pr)
	l, _, err := e.db.Link(ctx, 42)
	if err != nil {
		t.Fatal(err)
	}
	if l.GitHubLogin != "octocat-renamed" || l.Chat != author {
		t.Errorf("link = %+v, want the new login for the same user", l)
	}
}
