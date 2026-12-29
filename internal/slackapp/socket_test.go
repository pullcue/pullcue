// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/socketmode"

	"github.com/pullcue/pullcue/internal/chat"
)

// fakeHandler records each call, in order with the acknowledgements, and
// answers with what it is given.
type fakeHandler struct {
	mu      sync.Mutex
	log     *[]string
	got     []any
	command chat.Message
	reply   SubmissionReply
	options []*slack.OptionBlockObject
	panics  bool
	// early answers before the event is recorded, and again after it. silent
	// never answers.
	early, silent bool
}

func (h *fakeHandler) record(ev any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.got = append(h.got, ev)
	*h.log = append(*h.log, "handle")
	if h.panics {
		panic("handler failed")
	}
}

func (h *fakeHandler) Command(_ context.Context, c Command, answer func(chat.Message)) {
	h.around(c, func() { answer(h.command) })
}

func (h *fakeHandler) Submission(_ context.Context, s Submission, answer func(SubmissionReply)) {
	h.around(s, func() { answer(h.reply) })
}

// around records an event and answers it: first if the handler is early, not
// at all if it is silent, and otherwise afterwards.
func (h *fakeHandler) around(ev any, answer func()) {
	if h.early {
		answer()
	}
	h.record(ev)
	if !h.silent {
		answer()
	}
}

func (h *fakeHandler) Action(_ context.Context, a Action)          { h.record(a) }
func (h *fakeHandler) HomeOpened(_ context.Context, o HomeOpened)  { h.record(o) }
func (h *fakeHandler) UserChanged(_ context.Context, u UserChange) { h.record(u) }

func (h *fakeHandler) Suggest(_ context.Context, s Suggestion) []*slack.OptionBlockObject {
	h.record(s)
	return h.options
}

// ackRecord is one acknowledgement, with its payload as JSON.
type ackRecord struct {
	EnvelopeID string
	Payload    string
}

// testSocket returns a socket with h as its handler, whose acknowledgements
// are recorded in acks and whose log is written to logs. Each handler call
// and each acknowledgement is noted in order.
func testSocket(t *testing.T, h *fakeHandler) (s *Socket, acks *[]ackRecord, order *[]string, logs *bytes.Buffer) {
	t.Helper()
	var mu sync.Mutex
	acks, order, logs = &[]ackRecord{}, &[]string{}, &bytes.Buffer{}
	h.log = order
	s = &Socket{
		handler: h,
		log:     slog.New(slog.NewTextHandler(&lockedWriter{w: logs}, &slog.HandlerOptions{Level: slog.LevelDebug})),
		ack: func(_ context.Context, envelopeID string, payload any) error {
			mu.Lock()
			defer mu.Unlock()
			p := ""
			if payload != nil {
				b, err := json.Marshal(payload)
				if err != nil {
					t.Errorf("acknowledgement payload: %v", err)
				}
				p = string(b)
			}
			*acks = append(*acks, ackRecord{envelopeID, p})
			h.mu.Lock()
			*order = append(*order, "ack")
			h.mu.Unlock()
			return nil
		},
	}
	return s, acks, order, logs
}

type lockedWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestDispatchAcknowledgements(t *testing.T) {
	view := &slack.ModalViewRequest{Type: slack.VTModal, Title: slack.NewTextBlockObject(slack.PlainTextType, "Rules", false, false)}
	tests := []struct {
		name      string
		req       socketmode.Request
		handler   *fakeHandler
		wantAck   string
		wantOrder string
	}{
		{
			name:      "a command answered",
			req:       request("slash_commands", commandPayload("")),
			handler:   &fakeHandler{command: chat.NewMessage(chat.Line{chat.Text("PullCue <is> running & "), chat.Link("https://example.com/a", "here")})},
			wantAck:   `{"response_type":"ephemeral","text":"PullCue \u0026lt;is\u0026gt; running \u0026amp; \u003chttps://example.com/a|here\u003e"}`,
			wantOrder: "handle ack",
		},
		{
			name:      "a command answered with nothing",
			req:       request("slash_commands", commandPayload("")),
			wantAck:   "",
			wantOrder: "handle ack",
		},
		{
			name:      "a submission closed",
			req:       request("interactive", submissionPayload(`{"id":"T1"}`, "null")),
			wantAck:   "",
			wantOrder: "handle ack",
		},
		{
			name:      "a submission refused",
			req:       request("interactive", submissionPayload(`{"id":"T1"}`, "null")),
			handler:   &fakeHandler{reply: SubmissionReply{Errors: map[string]string{"repositories": "Not found"}, View: view}},
			wantAck:   `{"response_action":"errors","errors":{"repositories":"Not found"}}`,
			wantOrder: "handle ack",
		},
		{
			name:      "a submission replaced",
			req:       request("interactive", submissionPayload(`{"id":"T1"}`, "null")),
			handler:   &fakeHandler{reply: SubmissionReply{View: view}},
			wantAck:   `{"response_action":"update","view":{"type":"modal","title":{"type":"plain_text","text":"Rules","emoji":false},"blocks":null}}`,
			wantOrder: "handle ack",
		},
		{
			name:      "a submission that closes every view",
			req:       request("interactive", submissionPayload(`{"id":"T1"}`, "null")),
			handler:   &fakeHandler{reply: SubmissionReply{CloseAll: true}},
			wantAck:   `{"response_action":"clear"}`,
			wantOrder: "handle ack",
		},
		{
			name:      "a command answered before the work",
			req:       request("slash_commands", commandPayload("")),
			handler:   &fakeHandler{early: true, command: chat.NewMessage(chat.Line{chat.Text("once")})},
			wantAck:   `{"response_type":"ephemeral","text":"once"}`,
			wantOrder: "ack handle",
		},
		{
			name:      "a submission answered before the work",
			req:       request("interactive", submissionPayload(`{"id":"T1"}`, "null")),
			handler:   &fakeHandler{early: true, reply: SubmissionReply{Errors: map[string]string{"repositories": "Not found"}}},
			wantAck:   `{"response_action":"errors","errors":{"repositories":"Not found"}}`,
			wantOrder: "ack handle",
		},
		{
			name:      "a command never answered",
			req:       request("slash_commands", commandPayload("")),
			handler:   &fakeHandler{silent: true},
			wantOrder: "handle ack",
		},
		{
			name:      "a submission never answered",
			req:       request("interactive", submissionPayload(`{"id":"T1"}`, "null")),
			handler:   &fakeHandler{silent: true},
			wantOrder: "handle ack",
		},
		{
			name:      "a submission whose handler panics after its answer",
			req:       request("interactive", submissionPayload(`{"id":"T1"}`, "null")),
			handler:   &fakeHandler{early: true, panics: true, reply: SubmissionReply{Errors: map[string]string{"repositories": "Not found"}}},
			wantAck:   `{"response_action":"errors","errors":{"repositories":"Not found"}}`,
			wantOrder: "ack handle",
		},
		{
			name:      "a menu",
			req:       request("interactive", suggestionPayload("", "null")),
			handler:   &fakeHandler{options: []*slack.OptionBlockObject{slack.NewOptionBlockObject("S7", slack.NewTextBlockObject(slack.PlainTextType, "@dev", false, false), nil)}},
			wantAck:   `{"options":[{"text":{"type":"plain_text","text":"@dev","emoji":false},"value":"S7"}]}`,
			wantOrder: "handle ack",
		},
		{
			name:      "a menu with no options",
			req:       request("interactive", suggestionPayload("", "null")),
			wantAck:   `{"options":[]}`,
			wantOrder: "handle ack",
		},
		{
			name:      "a menu whose handler panics",
			req:       request("interactive", suggestionPayload("", "null")),
			handler:   &fakeHandler{panics: true},
			wantOrder: "handle ack",
		},
		{
			name:      "an action",
			req:       request("interactive", blockActionInView),
			wantOrder: "ack handle",
		},
		{
			name:      "home opened",
			req:       request("events_api", eventPayload("", homeOpened)),
			wantOrder: "ack handle",
		},
		{
			name:      "a user change",
			req:       request("events_api", eventPayload("", userChange(true))),
			wantOrder: "ack handle",
		},
		{
			name:      "a user change that deactivates nobody",
			req:       request("events_api", eventPayload("", userChange(false))),
			wantOrder: "ack",
		},
		{
			name:      "an interaction that is not used",
			req:       request("interactive", `{"type":"view_closed","user":{"id":"U1","team_id":"T1"},"team":{"id":"T1"}}`),
			wantOrder: "ack",
		},
		{
			name:      "a request that does not decode",
			req:       request("slash_commands", `not json`),
			wantOrder: "ack",
		},
		{
			name:      "a command whose handler panics",
			req:       request("slash_commands", commandPayload("")),
			handler:   &fakeHandler{panics: true, command: chat.NewMessage(chat.Line{chat.Text("never sent")})},
			wantOrder: "handle ack",
		},
		{
			name:      "an action whose handler panics",
			req:       request("interactive", blockActionInView),
			handler:   &fakeHandler{panics: true},
			wantOrder: "ack handle",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := tt.handler
			if h == nil {
				h = &fakeHandler{}
			}
			s, acks, order, _ := testSocket(t, h)
			s.dispatch(context.Background(), context.Background(), tt.req)
			if got := strings.Join(*order, " "); got != tt.wantOrder {
				t.Errorf("order %q, want %q", got, tt.wantOrder)
			}
			if len(*acks) != 1 {
				t.Fatalf("%d acknowledgements, want 1", len(*acks))
			}
			if got := (*acks)[0]; got.EnvelopeID != "env-1" || got.Payload != tt.wantAck {
				t.Errorf("acknowledged %s with %s\nwant %s", got.EnvelopeID, got.Payload, tt.wantAck)
			}
		})
	}
}

// Slack sends a change to anyone's profile. Those who were not deactivated are
// left out of the log, at every level.
func TestDispatchLogsNoOrdinaryUserChange(t *testing.T) {
	var buf bytes.Buffer
	s, _, _, _ := testSocket(t, &fakeHandler{})
	s.log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s.dispatch(t.Context(), t.Context(), request("events_api", eventPayload("", userChange(false))))
	if out := buf.String(); strings.Contains(out, "U1") || strings.Contains(out, "ann") || strings.Contains(out, `msg="Slack request"`) {
		t.Errorf("the log names the user: %s", out)
	}
}

func TestDispatchPassesTheDecodedEvent(t *testing.T) {
	h := &fakeHandler{}
	s, _, _, _ := testSocket(t, h)
	s.dispatch(context.Background(), context.Background(), request("events_api", eventPayload(`"enterprise_id":"E1",`, homeOpened)))
	want := []any{HomeOpened{User: gridUser, Tab: TabHome}}
	if len(h.got) != 1 || h.got[0] != want[0] {
		t.Errorf("handler got %#v, want %#v", h.got, want)
	}
}

// TestDispatchLog checks that each request writes one line, and that no
// trigger, text, value, metadata or response URL reaches the log.
func TestDispatchLog(t *testing.T) {
	h := &fakeHandler{command: chat.NewMessage(chat.Line{chat.Text("REPLYMARKER")}),
		reply: SubmissionReply{Errors: map[string]string{"repositories": "ERRORMARKER"}}}
	s, _, _, logs := testSocket(t, h)
	for _, req := range []socketmode.Request{
		request("slash_commands", commandPayload("")),
		request("interactive", blockActionInView),
		request("interactive", checkboxesInModal),
		request("interactive", submissionPayload(`{"id":"T1"}`, "null")),
		request("interactive", suggestionPayload("VALUEMARKER", "null")),
		request("events_api", eventPayload("", homeOpened)),
		request("events_api", eventPayload("", userChange(true))),
	} {
		s.dispatch(context.Background(), context.Background(), req)
	}
	out := logs.String()
	if n := strings.Count(out, `msg="Slack request"`); n != 7 {
		t.Errorf("%d request lines, want 7:\n%s", n, out)
	}
	// A menu asks at each character, so its line is a debug one.
	if n := strings.Count(out, "level=DEBUG"); n != 1 || !strings.Contains(out, `level=DEBUG msg="Slack request" kind=suggestion action_id=ping_group`) {
		t.Errorf("%d debug lines, want the menu's:\n%s", n, out)
	}
	for _, marker := range []string{"TRIGGERMARKER", "RESPONSEMARKER", "METADATAMARKER", "VALUEMARKER", "REPLYMARKER", "ERRORMARKER", "connect now", "verification"} {
		if strings.Contains(out, marker) {
			t.Errorf("the log holds %s:\n%s", marker, out)
		}
	}
	for _, want := range []string{"kind=command", "command=/pullcue", "reply=ephemeral", "kind=action", "action_id=edit", "action_id=events",
		"kind=submission", "callback=rule_form", "reply=errors", "kind=home_opened", "kind=user_change", "deactivated=true"} {
		if !strings.Contains(out, want) {
			t.Errorf("the log does not hold %s:\n%s", want, out)
		}
	}
}

// TestDispatchLogsTheAnswer checks that the log says when a request was
// answered, apart from how long the whole call took, also when it panicked.
func TestDispatchLogsTheAnswer(t *testing.T) {
	for _, panics := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			s, _, _, logs := testSocket(t, &fakeHandler{})
			s.handler = slowHandler{Handler: s.handler, panics: panics}
			s.dispatch(t.Context(), t.Context(), request("interactive", submissionPayload(`{"id":"T1"}`, "null")))
			if out := logs.String(); !strings.Contains(out, "answered=1s duration=5s") {
				t.Errorf("the log does not say when the answer was sent:\n%s", out)
			}
		})
	}
}

// slowHandler answers a submission after a second, and works for 4 more.
type slowHandler struct {
	Handler
	panics bool
}

func (h slowHandler) Submission(_ context.Context, _ Submission, answer func(SubmissionReply)) {
	time.Sleep(time.Second)
	answer(SubmissionReply{})
	time.Sleep(4 * time.Second)
	if h.panics {
		panic("handler failed")
	}
}

func TestEvent(t *testing.T) {
	ctx := context.Background()

	t.Run("connected", func(t *testing.T) {
		s, _, _, logs := testSocket(t, &fakeHandler{})
		if err := s.event(ctx, ctx, socketmode.Event{Type: socketmode.EventTypeConnected, Data: &socketmode.ConnectedEvent{ConnectionCount: 1}}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(logs.String(), `msg="Slack socket connected" connection=2`) {
			t.Errorf("log: %s", logs)
		}
	})

	t.Run("a connection error is logged and tried again", func(t *testing.T) {
		s, _, _, logs := testSocket(t, &fakeHandler{})
		err := s.event(ctx, ctx, socketmode.Event{Type: socketmode.EventTypeConnectionError,
			Data: &slack.ConnectionErrorEvent{Attempt: 1, Backoff: time.Second, ErrorObj: errors.New("dial failed")}})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(logs.String(), "could not connect the Slack socket") {
			t.Errorf("log: %s", logs)
		}
	})

	t.Run("a refused token stops the socket", func(t *testing.T) {
		s, _, _, _ := testSocket(t, &fakeHandler{})
		err := s.event(ctx, ctx, socketmode.Event{Type: socketmode.EventTypeConnectionError,
			Data: &slack.ConnectionErrorEvent{Attempt: 1, ErrorObj: slack.SlackErrorResponse{Err: "not_allowed_token_type"}}})
		if !IsRefused(err) {
			t.Errorf("got %v, want a refusal", err)
		}
	})

	t.Run("a message that cannot be read is acknowledged and not logged", func(t *testing.T) {
		s, acks, _, logs := testSocket(t, &fakeHandler{})
		msg := json.RawMessage(`{"envelope_id":"env-9","type":"events_api","payload":{"trigger_id":"TRIGGERMARKER"}}`)
		if err := s.event(ctx, ctx, socketmode.Event{Type: socketmode.EventTypeErrorBadMessage,
			Data: &socketmode.ErrorBadMessage{Cause: errors.New("bad"), Message: msg}}); err != nil {
			t.Fatal(err)
		}
		if len(*acks) != 1 || (*acks)[0] != (ackRecord{"env-9", ""}) {
			t.Errorf("acknowledgements %v", *acks)
		}
		if strings.Contains(logs.String(), "TRIGGERMARKER") {
			t.Errorf("log holds the message: %s", logs)
		}
	})

	t.Run("a request is handled in its own goroutine", func(t *testing.T) {
		h := &fakeHandler{}
		s, acks, _, _ := testSocket(t, h)
		req := request("slash_commands", commandPayload(""))
		if err := s.event(ctx, ctx, socketmode.Event{Type: socketmode.EventTypeSlashCommand, Request: &req}); err != nil {
			t.Fatal(err)
		}
		s.handlers.Wait()
		if len(h.got) != 1 || len(*acks) != 1 {
			t.Errorf("handled %d, acknowledged %d", len(h.got), len(*acks))
		}
	})
}

// TestRunRefused runs the socket against a Slack that refuses the app-level
// token, and expects Run to stop with that refusal.
func TestRunRefused(t *testing.T) {
	f := newFakeSlack(t)
	f.answerJSON("apps.connections.open", `{"ok":false,"error":"invalid_auth"}`)
	s := NewSocket("xapp-test-token", f.srv.URL+"/api/", &fakeHandler{log: &[]string{}}, quietLog())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := s.Run(ctx)
	if !IsRefused(err) {
		t.Fatalf("got %v, want a refusal", err)
	}
	calls := f.take()
	if len(calls) == 0 || calls[0].Method != "apps.connections.open" || calls[0].Auth != "Bearer xapp-test-token" {
		t.Errorf("calls %+v", calls)
	}
}

// TestRunStops runs the socket against a Slack that cannot be reached, and
// expects Run to keep trying and to return nil once it is stopped.
func TestRunStops(t *testing.T) {
	f := newFakeSlack(t)
	called := make(chan struct{}, 10)
	f.answer("apps.connections.open", func(url.Values) (int, string) {
		called <- struct{}{}
		return http.StatusServiceUnavailable, `{"ok":false}`
	})
	s := NewSocket("xapp-test-token", f.srv.URL+"/api/", &fakeHandler{log: &[]string{}}, quietLog())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	<-called
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after it was stopped")
	}
}

// silentWebsocket starts a server that opens each websocket asked for, sends
// first on it and then nothing more, not even a hello or a ping. It returns
// the server's websocket address.
func silentWebsocket(t *testing.T, first string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		// The key and the GUID are what RFC 6455 has a server answer with.
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
			base64.StdEncoding.EncodeToString(sum[:]))
		_, _ = rw.WriteString(first)
		_ = rw.Flush()
		_, _ = io.Copy(io.Discard, conn) // until the socket closes it
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

// runSocket runs s until the test ends, and returns what it reports to
// OnConnection.
func runSocket(t *testing.T, s *Socket) <-chan bool {
	t.Helper()
	reports := make(chan bool, 1000)
	s.OnConnection = func(connected bool) { reports <- connected }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	return reports
}

// waitConnected waits for the socket to report that it is connected.
func waitConnected(t *testing.T, reports <-chan bool) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case connected := <-reports:
			if connected {
				return
			}
		case <-timeout:
			t.Fatal("the socket did not connect")
		}
	}
}

// Slack takes the call that opens the connection and never answers it, nor
// anything else on the same HTTP connection. The socket gives the call up
// and connects with the next one. HTTP/2 matters here: a call that runs out
// of time leaves its HTTP/2 connection open, for the next call to use.
func TestAnOpenThatHangsIsTriedAgain(t *testing.T) {
	ws := silentWebsocket(t, "")
	stop := make(chan struct{})
	var mu sync.Mutex
	hung := "" // the address of the HTTP connection that hangs
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.URL.Path != "/apps.connections.open" {
			t.Errorf("got %s %s, want apps.connections.open over HTTP/2", r.Proto, r.URL.Path)
		}
		mu.Lock()
		if hung == "" {
			hung = r.RemoteAddr
		}
		hangs := r.RemoteAddr == hung
		mu.Unlock()
		if hangs {
			<-stop
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ok":true,"url":%q}`, ws)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(stop) })

	s := NewSocket("xapp-test-token", srv.URL+"/", &fakeHandler{log: &[]string{}}, quietLog())
	if s.http.Timeout != callTimeout {
		t.Fatalf("opening a connection may take %v, want %v", s.http.Timeout, callTimeout)
	}
	s.http.Timeout = 200 * time.Millisecond
	s.http.Transport.(*http.Transport).TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	waitConnected(t, runSocket(t, s))
}

// A websocket that goes silent, from the start or later, is closed and
// opened again.
func TestASilentConnectionIsReplaced(t *testing.T) {
	const ping = "\x89\x00" // an empty ping frame
	for name, first := range map[string]string{"from the start": "", "after a ping": ping} {
		t.Run(name, func(t *testing.T) {
			f := newFakeSlack(t)
			f.answerJSON("apps.connections.open", fmt.Sprintf(`{"ok":true,"url":%q}`, silentWebsocket(t, first)))
			s := NewSocket("xapp-test-token", f.srv.URL+"/api/", &fakeHandler{log: &[]string{}}, quietLog())
			socketmode.OptionPingInterval(50 * time.Millisecond)(s.client)
			reports := runSocket(t, s)
			waitConnected(t, reports)
			if <-reports {
				t.Error("the socket did not report that it lost the connection")
			}
			waitConnected(t, reports)
		})
	}
}

func quietLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

// The socket reports connecting and losing the connection to OnConnection,
// and that it is not connected once Run returns.
func TestOnConnection(t *testing.T) {
	ctx := context.Background()
	s, _, _, _ := testSocket(t, &fakeHandler{})
	var got []bool
	s.OnConnection = func(connected bool) { got = append(got, connected) }
	for _, evt := range []socketmode.Event{
		{Type: socketmode.EventTypeConnecting, Data: &slack.ConnectingEvent{Attempt: 1}},
		{Type: socketmode.EventTypeConnected, Data: &socketmode.ConnectedEvent{}},
		{Type: socketmode.EventTypeIncomingError, Data: &slack.IncomingEventError{ErrorObj: errors.New("read failed")}},
		{Type: socketmode.EventTypeConnecting, Data: &slack.ConnectingEvent{Attempt: 1, ConnectionCount: 1}},
		{Type: socketmode.EventTypeConnectionError, Data: &slack.ConnectionErrorEvent{Attempt: 1, ErrorObj: errors.New("dial failed")}},
		{Type: socketmode.EventTypeConnected, Data: &socketmode.ConnectedEvent{ConnectionCount: 1}},
	} {
		if err := s.event(ctx, ctx, evt); err != nil {
			t.Fatal(err)
		}
	}
	if want := []bool{false, true, false, false, false, true}; !slices.Equal(got, want) {
		t.Errorf("reported %v, want %v", got, want)
	}

	// Run reports the socket not connected when it stops.
	f := newFakeSlack(t)
	f.answerJSON("apps.connections.open", `{"ok":false,"error":"invalid_auth"}`)
	run := NewSocket("xapp-test-token", f.srv.URL+"/api/", &fakeHandler{log: &[]string{}}, quietLog())
	var mu sync.Mutex
	var last []bool
	run.OnConnection = func(connected bool) {
		mu.Lock()
		defer mu.Unlock()
		last = append(last, connected)
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = run.Run(rctx)
	mu.Lock()
	defer mu.Unlock()
	if len(last) == 0 || last[len(last)-1] {
		t.Errorf("reported %v, want false last", last)
	}
}
