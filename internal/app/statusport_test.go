// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/status"
)

// logged returns what pattern's one group matches in the log.
func logged(t *testing.T, log, pattern string) string {
	t.Helper()
	m := regexp.MustCompile(pattern).FindStringSubmatch(log)
	if m == nil {
		t.Fatalf("the log has nothing like %s:\n%s", pattern, log)
	}
	return m[1]
}

// A running PullCue draws the status page on the local port, which has
// nothing else and is plain HTTP whatever the main port serves. The main port
// has no such path, unless something in front of PullCue protects the page:
// then it draws the same page, and asks for no sign-in. Both ports close when
// PullCue stops.
func TestStartStatusPort(t *testing.T) {
	gh, slack, key := standIns(t, http.StatusOK)
	cert, pool := selfSigned(t)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	for _, mode := range []struct {
		name, scheme string
		behindProxy  bool
		// mainPort is what the log says of the main port, and mainLine what
		// the page does. get and post are what /status answers there.
		mainPort, mainLine string
		get, post          int
	}{
		{"main port over http", "http", false, "not served", "<p>It cannot be opened at <code>", 404, 404},
		{"main port over https", "https", false, "not served", "<p>It cannot be opened at <code>", 404, 404},
		{"behind a proxy", "http", true, "behind a proxy", "PullCue asks for no sign-in there, because <code>PULLCUE_STATUS_BEHIND_PROXY</code> is set.", 200, 405},
	} {
		t.Run(mode.name, func(t *testing.T) {
			cfg := fullConfig(t)
			cfg.GitHub.PrivateKey = config.NewSecret(key)
			cfg.StatusBehindProxy = mode.behindProxy
			scheme := mode.scheme
			if scheme == "https" {
				cfg.TLS = config.NewSecret(cert)
			}
			logs := newWaitLog(`msg="status page is being served"`)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- start(ctx, slog.New(slog.NewTextHandler(logs, nil)), "dev", cfg, gh, slack) }()
			select {
			case <-logs.seen:
			case err := <-done:
				t.Fatalf("stopped before opening the local port: %v\n%s", err, logs)
			case <-time.After(30 * time.Second):
				t.Fatalf("no local port after 30 seconds:\n%s", logs)
			}
			mainPort := logged(t, logs.String(), `msg="web server is listening" addr=(\S+)`)
			local := logged(t, logs.String(), `msg="status page is being served" addr=(\S+) main_port="`+mode.mainPort+`"`)

			for _, tt := range []struct {
				method, url string
				want        int
			}{
				{http.MethodGet, "http://" + local + "/status", 200},
				{http.MethodPost, "http://" + local + "/status", 405},
				{http.MethodGet, "http://" + local + "/", 404},
				{http.MethodGet, "http://" + local + "/healthz", 404},
				{http.MethodPost, "http://" + local + "/github/webhook", 404},
				{http.MethodGet, scheme + "://" + mainPort + "/healthz", 200},
				{http.MethodGet, scheme + "://" + mainPort + "/status", mode.get},
				{http.MethodPost, scheme + "://" + mainPort + "/status", mode.post},
				{http.MethodGet, scheme + "://" + mainPort + "/status/signin", 404},
			} {
				req, err := http.NewRequest(tt.method, tt.url, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := client.Do(req)
				if err != nil {
					t.Errorf("%s %s: %v", tt.method, tt.url, err)
					continue
				}
				body, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != tt.want {
					t.Errorf("%s %s: status %d, want %d", tt.method, tt.url, resp.StatusCode, tt.want)
				}
				if drawn := strings.Contains(string(body), "Connection to Slack"); drawn != (tt.want == 200 && strings.HasSuffix(tt.url, "/status")) {
					t.Errorf("%s %s: the status page drawn: %v", tt.method, tt.url, drawn)
				} else if drawn {
					for _, want := range []string{"On the machine PullCue runs on, anyone can open it at <code>127.0.0.1:0</code> without signing in.", mode.mainLine} {
						if !strings.Contains(string(body), want) {
							t.Errorf("%s: the page lacks %q:\n%s", tt.url, want, body)
						}
					}
				}
				if c := resp.Cookies(); len(c) != 0 {
					t.Errorf("%s %s: sets the cookies %v", tt.method, tt.url, c)
				}
			}

			cancel()
			if err := <-done; err != nil {
				t.Errorf("stopped with %v", err)
			}
			for _, addr := range []string{mainPort, local} {
				if conn, err := net.Dial("tcp", addr); err == nil {
					_ = conn.Close()
					t.Errorf("%s still answers after PullCue stopped", addr)
				}
			}
			if strings.Contains(logs.String(), "not loopback") {
				t.Errorf("a loopback address is warned about:\n%s", logs)
			}
		})
	}
}

// A local port that cannot be opened stops PullCue, with an error that names
// its variable. Setup mode never opens it, so there the same address does no
// harm.
func TestStartStatusPortTaken(t *testing.T) {
	gh, slack, key := standIns(t, http.StatusOK)
	cfg := fullConfig(t)
	cfg.GitHub.PrivateKey = config.NewSecret(key)
	taken := listen(t)
	defer func() { _ = taken.Close() }()
	cfg.StatusListenAddr = taken.Addr().String()
	err := start(context.Background(), quietLog(), "dev", cfg, gh, slack)
	if err == nil || !strings.Contains(err.Error(), "PULLCUE_STATUS_LISTEN_ADDR") {
		t.Errorf("err = %v", err)
	}

	cfg.SetupToken = config.NewSecret(testSetupToken)
	cfg.Slack = config.Slack{}
	log := runUntilListening(t, func(ctx context.Context, log *slog.Logger) error {
		return start(ctx, log, "dev", cfg, gh, slack)
	})
	if !strings.Contains(log, "in setup mode") || strings.Contains(log, "status page") {
		t.Errorf("setup mode's log:\n%s", log)
	}
}

// A local port that other machines can reach is warned about.
func TestStartStatusPortNotLoopback(t *testing.T) {
	gh, slack, key := standIns(t, http.StatusOK)
	cfg := fullConfig(t)
	cfg.GitHub.PrivateKey = config.NewSecret(key)
	cfg.StatusListenAddr = ":0"
	log := runUntilListening(t, func(ctx context.Context, log *slog.Logger) error {
		return start(ctx, log, "dev", cfg, gh, slack)
	})
	if !regexp.MustCompile(`level=WARN msg="the status page has no sign-in .* variable=PULLCUE_STATUS_LISTEN_ADDR`).MatchString(log) {
		t.Errorf("the log lacks the warning:\n%s", log)
	}
}

// What the page says of the local port comes from the address it listens on.
func TestAccess(t *testing.T) {
	for _, tt := range []struct {
		addr     net.Addr
		loopback bool
	}{
		{&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8081}, true},
		{&net.TCPAddr{IP: net.IPv6loopback, Port: 8081}, true},
		{&net.TCPAddr{IP: net.IPv6unspecified, Port: 8081}, false},
		{&net.TCPAddr{IP: net.IPv4(10, 0, 0, 7), Port: 8081}, false},
	} {
		a := &App{Config: config.Config{StatusListenAddr: "as configured", BaseURL: "https://pullcue.example.com"}, statusAddr: tt.addr}
		if got, want := a.access(t.Context(), githubapp.AppCheck{}), (status.Access{LocalAddr: "as configured", Loopback: tt.loopback, URL: "https://pullcue.example.com/status"}); got != want {
			t.Errorf("%s: %+v, want %+v", tt.addr, got, want)
		}
	}
}
