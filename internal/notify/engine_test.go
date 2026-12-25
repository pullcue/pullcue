package notify

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

var (
	ctx      = context.Background()
	target   = PR{Ref: ref, Owner: "acme", Name: "api"}
	author   = chat.User{Tenant: "T1", ID: "U42"}
	clock    = time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)
	closedAt = time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
)

// fakeGitHub answers the engine's reads from a pull request it is given.
type fakeGitHub struct {
	mu    sync.Mutex
	pr    githubapp.PullRequest
	found bool
	err   error
	// before runs once, at the next read, before it answers.
	before func()
	// others are pull requests other than ref's, by number.
	others map[int]githubapp.PullRequest
	// reads counts the reads, and checkReads those that asked for checks.
	reads, checkReads int
}

func (f *fakeGitHub) set(pr githubapp.PullRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pr, f.found = pr, true
}

func (f *fakeGitHub) PullRequest(_ context.Context, inst int64, owner, name string, number int, withChecks bool) (githubapp.PullRequest, bool, error) {
	f.mu.Lock()
	pr, found, err, before := f.pr, f.found, f.err, f.before
	other, isOther := f.others[number]
	f.before = nil
	f.reads++
	if withChecks {
		f.checkReads++
	}
	f.mu.Unlock()
	if before != nil {
		before()
	}
	if inst != int64(ref.Installation) || owner != "acme" || name != "api" {
		return githubapp.PullRequest{}, false, nil
	}
	if isOther {
		return other, true, nil
	}
	if number != ref.Number {
		return githubapp.PullRequest{}, false, nil
	}
	if !withChecks {
		pr.Checks = nil
	}
	return pr, found, err
}

// counts returns the reads so far, and those that asked for checks.
func (f *fakeGitHub) counts() (reads, checkReads int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads, f.checkReads
}

type env struct {
	engine *Engine
	db     *records.DB
	mem    *store.Memory
	gh     *fakeGitHub
	chat   *chattest.Fake

	mu sync.Mutex
	// waits are the engine's waits, which return at once.
	waits []time.Duration
	// onWait, if set, runs during each wait.
	onWait func()
	// now is the engine's time. newEnv sets it to clock.
	now time.Time
}

// wait stands in for the engine's timer, so that no test sleeps.
func (e *env) wait(_ context.Context, d time.Duration) error {
	e.mu.Lock()
	e.waits = append(e.waits, d)
	f := e.onWait
	e.mu.Unlock()
	if f != nil {
		f()
	}
	return nil
}

// newEnv returns an engine over an empty store, with the author of open()
// linked to author.
func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvOver(t, store.NewMemory(), nil)
}

// newEnvOver is newEnv with the engine's store wrapped by wrap, if it is not
// nil.
func newEnvOver(t *testing.T, mem *store.Memory, wrap func(store.Store) store.Store) *env {
	t.Helper()
	var s store.Store = mem
	if wrap != nil {
		s = wrap(mem)
	}
	e := &env{db: records.New(s), mem: mem, gh: &fakeGitHub{}, chat: &chattest.Fake{}, now: clock}
	e.engine = NewEngine(Deps{
		Records:   e.db,
		GitHub:    e.gh,
		Sender:    e.chat,
		Directory: e.chat,
		Reactions: Reactions{
			Approved: []string{"white_check_mark"},
			ReReview: []string{"arrows_counterclockwise"},
			Merged:   []string{"tada", "merged"},
			Closed:   []string{"x"},
		},
		Deliveries: testDeliveries(e.db),
		Delivery:   desk,
		Now:        func() time.Time { return e.now },
		Wait:       e.wait,
		Log:        slog.New(slog.DiscardHandler),
	})
	if _, _, err := e.db.PutLink(ctx, records.Link{GitHubUserID: 42, GitHubLogin: "octocat", Chat: author, Source: records.SourceSelf, LinkedAt: clock}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.CreatePersonRepo(ctx, records.PersonRepo{
		Person: 42, Repository: ref.Repository, RepositoryName: "acme/api",
		State: records.RepoOn, Filters: settings.DefaultFilters(), ChangedAt: clock,
	}); err != nil {
		t.Fatal(err)
	}
	return e
}

// choose changes the author's record for the repository, which newEnv turns on
// with the defaults.
func (e *env) choose(t *testing.T, f func(*records.PersonRepo)) {
	t.Helper()
	r, found, err := e.db.PersonRepo(ctx, 42, ref.Repository)
	if err != nil || !found {
		t.Fatalf("the author's repository: found %v, err %v", found, err)
	}
	f(&r)
	if _, err := e.db.PutPersonRepo(ctx, r); err != nil {
		t.Fatal(err)
	}
}

// setBox sets the box of a kind for a repository, on the delivery the engine
// sends to.
func setBox(r *records.PersonRepo, k records.Kind, on bool) {
	if r.Boxes[desk] == nil {
		r.Boxes = map[records.DeliveryName]records.Boxes{desk: {}}
	}
	r.Boxes[desk][k] = on
}

// noRecord removes the author's record for the repository, so that nothing has
// been offered or decided.
func (e *env) noRecord(t *testing.T) {
	t.Helper()
	if err := e.db.DeletePersonRepo(ctx, 42, ref.Repository); err != nil {
		t.Fatal(err)
	}
}

// desk is the delivery the engine sends to, and pocket another, which nobody
// has connected.
const (
	desk   records.DeliveryName = "desk"
	pocket records.DeliveryName = "pocket"
)

// testDeliveries are the two. The desk is connected by a link, as Slack is,
// and starts with every box ticked.
func testDeliveries(db *records.DB) settings.Deliveries {
	first := records.Boxes{}
	for _, k := range settings.Kinds() {
		first[k] = true
	}
	return settings.Deliveries{First: first, All: []settings.Delivery{
		{Name: pocket, Connected: func(context.Context, records.GitHubUserID) (bool, error) { return false, nil }},
		{Name: desk, Connected: func(ctx context.Context, id records.GitHubUserID) (bool, error) {
			_, found, err := db.Link(ctx, id)
			return found, err
		}},
	}}
}

// deliver hands the engine an event about the pull request as GitHub now
// has it.
func (e *env) deliver(t *testing.T, pr githubapp.PullRequest) {
	t.Helper()
	e.gh.set(pr)
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); err != nil {
		t.Fatalf("PullRequestChanged: %v", err)
	}
}

func (e *env) dms() []string {
	var out []string
	for _, c := range e.chat.CallsOf(chattest.OpDM) {
		out = append(out, c.Message.PlainText())
	}
	return out
}

func (e *env) record(t *testing.T) (records.PullRequest, bool) {
	t.Helper()
	pr, found, err := e.db.PR(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	return pr, found
}

func (e *env) keys(t *testing.T, prefix string) []string {
	t.Helper()
	recs, err := e.mem.List(ctx, prefix)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, r := range recs {
		out = append(out, r.Key)
	}
	return out
}

func approvedPR() githubapp.PullRequest {
	pr := open()
	pr.ReviewDecision = githubapp.ReviewApproved
	pr.Reviews = []githubapp.Review{approveFor("alice", testers), approve("github-actions")}
	return pr
}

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
	s, found, err := e.db.Sent(ctx, records.ApprovedDM(ref, 1))
	if err != nil || !found {
		t.Fatalf("sent record: found %v, err %v", found, err)
	}
	if s.Ref != calls[0].Ref || !s.ClaimedAt.Equal(clock) {
		t.Errorf("sent record = %+v, want the DM's ref %q claimed at %v", s, calls[0].Ref, clock)
	}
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

	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() { errs <- e.engine.PullRequestChanged(ctx, target, Hint{}) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		// Losing the race more than the engine's passes allow, or finding
		// the DM still being sent after the wait, fails the webhook, which
		// GitHub sends again. That is allowed; a second DM is not.
		if err != nil && !errors.Is(err, records.ErrConflict) && !strings.Contains(err.Error(), "still being sent") {
			t.Errorf("PullRequestChanged: %v", err)
		}
	}
	e.deliver(t, approvedPR())
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}
}

func TestRetryableSendFailure(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	before, _ := e.record(t)

	e.chat.Fail(chattest.ErrRetryable)
	e.gh.set(approvedPR())
	err := e.engine.PullRequestChanged(ctx, target, Hint{})
	if !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("PullRequestChanged = %v, want the send's error", err)
	}
	if after, _ := e.record(t); after.Approved || after.ApprovalSeq != 0 || !slices.Equal(after.Approvers, before.Approvers) {
		t.Errorf("record changed after a failed send: %+v", after)
	}
	if _, found, _ := e.db.Sent(ctx, records.ApprovedDM(ref, 1)); found {
		t.Error("the claim was kept after a failure that can be retried")
	}

	e.chat.Fail(nil)
	e.deliver(t, approvedPR())
	e.deliver(t, approvedPR())
	if got := e.dms(); !slices.Equal(got, []string{approvedDM}) {
		t.Errorf("DMs after the redelivery = %q, want one", got)
	}
}

func TestAnApprovalStillBeingSent(t *testing.T) {
	// claimPending claims the DM as another webhook would before sending it.
	claimPending := func(t *testing.T, e *env, at time.Time) records.Sent {
		t.Helper()
		s, claimed, err := e.db.Claim(ctx, records.ApprovedDM(ref, 1), at, time.Time{})
		if err != nil || !claimed {
			t.Fatalf("claim: %v, %v", claimed, err)
		}
		return s
	}

	t.Run("sent during the wait", func(t *testing.T) {
		e := newEnv(t)
		e.deliver(t, open())
		s := claimPending(t, e, clock.Add(-time.Second))
		e.onWait = func() {
			ref, err := e.chat.DM(ctx, author, ReviewsCompleteMessage(records.PullRequest{}, ""))
			if err != nil {
				t.Error(err)
			}
			s.Ref = ref
			if _, err := e.db.PutSent(ctx, s); err != nil {
				t.Error(err)
			}
		}
		e.deliver(t, approvedPR())
		if !slices.Equal(e.waits, []time.Duration{pendingWait}) {
			t.Errorf("waits = %v, want one of %v", e.waits, pendingWait)
		}
		if got := len(e.dms()); got != 1 {
			t.Errorf("%d DMs, want only the other webhook's", got)
		}
		if pr, _ := e.record(t); !pr.Approved || pr.ApprovalSeq != 1 {
			t.Errorf("record approved %v, seq %d; want it saved as approved", pr.Approved, pr.ApprovalSeq)
		}
	})
	t.Run("given up during the wait", func(t *testing.T) {
		e := newEnv(t)
		e.deliver(t, open())
		claimPending(t, e, clock.Add(-time.Second))
		e.onWait = func() {
			// The other webhook's send failed, so it released the claim and
			// failed. It must find the approval again when it comes back.
			if err := e.db.Release(ctx, records.ApprovedDM(ref, 1)); err != nil {
				t.Error(err)
			}
		}
		e.gh.set(approvedPR())
		if err := e.engine.PullRequestChanged(ctx, target, Hint{}); err == nil {
			t.Fatal("PullRequestChanged = nil, want the webhook failed")
		}
		if pr, _ := e.record(t); pr.Approved || pr.ApprovalSeq != 0 {
			t.Errorf("record approved %v, seq %d; want it unchanged", pr.Approved, pr.ApprovalSeq)
		}
		e.onWait = nil
		e.deliver(t, approvedPR())
		e.deliver(t, approvedPR())
		if got := e.dms(); !slices.Equal(got, []string{approvedDM}) {
			t.Errorf("DMs after the redelivery = %q, want one", got)
		}
	})
	t.Run("still not sent after the wait", func(t *testing.T) {
		e := newEnv(t)
		e.deliver(t, open())
		claimPending(t, e, clock.Add(-time.Second))
		e.gh.set(approvedPR())
		err := e.engine.PullRequestChanged(ctx, target, Hint{})
		if err == nil || !strings.Contains(err.Error(), "still being sent") {
			t.Errorf("PullRequestChanged = %v, want the webhook failed so it comes again", err)
		}
		if pr, _ := e.record(t); pr.Approved {
			t.Error("the record was saved as approved")
		}
		if got := len(e.chat.Calls()); got != 0 {
			t.Errorf("%d chat calls, want none", got)
		}
	})
	t.Run("claimed more than a minute ago", func(t *testing.T) {
		e := newEnv(t)
		e.deliver(t, open())
		claimPending(t, e, clock.Add(-pendingLost))
		e.deliver(t, approvedPR())
		if len(e.waits) != 0 {
			t.Errorf("waits = %v, want none for a lost DM", e.waits)
		}
		if got := len(e.chat.Calls()); got != 0 {
			t.Errorf("%d chat calls, want none", got)
		}
		if pr, _ := e.record(t); !pr.Approved {
			t.Error("the record was not saved as approved")
		}
	})
}

func TestPermanentSendFailure(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())

	e.chat.Fail(chattest.ErrPermanent)
	e.deliver(t, approvedPR())
	if pr, _ := e.record(t); !pr.Approved || pr.ApprovalSeq != 1 {
		t.Errorf("record approved %v, seq %d; want it saved as approved", pr.Approved, pr.ApprovalSeq)
	}
	if _, found, _ := e.db.Sent(ctx, records.ApprovedDM(ref, 1)); !found {
		t.Error("the claim was released after a permanent failure")
	}

	e.chat.Fail(nil)
	e.deliver(t, approvedPR())
	if got := len(e.dms()); got != 0 {
		t.Errorf("%d DMs after a permanent failure, want 0", got)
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
		t.Errorf("record = approved %v, seq %d, title %q; want the second pass saved", pr.Approved, pr.ApprovalSeq, pr.Title)
	}
}

func TestVersionConflictOnCreate(t *testing.T) {
	e := newEnv(t)
	e.gh.before = func() {
		// Another webhook creates the record first, already approved.
		next, _ := router.Diff(ref, nil, approvedPR(), 0)
		if _, err := e.db.SavePR(ctx, next); err != nil {
			t.Error(err)
		}
	}
	e.deliver(t, approvedPR())
	// The other webhook did not send, so this one sends once, from its
	// first pass, and its second pass finds nothing new.
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}
}

func TestConflictEveryPassFails(t *testing.T) {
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
	err := e.engine.PullRequestChanged(ctx, target, Hint{})
	if !errors.Is(err, records.ErrConflict) {
		t.Errorf("PullRequestChanged = %v, want a conflict", err)
	}
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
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
			if got := e.keys(t, "sent/"); len(got) != 0 {
				t.Errorf("sent records = %q, want none claimed", got)
			}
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
	want := []string{"sent/7/100/5/dm/approved/1", "sent/7/100/5/dm/approved/2"}
	if got := e.keys(t, "sent/"); !slices.Equal(got, want) {
		t.Errorf("sent records = %q, want %q", got, want)
	}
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
	if got, want := e.keys(t, "heads/"), []string{"heads/7/100/bbb/5"}; !slices.Equal(got, want) {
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

func TestExpiry(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, approvedPR())

	closed := approvedPR()
	closed.State = githubapp.PRClosed
	closed.ClosedAt = closedAt
	e.deliver(t, closed)
	want := closedAt.Add(router.Retention)
	for _, key := range append(e.keys(t, "prs/"), append(e.keys(t, "heads/"), e.keys(t, "sent/")...)...) {
		r, err := e.mem.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if !r.Expires.Equal(want) {
			t.Errorf("%s expires %v after the close, want %v", key, r.Expires, want)
		}
	}

	e.deliver(t, approvedPR())
	for _, key := range append(e.keys(t, "prs/"), append(e.keys(t, "heads/"), e.keys(t, "sent/")...)...) {
		r, err := e.mem.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if !r.Expires.IsZero() {
			t.Errorf("%s expires %v after the reopen, want never", key, r.Expires)
		}
	}
	// Reopened while still approved: approval is not reported again.
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}
}

func TestExpiryIsFinishedByTheRedelivery(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	closed := open()
	closed.State = githubapp.PRClosed
	closed.ClosedAt = closedAt
	e.deliver(t, closed)

	// Take the expiry away, as if setting it had failed after the save.
	r, err := e.mem.Get(ctx, "prs/7/100/5")
	if err != nil {
		t.Fatal(err)
	}
	r.Expires = time.Time{}
	if _, err := e.mem.Put(ctx, r); err != nil {
		t.Fatal(err)
	}
	e.deliver(t, closed)
	if pr, _ := e.record(t); !pr.Expires().Equal(closedAt.Add(router.Retention)) {
		t.Errorf("expiry = %v, want it set again", pr.Expires())
	}
}

// conflictOnce writes a record again just before the first write that gives
// it an expiry, as another webhook would.
type conflictOnce struct {
	store.Store
	key  string
	done bool
}

func (c *conflictOnce) Put(ctx context.Context, rec store.Record) (store.Version, error) {
	if rec.Key == c.key && rec.Version != "" && !rec.Expires.IsZero() && !c.done {
		c.done = true
		cur, err := c.Get(ctx, rec.Key)
		if err != nil {
			return "", err
		}
		cur.Version = ""
		if _, err := c.Store.Put(ctx, cur); err != nil {
			return "", err
		}
	}
	return c.Store.Put(ctx, rec)
}

func TestConflictWhileSettingTheExpiryStartsAgain(t *testing.T) {
	e := newEnvOver(t, store.NewMemory(), func(s store.Store) store.Store {
		return &conflictOnce{Store: s, key: "sent/7/100/5/dm/approved/1"}
	})
	e.deliver(t, approvedPR())
	closed := approvedPR()
	closed.State = githubapp.PRClosed
	closed.ClosedAt = closedAt
	e.deliver(t, closed)

	want := closedAt.Add(router.Retention)
	for _, key := range append(e.keys(t, "prs/"), append(e.keys(t, "heads/"), e.keys(t, "sent/")...)...) {
		r, err := e.mem.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if !r.Expires.Equal(want) {
			t.Errorf("%s expires %v, want %v", key, r.Expires, want)
		}
	}
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}
}

func TestNotFoundIsHandled(t *testing.T) {
	e := newEnv(t)
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); err != nil {
		t.Errorf("PullRequestChanged = %v, want nil", err)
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
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); err == nil {
		t.Error("PullRequestChanged = nil, want GitHub's error")
	}
	if _, found := e.record(t); found {
		t.Error("a record was saved")
	}
}

func TestHintIsRemembered(t *testing.T) {
	e := newEnv(t)
	e.gh.set(open())
	if err := e.engine.PullRequestChanged(ctx, target, Hint{RequestedTeam: 9}); err != nil {
		t.Fatal(err)
	}
	if pr, _ := e.record(t); !slices.Equal(pr.Teams, []records.TeamID{9}) {
		t.Errorf("teams = %v, want the hinted team", pr.Teams)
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
