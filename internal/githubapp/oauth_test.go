// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	oauthClientID = "Iv1.testclient"
	oauthSecret   = "test-client-secret"
	oauthCode     = "code-123"
	oauthToken    = "ghu_TOKENMARKER"
	oauthCallback = "https://pullcue.example/github/connect"
)

// fakeOAuth is GitHub's token endpoint and /user. It counts how often the
// token is used.
type fakeOAuth struct {
	srv       *httptest.Server
	exchanges atomic.Int32
	uses      atomic.Int32
	// tokenAnswer, if set, replaces the token endpoint's answer.
	tokenAnswer string
	// user is /user's answer.
	user string
}

func newFakeOAuth(t *testing.T) *fakeOAuth {
	t.Helper()
	f := &fakeOAuth{user: `{"login":"octocat","id":583231,"type":"User","name":"The Octocat"}`}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		f.exchanges.Add(1)
		if r.Header.Get("Accept") != "application/json" {
			t.Errorf("token Accept %q", r.Header.Get("Accept"))
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		want := url.Values{"client_id": {oauthClientID}, "client_secret": {oauthSecret}, "code": {oauthCode}, "redirect_uri": {oauthCallback}}
		for k, v := range want {
			if r.PostForm.Get(k) != v[0] {
				t.Errorf("token form %s = %q", k, r.PostForm.Get(k))
			}
		}
		if r.URL.RawQuery != "" {
			t.Errorf("token request has a query: the secret must be in the body")
		}
		if f.tokenAnswer != "" {
			_, _ = io.WriteString(w, f.tokenAnswer)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"`+oauthToken+`","token_type":"bearer","scope":""}`)
	})
	mux.HandleFunc("GET /api/user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+oauthToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
			return
		}
		f.uses.Add(1)
		_, _ = io.WriteString(w, f.user)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOAuth) oauth() *OAuth {
	return NewOAuth(oauthClientID, oauthSecret, f.srv.URL+"/", f.srv.URL+"/api", oauthCallback)
}

func TestAuthorizeURL(t *testing.T) {
	o := NewOAuth(oauthClientID, oauthSecret, "https://github.com", "https://api.github.com", oauthCallback)
	u, err := url.Parse(o.AuthorizeURL("st.ate"))
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme+"://"+u.Host+u.Path != "https://github.com/login/oauth/authorize" {
		t.Errorf("URL %v", u)
	}
	q := u.Query()
	if q.Get("client_id") != oauthClientID || q.Get("redirect_uri") != oauthCallback || q.Get("state") != "st.ate" {
		t.Errorf("query %v", q)
	}
	if strings.Contains(u.String(), oauthSecret) {
		t.Error("the authorisation URL holds the client secret")
	}
}

func TestExchange(t *testing.T) {
	f := newFakeOAuth(t)
	acct, err := f.oauth().Exchange(context.Background(), oauthCode)
	if err != nil {
		t.Fatal(err)
	}
	if acct != (Account{ID: 583231, Login: "octocat", Type: "User"}) {
		t.Errorf("account %+v", acct)
	}
	if f.exchanges.Load() != 1 || f.uses.Load() != 1 {
		t.Errorf("exchanges %d, token uses %d", f.exchanges.Load(), f.uses.Load())
	}
}

func TestExchangeFailures(t *testing.T) {
	tests := []struct {
		name        string
		code        string
		tokenAnswer string
		user        string
		refused     bool
	}{
		{name: "no code", code: "", refused: true},
		{name: "a wrong client secret", code: oauthCode, tokenAnswer: `{"error":"incorrect_client_credentials"}`},
		{name: "refused code", code: oauthCode, tokenAnswer: `{"error":"bad_verification_code","error_description":"The code passed is incorrect or expired."}`, refused: true},
		{name: "no token", code: oauthCode, tokenAnswer: `{}`},
		{name: "no user", code: oauthCode, user: `{}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeOAuth(t)
			f.tokenAnswer = tt.tokenAnswer
			if tt.user != "" {
				f.user = tt.user
			}
			_, err := f.oauth().Exchange(context.Background(), tt.code)
			if err == nil {
				t.Fatal("no error")
			}
			if got := errors.Is(err, ErrCodeRefused); got != tt.refused {
				t.Errorf("ErrCodeRefused is %v of %v, want %v", got, err, tt.refused)
			}
			for _, s := range []string{oauthToken, oauthSecret, oauthCode} {
				if strings.Contains(err.Error(), s) {
					t.Errorf("error %q holds a secret value", err)
				}
			}
		})
	}
}

func TestExchangeTokenRefused(t *testing.T) {
	f := newFakeOAuth(t)
	f.tokenAnswer = `{"access_token":"ghu_other"}`
	_, err := f.oauth().Exchange(context.Background(), oauthCode)
	if !IsUnauthorized(err) {
		t.Fatalf("error %v, want 401", err)
	}
	if strings.Contains(err.Error(), "ghu_other") {
		t.Errorf("error %q holds the token", err)
	}
}
