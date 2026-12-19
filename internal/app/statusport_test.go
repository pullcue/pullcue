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
// has no such path. Both close when PullCue stops.
func TestStartStatusPort(t *testing.T) {
	gh, slack, key := standIns(t, http.StatusOK)
	cert, pool := selfSigned(t)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	for _, scheme := range []string{"http", "https"} {
		t.Run("main port over "+scheme, func(t *testing.T) {
			cfg := fullConfig(t)
			cfg.GitHub.PrivateKey = config.NewSecret(key)
			if scheme == "https" {
				cfg.TLS = config.NewSecret(cert)
			}
			logs := newWaitLog(`msg="status page"`)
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
			mainPort := logged(t, logs.String(), `msg=listening addr=(\S+)`)
			local := logged(t, logs.String(), `msg="status page" local=(\S+) main_port="not served"`)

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
				{http.MethodGet, scheme + "://" + mainPort + "/status", 404},
				{http.MethodPost, scheme + "://" + mainPort + "/status", 404},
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
				if drawn := strings.Contains(string(body), "Slack socket:"); drawn != (tt.want == 200 && strings.HasSuffix(tt.url, "/status")) {
					t.Errorf("%s %s: the status page drawn: %v", tt.method, tt.url, drawn)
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
