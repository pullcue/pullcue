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
	// refused is an error that GitHub gives for it, with null in its place, or empty.
	refused string
	// checks is an error that GitHub gives for its checks alone, or empty.
	checks string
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
	nodes, errs := []any{}, []any{}
	for i, m := range matches[min(first, last):last] {
		if m.refused != "" {
			nodes = append(nodes, nil)
			errs = append(errs, map[string]any{"type": m.refused, "message": "x", "path": []any{"search", "nodes", i}})
			continue
		}
		nodes = append(nodes, map[string]any{"number": m.number, "state": "OPEN", "updatedAt": m.now,
			"repository": map[string]any{"databaseId": 100, "nameWithOwner": "acme/api"}, "statusCheckRollup": nil})
		if m.checks != "" {
			errs = append(errs, map[string]any{"type": m.checks, "message": "x", "path": []any{"search", "nodes", i, "statusCheckRollup"}})
		}
	}
	answer := map[string]any{"data": map[string]any{"search": map[string]any{"nodes": nodes,
		"pageInfo": map[string]any{"hasNextPage": last < len(matches), "endCursor": strconv.Itoa(last)}}}}
	if len(errs) > 0 {
		answer["errors"] = errs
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
		// calls is how many it takes.
		calls int
	}{
		{0, 1}, {1, 1}, {100, 1}, {101, 2}, {190, 2}, {300, 4}, {1000, 11}, {1500, 16}, {4000, 43},
	} {
		t.Run(strconv.Itoa(tt.n), func(t *testing.T) {
			s := &searchFake{prs: updatedAt(newest, tt.n, 20*time.Second)}
			got, err := s.search(t, searchSince)
			if err != nil || got.LeftOut != 0 || got.LeftOutErr != nil || got.Crowded != nil {
				t.Fatalf("err %v, %d left out, crowded %v", err, got.LeftOut, got.Crowded)
			}
			wantFound(t, got, upTo(tt.n))
			// None of them follows a cursor.
			if s.calls != tt.calls || len(s.searches) != tt.calls {
				t.Errorf("%d calls for %d searches, want %d for as many: %q", s.calls, len(s.searches), tt.calls, s.searches)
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
		{"with some that are older", slices.Concat(updatedAt(at, 990, 0), older), searchSince, 1290, nil},
		// The rest of that second cannot be reached, and what is older can.
		{"as many as a search gives", slices.Concat(updatedAt(at, 1000, 0), older), searchSince, 1300, []time.Time{at}},
		{"in the first second asked for", updatedAt(at, 1000, 0), at, 1000, []time.Time{at}},
		{"after others", slices.Concat(updatedAt(at.Add(time.Hour), 700, time.Second), updatedAt(at, 600, 0), older), searchSince, 1600, nil},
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
// and one that is out of place at the end of a page must not decide where the next call
// goes on.
func TestSearchPullRequestsOutOfOrder(t *testing.T) {
	newest := searchSince.Add(24 * time.Hour)
	r := rand.New(rand.NewPCG(1, 2))
	for name, change := range map[string]func([]indexed){
		"the last is newer":        func(prs []indexed) { prs[99].now = newest },
		"the last is older":        func(prs []indexed) { prs[99].now = searchSince.Add(-time.Hour) },
		"one of the last is older": func(prs []indexed) { prs[96].now = prs[96].now.Add(-10 * time.Minute) },
		// Someone has changed many pull requests of one repository a moment ago, as was seen.
		"14 of the last 20 are newer": func(prs []indexed) {
			for i := 82; i < 96; i++ {
				prs[i].now = newest
			}
		},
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
			if err != nil || got.Crowded != nil || s.calls > 45 {
				t.Errorf("err %v, crowded %v, %d calls", err, got.Crowded, s.calls)
			}
			wantFound(t, got, upTo(4000))
		})
	}
}

// Where the index is behind for most of the results, nothing says how far they reach.
// The search then ends with an error within a few calls, or finds everything.
func TestSearchPullRequestsBehind(t *testing.T) {
	newest := searchSince.Add(24 * time.Hour)
	behind := func(share float64, now func(r *rand.Rand, i int) time.Time) (PullRequestSearch, *searchFake, error) {
		r := rand.New(rand.NewPCG(3, uint64(share*100)))
		prs := updatedAt(newest, 1500, 20*time.Second)
		for i := range prs {
			if r.Float64() < share {
				prs[i].now = now(r, i)
			}
		}
		s := &searchFake{prs: prs}
		got, err := s.search(t, searchSince)
		return got, s, err
	}
	for name, now := range map[string]func(*rand.Rand, int) time.Time{
		"all at once":            func(*rand.Rand, int) time.Time { return newest.Add(time.Minute) },
		"one each second":        func(_ *rand.Rand, i int) time.Time { return newest.Add(time.Duration(-i) * time.Second) },
		"one each second, later": func(_ *rand.Rand, i int) time.Time { return newest.Add(time.Duration(i) * time.Second) },
		"at any time since":      func(r *rand.Rand, i int) time.Time { return newest.Add(-r.N(time.Duration(i+1) * 20 * time.Second)) },
	} {
		for _, share := range []float64{0.5, 0.7, 0.8, 0.9, 0.95, 1} {
			t.Run(fmt.Sprintf("%s, %v", name, share), func(t *testing.T) {
				got, s, err := behind(share, now)
				t.Logf("%d calls, found %d, crowded %v, err %v", s.calls, len(got.PullRequests), got.Crowded, err)
				if s.calls > 55 {
					t.Errorf("%d calls", s.calls)
				}
				if err == nil {
					wantFound(t, got, upTo(1500))
				} else if len(got.PullRequests) == 0 {
					t.Error("what was found is not returned")
				}
			})
		}
	}
	// Each of these was updated in another second than the rest, so none is crowded.
	if got, _, err := behind(1, func(_ *rand.Rand, i int) time.Time { return newest.Add(time.Duration(i) * time.Second) }); err == nil || got.Crowded != nil {
		t.Errorf("crowded %v, err %v", got.Crowded, err)
	}
}

// A pull request that is updated between two calls goes to the front, whether it was
// found already or not. Every other one is found all the same.
func TestSearchPullRequestsUpdatedMeanwhile(t *testing.T) {
	start := searchSince.Add(20 * time.Hour)
	for seed := range uint64(20) {
		r := rand.New(rand.NewPCG(4, seed))
		s := &searchFake{prs: updatedAt(start, 3000, 20*time.Second)}
		moved := map[int]bool{}
		s.before = func(call int) string {
			for range 5 {
				i, now := r.IntN(3000), start.Add(time.Duration(call)*time.Minute)
				s.prs[i] = indexed{at: now, now: now}
				moved[i+1] = true
			}
			return ""
		}
		got, err := s.search(t, searchSince)
		if err != nil {
			t.Fatal(err)
		}
		got.PullRequests = slices.DeleteFunc(got.PullRequests, func(p FoundPullRequest) bool { return moved[p.Number] })
		wantFound(t, got, slices.DeleteFunc(upTo(3000), func(n int) bool { return moved[n] }))
	}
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
		{"the third page", 3, 100 + 94, `{"errors":[{"message":"Something went wrong while executing your query. This may be the result of a timeout"}]}`, false, true},
		{"the twelfth page", 12, 100 + 10*94, `{"data":{"search":null},"errors":[{"type":"RATE_LIMITED","message":"x"}]}`, true, true},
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

// A result that GitHub does not give in full is counted and left out, and the others are
// found.
func TestSearchPullRequestsLeftOut(t *testing.T) {
	s := &searchFake{prs: updatedAt(searchSince.Add(time.Hour), 150, time.Second)}
	s.prs[3].refused, s.prs[120].refused = "INTERNAL", "FORBIDDEN"
	got, err := s.search(t, searchSince)
	if err != nil || got.LeftOut != 2 || got.LeftOutErr == nil {
		t.Errorf("err %v, %d left out, for %v; want 2", err, got.LeftOut, got.LeftOutErr)
	}
	wantFound(t, got, slices.DeleteFunc(upTo(150), func(n int) bool { return n == 4 || n == 121 }))

	const good = `{"number":3,"state":"OPEN","updatedAt":"2026-12-30T02:00:00Z","repository":{"databaseId":5,"nameWithOwner":"acme/api"}}`
	const other = `{"number":4,"state":"OPEN","updatedAt":"2026-12-30T01:00:00Z","repository":{"databaseId":5,"nameWithOwner":"acme/api"}}`
	search := func(t *testing.T, first, second, errs string) (PullRequestSearch, error) {
		f := newFake(t)
		f.handleGraphQL(func(gqlRequest) string {
			return fmt.Sprintf(`{"data":{"search":{"pageInfo":{"hasNextPage":false,"endCursor":"x"},"nodes":[%s,%s]}},"errors":[%s]}`, first, second, errs)
		})
		return f.app().Client(7).SearchPullRequests(context.Background(), "acme", searchSince)
	}
	for _, tt := range []struct {
		name, node, errors string
		// reason is what LeftOutErr says.
		reason string
	}{
		{"null, with no error", `null`, ``, "<nil>"},
		{"not a pull request", `{}`, ``, "<nil>"},
		{"no repository", `{"number":4,"state":"OPEN","updatedAt":"2026-12-30T01:00:00Z","repository":null}`, ``, "<nil>"},
		{"a repository with no ID", `{"number":4,"state":"OPEN","updatedAt":"2026-12-30T01:00:00Z","repository":{"databaseId":null}}`, ``, "<nil>"},
		{"its repository is hidden", `null`, `{"type":"NOT_FOUND","path":["search","nodes",1,"repository"],"message":"no such repository"}`, "GitHub GraphQL: no such repository"},
		{"GitHub fails for one", `null`, `{"type":"INTERNAL","path":["search","nodes",1],"message":"x"}`, "GitHub GraphQL: x"},
		{"its checks fail, and all of it with them", `null`, `{"type":"INTERNAL","path":["search","nodes",1,"statusCheckRollup"],"message":"x"}`, "GitHub GraphQL: x"},
		// It would be read as not merged.
		{"more than its checks fails", other, `{"type":"FORBIDDEN","path":["search","nodes",1,"statusCheckRollup"],"message":"a"},{"type":"INTERNAL","path":["search","nodes",1,"mergedAt"],"message":"b"}`, "acme/api#4: GitHub GraphQL: a; b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := search(t, good, tt.node, tt.errors)
			if err != nil || got.LeftOut != 1 || fmt.Sprint(got.LeftOutErr) != tt.reason {
				t.Errorf("err %v, %d left out, for %v; want 1, for %s", err, got.LeftOut, got.LeftOutErr, tt.reason)
			}
			wantFound(t, got, []int{3})
		})
	}

	const refused0, refused1 = `{"type":"FORBIDDEN","path":["search","nodes",0],"message":"x"}`, `{"type":"NOT_FOUND","path":["search","nodes",1],"message":"x"}`
	if got, err := search(t, `null`, `null`, refused0+","+refused1); err != nil || got.LeftOut != 2 || got.LeftOutErr == nil {
		t.Errorf("a page that is refused: err %v, %d left out, for %v; want 2", err, got.LeftOut, got.LeftOutErr)
	}
	for name, errs := range map[string]string{
		"nothing but errors":         refused0 + `,{"type":"INTERNAL","path":["search","nodes",1],"message":"x"}`,
		"the search is refused":      `{"type":"FORBIDDEN","path":["search"],"message":"x"}`,
		"one refused and a limit":    refused0 + `,{"type":"RATE_LIMITED","message":"x"}`,
		"a limit in place of a node": `{"path":["search","nodes",0],"message":"You have exceeded a secondary rate limit"}`,
	} {
		first, second := good, other
		if name == "nothing but errors" {
			first, second = `null`, `null`
		}
		got, err := search(t, first, second, errs)
		if _, isQE := errors.AsType[*GraphQLError](err); !isQE || IsRateLimited(err) != strings.Contains(name, "limit") || len(got.PullRequests) != 0 {
			t.Errorf("%s: found %+v, err %v", name, got, err)
		}
	}
}

// A pull request is found also where GitHub does not give its checks, with the reason.
func TestSearchPullRequestsWithoutChecks(t *testing.T) {
	for _, reason := range []string{"FORBIDDEN", "INTERNAL"} {
		s := &searchFake{prs: updatedAt(searchSince.Add(time.Hour), 300, time.Second)}
		for i := range s.prs {
			s.prs[i].checks = reason
		}
		got, err := s.search(t, searchSince)
		if err != nil || got.LeftOut != 0 || got.LeftOutErr != nil || s.calls != 4 {
			t.Errorf("%s for all: err %v, %d left out, for %v, %d calls", reason, err, got.LeftOut, got.LeftOutErr, s.calls)
		}
		wantFound(t, got, upTo(300))
		if i := slices.IndexFunc(got.PullRequests, func(p FoundPullRequest) bool { return p.ChecksErr == nil }); i >= 0 {
			t.Errorf("%s for all: %+v has no error", reason, got.PullRequests[i])
		}
	}

	// GitHub can give a part of the counts, and that is no number of failed checks.
	f := newFake(t)
	f.handleGraphQL(func(gqlRequest) string {
		const pr = `{"number":%d,"state":"OPEN","updatedAt":"2026-12-30T02:00:00Z","headRefOid":"abc","repository":{"databaseId":5,"nameWithOwner":"acme/api"},
			"statusCheckRollup":{"contexts":{"checkRunCountsByState":[{"state":"FAILURE","count":2}],"statusContextCountsByState":null}}}`
		return fmt.Sprintf(`{"data":{"search":{"pageInfo":{"hasNextPage":false,"endCursor":"x"},"nodes":[`+pr+`,`+pr+`]}},
			"errors":[{"type":"INTERNAL","path":["search","nodes",1,"statusCheckRollup","contexts","statusContextCountsByState"],"message":"Something went wrong"}]}`, 3, 4)
	})
	got, err := f.app().Client(7).SearchPullRequests(context.Background(), "acme", searchSince)
	if err != nil || got.LeftOut != 0 || len(got.PullRequests) != 2 {
		t.Fatalf("found %+v, err %v", got, err)
	}
	if p := got.PullRequests[0]; p.FailedChecks != 2 || p.ChecksErr != nil {
		t.Errorf("the one with its checks: %+v", p)
	}
	at := time.Date(2026, 12, 30, 2, 0, 0, 0, time.UTC)
	if p := got.PullRequests[1]; p.Number != 4 || p.State != PROpen || !p.UpdatedAt.Equal(at) || p.HeadSHA != "abc" || p.FailedChecks != 0 ||
		fmt.Sprint(p.ChecksErr) != "GitHub GraphQL: Something went wrong" {
		t.Errorf("the one without: %+v", p)
	}
}

// Where the update times say that a page ended before the time asked from, they do not say
// where to go on, and the pages of the query are read.
func TestSearchPullRequestsEarlierThanAsked(t *testing.T) {
	early := searchSince.Add(-time.Minute)
	for _, tt := range []struct {
		name string
		// Those from first up to last have a time before the one asked from.
		n, first, last int
		found          int
		ok             bool
	}{
		{"the end of the first page", 300, 80, 100, 300, true},
		{"the end of a later page", 300, 174, 194, 300, true},
		{"all of them", 1500, 0, 1500, 1000, false},
		{"all after the first page", 1500, 100, 1500, 1094, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := &searchFake{prs: updatedAt(searchSince.Add(24*time.Hour), tt.n, 20*time.Second)}
			for i := tt.first; i < tt.last; i++ {
				s.prs[i].now = early
			}
			got, err := s.search(t, searchSince)
			if (err == nil) != tt.ok || got.Crowded != nil || s.calls > 11 {
				t.Errorf("err %v, crowded %v, %d calls", err, got.Crowded, s.calls)
			}
			wantFound(t, got, upTo(tt.found))
		})
	}
}

// If GitHub refuses every result, the search ends after the pages of one query.
func TestSearchPullRequestsAllRefused(t *testing.T) {
	s := &searchFake{prs: updatedAt(searchSince.Add(time.Hour), 1200, time.Second)}
	for i := range s.prs {
		s.prs[i].refused = "FORBIDDEN"
	}
	if got, err := s.search(t, searchSince); err == nil || got.LeftOut != 1000 || len(got.PullRequests) != 0 || s.calls != 10 {
		t.Errorf("found %d, %d left out, err %v, in %d calls", len(got.PullRequests), got.LeftOut, err, s.calls)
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
