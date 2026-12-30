// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// queued leaves two notifications for the author in a data store, as a PullCue that
// has stopped leaves them: one about #7 in the queue, and one that only the record
// of #8 names.
func queued(t *testing.T, url string) {
	t.Helper()
	st, err := store.Open(t.Context(), url, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	s := newSite(t, st)
	c := s.start("before", parts{noWorker: true})
	defer c.stop()
	s.hub.to = c.handler
	for _, number := range []int{wholeNumber, 8} {
		s.hub.change(number, setReviews(githubapp.ReviewChangesRequested, wholeReview("bob", "R1", githubapp.ReviewChangesRequested)))
		if _, code := s.hub.send(hook{"pull_request_review.submitted", map[string]any{"pull_request.number": number}}); code != http.StatusOK {
			t.Fatalf("#%d: answered %d", number, code)
		}
	}
	entries, _, err := s.db.Entries(t.Context())
	if err != nil || len(entries) != 2 {
		t.Fatalf("in the queue: %+v, %v", entries, err)
	}
	for _, e := range entries {
		if e.PR.Number != 8 {
			continue
		}
		pr, _, err := s.db.PR(t.Context(), e.PR)
		if err != nil {
			t.Fatal(err)
		}
		pr.Owed = []records.Entry{e}
		if _, err := s.db.SavePR(t.Context(), pr); err != nil {
			t.Fatal(err)
		}
		if err := s.db.DeleteEntry(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
}

// PullCue tells people what waits in the queue when it starts, and what a webhook
// adds to it at once. When it stops it finishes the message that it is sending.
func TestStartTellsPeople(t *testing.T) {
	url := "file:" + filepath.Join(t.TempDir(), "pullcue.db")
	queued(t, url)

	// Slack answers each message once the test says so.
	sent, answer := make(chan string), make(chan struct{})
	slack := slackStandIn(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/chat.postMessage" {
			return false
		}
		select {
		case sent <- r.FormValue("channel") + ": " + r.FormValue("text"):
		case <-t.Context().Done():
		}
		select {
		case <-answer:
		case <-t.Context().Done():
		}
		_, _ = io.WriteString(w, `{"ok":true,"channel":"D42","ts":"1700000000.000100"}`)
		return true
	})
	// GitHub says who owns the app, and nothing else.
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, strings.Replace(fullRegistration, `{"login":"pullcue"}`, orgOwner, 1))
	}))
	defer github.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	cfg := fullConfig(t)
	cfg.StoreURL = url
	cfg.GitHub.WebhookSecret = config.NewSecret(testSecret)

	logs := newWaitLog(`msg="web server is listening"`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan error, 1)
	go func() {
		stopped <- start(ctx, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})), "dev", cfg,
			githubapp.NewApp(1, key, github.URL, github.URL+"/graphql", time.Now), slack)
	}()
	next := func(want string, within time.Duration) {
		t.Helper()
		select {
		case got := <-sent:
			if !strings.HasPrefix(got, "U42: Changes requested on ") || !strings.Contains(got, "|PR "+want+">") {
				t.Errorf("Slack was sent %q, want one about #%s", got, want)
			}
		case err := <-stopped:
			t.Fatalf("PullCue stopped: %v\n%s", err, logs)
		case <-time.After(within):
			t.Fatalf("no message about #%s after %v:\n%s", want, within, logs)
		}
	}
	next("7", 30*time.Second)
	answer <- struct{}{}

	// A webhook puts what the record names in the queue before it reads GitHub. The
	// worker reads the queue by itself every 15 seconds only.
	_, addr, _ := strings.Cut(logs.String(), `msg="web server is listening" addr=`)
	addr, _, _ = strings.Cut(addr, " ")
	r := webhookRequest("pull_request", about("pull_request.opened", 8).body(t))
	r.URL.Scheme, r.URL.Host, r.RequestURI = "http", addr, ""
	go func() {
		if resp, err := http.DefaultClient.Do(r); err == nil {
			_ = resp.Body.Close()
		}
	}()
	next("8", 8*time.Second)

	cancel()
	for !strings.Contains(logs.String(), "PullCue is shutting down") {
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case err := <-stopped:
		t.Fatalf("PullCue stopped before Slack had answered: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	answer <- struct{}{}
	if err := <-stopped; err != nil {
		t.Errorf("stopped with %v", err)
	}

	// However many ports it listens on, it says once that it stops.
	for _, once := range []string{`msg="PullCue is shutting down"`, `msg="PullCue has stopped"`} {
		if n := strings.Count(logs.String(), once); n != 1 {
			t.Errorf("the log has %q %d times, want once:\n%s", once, n, logs)
		}
	}

	// A line names the part of PullCue that wrote it, once.
	for _, want := range []string{`msg="notification queued" component=pass `, `msg="notification sent" component=queue `, `msg="Slack socket connected" component=socket `,
		`msg="expired records deleted from the data store" component=store`, "trying again later\" component=peopleleft ",
		"trying again later\" component=uninstall ", `level=WARN msg="webhook failed" component=webhooks `, `msg="first start, so PullCue tells nothing of what happened before now" component=catchup `} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log lacks %q:\n%s", want, logs)
		}
	}
	for line := range strings.Lines(logs.String()) {
		if strings.Count(line, "component=") > 1 {
			t.Errorf("a line has two components: %s", line)
		}
	}

	st, err := store.Open(t.Context(), url, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if entries, damaged, err := records.New(st).Entries(t.Context()); err != nil || len(entries)+len(damaged) > 0 {
		t.Errorf("left in the queue: %+v, %v, %v", entries, damaged, err)
	}
}
