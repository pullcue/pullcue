// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

// Slack is the one delivery. It is connected while the account is linked, and
// starts with every box ticked.
func TestDeliveries(t *testing.T) {
	ctx := context.Background()
	db := records.New(store.NewMemory())
	ds := deliveries(db)
	if len(ds.All) != 1 || ds.All[0].Name != "slack" || ds.All[0].Label != "Slack" ||
		ds.All[0].HowToConnect != "Run /pullcue connect in Slack." {
		t.Fatalf("deliveries %+v, want Slack alone", ds.All)
	}
	for _, k := range settings.Kinds() {
		if !ds.First[k] {
			t.Errorf("%s starts off", k)
		}
	}

	user := chat.User{Tenant: "T1", ID: "U1"}
	check := func(want bool) {
		t.Helper()
		if on, err := ds.All[0].Connected(ctx, 42); err != nil || on != want {
			t.Errorf("connected = %v, %v, want %v", on, err, want)
		}
	}
	check(false)
	if _, _, err := db.PutLink(ctx, records.Link{GitHubUserID: 42, GitHubLogin: "octocat", Chat: user, Source: records.SourceSelf}); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := db.DeleteLink(ctx, user, 42); err != nil {
		t.Fatal(err)
	}
	check(false)
}

// downStore fails every Get.
type downStore struct{ store.Store }

func (downStore) Get(context.Context, string) (store.Record, error) {
	return store.Record{}, errors.New("the store is down")
}

func TestDeliveriesFail(t *testing.T) {
	ds := deliveries(records.New(downStore{store.NewMemory()}))
	if _, err := ds.All[0].Connected(context.Background(), 42); err == nil {
		t.Error("no error when the link cannot be read")
	}
}

// What app builds sends to Slack by the boxes stored for Slack, and its App
// Home tab shows them.
func TestBuiltForSlacksBoxes(t *testing.T) {
	var mu sync.Mutex
	sent := map[string]string{}
	told := make(chan string, 1)
	slack := slackStandIn(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/api/views.publish", "/api/chat.postMessage", "/api/conversations.open":
		default:
			return false
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent[r.URL.Path] += string(body)
		mu.Unlock()
		if r.URL.Path == "/api/chat.postMessage" {
			told <- string(body)
		}
		channel := `"D1"`
		if r.URL.Path == "/api/conversations.open" {
			channel = `{"id":"D1"}`
		}
		_, _ = io.WriteString(w, `{"ok":true,"channel":`+channel+`,"ts":"1.1"}`)
		return true
	})
	gh := ownedApp(t, orgOwner, map[string]string{"/repositories/100/installation": `{"id":7,"account":` + orgOwner + `}`})
	cfg := fullConfig(t)
	cfg.GitHub.WebhookSecret = config.NewSecret(testSecret)
	a, err := buildOver(t, cfg, quietLog(), "dev", gh, slack)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	subscribe(t, a.Records)

	if err := a.UI.PublishHome(t.Context(), chat.User{Tenant: "T1", ID: "U1"}); err != nil {
		t.Fatal(err)
	}
	if got := sent["/api/views.publish"]; !strings.Contains(got, "Failed workflow") || strings.Contains(got, "Never") {
		t.Errorf("the tab does not show Slack's boxes: %s", got)
	}

	merged := time.Now().Add(-time.Hour)
	pr := records.PRRef{Installation: 7, Repository: 100, Number: 5}
	if _, err := a.Records.SavePR(t.Context(), records.PullRequest{Ref: pr, Repository: "acme/api", BaseBranch: "main", AuthorID: 42,
		State: records.PRMerged, HeadSHA: "aaa", MergeSHA: "mmm", MergedAt: merged, ClosedAt: merged}); err != nil {
		t.Fatal(err)
	}
	if err := a.Records.PutMerge(t.Context(), pr, "mmm"); err != nil {
		t.Fatal(err)
	}
	// The webhook is answered before anything is sent, and the worker sends it.
	body := fmt.Appendf(nil, `{"action":"completed","installation":{"id":7},"repository":{"id":100,"name":"api","owner":%s},
		"workflow_run":{"id":9,"name":"post-merge","head_sha":"mmm","head_branch":"main","conclusion":"failure","run_started_at":%q}}`,
		orgOwner, merged.Add(time.Minute).Format(time.RFC3339))
	w := httptest.NewRecorder()
	a.Handler.ServeHTTP(w, webhookRequest("workflow_run", body))
	mu.Lock()
	early := sent["/api/chat.postMessage"]
	mu.Unlock()
	if w.Code != http.StatusOK || early != "" {
		t.Fatalf("answered %d, with %q sent; want 200 and nothing sent yet", w.Code, early)
	}
	ctx, stop := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { a.Worker.Run(ctx); close(stopped) }()
	defer func() { stop(); <-stopped }()
	select {
	case got := <-told:
		if !strings.Contains(got, "post-merge") {
			t.Errorf("sent %q, want a message about the failed workflow", got)
		}
	case <-time.After(30 * time.Second):
		t.Error("nothing was sent in 30 seconds")
	}
}
