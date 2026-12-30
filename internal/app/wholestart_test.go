// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

func (s *site) wantAll(when string, want []string) {
	s.t.Helper()
	if got := slices.Sorted(slices.Values(s.newLines())); !slices.Equal(got, want) {
		s.t.Errorf("%s:\n%s\nwant:\n%s", when, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// PullCue stops in the middle of the round of its start, with many pull requests to bring
// up to date. The first round of the next copy does the rest, and everyone is told once.
func TestWholeStopDuringTheFirstRound(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		if err := s.db.PutCatchUp(t.Context(), records.CatchUp{ReadTo: time.Now(), FinishedAt: time.Now(), FirstStart: time.Now()}); err != nil {
			t.Fatal(err)
		}
		s.hub.pause = func() { time.Sleep(time.Second) }
		var want []string
		for n := 10; n < 30; n++ {
			s.hub.change(n, setReviews(githubapp.ReviewChangesRequested, wholeReview("bob", "R1", githubapp.ReviewChangesRequested)))
			want = append(want, fmt.Sprintf("DM: Changes requested on PR %d", n))
			time.Sleep(time.Second)
		}
		a := s.start("a", parts{})
		time.Sleep(2500 * time.Millisecond)
		stopping := time.Now()
		a.stop()
		if took := time.Since(stopping); took > time.Second {
			t.Errorf("the stop took %v, want no longer than the read in hand", took)
		}

		b := s.start("b", parts{})
		defer b.stop()
		time.Sleep(6 * time.Minute)
		s.wantAll("after the next copy's first round", want)
		time.Sleep(time.Hour)
		s.wantLines("an hour later")
		s.wantDone()
	})
}

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "githubapp", "testdata", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// PullCue as it is started for real, with GitHub's own answers. A pull request merged while
// it was down, and a workflow on its merge commit failed. The first round tells the author.
func TestStartMakesARound(t *testing.T) {
	merged := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	var pr map[string]any
	if err := json.Unmarshal(readTestdata(t, "api/pull_request.merged.json"), &pr); err != nil {
		t.Fatal(err)
	}
	fields := pr["data"].(map[string]any)["repository"].(map[string]any)["pullRequest"].(map[string]any)
	fields["mergedAt"], fields["closedAt"], fields["baseRefName"] = merged, merged, "main"
	answers := map[string]any{
		"GET /app/hook/deliveries?per_page=100": []any{},
		"GET /app/installations?per_page=100":   []any{map[string]any{"id": wholeInstallation, "account": json.RawMessage(orgOwner)}},
		"SearchPullRequests": map[string]any{"data": map[string]any{"search": map[string]any{"nodes": []any{map[string]any{
			"number": 11, "state": "MERGED", "updatedAt": merged, "mergedAt": merged, "closedAt": merged, "baseRefName": "main", "headRefOid": fields["headRefOid"],
			"repository": map[string]any{"databaseId": wholeRepository, "nameWithOwner": "pullcue/sandbox"}}}}}},
		"GET /app": json.RawMessage(strings.Replace(fullRegistration, `{"login":"pullcue"}`, orgOwner, 1)),
		"POST /app/installations/193863221/access_tokens": map[string]any{"token": "t", "expires_at": "2099-01-01T00:00:00Z"},
		"GET /repositories/1499947447":                    json.RawMessage(readTestdata(t, "api/repository.json")),
		"GET /repositories/1499947447/installation":       json.RawMessage(`{"id":193863221,"account":` + orgOwner + `}`),
		"PullRequest":                         pr,
		"GET /repos/pullcue/sandbox/pulls/11": json.RawMessage(readTestdata(t, "api/pull.merged.json")),
		"GET /repos/pullcue/sandbox/actions/runs?head_sha=dff0246acecd2ff49faef353575a410f01bdeeaf&per_page=100": map[string]any{"workflow_runs": []any{map[string]any{
			"id": 900, "name": "deploy", "head_branch": "main", "head_sha": "dff0246acecd2ff49faef353575a410f01bdeeaf", "status": "completed", "conclusion": "failure",
			"run_started_at": merged, "updated_at": merged, "repository": json.RawMessage(readTestdata(t, "api/repository.json"))}}},
	}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		what := r.Method + " " + r.URL.RequestURI()
		if r.URL.Path == "/graphql" {
			var q struct{ OperationName string }
			_ = json.NewDecoder(r.Body).Decode(&q)
			what = q.OperationName
		}
		answer, ok := answers[what]
		if !ok {
			// The other timers ask too.
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	defer github.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	sent := make(chan string, 10)
	slack := slackStandIn(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/chat.postMessage" {
			return false
		}
		sent <- r.FormValue("channel") + ": " + r.FormValue("text")
		_, _ = io.WriteString(w, `{"ok":true,"channel":"D42","ts":"1700000000.000100"}`)
		return true
	})
	cfg := fullConfig(t)
	cfg.StoreURL, cfg.MetricsListenAddr = "file:"+filepath.Join(t.TempDir(), "pullcue.db"), "127.0.0.1:0"
	st, err := store.Open(t.Context(), cfg.StoreURL, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	before := merged.Add(-time.Minute)
	if err := newSite(t, st).db.PutCatchUp(t.Context(), records.CatchUp{ReadTo: before, FinishedAt: before}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	logs := newWaitLog(`msg="asked GitHub what changed in an account, and brought PullCue up to date"`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan error, 1)
	go func() {
		stopped <- start(ctx, slog.New(slog.NewTextHandler(logs, nil)), "dev", cfg, githubapp.NewApp(1, key, github.URL, github.URL+"/graphql", time.Now), slack)
	}()
	select {
	case got := <-sent:
		if !strings.HasPrefix(got, "U42: A workflow failed after ") {
			t.Errorf("Slack was sent %q", got)
		}
	case err := <-stopped:
		t.Fatalf("PullCue stopped: %v\n%s", err, logs)
	case <-time.After(30 * time.Second):
		t.Fatalf("no message after 30 seconds:\n%s", logs)
	}
	<-logs.seen
	// The worker counts a notification after Slack has taken it and it has left the queue.
	addr := logged(t, logs.String(), `msg="Prometheus metrics are being served" addr=(\S+)`)
	const count = "\npullcue_catchup_notifications_total 1\n"
	deadline := time.Now().Add(30 * time.Second)
	for {
		_, counts := fetch(t, addr, "/metrics")
		if strings.Contains(counts, count) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the metrics lack %q:\n%s", count, counts)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-stopped; err != nil {
		t.Error(err)
	}
	if want := `level=INFO msg="asked GitHub what changed in an account, and brought PullCue up to date" component=poll installation=193863221 account=pullcue`; !strings.Contains(logs.String(), want) {
		t.Errorf("the log lacks %q:\n%s", want, logs)
	}
}
