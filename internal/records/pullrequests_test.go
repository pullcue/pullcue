// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

var (
	pr5     = PRRef{Installation: 7, Repository: 100, Number: 5}
	pr15    = PRRef{Installation: 7, Repository: 100, Number: 15}
	otherPR = PRRef{Installation: 7, Repository: 200, Number: 5}
	otherIn = PRRef{Installation: 8, Repository: 300, Number: 5}
	closed  = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
)

func samplePR(ref PRRef) PullRequest {
	return PullRequest{
		Ref:            ref,
		Repository:     "acme/api",
		Title:          "Add rate limiting",
		URL:            "https://github.com/acme/api/pull/5",
		BaseBranch:     "main",
		AuthorID:       42,
		AuthorLogin:    "octocat",
		State:          PROpen,
		HeadSHA:        "abc123",
		Labels:         []string{"frontend"},
		ReviewRequests: 1,
		Teams:          []TeamID{9},
		Approvers:      []string{},
	}
}

func mustSavePR(t *testing.T, db *DB, pr PullRequest) PullRequest {
	t.Helper()
	saved, err := db.SavePR(testCtx, pr)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func mustPR(t *testing.T, db *DB, ref PRRef) PullRequest {
	t.Helper()
	pr, found, err := db.PR(testCtx, ref)
	if err != nil || !found {
		t.Fatalf("PR %v: found %v, err %v", ref, found, err)
	}
	return pr
}

func TestPRRoundTrip(t *testing.T) {
	db, s := newDB(t)
	if _, found, err := db.PR(testCtx, pr5); found || err != nil {
		t.Fatalf("absent PR: found %v, err %v", found, err)
	}
	want := samplePR(pr5)
	want.State = PRMerged
	want.MergeSHA = "def456"
	want.MergedAt = closed
	want.ClosedAt = closed
	want.Approved = true
	want.ApprovalSeq = 2
	want.Approvers = []string{"alice", "github-actions"}
	want.ApprovingReviews = []string{"PRR_c", "PRR_d"}
	want.Approvals = []Approval{{State: ApprovalGiven, Seq: 2}, {Team: 9, State: ApprovalNeededAgain, Seq: 1, Reviewers: []GitHubUserID{11}}}
	want.ChangeRequests = []string{"PRR_a", "PRR_b"}
	want.ChangesHead = "abc"
	mustSavePR(t, db, want)

	got := mustPR(t, db, pr5)
	got.version, got.expires = "", time.Time{}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read back\n%+v\nwant\n%+v", got, want)
	}

	r, err := s.Get(testCtx, "prs/7/100/5")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(r.Value, &doc); err != nil {
		t.Fatal(err)
	}
	for field, value := range map[string]any{
		"installation_id": 7.0, "repository_id": 100.0, "number": 5.0, "repository": "acme/api",
		"author_id": 42.0, "state": "merged", "merge_sha": "def456", "merged_at": "2026-12-17T12:00:00Z",
		"approval_seq":      2.0,
		"approving_reviews": []any{"PRR_c", "PRR_d"},
		"approvals": []any{
			map[string]any{"team": 0.0, "state": "given", "seq": 2.0},
			map[string]any{"team": 9.0, "state": "needed_again", "seq": 1.0, "reviewer_ids": []any{11.0}},
		},
		"change_requests": []any{"PRR_a", "PRR_b"}, "changes_head": "abc", "teams": []any{9.0},
	} {
		if !reflect.DeepEqual(doc[field], value) {
			t.Errorf("%s = %#v, want %#v", field, doc[field], value)
		}
	}
}

func TestPRWithNothingSetReadsBackEmpty(t *testing.T) {
	db, s := newDB(t)
	mustSavePR(t, db, PullRequest{Ref: pr5, State: PROpen})
	got := mustPR(t, db, pr5)
	if got.Labels == nil || got.Teams == nil || got.Approvers == nil || got.ChangeRequests == nil || !got.MergedAt.IsZero() || !got.ClosedAt.IsZero() {
		t.Errorf("read back %+v", got)
	}
	r, _ := s.Get(testCtx, "prs/7/100/5")
	var doc map[string]any
	if err := json.Unmarshal(r.Value, &doc); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"merge_sha", "merged_at", "closed_at"} {
		if _, ok := doc[field]; ok {
			t.Errorf("%s stored for an open PR", field)
		}
	}
}

// routedPR has every field that a pull request's record holds for the router.
func routedPR() PullRequest {
	pr := samplePR(pr5)
	pr.ApprovingReviews, pr.ChangeRequests = []string{}, []string{"R2"}
	pr.Approvals = []Approval{{Team: 9, State: ApprovalGiven, Seq: 1, Reviewers: []GitHubUserID{11}, Approvers: []Approver{{ID: 11, Login: "alice"}}}}
	pr.Round = 2
	pr.Requests = []ChangeRequest{{ReviewerID: 12, Login: "bob", Review: "R2", URL: "https://github.com/r2", Text: "Please add a test.", TextCut: true}}
	pr.Channels = []PRChannel{{Delivery: "slack", Channel: "C1", Rule: 3, Matched: true, Queued: queuedAt}, {Delivery: "slack", Channel: "C2", Rule: 4}}
	pr.Checks = HeadChecks{Head: "abc123", Failed: []FailedCheck{{Name: "lint", Result: "FAILURE", Required: true, URL: "https://ci/lint"}}, Queued: closed}
	pr.Runs = []FailedRun{{ID: 77, Workflow: "Deploy", Branch: "main", Commit: "mmm", URL: "https://ci/77"}}
	pr.Description, pr.DescriptionCut = "Limits each client.", true
	pr.AuthorURL, pr.AuthorAvatar = "https://github.com/octocat", "https://avatars/42"
	pr.ReadyAt, pr.UpdatedAt = closed, closed.Add(time.Minute)
	pr.Life, pr.Saved = "9f3k2c", queuedAt
	pr.Owed = []Entry{{QueuePlace: QueuePlace{Delivery: "slack", Destination: "C1", Saved: queuedAt, PR: pr5, N: 1},
		Event: EventMerged, Key: MergedKey, Life: "9f3k2c", Rule: 3, Queued: queuedAt, Happened: closed}}
	return pr
}

func TestPRFieldsForTheRouter(t *testing.T) {
	db, s := newDB(t)
	want := routedPR()
	mustSavePR(t, db, want)
	got := mustPR(t, db, pr5)
	got.version = ""
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read back\n%+v\nwant\n%+v", got, want)
	}
	r, err := s.Get(testCtx, "prs/7/100/5")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(r.Value, &doc); err != nil {
		t.Fatal(err)
	}
	fields := map[string]string{
		"approvals": `[{"team":9,"state":"given","seq":1,"reviewer_ids":[11],"approved_by":[{"id":11,"login":"alice"}]}]`,
		"round":     `2`,
		"requests":  `[{"reviewer_id":12,"login":"bob","review":"R2","url":"https://github.com/r2","text":"Please add a test.","text_cut":true}]`,
		"channels": `[{"delivery":"slack","channel":"C1","rule":3,"matched":true,"queued":"2026-12-24T10:15:02.123Z"},` +
			`{"delivery":"slack","channel":"C2","rule":4,"matched":false}]`,
		"checks":          `{"head":"abc123","failed":[{"name":"lint","result":"FAILURE","required":true,"url":"https://ci/lint"}],"queued":"2026-12-17T12:00:00Z"}`,
		"runs":            `[{"run":77,"workflow":"Deploy","branch":"main","commit":"mmm","url":"https://ci/77"}]`,
		"description":     `"Limits each client."`,
		"ready_at":        `"2026-12-17T12:00:00Z"`,
		"updated_at":      `"2026-12-17T12:01:00Z"`,
		"description_cut": `true`,
		"author_url":      `"https://github.com/octocat"`,
		"author_avatar":   `"https://avatars/42"`,
		"life":            `"9f3k2c"`,
		"saved":           `"2026-12-24T10:15:02.123Z"`,
		"owed": `[{"delivery":"slack","destination":"C1","saved":"2026-12-24T10:15:02.123Z","n":1,` +
			`"event":"merged","key":"merged","life":"9f3k2c","rule":3,"queued":"2026-12-24T10:15:02.123Z","happened":"2026-12-17T12:00:00Z"}]`,
	}
	for field, value := range fields {
		if string(doc[field]) != value {
			t.Errorf("%s =\n%s\nwant\n%s", field, doc[field], value)
		}
	}

	// A record that has none of them holds none of the fields.
	b := mustJSON(t, samplePR(pr5).doc())
	doc = nil
	if err := json.Unmarshal([]byte(b), &doc); err != nil {
		t.Fatal(err)
	}
	for field := range fields {
		if v, found := doc[field]; found {
			t.Errorf("%s is stored as %s with nothing to hold", field, v)
		}
	}
}

// A record from before PullCue kept GitHub's update time has none, which is earlier
// than any that GitHub gives, and one is saved over it.
func TestPRWithoutAnUpdateTime(t *testing.T) {
	db, s := newDB(t)
	stored := mustJSON(t, samplePR(pr5).doc())
	if strings.Contains(stored, "updated_at") {
		t.Fatalf("the old record has an update time: %s", stored)
	}
	if _, err := s.Put(testCtx, store.Record{Key: "prs/7/100/5", Value: []byte(stored)}); err != nil {
		t.Fatal(err)
	}
	pr := mustPR(t, db, pr5)
	if !pr.UpdatedAt.IsZero() || pr.Title != "Add rate limiting" {
		t.Errorf("read %+v, want no update time", pr)
	}
	pr.UpdatedAt = closed.In(time.FixedZone("", 3600))
	mustSavePR(t, db, pr)
	if got := mustPR(t, db, pr5).UpdatedAt; got != closed {
		t.Errorf("update time %v, want %v", got, closed)
	}
}

// A record of 0.1.0 can name commits whose kept failures were still to be looked up. It
// reads as any other, and the next save leaves them out.
func TestPRThatNamesCommitsToLookUp(t *testing.T) {
	db, s := newDB(t)
	stored := mustJSON(t, routedPR().doc())
	old := strings.TrimSuffix(stored, "}") + `,"look":["abc123","mmm"]}`
	if _, err := s.Put(testCtx, store.Record{Key: "prs/7/100/5", Value: []byte(old)}); err != nil {
		t.Fatal(err)
	}
	pr := mustPR(t, db, pr5)
	if !pr.Same(routedPR()) {
		t.Errorf("read\n%+v\nwant\n%+v", pr, routedPR())
	}
	mustSavePR(t, db, pr)
	if r, err := s.Get(testCtx, "prs/7/100/5"); err != nil || string(r.Value) != stored {
		t.Errorf("saved as %s, %v; want %s", r.Value, err, stored)
	}
}

func TestSame(t *testing.T) {
	db, _ := newDB(t)
	mustSavePR(t, db, routedPR())
	read := mustPR(t, db, pr5)
	if !read.Same(routedPR()) {
		t.Error("a record is not the same as what it was saved from")
	}
	for name, change := range map[string]func(*PullRequest){
		"title":  func(pr *PullRequest) { pr.Title = "Another" },
		"update": func(pr *PullRequest) { pr.UpdatedAt = pr.UpdatedAt.Add(time.Second) },
		"checks": func(pr *PullRequest) { pr.Checks.Failed = nil },
		"saved":  func(pr *PullRequest) { pr.Saved = pr.Saved.Add(time.Millisecond) },
		"expiry": func(pr *PullRequest) { *pr = pr.ExpiringAt(closed) },
	} {
		pr := routedPR()
		change(&pr)
		if read.Same(pr) {
			t.Errorf("a change of the %s is the same", name)
		}
	}
}

func TestExpiringAt(t *testing.T) {
	db, s := newDB(t)
	pr := mustSavePR(t, db, samplePR(pr5).ExpiringAt(closed))
	expires := func() time.Time {
		r, err := s.Get(testCtx, "prs/7/100/5")
		if err != nil {
			t.Fatal(err)
		}
		return r.Expires
	}
	if got := expires(); !got.Equal(closed) {
		t.Errorf("expires %v, want %v", got, closed)
	}
	mustSavePR(t, db, pr.ExpiringAt(time.Time{}))
	if got := expires(); !got.IsZero() {
		t.Errorf("expires %v, want never", got)
	}
}

func TestSavePRRefusesNoRef(t *testing.T) {
	db, _ := newDB(t)
	for _, ref := range []PRRef{{}, {Installation: 7, Repository: 100}, {Installation: 7, Number: 5}, {Repository: 100, Number: 5}} {
		if _, err := db.SavePR(testCtx, PullRequest{Ref: ref}); err == nil {
			t.Errorf("saved a PR with ref %+v", ref)
		}
	}
}

func TestSavePRConflicts(t *testing.T) {
	db, _ := newDB(t)

	// Two webhooks each find no record and create one: the second loses.
	first := samplePR(pr5)
	mustSavePR(t, db, first)
	if _, err := db.SavePR(testCtx, first); !errors.Is(err, ErrConflict) {
		t.Fatalf("second create: err %v, want ErrConflict", err)
	}

	// Two webhooks read the same version: the first write wins.
	a := mustPR(t, db, pr5)
	b := mustPR(t, db, pr5)
	a.Title = "a"
	a = mustSavePR(t, db, a)
	b.Title = "b"
	if _, err := db.SavePR(testCtx, b); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale write: err %v, want ErrConflict", err)
	}

	// The version SavePR returns is the one stored, so it can write again.
	a.Title = "a2"
	mustSavePR(t, db, a)
	if got := mustPR(t, db, pr5).Title; got != "a2" {
		t.Errorf("title = %q", got)
	}

	// A record deleted since it was read is a conflict too.
	c := mustPR(t, db, pr5)
	if err := db.DeleteRepository(testCtx, 7, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SavePR(testCtx, c); !errors.Is(err, ErrConflict) {
		t.Fatalf("write after delete: err %v, want ErrConflict", err)
	}
}

func TestSavePRAtOnce(t *testing.T) {
	db, _ := newDB(t)
	mustSavePR(t, db, samplePR(pr5))
	read := mustPR(t, db, pr5)

	const n = 20
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for range n {
		wg.Go(func() {
			if _, err := db.SavePR(testCtx, read); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			} else if !errors.Is(err, ErrConflict) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("%d writes of one version succeeded, want 1", wins)
	}
}

func TestHeadPointers(t *testing.T) {
	db, s := newDB(t)
	for _, step := range []struct {
		ref PRRef
		sha string
	}{{pr5, "aaa"}, {pr15, "aaa"}, {pr5, "bbb"}, {otherPR, "aaa"}} {
		if err := db.PutHead(testCtx, step.ref, step.sha); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.PutHead(testCtx, pr5, ""); err == nil {
		t.Error("wrote a head pointer with no commit")
	}

	got, err := db.PRsWithHead(testCtx, 7, 100, "aaa")
	if err != nil {
		t.Fatal(err)
	}
	if want := []PRRef{pr15, pr5}; !reflect.DeepEqual(got, want) {
		t.Errorf("PRs with head aaa = %v, want %v (key order)", got, want)
	}

	got, _ = db.PRsWithHead(testCtx, 7, 100, "aa")
	if len(got) != 0 {
		t.Errorf("a commit prefix matched %v", got)
	}
	got, _ = db.PRsWithHead(testCtx, 7, 100, "ccc")
	if len(got) != 0 {
		t.Errorf("an unknown commit matched %v", got)
	}

	wantKeys := []string{"heads/7/100/aaa/15", "heads/7/100/aaa/5", "heads/7/100/bbb/5", "heads/7/200/aaa/5"}
	if got := keys(t, s, "heads/"); !slices.Equal(got, wantKeys) {
		t.Errorf("keys = %v, want %v", got, wantKeys)
	}
}

func TestMergePointer(t *testing.T) {
	db, s := newDB(t)
	if err := db.PutMerge(testCtx, pr5, "mmm"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutMerge(testCtx, pr5, ""); err == nil {
		t.Error("wrote a merge pointer with no commit")
	}
	ref, found, err := db.MergedPR(testCtx, 7, 100, "mmm")
	if err != nil || !found || ref != pr5 {
		t.Errorf("merged PR = %v, %v, %v", ref, found, err)
	}
	if _, found, _ := db.MergedPR(testCtx, 7, 200, "mmm"); found {
		t.Error("found a merge pointer in another repository")
	}
	r, _ := s.Get(testCtx, "merges/7/100/mmm")
	if string(r.Value) != `{"number":5}` {
		t.Errorf("merge pointer = %s", r.Value)
	}
}

// mergeOf is the merge commit that seedPR gives a pull request.
func mergeOf(ref PRRef) string {
	return "merge-" + ref.Repository.String() + "-" + strconv.Itoa(ref.Number)
}

// seedPR writes a pull request and every kind of record that is stored for it and
// goes with it.
func seedPR(t *testing.T, db *DB, ref PRRef) {
	t.Helper()
	mustSavePR(t, db, samplePR(ref))
	for _, sha := range []string{"head1", "head2"} {
		if err := db.PutHead(testCtx, ref, sha); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.PutMerge(testCtx, ref, mergeOf(ref)); err != nil {
		t.Fatal(err)
	}
	mustSaveShown(t, db, Shown{PR: ref, Delivery: "slack", Destination: "C1", Life: "x"})
}

// sweptPR seeds a pull request that expires at closed, and one that does not.
func sweptPR(t *testing.T, db *DB) {
	t.Helper()
	for _, ref := range []PRRef{pr5, pr15} {
		seedPR(t, db, ref)
		pr := mustPR(t, db, ref)
		pr.MergeSHA = mergeOf(ref)
		if ref == pr5 {
			pr = pr.ExpiringAt(closed)
		}
		mustSavePR(t, db, pr)
	}
}

// The sweep deletes with a pull request's record everything stored about it, and
// nothing about another.
func TestSweepPR(t *testing.T) {
	db, s := newDB(t)
	sweptPR(t, db)
	all := keys(t, s, "")
	if err := db.Sweep(testCtx, closed); err != nil {
		t.Fatal(err)
	}
	if got := keys(t, s, ""); !slices.Equal(got, all) {
		t.Errorf("left before the expiry %v, want %v", got, all)
	}
	if err := db.Sweep(testCtx, closed.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	want := []string{"heads/7/100/head1/15", "heads/7/100/head2/15", "merges/7/100/merge-100-15", "prs/7/100/15", "shown/7/100/15/slack/C1"}
	if got := keys(t, s, ""); !slices.Equal(got, want) {
		t.Errorf("left %v, want %v", got, want)
	}
}

// The record goes last. A sweep that stops at any delete leaves it, and the next
// sweep does the rest.
func TestSweepPRThatStops(t *testing.T) {
	stopped := errors.New("stopped")
	for n := 0; ; n++ {
		m := store.NewMemory()
		s := &stoppingStore{Memory: m, left: n, err: stopped}
		sweptPR(t, New(m))
		err := New(s).Sweep(testCtx, closed.Add(time.Second))
		if err == nil {
			if n < 5 {
				t.Errorf("the sweep made %d deletes, want 5 or more", n)
			}
			return
		}
		if !errors.Is(err, stopped) {
			t.Fatal(err)
		}
		if _, found, err := New(m).PR(testCtx, pr5); err != nil || !found {
			t.Errorf("stopped after %d deletes: the record is found %v, %v", n, found, err)
		}
		if err := New(m).Sweep(testCtx, closed.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if got := keys(t, m, ""); len(got) != 5 {
			t.Errorf("stopped after %d deletes, and swept again: left %v", n, got)
		}
	}
}

// readsStore counts the records that are read.
type readsStore struct {
	*store.Memory
	reads int
}

func (s *readsStore) Get(ctx context.Context, key string) (store.Record, error) {
	s.reads++
	return s.Memory.Get(ctx, key)
}

func (s *readsStore) List(ctx context.Context, prefix string) ([]store.Record, error) {
	recs, err := s.Memory.List(ctx, prefix)
	s.reads += len(recs)
	return recs, err
}

// What a sweep reads grows with what is stored, and not with that many times the
// pull requests that expire.
func TestTheReadsOfASweep(t *testing.T) {
	s := &readsStore{Memory: store.NewMemory()}
	db := New(s)
	const all, expired = 500, 100
	for n := 1; n <= all; n++ {
		ref := PRRef{Installation: 7, Repository: 100, Number: n}
		pr := samplePR(ref)
		if n <= expired {
			pr = pr.ExpiringAt(closed)
		}
		mustSavePR(t, db, pr)
		for _, sha := range []string{"head1", "head2"} {
			if err := db.PutHead(testCtx, ref, sha); err != nil {
				t.Fatal(err)
			}
		}
	}
	s.reads = 0
	if err := db.Sweep(testCtx, closed.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	// The pointers once, and each expired record. The store finds those by itself.
	if want := 2*all + expired; s.reads != want {
		t.Errorf("read %d records, want %d", s.reads, want)
	}
	if got := len(keys(t, s, "heads/")); got != 2*(all-expired) {
		t.Errorf("%d head pointers are left, want %d", got, 2*(all-expired))
	}
}

// stoppingStore makes left deletes, and then none.
type stoppingStore struct {
	*store.Memory
	left int
	err  error
}

func (s *stoppingStore) Delete(ctx context.Context, key string) error {
	if s.left == 0 {
		return s.err
	}
	s.left--
	return s.Memory.Delete(ctx, key)
}

// A pull request that is opened again between the sweep's read of the keys and
// its turn is kept.
func TestSweepPROpenedAgain(t *testing.T) {
	m := &onDelete{Memory: store.NewMemory()}
	db := New(m)
	m.before = func(string) {}
	sweptPR(t, db)
	// The state of a link goes first, and pr5 is opened again then.
	if _, err := db.ClaimLinkState(testCtx, "state-1", closed); err != nil {
		t.Fatal(err)
	}
	m.before = func(key string) {
		if !strings.HasPrefix(key, linkStatesPrefix) {
			t.Errorf("deleted %s", key)
			return
		}
		mustSavePR(t, db, mustPR(t, db, pr5).ExpiringAt(time.Time{}))
	}
	if err := db.sweepPR(testCtx, "prs/7/100/99", closed.Add(time.Hour), nil); err != nil {
		t.Errorf("sweeping a record that has gone: %v", err)
	}
	if err := db.Sweep(testCtx, closed.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := keys(t, m, "shown/"); len(got) != 2 {
		t.Errorf("shown records %v, want both", got)
	}
}

func TestDeleteRepositoryAndInstallation(t *testing.T) {
	db, s := newDB(t)
	seedPR(t, db, pr5)
	seedPR(t, db, pr15)
	seedPR(t, db, otherPR)
	seedPR(t, db, otherIn)
	if _, _, err := db.PutLink(testCtx, link(42, "octocat", alice)); err != nil {
		t.Fatal(err)
	}
	mustCreatePersonRepo(t, db, samplePersonRepo(42, 100))
	for _, ref := range []PRRef{pr5, otherPR, otherIn} {
		keepAs010(t, s, fmt.Sprintf("%d/%d", ref.Installation, ref.Repository), closed)
		if err := db.Queue(testCtx, sampleEntry(ref, "C1", queuedAt)); err != nil {
			t.Fatal(err)
		}
	}

	if err := db.DeleteRepository(testCtx, 7, 100); err != nil {
		t.Fatal(err)
	}
	for _, k := range keys(t, s, "") {
		if _, rest, _ := strings.Cut(k, "/"); strings.HasPrefix(rest+"/", "7/100/") {
			t.Errorf("%s left after the repository was deleted", k)
		}
	}
	if _, found, _ := db.PR(testCtx, otherPR); !found {
		t.Error("another repository's PR was deleted")
	}
	if got := keys(t, s, "shown/7/200/"); len(got) != 1 {
		t.Errorf("another repository's shown records = %v", got)
	}

	if err := db.DeleteInstallation(testCtx, 7); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"heads/8/300/head1/5", "heads/8/300/head2/5", "links/42", "links_by_chat/T1/U1/42", "looks/8/300",
		"merges/8/300/merge-300-5", "people_repos/42/100", "prs/8/300/5",
		// The queue's entries stay. A worker finds that their pull requests have gone.
		"queue/slack/C1/2026-12-24T10:15:02.123Z/7/100/5/000", "queue/slack/C1/2026-12-24T10:15:02.123Z/7/200/5/000", "queue/slack/C1/2026-12-24T10:15:02.123Z/8/300/5/000",
		"repo_people/100/42", "shown/8/300/5/slack/C1", "unmatched/8/300/aaa/checks",
	}
	if got := keys(t, s, ""); !slices.Equal(got, want) {
		t.Errorf("keys after deleting installation 7 =\n%v\nwant\n%v", got, want)
	}
}

// A deletion that fails part way leaves the records of pull requests, by which the daily
// comparison finds the repository, until nothing else is left.
func TestDeleteRepositoryPartWay(t *testing.T) {
	for left := 0; ; left++ {
		s := &stoppingStore{Memory: store.NewMemory(), left: 100, err: errBroken}
		db := New(s)
		seedPR(t, db, pr5)
		s.left = left
		err := db.DeleteRepository(testCtx, 7, 100)
		if err == nil {
			if left < 5 {
				t.Fatalf("the repository was deleted with %d deletions", left)
			}
			return
		}
		repos, lerr := db.RepositoriesOf(testCtx, 7)
		if lerr != nil {
			t.Fatal(lerr)
		}
		if rest := keys(t, s, ""); len(rest) > 0 && len(repos) != 1 {
			t.Errorf("after %d deletions nothing leads to %v", left, rest)
		}
	}
}

// What people have been told goes just before the pull request's record. A pass in between
// finds that record and takes it that nobody has been told anything, so the time between
// the two is kept short. It is not nothing.
func TestDeleteRepositoryOrder(t *testing.T) {
	var kinds []string
	m := &onDelete{Memory: store.NewMemory()}
	db := New(m)
	seedPR(t, db, pr5)
	m.before = func(key string) {
		kind, _, _ := strings.Cut(key, "/")
		kinds = append(kinds, kind+"/")
	}
	if err := db.DeleteRepository(testCtx, 7, 100); err != nil {
		t.Fatal(err)
	}
	if want := []string{looksPrefix, headsPrefix, headsPrefix, mergePrefix, shownPrefix, prsPrefix}; !slices.Equal(kinds, want) {
		t.Errorf("deleted in the order %v, want %v", kinds, want)
	}
}

func TestDeletionThatIsStopped(t *testing.T) {
	stopped, stop := context.WithCancel(testCtx)
	m := &onDelete{Memory: store.NewMemory()}
	db := New(m)
	mustSavePR(t, db, samplePR(pr5))
	mustSavePR(t, db, samplePR(pr15))
	m.before = func(key string) {
		if strings.HasPrefix(key, prsPrefix) {
			stop()
		}
	}
	if err := db.DeleteRepository(stopped, 7, 100); !errors.Is(err, context.Canceled) {
		t.Errorf("DeleteRepository = %v, want it stopped", err)
	}
	if got := keys(t, m, ""); len(got) != 1 {
		t.Errorf("left %v, want the second pull request", got)
	}
}

func TestRepositoriesOf(t *testing.T) {
	db, s := newDB(t)
	for _, ref := range []PRRef{pr5, pr15, otherPR, otherIn, {Installation: 70, Repository: 9, Number: 1}} {
		pr := samplePR(ref)
		pr.Repository = fmt.Sprintf("acme/r%d", ref.Repository)
		mustSavePR(t, db, pr)
	}
	if _, err := s.Create(testCtx, store.Record{Key: "prs/7/400/1", Value: []byte(`[]`)}); err != nil {
		t.Fatal(err)
	}
	got, err := db.RepositoriesOf(testCtx, 7)
	if want := map[RepositoryID]string{100: "acme/r100", 200: "acme/r200", 400: ""}; err != nil || !maps.Equal(got, want) {
		t.Errorf("RepositoriesOf(7) = %v, %v; want %v", got, err, want)
	}
	if got, err := db.RepositoriesOf(testCtx, 9); err != nil || len(got) != 0 {
		t.Errorf("RepositoriesOf(9) = %v, %v; want none", got, err)
	}
	if _, err := s.Create(testCtx, store.Record{Key: "prs/7/x/1", Value: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if got, err := db.RepositoriesOf(testCtx, 7); err == nil {
		t.Errorf("RepositoriesOf(7) with a key that names no repository = %v, and no error", got)
	}
}

// A worker that writes a shown record while the repository is being removed leaves
// none behind: one written before the pull request's record goes is deleted too.
func TestDeleteRepositoryFindsAShownRecordWrittenMeanwhile(t *testing.T) {
	m := &onDelete{Memory: store.NewMemory()}
	db := New(m)
	mustSavePR(t, db, samplePR(pr5))
	m.before = func(key string) {
		if key == "prs/7/100/5" {
			mustSaveShown(t, db, Shown{PR: pr5, Delivery: "slack", Destination: "C1", Life: "x"})
		}
	}
	if err := db.DeleteRepository(testCtx, 7, 100); err != nil {
		t.Fatal(err)
	}
	if left := keys(t, m, ""); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// onDelete is a store that calls a function before each Delete.
type onDelete struct {
	*store.Memory
	before func(key string)
}

func (s *onDelete) Delete(ctx context.Context, key string) error {
	s.before(key)
	return s.Memory.Delete(ctx, key)
}

func TestLabelsMatch(t *testing.T) {
	pr := PullRequest{Labels: []string{"backend", "Urgent"}}
	tests := []struct {
		name             string
		require, exclude []string
		want             bool
	}{
		{"no filters", nil, nil, true},
		{"required present", []string{"backend"}, nil, true},
		{"required in another case", []string{"URGENT", "Backend"}, nil, true},
		{"required missing", []string{"backend", "frontend"}, nil, false},
		{"excluded absent", nil, []string{"wontfix"}, true},
		{"excluded present", nil, []string{"urgent"}, false},
		{"both", []string{"backend"}, []string{"wontfix"}, true},
		{"both, excluded present", []string{"backend"}, []string{"BACKEND"}, false},
	}
	for _, tt := range tests {
		if got := pr.LabelsMatch(tt.require, tt.exclude); got != tt.want {
			t.Errorf("%s: LabelsMatch = %v, want %v", tt.name, got, tt.want)
		}
	}
	if (PullRequest{}).LabelsMatch([]string{"backend"}, nil) {
		t.Error("a PR with no labels has a required one")
	}
}

// Builds before the first release kept reviewers by login, under other names. Such
// a record reads as one with no reviewers on record.
func TestPRWithReviewersByLogin(t *testing.T) {
	db, s := newDB(t)
	const old = `{"installation_id":7,"repository_id":100,"number":5,"state":"open",
		"approvals":[{"team":9,"state":"given","seq":1,"reviewers":["alice"],"approvers":["alice"]}],
		"requests":[{"login":"bob","review":"R2"}]}`
	if _, err := s.Create(testCtx, store.Record{Key: "prs/7/100/5", Value: []byte(old)}); err != nil {
		t.Fatal(err)
	}
	pr := mustPR(t, db, pr5)
	if want := []Approval{{Team: 9, State: ApprovalGiven, Seq: 1}}; !reflect.DeepEqual(pr.Approvals, want) {
		t.Errorf("approvals %+v, want %+v", pr.Approvals, want)
	}
	if want := []ChangeRequest{{Login: "bob", Review: "R2"}}; !reflect.DeepEqual(pr.Requests, want) {
		t.Errorf("requests %+v, want %+v", pr.Requests, want)
	}
}
