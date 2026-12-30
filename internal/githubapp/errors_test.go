// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"
)

// refusal is an answer with which GitHub refuses a call.
type refusal struct {
	status  int
	headers map[string]string
	body    string
}

func (r refusal) serve(w http.ResponseWriter, _ *http.Request) {
	for name, value := range r.headers {
		w.Header().Set(name, value)
	}
	w.WriteHeader(r.status)
	_, _ = io.WriteString(w, r.body)
}

// The rules are from GitHub's documentation of its rate limits, and the times are made
// up. The refusal with a message and no header is one that GitHub gave on 2026-12-29.
func TestRateLimitedUntil(t *testing.T) {
	const (
		inAnHour  = "1797512400"
		seen      = `{"message":"API rate limit exceeded for integration ID Iv23abc. If you reach out to GitHub Support for help, please include the request ID 1DE9."}`
		secondary = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
		typed     = `{"errors":[{"type":"RATE_LIMITED","message":"x"}]}`
		older     = `{"errors":[{"type":"RATE_LIMIT","message":"x"}]}`
		untyped   = `{"errors":[{"message":"You have exceeded a secondary rate limit."}]}`
	)
	now := newFake(t).clock.now()
	hour, minute := time.Unix(1797512400, 0), now.Add(time.Minute)
	if hour.Sub(now) != time.Hour {
		t.Fatalf("the reset is %v after the clock's time", hour.Sub(now))
	}
	none := map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": inAnHour}
	some := map[string]string{"X-RateLimit-Remaining": "12", "X-RateLimit-Reset": inAnHour}
	for _, tt := range []struct {
		name    string
		graphQL bool
		answer  refusal
		want    time.Time // zero if it is no rate limit
	}{
		{"no calls left", false, refusal{403, none, ``}, hour},
		{"no calls left, as 429", false, refusal{429, none, ``}, hour},
		{"told when to try again", false, refusal{403, map[string]string{"Retry-After": "90"}, ``}, now.Add(90 * time.Second)},
		{"both, and the count starts again later", false, refusal{403, map[string]string{"Retry-After": "90", "X-RateLimit-Remaining": "0", "X-RateLimit-Reset": inAnHour}, ``}, hour},
		{"both, and it may try again later", false, refusal{403, map[string]string{"Retry-After": "7200", "X-RateLimit-Remaining": "0", "X-RateLimit-Reset": inAnHour}, ``}, now.Add(2 * time.Hour)},
		{"a message and no header", false, refusal{403, nil, seen}, minute},
		{"a message while calls are left", false, refusal{403, some, secondary}, minute},
		{"429 and nothing else", false, refusal{429, nil, ``}, minute},
		{"a time that has passed", false, refusal{403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1700000000"}, ``}, minute},
		{"a wait that is no number", false, refusal{403, map[string]string{"Retry-After": "soon"}, ``}, minute},
		{"403 that names no limit", false, refusal{403, some, `{"message":"Resource not accessible by integration"}`}, time.Time{}},
		{"404 with no calls left", false, refusal{404, none, `{"message":"Not Found"}`}, time.Time{}},

		{"a query, no calls left", true, refusal{200, none, typed}, hour},
		{"a query, told when to try again", true, refusal{200, map[string]string{"Retry-After": "90"}, typed}, now.Add(90 * time.Second)},
		{"a query, by the other type", true, refusal{200, none, older}, hour},
		{"a query, by a message in place of data and errors", true, refusal{200, some, secondary}, minute},
		{"a query, by a message beside null data", true, refusal{200, some, `{"data":null,"message":"You have exceeded a secondary rate limit."}`}, minute},
		{"a query, by such a message and a header", true, refusal{200, map[string]string{"Retry-After": "90"}, secondary}, now.Add(90 * time.Second)},
		{"a query, by the message", true, refusal{200, some, untyped}, minute},
		{"a query, refused with 403", true, refusal{403, some, secondary}, minute},
		{"a query with another error", true, refusal{200, none, `{"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`}, time.Time{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.handle("GET /repos/{owner}/{name}", tt.answer.serve)
			f.handle("POST /graphql", tt.answer.serve)
			c := f.app().Client(7)
			var err error
			if tt.graphQL {
				_, _, err = c.PullRequest(context.Background(), "acme", "api", 1)
			} else {
				_, _, err = c.Repository(context.Background(), "acme", "api")
			}
			until, limited := RateLimitedUntil(err)
			if limited != !tt.want.IsZero() || !until.Equal(tt.want) || IsRateLimited(err) != limited {
				t.Errorf("%v: limited %v until %v, want %v", err, limited, until, tt.want)
			}
		})
	}
	if _, limited := RateLimitedUntil(nil); limited {
		t.Error("no error is a rate limit")
	}
}

// GitHub's documentation does not say where the message of a refusal is. One beside data
// or errors decides nothing.
func TestGraphQLMessageBesideMore(t *testing.T) {
	client := func(answer string) *Client {
		f := newFake(t)
		f.handleGraphQL(func(gqlRequest) string {
			return answer + `,"message":"You have exceeded a secondary rate limit."}`
		})
		return f.app().Client(7)
	}
	if _, err := client(`{"data":{"search":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}}`).SearchPullRequests(context.Background(), "acme", time.Now()); err != nil {
		t.Errorf("beside data: %v, want none", err)
	}
	_, _, err := client(`{"data":null,"errors":[{"type":"INTERNAL","message":"Something went wrong"}]`).PullRequest(context.Background(), "acme", "api", 1)
	qe, isQE := errors.AsType[*GraphQLError](err)
	if !isQE || len(qe.Errors) != 1 || qe.Errors[0].Type != "INTERNAL" || IsRateLimited(err) {
		t.Errorf("beside errors: %v; want the errors that are there", err)
	}
	if _, ok, err := client(`{"data":null,"errors":[{"type":"NOT_FOUND","path":["repository"],"message":"x"}]`).PullRequest(context.Background(), "acme", "api", 1); ok || err != nil {
		t.Errorf("beside an error that says there is no repository: ok %v, err %v; want neither", ok, err)
	}
}

// Each refusal of a token has a name of its own. The answer for a deleted
// installation is GitHub's for an ID that the app has no installation with. That for
// a suspended one is as other projects report it, and has not been seen from GitHub
// here.
func TestInstallationTokenRefusals(t *testing.T) {
	for _, tt := range []struct {
		name            string
		answer          refusal
		gone, suspended bool
	}{
		{"deleted", refusal{404, nil, `{"message":"Not Found"}`}, true, false},
		{"suspended", refusal{403, nil, `{"message":"This installation has been suspended"}`}, false, true},
		{"another status with those words", refusal{422, nil, `{"message":"This installation has been suspended"}`}, false, false},
		{"refused for another reason", refusal{403, nil, `{"message":"Forbidden"}`}, false, false},
		{"refused for a rate limit", refusal{403, map[string]string{"Retry-After": "60"}, `{"message":"You have exceeded a secondary rate limit."}`}, false, false},
		{"failing", refusal{500, nil, ``}, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.handle("POST /app/installations/{id}/access_tokens", tt.answer.serve)
			_, _, err := f.app().Client(9).Repository(context.Background(), "acme", "api")
			if err == nil || errors.Is(err, ErrInstallationGone) != tt.gone || errors.Is(err, ErrInstallationSuspended) != tt.suspended || IsNotFound(err) {
				t.Errorf("err = %v", err)
			}
		})
	}
}
