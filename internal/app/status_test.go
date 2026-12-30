// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/alerts"
	"github.com/pullcue/pullcue/internal/catchup"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/poll"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/status"
	"github.com/pullcue/pullcue/internal/store"
)

// statusStandIns serves GitHub's API and Slack's Web API for the status
// page: one installation with two repositories, two recent deliveries, and
// a bot token for the install that auth.test gives.
func statusStandIns(t *testing.T, auth string, deliveries int) (*githubapp.App, *slackapp.Client) {
	t.Helper()
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app":
			_, _ = io.WriteString(w, fullRegistration)
		case "/app/installations":
			_, _ = io.WriteString(w, `[{"id":7,"account":{"login":"pullcue","type":"Organization"},"repository_selection":"selected"}]`)
		case "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"token":"ghs_INSTALLATIONTOKEN","expires_at":"2099-01-01T00:00:00Z"}`)
		case "/installation/repositories":
			_, _ = io.WriteString(w, `{"total_count":2,"repositories":[{"id":1}]}`)
		case "/app/hook/deliveries":
			w.WriteHeader(deliveries)
			_, _ = io.WriteString(w, `[
				{"id":2,"guid":"g2","delivered_at":"2026-12-17T09:58:07Z","status":"OK","status_code":200,"event":"pull_request","action":"closed"},
				{"id":1,"guid":"g1","delivered_at":"2026-12-17T09:50:00Z","status":"Service Unavailable","status_code":503,"event":"pull_request","action":"opened"}]`)
		default:
			t.Errorf("GitHub: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(gh.Close)
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth.test":
			w.Header().Set("X-OAuth-Scopes", strings.Join(slackapp.CurrentSpec().Scopes, ","))
			_, _ = io.WriteString(w, auth)
		case "/api/bots.info":
			_, _ = io.WriteString(w, `{"ok":true,"bot":{"id":"B1","app_id":"A1","name":"PullCue"}}`)
		case "/api/auth.teams.list":
			_, _ = io.WriteString(w, `{"ok":true,"teams":[{"id":"T1","name":"Alpha"},{"id":"T2","name":"Beta"}]}`)
		default:
			t.Errorf("Slack: %s", r.URL.Path)
			_, _ = io.WriteString(w, `{"ok":false,"error":"unknown_method"}`)
		}
	}))
	t.Cleanup(slack.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return githubapp.NewApp(1, key, gh.URL, gh.URL+"/graphql", time.Now), slackapp.NewClient("xoxb-test", slack.URL+"/api/")
}

const workspaceAuth = `{"ok":true,"team":"Example","user":"pull_cue","team_id":"T1","user_id":"U0BOT","bot_id":"B1"}`

// statusApp builds PullCue around the stand-ins, with a catch-up pass
// recorded.
func statusApp(t *testing.T, gh *githubapp.App, slack *slackapp.Client) *App {
	t.Helper()
	cfg := config.Config{StoreURL: "mem:", StatusListenAddr: "127.0.0.1:8081"}
	cfg.GitHub.AppID = 1
	cfg.GitHub.WebhookSecret = config.NewSecret(testSecret)
	cfg.GitHub.ClientSecret = config.NewSecret("test-client-secret")
	a, err := buildOver(t, cfg, quietLog(), "1.2.3-test", gh, slack)
	if err != nil {
		t.Fatal(err)
	}
	a.statusAddr = &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8081}
	t.Cleanup(func() { _ = a.Close() })
	finished := time.Date(2026, 12, 17, 9, 55, 0, 0, time.UTC)
	if err := a.Records.PutCatchUp(context.Background(), records.CatchUp{ReadTo: finished, FinishedAt: finished}); err != nil {
		t.Fatal(err)
	}
	return a
}

func getStatus(t *testing.T, a *App) string {
	t.Helper()
	w := httptest.NewRecorder()
	a.StatusHandler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/status", nil))
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, Cache-Control %q", w.Code, w.Header().Get("Cache-Control"))
	}
	return w.Body.String()
}

func TestStatusPage(t *testing.T) {
	gh, slack := statusStandIns(t, workspaceAuth, http.StatusOK)
	a := statusApp(t, gh, slack)
	a.Socket.OnConnection(true)
	body := getStatus(t, a)
	for _, want := range []string{
		"Everything is working.",
		", owned by pullcue. It has every permission and event that this version of PullCue needs.",
		"PullCue accepted 1 of the last 2 webhooks that GitHub sent. The latest, <code>pull_request.closed</code>, arrived at 2026-12-17 09:58:07 UTC.",
		"github.com/pullcue, with access to 2 repositories.",
		"Installed in the Example workspace. It posts as PullCue.",
		"PullCue has just started and has not looked for waiting notifications yet.",
		"to find what a missed webhook would have told it. PullCue started at ",
		" UTC and has not read yet which accounts the GitHub App is installed on.",
		"On the machine PullCue runs on, anyone can open it at <code>127.0.0.1:8081</code> without signing in.",
		"<p>It cannot be opened at <code>",
		"<p>1.2.3-test, running since",
		"<p>Connected since",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `class="problem"`) {
		t.Errorf("a healthy deployment shows a problem:\n%s", body)
	}
	for _, secret := range []string{"xoxb-test", testSecret, "test-client-secret", "ghs_INSTALLATIONTOKEN", "PRIVATE KEY"} {
		if strings.Contains(body, secret) {
			t.Errorf("the page holds %q", secret)
		}
	}

	// The socket losing its connection shows on the next draw.
	a.Socket.OnConnection(false)
	if body := getStatus(t, a); !strings.Contains(body, `<p class="problem">Not connected since`) {
		t.Errorf("after the socket lost its connection:\n%s", body)
	}

	// The page is only read.
	w := httptest.NewRecorder()
	a.StatusHandler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/status", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /status: %d", w.Code)
	}
}

// A fact that cannot be read is shown as such, and the rest still are.
func TestStatusPageDeliveriesUnreadable(t *testing.T) {
	gh, slack := statusStandIns(t, workspaceAuth, http.StatusInternalServerError)
	a := statusApp(t, gh, slack)
	body := getStatus(t, a)
	for _, want := range []string{
		`<p class="problem">PullCue could not check this: `,
		"github.com/pullcue, with access to 2 repositories.",
		"Installed in the Example workspace. It posts as PullCue.",
		"PullCue asks GitHub which pull requests changed,",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
}

// An org-level install lists the workspaces it has been added to.
func TestStatusPageOrgLevel(t *testing.T) {
	auth := `{"ok":true,"team":"","user":"pull_cue","team_id":"","user_id":"U0BOT","bot_id":"B1","enterprise_id":"E1","is_enterprise_install":true}`
	gh, slack := statusStandIns(t, auth, http.StatusOK)
	body := getStatus(t, statusApp(t, gh, slack))
	for _, want := range []string{"Installed for a whole Enterprise Grid organisation. It posts as PullCue.", "It has been added to 2 workspaces: Alpha and Beta."} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
}

func TestWebhookFacts(t *testing.T) {
	if w := webhookFacts(nil, "", errors.New("down")); w.Err == nil {
		t.Error("an error was dropped")
	}
	if w := webhookFacts(nil, "", nil); w.Sent != 0 || w.Accepted != 0 {
		t.Errorf("none: %+v", w)
	}
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	// Newest first: g4 failed; g3 was redelivered after failing; g2 failed
	// twice; g5 was accepted, then sent again by hand while nothing
	// listened; g1 was accepted.
	w := webhookFacts([]githubapp.Attempt{
		{GUID: "g4", DeliveredAt: at, Status: "502 ", StatusCode: 502, Event: "check_run", Action: "completed"},
		{GUID: "g3", Status: "OK", StatusCode: 200, Redelivery: true},
		{GUID: "g5", Status: "failed to connect to host", StatusCode: 502, Redelivery: true},
		{GUID: "g2", Status: "Service Unavailable", StatusCode: 503, Redelivery: true},
		{GUID: "g3", Status: "failed to connect to host", StatusCode: 502},
		{GUID: "g5", Status: "OK", StatusCode: 200},
		{GUID: "g2", Status: "Service Unavailable", StatusCode: 503},
		{GUID: "g1", Status: "OK", StatusCode: 200},
	}, "next", nil)
	if w.Sent != 5 || w.Accepted != 3 || w.Newest.Accepted || w.Newest.Code != 502 || !w.Newest.At.Equal(at) ||
		w.Newest.Event != "check_run" || w.Newest.Action != "completed" || w.Newest.Outcome != "502 " {
		t.Errorf("%+v", w)
	}
}

// The failing webhooks are those never accepted, with nothing accepted since
// they were first sent, without the ones PullCue would not ask for again.
func TestWebhookFactsFailing(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	// attempt is one made the given number of minutes after t0.
	attempt := func(guid string, minutes, code int) githubapp.Attempt {
		outcome := "OK"
		if code != http.StatusOK {
			outcome = http.StatusText(code)
		}
		return githubapp.Attempt{GUID: guid, DeliveredAt: t0.Add(time.Duration(minutes) * time.Minute),
			Status: outcome, StatusCode: code, Event: "pull_request", Action: "opened"}
	}
	event := func(name string, a githubapp.Attempt) githubapp.Attempt {
		a.Event, a.Action = name, ""
		return a
	}
	tests := []struct {
		name string
		// attempts are newest first, as GitHub lists them.
		attempts []githubapp.Attempt
		failing  int
		// since and newest are in minutes after t0.
		since, newest int
		code          int
	}{
		{name: "an empty log"},
		{name: "none failing", attempts: []githubapp.Attempt{attempt("b", 2, 200), attempt("a", 1, 200)}},
		{name: "only an older one failing", attempts: []githubapp.Attempt{attempt("b", 2, 200), attempt("a", 1, 502)}},
		{name: "one failing between two accepted", attempts: []githubapp.Attempt{attempt("b", 3, 200), attempt("x", 2, 502), attempt("a", 1, 200)}},
		{name: "the newest failing", attempts: []githubapp.Attempt{attempt("c", 3, 503), attempt("b", 2, 200), attempt("a", 1, 502)},
			failing: 1, since: 3, newest: 3, code: 503},
		{name: "a failure later redelivered and accepted", attempts: []githubapp.Attempt{attempt("a", 3, 200), attempt("b", 2, 200), attempt("a", 1, 502)}},
		{name: "failures since one that was redelivered and accepted",
			attempts: []githubapp.Attempt{attempt("c", 4, 502), attempt("a", 3, 200), attempt("b", 2, 502), attempt("a", 1, 502)},
			failing:  1, since: 4, newest: 4, code: 502},
		{name: "a redelivery that failed too counts from the first attempt",
			attempts: []githubapp.Attempt{attempt("b", 5, 500), attempt("c", 4, 502), attempt("b", 2, 502), attempt("a", 1, 200)},
			failing:  2, since: 2, newest: 5, code: 500},
		{name: "in the same second as an accepted one, after it", attempts: []githubapp.Attempt{attempt("b", 1, 502), attempt("a", 1, 200)},
			failing: 1, since: 1, newest: 1, code: 502},
		{name: "in the same second as an accepted one, before it", attempts: []githubapp.Attempt{attempt("b", 1, 200), attempt("a", 1, 502)}},
		{name: "a failed ping alone", attempts: []githubapp.Attempt{event("ping", attempt("a", 1, 502))}},
		{name: "an accepted ping does not end the run",
			attempts: []githubapp.Attempt{attempt("c", 3, 502), event("ping", attempt("b", 2, 200)), attempt("a", 1, 502)},
			failing:  2, since: 1, newest: 3, code: 502},
		{name: "one answered 400", attempts: []githubapp.Attempt{attempt("a", 1, 400)}},
		{name: "one answered 400 above one failing", attempts: []githubapp.Attempt{attempt("b", 2, 400), attempt("a", 1, 502)},
			failing: 1, since: 1, newest: 1, code: 502},
		{name: "attempts with no GUID", attempts: []githubapp.Attempt{attempt("", 3, 502), attempt("", 2, 404), attempt("", 1, 200)},
			failing: 2, since: 2, newest: 3, code: 502},
		{name: "nothing but failures", attempts: []githubapp.Attempt{attempt("c", 3, 401), attempt("b", 2, 401), attempt("a", 1, 502)},
			failing: 3, since: 1, newest: 3, code: 401},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := webhookFacts(tt.attempts, "", nil)
			if w.Failing != tt.failing {
				t.Fatalf("%d failing, want %d", w.Failing, tt.failing)
			}
			if tt.failing == 0 {
				if !w.FailingSince.IsZero() || w.FailingNewest != (status.Delivery{}) {
					t.Errorf("none failing, yet since %v, newest %+v", w.FailingSince, w.FailingNewest)
				}
				return
			}
			if want := t0.Add(time.Duration(tt.since) * time.Minute); !w.FailingSince.Equal(want) {
				t.Errorf("since %v, want %v", w.FailingSince, want)
			}
			want := status.Delivery{At: t0.Add(time.Duration(tt.newest) * time.Minute), Event: "pull_request", Action: "opened",
				Outcome: http.StatusText(tt.code), Code: tt.code}
			if w.FailingNewest != want {
				t.Errorf("newest %+v, want %+v", w.FailingNewest, want)
			}
		})
	}
}

// Only an accepted webhook of a kind that PullCue uses proves that webhooks work.
func TestWebhookFactsProven(t *testing.T) {
	attempt := func(guid, event string, code int) githubapp.Attempt {
		outcome := "OK"
		if code != http.StatusOK {
			outcome = http.StatusText(code)
		}
		event, action, _ := strings.Cut(event, ".")
		return githubapp.Attempt{GUID: guid, Status: outcome, StatusCode: code, Event: event, Action: action}
	}
	tests := []struct {
		name string
		// attempts are newest first, as GitHub lists them.
		attempts []githubapp.Attempt
		want     bool
	}{
		{"an empty log", nil, false},
		{"an accepted ping", []githubapp.Attempt{attempt("a", "ping", 200)}, false},
		{"an accepted event PullCue does not use", []githubapp.Attempt{attempt("a", "push", 200)}, false},
		{"one that failed", []githubapp.Attempt{attempt("a", "pull_request", 502)}, false},
		{"one answered 400", []githubapp.Attempt{attempt("a", "pull_request", 400)}, false},
		{"one accepted", []githubapp.Attempt{attempt("a", "pull_request", 200)}, true},
		// PullCue does nothing with these two, and they prove the endpoint all the same.
		{"a check that started, accepted", []githubapp.Attempt{attempt("a", "check_run.created", 200)}, true},
		{"a check that started, failed", []githubapp.Attempt{attempt("a", "check_run.created", 502)}, false},
		{"one accepted, below a failure and a ping", []githubapp.Attempt{
			attempt("c", "ping", 200), attempt("b", "pull_request", 502), attempt("a", "check_run", 200)}, true},
		{"one sent again and accepted", []githubapp.Attempt{attempt("a", "pull_request", 200), attempt("a", "pull_request", 502)}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if w := webhookFacts(tt.attempts, "", nil); w.Proven != tt.want {
				t.Errorf("proven %v, want %v", w.Proven, tt.want)
			}
		})
	}
}

// The page learns of the first start from the catch-up record, and which
// webhooks PullCue asks for again after it.
func TestFirstStartFacts(t *testing.T) {
	first := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	gh, slack := statusStandIns(t, workspaceAuth, http.StatusOK)
	a := statusApp(t, gh, slack)
	if err := a.Records.PutCatchUp(t.Context(), records.CatchUp{ReadTo: first, FinishedAt: first, FirstStart: first, SetupPending: true}); err != nil {
		t.Fatal(err)
	}
	if got, want := a.readFacts(t.Context(), false).FirstStart, (status.FirstStart{At: first, SetupPending: true}); got != want {
		t.Errorf("%+v, want %+v", got, want)
	}
	for _, tt := range []struct {
		event, action string
		want          bool
	}{
		{"installation", "created", true}, {"installation", "deleted", false},
		{"installation_repositories", "added", true}, {"installation_repositories", "removed", false},
		{"pull_request", "opened", false}, {"ping", "", false},
	} {
		w := webhookFacts([]githubapp.Attempt{{ID: 1, GUID: "a", Event: tt.event, Action: tt.action, DeliveredAt: first, StatusCode: 503}}, "", nil)
		if w.Newest.AskedAfterSetup != tt.want {
			t.Errorf("%s.%s: %+v", tt.event, tt.action, w.Newest)
		}
	}
}

// status uses no other PullCue package, so what it says of the rounds is held to their
// interval here.
func TestRoundEvery(t *testing.T) {
	if status.RoundEvery != poll.Interval {
		t.Errorf("RoundEvery = %v, want the interval of the rounds, %v", status.RoundEvery, poll.Interval)
	}
}

// A problem is told of by the second check after the one that found it. The
// wait is half an interval short of that, so that the check is never a hair
// too early. A webhook that failed again stays the newest until PullCue next asks
// for one, so failing webhooks wait for that and half a check's interval.
func TestWaits(t *testing.T) {
	if want := alerts.Interval * 3 / 2; status.UsualWait != want {
		t.Errorf("UsualWait = %v, want %v", status.UsualWait, want)
	}
	if want := catchup.Interval + alerts.Interval/2; status.WebhooksWait != want {
		t.Errorf("WebhooksWait = %v, want %v", status.WebhooksWait, want)
	}
}

// Failures are lasting once a webhook was sent again and failed again, or
// when nothing on a page that is not the log's last was accepted.
func TestWebhookFactsLasting(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	// attempt is one made the given number of minutes after t0.
	attempt := func(guid, event string, minutes, code int) githubapp.Attempt {
		outcome := "OK"
		if code != http.StatusOK {
			outcome = http.StatusText(code)
		}
		return githubapp.Attempt{GUID: guid, DeliveredAt: t0.Add(time.Duration(minutes) * time.Minute), Status: outcome, StatusCode: code, Event: event}
	}
	again := func(a githubapp.Attempt) githubapp.Attempt {
		a.Redelivery = true
		return a
	}
	// Setup mode answers the installation webhook 503.
	setup := attempt("setup", "installation", 0, 503)
	full := make([]githubapp.Attempt, 100)
	for i := range full {
		full[i] = attempt(fmt.Sprintf("g%d", i), "pull_request", 200-i, 502)
	}
	tests := []struct {
		name string
		// attempts are newest first, as GitHub lists them.
		attempts []githubapp.Attempt
		next     string
		failing  int
		lasting  bool
	}{
		{"a fresh install", []githubapp.Attempt{setup}, "", 1, false},
		{"a fresh install, and one missed later", []githubapp.Attempt{attempt("a", "pull_request", 60, 502), setup}, "", 2, false},
		{"missed while stopped", []githubapp.Attempt{attempt("b", "pull_request", 170, 502), attempt("a", "pull_request", 10, 502), attempt("ok", "pull_request", 0, 200)}, "", 2, false},
		{"sent again and failed", []githubapp.Attempt{again(attempt("a", "pull_request", 15, 502)), attempt("a", "pull_request", 1, 502), attempt("ok", "pull_request", 0, 200)}, "", 1, true},
		{"sent again and failed, with a newer failure", []githubapp.Attempt{attempt("b", "pull_request", 16, 502), again(attempt("a", "pull_request", 15, 502)), attempt("a", "pull_request", 1, 502)}, "", 2, true},
		{"sent again and failed, its first attempt off the page", []githubapp.Attempt{again(attempt("a", "pull_request", 15, 502)), attempt("ok", "pull_request", 14, 200)}, "more", 0, false},
		{"the same, with nothing accepted on the page", []githubapp.Attempt{again(attempt("a", "pull_request", 15, 502))}, "", 1, true},
		{"one that always fails, with others accepted since", []githubapp.Attempt{
			again(attempt("x", "pull_request", 31, 500)), attempt("b", "pull_request", 20, 200), again(attempt("x", "pull_request", 16, 500)),
			attempt("a", "pull_request", 10, 200), attempt("x", "pull_request", 1, 500)}, "", 0, false},
		{"one that always fails, with another missed since the last accepted", []githubapp.Attempt{
			again(attempt("x", "pull_request", 31, 500)), attempt("b", "pull_request", 25, 502), attempt("a", "pull_request", 20, 200), attempt("x", "pull_request", 1, 500)}, "", 1, false},
		{"one that always fails, with nothing accepted since", []githubapp.Attempt{
			again(attempt("x", "pull_request", 31, 500)), again(attempt("x", "pull_request", 16, 500)), attempt("x", "pull_request", 1, 500), attempt("ok", "pull_request", 0, 200)}, "", 1, true},
		{"an outage after others were accepted", []githubapp.Attempt{
			again(attempt("b", "pull_request", 17, 502)), again(attempt("a", "pull_request", 16, 502)), attempt("c", "pull_request", 12, 502),
			attempt("b", "pull_request", 6, 502), attempt("a", "pull_request", 5, 502), attempt("ok2", "pull_request", 4, 200), attempt("ok1", "pull_request", 1, 200)}, "more", 3, true},
		{"a fresh install with a wrong secret", []githubapp.Attempt{again(attempt("a", "pull_request", 75, 401)), attempt("a", "pull_request", 60, 401), setup}, "", 2, true},
		{"sent again and accepted", []githubapp.Attempt{again(attempt("a", "pull_request", 15, 200)), attempt("a", "pull_request", 1, 502)}, "", 0, false},
		{"one missed since another was sent again and accepted", []githubapp.Attempt{attempt("b", "pull_request", 16, 502), again(attempt("a", "pull_request", 15, 200)), attempt("a", "pull_request", 1, 502)}, "more", 1, false},
		{"one missed since another was sent again and failed, then accepted", []githubapp.Attempt{
			attempt("b", "pull_request", 31, 502), again(attempt("a", "pull_request", 30, 200)), again(attempt("a", "pull_request", 15, 502)), attempt("a", "pull_request", 1, 502)}, "", 1, false},
		{"a failed ping sent again by hand", []githubapp.Attempt{again(attempt("p", "ping", 15, 502)), attempt("a", "pull_request", 1, 502)}, "", 1, false},
		{"a page of failures, with more after it", full, "more", 100, true},
		{"a page of failures, the whole log", full, "", 100, false},
		{"a page with nothing that is asked for again, with more after it", []githubapp.Attempt{attempt("p", "ping", 1, 502)}, "more", 0, false},
		{"sent again for a day", []githubapp.Attempt{again(attempt("a", "pull_request", 24*60, 502)), again(attempt("a", "pull_request", 15, 502)), attempt("a", "pull_request", 1, 502)}, "", 1, true},
		{"sent again for a day, then another accepted", []githubapp.Attempt{attempt("b", "pull_request", 25*60, 200), again(attempt("a", "pull_request", 24*60, 502)), attempt("a", "pull_request", 1, 502)}, "", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if w := webhookFacts(tt.attempts, tt.next, nil); w.Failing != tt.failing || w.Lasting != tt.lasting {
				t.Errorf("%d failing, lasting %v; want %d, %v", w.Failing, w.Lasting, tt.failing, tt.lasting)
			}
		})
	}
}

// This copy's name is the hostname.
func TestCopyName(t *testing.T) {
	want, err := os.Hostname()
	if err != nil || want == "" {
		want = "unknown"
	}
	gh, slack := statusStandIns(t, workspaceAuth, http.StatusOK)
	if c := statusApp(t, gh, slack).Status.ThisCopy(); c.Name != want || c.Version != "1.2.3-test" {
		t.Errorf("name %q and version %q, want %q and 1.2.3-test", c.Name, c.Version, want)
	}
}

// The installations PullCue ignores are named apart from those it serves.
func TestGitHubFactsIgnored(t *testing.T) {
	_, inst := githubFacts(githubapp.AppCheck{
		Installations: []githubapp.InstallationCheck{{Installation: githubapp.Installation{Account: githubapp.Account{Login: "pullcue"}}, Repositories: 2}},
		Ignored:       []githubapp.Installation{{Account: githubapp.Account{Login: "stranger"}}, {Account: githubapp.Account{Slug: "an-enterprise"}}},
	}, "https://github.example.com/")
	if len(inst.List) != 1 || inst.List[0].Account != "pullcue" || !slices.Equal(inst.Ignored, []string{"stranger", "an-enterprise"}) || inst.Host != "github.example.com" {
		t.Errorf("%+v", inst)
	}
}

// When the registration could not be read, the installations are not listed
// and say why. GitHub refusing the credentials is told from any other
// failure.
func TestGitHubFactsUnread(t *testing.T) {
	tests := []struct {
		name               string
		err                error
		refused, noSuchApp bool
	}{
		{"the key is not the app's", &githubapp.Error{Status: http.StatusUnauthorized}, true, false},
		{"no such app", &githubapp.Error{Status: http.StatusNotFound}, true, true},
		{"GitHub failing", &githubapp.Error{Status: http.StatusBadGateway}, false, false},
		{"GitHub not reached", errors.New("connection refused"), false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, inst := githubFacts(githubapp.AppCheck{Err: tt.err}, "")
			if app.Err == nil || inst.Err == nil || !strings.Contains(inst.Err.Error(), "the GitHub App itself could not be read") {
				t.Errorf("app %+v, installations %+v", app, inst)
			}
			if app.Refused != tt.refused || app.NoSuchApp != tt.noSuchApp {
				t.Errorf("refused %v, no such app %v", app.Refused, app.NoSuchApp)
			}
		})
	}
}

func TestQueueFacts(t *testing.T) {
	at := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	got := queueFacts(queue.Snapshot{At: at, Entries: 14, Destinations: 6, Oldest: at.Add(-time.Hour), Held: 9, HeldUntil: at.Add(time.Minute),
		Services: []queue.Service{
			{Delivery: SlackDelivery, Failing: at.Add(-time.Minute), Answer: "HTTP 503 to chat.postMessage", Diagnosis: "Slack cannot be reached", Refused: 2, Expired: 1},
			{Delivery: "other", Refused: 3, Expired: 4},
		}})
	want := status.Queue{ReadAt: at, Waiting: 14, Destinations: 6, Oldest: at.Add(-time.Hour), Held: 9, HeldUntil: at.Add(time.Minute),
		Troubles: []status.Trouble{{Service: "Slack", Since: at.Add(-time.Minute), Answer: "HTTP 503 to chat.postMessage", Diagnosis: "Slack cannot be reached"}},
		Refused:  5, Expired: 5}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%+v\nwant\n%+v", got, want)
	}
}

// failingList is a store that cannot list records while it is locked.
type failingList struct {
	store.Store
	locked bool
}

func (f *failingList) List(ctx context.Context, prefix string) ([]store.Record, error) {
	if f.locked {
		return nil, errors.New("locked")
	}
	return f.Store.List(ctx, prefix)
}

// The page says of each account how far the rounds have got: when the last one finished,
// that GitHub limits them, that the installation is suspended and since when a pull request
// fails.
func TestRoundFacts(t *testing.T) {
	suspended := `,"suspended_at":"2026-12-01T10:00:00Z"`
	gh := ownedAppOn(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app":
			_, _ = io.WriteString(w, `{"slug":"pullcue","owner":`+enterpriseOwner+`}`)
		case "/app/installations":
			_, _ = io.WriteString(w, `[`+installJSON(7, accountJSON(1, "acme"))+`,`+installJSON(8, accountJSON(2, "beta"))+`,{"id":9,"account":`+accountJSON(3, "gone")+suspended+`},`+installJSON(91, accountJSON(4, "just"))+`]`)
		case "/app/installations/7/access_tokens", "/app/installations/8/access_tokens":
			_, _ = io.WriteString(w, `{"token":"t","expires_at":"2099-01-01T00:00:00Z"}`)
		case "/app/installations/91/access_tokens":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"This installation has been suspended"}`)
		case "/installation/repositories":
			_, _ = io.WriteString(w, `{"total_count":0,"repositories":[]}`)
		case "/graphql":
			_, _ = io.WriteString(w, `{"data":{"search":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	_, slack := statusStandIns(t, workspaceAuth, http.StatusOK)
	a := statusApp(t, gh, slack)
	if got := a.roundFacts(t.Context()); !reflect.DeepEqual(got, status.Rounds{}) {
		t.Errorf("before the first round: %+v", got)
	}
	since := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	wantBehind := func(when string, want bool) {
		t.Helper()
		if behind, err := a.Worker.Behind(t.Context(), since); err != nil || behind != want {
			t.Errorf("%s the worker takes it that PullCue is behind: %v, %v; want %v", when, behind, err, want)
		}
	}
	wantBehind("before the first round", true)
	before := time.Now()
	if err := a.Poller.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantBehind("after it", false)

	rounds, _, err := a.Records.Rounds(t.Context())
	if err != nil || len(rounds) != 4 {
		t.Fatalf("the rounds are %+v, %v", rounds, err)
	}
	later := rounds[0].BeganAt.Add(5 * time.Minute)
	claim, claimed, err := a.Records.ClaimRound(t.Context(), rounds[0], "b", later)
	if err != nil || !claimed {
		t.Fatalf("not claimed: %v", err)
	}
	claim.Failing = []records.FailingPR{{Repository: 1, Name: "acme/api", Number: 5, Since: since.Add(time.Hour), Fails: 1}, {Repository: 1, Name: "acme/api", Number: 6, Since: since, Fails: 13}}
	later = later.Add(time.Second)
	if err := a.Records.EndRound(t.Context(), claim, true, later); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(30 * time.Minute)
	a.GitHub.ObserveLimit(githubapp.Limit{Installation: 8, Resource: "graphql", Remaining: 1, Total: 5000, Reset: until})
	// Two were sent because of what a round found.
	for _, e := range []struct{ guid, outcome string }{{"", "told"}, {"", "told"}, {"", "not_told"}, {"", "refused"}, {"guid-1", "told"}} {
		a.Worker.Count(records.Entry{Event: records.EventMerged, GitHubDelivery: e.guid}, e.outcome)
	}

	got := a.roundFacts(t.Context())
	if got.Err != nil || !got.Listed || got.Told != 2 || len(got.Accounts) != 4 {
		t.Fatalf("got %+v", got)
	}
	acme, beta, gone := got.Accounts[0], got.Accounts[1], got.Accounts[2]
	if want := (status.Account{Login: "acme", Since: acme.Since, Failing: 2, FailingSince: since}); !acme.Since.Equal(later) || acme != want {
		t.Errorf("got %+v, want %+v", acme, want)
	}
	if beta.Login != "beta" || beta.NotYet || beta.Since.Before(before.Truncate(time.Second)) || !beta.HeldUntil.Equal(until) || beta.Suspended {
		t.Errorf("got %+v, want a round that finished, and a wait until %v", beta, until)
	}
	if gone.Login != "gone" || !gone.NotYet || !gone.Suspended || !gone.HeldUntil.IsZero() {
		t.Errorf("got %+v, want a suspended account", gone)
	}
	// Suspended since the installations were listed. That is no limit on calls.
	if just := got.Accounts[3]; just.Login != "just" || !just.NotYet || just.Suspended || !just.HeldUntil.IsZero() {
		t.Errorf("got %+v, want an account that PullCue has not asked about, and no wait", just)
	}
	if body := getStatus(t, a); !strings.Contains(body, "PullCue does not ask about gone, because the installation there is suspended.") ||
		!strings.Contains(body, "Since it started, PullCue has sent 2 notifications because of what it found this way.") {
		t.Errorf("the page does not say how the rounds stand:\n%s", body)
	}

	// The suspension ends. The next round there can begin 4 minutes after the last.
	suspended = ""
	before = time.Now()
	if err := a.Poller.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := a.roundFacts(t.Context()).Accounts[2]; got.Suspended || !got.NotYet || got.Resumed.Before(before) || !got.Since.Equal(gone.Since) {
		t.Errorf("got %+v, want an account whose suspension ended at %v, and the rest as before", got, before)
	}

	broken := &failingList{Store: a.Store}
	a.Poller = poll.NewPoller(poll.Deps{Records: records.New(broken), GitHub: installations{gh}, Passes: a.Passes, Allowances: poll.NewAllowances(), Now: time.Now, Log: quietLog()})
	if err := a.Poller.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	broken.locked = true
	if got := a.roundFacts(t.Context()); got.Err == nil || len(got.Accounts) != 0 {
		t.Errorf("with a store that fails: %+v", got)
	}
}
