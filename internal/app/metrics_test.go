package app

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
)

// metricsRun is a PullCue that serves its metrics.
type metricsRun struct {
	// main, local and metrics are the addresses of its ports. local is empty in
	// setup mode.
	main, local, metrics string
	stop                 func()
}

func startWithMetrics(t *testing.T, setup bool) metricsRun {
	t.Helper()
	gh, slack, key := standIns(t, http.StatusOK)
	cfg := fullConfig(t)
	cfg.GitHub.PrivateKey = config.NewSecret(key)
	cfg.MetricsListenAddr = "127.0.0.1:0"
	last := "Slack socket connected"
	if setup {
		cfg.SetupToken = config.NewSecret(testSetupToken)
		last = "msg=metrics"
	}
	logs := newWaitLog(last)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- start(ctx, slog.New(slog.NewTextHandler(logs, nil)), "1.2.3", cfg, gh, slack) }()
	stop := func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("stopped with %v", err)
		}
	}
	select {
	case <-logs.seen:
	case err := <-done:
		cancel()
		t.Fatalf("stopped early: %v\n%s", err, logs)
	case <-time.After(30 * time.Second):
		cancel()
		t.Fatalf("no %q after 30 seconds:\n%s", last, logs)
	}
	r := metricsRun{main: logged(t, logs.String(), `msg=listening addr=(\S+)`), metrics: logged(t, logs.String(), `msg=metrics addr=(\S+)`), stop: stop}
	if !setup {
		r.local = logged(t, logs.String(), `msg="status page" local=(\S+)`)
	}
	return r
}

func fetch(t *testing.T, addr, path string) (int, string) {
	t.Helper()
	resp, err := http.Get("http://" + addr + path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// The metrics are on their own port alone. They count what PullCue does from its
// start, the checks of the two apps included, and reading them calls nothing.
func TestStartMetrics(t *testing.T) {
	r := startWithMetrics(t, false)
	for _, addr := range []string{r.main, r.local} {
		if code, _ := fetch(t, addr, "/metrics"); code != http.StatusNotFound {
			t.Errorf("%s answers /metrics with %d", addr, code)
		}
	}
	for _, path := range []string{"/status", "/healthz", "/"} {
		if code, _ := fetch(t, r.metrics, path); code != http.StatusNotFound {
			t.Errorf("the metrics' port answers %s with %d", path, code)
		}
	}
	resp, err := http.Post("http://"+r.main+"/github/webhook", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	want := []string{
		`pullcue_build_info{version="1.2.3"} 1`,
		`pullcue_webhooks_total{event="other",outcome="refused"} 1`,
		`pullcue_github_requests_total{operation="get_app",outcome="ok"} `,
		`pullcue_slack_requests_total{method="auth.test",outcome="ok"} `,
		`pullcue_slack_requests_total{method="apps.connections.open",outcome="ok"} `,
		"pullcue_slack_socket_connected 1",
		`pullcue_store_operations_total{operation="list",outcome="ok"} `,
		"pullcue_catchup_last_success_timestamp_seconds ",
	}
	// The timers and the worker start beside the socket.
	var body string
	deadline := time.Now().Add(30 * time.Second)
	for {
		var code int
		if code, body = fetch(t, r.metrics, "/metrics"); code != http.StatusOK {
			t.Fatalf("status %d", code)
		}
		missing := ""
		for _, line := range want {
			if !strings.Contains(body, "\n"+line) {
				missing = line
			}
		}
		if missing == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no line begins %q:\n%s", missing, body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.stop()
	if conn, err := net.Dial("tcp", r.metrics); err == nil {
		_ = conn.Close()
		t.Error("the metrics' port still answers after PullCue stopped")
	}
}

// Setup mode serves the version and the metrics of Go, so that a scrape does not
// fail during an install.
func TestSetupMetrics(t *testing.T) {
	r := startWithMetrics(t, true)
	defer r.stop()
	if code, _ := fetch(t, r.main, "/metrics"); code != http.StatusNotFound {
		t.Errorf("the main port answers /metrics with %d", code)
	}
	code, body := fetch(t, r.metrics, "/metrics")
	if code != http.StatusOK || !strings.Contains(body, "go_goroutines ") {
		t.Errorf("status %d:\n%s", code, body)
	}
	for line := range strings.Lines(body) {
		if strings.HasPrefix(line, "pullcue_") && !strings.HasPrefix(line, `pullcue_build_info{version="1.2.3"} 1`) {
			t.Errorf("setup mode serves %s", line)
		}
	}
}

// A port for the metrics that cannot be opened stops PullCue in both modes, with an
// error that names its variable.
func TestMetricsPortTaken(t *testing.T) {
	gh, slack, key := standIns(t, http.StatusOK)
	taken := listen(t)
	defer func() { _ = taken.Close() }()
	for _, setup := range []bool{false, true} {
		cfg := fullConfig(t)
		cfg.GitHub.PrivateKey = config.NewSecret(key)
		cfg.MetricsListenAddr = taken.Addr().String()
		if setup {
			cfg.SetupToken = config.NewSecret(testSetupToken)
		}
		err := start(context.Background(), quietLog(), "dev", cfg, gh, slack)
		if err == nil || !strings.Contains(err.Error(), "PULLCUE_METRICS_LISTEN_ADDR") {
			t.Errorf("setup %v: err = %v", setup, err)
		}
	}
}

// Without the variable there is no such port.
func TestMetricsOff(t *testing.T) {
	gh, slack, key := standIns(t, http.StatusOK)
	cfg := fullConfig(t)
	cfg.GitHub.PrivateKey = config.NewSecret(key)
	log := runUntilListening(t, func(ctx context.Context, log *slog.Logger) error {
		return start(ctx, log, "dev", cfg, gh, slack)
	})
	if strings.Contains(log, "msg=metrics") {
		t.Errorf("the metrics are served:\n%s", log)
	}
}
