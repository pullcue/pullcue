// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
)

const testToken = "xoxb-test-token"

// call is one request the fake Slack received.
type call struct {
	Method string
	Form   url.Values
	// Body is the request's body, for the methods slack-go sends as JSON.
	Body []byte
	Auth string
}

// fakeSlack stands in for Slack's Web API. Each method answers with the
// JSON its handler gives, or ok with nothing else.
type fakeSlack struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	calls   []call
	answers map[string]func(url.Values) (int, string)
}

func newFakeSlack(t *testing.T) *fakeSlack {
	f := &fakeSlack{t: t, answers: map[string]func(url.Values) (int, string){}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, ok := strings.CutPrefix(r.URL.Path, "/api/")
		if r.Method != http.MethodPost || !ok {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		reqBody, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("%s: %v", method, err)
		}
		r.Body = io.NopCloser(bytes.NewReader(reqBody))
		if err := r.ParseForm(); err != nil {
			t.Errorf("%s: %v", method, err)
		}
		f.mu.Lock()
		f.calls = append(f.calls, call{Method: method, Form: r.PostForm, Body: reqBody, Auth: r.Header.Get("Authorization")})
		answer := f.answers[method]
		f.mu.Unlock()
		status, body := http.StatusOK, `{"ok":true}`
		if answer != nil {
			status, body = answer(r.PostForm)
		}
		if status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "30")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSlack) answer(method string, fn func(url.Values) (int, string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[method] = fn
}

// answerJSON makes method answer 200 with body.
func (f *fakeSlack) answerJSON(method, body string) {
	f.answer(method, func(url.Values) (int, string) { return http.StatusOK, body })
}

func (f *fakeSlack) client() *Client { return NewClient(testToken, f.srv.URL+"/api/") }

// take returns the calls received since the last take.
func (f *fakeSlack) take() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

// expect checks that exactly one call was made since the last take, to
// method, with the token and the given form values. A value of "" means the
// field must be absent.
func (f *fakeSlack) expect(method string, want map[string]string) {
	f.t.Helper()
	calls := f.take()
	if len(calls) != 1 {
		f.t.Fatalf("%d calls, want one to %s: %+v", len(calls), method, calls)
	}
	c := calls[0]
	if c.Method != method {
		f.t.Errorf("called %s, want %s", c.Method, method)
	}
	if c.Form.Get("token") != testToken && c.Auth != "Bearer "+testToken {
		f.t.Errorf("%s was not sent the bot token", method)
	}
	for k, v := range want {
		if _, present := c.Form[k]; v == "" && present {
			f.t.Errorf("%s: %s = %q, want it absent", method, k, c.Form.Get(k))
		} else if got := c.Form.Get(k); got != v {
			f.t.Errorf("%s: %s = %q, want %q", method, k, got, v)
		}
	}
}

var testMessage = chat.NewMessage(
	chat.Line{chat.Text("Your PR is fully approved")},
	chat.Line{chat.Link("https://github.com/acme/api/pull/7", "acme/api #7"), chat.Text("  Use <b> & co")},
)

const testMarkup = "Your PR is fully approved\n<https://github.com/acme/api/pull/7|acme/api #7>  Use &lt;b&gt; &amp; co"

func TestDMThenEdit(t *testing.T) {
	f := newFakeSlack(t)
	f.answerJSON("chat.postMessage", `{"ok":true,"channel":"D0DM","ts":"1700000000.000100"}`)
	c := f.client()
	ctx := context.Background()

	ref, err := c.DM(ctx, chat.User{Tenant: "T1", ID: "U0DEV"}, testMessage)
	if err != nil {
		t.Fatal(err)
	}
	if ref != "D0DM/1700000000.000100" {
		t.Errorf("ref %q holds the user, not the conversation", ref)
	}
	f.expect("chat.postMessage", map[string]string{
		"channel": "U0DEV", "text": testMarkup, "unfurl_links": "false", "unfurl_media": "false",
		"thread_ts": "", "reply_broadcast": "",
	})

	edited := chat.NewMessage(chat.Line{chat.Text("edited")})
	if err := c.Edit(ctx, ref, edited); err != nil {
		t.Fatal(err)
	}
	// An edit with no card clears any blocks the message had.
	f.expect("chat.update", map[string]string{"channel": "D0DM", "ts": "1700000000.000100", "text": "edited", "blocks": "[]"})
}

// A message with a card goes as blocks, with its text for notifications,
// when sent and when edited.
func TestDMWithACard(t *testing.T) {
	f := newFakeSlack(t)
	f.answerJSON("chat.postMessage", `{"ok":true,"channel":"D0DM","ts":"1700000000.000100"}`)
	c := f.client()
	ctx := context.Background()
	blocksJSON := mustMarshal(t, blocks(cardMessage))

	ref, err := c.DM(ctx, chat.User{Tenant: "T1", ID: "U0DEV"}, cardMessage)
	if err != nil {
		t.Fatal(err)
	}
	f.expect("chat.postMessage", map[string]string{"channel": "U0DEV", "text": render(cardMessage), "blocks": blocksJSON})
	if err := c.Edit(ctx, ref, cardMessage); err != nil {
		t.Fatal(err)
	}
	f.expect("chat.update", map[string]string{"channel": "D0DM", "text": render(cardMessage), "blocks": blocksJSON})
}

// chat.update takes less text than chat.postMessage, so an edit's text is cut
// where the same message's was not when it was sent. Its blocks are whole.
func TestEditingACardCutsItsText(t *testing.T) {
	f := newFakeSlack(t)
	f.answerJSON("chat.postMessage", `{"ok":true,"channel":"C1","ts":"1700000000.000100"}`)
	c := f.client()
	ctx := context.Background()
	msg := cardMessage
	card := *cardMessage.Card
	card.Body = []chat.Line{{chat.Text(strings.Repeat("a & b ", 900))}}
	msg.Card = &card

	ref, err := c.Post(ctx, chat.Channel{ID: "C1"}, msg)
	if err != nil {
		t.Fatal(err)
	}
	f.expect("chat.postMessage", map[string]string{"text": render(msg)})
	if err := c.Edit(ctx, ref, msg); err != nil {
		t.Fatal(err)
	}
	calls := f.take()
	if len(calls) != 1 || calls[0].Method != "chat.update" {
		t.Fatalf("calls = %+v, want one edit", calls)
	}
	got := calls[0].Form.Get("text")
	if n := utf8.RuneCountInString(got); n > maxText || n < maxText-10 {
		t.Errorf("the edit's text has %d characters, want nearly %d", n, maxText)
	}
	if got := calls[0].Form.Get("blocks"); got != mustMarshal(t, blocks(msg)) {
		t.Errorf("the edit's blocks = %s", got)
	}
}

// A long message with no card has blocks too, so its text is cut the same way,
// with and without small print.
func TestEditingWithoutACard(t *testing.T) {
	f := newFakeSlack(t)
	c := f.client()
	msg := chat.NewMessage(chat.Line{chat.Text(strings.Repeat("a & b ", 900))})
	for _, small := range []bool{false, true} {
		if small {
			msg.SmallPrint = []chat.Line{{chat.Text("small")}}
		}
		want := fitLines(msg.AllLines(), maxText)
		if err := c.Edit(context.Background(), makeRef("C1", "1.2"), msg); err != nil {
			t.Fatal(err)
		}
		if calls := f.take(); len(calls) != 1 || calls[0].Form.Get("text") != want {
			t.Errorf("small print %v: the edit's text is not as wanted: %+v", small, calls)
		}
	}
}

// A message with buttons goes with an actions block, and an edit to one
// without buttons sends none, which removes them.
func TestDMWithButtonsThenEdit(t *testing.T) {
	f := newFakeSlack(t)
	f.answerJSON("chat.postMessage", `{"ok":true,"channel":"D0DM","ts":"1700000000.000100"}`)
	c := f.client()
	ctx := context.Background()
	offer := chat.Message{Lines: testMessage.Lines, Buttons: []chat.Button{{ID: "yes", Label: "Subscribe", Value: "100", Primary: true}}}

	ref, err := c.DM(ctx, chat.User{Tenant: "T1", ID: "U0DEV"}, offer)
	if err != nil {
		t.Fatal(err)
	}
	f.expect("chat.postMessage", map[string]string{"channel": "U0DEV", "text": testMarkup, "blocks": mustMarshal(t, blocks(offer))})
	if !strings.Contains(mustMarshal(t, blocks(offer)), `"type":"actions"`) {
		t.Error("the offer has no actions block")
	}
	if err := c.Edit(ctx, ref, testMessage); err != nil {
		t.Fatal(err)
	}
	f.expect("chat.update", map[string]string{"channel": "D0DM", "text": testMarkup, "blocks": "[]"})
}

func TestPostReplyReact(t *testing.T) {
	f := newFakeSlack(t)
	f.answer("chat.postMessage", func(v url.Values) (int, string) {
		ts := "1700000000.000200"
		if v.Get("thread_ts") != "" {
			ts = "1700000000.000300"
		}
		return http.StatusOK, `{"ok":true,"channel":"C0DEV","ts":"` + ts + `"}`
	})
	c := f.client()
	ctx := context.Background()

	ref, err := c.Post(ctx, chat.Channel{ID: "C0DEV"}, testMessage)
	if err != nil || ref != "C0DEV/1700000000.000200" {
		t.Fatalf("post: %q, %v", ref, err)
	}
	f.expect("chat.postMessage", map[string]string{
		"channel": "C0DEV", "text": testMarkup, "unfurl_links": "false", "unfurl_media": "false", "thread_ts": "",
	})

	reply, err := c.Reply(ctx, ref, testMessage, false)
	if err != nil || reply != "C0DEV/1700000000.000300" {
		t.Fatalf("reply: %q, %v", reply, err)
	}
	f.expect("chat.postMessage", map[string]string{
		"channel": "C0DEV", "thread_ts": "1700000000.000200", "text": testMarkup, "reply_broadcast": "",
	})

	if _, err := c.Reply(ctx, ref, testMessage, true); err != nil {
		t.Fatal(err)
	}
	f.expect("chat.postMessage", map[string]string{
		"channel": "C0DEV", "thread_ts": "1700000000.000200", "reply_broadcast": "true",
	})

	if err := c.React(ctx, ref, "tada"); err != nil {
		t.Fatal(err)
	}
	f.expect("reactions.add", map[string]string{"channel": "C0DEV", "timestamp": "1700000000.000200", "name": "tada"})

	f.answerJSON("reactions.add", `{"ok":false,"error":"already_reacted"}`)
	if err := c.React(ctx, ref, "tada"); err != nil {
		t.Errorf("a reaction already there: %v", err)
	}
	f.expect("reactions.add", map[string]string{"name": "tada"})
}

func TestErrorClass(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		permanent bool
		refused   bool
	}{
		{"channel not found", 200, `{"ok":false,"error":"channel_not_found"}`, true, false},
		{"not in channel", 200, `{"ok":false,"error":"not_in_channel"}`, true, false},
		{"archived", 200, `{"ok":false,"error":"is_archived"}`, true, false},
		{"user not found", 200, `{"ok":false,"error":"user_not_found"}`, true, false},
		{"message not found", 200, `{"ok":false,"error":"message_not_found"}`, true, false},
		{"cannot DM a bot", 200, `{"ok":false,"error":"cannot_dm_bot"}`, true, false},
		{"too long", 200, `{"ok":false,"error":"msg_too_long"}`, true, false},
		{"channel deleted, on an edit", 200, `{"ok":false,"error":"is_inactive"}`, true, false},
		{"posting suspended by an admin", 200, `{"ok":false,"error":"ekm_access_denied"}`, true, false},
		{"a message that takes no replies", 200, `{"ok":false,"error":"cannot_reply_to_message"}`, true, false},
		{"a locked thread", 200, `{"ok":false,"error":"restricted_action_thread_locked"}`, true, false},
		{"reactions locked", 200, `{"ok":false,"error":"thread_locked"}`, true, false},
		{"too many kinds of reaction", 200, `{"ok":false,"error":"too_many_emoji"}`, true, false},
		{"an unknown emoji", 200, `{"ok":false,"error":"invalid_name"}`, true, false},
		{"not in the conversation", 200, `{"ok":false,"error":"no_permission"}`, true, false},
		{"blocks Slack does not take", 200, `{"ok":false,"error":"invalid_blocks"}`, true, false},
		{"blocks that are too long", 200, `{"ok":false,"error":"msg_blocks_too_long"}`, true, false},
		{"no text", 200, `{"ok":false,"error":"no_text"}`, true, false},
		{"bad arguments", 200, `{"ok":false,"error":"invalid_arguments"}`, true, false},
		{"DMs to the app turned off", 200, `{"ok":false,"error":"messages_tab_disabled"}`, true, false},
		{"a view that is closed", 200, `{"ok":false,"error":"not_found"}`, true, false},
		{"a code PullCue does not know", 200, `{"ok":false,"error":"something_new"}`, true, false},
		{"a request that is too large", 413, `<html>too large</html>`, true, false},
		{"a proxy in the way", 403, `<html>no</html>`, false, false},
		{"an answer that is not Slack's", 200, `<html>sign in</html>`, false, false},
		{"bad token", 200, `{"ok":false,"error":"invalid_auth"}`, false, true},
		{"revoked token", 200, `{"ok":false,"error":"token_revoked"}`, false, true},
		{"missing scope", 200, `{"ok":false,"error":"missing_scope"}`, false, false},
		{"rate limited", 429, `{"ok":false,"error":"ratelimited"}`, false, false},
		{"rate limited in the body", 200, `{"ok":false,"error":"ratelimited"}`, false, false},
		{"server error", 500, `<html>oops</html>`, false, false},
		{"internal error", 200, `{"ok":false,"error":"internal_error"}`, false, false},
		{"fatal error", 200, `{"ok":false,"error":"fatal_error"}`, false, false},
		{"unavailable", 200, `{"ok":false,"error":"service_unavailable"}`, false, false},
		{"timed out", 200, `{"ok":false,"error":"request_timeout"}`, false, false},
		{"an edit that failed inside Slack", 200, `{"ok":false,"error":"update_failed"}`, false, false},
		{"too many messages", 200, `{"ok":false,"error":"rate_limited"}`, false, false},
		{"a workspace being migrated", 200, `{"ok":false,"error":"team_added_to_org"}`, false, false},
		{"a channel being migrated", 200, `{"ok":false,"error":"external_channel_migrating"}`, false, false},
		{"a token without the workspace", 200, `{"ok":false,"error":"team_access_not_granted"}`, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			for _, m := range []string{"chat.postMessage", "chat.update", "reactions.add", "users.info", "auth.test", "views.update"} {
				f.answer(m, func(url.Values) (int, string) { return tt.status, tt.body })
			}
			c := f.client()
			ctx := context.Background()
			ref := chat.MessageRef("C1/1.2")
			_, postErr := c.Post(ctx, chat.Channel{ID: "C1"}, testMessage)
			_, dmErr := c.DM(ctx, chat.User{ID: "U1"}, testMessage)
			_, replyErr := c.Reply(ctx, ref, testMessage, true)
			_, nameErr := c.DisplayName(ctx, chat.User{ID: "U1"})
			_, authErr := c.CheckInstall(ctx)
			errs := map[string]error{
				"post": postErr, "dm": dmErr, "reply": replyErr,
				"edit": c.Edit(ctx, ref, testMessage), "react": c.React(ctx, ref, "x"),
				"users.info": nameErr, "auth.test": authErr,
				"views.update": c.UpdateView(ctx, "V1", slack.ModalViewRequest{}),
			}
			for op, err := range errs {
				if err == nil {
					t.Errorf("%s: no error", op)
					continue
				}
				if chat.IsPermanent(err) != tt.permanent {
					t.Errorf("%s: %v: permanent %v, want %v", op, err, chat.IsPermanent(err), tt.permanent)
				}
				if IsRefused(err) != tt.refused {
					t.Errorf("%s: %v: refused %v, want %v", op, err, IsRefused(err), tt.refused)
				}
				if gone := strings.Contains(tt.body, `"not_found"`); IsViewGone(err) != gone {
					t.Errorf("%s: %v: view gone %v, want %v", op, err, IsViewGone(err), gone)
				}
				if strings.Contains(err.Error(), testToken) {
					t.Errorf("%s: the error shows the token", op)
				}
			}
		})
	}
}

// TestErrorMarks checks what an error says of Slack's answer beside whether it is
// permanent. All of them may be tried again.
func TestErrorMarks(t *testing.T) {
	const second = time.Second
	tests := []struct {
		name            string
		status          int
		body            string
		limited         bool
		wait            time.Duration
		unclear, access bool
	}{
		{"rate limited", 429, `{"ok":false,"error":"ratelimited"}`, true, 30 * second, false, false},
		{"rate limited in the body", 200, `{"ok":false,"error":"ratelimited"}`, true, 0, false, false},
		{"rate limited by the older code", 200, `{"ok":false,"error":"rate_limited"}`, true, 0, false, false},
		{"internal error", 200, `{"ok":false,"error":"internal_error"}`, false, 0, true, false},
		{"fatal error", 200, `{"ok":false,"error":"fatal_error"}`, false, 0, true, false},
		{"missing scope", 200, `{"ok":false,"error":"missing_scope","needed":"some:scope"}`, false, 0, false, true},
		{"unavailable", 200, `{"ok":false,"error":"service_unavailable"}`, false, 0, false, false},
		{"message limit", 200, `{"ok":false,"error":"message_limit_exceeded"}`, false, 0, false, false},
		{"server error", 500, `<html>oops</html>`, false, 0, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			for _, m := range []string{"chat.postMessage", "chat.update", "reactions.add"} {
				f.answer(m, func(url.Values) (int, string) { return tt.status, tt.body })
			}
			c, ctx, ref := f.client(), context.Background(), chat.MessageRef("C1/1.2")
			_, postErr := c.Post(ctx, chat.Channel{ID: "C1"}, testMessage)
			for op, err := range map[string]error{"post": postErr, "edit": c.Edit(ctx, ref, testMessage), "react": c.React(ctx, ref, "x")} {
				wait, limited := chat.IsRateLimited(err)
				if limited != tt.limited || wait != tt.wait {
					t.Errorf("%s: %v: limited %v for %v", op, err, limited, wait)
				}
				if chat.IsUnclear(err) != tt.unclear {
					t.Errorf("%s: %v: unclear %v", op, err, chat.IsUnclear(err))
				}
				// Only a reaction needs a scope that posts and edits do not.
				if want := tt.access && op == "react"; chat.LacksAccess(err) != want || want && !strings.Contains(err.Error(), "the bot scope some:scope") {
					t.Errorf("%s: %v: lacks an access %v", op, err, chat.LacksAccess(err))
				}
			}
		})
	}

	f := newFakeSlack(t)
	f.answerJSON("reactions.add", `{"ok":false,"error":"missing_scope"}`)
	if err := f.client().React(context.Background(), "C1/1.2", "x"); err == nil || !strings.Contains(err.Error(), "the bot scope reactions:write") {
		t.Errorf("an answer that does not name the scope: %v", err)
	}
}

func TestDiagnose(t *testing.T) {
	tests := []struct {
		status int
		body   string
		want   string
	}{
		{200, `{"ok":true,"team_id":"T1"}`, "Slack answers and takes no messages"},
		{200, `{"ok":false,"error":"token_revoked"}`, "Slack refuses PullCue's token: token_revoked"},
		{200, `{"ok":false,"error":"team_access_not_granted"}`, "Slack answers a check of PullCue's token with team_access_not_granted"},
		{503, `<html>no</html>`, "Slack answers a check of PullCue's token with HTTP 503"},
		{429, ``, "Slack answers a check of PullCue's token with HTTP 429"},
	}
	for _, tt := range tests {
		f := newFakeSlack(t)
		f.answer("auth.test", func(url.Values) (int, string) { return tt.status, tt.body })
		c := f.client()
		if got := c.Diagnose(context.Background()); got != tt.want {
			t.Errorf("after %s: %q, want %q", tt.body, got, tt.want)
		}
		if c.Install() != (Install{}) {
			t.Error("the diagnosis changed what is known of the install")
		}
	}
	f := newFakeSlack(t)
	f.srv.Close()
	if got := f.client().Diagnose(context.Background()); got != "Slack cannot be reached" {
		t.Errorf("with no server: %q", got)
	}
}

// A call Slack never answers ends by itself, with the caller's time not used up,
// and may be tried again.
func TestACallThatHangsEnds(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stop }))
	defer srv.Close()
	defer close(stop)
	c := NewClient(testToken, srv.URL+"/")
	if c.http.Timeout != callTimeout {
		t.Fatalf("a call may take %v, want %v", c.http.Timeout, callTimeout)
	}
	c.http.Timeout = 50 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := c.DM(ctx, chat.User{ID: "U1"}, testMessage)
	if err == nil || chat.IsPermanent(err) || ctx.Err() != nil {
		t.Errorf("DM = %v, with the caller's context %v; want an error that can be retried and time left", err, ctx.Err())
	}
}

func TestBadReference(t *testing.T) {
	f := newFakeSlack(t)
	c := f.client()
	ctx := context.Background()
	for _, ref := range []chat.MessageRef{"", "C1", "C1/", "/1.2"} {
		_, replyErr := c.Reply(ctx, ref, testMessage, false)
		for op, err := range map[string]error{
			"reply": replyErr, "edit": c.Edit(ctx, ref, testMessage), "react": c.React(ctx, ref, "x"),
		} {
			if !chat.IsPermanent(err) {
				t.Errorf("%s on %q: %v, want a permanent error", op, ref, err)
			}
		}
	}
	if calls := f.take(); len(calls) != 0 {
		t.Errorf("Slack was called for a bad reference: %+v", calls)
	}
}

func TestCheckInstall(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		want   Install
		model  string
		tenant string
	}{
		{
			"workspace",
			`{"ok":true,"url":"https://x.slack.com/","team":"x","user":"pull_cue","team_id":"T1","user_id":"U0BOT","bot_id":"B1","is_enterprise_install":false}`,
			Install{TeamID: "T1", BotUserID: "U0BOT", BotID: "B1"},
			"workspace install",
			"T1",
		},
		{
			"workspace in Grid",
			`{"ok":true,"team_id":"T1","user_id":"U0BOT","enterprise_id":"E1","is_enterprise_install":false}`,
			Install{TeamID: "T1", EnterpriseID: "E1", BotUserID: "U0BOT"},
			"workspace install in a Grid organisation",
			"E1",
		},
		{
			"org-level",
			`{"ok":true,"team_id":"","user_id":"U0BOT","enterprise_id":"E1","is_enterprise_install":true}`,
			Install{EnterpriseID: "E1", OrgLevel: true, BotUserID: "U0BOT"},
			"org-level install",
			"E1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			f.answerJSON("auth.test", tt.body)
			c := f.client()
			if got := c.Install(); got != (Install{}) {
				t.Errorf("before the check: %+v", got)
			}
			got, err := c.CheckInstall(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want || c.Install() != tt.want {
				t.Errorf("install %+v, kept %+v, want %+v", got, c.Install(), tt.want)
			}
			if got.Model() != tt.model {
				t.Errorf("model %q, want %q", got.Model(), tt.model)
			}
			if got.Tenant() != tt.tenant {
				t.Errorf("tenant %q, want %q", got.Tenant(), tt.tenant)
			}
			f.expect("auth.test", nil)
		})
	}
}

func TestDisplayName(t *testing.T) {
	tests := []struct {
		name string
		user string
		want string
	}{
		{"display name", `{"name":"dev","real_name":"Dev Eloper","profile":{"display_name":"devvy","real_name":"Dev Eloper"}}`, "devvy"},
		{"real name", `{"name":"dev","real_name":"Dev Eloper","profile":{"display_name":"","real_name":"Dev Eloper"}}`, "Dev Eloper"},
		{"user name", `{"name":"dev","profile":{}}`, "dev"},
		{"nothing", `{"profile":{}}`, "U0DEV"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			f.answerJSON("users.info", `{"ok":true,"user":`+tt.user+`}`)
			got, err := f.client().DisplayName(context.Background(), chat.User{Tenant: "T1", ID: "U0DEV"})
			if err != nil || got != tt.want {
				t.Errorf("DisplayName = %q, %v, want %q", got, err, tt.want)
			}
			f.expect("users.info", map[string]string{"user": "U0DEV"})
		})
	}
}

func TestHandle(t *testing.T) {
	tests := []struct {
		name   string
		answer string
		// want is empty when there must be an error.
		want string
	}{
		{"user name", `{"ok":true,"user":{"name":"dev","real_name":"Dev Eloper","profile":{"display_name":"Bob Smith","real_name":"Dev Eloper"}}}`, "@dev"},
		{"no user name", `{"ok":true,"user":{"name":"","real_name":"Bob Smith","profile":{"display_name":"bob","real_name":"Bob Smith"}}}`, "U0DEV"},
		{"a user name that reverses text", `{"ok":true,"user":{"name":"dev\u202ebob"}}`, "U0DEV"},
		{"a user name with hidden text", `{"ok":true,"user":{"name":"dev\u200b"}}`, "U0DEV"},
		{"the user cannot be read", `{"ok":false,"error":"internal_error"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			f.answerJSON("users.info", tt.answer)
			got, err := f.client().Handle(context.Background(), chat.User{Tenant: "T1", ID: "U0DEV"})
			if got != tt.want || (err != nil) != (tt.want == "") {
				t.Errorf("Handle = %q, %v, want %q", got, err, tt.want)
			}
			f.expect("users.info", map[string]string{"user": "U0DEV"})
		})
	}
}

func TestAccount(t *testing.T) {
	const active, gone = `{"name":"dev","deleted":false}`, `{"name":"dev","deleted":true}`
	tests := []struct {
		name   string
		status int
		answer string
		want   chat.Account
		known  bool
		// fails is whether there must be an error, and limited whether it says that
		// Slack was asked too often.
		fails, limited bool
	}{
		{"active", 200, `{"ok":true,"user":` + active + `}`, chat.Account{Handle: "@dev"}, true, false, false},
		{"deactivated", 200, `{"ok":true,"user":` + gone + `}`, chat.Account{Handle: "@dev", Deactivated: true}, true, false, false},
		{"does not say", 200, `{"ok":true,"user":{"name":"dev"}}`, chat.Account{Handle: "@dev"}, true, false, false},
		{"no user", 200, `{"ok":true}`, chat.Account{Handle: "U0DEV"}, true, false, false},
		{"not found", 200, `{"ok":false,"error":"user_not_found"}`, chat.Account{}, false, false, false},
		{"not visible", 200, `{"ok":false,"error":"user_not_visible"}`, chat.Account{}, false, false, false},
		{"refused, with a user", 200, `{"ok":false,"error":"internal_error","user":` + gone + `}`, chat.Account{}, false, true, false},
		{"an error of the server, with a user", 500, `{"ok":true,"user":` + gone + `}`, chat.Account{}, false, true, false},
		{"not JSON", 200, `<html>`, chat.Account{}, false, true, false},
		{"token revoked", 200, `{"ok":false,"error":"token_revoked"}`, chat.Account{}, false, true, false},
		{"scope missing", 200, `{"ok":false,"error":"missing_scope"}`, chat.Account{}, false, true, false},
		{"a code PullCue does not know", 200, `{"ok":false,"error":"users_not_found"}`, chat.Account{}, false, true, false},
		{"limited by status", 429, ``, chat.Account{}, false, true, true},
		{"limited by code", 200, `{"ok":false,"error":"ratelimited"}`, chat.Account{}, false, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			f.answer("users.info", func(url.Values) (int, string) { return tt.status, tt.answer })
			got, known, err := f.client().Account(context.Background(), chat.User{Tenant: "T1", ID: "U0DEV"})
			if got != tt.want || known != tt.known || (err != nil) != tt.fails {
				t.Errorf("Account = %+v, %v, %v; want %+v, %v, failure %v", got, known, err, tt.want, tt.known, tt.fails)
			}
			if wait, limited := chat.IsRateLimited(err); limited != tt.limited || tt.status == 429 && wait != 30*time.Second {
				t.Errorf("limited %v, wait %v", limited, wait)
			}
			f.expect("users.info", map[string]string{"user": "U0DEV"})
		})
	}
}

func TestPublishHome(t *testing.T) {
	f := newFakeSlack(t)
	view := slack.HomeTabViewRequest{Blocks: slack.Blocks{BlockSet: []slack.Block{
		slack.NewSectionBlock(slack.NewTextBlockObject(slack.PlainTextType, "Hello", false, false), nil, nil),
	}}}
	if err := f.client().PublishHome(context.Background(), chat.User{Tenant: "T1", ID: "U0DEV"}, view); err != nil {
		t.Fatal(err)
	}
	calls := f.take()
	if len(calls) != 1 || calls[0].Method != "views.publish" || calls[0].Auth != "Bearer "+testToken {
		t.Fatalf("calls = %+v, want one views.publish with the bot token", calls)
	}
	var got struct {
		UserID string `json:"user_id"`
		View   struct {
			Type   string            `json:"type"`
			Blocks []json.RawMessage `json:"blocks"`
		} `json:"view"`
	}
	if err := json.Unmarshal(calls[0].Body, &got); err != nil {
		t.Fatalf("body %s: %v", calls[0].Body, err)
	}
	if got.UserID != "U0DEV" || got.View.Type != "home" || len(got.View.Blocks) != 1 {
		t.Errorf("published %s", calls[0].Body)
	}

	f.answerJSON("views.publish", `{"ok":false,"error":"invalid_blocks"}`)
	err := f.client().PublishHome(context.Background(), chat.User{Tenant: "T1", ID: "U0DEV"}, view)
	if errorCode(err) != "invalid_blocks" || !chat.IsPermanent(err) {
		t.Errorf("a refused view: %v", err)
	}
}

func TestModalViews(t *testing.T) {
	f := newFakeSlack(t)
	c := f.client()
	view := slack.ModalViewRequest{
		Title:           slack.NewTextBlockObject(slack.PlainTextType, "Rules", false, false),
		PrivateMetadata: `{"channel":"C1"}`,
		Blocks: slack.Blocks{BlockSet: []slack.Block{
			slack.NewSectionBlock(slack.NewTextBlockObject(slack.PlainTextType, "Hello", false, false), nil, nil),
		}},
	}
	type sent struct {
		Trigger    string `json:"trigger_id"`
		ViewID     string `json:"view_id"`
		ExternalID string `json:"external_id"`
		View       struct {
			Type            string            `json:"type"`
			PrivateMetadata string            `json:"private_metadata"`
			Blocks          []json.RawMessage `json:"blocks"`
		} `json:"view"`
	}
	for _, tt := range []struct {
		method  string
		call    func() (string, error)
		trigger string
		viewID  string
	}{
		{"views.open", func() (string, error) { return c.OpenView(context.Background(), "T-1", view) }, "T-1", ""},
		{"views.push", func() (string, error) { return c.PushView(context.Background(), "T-2", view) }, "T-2", ""},
		{"views.update", func() (string, error) { return "", c.UpdateView(context.Background(), "V-3", view) }, "", "V-3"},
		{"views.update", func() (string, error) { return "", c.UpdateExternalView(context.Background(), "V-4-ID", view) }, "", ""},
	} {
		wantID := ""
		if tt.trigger != "" {
			wantID = "VNEW"
		}
		f.answerJSON(tt.method, `{"ok":true,"view":{"id":"VNEW"}}`)
		if id, err := tt.call(); err != nil || id != wantID {
			t.Fatalf("%s: view %q, %v", tt.method, id, err)
		}
		calls := f.take()
		if len(calls) != 1 || calls[0].Method != tt.method || calls[0].Auth != "Bearer "+testToken {
			t.Fatalf("calls = %+v, want one %s with the bot token", calls, tt.method)
		}
		var got sent
		if err := json.Unmarshal(calls[0].Body, &got); err != nil {
			t.Fatalf("body %s: %v", calls[0].Body, err)
		}
		if wantExternal := tt.method == "views.update" && tt.viewID == ""; (got.ExternalID == "V-4-ID") != wantExternal {
			t.Errorf("%s sent %s", tt.method, calls[0].Body)
		}
		if got.Trigger != tt.trigger || got.ViewID != tt.viewID || got.View.Type != "modal" ||
			got.View.PrivateMetadata != `{"channel":"C1"}` || len(got.View.Blocks) != 1 {
			t.Errorf("%s sent %s", tt.method, calls[0].Body)
		}

		f.answerJSON(tt.method, `{"ok":false,"error":"expired_trigger_id"}`)
		if _, err := tt.call(); errorCode(err) != "expired_trigger_id" || !chat.IsPermanent(err) || !strings.Contains(err.Error(), tt.method) {
			t.Errorf("%s refused: %v", tt.method, err)
		}
		f.take()
	}
}

func TestCanPost(t *testing.T) {
	f := newFakeSlack(t)
	c := f.client()
	channel := chat.Channel{ID: "C1"}
	for _, tt := range []struct {
		name   string
		answer string
		want   bool
		err    []string
	}{
		{"a member", `{"ok":true,"channel":{"id":"C1","name":"alerts","is_channel":true,"is_member":true}}`, true, nil},
		{"not a member", `{"ok":true,"channel":{"id":"C1","is_channel":true,"is_member":false}}`, false, nil},
		{"a private channel it was not invited to", `{"ok":false,"error":"channel_not_found"}`, false, nil},
		{"a missing scope", `{"ok":false,"error":"missing_scope","needed":"channels:read","provided":"commands,chat:write"}`,
			false, []string{"conversations.info", "missing_scope", "channels:read and groups:read", "reinstalled"}},
		{"another failure", `{"ok":false,"error":"internal_error"}`, false, []string{"conversations.info", "internal_error"}},
	} {
		f.answerJSON("conversations.info", tt.answer)
		ok, err := c.CanPost(context.Background(), channel)
		f.expect("conversations.info", map[string]string{"channel": "C1"})
		if ok != tt.want {
			t.Errorf("%s: CanPost = %v, want %v", tt.name, ok, tt.want)
		}
		// Membership gives the same answer, with the channel's name if Slack
		// showed the channel.
		f.answerJSON("conversations.info", tt.answer)
		name, member, _ := c.Membership(context.Background(), channel)
		f.expect("conversations.info", map[string]string{"channel": "C1"})
		if wantName := map[bool]string{true: "alerts"}[tt.name == "a member"]; name != wantName || member != tt.want {
			t.Errorf("%s: Membership = %q, %v, want %q, %v", tt.name, name, member, wantName, tt.want)
		}
		switch {
		case tt.err == nil && err != nil:
			t.Errorf("%s: %v", tt.name, err)
		case tt.err != nil && err == nil:
			t.Errorf("%s: no error", tt.name)
		}
		for _, s := range tt.err {
			if err != nil && !strings.Contains(err.Error(), s) {
				t.Errorf("%s: %q does not say %q", tt.name, err, s)
			}
		}
	}
}

func TestJoin(t *testing.T) {
	f := newFakeSlack(t)
	c := f.client()
	for _, tt := range []struct {
		name      string
		answer    string
		err       []string
		permanent bool
	}{
		{"joined", `{"ok":true,"channel":{"id":"C1","is_channel":true,"is_member":true}}`, nil, false},
		{"already in", `{"ok":true,"channel":{"id":"C1","is_channel":true,"is_member":true},"warning":"already_in_channel","response_metadata":{"warnings":["already_in_channel"]}}`, nil, false},
		{"private, and hidden from the bot", `{"ok":false,"error":"channel_not_found"}`, []string{"conversations.join", "channel_not_found"}, true},
		{"private", `{"ok":false,"error":"method_not_supported_for_channel_type"}`, []string{"conversations.join", "method_not_supported_for_channel_type"}, true},
		{"archived", `{"ok":false,"error":"is_archived"}`, []string{"conversations.join", "is_archived"}, true},
		{"a missing scope", `{"ok":false,"error":"missing_scope","needed":"channels:join","provided":"commands,chat:write"}`,
			[]string{"conversations.join", "missing_scope", "the bot scope channels:join", "reinstalled"}, false},
		{"another failure", `{"ok":false,"error":"internal_error"}`, []string{"conversations.join", "internal_error"}, false},
	} {
		f.answerJSON("conversations.join", tt.answer)
		err := c.Join(context.Background(), chat.Channel{ID: "C1"})
		f.expect("conversations.join", map[string]string{"channel": "C1"})
		if (err != nil) != (tt.err != nil) || chat.IsPermanent(err) != tt.permanent {
			t.Errorf("%s: %v, permanent %v; want an error %v, permanent %v", tt.name, err, chat.IsPermanent(err), tt.err != nil, tt.permanent)
		}
		for _, s := range tt.err {
			if err != nil && !strings.Contains(err.Error(), s) {
				t.Errorf("%s: %q does not say %q", tt.name, err, s)
			}
		}
	}
}

func TestCanceled(t *testing.T) {
	f := newFakeSlack(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := f.client().Post(ctx, chat.Channel{ID: "C1"}, testMessage)
	if !errors.Is(err, context.Canceled) || chat.IsPermanent(err) {
		t.Errorf("a cancelled post: %v", err)
	}
}

func TestCheckApp(t *testing.T) {
	tests := []struct {
		name string
		auth string
		want map[string]string
	}{
		{"workspace", `{"ok":true,"team_id":"T1","user_id":"U0BOT","bot_id":"B1"}`, map[string]string{"bot": "B1", "team_id": ""}},
		{"org-level", `{"ok":true,"team_id":"","user_id":"U0BOT","bot_id":"B1","enterprise_id":"E1","is_enterprise_install":true}`,
			map[string]string{"bot": "B1", "team_id": "E1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			f.answerJSON("auth.test", tt.auth)
			f.answerJSON("bots.info", `{"ok":true,"bot":{"id":"B1","app_id":"A1","user_id":"U0BOT","name":"pull_cue"}}`)
			c := f.client()
			if _, err := c.CheckInstall(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.take()
			app, err := c.CheckApp(context.Background())
			if err != nil || app != "A1" {
				t.Fatalf("CheckApp = %q, %v", app, err)
			}
			f.expect("bots.info", tt.want)
		})
	}

	// Before auth.test has succeeded there is no bot to ask about.
	f := newFakeSlack(t)
	if _, err := f.client().CheckApp(context.Background()); err == nil {
		t.Error("no error before CheckInstall")
	}
	if calls := f.take(); len(calls) != 0 {
		t.Errorf("calls %+v", calls)
	}

	// A failure, or an answer with no app, keeps no app.
	for _, body := range []string{`{"ok":false,"error":"missing_scope"}`, `{"ok":true,"bot":{"id":"B1"}}`} {
		f := newFakeSlack(t)
		f.answerJSON("auth.test", `{"ok":true,"team_id":"T1","user_id":"U0BOT","bot_id":"B1"}`)
		f.answerJSON("bots.info", body)
		c := f.client()
		if _, err := c.CheckInstall(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := c.CheckApp(context.Background()); err == nil {
			t.Errorf("%s: no error", body)
		}
		if c.homeURL() != "" {
			t.Errorf("%s: home %q", body, c.homeURL())
		}
	}
}

// A link to the settings page goes as a link to the app's Home tab once the
// app and the workspace are known, in the text and in the blocks, and as
// text before.
func TestSettingsLink(t *testing.T) {
	msg := chat.Message{
		Card:       &chat.Card{Title: chat.Line{chat.Text("Subscribed")}, Body: []chat.Line{{chat.Text("Adjust it in "), chat.SettingsLink("App Home")}}},
		Lines:      []chat.Line{{chat.SettingsLink("Settings")}},
		SmallPrint: []chat.Line{{chat.SettingsLink("Small")}},
	}
	const link = "slack://app?team=T1&id=A1&tab=home"
	tests := []struct {
		name    string
		auth    string
		app     bool
		text    string
		inBlock string
	}{
		{"app not known", `{"ok":true,"team_id":"T1","user_id":"U0BOT","bot_id":"B1"}`, false,
			"Subscribed\nAdjust it in App Home\nSettings\n\nSmall", `"text":"Adjust it in App Home"`},
		{"workspace", `{"ok":true,"team_id":"T1","user_id":"U0BOT","bot_id":"B1"}`, true,
			"Subscribed\nAdjust it in <slack://app?team=T1&amp;id=A1&amp;tab=home|App Home>\n<slack://app?team=T1&amp;id=A1&amp;tab=home|Settings>\n\n<slack://app?team=T1&amp;id=A1&amp;tab=home|Small>",
			`"text":"Adjust it in \u003cslack://app?team=T1\u0026amp;id=A1\u0026amp;tab=home|App Home\u003e"`},
		{"org-level, with no one workspace", `{"ok":true,"team_id":"","user_id":"U0BOT","bot_id":"B1","enterprise_id":"E1","is_enterprise_install":true}`, true,
			"Subscribed\nAdjust it in App Home\nSettings\n\nSmall", `"text":"Adjust it in App Home"`},
		{"org-level, with a team named", `{"ok":true,"team_id":"E1","user_id":"U0BOT","bot_id":"B1","enterprise_id":"E1","is_enterprise_install":true}`, true,
			"Subscribed\nAdjust it in App Home\nSettings\n\nSmall", `"text":"Adjust it in App Home"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			f.answerJSON("auth.test", tt.auth)
			f.answerJSON("bots.info", `{"ok":true,"bot":{"id":"B1","app_id":"A1"}}`)
			f.answerJSON("chat.postMessage", `{"ok":true,"channel":"D0DM","ts":"1700000000.000100"}`)
			c := f.client()
			ctx := context.Background()
			if _, err := c.CheckInstall(ctx); err != nil {
				t.Fatal(err)
			}
			if tt.app {
				if _, err := c.CheckApp(ctx); err != nil {
					t.Fatal(err)
				}
			}
			f.take()
			ref, err := c.DM(ctx, chat.User{Tenant: "T1", ID: "U0DEV"}, msg)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Edit(ctx, ref, msg); err != nil {
				t.Fatal(err)
			}
			for _, cl := range f.take() {
				if got := cl.Form.Get("text"); got != tt.text {
					t.Errorf("%s: text %q, want %q", cl.Method, got, tt.text)
				}
				if b := cl.Form.Get("blocks"); !strings.Contains(b, tt.inBlock) {
					t.Errorf("%s: blocks %s lack %s", cl.Method, b, tt.inBlock)
				}
			}
			// The message sent is not changed.
			if msg.Card.Body[0][1].Kind != chat.SpanSettings || msg.Lines[0][0].Kind != chat.SpanSettings {
				t.Error("the caller's message was changed")
			}
			if tt.name == "workspace" && c.homeURL() != link {
				t.Errorf("home %q", c.homeURL())
			}
		})
	}
}

// A profile is a link to the user's in the install's workspace, never a
// mention, and text where there is no one workspace.
func TestProfileLink(t *testing.T) {
	u := chat.User{Tenant: "T1", ID: "U7"}
	for _, tt := range []struct{ name, auth, text string }{
		{"workspace", `{"ok":true,"team_id":"T1","user_id":"U0BOT","bot_id":"B1"}`, "by <slack://user?team=T1&amp;id=U7|@carol>"},
		{"org-level", `{"ok":true,"team_id":"E1","user_id":"U0BOT","bot_id":"B1","enterprise_id":"E1","is_enterprise_install":true}`, "by @carol"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			f.answerJSON("auth.test", tt.auth)
			f.answerJSON("chat.postMessage", `{"ok":true,"channel":"C1","ts":"1700000000.000100"}`)
			c := f.client()
			if _, err := c.CheckInstall(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.take()
			if _, err := c.Post(context.Background(), chat.Channel{ID: "C1"}, chat.NewMessage(chat.Line{chat.Text("by "), chat.Profile(u, "@carol")})); err != nil {
				t.Fatal(err)
			}
			if got := f.take()[0].Form.Get("text"); got != tt.text {
				t.Errorf("text %q, want %q", got, tt.text)
			}
		})
	}
}

// Workspaces reads every page of auth.teams.list with the bot token.
func TestWorkspaces(t *testing.T) {
	f := newFakeSlack(t)
	f.answer("auth.teams.list", func(form url.Values) (int, string) {
		if form.Get("cursor") == "" {
			return http.StatusOK, `{"ok":true,"teams":[{"id":"T1","name":"Alpha"}],"response_metadata":{"next_cursor":"page2"}}`
		}
		return http.StatusOK, `{"ok":true,"teams":[{"id":"T2","name":"Beta"}],"response_metadata":{"next_cursor":""}}`
	})
	got, err := f.client().Workspaces(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []Workspace{{"T1", "Alpha"}, {"T2", "Beta"}}; !slices.Equal(got, want) {
		t.Errorf("workspaces %v, want %v", got, want)
	}
	calls := f.take()
	if len(calls) != 2 || calls[1].Form.Get("cursor") != "page2" || calls[0].Form.Get("limit") != "100" {
		t.Errorf("calls %+v", calls)
	}
	for _, c := range calls {
		if c.Form.Get("token") != testToken && c.Auth != "Bearer "+testToken {
			t.Errorf("%s was not sent the bot token", c.Method)
		}
	}

	// None, and a refusal.
	f.answerJSON("auth.teams.list", `{"ok":true,"teams":[]}`)
	if got, err := f.client().Workspaces(context.Background()); err != nil || len(got) != 0 {
		t.Errorf("none: %v, %v", got, err)
	}
	f.answerJSON("auth.teams.list", `{"ok":false,"error":"invalid_auth"}`)
	if _, err := f.client().Workspaces(context.Background()); err == nil || !strings.Contains(err.Error(), "auth.teams.list") {
		t.Errorf("refused: %v", err)
	}
}
