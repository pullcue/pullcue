package app

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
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
	cfg := config.Config{StoreURL: "mem:"}
	cfg.GitHub.WebhookSecret = config.NewSecret(testSecret)
	cfg.GitHub.ClientSecret = config.NewSecret("test-client-secret")
	a, err := build(t.Context(), cfg, quietLog(), "1.2.3-test", gh, slack)
	if err != nil {
		t.Fatal(err)
	}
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
	a.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/status", nil))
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
		"(pullcue), owned by pullcue.",
		"Its permissions and events are what this release needs.",
		"PullCue accepted 1 of GitHub&#39;s 2 most recent webhooks.",
		"The newest, pull_request.closed at 2026-12-17 09:58:07 UTC, was accepted.",
		"pullcue: 2 repositories.",
		"Workspace install, in the Example workspace, as PullCue.",
		"The last pass finished at 2026-12-17 09:55:00 UTC.",
		"Version 1.2.3-test, started at",
		"Slack socket: connected since",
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
	if body := getStatus(t, a); !strings.Contains(body, "Slack socket: not connected since") {
		t.Errorf("after the socket lost its connection:\n%s", body)
	}

	// The page is only read.
	w := httptest.NewRecorder()
	a.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/status", nil))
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
		`<p class="problem">Could not be read: `,
		"pullcue: 2 repositories.",
		"Workspace install, in the Example workspace, as PullCue.",
		"The last pass finished at",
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
	for _, want := range []string{"Org-level install, as PullCue.", "Added to 2 workspaces: Alpha, Beta."} {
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

// The installations PullCue ignores are named apart from those it serves.
func TestGitHubFactsIgnored(t *testing.T) {
	_, inst := githubFacts(githubapp.AppCheck{
		Installations: []githubapp.InstallationCheck{{Installation: githubapp.Installation{Account: githubapp.Account{Login: "pullcue"}}, Repositories: 2}},
		Ignored:       []githubapp.Installation{{Account: githubapp.Account{Login: "stranger"}}},
	}, "")
	if len(inst.List) != 1 || inst.List[0].Account != "pullcue" || !slices.Equal(inst.Ignored, []string{"stranger"}) {
		t.Errorf("%+v", inst)
	}
}

// When GitHub refuses the app's credentials, the installations are not
// listed and say why.
func TestGitHubFactsRefused(t *testing.T) {
	refused := &githubapp.Error{Status: http.StatusUnauthorized}
	app, inst := githubFacts(githubapp.AppCheck{Err: refused}, "")
	if app.Err == nil || inst.Err == nil || !strings.Contains(inst.Err.Error(), "registration could not be read") {
		t.Errorf("app %+v, installations %+v", app, inst)
	}
}
