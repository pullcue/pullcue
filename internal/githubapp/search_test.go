// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var searchSince = time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)

// indexed is a pull request in the fake search, whose number is its place in the slice
// plus one.
type indexed struct {
	// at is the time in the search's index, and now the one that GitHub gives with it.
	at, now time.Time
	hidden  bool
}

// updatedAt is n pull requests, each updated a step before the one ahead of it, and the
// first at start.
func updatedAt(start time.Time, n int, step time.Duration) []indexed {
	prs := make([]indexed, n)
	for i := range prs {
		at := start.Add(-time.Duration(i) * step).Truncate(time.Second)
		prs[i] = indexed{at: at, now: at}
	}
	return prs
}

// searchFake answers searches as GitHub does: in the order of the index, 100 to a page
// and 10 pages at most, with no word of what the last of them leaves out. before, if not
// nil, is called with the number of the call and can refuse it.
type searchFake struct {
	t        *testing.T
	prs      []indexed
	before   func(call int) string
	searches []string
	calls    int
}

func (s *searchFake) answer(req gqlRequest) string {
	s.calls++
	if req.OperationName != "SearchPullRequests" {
		s.t.Errorf("operation %q", req.OperationName)
	}
	if s.before != nil {
		if refusal := s.before(s.calls); refusal != "" {
			return refusal
		}
	}
	query, _ := req.Variables["search"].(string)
	first := 0
	if after, ok := req.Variables["after"].(string); ok {
		first, _ = strconv.Atoi(after)
	} else {
		s.searches = append(s.searches, query)
	}
	rest, ok := strings.CutPrefix(query, "user:acme is:pr updated:")
	updated, ok2 := strings.CutSuffix(rest, " sort:updated-desc")
	if !ok || !ok2 {
		s.t.Fatalf("searched for %q", query)
	}
	from, to, bounded := strings.Cut(updated, "..")
	since, err := time.Parse(time.RFC3339, strings.TrimPrefix(from, ">="))
	until := since.AddDate(1, 0, 0)
	if bounded && err == nil {
		until, err = time.Parse(time.RFC3339, to)
	}
	if err != nil || bounded == strings.HasPrefix(from, ">=") {
		s.t.Fatalf("searched for %q: %v", query, err)
	}

	type match struct {
		number int
		indexed
	}
	var matches []match
	for i, p := range s.prs {
		if !p.at.Before(since) && !p.at.After(until) {
			matches = append(matches, match{i + 1, p})
		}
	}
	slices.SortStableFunc(matches, func(a, b match) int { return b.at.Compare(a.at) })
	matches = matches[:min(len(matches), 1000)]
	last := min(first+100, len(matches))
	nodes, hidden := []any{}, []any{}
	for i, m := range matches[min(first, last):last] {
		if m.hidden {
			nodes = append(nodes, nil)
			hidden = append(hidden, map[string]any{"type": "FORBIDDEN", "message": "x", "path": []any{"search", "nodes", i}})
			continue
		}
		nodes = append(nodes, map[string]any{"number": m.number, "state": "OPEN", "updatedAt": m.now,
			"repository": map[string]any{"databaseId": 100, "nameWithOwner": "acme/api"}})
	}
	answer := map[string]any{"data": map[string]any{"search": map[string]any{"nodes": nodes,
		"pageInfo": map[string]any{"hasNextPage": last < len(matches), "endCursor": strconv.Itoa(last)}}}}
	if len(hidden) > 0 {
		answer["errors"] = hidden
	}
	b, err := json.Marshal(answer)
	if err != nil {
		s.t.Fatal(err)
	}
	return string(b)
}

func (s *searchFake) search(t *testing.T, since time.Time) (PullRequestSearch, error) {
	t.Helper()
	s.t = t
	f := newFake(t)
	f.handleGraphQL(s.answer)
	return f.app().Client(7).SearchPullRequests(context.Background(), "acme", since)
}

// wantFound checks that the search found each of the pull requests with these numbers
// once.
func wantFound(t *testing.T, got PullRequestSearch, want []int) {
	t.Helper()
	var numbers []int
	for _, p := range got.PullRequests {
		numbers = append(numbers, p.Number)
	}
	slices.Sort(numbers)
	if !slices.Equal(numbers, want) {
		missing := slices.DeleteFunc(slices.Clone(want), func(n int) bool { return slices.Contains(numbers, n) })
		t.Errorf("found %d, want %d; missing %v", len(numbers), len(want), missing)
	}
}

func upTo(n int) []int {
	all := make([]int, n)
	for i := range all {
		all[i] = i + 1
	}
	return all
}

func TestSearchPullRequests(t *testing.T) {
	newest := searchSince.Add(24 * time.Hour)
	for _, tt := range []struct {
		n int
		// calls and searches are how many it takes.
		calls, searches int
	}{
		{0, 1, 1}, {1, 1, 1}, {100, 1, 1}, {101, 2, 1}, {900, 9, 1},
		// After ten pages GitHub does not say whether there are more.
		{950, 11, 2}, {1000, 11, 2}, {1001, 11, 2}, {1800, 19, 2}, {1950, 21, 3}, {4000, 43, 5},
	} {
		t.Run(strconv.Itoa(tt.n), func(t *testing.T) {
			s := &searchFake{prs: updatedAt(newest, tt.n, 20*time.Second)}
			got, err := s.search(t, searchSince)
			if err != nil || got.Hidden != 0 || got.Crowded != nil {
				t.Fatalf("err %v, %d hidden, crowded %v", err, got.Hidden, got.Crowded)
			}
			wantFound(t, got, upTo(tt.n))
			if s.calls != tt.calls || len(s.searches) != tt.searches {
				t.Errorf("%d calls for %d searches, want %d for %d: %q", s.calls, len(s.searches), tt.calls, tt.searches, s.searches)
			}
			if want := "user:acme is:pr updated:>=2026-12-29T09:00:00Z sort:updated-desc"; s.searches[0] != want {
				t.Errorf("searched for %q, want %q", s.searches[0], want)
			}
			if !slices.IsSortedFunc(got.PullRequests, func(a, b FoundPullRequest) int { return b.UpdatedAt.Compare(a.UpdatedAt) }) {
				t.Error("not the last updated first")
			}
		})
	}
}

// GitHub's times are whole seconds, so one that is within the second asked from counts.
func TestSearchPullRequestsAsksInUTCAndWholeSeconds(t *testing.T) {
	s := &searchFake{prs: updatedAt(searchSince, 2, time.Second)}
	got, err := s.search(t, searchSince.Add(900*time.Millisecond).In(time.FixedZone("", 2*3600)))
	if err != nil {
		t.Fatal(err)
	}
	wantFound(t, got, []int{1})
}

// Many pull requests can be updated in one second, as when a script labels them.
func TestSearchPullRequestsInOneSecond(t *testing.T) {
	at := searchSince.Add(time.Hour)
	older := updatedAt(at.Add(-time.Second), 300, time.Second)
	for _, tt := range []struct {
		name    string
		prs     []indexed
		since   time.Time
		found   int
		crowded []time.Time
	}{
		{"fewer than a search gives", slices.Concat(updatedAt(at, 900, 0), older), searchSince, 1200, nil},
		// The rest of that second cannot be reached, and what is older can.
		{"more than a search gives", slices.Concat(updatedAt(at, 1000, 0), older), searchSince, 1300, []time.Time{at}},
		{"in the first second asked for", updatedAt(at, 1000, 0), at, 1000, []time.Time{at}},
		{"across the end of a stretch", slices.Concat(updatedAt(at.Add(time.Hour), 700, time.Second), updatedAt(at, 600, 0), older), searchSince, 1600, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := (&searchFake{prs: tt.prs}).search(t, tt.since)
			if err != nil || !slices.Equal(got.Crowded, tt.crowded) {
				t.Errorf("err %v, crowded %v, want %v", err, got.Crowded, tt.crowded)
			}
			wantFound(t, got, upTo(tt.found))
		})
	}

	got, err := (&searchFake{prs: slices.Concat(updatedAt(at, 1500, 0), older)}).search(t, searchSince)
	if err != nil || !slices.Equal(got.Crowded, []time.Time{at}) || len(got.PullRequests) != 1300 {
		t.Errorf("1500 in one second and 300 before: found %d, crowded %v, err %v", len(got.PullRequests), got.Crowded, err)
	}
}

// The time that GitHub gives with a pull request is not always the one it is ordered by,
// and one that is out of place at the end of a stretch must not decide where the next
// begins.
func TestSearchPullRequestsOutOfOrder(t *testing.T) {
	newest := searchSince.Add(24 * time.Hour)
	r := rand.New(rand.NewPCG(1, 2))
	for name, change := range map[string]func([]indexed){
		"the last is newer":        func(prs []indexed) { prs[999].now = newest },
		"the last is older":        func(prs []indexed) { prs[999].now = searchSince.Add(-time.Hour) },
		"one of the last is older": func(prs []indexed) { prs[960].now = prs[960].now.Add(-10 * time.Minute) },
		"as many as were seen": func(prs []indexed) {
			for i := range prs {
				switch n := r.IntN(1000); {
				case n < 40:
					prs[i].now = prs[i].now.Add(r.N(12 * time.Hour))
				case n < 47:
					prs[i].now = prs[i].now.Add(-r.N(10 * time.Minute))
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			prs := updatedAt(newest, 4000, 20*time.Second)
			change(prs)
			s := &searchFake{prs: prs}
			got, err := s.search(t, searchSince)
			if err != nil || got.Crowded != nil || s.calls > 44 {
				t.Errorf("err %v, crowded %v, %d calls", err, got.Crowded, s.calls)
			}
			wantFound(t, got, upTo(4000))
		})
	}
}

// A pull request that is updated between two pages goes to the front, so the next page
// begins with one that was on the page before.
func TestSearchPullRequestsUpdatedMeanwhile(t *testing.T) {
	s := &searchFake{prs: updatedAt(searchSince.Add(time.Hour), 250, time.Second)}
	s.before = func(call int) string {
		if call == 2 {
			s.prs[180] = indexed{at: searchSince.Add(2 * time.Hour), now: searchSince.Add(2 * time.Hour)}
		}
		return ""
	}
	got, err := s.search(t, searchSince)
	if err != nil {
		t.Fatal(err)
	}
	wantFound(t, got, slices.DeleteFunc(upTo(250), func(n int) bool { return n == 181 }))
}

// What was read before a page that failed comes with the error.
func TestSearchPullRequestsFailsOnALaterPage(t *testing.T) {
	for _, tt := range []struct {
		name          string
		call, found   int
		answer        string
		limited, isQE bool
	}{
		{"the first page", 1, 0, `{"errors":[{"type":"INTERNAL","message":"x"}]}`, false, true},
		{"the third page", 3, 200, `{"errors":[{"message":"Something went wrong while executing your query. This may be the result of a timeout"}]}`, false, true},
		{"a page of the second stretch", 12, 1049, `{"data":{"search":null},"errors":[{"type":"RATE_LIMITED","message":"x"}]}`, true, true},
		{"a page with no data and no reason", 2, 100, `{"data":{"search":null}}`, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := &searchFake{prs: updatedAt(searchSince.Add(24*time.Hour), 1500, time.Second), before: func(call int) string {
				if call == tt.call {
					return tt.answer
				}
				return ""
			}}
			got, err := s.search(t, searchSince)
			if _, isQE := errors.AsType[*GraphQLError](err); err == nil || isQE != tt.isQE || IsRateLimited(err) != tt.limited {
				t.Errorf("err %v", err)
			}
			wantFound(t, got, upTo(tt.found))
			if s.calls != tt.call {
				t.Errorf("%d calls, want none after the one that failed, the %dth", s.calls, tt.call)
			}
		})
	}
}

// A pull request that GitHub does not show is counted and does not fail the search.
func TestSearchPullRequestsHidden(t *testing.T) {
	s := &searchFake{prs: updatedAt(searchSince.Add(time.Hour), 150, time.Second)}
	s.prs[3].hidden, s.prs[120].hidden = true, true
	got, err := s.search(t, searchSince)
	if err != nil || got.Hidden != 2 {
		t.Errorf("err %v, %d hidden, want 2", err, got.Hidden)
	}
	wantFound(t, got, slices.DeleteFunc(upTo(150), func(n int) bool { return n == 4 || n == 121 }))

	// With nothing of 1,000 results to go on from, the rest cannot be asked for.
	s = &searchFake{prs: updatedAt(searchSince.Add(time.Hour), 1200, time.Second)}
	for i := range s.prs {
		s.prs[i].hidden = true
	}
	if got, err := s.search(t, searchSince); err == nil || got.Hidden != 1000 || len(got.PullRequests) != 0 {
		t.Errorf("all hidden: %d found, %d hidden, err %v", len(got.PullRequests), got.Hidden, err)
	}

	const shown = `{"number":3,"state":"OPEN","updatedAt":"2026-12-30T02:00:00Z","repository":{"databaseId":5,"nameWithOwner":"acme/api"}}`
	for _, tt := range []struct {
		name, node, errors string
		failed             bool
	}{
		{"null, with no error", `null`, ``, false},
		{"not a pull request", `{}`, ``, false},
		{"no repository", `{"number":4,"state":"OPEN","updatedAt":"2026-12-30T01:00:00Z","repository":null}`, ``, false},
		{"a repository with no ID", `{"number":4,"state":"OPEN","updatedAt":"2026-12-30T01:00:00Z","repository":{"databaseId":null}}`, ``, false},
		{"its repository is hidden", `null`, `{"type":"NOT_FOUND","path":["search","nodes",1,"repository"],"message":"x"}`, false},
		// That says nothing of what the installation may see, so asking again can help.
		{"GitHub fails for one", `null`, `{"type":"INTERNAL","path":["search","nodes",1],"message":"x"}`, true},
		{"the checks are refused", `null`, `{"type":"FORBIDDEN","path":["search","nodes",1,"statusCheckRollup"],"message":"x"}`, true},
		{"the search is refused", `null`, `{"type":"FORBIDDEN","path":["search"],"message":"x"}`, true},
		{"one hidden, and a rate limit", `null`, `{"type":"FORBIDDEN","path":["search","nodes",1],"message":"x"},{"type":"RATE_LIMITED","message":"x"}`, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.handleGraphQL(func(gqlRequest) string {
				return fmt.Sprintf(`{"data":{"search":{"pageInfo":{"hasNextPage":false,"endCursor":"x"},"nodes":[%s,%s]}},"errors":[%s]}`, shown, tt.node, tt.errors)
			})
			got, err := f.app().Client(7).SearchPullRequests(context.Background(), "acme", searchSince)
			if tt.failed {
				if err == nil || len(got.PullRequests) != 0 {
					t.Errorf("found %+v, err %v", got, err)
				}
				return
			}
			if err != nil || got.Hidden != 1 {
				t.Errorf("err %v, %d hidden", err, got.Hidden)
			}
			wantFound(t, got, []int{3})
		})
	}
}

// The answer was recorded for the pullcue organisation, and cut down to three pull
// requests.
func TestSearchPullRequestsFields(t *testing.T) {
	f := newFake(t)
	f.handleGraphQL(func(gqlRequest) string { return apiFixture(t, "search.pull_requests.json") })
	got, err := f.app().Client(7).SearchPullRequests(context.Background(), "pullcue", searchSince)
	at := func(day, hour, minute, second int) time.Time {
		return time.Date(2026, 12, day, hour, minute, second, 0, time.UTC)
	}
	want := PullRequestSearch{PullRequests: []FoundPullRequest{
		{RepositoryID: 1516768902, Owner: "pullcue", Name: "outage-test", Number: 24, State: PRClosed, UpdatedAt: at(30, 8, 34, 3),
			ClosedAt: at(30, 8, 34, 3), BaseBranch: "main", HeadSHA: "6a678a8300d0eef3a91781f62b980e39b29003d9", FailedChecks: 1},
		{RepositoryID: 1516768902, Owner: "pullcue", Name: "outage-test", Number: 25, State: PRMerged, UpdatedAt: at(30, 7, 16, 5),
			MergedAt: at(30, 7, 16, 4), ClosedAt: at(30, 7, 16, 5), BaseBranch: "main", HeadSHA: "ca2eddd022811a3a9f35dca010bd283f78759137", FailedChecks: 3},
		{RepositoryID: 1516768902, Owner: "pullcue", Name: "outage-test", Number: 10, State: PRClosed, UpdatedAt: at(29, 15, 57, 28),
			ClosedAt: at(29, 15, 57, 28), BaseBranch: "main", HeadSHA: "ed003a2c6cb9443ed6b623c13b1df3c5323ea2e6", FailedChecks: 1},
	}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("found\n%+v, err %v, want\n%+v", got, err, want)
	}
}

// Failed checks are counted in the states that make a check of a pull request a failed
// one, check runs and commit statuses together.
func TestSearchPullRequestsFailedChecks(t *testing.T) {
	counts := func(states ...string) string {
		var out []string
		for i, s := range states {
			// Each state has a count that no sum of others gives.
			out = append(out, fmt.Sprintf(`{"state":%q,"count":%d}`, s, 1<<i))
		}
		return "[" + strings.Join(out, ",") + "]"
	}
	runs := counts("FAILURE", "TIMED_OUT", "STARTUP_FAILURE", "ACTION_REQUIRED", "CANCELLED", "COMPLETED", "IN_PROGRESS",
		"NEUTRAL", "PENDING", "QUEUED", "SKIPPED", "STALE", "SUCCESS", "WAITING")
	statuses := counts("ERROR", "FAILURE", "EXPECTED", "PENDING", "SUCCESS")
	for _, tt := range []struct {
		name, rollup string
		want         int
	}{
		{"nothing has reported", `null`, 0},
		{"none", `{"contexts":{"checkRunCountsByState":[],"statusContextCountsByState":null}}`, 0},
		{"check runs", `{"contexts":{"checkRunCountsByState":` + runs + `,"statusContextCountsByState":[]}}`, 1 + 2 + 4},
		{"statuses", `{"contexts":{"checkRunCountsByState":[],"statusContextCountsByState":` + statuses + `}}`, 1 + 2},
		{"both", `{"contexts":{"checkRunCountsByState":` + runs + `,"statusContextCountsByState":` + statuses + `}}`, 7 + 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.handleGraphQL(func(gqlRequest) string {
				return `{"data":{"search":{"pageInfo":{"hasNextPage":false,"endCursor":"x"},"nodes":[{"number":3,"state":"OPEN","updatedAt":"2026-12-30T02:00:00Z",
					"repository":{"databaseId":5,"nameWithOwner":"acme/api"},"statusCheckRollup":` + tt.rollup + `}]}}}`
			})
			got, err := f.app().Client(7).SearchPullRequests(context.Background(), "acme", searchSince)
			if err != nil || len(got.PullRequests) != 1 || got.PullRequests[0].FailedChecks != tt.want {
				t.Errorf("%+v, err %v, want %d failed checks", got.PullRequests, err, tt.want)
			}
		})
	}
}

// A name that would change what the search asks for is refused before GitHub is asked.
func TestSearchPullRequestsAccount(t *testing.T) {
	f := newFake(t)
	var asked []string
	f.handleGraphQL(func(req gqlRequest) string {
		asked = append(asked, fmt.Sprint(req.Variables["search"]))
		return `{"data":{"search":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}}}`
	})
	c := f.app().Client(7)
	for account, ok := range map[string]bool{"acme": true, "Acme-Corp-2": true, "octocat_acme": true,
		"": false, "acme is:open": false, "acme\"": false, "acme/api": false, "acme user:other": false, "dependabot[bot]": false, "écme": false} {
		asked = nil
		_, err := c.SearchPullRequests(context.Background(), account, searchSince)
		if (err == nil) != ok || len(asked) != map[bool]int{true: 1}[ok] {
			t.Errorf("%q: err %v, asked %q", account, err, asked)
		}
		if ok && !strings.HasPrefix(asked[0], "user:"+account+" is:pr ") {
			t.Errorf("%q: asked %q", account, asked)
		}
	}
}

// The answers here are the same whatever the query asks for, so what the caller needs is
// held here.
func TestSearchPullRequestsQuery(t *testing.T) {
	_, query, _ := strings.Cut(queries, "\nquery SearchPullRequests(")
	query, _, _ = strings.Cut(query, "\n}")
	query = strings.Join(strings.Fields(query), " ")
	const want = `$search: String!, $after: String) { search(query: $search, type: ISSUE, first: 100, after: $after) { ` +
		`pageInfo { hasNextPage endCursor } nodes { ... on PullRequest { number state updatedAt mergedAt closedAt baseRefName headRefOid ` +
		`repository { databaseId nameWithOwner } statusCheckRollup { contexts(first: 1) { ` +
		`checkRunCountsByState { state count } statusContextCountsByState { state count } } } } } }`
	if query != want {
		t.Errorf("the query is\n%s\nwant\n%s", query, want)
	}
}
