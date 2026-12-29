// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/setup"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
)

const testSetupToken = "a-setup-token-for-the-tests"

// fullConfig is a configuration with every variable set.
func fullConfig(t *testing.T) config.Config {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{BaseURL: "https://pullcue.example.com", ListenAddr: "127.0.0.1:0", StatusListenAddr: "127.0.0.1:0", StoreURL: "mem:"}
	cfg.GitHub.AppID = 1
	cfg.GitHub.ClientID = "Iv1.test"
	cfg.GitHub.ClientSecret = config.NewSecret("client-secret-value")
	cfg.GitHub.PrivateKey = config.NewSecret(key)
	cfg.GitHub.WebhookSecret = config.NewSecret("webhook-secret-value")
	cfg.Slack.BotToken = config.NewSecret("xoxb-test")
	cfg.Slack.AppToken = config.NewSecret("xapp-test")
	return cfg
}

func TestRunRefusesToStart(t *testing.T) {
	tests := []struct {
		name    string
		environ []string
		want    []string
		notWant []string
	}{
		{"no token and no credentials", []string{"PULLCUE_BASE_URL=https://pullcue.example.com"},
			[]string{"PULLCUE_GITHUB_APP_ID", "PULLCUE_SLACK_APP_TOKEN"}, []string{"PULLCUE_BASE_URL"}},
		{"a token but no base URL", []string{"PULLCUE_SETUP_TOKEN=" + testSetupToken},
			[]string{"PULLCUE_BASE_URL"}, []string{"PULLCUE_GITHUB_APP_ID", testSetupToken}},
		{"a token too short", []string{"PULLCUE_BASE_URL=https://pullcue.example.com", "PULLCUE_SETUP_TOKEN=short-token"},
			[]string{"PULLCUE_SETUP_TOKEN", "20 characters"}, []string{"short-token"}},
		{"no token and an app ID that is not a number",
			[]string{"PULLCUE_BASE_URL=https://pullcue.example.com", "PULLCUE_GITHUB_APP_ID=abc"},
			[]string{"PULLCUE_GITHUB_APP_ID"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			err := Run(context.Background(), quietLog(), "dev", t.TempDir(), tt.environ)
			if err == nil {
				t.Fatal("PullCue started")
			}
			for _, s := range tt.want {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("the error does not say %q: %v", s, err)
				}
			}
			for _, s := range tt.notWant {
				if strings.Contains(err.Error(), s) {
					t.Errorf("the error says %q: %v", s, err)
				}
			}
		})
	}
}

// waitLog collects the log and reports when a line holding a word arrives.
type waitLog struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	word string
	seen chan struct{}
	once sync.Once
}

func newWaitLog(word string) *waitLog { return &waitLog{word: word, seen: make(chan struct{})} }

func (l *waitLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if bytes.Contains(p, []byte(l.word)) {
		l.once.Do(func() { close(l.seen) })
	}
	return l.buf.Write(p)
}

func (l *waitLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// runUntilListening runs f until the log says PullCue is listening, then
// stops it and returns the log.
func runUntilListening(t *testing.T, f func(ctx context.Context, log *slog.Logger) error) string {
	t.Helper()
	logs := newWaitLog(`msg="web server is listening"`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f(ctx, slog.New(slog.NewTextHandler(logs, nil))) }()
	select {
	case <-logs.seen:
	case err := <-done:
		t.Fatalf("stopped before listening: %v\n%s", err, logs)
	case <-time.After(30 * time.Second):
		t.Fatalf("not listening after 30 seconds:\n%s", logs)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("stopped with %v", err)
	}
	return logs.String()
}

// With the setup token and no credentials, PullCue runs in setup mode, and
// opens its data store there as it does in normal mode.
func TestRunInSetupMode(t *testing.T) {
	work := t.TempDir()
	t.Chdir(work)
	dir := t.TempDir()
	settings := "PULLCUE_BASE_URL=https://pullcue.example.com\nPULLCUE_LISTEN_ADDR=127.0.0.1:0\n"
	if err := os.WriteFile(filepath.Join(dir, config.SettingsFile), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, config.SecretsFile), []byte("PULLCUE_SETUP_TOKEN="+testSetupToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := runUntilListening(t, func(ctx context.Context, log *slog.Logger) error {
		return Run(ctx, log, "1.2.3-test", dir, []string{"PULLCUE_SLACK_BOT_TOKEN_FILE=missing.txt"})
	})
	for _, s := range []string{`msg="PullCue is starting, configuration loaded" version=1.2.3-test`, `msg="PullCue is in setup mode" setup_page=https://pullcue.example.com/setup github="not set up" slack=wrong reason="PULLCUE_SETUP_TOKEN is set" store_state=open`,
		"PULLCUE_SLACK_BOT_TOKEN_FILE", "These variables are not set: PULLCUE_SLACK_APP_TOKEN"} {
		if !strings.Contains(log, s) {
			t.Errorf("the log lacks %q:\n%s", s, log)
		}
	}
	if strings.Contains(log, testSetupToken) {
		t.Errorf("the log shows the setup token:\n%s", log)
	}
	if entries, err := os.ReadDir(work); err != nil || len(entries) != 1 || entries[0].Name() != store.DefaultFile {
		t.Errorf("setup mode left %v in the working directory (%v)", entries, err)
	}
}

// standIns serves GitHub's API and Slack's Web API for start, and a
// websocket for the Slack socket to connect to. GitHub answers githubStatus
// to every call as the app.
func standIns(t *testing.T, githubStatus int) (*githubapp.App, *slackapp.Client, *rsa.PrivateKey) {
	t.Helper()
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(githubStatus)
		if r.URL.Path == "/app/installations" {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		_, _ = io.WriteString(w, fullRegistration)
	}))
	t.Cleanup(gh.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return githubapp.NewApp(1, key, gh.URL, gh.URL+"/graphql", time.Now), slackStandIn(t, nil), key
}

// slackStandIn is the Slack half of standIns. more, if set, answers the
// calls it returns true for.
func slackStandIn(t *testing.T, more func(w http.ResponseWriter, r *http.Request) bool) *slackapp.Client {
	t.Helper()
	socket := socketStandIn(t)
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case more != nil && more(w, r):
		case r.URL.Path == "/api/apps.connections.open":
			_, _ = io.WriteString(w, `{"ok":true,"url":"`+socket+`"}`)
		case r.URL.Path == "/api/auth.test" && r.Header.Get("Authorization") == "Bearer xoxb-test":
			_, _ = io.WriteString(w, `{"ok":true,"team":"Example","user":"pull_cue","team_id":"T1","user_id":"U0BOT","bot_id":"B1"}`)
		case r.URL.Path == "/api/auth.test":
			_, _ = io.WriteString(w, `{"ok":true,"app_id":"A1"}`)
		case r.URL.Path == "/api/bots.info":
			_, _ = io.WriteString(w, `{"ok":true,"bot":{"id":"B1","app_id":"A1","name":"PullCue"}}`)
		default:
			_, _ = io.WriteString(w, `{"ok":true}`)
		}
	}))
	t.Cleanup(slack.Close)
	return slackapp.NewClient("xoxb-test", slack.URL+"/api/")
}

// With the setup token and every credential accepted, PullCue is still in
// setup mode: it opens no socket and no status page.
func TestStartWorkingWithToken(t *testing.T) {
	gh, slack, key := standIns(t, http.StatusOK)
	cfg := fullConfig(t)
	cfg.GitHub.PrivateKey = config.NewSecret(key)
	cfg.SetupToken = config.NewSecret(testSetupToken)
	log := runUntilListening(t, func(ctx context.Context, log *slog.Logger) error {
		return start(ctx, log, "dev", cfg, gh, slack)
	})
	if want := `msg="PullCue is in setup mode" setup_page=https://pullcue.example.com/setup github=working slack=working reason="PULLCUE_SETUP_TOKEN is set" store_state=open`; !strings.Contains(log, want) {
		t.Errorf("the log lacks %q:\n%s", want, log)
	}
	for _, s := range []string{"level=WARN", "status page", "Slack socket", testSetupToken} {
		if strings.Contains(log, s) {
			t.Errorf("the log has %q:\n%s", s, log)
		}
	}
}

// A setup token that is set to nothing, or whose file is empty, is not set,
// so PullCue does not start in setup mode.
func TestRunEmptySetupToken(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"PULLCUE_SETUP_TOKEN=", "PULLCUE_SETUP_TOKEN_FILE=", "PULLCUE_SETUP_TOKEN_FILE=token"} {
		err := Run(context.Background(), quietLog(), "dev", dir, []string{"PULLCUE_BASE_URL=https://pullcue.example.com", token})
		if err == nil || !strings.Contains(err.Error(), "these variables must be set: PULLCUE_GITHUB_APP_ID") {
			t.Errorf("%s: err = %v", token, err)
		}
	}
}

// With the setup token, a credential GitHub refuses is shown on the setup
// page with the reason.
func TestStartRefusedCredentialWithToken(t *testing.T) {
	gh, slack, key := standIns(t, http.StatusUnauthorized)
	cfg := fullConfig(t)
	cfg.GitHub.PrivateKey = config.NewSecret(key)
	cfg.SetupToken = config.NewSecret(testSetupToken)
	log := runUntilListening(t, func(ctx context.Context, log *slog.Logger) error {
		return start(ctx, log, "dev", cfg, gh, slack)
	})
	for _, s := range []string{`msg="PullCue is in setup mode"`, "github=wrong slack=working", "GitHub refused the App ID and private key"} {
		if !strings.Contains(log, s) {
			t.Errorf("the log lacks %q:\n%s", s, log)
		}
	}
	for _, s := range []string{"Slack App checked, bot token accepted", "GitHub App checked, it has every permission that PullCue needs", testSetupToken, "xoxb-test", "xapp-test"} {
		if strings.Contains(log, s) {
			t.Errorf("the log has %q:\n%s", s, log)
		}
	}
}

// Without the setup token, the same refusal stops PullCue.
func TestStartRefusedCredentialWithoutToken(t *testing.T) {
	gh, slack, key := standIns(t, http.StatusUnauthorized)
	cfg := fullConfig(t)
	cfg.GitHub.PrivateKey = config.NewSecret(key)
	err := start(context.Background(), quietLog(), "dev", cfg, gh, slack)
	if err == nil || !strings.Contains(err.Error(), "GitHub refused") {
		t.Errorf("err = %v", err)
	}
}

// An app ID that names no app is answered 404, and is a refusal like any
// other: setup mode with the setup token, an exit naming the app ID without.
func TestStartNoSuchApp(t *testing.T) {
	gh, slack, key := standIns(t, http.StatusNotFound)
	cfg := fullConfig(t)
	cfg.GitHub.PrivateKey = config.NewSecret(key)
	err := start(context.Background(), quietLog(), "dev", cfg, gh, slack)
	if err == nil || !strings.Contains(err.Error(), "GitHub knows no GitHub App with the ID in PULLCUE_GITHUB_APP_ID") {
		t.Errorf("without the setup token, err = %v", err)
	}

	cfg.SetupToken = config.NewSecret(testSetupToken)
	log := runUntilListening(t, func(ctx context.Context, log *slog.Logger) error {
		return start(ctx, log, "dev", cfg, gh, slack)
	})
	for _, s := range []string{`msg="PullCue is in setup mode"`, "github=wrong slack=working", "No GitHub App has this App ID"} {
		if !strings.Contains(log, s) {
			t.Errorf("the log lacks %q:\n%s", s, log)
		}
	}
}

// A GitHub that answers with a server error has refused nothing, so PullCue
// starts normally and warns. With the setup token it is in setup mode, as
// always, and the GitHub half says why it is not known to work.
func TestStartGitHubFailing(t *testing.T) {
	gh, slack, key := standIns(t, http.StatusServiceUnavailable)
	cfg := fullConfig(t)
	cfg.GitHub.PrivateKey = config.NewSecret(key)
	log := runUntilListening(t, func(ctx context.Context, log *slog.Logger) error {
		return start(ctx, log, "dev", cfg, gh, slack)
	})
	for _, s := range []string{"could not read the GitHub App's registration", "503", "Slack App checked, bot token accepted"} {
		if !strings.Contains(log, s) {
			t.Errorf("without the token, the log lacks %q:\n%s", s, log)
		}
	}
	if strings.Contains(log, "in setup mode") {
		t.Errorf("without the token, PullCue started in setup mode:\n%s", log)
	}

	cfg.SetupToken = config.NewSecret(testSetupToken)
	log = runUntilListening(t, func(ctx context.Context, log *slog.Logger) error {
		return start(ctx, log, "dev", cfg, gh, slack)
	})
	for _, s := range []string{`msg="PullCue is in setup mode"`, "github=wrong slack=working", "PullCue could not check the GitHub App with GitHub", "503"} {
		if !strings.Contains(log, s) {
			t.Errorf("with the token, the log lacks %q:\n%s", s, log)
		}
	}
}

func setupWizard(t *testing.T) *setup.Wizard {
	t.Helper()
	return setup.New(context.Background(), setup.Deps{
		BaseURL: "https://pullcue.example.com",
		Token:   testSetupToken,
		GitHub:  setup.Half{Names: githubVars, Missing: githubVars},
		Slack:   setup.Half{Names: slackVars, Missing: slackVars},
		Now:     time.Now,
		Log:     quietLog(),
	})
}

func TestSetupRoutes(t *testing.T) {
	mux := SetupMux(setupWizard(t))
	signIn := func(origin string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/setup/signin", strings.NewReader(url.Values{"token": {testSetupToken}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		return r
	}
	tests := []struct {
		name string
		req  *http.Request
		want int
	}{
		{"health check", httptest.NewRequest(http.MethodGet, "/healthz", nil), 200},
		{"status page", httptest.NewRequest(http.MethodGet, "/status", nil), 404},
		{"webhook", webhookRequest("ping", []byte(`{}`)), 503},
		{"webhook by GET", httptest.NewRequest(http.MethodGet, "/github/webhook", nil), 405},
		{"callback", httptest.NewRequest(http.MethodGet, "/github/connect?state=x&code=y", nil), 503},
		{"confirmation", confirmRequest("confirm=x"), 503},
		{"installed", httptest.NewRequest(http.MethodGet, "/github/installed?installation_id=1", nil), 303},
		{"setup page", httptest.NewRequest(http.MethodGet, "/setup", nil), 200},
		{"setup page by POST", httptest.NewRequest(http.MethodPost, "/setup", nil), 405},
		{"setup page with a slash", httptest.NewRequest(http.MethodGet, "/setup/", nil), 303},
		{"an asset", httptest.NewRequest(http.MethodGet, "/setup/assets/favicon.svg", nil), 200},
		{"an unknown asset", httptest.NewRequest(http.MethodGet, "/setup/assets/setup.go", nil), 404},
		{"below the assets", httptest.NewRequest(http.MethodGet, "/setup/assets/favicons/favicon.svg", nil), 404},
		{"sign-in", signIn("https://pullcue.example.com"), 303},
		{"sign-in from elsewhere", signIn("https://elsewhere.example.com"), 403},
		{"sign-in by GET", httptest.NewRequest(http.MethodGet, "/setup/signin", nil), 405},
		{"the GitHub App's first screen, not signed in", httptest.NewRequest(http.MethodGet, "/setup/github", nil), 200},
		{"below the GitHub App's first screen", httptest.NewRequest(http.MethodGet, "/setup/github/other", nil), 404},
		{"the Slack App's first screen, not signed in", httptest.NewRequest(http.MethodGet, "/setup/slack", nil), 200},
		{"the Slack App's first screen by POST", httptest.NewRequest(http.MethodPost, "/setup/slack", nil), 405},
		{"back from GitHub with an unknown state", httptest.NewRequest(http.MethodGet, "/setup/github/created?code=c&state=s", nil), 400},
		{"back from GitHub by POST", httptest.NewRequest(http.MethodPost, "/setup/github/created", nil), 405},
		{"the block, not signed in", httptest.NewRequest(http.MethodGet, "/setup/github/secrets", nil), 200},
		{"the block by POST", httptest.NewRequest(http.MethodPost, "/setup/github/secrets", nil), 405},
		{"saved from elsewhere", httptest.NewRequest(http.MethodPost, "/setup/github/saved", nil), 403},
		{"saved by GET", httptest.NewRequest(http.MethodGet, "/setup/github/saved", nil), 405},
		{"installing, not signed in", httptest.NewRequest(http.MethodGet, "/setup/github/install", nil), 200},
		{"installing by POST", httptest.NewRequest(http.MethodPost, "/setup/github/install", nil), 405},
		{"installed, not signed in", httptest.NewRequest(http.MethodGet, "/setup/github/installed", nil), 200},
		{"installed by POST", httptest.NewRequest(http.MethodPost, "/setup/github/installed", nil), 405},
		{"by hand, not signed in", httptest.NewRequest(http.MethodGet, "/setup/github/manual?kind=organization&name=acme", nil), 200},
		{"help, not signed in", httptest.NewRequest(http.MethodGet, "/setup/github/help", nil), 200},
		{"help by POST", httptest.NewRequest(http.MethodPost, "/setup/github/help", nil), 405},
		{"creating the Slack App from elsewhere", httptest.NewRequest(http.MethodPost, "/setup/slack/create", nil), 403},
		{"creating the Slack App by GET", httptest.NewRequest(http.MethodGet, "/setup/slack/create", nil), 405},
		{"installing the Slack App, not signed in", httptest.NewRequest(http.MethodGet, "/setup/slack/install", nil), 200},
		{"installing the Slack App by POST", httptest.NewRequest(http.MethodPost, "/setup/slack/install", nil), 405},
		{"back from Slack, not signed in", httptest.NewRequest(http.MethodGet, "/setup/slack/installed?code=c&state=s", nil), 200},
		{"back from Slack by POST", httptest.NewRequest(http.MethodPost, "/setup/slack/installed", nil), 405},
		{"the Slack block, not signed in", httptest.NewRequest(http.MethodGet, "/setup/slack/secrets", nil), 200},
		{"the Slack block by POST", httptest.NewRequest(http.MethodPost, "/setup/slack/secrets", nil), 405},
		{"the Slack block saved from elsewhere", httptest.NewRequest(http.MethodPost, "/setup/slack/saved", nil), 403},
		{"the Slack block saved by GET", httptest.NewRequest(http.MethodGet, "/setup/slack/saved", nil), 405},
		{"the Slack App by hand, not signed in", httptest.NewRequest(http.MethodGet, "/setup/slack/manual", nil), 200},
		{"the Slack App by hand by POST", httptest.NewRequest(http.MethodPost, "/setup/slack/manual", nil), 405},
		{"the block of the way by hand saved from elsewhere", httptest.NewRequest(http.MethodPost, "/setup/slack/manual/saved", nil), 403},
		{"the block of the way by hand saved by GET", httptest.NewRequest(http.MethodGet, "/setup/slack/manual/saved", nil), 405},
		{"Slack check from elsewhere", httptest.NewRequest(http.MethodPost, "/setup/slack/check", nil), 403},
		{"Slack check by GET", httptest.NewRequest(http.MethodGet, "/setup/slack/check", nil), 405},
		{"below the setup page", httptest.NewRequest(http.MethodGet, "/setup/other", nil), 404},
		{"root", httptest.NewRequest(http.MethodGet, "/", nil), 404},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, tt.req)
			if w.Code != tt.want {
				t.Errorf("status = %d, want %d", w.Code, tt.want)
			}
		})
	}
}

// Every route says who reaches it, and the setup paths answer only in setup
// mode.
func TestRouteTable(t *testing.T) {
	for _, rt := range routes {
		if rt.who == "" || (rt.normal == nil && rt.setup == nil) {
			t.Errorf("%s: who %q, served in no mode", rt.pattern, rt.who)
		}
		_, path, _ := strings.Cut(rt.pattern, " ")
		if strings.HasPrefix(path, setup.Path) && rt.normal != nil {
			t.Errorf("%s is served in normal mode", rt.pattern)
		}
	}
	a := testApp(t)
	for _, path := range []string{"/setup", "/setup/", "/setup/assets/favicon.svg", "/setup/assets/icon.svg", "/setup/assets/setup.js",
		"/setup/github", "/setup/github/created?code=c&state=s", "/setup/github/secrets", "/setup/github/install", "/setup/github/installed", "/setup/github/manual", "/setup/github/help",
		"/setup/slack", "/setup/slack/install", "/setup/slack/installed?code=c&state=s", "/setup/slack/secrets", "/setup/slack/manual"} {
		w := httptest.NewRecorder()
		a.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("normal mode: %s answers %d", path, w.Code)
		}
	}
	for _, path := range []string{"/setup/github/saved", "/setup/github/manual/saved", "/setup/slack/create", "/setup/slack/saved", "/setup/slack/manual/saved", "/setup/slack/check"} {
		w := httptest.NewRecorder()
		a.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("normal mode: POST %s answers %d", path, w.Code)
		}
	}
}

// In normal mode, the address GitHub sends the owner to after installing
// says PullCue is installed, whatever parameters it carries. Normal mode
// serves no path under /setup, so the page uses none and its policy allows
// no image.
func TestInstalledNormalMode(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"1": installJSON(1, accountJSON(370073078, "pullcue"))})
	a := testAppOn(t, gh)
	for _, target := range []string{"/github/installed", "/github/installed?installation_id=1&setup_action=install", "/github/installed?installation_id=forged"} {
		w := httptest.NewRecorder()
		a.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "PullCue is installed") ||
			strings.Contains(w.Body.String(), "forged") || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d\n%s", target, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), "/setup") {
			t.Errorf("%s refers to a path under /setup:\n%s", target, w.Body)
		}
		if csp := w.Header().Get("Content-Security-Policy"); csp != "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'" {
			t.Errorf("%s: Content-Security-Policy %q", target, csp)
		}
	}
	if got := f.deletedIDs(); len(got) != 0 {
		t.Errorf("uninstalled %v, the owner's own", got)
	}
}

// socketStandIn returns the address of a websocket that accepts a
// connection and then sends nothing, which is enough for the Slack socket to
// report that it connected. It reads until the client goes.
func socketStandIn(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// RFC 6455's handshake: the accept key is a hash of the client's key
		// and a fixed GUID.
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n")
		if buf.Flush() != nil {
			return
		}
		_, _ = io.Copy(io.Discard, conn)
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/"
}
