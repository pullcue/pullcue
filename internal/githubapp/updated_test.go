// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// updatedPages serves the two recorded pages of a repository's pull requests, three
// to a page, and counts the pages asked for. change, if not nil, alters the second.
func updatedPages(f *fakeGitHub, change func(string) string) *int {
	asked := 0
	f.handleGraphQL(func(req gqlRequest) string {
		asked++
		if req.OperationName != "UpdatedPullRequests" || req.Variables["owner"] != "pullcue" || req.Variables["name"] != "outage-test" {
			f.t.Errorf("request %s %v", req.OperationName, req.Variables)
		}
		switch after := req.Variables["after"]; after {
		case nil:
			return apiFixture(f.t, "updated_pull_requests.page1.json")
		case "Y3Vyc29yOnYyOpK0MjAyNi0xMi0yOVQxNTo1Nzo0MlrPAAAAAWzy7AY=":
			page := apiFixture(f.t, "updated_pull_requests.page2.json")
			if change != nil {
				page = change(page)
			}
			return page
		default:
			f.t.Errorf("asked for the page after %v", after)
			return `{"data":{"repository":null}}`
		}
	})
	return &asked
}

func numbers(list UpdatedPullRequests) []int {
	var n []int
	for _, p := range list.PullRequests {
		n = append(n, p.Number)
	}
	return n
}

func TestPullRequestsUpdatedSince(t *testing.T) {
	at := func(minute, second int) time.Time { return time.Date(2026, 12, 29, 15, minute, second, 0, time.UTC) }
	last := func(page string) string {
		return strings.Replace(page, `"hasNextPage": true`, `"hasNextPage": false`, 1)
	}
	for _, tt := range []struct {
		name   string
		since  time.Time
		change func(string) string
		want   []int
		asked  int
	}{
		{"every page", time.Time{}, last, []int{20, 22, 21, 19, 18, 17}, 2},
		{"as far as a time on the second page, which is not the last", at(57, 39), nil, []int{20, 22, 21, 19, 18}, 2},
		{"as far as a time on the first page", at(57, 43), nil, []int{20, 22}, 1},
		{"none since", at(57, 43).AddDate(0, 1, 0), nil, nil, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			asked := updatedPages(f, tt.change)
			list, ok, err := f.app().Client(7).PullRequestsUpdatedSince(context.Background(), "pullcue", "outage-test", tt.since)
			if err != nil || !ok || list.RepositoryID != 1516768902 {
				t.Fatalf("repository %d, ok %v, err %v", list.RepositoryID, ok, err)
			}
			if got := numbers(list); !slices.Equal(got, tt.want) || *asked != tt.asked {
				t.Errorf("pull requests %v in %d pages, want %v in %d", got, *asked, tt.want, tt.asked)
			}
		})
	}
}

func TestPullRequestsUpdatedSinceFields(t *testing.T) {
	f := newFake(t)
	f.handleGraphQL(func(gqlRequest) string {
		return `{"data":{"repository":{"databaseId":5,"pullRequests":{"pageInfo":{"hasNextPage":false,"endCursor":"x"},"nodes":[
			{"number":3,"updatedAt":"2026-12-30T02:00:00Z","state":"OPEN","closedAt":null},
			{"number":2,"updatedAt":"2026-12-30T01:00:00Z","state":"MERGED","closedAt":"2026-12-29T23:00:00Z"}]}}}}`
	})
	list, ok, err := f.app().Client(7).PullRequestsUpdatedSince(context.Background(), "acme", "api", time.Time{})
	want := UpdatedPullRequests{RepositoryID: 5, PullRequests: []UpdatedPullRequest{
		{Number: 3, UpdatedAt: time.Date(2026, 12, 30, 2, 0, 0, 0, time.UTC), State: PROpen},
		{Number: 2, UpdatedAt: time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC), State: PRMerged, ClosedAt: time.Date(2026, 12, 29, 23, 0, 0, 0, time.UTC)},
	}}
	if err != nil || !ok || !reflect.DeepEqual(list, want) {
		t.Errorf("list = %+v, ok %v, err %v", list, ok, err)
	}
}

// The ID in the answer tells the caller that another repository has the name, also
// when it has no pull requests. If that happens between two pages, the list is of
// neither repository.
func TestPullRequestsUpdatedSinceInAnotherRepository(t *testing.T) {
	f := newFake(t)
	f.handleGraphQL(func(gqlRequest) string {
		return `{"data":{"repository":{"databaseId":99,"pullRequests":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}}}}`
	})
	list, ok, err := f.app().Client(7).PullRequestsUpdatedSince(context.Background(), "pullcue", "outage-test", time.Time{})
	if err != nil || !ok || list.RepositoryID != 99 || len(list.PullRequests) != 0 {
		t.Errorf("list = %+v, ok %v, err %v", list, ok, err)
	}

	f = newFake(t)
	updatedPages(f, func(page string) string { return strings.Replace(page, "1516768902", "99", 1) })
	list, ok, err = f.app().Client(7).PullRequestsUpdatedSince(context.Background(), "pullcue", "outage-test", time.Time{})
	if err == nil || ok || list.PullRequests != nil {
		t.Errorf("another repository on the second page: %+v, ok %v, err %v", list, ok, err)
	}
}

func TestPullRequestsUpdatedSinceNotFound(t *testing.T) {
	f := newFake(t)
	f.handleGraphQL(func(gqlRequest) string { return apiFixture(t, "pull_request.no_repository.json") })
	if list, ok, err := f.app().Client(7).PullRequestsUpdatedSince(context.Background(), "pullcue", "gone", time.Time{}); err != nil || ok || list.PullRequests != nil {
		t.Errorf("list = %+v, ok %v, err %v", list, ok, err)
	}
}

// The caller takes ok being false for a repository that is gone, and a short list for
// a whole one. An answer that says neither is an error.
func TestPullRequestsUpdatedSinceUnclear(t *testing.T) {
	page := func(node string) string {
		return `{"data":{"repository":{"databaseId":5,"pullRequests":{"pageInfo":{"hasNextPage":false,"endCursor":"x"},"nodes":[
			{"number":3,"updatedAt":"2026-12-30T02:00:00Z","state":"OPEN","closedAt":null},` + node + `]}}}`
	}
	for name, answer := range map[string]string{
		"no data and no reason":          `{"data":null}`,
		"no repository and no reason":    `{"data":{"repository":null}}`,
		"a message in place of data":     `{"message":"Something went wrong"}`,
		"a pull request is null":         page("null") + `}`,
		"a pull request is null, denied": page("null") + `,"errors":[{"type":"FORBIDDEN","path":["repository","pullRequests","nodes",1],"message":"x"}]}`,
		"a pull request is not found":    page("null") + `,"errors":[{"type":"NOT_FOUND","path":["repository","pullRequests","nodes",1],"message":"x"}]}`,
		"not found, without saying what": `{"data":null,"errors":[{"type":"NOT_FOUND","message":"x"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.handleGraphQL(func(gqlRequest) string { return answer })
			list, ok, err := f.app().Client(7).PullRequestsUpdatedSince(context.Background(), "acme", "api", time.Time{})
			if err == nil || ok || list.PullRequests != nil {
				t.Errorf("list = %+v, ok %v, err %v", list, ok, err)
			}
		})
	}
}

// GitHub's documentation does not say where the message of a refusal is. One beside data
// or errors decides nothing.
func TestGraphQLMessageBesideMore(t *testing.T) {
	const message = `,"message":"You have exceeded a secondary rate limit."}`
	list := func(answer string) (UpdatedPullRequests, bool, error) {
		f := newFake(t)
		f.handleGraphQL(func(gqlRequest) string { return answer + message })
		return f.app().Client(7).PullRequestsUpdatedSince(context.Background(), "acme", "api", time.Time{})
	}
	got, ok, err := list(`{"data":{"repository":{"databaseId":5,"pullRequests":{"pageInfo":{"hasNextPage":false,"endCursor":"x"},"nodes":[
		{"number":3,"updatedAt":"2026-12-30T02:00:00Z","state":"OPEN","closedAt":null}]}}}`)
	if err != nil || !ok || !slices.Equal(numbers(got), []int{3}) {
		t.Errorf("beside data: %+v, ok %v, err %v; want the list", got, ok, err)
	}
	_, ok, err = list(`{"data":null,"errors":[{"type":"INTERNAL","message":"Something went wrong"}]`)
	qe, isQE := errors.AsType[*GraphQLError](err)
	if ok || !isQE || len(qe.Errors) != 1 || qe.Errors[0].Type != "INTERNAL" || IsRateLimited(err) {
		t.Errorf("beside errors: ok %v, err %v; want the errors that are there", ok, err)
	}
	if _, ok, err = list(`{"errors":[{"type":"NOT_FOUND","path":["repository"],"message":"x"}]`); ok || err != nil {
		t.Errorf("beside an error that says there is no repository: ok %v, err %v; want neither", ok, err)
	}
}

// Part of a list is not returned as the whole.
func TestPullRequestsUpdatedSinceFailsOnTheSecondPage(t *testing.T) {
	f := newFake(t)
	updatedPages(f, func(string) string { return `{"errors":[{"type":"INTERNAL","message":"x"}]}` })
	list, ok, err := f.app().Client(7).PullRequestsUpdatedSince(context.Background(), "pullcue", "outage-test", time.Time{})
	if _, isQE := errors.AsType[*GraphQLError](err); !isQE || ok || list.PullRequests != nil {
		t.Errorf("list = %+v, ok %v, err %v", list, ok, err)
	}
}

// The fixtures are the same whatever the query asks for, so its text is held here. In
// another order, or without the cursor, the list would end too early or never. With only
// the open ones, or without the repository's ID, it would lack what the caller needs. It
// asks for no list within a pull request, because GitHub leaves entries out of those
// when it answers for many pull requests.
func TestUpdatedPullRequestsQuery(t *testing.T) {
	const want = `($owner: String!, $name: String!, $after: String) {
  repository(owner: $owner, name: $name) {
    databaseId
    pullRequests(first: 100, after: $after, orderBy: {field: UPDATED_AT, direction: DESC}) {
      pageInfo { hasNextPage endCursor }
      nodes { number updatedAt state closedAt }
    }
  }`
	_, query, _ := strings.Cut(queries, "\nquery UpdatedPullRequests")
	if query, _, _ = strings.Cut(query, "\n}"); query != want {
		t.Errorf("the query is\n%s\nwant\n%s", query, want)
	}
}
