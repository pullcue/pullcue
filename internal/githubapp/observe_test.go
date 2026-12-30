// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

// Every call is reported under a fixed name with what came of it, and each
// answer to an installation with how many calls it has left.
func TestObserve(t *testing.T) {
	f := newFake(t)
	limit := func(w http.ResponseWriter, resource, remaining string) {
		w.Header().Set("X-RateLimit-Limit", map[string]string{"core": "5000", "graphql": "6000"}[resource])
		w.Header().Set("X-RateLimit-Resource", resource)
		w.Header().Set("X-RateLimit-Remaining", remaining)
		w.Header().Set("X-RateLimit-Reset", "1700000000")
	}
	f.handle("GET /repos/{owner}/{name}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("name") {
		case "gone":
			limit(w, "core", "40")
			w.WriteHeader(http.StatusNotFound)
		case "limited":
			limit(w, "core", "0")
			w.WriteHeader(http.StatusForbidden)
		case "broken":
			w.WriteHeader(http.StatusBadGateway)
		default:
			limit(w, "core", "41")
			_, _ = io.WriteString(w, `{"id":5}`)
		}
	})
	f.handle("GET /app/installations/{id}", func(w http.ResponseWriter, _ *http.Request) {
		limit(w, "core", "3")
		_, _ = io.WriteString(w, `{"id":7}`)
	})
	var graph string
	f.handle("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
		limit(w, "graphql", "9")
		_, _ = io.WriteString(w, graph)
	})
	a := f.app()
	var calls []string
	var limits []string
	a.Observe = func(operation, outcome string, took time.Duration) {
		if took <= 0 {
			t.Errorf("%s took %v", operation, took)
		}
		calls = append(calls, operation+" "+outcome)
	}
	a.ObserveLimit = func(l Limit) {
		if !l.Reset.Equal(time.Unix(1700000000, 0)) {
			t.Errorf("reset at %v", l.Reset)
		}
		limits = append(limits, fmt.Sprintf("%d %s %d of %d", l.Installation, l.Resource, l.Remaining, l.Total))
	}
	c := a.Client(7)
	ctx := context.Background()
	for _, name := range []string{"r", "gone", "limited", "broken"} {
		_, _, _ = c.Repository(ctx, "o", name)
	}
	_, _, _ = a.Installation(ctx, 7)
	for _, graph = range []string{
		`{"data":{"repository":null}}`,
		`{"errors":[{"type":"NOT_FOUND","message":"x"}]}`,
		`{"errors":[{"type":"RATE_LIMITED","message":"x"}]}`,
		`{"errors":[{"type":"FORBIDDEN","message":"x"}]}`,
	} {
		_, _, _ = c.PullRequest(ctx, "o", "r", 1, false)
	}
	wantCalls := []string{"create_installation_token ok", "get_repository ok", "get_repository not_found", "get_repository rate_limited",
		"get_repository failed", "get_installation ok", "get_pull_request ok", "get_pull_request not_found",
		"get_pull_request rate_limited", "get_pull_request failed"}
	if !slices.Equal(calls, wantCalls) {
		t.Errorf("calls\n%q, want\n%q", calls, wantCalls)
	}
	g := "7 graphql 9 of 6000"
	wantLimits := []string{"7 core 41 of 5000", "7 core 40 of 5000", "7 core 0 of 5000", g, g, g, g}
	if !slices.Equal(limits, wantLimits) {
		t.Errorf("limits %q, want %q", limits, wantLimits)
	}
}

// A limit whose total GitHub leaves out is still reported.
func TestObserveLimitWithoutTotal(t *testing.T) {
	f := newFake(t)
	f.handle("GET /repos/{owner}/{name}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Remaining", "41")
		w.Header().Set("X-RateLimit-Reset", "1700000000")
		_, _ = io.WriteString(w, `{"id":5}`)
	})
	a := f.app()
	var got []Limit
	a.ObserveLimit = func(l Limit) { got = append(got, l) }
	_, _, _ = a.Client(7).Repository(context.Background(), "o", "r")
	if want := []Limit{{Installation: 7, Resource: "core", Remaining: 41, Reset: time.Unix(1700000000, 0)}}; !slices.Equal(got, want) {
		t.Errorf("limits %+v, want %+v", got, want)
	}
}

func TestObserveOAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tokenPath {
			_, _ = io.WriteString(w, `{"access_token":"t"}`)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	o := NewOAuth("id", "secret", srv.URL, srv.URL, srv.URL+"/callback")
	var calls []string
	o.Observe = func(operation, outcome string, _ time.Duration) { calls = append(calls, operation+" "+outcome) }
	_, _ = o.Exchange(context.Background(), "code")
	if want := []string{"create_user_token ok", "get_authenticated_user failed"}; !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
}

// A request is reported under its event's name only if its signature is right and
// PullCue uses the event, so that a request cannot make up a name.
func TestWebhooksObserve(t *testing.T) {
	unknown := func(body []byte) *http.Request {
		r := newRequest(body, sign(testSecret, body))
		r.Header.Set("X-GitHub-Event", "made_up")
		return r
	}
	bad := []byte(`{"number":"x"}`)
	for _, tt := range []struct {
		name  string
		req   *http.Request
		reply error
		want  string
		timed bool
	}{
		{"handled", newRequest(testBody, sign(testSecret, testBody)), nil, "pull_request handled", true},
		{"ignored", newRequest(testBody, sign(testSecret, testBody)), ErrIgnored, "pull_request ignored", true},
		{"failed", newRequest(testBody, sign(testSecret, testBody)), errors.New("x"), "pull_request failed", true},
		{"not decoded", newRequest(bad, sign(testSecret, bad)), nil, "pull_request refused", false},
		{"an event PullCue does not use", unknown(testBody), nil, " ignored", false},
		{"no signature", newRequest(testBody, ""), nil, " refused", false},
		{"a wrong signature", newRequest(testBody, sign("other", testBody)), nil, " refused", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := &recorder{reply: tt.reply}
			wh := NewWebhooks(testSecret, rec.handle, quietLog())
			var got []string
			wh.Observe = func(event, outcome string, took time.Duration) {
				got = append(got, event+" "+outcome)
				if (took > 0) != tt.timed {
					t.Errorf("took %v", took)
				}
			}
			wh.ServeHTTP(httptest.NewRecorder(), tt.req)
			if !slices.Equal(got, []string{tt.want}) {
				t.Errorf("reported %q, want %q", got, tt.want)
			}
		})
	}
}
