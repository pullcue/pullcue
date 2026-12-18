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
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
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
		{"signature not hex", func() *http.Request { return newRequest(testBody, "sha256=zz") }, 401, false},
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

// The log line names the event and its typed fields, and never holds the
// body.
// A webhook the handler ignores is answered 200, so that it is not asked for
// again, and its log line says so.
func TestWebhookIgnored(t *testing.T) {
	var buf bytes.Buffer
	rec := &recorder{reply: ErrIgnored}
	wh := NewWebhooks(testSecret, rec.handle, slog.New(slog.NewTextHandler(&buf, nil)))
	w := httptest.NewRecorder()
	wh.ServeHTTP(w, newRequest(testBody, sign(testSecret, testBody)))
	if w.Code != http.StatusOK || len(rec.got) != 1 {
		t.Errorf("status %d, handler called %d times", w.Code, len(rec.got))
	}
	line := buf.String()
	if strings.Count(line, "\n") != 1 || !strings.Contains(line, "level=INFO") || !strings.Contains(line, `msg="webhook ignored"`) ||
		!strings.Contains(line, "account=o") || !strings.Contains(line, "does not serve") {
		t.Errorf("log: %s", line)
	}
}

func TestWebhookLogLine(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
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
		"delivery=guid-1", "status=200", "duration=",
	} {
		if !strings.Contains(line, " "+want) {
			t.Errorf("log line lacks %q: %s", want, line)
		}
	}
	if strings.Contains(line, "BODYMARKER") || strings.Contains(line, testSecret) {
		t.Errorf("log line holds the body or the secret: %s", line)
	}
}
