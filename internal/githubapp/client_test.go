// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// apiFixture returns a response recorded from GitHub's API.
func apiFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "api", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// gqlRequest is a GraphQL request as the fake receives it.
type gqlRequest struct {
	Query         string         `json:"query"`
	OperationName string         `json:"operationName"`
	Variables     map[string]any `json:"variables"`
}

// handleGraphQL serves GraphQL requests with answer, after checking that each
// sends the whole document and names an operation in it.
func (f *fakeGitHub) handleGraphQL(answer func(req gqlRequest) string) {
	f.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		var req gqlRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			f.t.Errorf("decoding the GraphQL request: %v", err)
		}
		if req.Query != queries || !strings.Contains(queries, "query "+req.OperationName+"(") {
			f.t.Errorf("GraphQL request for %q does not carry the document", req.OperationName)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "token ghs_") {
			f.t.Errorf("GraphQL Authorization %q", r.Header.Get("Authorization"))
		}
		_, _ = io.WriteString(w, answer(req))
	})
}

func TestPullRequestWithFailingChecks(t *testing.T) {
	f := newFake(t)
	f.handleGraphQL(func(req gqlRequest) string {
		want := map[string]any{"owner": "pullcue", "name": "sandbox", "number": float64(10)}
		if req.OperationName != "PullRequest" || !reflect.DeepEqual(req.Variables, want) {
			t.Errorf("request %s %v", req.OperationName, req.Variables)
		}
		return apiFixture(t, "pull_request.checks_failed.json")
	})
	pr, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 10)
	if err != nil || !ok {
		t.Fatalf("ok %v, err %v", ok, err)
	}
	want := PullRequest{
		RepositoryID:   1499947447,
		Repository:     "pullcue/sandbox",
		Number:         10,
		Title:          "Fail the required and optional checks",
		Description:    "Makes both checks fail.\n\nFor the tests.",
		URL:            "https://github.com/pullcue/sandbox/pull/10",
		State:          PROpen,
		Author:         Account{ID: 365590094, Login: "vibesquirrel", Type: "User"},
		AuthorURL:      "https://github.com/vibesquirrel",
		AuthorAvatar:   "https://avatars.githubusercontent.com/u/365590094?s=64&v=4",
		BaseBranch:     "main",
		HeadSHA:        "a4b93c1083b55e47fc2b9401e31fda871c464ad7",
		ReadyAt:        time.Date(2026, 12, 17, 3, 20, 0, 0, time.UTC),
		UpdatedAt:      time.Date(2026, 12, 17, 3, 21, 7, 0, time.UTC),
		ReviewDecision: ReviewRequired,
		Labels:         []string{},
		RequestedTeams: []Team{{ID: 21222860, Slug: "testers", Org: "pullcue"}},
		ReviewRequests: 1,
		Reviews:        []Review{},
		Dismissed:      []Review{},
		Checks: []Check{
			{Name: "required", Result: "FAILURE", Required: true, URL: "https://github.com/pullcue/sandbox/actions/runs/49955157932/job/153976419997"},
			{Name: "optional", Result: "FAILURE", URL: "https://github.com/pullcue/sandbox/actions/runs/49955157932/job/153976420524"},
			{Name: "test/status", Result: "FAILURE"},
		},
	}
	if !reflect.DeepEqual(pr, want) {
		t.Errorf("pull request =\n%+v\nwant\n%+v", pr, want)
	}
	for _, c := range pr.Checks {
		if !c.Failed() {
			t.Errorf("%s is not failed", c.Name)
		}
	}
}

func TestPullRequestApproved(t *testing.T) {
	f := newFake(t)
	f.handleGraphQL(func(gqlRequest) string { return apiFixture(t, "pull_request.approved.json") })
	pr, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 10)
	if err != nil || !ok {
		t.Fatalf("ok %v, err %v", ok, err)
	}
	if pr.ReviewDecision != ReviewApproved || pr.ReviewRequests != 1 || len(pr.RequestedTeams) != 1 {
		t.Errorf("decision %q, %d requests, teams %v", pr.ReviewDecision, pr.ReviewRequests, pr.RequestedTeams)
	}
	if want := []Review{{ID: "PRR_kwDOWWdht88AAAABfIBYiA", URL: "https://github.com/pullcue/sandbox/pull/10#pullrequestreview-6383753352",
		ReviewerID: 41898282, Login: "github-actions", State: ReviewApproved, Text: "Looks good.\n\nThanks.", Teams: []int64{21222860}}}; !reflect.DeepEqual(pr.Reviews, want) {
		t.Errorf("reviews = %+v", pr.Reviews)
	}
	if want := []Review{{ID: "PRR_x", URL: "https://github.com/pullcue/sandbox/pull/10#pullrequestreview-1",
		ReviewerID: 583231, Login: "octocat", State: ReviewDismissed, Teams: []int64{21222860, 7}}}; !reflect.DeepEqual(pr.Dismissed, want) {
		t.Errorf("dismissed = %+v", pr.Dismissed)
	}
	if want := time.Date(2026, 12, 17, 3, 12, 9, 0, time.UTC); !pr.ReadyAt.Equal(want) {
		t.Errorf("never a draft: ready at %v, want %v", pr.ReadyAt, want)
	}
}

func TestPullRequestWithNoReviewDecision(t *testing.T) {
	f := newFake(t)
	f.handleGraphQL(func(gqlRequest) string { return apiFixture(t, "pull_request.no_decision.json") })
	pr, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 11)
	if err != nil || !ok {
		t.Fatalf("ok %v, err %v", ok, err)
	}
	if pr.ReviewDecision != "" || pr.ReviewRequests != 0 || len(pr.RequestedTeams) != 0 || len(pr.Reviews) != 0 {
		t.Errorf("pull request = %+v", pr)
	}
	if pr.State != PROpen || pr.BaseBranch != "test/base" || pr.MergeSHA != "" || !pr.MergedAt.IsZero() || !pr.ClosedAt.IsZero() {
		t.Errorf("pull request = %+v", pr)
	}
}

func TestPullRequestMerged(t *testing.T) {
	f := newFake(t)
	f.handleGraphQL(func(gqlRequest) string { return apiFixture(t, "pull_request.merged.json") })
	f.handle("GET /repos/pullcue/sandbox/pulls/11", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, apiFixture(t, "pull.merged.json"))
	})
	pr, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 11)
	if err != nil || !ok {
		t.Fatalf("ok %v, err %v", ok, err)
	}
	merged := time.Date(2026, 12, 17, 1, 58, 55, 0, time.UTC)
	if pr.State != PRMerged || pr.MergeSHA != "dff0246acecd2ff49faef353575a410f01bdeeaf" ||
		pr.MergedAt != merged || pr.ClosedAt != merged || pr.ReviewDecision != "" {
		t.Errorf("pull request = %+v", pr)
	}
	if want := []string{"documentation", "enhancement"}; !reflect.DeepEqual(pr.Labels, want) {
		t.Errorf("labels = %v", pr.Labels)
	}
}

// The merge commit comes from REST. If that call fails, so does the read.
func TestPullRequestMergedRESTError(t *testing.T) {
	f := newFake(t)
	f.handleGraphQL(func(gqlRequest) string { return apiFixture(t, "pull_request.merged.json") })
	f.handle("GET /repos/pullcue/sandbox/pulls/11", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	_, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 11)
	e, isErr := errors.AsType[*Error](err)
	if ok || !isErr || e.Status != http.StatusBadGateway || e.Path != "/repos/pullcue/sandbox/pulls/11" {
		t.Errorf("ok %v, err %v", ok, err)
	}
}

func TestPullRequestNotFound(t *testing.T) {
	for _, fixture := range []string{"pull_request.not_found.json", "pull_request.no_repository.json"} {
		f := newFake(t)
		f.handleGraphQL(func(gqlRequest) string { return apiFixture(t, fixture) })
		pr, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 99999)
		if err != nil || ok || !reflect.DeepEqual(pr, PullRequest{}) {
			t.Errorf("%s: ok %v, err %v, %+v", fixture, ok, err, pr)
		}
	}
}

func TestPullRequestGraphQLErrors(t *testing.T) {
	f := newFake(t)
	f.handleGraphQL(func(gqlRequest) string { return apiFixture(t, "graphql.error.json") })
	_, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 10)
	qe, isQE := errors.AsType[*GraphQLError](err)
	if ok || !isQE || len(qe.Errors) != 1 {
		t.Fatalf("ok %v, err %T %v", ok, err, err)
	}
	if got, want := err.Error(), "GitHub GraphQL: Variable $number of type Int! was provided invalid value"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}

	// A NOT_FOUND beside another error is an error, not "not found".
	f.handleGraphQL(func(gqlRequest) string {
		return `{"data":null,"errors":[{"type":"NOT_FOUND","message":"a"},{"type":"FORBIDDEN","message":"b"}]}`
	})
	if _, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 10); ok || err == nil {
		t.Errorf("mixed errors: ok %v, err %v", ok, err)
	}
}

// GitHub does not show an app a team that an enterprise owns: it answers null for
// that reviewer, with an error, beside the rest of the pull request. The fixtures
// are GitHub's answers about such a pull request, with the names changed.
func TestPullRequestWithAnEnterpriseTeam(t *testing.T) {
	const requested = "GET /repos/acme/api/pulls/3/requested_reviewers"
	enterprise := Team{ID: 21347739, Slug: "ent:ent-reviewers", Org: "acme"}
	answer := apiFixture(t, "pull_request.enterprise_team.json")
	for _, tt := range []struct {
		name  string
		nodes string // in place of the one review request
		place string // in the list, of the request that is hidden
		teams []Team
	}{
		{"alone", `{"requestedReviewer":null}`, "0", []Team{enterprise}},
		{"after an organisation's team", `{"requestedReviewer":{"__typename":"Team","databaseId":5,"slug":"payments","organization":{"login":"acme"}}},
			{"requestedReviewer":null}`, "1", []Team{{ID: 5, Slug: "payments", Org: "acme"}, enterprise}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.handleGraphQL(func(gqlRequest) string {
				var body map[string]any
				if err := json.Unmarshal([]byte(answer), &body); err != nil {
					t.Fatal(err)
				}
				pull := body["data"].(map[string]any)["repository"].(map[string]any)["pullRequest"].(map[string]any)
				pull["reviewRequests"].(map[string]any)["nodes"] = json.RawMessage("[" + tt.nodes + "]")
				body["errors"].([]any)[0].(map[string]any)["path"].([]any)[4] = json.RawMessage(tt.place)
				out, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				return string(out)
			})
			f.handle(requested, func(w http.ResponseWriter, _ *http.Request) {
				// GitHub lists every requested team, the organisation's too.
				list := apiFixture(t, "requested_reviewers.enterprise_team.json")
				if len(tt.teams) > 1 {
					list = strings.Replace(list, `"teams": [`, `"teams": [{"id":5,"slug":"payments"},`, 1)
				}
				_, _ = io.WriteString(w, list)
			})
			pr, ok, err := f.app().Client(7).PullRequest(context.Background(), "acme", "api", 3)
			if err != nil || !ok {
				t.Fatalf("ok %v, err %v", ok, err)
			}
			if !reflect.DeepEqual(pr.RequestedTeams, tt.teams) {
				t.Errorf("teams = %+v, want %+v", pr.RequestedTeams, tt.teams)
			}
			if pr.Title != "Test a review by the enterprise's team" || pr.Author.ID != 365590094 || pr.ReviewRequests != 1 {
				t.Errorf("the rest of the pull request = %+v", pr)
			}
		})
	}

	t.Run("the teams cannot be read", func(t *testing.T) {
		f := newFake(t)
		f.handleGraphQL(func(gqlRequest) string { return answer })
		f.handle(requested, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
		if _, ok, err := f.app().Client(7).PullRequest(context.Background(), "acme", "api", 3); ok || err == nil {
			t.Errorf("ok %v, err %v", ok, err)
		}
	})
}

// Only a hidden reviewer is no failure. Every other error still is, whatever
// comes with it.
func TestPullRequestRefusals(t *testing.T) {
	answer := apiFixture(t, "pull_request.enterprise_team.json")
	const path = `"requestedReviewer"
      ]`
	for name, changed := range map[string]string{
		"another field":          strings.Replace(answer, path, `"id"]`, 1),
		"a field further down":   strings.Replace(answer, path, `"requestedReviewer","slug"]`, 1),
		"another list":           strings.Replace(answer, `"reviewRequests",`, `"labels",`, 1),
		"another type":           strings.Replace(answer, `"FORBIDDEN"`, `"INTERNAL"`, 1),
		"no path":                strings.Replace(answer, `"path"`, `"was"`, 1),
		"beside another failure": strings.Replace(answer, `"errors": [`, `"errors": [{"type":"FORBIDDEN","path":["repository","pullRequest","author"],"message":"no"},`, 1),
	} {
		if changed == answer {
			t.Fatalf("%s: the fixture has changed", name)
		}
		f := newFake(t)
		f.handleGraphQL(func(gqlRequest) string { return changed })
		_, ok, err := f.app().Client(7).PullRequest(context.Background(), "acme", "api", 3)
		if _, isQE := errors.AsType[*GraphQLError](err); ok || !isQE {
			t.Errorf("%s: ok %v, err %v", name, ok, err)
		}
	}
}

func TestPullRequestHTTPError(t *testing.T) {
	f := newFake(t)
	f.handle("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	_, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 10)
	e, isErr := errors.AsType[*Error](err)
	if ok || !isErr || e.Status != http.StatusBadGateway || e.Path != "/graphql" {
		t.Errorf("ok %v, err %v", ok, err)
	}
}

func TestPullRequestSecondPageOfChecks(t *testing.T) {
	page2 := apiFixture(t, "checks.page2.json")
	for _, tt := range []struct {
		name   string
		page2  string
		checks []string
	}{
		{"same head", page2, []string{"required", "optional", "test/status"}},
		{"head moved", strings.Replace(page2, "a4b93c1083b55e47fc2b9401e31fda871c464ad7", "0000000000000000000000000000000000000000", 1), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.handleGraphQL(func(req gqlRequest) string {
				switch req.OperationName {
				case "PullRequest":
					return apiFixture(t, "pull_request.checks_page1.json")
				case "Checks":
					want := map[string]any{"owner": "pullcue", "name": "sandbox", "number": float64(10), "after": "Mg"}
					if !reflect.DeepEqual(req.Variables, want) {
						t.Errorf("Checks variables %v", req.Variables)
					}
					return tt.page2
				}
				t.Errorf("operation %q", req.OperationName)
				return "{}"
			})
			pr, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 10)
			if tt.checks == nil {
				if ok || err == nil {
					t.Errorf("ok %v, err %v", ok, err)
				}
				return
			}
			if err != nil || !ok {
				t.Fatalf("ok %v, err %v", ok, err)
			}
			var names []string
			for _, c := range pr.Checks {
				names = append(names, c.Name)
			}
			if !reflect.DeepEqual(names, tt.checks) {
				t.Errorf("checks = %v", names)
			}
		})
	}
}

// A read whose checks alone cannot be had gives the rest of the pull request, and why
// there are no checks. What the caller has to act on fails the whole read.
func TestPullRequestWhoseChecksCannotBeRead(t *testing.T) {
	const refused = `"errors":[{"type":"INTERNAL","path":["repository","pullRequest","statusCheckRollup"],"message":"no checks"}]`
	page1, page2 := apiFixture(t, "pull_request.checks_page1.json"), apiFixture(t, "checks.page2.json")
	with := func(answer, errs string) string { return strings.Replace(answer, "{", "{"+errs+",", 1) }
	limit := strings.Replace(refused, "no checks", "API rate limit exceeded", 1)
	moved := strings.Replace(page2, "a4b93c1083b55e47fc2b9401e31fda871c464ad7", "0000000000000000000000000000000000000000", 1)
	for _, tt := range []struct {
		name         string
		page1, page2 string
		status       int    // of the answer about page 2, if not 200
		unknown      string // the reason for which the checks are not known
		fails        string // or the error of the whole read
	}{
		{name: "the first page", page1: with(page1, refused), unknown: "GitHub GraphQL: no checks"},
		{name: "the first page is not found", page1: with(page1, strings.Replace(refused, "INTERNAL", "NOT_FOUND", 1)), unknown: "GitHub GraphQL: no checks"},
		{name: "part of the first page", page1: with(page1, strings.Replace(refused, `Rollup"`, `Rollup","contexts","nodes",0,"isRequired"`, 1)), unknown: "GitHub GraphQL: no checks"},
		{name: "a further page", page1: page1, page2: with(page2, refused), unknown: "GitHub GraphQL: no checks"},
		{name: "the call for a further page", page1: page1, page2: `{}`, status: http.StatusBadGateway, unknown: "GitHub POST /graphql: 502 Bad Gateway"},
		{name: "a further page with no data", page1: page1, page2: `{"data":null,` + refused + `}`, unknown: "GitHub GraphQL: no checks"},
		{name: "a further page with no pull request", page1: page1, page2: `{"data":{"repository":{"pullRequest":null}},` + refused + `}`, unknown: "GitHub GraphQL: no checks"},
		{name: "another field too", page1: with(page1, strings.Replace(refused, "[{", `[{"path":["repository","pullRequest","author"],"message":"no author"},{`, 1)), fails: "GitHub GraphQL: no author; no checks"},
		{name: "no pull request", page1: `{"data":{"repository":{"pullRequest":null}},` + refused + `}`, fails: "GitHub GraphQL: no checks"},
		{name: "a rate limit on the first page", page1: with(page1, limit), fails: "GitHub GraphQL: API rate limit exceeded"},
		{name: "a rate limit on a further page", page1: page1, page2: with(page2, limit), fails: "GitHub GraphQL: API rate limit exceeded"},
		{name: "suspended by a further page", page1: page1, page2: `{"message":"This installation has been suspended"}`, status: http.StatusForbidden,
			fails: "GitHub POST /graphql: 403 Forbidden: This installation has been suspended"},
		{name: "the head moved, and a further page", page1: page1, page2: with(moved, refused),
			fails: "pull request pullcue/sandbox#10 at a4b93c1083b55e47fc2b9401e31fda871c464ad7: the head commit changed while its checks were read"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
				var req gqlRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				answer := tt.page1
				if req.OperationName == "Checks" {
					answer = tt.page2
					if tt.status != 0 {
						w.WriteHeader(tt.status)
					}
				}
				_, _ = io.WriteString(w, answer)
			})
			pr, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 10)
			if tt.fails != "" {
				if ok || err == nil || err.Error() != tt.fails {
					t.Errorf("ok %v, err %v; want %s", ok, err, tt.fails)
				}
				return
			}
			if err != nil || !ok || pr.Number != 10 || pr.HeadSHA == "" {
				t.Fatalf("%+v, ok %v, err %v", pr, ok, err)
			}
			if len(pr.Checks) != 0 || pr.ChecksErr == nil || pr.ChecksErr.Error() != tt.unknown {
				t.Errorf("checks %+v, not known for %v; want none, for %s", pr.Checks, pr.ChecksErr, tt.unknown)
			}
		})
	}

	// The token has to be renewed for the further page, and GitHub gives no other.
	t.Run("uninstalled before a further page", func(t *testing.T) {
		f := newFake(t)
		f.handleGraphQL(func(gqlRequest) string {
			f.clock.advance(2 * time.Hour)
			f.handle("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
			return page1
		})
		if _, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 10); ok || !errors.Is(err, ErrInstallationGone) {
			t.Errorf("ok %v, err %v; want %v", ok, err, ErrInstallationGone)
		}
	})

	t.Run("ctx is done during a further page", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		f := newFake(t)
		f.handleGraphQL(func(req gqlRequest) string {
			if req.OperationName == "Checks" {
				cancel()
			}
			return page1
		})
		if _, ok, err := f.app().Client(7).PullRequest(ctx, "pullcue", "sandbox", 10); ok || !errors.Is(err, context.Canceled) {
			t.Errorf("ok %v, err %v; want %v", ok, err, context.Canceled)
		}
	})
}

// The checks of a pull request that has closed are of no use, so no further page of them
// is read, and an error about them is none.
func TestPullRequestClosedHasNoChecks(t *testing.T) {
	f := newFake(t)
	f.handleGraphQL(func(req gqlRequest) string {
		if req.OperationName != "PullRequest" {
			t.Errorf("operation %q", req.OperationName)
		}
		answer := strings.Replace(apiFixture(t, "pull_request.checks_page1.json"), `"OPEN"`, `"CLOSED"`, 1)
		return strings.Replace(answer, "{", `{"errors":[{"path":["repository","pullRequest","statusCheckRollup"],"message":"x"}],`, 1)
	})
	pr, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 10)
	if err != nil || !ok || pr.State != PRClosed || len(pr.Checks) != 0 || pr.ChecksErr != nil {
		t.Errorf("%+v, ok %v, err %v", pr, ok, err)
	}
}

func TestPullRequestWithNoChecks(t *testing.T) {
	f := newFake(t)
	f.handleGraphQL(func(gqlRequest) string {
		// A commit nothing has reported on has no rollup.
		return strings.Replace(apiFixture(t, "pull_request.no_decision.json"), `"latestOpinionatedReviews"`,
			`"statusCheckRollup":null,"latestOpinionatedReviews"`, 1)
	})
	pr, ok, err := f.app().Client(7).PullRequest(context.Background(), "pullcue", "sandbox", 11)
	if err != nil || !ok || pr.Checks == nil || len(pr.Checks) != 0 {
		t.Errorf("ok %v, err %v, checks %#v", ok, err, pr.Checks)
	}
}

// GitHub refuses a Commit object to an app without the Contents permission
// on a private repository, which the public sandbox cannot show. The queries
// must ask for none.
func TestQueriesAskForNoCommit(t *testing.T) {
	var body strings.Builder
	for line := range strings.Lines(queries) {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			body.WriteString(line)
		}
	}
	for _, field := range []string{"mergeCommit", "commits(", "commit {", "commit{"} {
		if strings.Contains(body.String(), field) {
			t.Errorf("queries.graphql asks for %q", field)
		}
	}
	// The fixtures have the text and the update time whether or not they are asked for.
	_, pull, _ := strings.Cut(body.String(), "query PullRequest(")
	if pull, _, _ = strings.Cut(pull, "\n}"); !strings.Contains(pull, "\n      updatedAt\n") {
		t.Error("queries.graphql does not ask for a pull request's update time")
	}
	_, reviews, _ := strings.Cut(body.String(), "latestOpinionatedReviews(")
	if reviews, _, _ = strings.Cut(reviews, "author"); !strings.Contains(reviews, " bodyText ") {
		t.Error("queries.graphql does not ask for the text of the latest reviews")
	}
}

// The fixtures have the reviewers' IDs whatever the query asks for. Without them
// every reviewer would be read as one with no ID, and no error would say so.
func TestQueriesAskForReviewersIDs(t *testing.T) {
	_, fragment, _ := strings.Cut(queries, "\nfragment Reviewer on Actor {")
	fragment, _, _ = strings.Cut(fragment, "\n}")
	for _, kind := range []string{"User", "Bot", "Mannequin"} {
		if !strings.Contains(fragment, "... on "+kind+" { databaseId }") {
			t.Errorf("the reviewer's ID is not asked for on a %s", kind)
		}
	}
	lists := 0
	for line := range strings.Lines(queries) {
		if strings.Contains(line, "onBehalfOf(") {
			lists++
			if !strings.Contains(line, "...Reviewer") {
				t.Errorf("reviews are read without their reviewer's ID: %s", line)
			}
		}
	}
	if lists != 2 {
		t.Errorf("%d lists of reviews, want 2", lists)
	}
}

func TestCheckFailed(t *testing.T) {
	tests := map[string]bool{
		"FAILURE": true, "TIMED_OUT": true, "STARTUP_FAILURE": true, "ERROR": true,
		"SUCCESS": false, "NEUTRAL": false, "SKIPPED": false, "CANCELLED": false, "ACTION_REQUIRED": false,
		"STALE": false, "PENDING": false, "EXPECTED": false, "IN_PROGRESS": false, "QUEUED": false, "": false,
	}
	for result, want := range tests {
		if got := (Check{Result: result}).Failed(); got != want {
			t.Errorf("%q failed = %v, want %v", result, got, want)
		}
	}
}

func TestRepository(t *testing.T) {
	f := newFake(t)
	f.handle("GET /repos/{owner}/{name}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("name") != "sandbox" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		_, _ = io.WriteString(w, apiFixture(t, "repository.json"))
	})
	c := f.app().Client(7)
	repo, ok, err := c.Repository(context.Background(), "pullcue", "sandbox")
	want := Repository{ID: 1499947447, FullName: "pullcue/sandbox", Owner: Account{ID: 370073078, Login: "pullcue", Type: "Organization"}, Visibility: "public"}
	if err != nil || !ok || repo != want {
		t.Errorf("repository = %+v, ok %v, err %v", repo, ok, err)
	}
	if repo, ok, err := c.Repository(context.Background(), "pullcue", "missing"); err != nil || ok || repo != (Repository{}) {
		t.Errorf("missing: %+v, ok %v, err %v", repo, ok, err)
	}
}

func TestRepositoryByID(t *testing.T) {
	f := newFake(t)
	f.handle("GET /repositories/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "1499947447" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		_, _ = io.WriteString(w, apiFixture(t, "repository.json"))
	})
	c := f.app().Client(7)
	repo, ok, err := c.RepositoryByID(context.Background(), 1499947447)
	if err != nil || !ok || repo.ID != 1499947447 || repo.FullName != "pullcue/sandbox" {
		t.Errorf("repository = %+v, ok %v, err %v", repo, ok, err)
	}
	if repo, ok, err := c.RepositoryByID(context.Background(), 1); err != nil || ok || repo != (Repository{}) {
		t.Errorf("missing: %+v, ok %v, err %v", repo, ok, err)
	}
}

func TestRepositoriesPaging(t *testing.T) {
	f := newFake(t)
	f.handle("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("per_page") != "100" {
			t.Errorf("per_page = %q", r.URL.Query().Get("per_page"))
		}
		if r.URL.Query().Get("page") == "2" {
			_, _ = io.WriteString(w, `{"total_count":3,"repositories":[{"id":3,"full_name":"someone/else","private":true,"owner":{"login":"someone","type":"User"}}]}`)
			return
		}
		w.Header().Set("Link", fmt.Sprintf(`<%s/installation/repositories?per_page=100&page=2>; rel="next"`, f.srv.URL))
		_, _ = io.WriteString(w, apiFixture(t, "installation_repositories.json"))
	})
	repos, err := f.app().Client(7).Repositories(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range repos {
		names = append(names, fmt.Sprintf("%s %d %v %s", r.FullName, r.ID, r.Private, r.Owner.Type))
	}
	want := []string{
		"pullcue/pullcue 1499900725 true Organization",
		"pullcue/sandbox 1499947447 false Organization",
		"someone/else 3 true User",
	}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("repositories = %q", names)
	}
}

func TestInternalRepository(t *testing.T) {
	const (
		public   = `{"id":1,"full_name":"acme/site","private":false,"visibility":"public"}`
		private  = `{"id":2,"full_name":"acme/api","private":true,"visibility":"private"}`
		internal = `{"id":3,"full_name":"acme/tools","private":true,"visibility":"internal"}`
	)
	for _, tt := range []struct {
		name  string
		pages []string
		want  int64
		// read is how many pages are read.
		read int
	}{
		{"on the first page, which is the last one read", []string{public + "," + internal, private}, 3, 1},
		{"on the second page", []string{public + "," + private, internal}, 3, 2},
		{"none", []string{public, private}, 0, 2},
		{"no repositories", []string{""}, 0, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			read := 0
			f.handle("GET /installation/repositories", func(w http.ResponseWriter, _ *http.Request) {
				read++
				if read < len(tt.pages) {
					w.Header().Set("Link", fmt.Sprintf(`<%s/installation/repositories?per_page=100&page=%d>; rel="next"`, f.srv.URL, read+1))
				}
				_, _ = fmt.Fprintf(w, `{"repositories":[%s]}`, tt.pages[read-1])
			})
			repo, ok, err := f.app().Client(7).InternalRepository(context.Background())
			if err != nil || ok != (tt.want != 0) || repo.ID != tt.want || read != tt.read {
				t.Errorf("repository %+v, ok %v, err %v, after %d pages", repo, ok, err, read)
			}
		})
	}
	t.Run("GitHub fails", func(t *testing.T) {
		f := newFake(t)
		f.handle("GET /installation/repositories", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
		if _, ok, err := f.app().Client(7).InternalRepository(context.Background()); err == nil || ok {
			t.Errorf("ok %v, err %v", ok, err)
		}
	})
}

// The caller of EveryRepository deletes what is stored about a repository that is not in the
// list, so any sign that the list is not whole is an error.
func TestEveryRepository(t *testing.T) {
	repos := func(total string, ids ...int) string {
		var list []string
		for _, id := range ids {
			list = append(list, fmt.Sprintf(`{"id":%d}`, id))
		}
		return fmt.Sprintf(`{%s"repositories":[%s]}`, total, strings.Join(list, ","))
	}
	for _, tt := range []struct {
		name string
		// pages are what GitHub answers, one for each page. An empty one is a failure.
		pages []string
		want  []int64 // nil for an error
	}{
		{"whole", []string{repos(`"total_count":3,`, 1, 2), repos(`"total_count":3,`, 3)}, []int64{1, 2, 3}},
		{"none", []string{repos(`"total_count":0,`)}, []int64{}},
		{"fewer than GitHub counts", []string{repos(`"total_count":4,`, 1, 2), repos(`"total_count":4,`, 3)}, nil},
		{"more than GitHub counts", []string{repos(`"total_count":2,`, 1, 2, 3)}, nil},
		{"none of those that GitHub counts", []string{repos(`"total_count":3,`)}, nil},
		{"one removed between the pages", []string{repos(`"total_count":4,`, 1, 2), repos(`"total_count":3,`, 4)}, nil},
		{"one added between the pages", []string{repos(`"total_count":3,`, 1, 2), repos(`"total_count":4,`, 3, 4)}, nil},
		{"one listed twice and one not", []string{repos(`"total_count":4,`, 1, 2), repos(`"total_count":4,`, 2, 3)}, nil},
		{"no count", []string{repos("", 1, 2)}, nil},
		{"no count and no list", []string{`{}`}, nil},
		{"a page that fails", []string{repos(`"total_count":3,`, 1, 2), ""}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.handle("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				if page+1 < len(tt.pages) {
					w.Header().Set("Link", fmt.Sprintf(`<%s/installation/repositories?per_page=100&page=%d>; rel="next"`, f.srv.URL, page+1))
				}
				if tt.pages[page] == "" {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				_, _ = io.WriteString(w, tt.pages[page])
			})
			list, err := f.app().Client(7).EveryRepository(context.Background())
			if (err != nil) != (tt.want == nil) {
				t.Fatalf("error %v, want one: %v", err, tt.want == nil)
			}
			if err != nil && list != nil {
				t.Errorf("gave %v with an error", list)
			}
			var got []int64
			for _, r := range list {
				got = append(got, r.ID)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("repositories %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTeam(t *testing.T) {
	f := newFake(t)
	f.handle("GET /orgs/{org}/teams/{slug}", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.PathValue("org") != "pullcue":
			w.WriteHeader(http.StatusNotFound)
		case r.PathValue("slug") == "testers":
			_, _ = io.WriteString(w, apiFixture(t, "team.json"))
		case r.PathValue("slug") == "hidden":
			_, _ = io.WriteString(w, strings.Replace(apiFixture(t, "team.json"), `"privacy": "closed"`, `"privacy": "secret"`, 1))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	c := f.app().Client(7)
	team, ok, err := c.Team(context.Background(), "pullcue", "testers")
	if err != nil || !ok || team != (Team{ID: 21222860, Slug: "testers", Org: "pullcue", OrgID: 370073078}) {
		t.Errorf("team = %+v, ok %v, err %v", team, ok, err)
	}
	if team, ok, err := c.Team(context.Background(), "pullcue", "hidden"); err != nil || !ok || !team.Secret {
		t.Errorf("secret team = %+v, ok %v, err %v", team, ok, err)
	}
	if team, ok, err := c.Team(context.Background(), "pullcue", "nobody"); err != nil || ok || team != (Team{}) {
		t.Errorf("unknown team = %+v, ok %v, err %v", team, ok, err)
	}
}

func TestTeamByID(t *testing.T) {
	f := newFake(t)
	f.handle("GET /organizations/{org}/team/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("org") != "370073078" || r.PathValue("id") != "21222860" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, apiFixture(t, "team.json"))
	})
	c := f.app().Client(7)
	team, ok, err := c.TeamByID(context.Background(), 370073078, 21222860)
	if err != nil || !ok || team != (Team{ID: 21222860, Slug: "testers", Org: "pullcue", OrgID: 370073078}) {
		t.Errorf("team = %+v, ok %v, err %v", team, ok, err)
	}
	if team, ok, err := c.TeamByID(context.Background(), 370073078, 1); err != nil || ok || team != (Team{}) {
		t.Errorf("unknown team = %+v, ok %v, err %v", team, ok, err)
	}
}

func TestMembership(t *testing.T) {
	f := newFake(t)
	f.handle("GET /orgs/{org}/memberships/{login}", func(w http.ResponseWriter, r *http.Request) {
		switch login := r.PathValue("login"); {
		case r.PathValue("org") != "pullcue":
			w.WriteHeader(http.StatusNotFound)
		case login == "vibesquirrel":
			_, _ = io.WriteString(w, apiFixture(t, "membership.active.json"))
		case login == "invited":
			_, _ = io.WriteString(w, strings.Replace(apiFixture(t, "membership.active.json"), `"active"`, `"pending"`, 1))
		case login == "nameless":
			_, _ = io.WriteString(w, `{"state":"active"}`)
		case login == "odd":
			_, _ = io.WriteString(w, `{"user":{"id":1}}`)
		case login == "broken":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	})
	c := f.app().Client(7)
	for _, tt := range []struct {
		login   string
		member  bool
		account int64
	}{{"vibesquirrel", true, 365590094}, {"invited", false, 365590094}, {"nameless", true, 0}} {
		member, account, err := c.Membership(context.Background(), "pullcue", tt.login)
		if err != nil || member != tt.member || account != tt.account {
			t.Errorf("%s: member %v, account %d, err %v", tt.login, member, account, err)
		}
	}
	if _, _, err := c.Membership(context.Background(), "pullcue", "octocat"); !IsNotFound(err) {
		t.Errorf("no member: %v", err)
	}
	for _, login := range []string{"odd", "broken"} {
		if member, _, err := c.Membership(context.Background(), "pullcue", login); err == nil || IsNotFound(err) || member {
			t.Errorf("%s: member %v, err %v", login, member, err)
		}
	}
}

func TestMembersPaging(t *testing.T) {
	f := newFake(t)
	fail := false
	f.handle("GET /orgs/{org}/members", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("org") != "acme" || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("asked for %s", r.URL)
		}
		switch {
		case r.URL.Query().Get("page") != "2":
			w.Header().Set("Link", fmt.Sprintf(`<%s/orgs/acme/members?per_page=100&page=2>; rel="next"`, f.srv.URL))
			_, _ = io.WriteString(w, `[{"id":1,"login":"alice","type":"User"},{"id":2,"login":"bob","type":"User"}]`)
		case fail:
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
		default:
			_, _ = io.WriteString(w, `[{"id":3,"login":"carol","type":"User"}]`)
		}
	})
	c := f.app().Client(7)
	got, err := c.Members(context.Background(), "acme")
	if want := []Account{{ID: 1, Login: "alice", Type: "User"}, {ID: 2, Login: "bob", Type: "User"}, {ID: 3, Login: "carol", Type: "User"}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Members = %+v, %v", got, err)
	}
	// Part of a list is not returned as the whole.
	fail = true
	if got, err := c.Members(context.Background(), "acme"); !IsRateLimited(err) || got != nil {
		t.Errorf("Members with no calls left = %+v, %v", got, err)
	}
}

func TestTeamMember(t *testing.T) {
	f := newFake(t)
	f.handle("GET /orgs/{org}/teams/{slug}/memberships/{login}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("org") != "pullcue" || r.PathValue("slug") != "testers" && r.PathValue("slug") != "a/b?c" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.PathValue("login") {
		case "vibesquirrel", "d/e?f":
			_, _ = io.WriteString(w, `{"state":"active","role":"member"}`)
		case "invited":
			_, _ = io.WriteString(w, `{"state":"pending","role":"member"}`)
		case "odd":
			_, _ = io.WriteString(w, `{"role":"member"}`)
		case "broken":
			w.WriteHeader(http.StatusInternalServerError)
		case "refused":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	c := f.app().Client(7)
	for _, tt := range []struct {
		slug, login  string
		want, failed bool
	}{
		{"testers", "vibesquirrel", true, false},
		{"testers", "invited", false, false},
		{"testers", "octocat", false, false},
		{"no-such-team", "vibesquirrel", false, false},
		{"a/b?c", "d/e?f", true, false}, // neither part of the path escapes its place
		{"testers", "odd", false, true},
		{"testers", "broken", false, true},
		{"testers", "refused", false, true},
	} {
		got, err := c.TeamMember(context.Background(), "pullcue", tt.slug, tt.login)
		if got != tt.want || (err != nil) != tt.failed {
			t.Errorf("%s in %s: member %v, err %v", tt.login, tt.slug, got, err)
		}
	}
}

func TestPermission(t *testing.T) {
	f := newFake(t)
	f.handle("GET /repos/{owner}/{name}/collaborators/{login}/permission", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("login") {
		case "vibesquirrel":
			_, _ = io.WriteString(w, apiFixture(t, "permission.admin.json"))
		case "octocat":
			_, _ = io.WriteString(w, apiFixture(t, "permission.read.json"))
		case "stranger":
			_, _ = io.WriteString(w, apiFixture(t, "permission.none.json"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	c := f.app().Client(7)
	for _, tt := range []struct {
		login, level string
		account      int64
	}{{"vibesquirrel", PermissionAdmin, 365590094}, {"octocat", PermissionRead, 583231}, {"stranger", PermissionNone, 583231}} {
		level, account, err := c.Permission(context.Background(), "pullcue", "sandbox", tt.login)
		if err != nil || level != tt.level || account != tt.account {
			t.Errorf("%s: permission %q, account %d, err %v", tt.login, level, account, err)
		}
	}
	if _, _, err := c.Permission(context.Background(), "pullcue", "sandbox", "nobody"); !IsNotFound(err) {
		t.Errorf("an unknown user: %v", err)
	}
}

func TestUser(t *testing.T) {
	f := newFake(t)
	f.handle("GET /users/{login}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("login") != "vibesquirrel" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, apiFixture(t, "user.json"))
	})
	c := f.app().Client(7)
	user, ok, err := c.User(context.Background(), "vibesquirrel")
	if err != nil || !ok || user != (Account{ID: 365590094, Login: "vibesquirrel", Type: "User"}) {
		t.Errorf("user = %+v, ok %v, err %v", user, ok, err)
	}
	if user, ok, err := c.User(context.Background(), "nobody"); err != nil || ok || user != (Account{}) {
		t.Errorf("unknown user = %+v, ok %v, err %v", user, ok, err)
	}
}

func TestUserByID(t *testing.T) {
	f := newFake(t)
	f.handle("GET /user/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "365590094" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, apiFixture(t, "user.json"))
	})
	c := f.app().Client(7)
	user, ok, err := c.UserByID(context.Background(), 365590094)
	if err != nil || !ok || user != (Account{ID: 365590094, Login: "vibesquirrel", Type: "User"}) {
		t.Errorf("user = %+v, ok %v, err %v", user, ok, err)
	}
	if user, ok, err := c.UserByID(context.Background(), 1); err != nil || ok || user != (Account{}) {
		t.Errorf("unknown user = %+v, ok %v, err %v", user, ok, err)
	}
}
