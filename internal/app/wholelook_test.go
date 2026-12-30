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
	"maps"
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

// missed records that the repository missed a webhook at each of the times.
func (s *site) missed(at ...time.Time) {
	s.t.Helper()
	if _, err := s.db.AddMissed(s.t.Context(), wholeInstallation, wholeRepository, at, time.Now()); err != nil {
		s.t.Fatal(err)
	}
}

// wantLooked checks that the repository does not wait to be looked at.
func (s *site) wantLooked(when string) {
	s.t.Helper()
	if l, waits := lookOf(s.t, s.db); waits {
		s.t.Errorf("%s the repository is still to be looked at: %+v", when, l)
	}
}

func changesRequested(pr *githubapp.PullRequest) {
	setReviews(githubapp.ReviewChangesRequested, wholeReview("bob", "R1", githubapp.ReviewChangesRequested))(pr)
}

// A record that waits when PullCue starts leads to a look at once, which tells the
// author of what changed. One that is written while PullCue runs leads to a look
// without another wake once its newest webhook is a minute old.
func TestWholeLook(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		s.hub.change(wholeNumber, changesRequested)
		s.missed(time.Now())
		time.Sleep(10 * time.Minute)
		c := s.start("a", parts{})
		defer c.stop()
		time.Sleep(time.Second)
		s.wantLines("at the start", "DM: Changes requested on PR 7")
		s.wantLooked("after the start")

		time.Sleep(10 * time.Second)
		s.hub.change(wholeNumber, setReviews(githubapp.ReviewApproved, wholeReview("alice", "R2", githubapp.ReviewApproved)))
		s.missed(time.Now())
		c.looker.Wake()
		time.Sleep(59 * time.Second)
		s.wantLines("before the webhook is a minute old")
		time.Sleep(time.Minute)
		s.wantLines("within the next minute", approvedLine)
		s.wantLooked("after that")

		// A wake is answered at once if the webhook is old enough.
		s.hub.change(8, changesRequested)
		at := time.Now()
		time.Sleep(61 * time.Second)
		s.missed(at)
		c.looker.Wake()
		time.Sleep(time.Second)
		s.wantLines("after a wake", "DM: Changes requested on PR 8")
		time.Sleep(time.Hour)
		s.wantLines("afterwards")
		s.wantDone()
	})
}

// many changes a number of pull requests, a second apart, and records that their
// webhooks were missed. It returns once a look's mark can get past them all, which is
// 5 minutes later, with what the author is to be told.
func (s *site) many(n int) (want []string) {
	first := time.Now()
	for i := range n {
		s.hub.change(10+i, changesRequested)
		want = append(want, fmt.Sprintf("DM: Changes requested on PR %d", 10+i))
		time.Sleep(time.Second)
	}
	s.missed(first, time.Now())
	time.Sleep(6 * time.Minute)
	return want
}

func (s *site) wantAll(when string, want []string) {
	s.t.Helper()
	if got := slices.Sorted(slices.Values(s.newLines())); !slices.Equal(got, want) {
		s.t.Errorf("%s:\n%s\nwant:\n%s", when, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Two copies that start at the same moment look at the repository once between them.
func TestWholeLookOfTwoCopies(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		s.hub.pause = func() { time.Sleep(20 * time.Second) }
		want := s.many(20)
		a, b := s.start("a", parts{}), s.start("b", parts{})
		defer a.stop()
		defer b.stop()
		time.Sleep(5 * time.Minute)
		s.wantLooked("after five minutes")
		for number := range s.hub.prs {
			if n := s.hub.reads[number]; n != 1 {
				t.Errorf("#%d was read %d times, want once", number, n)
			}
		}
		s.wantAll("with two copies", want)
		s.wantDone()
	})
}

// PullCue stops during a look. The record waits, with its mark and with no claim, and
// the next start does the rest at once.
func TestWholeStopDuringALook(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		s.hub.pause = func() { time.Sleep(time.Second) }
		want := s.many(20)
		before, _ := lookOf(t, s.db)
		a := s.start("a", parts{})
		time.Sleep(2500 * time.Millisecond)
		stopping := time.Now()
		a.stop()
		if took := time.Since(stopping); took > time.Second {
			t.Errorf("the stop took %v, want no longer than the read in hand", took)
		}
		// Two reads of each of the four at a time had ended.
		if l, waits := lookOf(t, s.db); !waits || l.Holder != "" || !l.Mark.Equal(s.hub.updated[17]) || l.Fails != 0 {
			t.Errorf("after the stop the look is %+v, waits %v; want no claim, and the mark at #17 and not %v", l, waits, before.Mark)
		}
		done := maps.Clone(s.hub.reads)

		b := s.start("b", parts{})
		defer b.stop()
		time.Sleep(10 * time.Second)
		s.wantLooked("after the next start")
		for number := 10; number < 17; number++ {
			if s.hub.reads[number] != done[number] {
				t.Errorf("#%d was read again after the next start", number)
			}
		}
		time.Sleep(time.Minute)
		s.wantAll("after both", want)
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

// PullCue as it is started for real, with GitHub's own answers. GitHub's log has a
// webhook that was missed, so the repository is looked at without waiting for the timer.
// A pull request there has merged, and a workflow on its merge commit has failed. The
// author is told.
func TestStartLooksAtRepositories(t *testing.T) {
	merged := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	var pr map[string]any
	if err := json.Unmarshal(readTestdata(t, "api/pull_request.merged.json"), &pr); err != nil {
		t.Fatal(err)
	}
	fields := pr["data"].(map[string]any)["repository"].(map[string]any)["pullRequest"].(map[string]any)
	fields["mergedAt"], fields["closedAt"], fields["baseRefName"] = merged, merged, "main"
	answers := map[string]any{
		"GET /app/hook/deliveries?per_page=100": []any{map[string]any{"id": 5, "guid": "g", "delivered_at": merged, "redelivery": false, "status": "502 ", "status_code": 502,
			"event": "pull_request", "action": "closed", "installation_id": wholeInstallation, "repository_id": wholeRepository}},
		"POST /app/hook/deliveries/5/attempts": map[string]any{},
		"GET /app":                             json.RawMessage(strings.Replace(fullRegistration, `{"login":"pullcue"}`, orgOwner, 1)),
		"POST /app/installations/193863221/access_tokens": map[string]any{"token": "t", "expires_at": "2099-01-01T00:00:00Z"},
		"GET /repositories/1499947447":                    json.RawMessage(readTestdata(t, "api/repository.json")),
		"GET /repositories/1499947447/installation":       json.RawMessage(`{"id":193863221,"account":` + orgOwner + `}`),
		"UpdatedPullRequests": map[string]any{"data": map[string]any{"repository": map[string]any{"databaseId": wholeRepository, "pullRequests": map[string]any{
			"nodes": []any{map[string]any{"number": 11, "updatedAt": merged, "state": "MERGED", "closedAt": merged}}}}}},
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
	cfg.StoreURL = "file:" + filepath.Join(t.TempDir(), "pullcue.db")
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

	logs := newWaitLog(`msg="looked at what changed in a repository that missed webhooks"`)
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
	cancel()
	if err := <-stopped; err != nil {
		t.Error(err)
	}
	if want := `level=INFO msg="looked at what changed in a repository that missed webhooks" component=look installation=193863221 repository=pullcue/sandbox`; !strings.Contains(logs.String(), want) {
		t.Errorf("the log lacks %q:\n%s", want, logs)
	}
	if st, err = store.Open(t.Context(), cfg.StoreURL, store.Options{}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if l, waits := lookOf(t, records.New(st)); waits {
		t.Errorf("the repository is still to be looked at: %+v", l)
	}
}
