// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

const testSecret = "test-webhook-secret"

var testBody = []byte(`{"action":"opened","number":7,"installation":{"id":3},` +
	`"repository":{"id":5,"name":"r","full_name":"o/r","owner":{"id":4,"login":"o","type":"Organization"}},` +
	`"pull_request":{"number":7,"user":{"id":9,"login":"a","type":"User"}}}`)

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func signSHA1(secret string, body []byte) string {
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write(body)
	return "sha1=" + hex.EncodeToString(mac.Sum(nil))
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newRequest(body []byte, sig string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/github/webhook", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-GitHub-Event", "pull_request")
	r.Header.Set("X-GitHub-Delivery", "guid-1")
	if sig != "" {
		r.Header.Set("X-Hub-Signature-256", sig)
	}
	return r
}

// recorder is a handler function that records the deliveries it is given.
type recorder struct {
	mu    sync.Mutex
	got   []Delivery
	reply error
}

func (rec *recorder) handle(_ context.Context, d Delivery) error {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.got = append(rec.got, d)
	return rec.reply
}

func TestWebhookRequests(t *testing.T) {
	big := bytes.Repeat([]byte(" "), MaxWebhookBody+1)
	tests := []struct {
		name    string
		req     func() *http.Request
		want    int
		handled bool
	}{
		{"good signature", func() *http.Request { return newRequest(testBody, sign(testSecret, testBody)) }, 200, true},
		{"content type with charset", func() *http.Request {
			r := newRequest(testBody, sign(testSecret, testBody))
			r.Header.Set("Content-Type", "application/json; charset=utf-8")
			return r
		}, 200, true},
		{"wrong secret", func() *http.Request { return newRequest(testBody, sign("other", testBody)) }, 401, false},
		{"missing signature", func() *http.Request { return newRequest(testBody, "") }, 401, false},
		{"signature of another body", func() *http.Request { return newRequest(testBody, sign(testSecret, []byte(`{}`))) }, 401, false},
		{"sha1 header alone", func() *http.Request {
			r := newRequest(testBody, "")
			r.Header.Set("X-Hub-Signature", signSHA1(testSecret, testBody))
			return r
		}, 401, false},
		{"sha256 value under sha1 prefix", func() *http.Request {
			return newRequest(testBody, "sha1="+strings.TrimPrefix(sign(testSecret, testBody), "sha256="))
		}, 401, false},
		{"signature not hex", func() *http.Request { return newRequest(testBody, "sha256="+strings.Repeat("z", 64)) }, 401, false},
		{"wrong method", func() *http.Request {
			r := newRequest(testBody, sign(testSecret, testBody))
			r.Method = http.MethodGet
			return r
		}, 405, false},
		{"form content type", func() *http.Request {
			r := newRequest(testBody, sign(testSecret, testBody))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return r
		}, 415, false},
		{"no content type", func() *http.Request {
			r := newRequest(testBody, sign(testSecret, testBody))
			r.Header.Del("Content-Type")
			return r
		}, 415, false},
		{"oversized body", func() *http.Request { return newRequest(big, sign(testSecret, big)) }, 413, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &recorder{}
			wh := NewWebhooks(testSecret, rec.handle, quietLog())
			w := httptest.NewRecorder()
			wh.ServeHTTP(w, tt.req())
			if w.Code != tt.want {
				t.Errorf("status = %d, want %d", w.Code, tt.want)
			}
			if handled := len(rec.got) > 0; handled != tt.handled {
				t.Errorf("handler called = %v, want %v", handled, tt.handled)
			}
			if tt.want == 401 && strings.TrimSpace(w.Body.String()) != "Unauthorized" {
				t.Errorf("401 body = %q, want no detail", w.Body.String())
			}
		})
	}
}

// unread is a body that must not be read.
type unread struct{ t *testing.T }

func (u unread) Read([]byte) (int, error) {
	u.t.Error("the body was read")
	return 0, io.EOF
}

// A request that its headers alone condemn is refused without reading its
// body.
func TestWebhookRefusedUnread(t *testing.T) {
	good := strings.Repeat("0a", 32)
	tests := []struct {
		name   string
		sig    string
		length int64
		want   int
	}{
		{"no signature", "", 100, 401},
		{"no prefix", good, 100, 401},
		{"sha1 prefix", "sha1=" + good, 100, 401},
		{"nothing after the prefix", "sha256=", 100, 401},
		{"a digit short", "sha256=" + good[1:], 100, 401},
		{"a byte short", "sha256=" + good[2:], 100, 401},
		{"a byte long", "sha256=" + good + "0a", 100, 401},
		{"not hex", "sha256=" + good[1:] + "g", 100, 401},
		{"declared too large", "sha256=" + good, MaxWebhookBody + 1, 413},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &recorder{}
			wh := NewWebhooks(testSecret, rec.handle, quietLog())
			r := newRequest(nil, tt.sig)
			r.Body, r.ContentLength = io.NopCloser(unread{t}), tt.length
			w := httptest.NewRecorder()
			wh.ServeHTTP(w, r)
			if w.Code != tt.want || len(rec.got) != 0 {
				t.Errorf("status = %d, handler called %d times, want %d and none", w.Code, len(rec.got), tt.want)
			}
			if got := strings.TrimSpace(w.Body.String()); got != http.StatusText(tt.want) {
				t.Errorf("body = %q, want no detail", got)
			}
		})
	}
}

// The largest body is accepted, with and without a declared length, and holds
// none of the budget once its signature has been checked.
func TestWebhookLargestBody(t *testing.T) {
	body := append(bytes.Repeat([]byte(" "), MaxWebhookBody-len(testBody)), testBody...)
	sig := sign(testSecret, body)
	for _, length := range []int64{MaxWebhookBody, -1} {
		var wh *Webhooks
		calls := 0
		wh = NewWebhooks(testSecret, func(context.Context, Delivery) error {
			calls++
			if wh.unchecked.left != MaxUncheckedBodies {
				t.Errorf("%d bytes left while handling, want %d", wh.unchecked.left, MaxUncheckedBodies)
			}
			return nil
		}, quietLog())
		r := newRequest(body, sig)
		r.ContentLength = length
		w := httptest.NewRecorder()
		wh.ServeHTTP(w, r)
		if w.Code != http.StatusOK || calls != 1 {
			t.Errorf("declared length %d: status = %d, handler called %d times, want 200 and once", length, w.Code, calls)
		}
	}
}

// While bodies that are still arriving hold the whole budget, a webhook is
// refused with 503. However one of them ends, what it held is free again.
func TestWebhookBudget(t *testing.T) {
	part := append(bytes.Repeat([]byte(" "), 1000-len(testBody)), testBody...)
	tests := []struct {
		name  string
		sig   string
		first []byte // what arrives before the budget is full
		rest  []byte // what arrives after
		err   error  // how the body ends
		want  int
	}{
		{"good signature", sign(testSecret, part), part, nil, io.EOF, 200},
		{"wrong signature", sign("other", part), part, nil, io.EOF, 401},
		{"read error", sign(testSecret, part), part, nil, errors.New("connection reset"), 400},
		{"timeout", sign(testSecret, part), part, nil, os.ErrDeadlineExceeded, 408},
		{"no room to grow", sign(testSecret, part), part, part, io.EOF, 503},
		{"too large", sign(testSecret, part), bytes.Repeat([]byte(" "), MaxWebhookBody), []byte(" "), io.EOF, 413},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			wh := NewWebhooks(testSecret, (&recorder{}).handle, slog.New(slog.NewTextHandler(&buf, nil)))
			webhook := func() int {
				w := httptest.NewRecorder()
				wh.ServeHTTP(w, newRequest(testBody, sign(testSecret, testBody)))
				return w.Code
			}

			pr, pw := io.Pipe()
			r := newRequest(nil, tt.sig)
			r.Body, r.ContentLength = pr, -1
			code := make(chan int)
			go func() {
				w := httptest.NewRecorder()
				wh.ServeHTTP(w, r)
				_ = pr.Close()
				code <- w.Code
			}()
			_, _ = pw.Write(tt.first) // returns once it has been read

			// The rest of the budget is taken and never given back, so a
			// later webhook has only what this one held.
			wh.unchecked.mu.Lock()
			others := wh.unchecked.left
			wh.unchecked.left = 0
			wh.unchecked.mu.Unlock()
			if got := webhook(); got != http.StatusServiceUnavailable {
				t.Errorf("status with the budget full = %d, want 503", got)
			}
			if line := buf.String(); !strings.Contains(line, `msg="webhook refused" status=503`) || !strings.Contains(line, "github_delivery=guid-1") {
				t.Errorf("log: %s", line)
			}

			_, _ = pw.Write(tt.rest)
			_ = pw.CloseWithError(tt.err)
			if got := <-code; got != tt.want {
				t.Errorf("status of the body that ended = %d, want %d", got, tt.want)
			}
			if got := wh.unchecked.left + others; got != MaxUncheckedBodies {
				t.Errorf("%d bytes left in the end, want %d", got, MaxUncheckedBodies)
			}
			if got := webhook(); got != http.StatusOK {
				t.Errorf("status afterwards = %d, want 200", got)
			}
		})
	}
}

// send sends a webhook whose body declares length bytes and comes from body,
// and returns the answer's status.
func send(srv *httptest.Server, body io.Reader, length int64, sig string) (int, error) {
	r, err := http.NewRequest(http.MethodPost, "http://pullcue.test/github/webhook", body)
	if err != nil {
		return 0, err
	}
	r.ContentLength = length
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-GitHub-Event", "pull_request")
	r.Header.Set("X-Hub-Signature-256", sig)
	resp, err := srv.Client().Do(r)
	if err != nil {
		return 0, err
	}
	return resp.StatusCode, resp.Body.Close()
}

// Connections that declare the largest body and send little of it do not keep
// a genuine webhook out, and each is refused when its time is up.
func TestWebhookSlowBodies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &recorder{}
		wh := NewWebhooks(testSecret, rec.handle, quietLog())
		srv := httptest.NewTestServer(t, wh)

		const slow = 200
		start := time.Now()
		codes := make(chan int, slow)
		for range slow {
			pr, pw := io.Pipe()
			defer func() { _ = pw.Close() }()
			go func() { _, _ = pw.Write(make([]byte, 1000)) }()
			go func() {
				code, err := send(srv, pr, MaxWebhookBody, sign("other", nil))
				if err != nil {
					t.Error(err)
				}
				codes <- code
			}()
		}
		synctest.Wait() // every slow body is waiting for more
		if held := MaxUncheckedBodies - wh.unchecked.left; held != slow*1024 {
			t.Errorf("%d slow bodies hold %d bytes, want %d", slow, held, slow*1024)
		}

		code, err := send(srv, bytes.NewReader(testBody), int64(len(testBody)), sign(testSecret, testBody))
		if err != nil || code != http.StatusOK || len(rec.got) != 1 {
			t.Errorf("genuine webhook: status = %d, %v, handler called %d times, want 200 and once", code, err, len(rec.got))
		}

		for range slow {
			if code := <-codes; code != http.StatusRequestTimeout {
				t.Errorf("slow body: status = %d, want 408", code)
			}
		}
		if took := time.Since(start); took != BodyTimeout {
			t.Errorf("the slow bodies were refused after %v, want %v", took, BodyTimeout)
		}
		if wh.unchecked.left != MaxUncheckedBodies || len(rec.got) != 1 {
			t.Errorf("%d bytes left, handler called %d times, want %d and once", wh.unchecked.left, len(rec.got), MaxUncheckedBodies)
		}
	})
}

// The body's deadline does not reach past the body: a handler may run for
// longer without its request being cancelled, and the connection then takes
// another webhook.
func TestWebhookDeadlineEndsWithBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wh := NewWebhooks(testSecret, func(context.Context, Delivery) error {
			time.Sleep(2 * BodyTimeout)
			return nil
		}, quietLog())
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			wh.ServeHTTP(w, r)
			if err := r.Context().Err(); err != nil {
				t.Errorf("the request was cancelled: %v", err)
			}
		}))
		var dials atomic.Int32
		srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
			if s == http.StateNew {
				dials.Add(1)
			}
		}
		for range 2 {
			code, err := send(srv, bytes.NewReader(testBody), int64(len(testBody)), sign(testSecret, testBody))
			if err != nil || code != http.StatusOK {
				t.Errorf("status = %d, %v, want 200", code, err)
			}
			time.Sleep(2 * BodyTimeout)
		}
		if n := dials.Load(); n != 1 {
			t.Errorf("two webhooks took %d connections, want 1", n)
		}
	})
}

// Without a secret every request is refused, including one signed with the
// empty key.
func TestWebhookWithoutSecret(t *testing.T) {
	rec := &recorder{}
	wh := NewWebhooks("", rec.handle, quietLog())
	w := httptest.NewRecorder()
	wh.ServeHTTP(w, newRequest(testBody, sign("", testBody)))
	if w.Code != http.StatusUnauthorized || len(rec.got) != 0 {
		t.Errorf("status = %d, handler called %d times, want 401 and none", w.Code, len(rec.got))
	}
}

func TestWebhookPassesDelivery(t *testing.T) {
	rec := &recorder{}
	wh := NewWebhooks(testSecret, rec.handle, quietLog())
	wh.ServeHTTP(httptest.NewRecorder(), newRequest(testBody, sign(testSecret, testBody)))
	if len(rec.got) != 1 {
		t.Fatalf("handler called %d times", len(rec.got))
	}
	want := Delivery{Name: "pull_request", GUID: "guid-1", From: UserRef{ID: 4, Login: "o", Type: "Organization"}, Event: PullRequestEvent{
		Action:         "opened",
		InstallationID: 3,
		Repository:     RepoRef{ID: 5, Owner: "o", Name: "r", OwnerType: "Organization"},
		Number:         7,
		Author:         UserRef{ID: 9, Login: "a", Type: "User"},
	}}
	if d := rec.got[0]; !reflect.DeepEqual(d, want) {
		t.Errorf("delivery = %+v, want %+v", d, want)
	}
}

// A signed payload that does not decode is refused with 400, since a
// redelivery would not decode either. An event PullCue does not use is
// answered 200. The handler sees neither.
func TestWebhookUndecodedAndUnknown(t *testing.T) {
	tests := []struct {
		name  string
		event string
		body  []byte
		want  int
	}{
		{"not JSON", "pull_request", []byte(`{"action":`), 400},
		{"a field of the wrong type", "pull_request", []byte(`{"action":"opened","number":"seven"}`), 400},
		{"a ping that is not JSON", "ping", []byte(`nope`), 400},
		{"an event PullCue does not use", "fork", []byte(`{"forkee":{}}`), 200},
		{"no event name", "", []byte(`{}`), 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &recorder{}
			wh := NewWebhooks(testSecret, rec.handle, quietLog())
			r := newRequest(tt.body, sign(testSecret, tt.body))
			r.Header.Set("X-GitHub-Event", tt.event)
			w := httptest.NewRecorder()
			wh.ServeHTTP(w, r)
			if w.Code != tt.want || len(rec.got) != 0 {
				t.Errorf("status = %d, handler called %d times, want %d and none", w.Code, len(rec.got), tt.want)
			}
		})
	}
}

func TestWebhookHandlerResult(t *testing.T) {
	tests := []struct {
		name   string
		handle HandlerFunc
		want   int
	}{
		{"nil", func(context.Context, Delivery) error { return nil }, 200},
		{"error", func(context.Context, Delivery) error { return errors.New("slack is down") }, 500},
		{"panic", func(context.Context, Delivery) error { panic("boom") }, 500},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wh := NewWebhooks(testSecret, tt.handle, quietLog())
			w := httptest.NewRecorder()
			wh.ServeHTTP(w, newRequest(testBody, sign(testSecret, testBody)))
			if w.Code != tt.want {
				t.Errorf("status = %d, want %d", w.Code, tt.want)
			}
		})
	}
}

func TestWebhookHandlerDeadline(t *testing.T) {
	var deadline time.Time
	var ok bool
	wh := NewWebhooks(testSecret, func(ctx context.Context, _ Delivery) error {
		deadline, ok = ctx.Deadline()
		return nil
	}, quietLog())
	before := time.Now()
	wh.ServeHTTP(httptest.NewRecorder(), newRequest(testBody, sign(testSecret, testBody)))
	if !ok {
		t.Fatal("the handler's context has no deadline")
	}
	if d := deadline.Sub(before); d < HandlerTimeout-time.Second || d > HandlerTimeout+time.Second {
		t.Errorf("deadline is %v away, want about %v", d, HandlerTimeout)
	}
}

// A handler keeps running, with its context alive, after the client that sent
// the webhook has gone.
func TestWebhookClientDisconnect(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan error, 1)
	wh := NewWebhooks(testSecret, func(ctx context.Context, _ Delivery) error {
		close(entered)
		<-release
		finished <- ctx.Err()
		return nil
	}, quietLog())

	reqCtx := make(chan context.Context, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCtx <- r.Context()
		wh.ServeHTTP(w, r)
	}))
	defer srv.Close()

	clientCtx, cancelClient := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(clientCtx, http.MethodPost, srv.URL, bytes.NewReader(testBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Signature-256", sign(testSecret, testBody))
	req.Header.Set("X-GitHub-Event", "pull_request")
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

	<-entered
	cancelClient()
	<-clientDone
	<-(<-reqCtx).Done() // the server has seen the client go
	close(release)
	if err := <-finished; err != nil {
		t.Errorf("the handler's context ended with the request: %v", err)
	}
}

// A webhook the handler ignores is answered 200, so that it is not asked for
// again, and its log line says so.
func TestWebhookIgnored(t *testing.T) {
	var buf bytes.Buffer
	rec := &recorder{reply: ErrIgnored}
	wh := NewWebhooks(testSecret, rec.handle, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	w := httptest.NewRecorder()
	wh.ServeHTTP(w, newRequest(testBody, sign(testSecret, testBody)))
	if w.Code != http.StatusOK || len(rec.got) != 1 {
		t.Errorf("status %d, handler called %d times", w.Code, len(rec.got))
	}
	line := buf.String()
	if strings.Count(line, "\n") != 1 || !strings.Contains(line, "level=DEBUG") || !strings.Contains(line, `msg="webhook ignored"`) ||
		!strings.Contains(line, "account=o") || !strings.Contains(line, "does not serve") {
		t.Errorf("log: %s", line)
	}
}

// The log line names the event and its typed fields, and never holds the
// body.
func TestWebhookLogLine(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	body := []byte(`{"action":"review_requested","number":7,"installation":{"id":3},` +
		`"repository":{"id":5,"name":"r","owner":{"login":"o","type":"Organization"}},` +
		`"pull_request":{"title":"BODYMARKER","user":{"id":9,"login":"a","type":"User"}},` +
		`"requested_team":{"id":11,"slug":"t","name":"BODYMARKER"}}`)
	wh := NewWebhooks(testSecret, func(context.Context, Delivery) error { return nil }, log)
	wh.ServeHTTP(httptest.NewRecorder(), newRequest(body, sign(testSecret, body)))
	line := buf.String()
	for _, want := range []string{
		"event=pull_request", "action=review_requested", "installation=3", "repository=o/r", "repository_id=5",
		"pr=7", "author=a", "author_id=9", "author_type=User", "team=t", "team_id=11",
		"github_delivery=guid-1", "status=200", "duration=", "level=DEBUG",
	} {
		if !strings.Contains(line, " "+want) {
			t.Errorf("log line lacks %q: %s", want, line)
		}
	}
	if strings.Contains(line, "BODYMARKER") || strings.Contains(line, testSecret) {
		t.Errorf("log line holds the body or the secret: %s", line)
	}
}

// A request that fails before its signature is verified is expected traffic,
// since anyone can send one: it is logged at Debug. A signed payload that does
// not decode is a Warn.
func TestWebhookRefusalLevels(t *testing.T) {
	bad := []byte(`{"action":`)
	tests := []struct {
		name  string
		req   func() *http.Request
		want  int
		level string
	}{
		{"wrong method", func() *http.Request {
			r := newRequest(nil, "")
			r.Method = http.MethodGet
			return r
		}, 405, "DEBUG"},
		{"wrong content type", func() *http.Request {
			r := newRequest(testBody, sign(testSecret, testBody))
			r.Header.Set("Content-Type", "text/plain")
			return r
		}, 415, "DEBUG"},
		{"no signature", func() *http.Request { return newRequest(testBody, "") }, 401, "DEBUG"},
		{"wrong signature", func() *http.Request { return newRequest(testBody, sign("other", testBody)) }, 401, "DEBUG"},
		{"body too large", func() *http.Request {
			r := newRequest(testBody, sign(testSecret, testBody))
			r.ContentLength = MaxWebhookBody + 1
			return r
		}, 413, "DEBUG"},
		{"payload does not decode", func() *http.Request { return newRequest(bad, sign(testSecret, bad)) }, 400, "WARN"},
		{"body too large, length undeclared", func() *http.Request {
			big := bytes.Repeat([]byte(" "), MaxWebhookBody+1)
			r := newRequest(big, sign(testSecret, big))
			r.ContentLength = -1
			return r
		}, 413, "DEBUG"},
		{"body could not be read", func() *http.Request {
			r := newRequest(nil, sign(testSecret, testBody))
			r.Body = io.NopCloser(io.MultiReader(strings.NewReader("{"), errReader{errors.New("connection reset")}))
			r.ContentLength = -1
			return r
		}, 400, "DEBUG"},
		{"body took too long", func() *http.Request {
			r := newRequest(nil, sign(testSecret, testBody))
			r.Body = io.NopCloser(errReader{os.ErrDeadlineExceeded})
			r.ContentLength = -1
			return r
		}, 408, "DEBUG"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
			w := httptest.NewRecorder()
			NewWebhooks(testSecret, (&recorder{}).handle, log).ServeHTTP(w, tt.req())
			if w.Code != tt.want {
				t.Errorf("status = %d, want %d", w.Code, tt.want)
			}
			if line := buf.String(); !strings.Contains(line, "level="+tt.level) || !strings.Contains(line, `msg="webhook refused"`) {
				t.Errorf("log: %s", line)
			}
		})
	}
}

// errReader fails every read with err.
type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }
