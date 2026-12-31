// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/oauth2"
)

// A token is used again while it has more than a minute left.
func TestPostgresTokenKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fetched := 0
		tokens := newGoogleTokens(func() (*oauth2.Token, error) {
			fetched++
			return &oauth2.Token{AccessToken: fmt.Sprintf("token-%d", fetched), Expiry: time.Now().Add(time.Hour)}, nil
		})
		for _, step := range []struct {
			wait time.Duration
			want string
		}{{0, "token-1"}, {59*time.Minute - time.Second, "token-1"}, {2 * time.Second, "token-2"}, {time.Minute, "token-2"}, {2 * time.Hour, "token-3"}} {
			time.Sleep(step.wait)
			got, err := tokens.token(t.Context())
			if err != nil || got != step.want {
				t.Errorf("after another %s: %q, %v, want %q", step.wait, got, err, step.want)
			}
		}
	})
}

// A call waits for its context at the longest, only one request is made at a
// time, and a token that comes late is kept.
func TestPostgresTokenLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fetched := 0
		tokens := newGoogleTokens(func() (*oauth2.Token, error) {
			fetched++
			time.Sleep(30 * time.Second)
			return &oauth2.Token{AccessToken: "late", Expiry: time.Now().Add(time.Hour)}, nil
		})
		start := time.Now()
		for range 5 {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			if _, err := tokens.token(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("error %v, want the context's", err)
			}
			cancel()
		}
		if took := time.Since(start); took != 25*time.Second {
			t.Errorf("5 calls took %s, want 25s", took)
		}
		got, err := tokens.token(t.Context())
		if err != nil || got != "late" || fetched != 1 {
			t.Errorf("%q, %v after %d requests, want the late token of the first", got, err, fetched)
		}
	})
}

// A failure is not kept.
func TestPostgresTokenFailure(t *testing.T) {
	fail := errors.New("no token")
	tokens := newGoogleTokens(func() (*oauth2.Token, error) {
		if fail != nil {
			return nil, fail
		}
		return &oauth2.Token{AccessToken: "token", Expiry: time.Now().Add(time.Hour)}, nil
	})
	if _, err := tokens.token(t.Context()); !errors.Is(err, fail) {
		t.Errorf("error %v, want %v", err, fail)
	}
	fail = nil
	if got, err := tokens.token(t.Context()); err != nil || got != "token" {
		t.Errorf("%q, %v after the failure", got, err)
	}
}

// A machine without credentials has a reason that names the places where PullCue
// looked. The error is the google package's own.
func TestPostgresTokenNoCredentials(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	err := errors.New("google: could not find default credentials. See https://cloud.google.com/docs for more information")
	got := tokenProblem(err, &lastRequest{}, "", postgresCredentialsVariable).Error()
	if !strings.Contains(got, "PullCue looked for PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE, then GOOGLE_APPLICATION_CREDENTIALS") {
		t.Errorf("%q", got)
	}
}

// With a proxy that is down, the proxy is named and not the token service alone.
func TestPostgresTokenProxyDown(t *testing.T) {
	transport := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", User: url.UserPassword("u", "hunter2"), Host: "127.0.0.1:1"})}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://token.invalid/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := transport.RoundTrip(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("the request was answered")
	}
	if got := networkProblem(err); !strings.Contains(got, "the proxy that HTTPS_PROXY names does not work") || strings.Contains(got, "hunter2") {
		t.Errorf("%q", got)
	}
}
