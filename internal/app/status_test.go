package app

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/catchup"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/status"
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

// The failing webhooks are those from the newest back to the first accepted
// one, without the ones catch-up would not ask for again.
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
		{name: "the newest failing", attempts: []githubapp.Attempt{attempt("c", 3, 503), attempt("b", 2, 200), attempt("a", 1, 502)},
			failing: 1, since: 3, newest: 3, code: 503},
		{name: "a failure later redelivered and accepted", attempts: []githubapp.Attempt{attempt("a", 3, 200), attempt("b", 2, 200), attempt("a", 1, 502)}},
		{name: "failures since one that was redelivered and accepted",
			attempts: []githubapp.Attempt{attempt("c", 4, 502), attempt("a", 3, 200), attempt("b", 2, 502), attempt("a", 1, 502)},
			failing:  1, since: 4, newest: 4, code: 502},
		{name: "a redelivery that failed too counts from the first attempt",
			attempts: []githubapp.Attempt{attempt("b", 5, 500), attempt("c", 4, 502), attempt("b", 2, 502), attempt("a", 1, 200)},
			failing:  2, since: 2, newest: 5, code: 500},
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

// status uses no other PullCue package, so its limit is held to catch-up's
// interval here.
func TestCatchUpStale(t *testing.T) {
	if status.CatchUpStale != 4*catchup.Interval {
		t.Errorf("CatchUpStale = %v, want four intervals of %v", status.CatchUpStale, catchup.Interval)
	}
}

func TestCopyName(t *testing.T) {
	want, err := os.Hostname()
	if err != nil || want == "" {
		want = "unknown"
	}
	if got := copyName(); got != want {
		t.Errorf("copyName() = %q, want %q", got, want)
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
			if app.Err == nil || inst.Err == nil || !strings.Contains(inst.Err.Error(), "registration could not be read") {
				t.Errorf("app %+v, installations %+v", app, inst)
			}
			if app.Refused != tt.refused || app.NoSuchApp != tt.noSuchApp {
				t.Errorf("refused %v, no such app %v", app.Refused, app.NoSuchApp)
			}
		})
	}
}
