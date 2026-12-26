package records

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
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
	want.Approvals = []Approval{{State: ApprovalGiven, Seq: 2}, {Team: 9, State: ApprovalNeededAgain, Seq: 1, Reviewers: []string{"alice"}}}
	want.ChangeRequests = []string{"PRR_a", "PRR_b"}
	want.ChangesHead, want.ChangesTold = "abc", []string{"carol", "bob"}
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
			map[string]any{"team": 9.0, "state": "needed_again", "seq": 1.0, "reviewers": []any{"alice"}},
		},
		"change_requests": []any{"PRR_a", "PRR_b"}, "changes_head": "abc", "changes_told": []any{"carol", "bob"}, "teams": []any{9.0},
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
	pr.Approvals = []Approval{{Team: 9, State: ApprovalGiven, Seq: 1, Reviewers: []string{"alice"}, Approvers: []string{"alice"}}}
	pr.Round = 2
	pr.Requests = []ChangeRequest{{Login: "bob", Review: "R2", URL: "https://github.com/r2"}}
	pr.Channels = []PRChannel{{Delivery: "slack", Channel: "C1", Rule: 3, Matched: true, Queued: queuedAt}, {Delivery: "slack", Channel: "C2", Rule: 4}}
	pr.Checks = HeadChecks{Head: "abc123", Failed: []FailedCheck{{Name: "lint", Result: "FAILURE", Required: true, URL: "https://ci/lint"}}}
	pr.Runs = []FailedRun{{ID: 77, Workflow: "Deploy", Branch: "main", Commit: "mmm", URL: "https://ci/77"}}
	pr.Description, pr.DescriptionCut = "Limits each client.", true
	pr.AuthorURL, pr.AuthorAvatar = "https://github.com/octocat", "https://avatars/42"
	pr.Life, pr.Saved = "9f3k2c", queuedAt
	pr.Look = []string{"abc123", "mmm"}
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
		"approvals": `[{"team":9,"state":"given","seq":1,"reviewers":["alice"],"approvers":["alice"]}]`,
		"round":     `2`,
		"requests":  `[{"login":"bob","review":"R2","url":"https://github.com/r2"}]`,
		"channels": `[{"delivery":"slack","channel":"C1","rule":3,"matched":true,"queued":"2026-12-24T10:15:02.123Z"},` +
			`{"delivery":"slack","channel":"C2","rule":4,"matched":false}]`,
		"checks":          `{"head":"abc123","failed":[{"name":"lint","result":"FAILURE","required":true,"url":"https://ci/lint"}]}`,
		"runs":            `[{"run":77,"workflow":"Deploy","branch":"main","commit":"mmm","url":"https://ci/77"}]`,
		"description":     `"Limits each client."`,
		"description_cut": `true`,
		"author_url":      `"https://github.com/octocat"`,
		"author_avatar":   `"https://avatars/42"`,
		"life":            `"9f3k2c"`,
		"look":            `["abc123","mmm"]`,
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

func TestSame(t *testing.T) {
	db, _ := newDB(t)
	mustSavePR(t, db, routedPR())
	read := mustPR(t, db, pr5)
	if !read.Same(routedPR()) {
		t.Error("a record is not the same as what it was saved from")
	}
	for name, change := range map[string]func(*PullRequest){
		"title":  func(pr *PullRequest) { pr.Title = "Another" },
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

func TestSavePRKeepsExpiry(t *testing.T) {
	db, s := newDB(t)
	mustSavePR(t, db, samplePR(pr5))
	if err := db.SetPRExpiry(testCtx, pr5, closed); err != nil {
		t.Fatal(err)
	}
	pr := mustPR(t, db, pr5)
	pr.Title = "changed"
	mustSavePR(t, db, pr)
	r, _ := s.Get(testCtx, "prs/7/100/5")
	if !r.Expires.Equal(closed) {
		t.Errorf("expiry after a save = %v, want %v", r.Expires, closed)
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

	// A push moves PR 5 to bbb: the old pointer goes.
	if err := db.DeleteHead(testCtx, pr5, "aaa"); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteHead(testCtx, pr5, ""); err != nil {
		t.Errorf("deleting no head: %v", err)
	}
	got, _ = db.PRsWithHead(testCtx, 7, 100, "aaa")
	if want := []PRRef{pr15}; !reflect.DeepEqual(got, want) {
		t.Errorf("PRs with head aaa = %v, want %v", got, want)
	}
	got, _ = db.PRsWithHead(testCtx, 7, 100, "aa")
	if len(got) != 0 {
		t.Errorf("a commit prefix matched %v", got)
	}
	got, _ = db.PRsWithHead(testCtx, 7, 100, "ccc")
	if len(got) != 0 {
		t.Errorf("an unknown commit matched %v", got)
	}

	wantKeys := []string{"heads/7/100/aaa/15", "heads/7/100/bbb/5", "heads/7/200/aaa/5"}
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

// A webhook still working on a pull request can write its pointers after
// another has closed the pull request and given them an expiry. Writing a
// pointer that is already there keeps that expiry, so the pointer is still
// swept.
func TestPointersWrittenAgainKeepTheirExpiry(t *testing.T) {
	db, s := newDB(t)
	mustSavePR(t, db, samplePR(pr5))
	if err := db.PutHead(testCtx, pr5, "hhh"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutMerge(testCtx, pr5, "mmm"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetPRExpiry(testCtx, pr5, closed); err != nil {
		t.Fatal(err)
	}
	if err := db.PutHead(testCtx, pr5, "hhh"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutMerge(testCtx, pr5, "mmm"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"heads/7/100/hhh/5", "merges/7/100/mmm"} {
		r, err := s.Get(testCtx, key)
		if err != nil {
			t.Fatal(err)
		}
		if !r.Expires.Equal(closed) {
			t.Errorf("%s expires %v after being written again, want %v", key, r.Expires, closed)
		}
	}
	if ref, found, err := db.MergedPR(testCtx, 7, 100, "mmm"); err != nil || !found || ref != pr5 {
		t.Errorf("merged PR = %v, %v, %v", ref, found, err)
	}
}

// seedPR writes a PR and every kind of record stored for it.
func seedPR(t *testing.T, db *DB, s store.Store, ref PRRef) {
	t.Helper()
	mustSavePR(t, db, samplePR(ref))
	if err := db.PutHead(testCtx, ref, "head1"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutHead(testCtx, ref, "head2"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutMerge(testCtx, ref, "merge-"+ref.Repository.String()+"-"+strconv.Itoa(ref.Number)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.Claim(testCtx, ApprovedDM(ref, 1), closed, time.Time{}); !ok || err != nil {
		t.Fatalf("claim: %v %v", ok, err)
	}
	// Channel posts are written by the rules code. Their key is all that
	// matters here.
	if _, err := s.Put(testCtx, store.Record{Key: postsPrefix + prPart(ref) + "/C1", Value: emptyValue}); err != nil {
		t.Fatal(err)
	}
}

func TestSetAndClearPRExpiry(t *testing.T) {
	db, s := newDB(t)
	seedPR(t, db, s, pr5)
	seedPR(t, db, s, pr15)
	seedPR(t, db, s, otherPR)
	mine := []string{
		"heads/7/100/head1/5", "heads/7/100/head2/5", "merges/7/100/merge-100-5",
		"posts/7/100/5/C1", "prs/7/100/5", "sent/7/100/5/dm/approved/1",
	}

	if err := db.SetPRExpiry(testCtx, pr5, closed); err != nil {
		t.Fatal(err)
	}
	expiring := func() []string {
		recs, err := s.List(testCtx, "")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range recs {
			if !r.Expires.IsZero() {
				if !r.Expires.Equal(closed) {
					t.Errorf("%s expires %v", r.Key, r.Expires)
				}
				out = append(out, r.Key)
			}
		}
		return out
	}
	if got := expiring(); !slices.Equal(got, mine) {
		t.Errorf("expiring after set =\n%v\nwant\n%v", got, mine)
	}

	// Setting it again writes nothing.
	before := mustPR(t, db, pr5)
	if err := db.SetPRExpiry(testCtx, pr5, closed); err != nil {
		t.Fatal(err)
	}
	if after := mustPR(t, db, pr5); after.version != before.version {
		t.Error("setting the same expiry wrote the record again")
	}

	// The values are untouched.
	if got := mustPR(t, db, pr5); got.Title != "Add rate limiting" || !got.expires.Equal(closed) {
		t.Errorf("PR after expiry = %+v", got)
	}

	if err := db.ClearPRExpiry(testCtx, pr5); err != nil {
		t.Fatal(err)
	}
	if got := expiring(); len(got) != 0 {
		t.Errorf("expiring after clear = %v", got)
	}
	if err := db.SetPRExpiry(testCtx, pr5, time.Time{}); err == nil {
		t.Error("SetPRExpiry took a zero time")
	}
}

func TestSetPRExpiryWithNothingStored(t *testing.T) {
	db, s := newDB(t)
	if err := db.SetPRExpiry(testCtx, pr5, closed); err != nil {
		t.Fatal(err)
	}
	if got := keys(t, s, ""); len(got) != 0 {
		t.Errorf("created %v", got)
	}
}

// racingStore changes a record between setExpiry's read and its write.
type racingStore struct {
	store.Store
	key   string
	races int
}

func (r *racingStore) Put(ctx context.Context, rec store.Record) (store.Version, error) {
	if rec.Key == r.key && rec.Version != "" && r.races > 0 {
		r.races--
		cur, err := r.Get(ctx, rec.Key)
		if err != nil {
			return "", err
		}
		if _, err := r.Store.Put(ctx, store.Record{Key: cur.Key, Value: cur.Value, Expires: cur.Expires}); err != nil {
			return "", err
		}
	}
	return r.Store.Put(ctx, rec)
}

func TestSetPRExpiryConflict(t *testing.T) {
	m := store.NewMemory()
	rs := &racingStore{Store: m, key: "prs/7/100/5", races: 1}
	db := New(rs)
	mustSavePR(t, db, samplePR(pr5))
	if err := db.SetPRExpiry(testCtx, pr5, closed); !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if r, _ := m.Get(testCtx, "prs/7/100/5"); !r.Expires.IsZero() {
		t.Errorf("expiry = %v after a conflict, want the other write kept", r.Expires)
	}
	if err := db.SetPRExpiry(testCtx, pr5, closed); err != nil {
		t.Fatal(err)
	}
	if r, _ := m.Get(testCtx, "prs/7/100/5"); !r.Expires.Equal(closed) {
		t.Errorf("expiry = %v", r.Expires)
	}
}

// The pull request's record changes last, so a failure part-way leaves it as
// it was, and the next try does the rest.
func TestPRExpiryWritesThePullRequestLast(t *testing.T) {
	for _, set := range []bool{true, false} {
		m := store.NewMemory()
		rs := &racingStore{Store: m, key: "sent/7/100/5/dm/approved/1"}
		db := New(rs)
		seedPR(t, db, m, pr5)
		if !set {
			if err := db.SetPRExpiry(testCtx, pr5, closed); err != nil {
				t.Fatal(err)
			}
		}
		before, after := closed, time.Time{}
		change := db.ClearPRExpiry
		if set {
			before, after = time.Time{}, closed
			change = func(ctx context.Context, ref PRRef) error { return db.SetPRExpiry(ctx, ref, closed) }
		}

		rs.races = 1
		if err := change(testCtx, pr5); !errors.Is(err, ErrConflict) {
			t.Fatalf("set %v: err = %v, want ErrConflict", set, err)
		}
		if r, _ := m.Get(testCtx, "prs/7/100/5"); !r.Expires.Equal(before) {
			t.Errorf("set %v: the pull request's expiry = %v after a failure part-way, want %v", set, r.Expires, before)
		}
		if err := change(testCtx, pr5); err != nil {
			t.Fatal(err)
		}
		for _, k := range keys(t, m, "") {
			if r, _ := m.Get(testCtx, k); !r.Expires.Equal(after) {
				t.Errorf("set %v: %s expires %v, want %v", set, k, r.Expires, after)
			}
		}
	}
}

func TestDeleteRepositoryAndInstallation(t *testing.T) {
	db, s := newDB(t)
	seedPR(t, db, s, pr5)
	seedPR(t, db, s, pr15)
	seedPR(t, db, s, otherPR)
	seedPR(t, db, s, otherIn)
	if _, _, err := db.PutLink(testCtx, link(42, "octocat", alice)); err != nil {
		t.Fatal(err)
	}
	mustCreatePersonRepo(t, db, samplePersonRepo(42, 100))
	for _, ref := range []PRRef{pr5, otherPR, otherIn} {
		mustSaveShown(t, db, Shown{PR: ref, Delivery: "slack", Destination: "C1", Life: "x"})
		if err := db.Keep(testCtx, Unmatched{Installation: ref.Installation, Repository: ref.Repository, Commit: "aaa"}, closed); err != nil {
			t.Fatal(err)
		}
		if err := db.Queue(testCtx, sampleEntry(ref, "C1", queuedAt)); err != nil {
			t.Fatal(err)
		}
	}

	if err := db.DeleteRepository(testCtx, 7, 100); err != nil {
		t.Fatal(err)
	}
	for _, k := range keys(t, s, "") {
		if _, rest, _ := strings.Cut(k, "/"); strings.HasPrefix(rest, "7/100/") {
			t.Errorf("%s left after the repository was deleted", k)
		}
	}
	if _, found, _ := db.PR(testCtx, otherPR); !found {
		t.Error("another repository's PR was deleted")
	}
	if got := keys(t, s, "sent/7/200/"); len(got) != 1 {
		t.Errorf("another repository's sent records = %v", got)
	}

	if err := db.DeleteInstallation(testCtx, 7); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"heads/8/300/head1/5", "heads/8/300/head2/5", "links/42", "links_by_chat/T1/U1/42",
		"merges/8/300/merge-300-5", "people_repos/42/100", "posts/8/300/5/C1", "prs/8/300/5",
		// The queue's entries stay. A worker finds that their pull requests have gone.
		"queue/slack/C1/2026-12-24T10:15:02.123Z/7/100/5/000", "queue/slack/C1/2026-12-24T10:15:02.123Z/7/200/5/000", "queue/slack/C1/2026-12-24T10:15:02.123Z/8/300/5/000",
		"repo_people/100/42", "sent/8/300/5/dm/approved/1", "shown/8/300/5/slack/C1", "unmatched/8/300/aaa/checks",
	}
	if got := keys(t, s, ""); !slices.Equal(got, want) {
		t.Errorf("keys after deleting installation 7 =\n%v\nwant\n%v", got, want)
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

func TestSentKeys(t *testing.T) {
	for _, tc := range []struct {
		key  SentKey
		want string
	}{
		{ApprovedDM(pr5, 3), "sent/7/100/5/dm/approved/3"},
		{ChangesDM(pr5, "PRR_a"), "sent/7/100/5/dm/changes/PRR_a"},
		{ChecksDM(pr5, "abc123"), "sent/7/100/5/dm/checks/abc123"},
		{ChecksDM(pr5, "a/b"), "sent/7/100/5/dm/checks/a%2Fb"},
		{WorkflowDM(pr15, 49955157932), "sent/7/100/15/dm/workflow/49955157932"},
		{ChannelApproved(pr5, chat.Channel{ID: "C1"}, 2), "sent/7/100/5/ch/C1/approved/2"},
		{ChannelTeamApproved(pr5, chat.Channel{ID: "C1"}, 9, 2), "sent/7/100/5/ch/C1/approved/9/2"},
		{ChannelReReview(pr5, chat.Channel{ID: "C/1"}, 9, 2), "sent/7/100/5/ch/C%2F1/re_review/9/2"},
		{ChannelReReview(pr5, chat.Channel{ID: "C1"}, 0, 1), "sent/7/100/5/ch/C1/re_review/0/1"},
		{ChannelMerged(pr5, chat.Channel{ID: "C/1"}), "sent/7/100/5/ch/C%2F1/merged"},
		{ChannelClosed(pr5, chat.Channel{ID: "C1"}, time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)), "sent/7/100/5/ch/C1/closed/1797516000"},
	} {
		if got := tc.key.key(); got != tc.want {
			t.Errorf("key = %q, want %q", got, tc.want)
		}
	}
	if got := ApprovedDM(pr5, 3).String(); got != "dm/approved/3" {
		t.Errorf("String = %q", got)
	}
}

func TestClaimAndRelease(t *testing.T) {
	db, s := newDB(t)
	key := ApprovedDM(pr5, 1)
	if _, found, err := db.Sent(testCtx, key); found || err != nil {
		t.Fatalf("unclaimed: found %v, err %v", found, err)
	}

	sent, claimed, err := db.Claim(testCtx, key, linked, closed)
	if err != nil || !claimed {
		t.Fatalf("first claim: %v %v", claimed, err)
	}
	if _, claimed, err := db.Claim(testCtx, key, linked, time.Time{}); err != nil || claimed {
		t.Fatalf("second claim: %v %v", claimed, err)
	}
	r, _ := s.Get(testCtx, "sent/7/100/5/dm/approved/1")
	if !r.Expires.Equal(closed) {
		t.Errorf("claim expires %v", r.Expires)
	}

	// The message goes, and its reference is stored with the claim's version.
	sent.Ref = "D1/1.2"
	sent, err = db.PutSent(testCtx, sent)
	if err != nil {
		t.Fatal(err)
	}
	got, found, err := db.Sent(testCtx, key)
	if err != nil || !found || got.Ref != "D1/1.2" || !got.ClaimedAt.Equal(linked) || got.Key != key {
		t.Errorf("sent = %+v, %v, %v", got, found, err)
	}
	if r, _ := s.Get(testCtx, "sent/7/100/5/dm/approved/1"); !r.Expires.Equal(closed) {
		t.Errorf("expiry lost on PutSent: %v", r.Expires)
	}

	// Release lets it be claimed again.
	if err := db.Release(testCtx, key); err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := db.Claim(testCtx, key, linked, time.Time{}); err != nil || !claimed {
		t.Fatalf("claim after release: %v %v", claimed, err)
	}
}

func TestClaimAtOnce(t *testing.T) {
	db, _ := newDB(t)
	const n = 20
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for range n {
		wg.Go(func() {
			_, claimed, err := db.Claim(testCtx, ApprovedDM(pr5, 1), linked, time.Time{})
			if err != nil {
				t.Error(err)
			}
			if claimed {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("%d claims succeeded, want 1", wins)
	}
}

func TestPutSentWithAStaleVersion(t *testing.T) {
	db, _ := newDB(t)
	key := ChecksDM(pr5, "abc")
	claim, _, err := db.Claim(testCtx, key, linked, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	claim.Ref = "D1/1.2"
	claim.Checks = []string{"build"}
	if _, err := db.PutSent(testCtx, claim); err != nil {
		t.Fatal(err)
	}

	// Two webhooks read the record and each add a check: the second loses.
	a, _, _ := db.Sent(testCtx, key)
	b, _, _ := db.Sent(testCtx, key)
	a.Checks = append(a.Checks, "test")
	if _, err := db.PutSent(testCtx, a); err != nil {
		t.Fatal(err)
	}
	b.Checks = append(b.Checks, "lint")
	if _, err := db.PutSent(testCtx, b); !errors.Is(err, ErrConflict) {
		t.Errorf("stale write: err %v, want ErrConflict", err)
	}
	if got, _, _ := db.Sent(testCtx, key); !slices.Equal(got.Checks, []string{"build", "test"}) {
		t.Errorf("checks = %v", got.Checks)
	}

	// A record that was released since it was read is not written back.
	if err := db.Release(testCtx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutSent(testCtx, a); !errors.Is(err, ErrConflict) {
		t.Errorf("write after release: err %v, want ErrConflict", err)
	}

	if _, err := db.PutSent(testCtx, Sent{Key: key}); err == nil {
		t.Error("wrote a sent record that was neither claimed nor read")
	}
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
