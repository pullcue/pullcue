// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"fmt"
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
		}{{0, "token-1"}, {59*time.Minute - time.Second, "token-1"}, {time.Second, "token-2"}, {time.Minute, "token-2"}, {2 * time.Hour, "token-3"}} {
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
		return &oauth2.Token{AccessToken: "token"}, nil
	})
	if _, err := tokens.token(t.Context()); !errors.Is(err, fail) {
		t.Errorf("error %v, want %v", err, fail)
	}
	fail = nil
	if got, err := tokens.token(t.Context()); err != nil || got != "token" {
		t.Errorf("%q, %v after the failure", got, err)
	}
}

// The reasons that the metadata and google packages give in text alone. What
// they say otherwise is not shown.
func TestPostgresTokenProblem(t *testing.T) {
	for text, want := range map[string]string{
		"google: could not find default credentials. See https://cloud.google.com/docs for more information": "PullCue looked for PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE, then GOOGLE_APPLICATION_CREDENTIALS",
		"private key should be a PEM or plain PKCS1 or PKCS8; hunter2":                                       "a reason that PullCue does not show",
		"oauth2/google: status code 403: hunter2":                                                            "a reason that PullCue does not show",
	} {
		got := tokenProblem(errors.New(text), &lastRequest{}, postgresCredentialsVariable).Error()
		if !strings.Contains(got, want) || strings.Contains(got, "hunter2") {
			t.Errorf("%q gives %q, want %q in it", text, got, want)
		}
	}
}
