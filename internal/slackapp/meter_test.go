// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
)

// An answer that breaks off keeps its status and headers, so that Slack's wait is
// still respected.
func TestObserveBrokenOff(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("cut"))
	}))
	defer srv.Close()
	c := NewClient(testToken, srv.URL+"/api/")
	var calls []string
	c.Observe(func(method, outcome string, _ time.Duration) { calls = append(calls, method+" "+outcome) })
	_, err := c.DM(context.Background(), chat.User{ID: "U1"}, chat.NewMessage(chat.Line{chat.Text("hello")}))
	if wait, limited := chat.IsRateLimited(err); !limited || wait != 30*time.Second {
		t.Errorf("rate limited %v, wait %v: %v", limited, wait, err)
	}
	if want := []string{"chat.postMessage rate_limited"}; !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
}

// Each call is reported by its method, whether PullCue or the library makes it,
// and its answer is still read as before.
func TestObserve(t *testing.T) {
	f := newFakeSlack(t)
	c := NewClient(testToken, f.srv.URL+"/api/")
	var calls []string
	c.Observe(func(method, outcome string, took time.Duration) {
		if took <= 0 {
			t.Errorf("%s took %v", method, took)
		}
		calls = append(calls, method+" "+outcome)
	})
	ctx := context.Background()
	post := func(status int, body string) error {
		f.answer("chat.postMessage", func(url.Values) (int, string) { return status, body })
		_, err := c.DM(ctx, chat.User{ID: "U1"}, chat.NewMessage(chat.Line{chat.Text("hello")}))
		return err
	}
	if err := post(http.StatusOK, `{"ok":true,"channel":"D1","ts":"1.2"}`); err != nil {
		t.Errorf("a call that worked: %v", err)
	}
	if err := post(http.StatusOK, `{"ok":false,"error":"user_not_found"}`); errorCode(err) != "user_not_found" {
		t.Errorf("a refusal: %v", err)
	}
	for _, a := range []struct {
		status int
		body   string
	}{{http.StatusTooManyRequests, ""}, {http.StatusOK, `{"ok":false,"error":"ratelimited"}`}, {http.StatusBadGateway, "<html>"}, {http.StatusOK, "<html>"}} {
		if post(a.status, a.body) == nil {
			t.Errorf("%d %s: no error", a.status, a.body)
		}
	}
	if _, err := c.CheckInstall(ctx); err != nil {
		t.Error(err)
	}
	f.srv.Close()
	if _, err := c.CheckInstall(ctx); err == nil {
		t.Error("a call to a server that has gone succeeded")
	}
	want := []string{"chat.postMessage ok", "chat.postMessage refused", "chat.postMessage rate_limited", "chat.postMessage rate_limited",
		"chat.postMessage failed", "chat.postMessage failed", "auth.test ok", "auth.test failed"}
	if !slices.Equal(calls, want) {
		t.Errorf("calls\n%q, want\n%q", calls, want)
	}
}
