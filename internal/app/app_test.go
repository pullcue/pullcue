// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/metrics"
	"github.com/pullcue/pullcue/internal/slackapp"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestRunWithoutCredentials(t *testing.T) {
	err := Run(context.Background(), quietLog(), "dev", t.TempDir(), []string{"PULLCUE_SLACK_BOT_TOKEN=xoxb-SECRETMARKERVALUE"})
	if err == nil {
		t.Fatal("no error")
	}
	msg := err.Error()
	for _, name := range []string{"PULLCUE_BASE_URL", "PULLCUE_GITHUB_APP_ID", "PULLCUE_SLACK_APP_TOKEN"} {
		if !strings.Contains(msg, name) {
			t.Errorf("error does not name %s: %v", name, err)
		}
	}
	if strings.Contains(msg, "PULLCUE_SLACK_BOT_TOKEN") || strings.Contains(msg, "SECRETMARKERVALUE") {
		t.Errorf("error names a variable that is set, or a value: %v", err)
	}
}

const testSecret = "test-webhook-secret"

func testApp(t *testing.T) *App {
	t.Helper()
	return testAppOn(t, ownedApp(t, orgOwner, nil))
}

// testAppOn is testApp with the given stand-in for GitHub.
func testAppOn(t *testing.T, gh *githubapp.App) *App {
	t.Helper()
	cfg := config.Config{StoreURL: "mem:"}
	cfg.GitHub.AppID = 1
	cfg.GitHub.WebhookSecret = config.NewSecret(testSecret)
	cfg.GitHub.ClientSecret = config.NewSecret("test-client-secret")
	a, err := buildOver(t, cfg, quietLog(), "dev", gh, NewSlackClient(cfg))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

func webhookRequest(event string, body []byte) *http.Request {
	mac := hmac.New(sha256.New, []byte(testSecret))
	mac.Write(body)
	r := httptest.NewRequest(http.MethodPost, "/github/webhook", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-GitHub-Event", event)
	r.Header.Set("X-GitHub-Delivery", "guid-1")
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return r
}

func confirmRequest(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/github/connect", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func TestRoutes(t *testing.T) {
	a := testApp(t)
	unsigned := webhookRequest("ping", []byte(`{}`))
	unsigned.Header.Del("X-Hub-Signature-256")
	memberRemoved, err := os.ReadFile("../githubapp/testdata/webhooks/organization.member_removed.unverified.json")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		req  *http.Request
		want int
	}{
		{"health check", httptest.NewRequest(http.MethodGet, "/healthz", nil), 200},
		{"signed ping", webhookRequest("ping", []byte(`{"zen":"x","hook_id":1}`)), 200},
		{"a member who has no link leaves", webhookRequest("organization", memberRemoved), 200},
		{"an event PullCue does not handle", webhookRequest("fork", []byte(`{"action":"x"}`)), 200},
		{"a signed webhook that does not decode", webhookRequest("pull_request", []byte(`{"number":"x"}`)), 400},
		{"unsigned webhook", unsigned, 401},
		{"webhook by GET", httptest.NewRequest(http.MethodGet, "/github/webhook", nil), 405},
		{"root", httptest.NewRequest(http.MethodGet, "/", nil), 404},
		{"status page", httptest.NewRequest(http.MethodGet, "/status", nil), 404},
		{"status page by POST", httptest.NewRequest(http.MethodPost, "/status", nil), 404},
		{"callback with no state", httptest.NewRequest(http.MethodGet, "/github/connect", nil), 400},
		{"callback with a garbage state", httptest.NewRequest(http.MethodGet, "/github/connect?state=x.y&code=z", nil), 400},
		{"confirmation with a garbage value", confirmRequest("confirm=garbage"), 400},
		{"callback by PUT", httptest.NewRequest(http.MethodPut, "/github/connect", nil), 405},
		{"under the webhook path", httptest.NewRequest(http.MethodPost, "/github/webhook/x", nil), 404},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			a.Handler.ServeHTTP(w, tt.req)
			if w.Code != tt.want {
				t.Errorf("status = %d, want %d", w.Code, tt.want)
			}
		})
	}
}

// closeListener reports when it is closed, which is the first thing
// http.Server.Shutdown does.
type closeListener struct {
	net.Listener
	once   sync.Once
	closed chan struct{}
}

func (l *closeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return l.Listener.Close()
}

func listen(t *testing.T) *closeListener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return &closeListener{Listener: ln, closed: make(chan struct{})}
}

// Shutdown waits for a request in flight, which then gets its answer.
func TestShutdownWaitsForHandler(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var served atomic.Bool
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		if served.Load() {
			t.Error("serve returned before the handler finished")
		}
		w.WriteHeader(http.StatusOK)
	})
	ln := listen(t)
	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() {
		err := serve(ctx, quietLog(), newServer(h, nil, quietLog()), ln, time.Minute, func() {})
		served.Store(true)
		serveDone <- err
	}()

	status := make(chan int, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/")
		if err != nil {
			t.Error(err)
			status <- 0
			return
		}
		_ = resp.Body.Close()
		status <- resp.StatusCode
	}()

	<-entered
	cancel()
	<-ln.closed
	select {
	case err := <-serveDone:
		t.Fatalf("serve returned while a handler was running: %v", err)
	default:
	}
	close(release)
	if code := <-status; code != http.StatusOK {
		t.Errorf("the request in flight got %d", code)
	}
	if err := <-serveDone; err != nil {
		t.Errorf("serve: %v", err)
	}
}

// A request whose headers are too large is refused before any handler sees it.
func TestServerLimitsHeaders(t *testing.T) {
	var served atomic.Int32
	h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served.Add(1) })
	ln := listen(t)
	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() { serveDone <- serve(ctx, quietLog(), newServer(h, nil, quietLog()), ln, time.Minute, func() {}) }()

	for _, tt := range []struct {
		size, want int
		served     int32
	}{
		{80 << 10, http.StatusRequestHeaderFieldsTooLarge, 0},
		{32 << 10, http.StatusOK, 1},
	} {
		r, err := http.NewRequest(http.MethodGet, "http://"+ln.Addr().String()+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("X-Filler", strings.Repeat("x", tt.size))
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tt.want || served.Load() != tt.served {
			t.Errorf("a header of %d bytes: status = %d, handler called %d times, want %d and %d",
				tt.size, resp.StatusCode, served.Load(), tt.want, tt.served)
		}
	}
	cancel()
	if err := <-serveDone; err != nil {
		t.Errorf("serve: %v", err)
	}
}

func TestServeHTTPS(t *testing.T) {
	cert, pool := selfSigned(t)
	ln := listen(t)
	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- serve(ctx, quietLog(), newServer(testApp(t).Handler, cert, quietLog()), ln, time.Minute, func() {})
	}()

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	resp, err := client.Get("https://" + ln.Addr().String() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.TLS == nil {
		t.Errorf("status = %d, TLS = %v", resp.StatusCode, resp.TLS != nil)
	}
	cancel()
	if err := <-serveDone; err != nil {
		t.Errorf("serve: %v", err)
	}
}

// selfSigned returns a certificate for 127.0.0.1, generated for the test, and
// a pool that trusts it.
func selfSigned(t *testing.T) (*tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

func TestBuildWiresTheCommand(t *testing.T) {
	a := testApp(t)
	user := chat.User{Tenant: "T1", ID: "U1"}
	var msg chat.Message
	answer := func(m chat.Message) { msg = m }
	a.UI.Command(context.Background(), slackapp.Command{User: user, Name: "/pullcue", Text: "connect"}, answer)
	if got := msg.PlainText(); !strings.Contains(got, "Connect GitHub") {
		t.Errorf("connect replied %q", got)
	}
	a.UI.Command(context.Background(), slackapp.Command{User: user, Name: "/pullcue", Text: "disconnect"}, answer)
	if got := msg.PlainText(); !strings.Contains(got, "not linked") {
		t.Errorf("disconnect replied %q", got)
	}
}

// buildOver opens the store the configuration names and builds an App over it,
// which closes it.
func buildOver(t *testing.T, cfg config.Config, log *slog.Logger, version string, gh *githubapp.App, slack *slackapp.Client) (*App, error) {
	t.Helper()
	st, err := openStore(t.Context(), cfg, storeOptions(cfg, log))
	if err != nil {
		return nil, err
	}
	return build(cfg, log, version, st, gh, slack, metrics.New(version))
}
