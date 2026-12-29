// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/notify"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
)

// slackAnswers is a Slack that gives one method a set answer, and takes every
// other call.
type slackAnswers struct {
	http.Handler
	method string
	answer http.HandlerFunc

	mu    sync.Mutex
	calls []string
}

func (s *slackAnswers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := strings.TrimPrefix(r.URL.Path, "/")
	s.mu.Lock()
	s.calls = append(s.calls, method)
	s.mu.Unlock()
	// The server sees that a client has gone only once it has read the request.
	_, _ = io.Copy(io.Discard, r.Body)
	if method == s.method {
		s.answer(w, r)
		return
	}
	_, _ = io.WriteString(w, `{"ok":true,"channel":"C1","ts":"9.9"}`)
}

// says answers with a status and a body.
func says(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func code(name string) http.HandlerFunc { return says(200, `{"ok":false,"error":"`+name+`"}`) }

// TestSlackAnswers has every answer of Slack's to each method that the delivery
// calls, given over HTTP, and what the delivery makes of it.
func TestSlackAnswers(t *testing.T) {
	const (
		told = iota
		// refused is a refusal of the request, and unclear one that may have been
		// carried out.
		refused
		unclear
		// waits asks for 30 seconds, and again for no time. Neither was carried out.
		waits
		waitsNot
		again
	)
	type answers struct{ message, edit, react int }
	all := func(a int) answers { return answers{a, a, a} }
	hangs := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	breaks := func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	limited := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		says(429, `{"ok":false,"error":"ratelimited"}`)(w, r)
	}
	tests := []struct {
		name   string
		answer http.HandlerFunc
		want   answers
	}{
		{"success", says(200, `{"ok":true,"channel":"C1","ts":"9.9"}`), all(told)},
		{"not_in_channel", code("not_in_channel"), all(refused)},
		{"channel_not_found", code("channel_not_found"), all(refused)},
		{"is_archived", code("is_archived"), all(refused)},
		{"message_not_found", code("message_not_found"), all(refused)},
		{"invalid_blocks", code("invalid_blocks"), all(refused)},
		{"a code that is not known", code("something_new"), all(refused)},
		{"HTTP 400", says(400, ""), all(refused)},
		{"HTTP 413", says(413, ""), all(refused)},
		{"HTTP 422", says(422, ""), all(refused)},
		{"already_reacted", code("already_reacted"), answers{refused, refused, told}},
		{"internal_error", code("internal_error"), all(unclear)},
		{"fatal_error", code("fatal_error"), all(unclear)},
		{"missing_scope", says(200, `{"ok":false,"error":"missing_scope","needed":"reactions:write"}`), answers{again, again, refused}},
		{"HTTP 429", limited, all(waits)},
		{"HTTP 429 with no wait", says(429, ""), all(waitsNot)},
		{"ratelimited", code("ratelimited"), all(waitsNot)},
		{"rate_limited", code("rate_limited"), all(waitsNot)},
		{"service_unavailable", code("service_unavailable"), all(again)},
		{"request_timeout", code("request_timeout"), all(again)},
		{"message_limit_exceeded", code("message_limit_exceeded"), all(again)},
		{"update_failed", code("update_failed"), all(again)},
		{"team_added_to_org", code("team_added_to_org"), all(again)},
		{"org_login_required", code("org_login_required"), all(again)},
		{"external_channel_migrating", code("external_channel_migrating"), all(again)},
		{"invalid_auth", code("invalid_auth"), all(again)},
		{"token_revoked", code("token_revoked"), all(again)},
		{"account_inactive", code("account_inactive"), all(again)},
		{"team_access_not_granted", code("team_access_not_granted"), all(again)},
		{"HTTP 500", says(500, "<html>oops</html>"), all(again)},
		{"HTTP 503", says(503, ""), all(again)},
		{"a proxy's page", says(200, "<html>sign in</html>"), all(again)},
		{"no answer", hangs, all(again)},
		{"a lost connection", breaks, all(again)},
		{"no connection", nil, all(again)},
	}
	calls := []struct {
		method string
		mode   records.Mode
		want   func(answers) int
	}{
		{"chat.postMessage", records.ModeThread, func(a answers) int { return a.message }},
		{"chat.update", records.ModeNone, func(a answers) int { return a.edit }},
		{"reactions.add", records.ModeEmoji, func(a answers) int { return a.react }},
	}
	for _, tt := range tests {
		for _, c := range calls {
			t.Run(tt.name+" to "+c.method, func(t *testing.T) {
				fake := &slackAnswers{method: c.method, answer: tt.answer}
				srv := httptest.NewServer(fake)
				defer srv.Close()
				url := srv.URL
				if tt.answer == nil {
					srv.Close()
				}
				var log bytes.Buffer
				client := slackapp.NewClient("xoxb-test", url+"/")
				d := notify.NewDelivery(notify.DeliveryDeps{Name: SlackDelivery, Records: records.New(store.NewMemory()), Sender: client, Directory: client,
					Reactions: notify.Reactions{Merged: []string{"tada"}}, Diagnose: client.Diagnose, Now: time.Now, Log: slog.New(slog.NewTextHandler(&log, nil))})

				// Only the edit is made of a post that shows another state.
				it := queue.Item{
					Entry: records.Entry{Event: records.EventMerged, Key: records.MergedKey}, Level: queue.Tell,
					PR:    records.PullRequest{Repository: "acme/api", Title: "Add rate limiting", State: records.PRMerged},
					Rule:  records.Rule{Number: 1, Channel: chat.Channel{ID: "C1"}, OnMerge: c.mode},
					Shows: records.PostMerged, State: records.PostMerged, Notes: map[string]string{"post": "C1/1.1"},
				}
				if c.method == "chat.update" {
					it.Shows = records.PostOpen
				}
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if tt.name == "no answer" {
					ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
					defer cancel()
				}
				res := d.Handle(ctx, queue.Job{Destination: "C1", Items: []queue.Item{it}})

				want := c.want(tt.want)
				got := res.Items[0]
				if res.Again != (want >= waits) || res.Err != nil {
					t.Fatalf("the result is %+v", res)
				}
				if res.Again && res.Why == "" || (res.Wait == 30*time.Second) != (want == waits) || want != waits && res.Wait != 0 {
					t.Errorf("wait %v because of %q", res.Wait, res.Why)
				}
				if !res.Again && (got.Outcome == queue.Told) != (want == told) || res.Reached != (want == told) {
					t.Errorf("the result is %+v", res)
				}
				if got.Outcome == queue.Refused && got.Why == "" {
					t.Error("the refusal has no reason")
				}
				if c.method == "chat.update" {
					state := map[int]records.PostState{told: records.PostMerged, unclear: records.PostUnknown, again: records.PostUnknown}[want]
					if state == "" {
						state = records.PostOpen
					}
					if got.State != state {
						t.Errorf("the post is taken to show %q, want %q", got.State, state)
					}
				}
				if tt.name == "missing_scope" && c.method == "reactions.add" && !strings.Contains(got.Why, "the bot scope reactions:write") {
					t.Errorf("the refusal does not name the scope: %q", got.Why)
				}
				if strings.Contains(log.String()+res.Why+got.Why, "xoxb-test") {
					t.Error("the token is shown")
				}

				// After HTTP 429 the same call is not made again, for any destination.
				if want == waits {
					fake.calls = nil
					again := d.Handle(ctx, queue.Job{Destination: "C2", Items: []queue.Item{it}})
					if !again.Again || again.Wait <= 0 || slices.Contains(fake.calls, c.method) {
						t.Errorf("a second destination: %+v, after the calls %q", again, fake.calls)
					}
				}
			})
		}
	}
}
