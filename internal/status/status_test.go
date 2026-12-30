// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package status

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/legal"
)

func TestHealthz(t *testing.T) {
	w := httptest.NewRecorder()
	Healthz(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK {
		t.Errorf("status = %d", w.Code)
	}
}

var (
	started = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	drawn   = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
)

// healthy are the facts of a deployment with nothing wrong.
func healthy() Facts {
	return Facts{
		App:           App{Name: "PullCue acme", Slug: "pullcue-acme", Owner: "acme"},
		Installations: Installations{List: []Installation{{Account: "acme", Repositories: 12}, {Account: "octocat", Repositories: 1}}},
		Webhooks: Webhooks{Sent: 5, Accepted: 4, Proven: true, Newest: Delivery{
			At: time.Date(2026, 12, 17, 9, 58, 7, 0, time.UTC), Event: "pull_request", Action: "closed", Accepted: true, Outcome: "OK", Code: 200}},
		Slack: Slack{Workspace: "Example", Bot: "PullCue"},
		Queue: Queue{ReadAt: drawn.Add(-10 * time.Second)},
		Rounds: Rounds{Listed: true, Accounts: []Account{
			{Login: "acme", Since: drawn.Add(-2 * time.Minute)}, {Login: "octocat", Since: drawn.Add(-3 * time.Minute)}}},
		Access: Access{LocalAddr: "127.0.0.1:8081", Loopback: true, URL: "https://pullcue.example.com/status"},
	}
}

// draw serves the page for the facts, with the socket reported as in
// socket (none, true, or false after true), and returns the response.
func draw(t *testing.T, f Facts, socket ...bool) *httptest.ResponseRecorder {
	t.Helper()
	now := started
	s := New(func(context.Context) Facts { return f }, func() time.Time { return now }, "1.2.3", "pullcue-0")
	for _, c := range socket {
		now = now.Add(time.Minute)
		s.SetSocket(c)
	}
	now = drawn
	w := httptest.NewRecorder()
	s.Page(w, httptest.NewRequest(http.MethodGet, Path, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	return w
}

// sectionOf returns the HTML of the page's row with the name.
func sectionOf(t *testing.T, body, name string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, `<th scope="row">`+name+"</th>")
	if !ok {
		t.Fatalf("no row %q in\n%s", name, body)
	}
	s, _, _ := strings.Cut(rest, "</tr>")
	return s
}

// summary returns the summary at the top of the page, without its links.
func summary(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`<p class="summary (?:ok|bad)">(.*?)</p>`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no summary in\n%s", body)
	}
	return regexp.MustCompile("<[^>]*>").ReplaceAllString(m[1], "")
}

// problems are the problem lines of a section.
func problems(section string) []string {
	var p []string
	for _, part := range strings.Split(section, `<p class="problem">`)[1:] {
		text, _, _ := strings.Cut(part, "</p>")
		p = append(p, text)
	}
	return p
}

func expectIn(t *testing.T, where, html string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(html, w) {
			t.Errorf("%s lacks %q:\n%s", where, w, html)
		}
	}
}

func TestHealthyPage(t *testing.T) {
	w := draw(t, healthy(), true)
	body := w.Body.String()
	for header, want := range map[string]string{
		"Content-Type":            "text/html; charset=utf-8",
		"Cache-Control":           "no-store",
		"Referrer-Policy":         "no-referrer",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'",
	} {
		if got := w.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if strings.Contains(body, `class="problem"`) {
		t.Errorf("a healthy page shows a problem:\n%s", body)
	}
	if got := summary(t, body); got != "Everything is working." {
		t.Errorf("the summary is %q", got)
	}
	if strings.Contains(body, "✗") {
		t.Errorf("a healthy page marks a row as a problem:\n%s", body)
	}
	expectIn(t, "the page", body, "<footer>"+string(legal.HTML)+"</footer>")
	expectIn(t, "the page", body, "Checked at 2026-12-17 10:00:00 UTC. Reload the page to check again.",
		"<h2>GitHub</h2>", "<h2>Slack</h2>", "<h2>PullCue</h2>", "If you run several copies of PullCue")
	expectIn(t, "GitHub App", sectionOf(t, body, "GitHub App"),
		"<p>PullCue acme, owned by acme. It has every permission and event that this version of PullCue needs.</p>")
	expectIn(t, "Webhooks", sectionOf(t, body, "Webhooks"),
		"<p>PullCue accepted 4 of the last 5 webhooks that GitHub sent. The latest, <code>pull_request.closed</code>, arrived at 2026-12-17 09:58:07 UTC.</p>")
	expectIn(t, "Installed on", sectionOf(t, body, "Installed on"),
		"<p>github.com/acme, with access to 12 repositories.</p>", "<p>github.com/octocat, with access to 1 repository.</p>")
	expectIn(t, "Slack App", sectionOf(t, body, "Slack App"), "<p>Installed in the Example workspace. It posts as PullCue.</p>")
	expectIn(t, "Notifications", sectionOf(t, body, "Notifications"), "<p>No notifications are waiting to be sent.</p>")
	expectIn(t, "Missed webhooks", sectionOf(t, body, "Missed webhooks"),
		"<p>Every 5 minutes PullCue asks GitHub which pull requests changed, to find what a missed webhook would have told it. Of the accounts that it asks about, the one finished longest ago was finished at 2026-12-17 09:57:00 UTC.</p>")
	expectIn(t, "Connection to Slack", sectionOf(t, body, "Connection to Slack"), "<p>Connected since 2026-12-17 09:01:00 UTC.</p>")
	expectIn(t, "Version", sectionOf(t, body, "Version"), "<p>1.2.3, running since 2026-12-17 09:00:00 UTC.</p>")
}

// The rows are drawn in three tables, in this order.
func TestRows(t *testing.T) {
	body := draw(t, healthy(), true).Body.String()
	var names []string
	for _, m := range regexp.MustCompile(`<h2>(.*?)</h2>|<th scope="row">(.*?)</th>`).FindAllStringSubmatch(body, -1) {
		names = append(names, m[1]+m[2])
	}
	want := []string{"GitHub", "GitHub App", "Installed on", "Webhooks", "Missed webhooks",
		"Slack", "Slack App", "Connection to Slack", "Notifications", "Alerts",
		"PullCue", "Version", "This page"}
	if !slices.Equal(names, want) {
		t.Errorf("the page draws %q, want %q", names, want)
	}
}

// The summary names each row with a problem, once, and links to it. A row
// that is turned off is not a problem.
func TestSummary(t *testing.T) {
	f := healthy()
	f.Webhooks = Webhooks{}
	body := draw(t, f, true).Body.String()
	if got := summary(t, body); got != "1 thing needs attention: Webhooks." {
		t.Errorf("one problem: the summary is %q", got)
	}
	expectIn(t, "the page", body, `<a href="#webhooks">Webhooks</a>`, `<tr id="webhooks" class="bad">`, "<span class=\"hide\">Problem</span>")
	expectIn(t, "Alerts", body, `<tr id="alerts">`, "<span class=\"hide\">Off</span>")

	f.App.Differences = []string{"one", "two"}
	if got := summary(t, draw(t, f, true).Body.String()); got != "2 things need attention: GitHub App and Webhooks." {
		t.Errorf("two problems: the summary is %q", got)
	}
	if got := summary(t, draw(t, f).Body.String()); got != "3 things need attention: GitHub App, Webhooks and Connection to Slack." {
		t.Errorf("three problems: the summary is %q", got)
	}
}

// Text between backticks is drawn as code, and everything is escaped.
func TestRich(t *testing.T) {
	for text, want := range map[string]string{
		"plain <b>":           "plain &lt;b&gt;",
		"the event `a.b`.":    "the event <code>a.b</code>.",
		"`<x>` and `y`":       "<code>&lt;x&gt;</code> and <code>y</code>",
		"one ` alone":         "one ` alone",
		"`a` and one ` alone": "<code>a</code> and one ` alone",
	} {
		if got := string(rich(text)); got != want {
			t.Errorf("rich(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestDifferences(t *testing.T) {
	f := healthy()
	f.App.Differences = []string{
		"this version of PullCue needs read access to checks, and the GitHub App has none",
		"this version of PullCue needs the event workflow_run, and the GitHub App is not subscribed to it",
	}
	sec := sectionOf(t, draw(t, f, true).Body.String(), "GitHub App")
	got := problems(sec)
	want := []string{
		"This version of PullCue needs read access to checks, and the GitHub App has none.",
		"This version of PullCue needs the event workflow_run, and the GitHub App is not subscribed to it.",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("problems %q, want %q", got, want)
	}
	expectIn(t, "GitHub App", sec, "<p>PullCue acme, owned by acme.</p>")
	if strings.Contains(sec, "It has every permission") {
		t.Errorf("the row still says the registration is right:\n%s", sec)
	}
}

// More permissions than PullCue needs are a problem of the GitHub App's row,
// which still says that it has every one it needs.
func TestExcess(t *testing.T) {
	f := healthy()
	f.App.Excess = []string{"The GitHub App has more permissions than PullCue needs.", "Take them away."}
	body := draw(t, f, true).Body.String()
	if got := summary(t, body); got != "1 thing needs attention: GitHub App." {
		t.Errorf("the summary is %q", got)
	}
	sec := sectionOf(t, body, "GitHub App")
	if p := problems(sec); !slices.Equal(p, f.App.Excess) {
		t.Errorf("problems %q", p)
	}
	expectIn(t, "GitHub App", sec, "It has every permission")
}

// That the app is public is a problem of the GitHub App's row, with what to
// do about it.
func TestPublic(t *testing.T) {
	f := healthy()
	f.App.Public = []string{"The GitHub App is public.", "Make it private."}
	body := draw(t, f, true).Body.String()
	if got := summary(t, body); got != "1 thing needs attention: GitHub App." {
		t.Errorf("the summary is %q", got)
	}
	if p := problems(sectionOf(t, body, "GitHub App")); !slices.Equal(p, f.App.Public) {
		t.Errorf("problems %q", p)
	}

	f = healthy()
	f.App.PublicErr = errors.New("rate limited")
	sec := sectionOf(t, draw(t, f, true).Body.String(), "GitHub App")
	expectIn(t, "not checked", sec, "<p>PullCue could not check whether the GitHub App is public: rate limited</p>")
}

func TestInstallations(t *testing.T) {
	f := healthy()
	f.Installations.List = nil
	expectIn(t, "no installations", sectionOf(t, draw(t, f, true).Body.String(), "Installed on"),
		`<p class="problem">The GitHub App is not installed anywhere. Open it on GitHub and choose Install App.</p>`)

	f.Installations.List = []Installation{
		{Account: "acme", Repositories: 3},
		{Account: "suspended-org", Suspended: true},
		{Account: "empty-org"},
		{Account: "slow-org", RepositoriesErr: errors.New("GitHub GET /installation/repositories: 502")},
	}
	f.Installations.Host = "github.example.com"
	sec := sectionOf(t, draw(t, f, true).Body.String(), "Installed on")
	expectIn(t, "installations", sec, "<p>github.example.com/acme, with access to 3 repositories.</p>")
	want := []string{
		"The installation on github.example.com/suspended-org is suspended, so GitHub sends PullCue nothing from it.",
		"github.example.com/empty-org, with access to no repositories. Choose some in the installation&#39;s settings on GitHub.",
		"github.example.com/slow-org. PullCue could not count its repositories: GitHub GET /installation/repositories: 502",
	}
	if p := problems(sec); !slices.Equal(p, want) {
		t.Errorf("problems %q, want %q", p, want)
	}
}

// Installations on other accounts than the app's owner are a problem, with
// the first few named.
func TestIgnoredInstallations(t *testing.T) {
	f := healthy()
	f.Installations.List = []Installation{{Account: "acme", Repositories: 3}}
	f.Installations.Ignored = []string{"stranger", "someone"}
	sec := sectionOf(t, draw(t, f, true).Body.String(), "Installed on")
	expectIn(t, "ignored", sec, "<p>github.com/acme, with access to 3 repositories.</p>",
		`<p class="problem">The GitHub App is installed on these accounts, which do not own it: stranger, someone. PullCue tries every 5 minutes to uninstall itself from them. If it fails, the log says why.</p>`)

	f.Installations.List = nil
	for len(f.Installations.Ignored) < ignoredShown+2 {
		f.Installations.Ignored = append(f.Installations.Ignored, "more")
	}
	sec = sectionOf(t, draw(t, f, true).Body.String(), "Installed on")
	expectIn(t, "only ignored", sec, "not installed on the account that owns it", "more and 2 more. PullCue tries every 5 minutes")
}

func TestWebhooks(t *testing.T) {
	tests := []struct {
		name     string
		webhooks Webhooks
		lines    []string
		problems []string
	}{
		{"failed newest",
			Webhooks{Sent: 3, Accepted: 2, Newest: Delivery{At: drawn, Event: "pull_request", Action: "opened", Outcome: "Service Unavailable", Code: 503}},
			[]string{"<p>PullCue accepted 2 of the last 3 webhooks that GitHub sent.</p>"},
			[]string{"The latest attempt, <code>pull_request.opened</code> at 2026-12-17 10:00:00 UTC, failed. GitHub got the answer <code>503 Service Unavailable</code>. " +
				"GitHub reached PullCue&#39;s address, but PullCue did not take the webhook. Check the proxy or load balancer in front of PullCue, and PullCue&#39;s log."}},
		{"no connection",
			Webhooks{Sent: 1, Newest: Delivery{At: drawn, Event: "ping", Outcome: "failed to connect to host"}},
			nil,
			[]string{"PullCue did not accept the last webhook that GitHub sent.",
				"The latest attempt, <code>ping</code> at 2026-12-17 10:00:00 UTC, failed. GitHub got the answer <code>failed to connect to host</code>. " +
					"GitHub cannot reach PullCue. Check DNS, the certificate and the route to <code>/github/webhook</code>."}},
		{"no answer",
			Webhooks{Sent: 4, Newest: Delivery{At: drawn, Event: "ping"}},
			nil,
			[]string{"PullCue accepted none of the last 4 webhooks that GitHub sent.",
				"The latest attempt, <code>ping</code> at 2026-12-17 10:00:00 UTC, failed. GitHub got no answer. " +
					"GitHub cannot reach PullCue. Check DNS, the certificate and the route to <code>/github/webhook</code>."}},
		{"a wrong secret",
			Webhooks{Sent: 2, Accepted: 1, Newest: Delivery{At: drawn, Event: "check_run", Action: "completed", Outcome: "401 ", Code: 401}},
			nil,
			[]string{"The latest attempt, <code>check_run.completed</code> at 2026-12-17 10:00:00 UTC, failed. GitHub got the answer <code>401</code>. " +
				"The webhook secret that PullCue has differs from the one set in the GitHub App."}},
		{"an answer that does not say what is wrong",
			Webhooks{Sent: 2, Accepted: 1, Newest: Delivery{At: drawn, Event: "check_run", Action: "completed", Outcome: "Gone", Code: 410}},
			nil,
			[]string{"The latest attempt, <code>check_run.completed</code> at 2026-12-17 10:00:00 UTC, failed. GitHub got the answer <code>410 Gone</code>."}},
		{"accepted once, and the latest attempt failed",
			Webhooks{Sent: 1, Accepted: 1, Newest: Delivery{At: drawn, Event: "push", Outcome: "Gone", Code: 410}},
			[]string{"<p>PullCue accepted the last webhook that GitHub sent.</p>"},
			[]string{"The latest attempt, <code>push</code> at 2026-12-17 10:00:00 UTC, failed. GitHub got the answer <code>410 Gone</code>."}},
		{"all accepted",
			Webhooks{Sent: 30, Accepted: 30, Newest: Delivery{At: drawn, Event: "push", Accepted: true}},
			[]string{"<p>PullCue accepted all of the last 30 webhooks that GitHub sent. The latest, <code>push</code>, arrived at 2026-12-17 10:00:00 UTC.</p>"},
			nil},
		{"the only one accepted",
			Webhooks{Sent: 1, Accepted: 1, Newest: Delivery{At: drawn, Event: "ping", Accepted: true}},
			[]string{"<p>PullCue accepted the last webhook that GitHub sent. The latest, <code>ping</code>, arrived at 2026-12-17 10:00:00 UTC.</p>"},
			nil},
		{"none sent",
			Webhooks{},
			nil,
			[]string{"GitHub has sent PullCue no webhooks in the last 3 days, which is as far back as its log goes."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			f.Webhooks = tt.webhooks
			sec := sectionOf(t, draw(t, f, true).Body.String(), "Webhooks")
			expectIn(t, "Webhooks", sec, tt.lines...)
			if got := problems(sec); strings.Join(got, "|") != strings.Join(tt.problems, "|") {
				t.Errorf("problems %q, want %q", got, tt.problems)
			}
		})
	}
}

// A webhook that setup mode refused is no problem, and the page
// says what happens to it. Any other failure is judged as ever.
func TestWebhooksDuringSetup(t *testing.T) {
	installed := Delivery{At: drawn.Add(-time.Hour), Event: "installation", Action: "created", Outcome: "Service Unavailable", Code: 503, AskedAfterSetup: true}
	const sent = "GitHub sent the latest webhook, <code>installation.created</code> at 2026-12-17 09:00:00 UTC, while PullCue was being set up, so PullCue did not take it. "
	const ping = "GitHub sent the latest webhook, <code>ping</code> at 2026-12-17 09:00:00 UTC, while PullCue was being set up, so PullCue did not take it. "
	first := installed.At.Add(time.Minute)
	tests := []struct {
		name     string
		newest   Delivery
		accepted int
		first    FirstStart
		want     string
	}{
		{"not yet asked for", installed, 0, FirstStart{At: first, SetupPending: true}, sent + "PullCue will ask GitHub to send it again."},
		{"asked for", installed, 0, FirstStart{At: first}, sent + "PullCue has asked GitHub to send it again."},
		{"a ping", Delivery{At: installed.At, Event: "ping", Code: 503}, 0, FirstStart{At: first, SetupPending: true}, ping + "None has arrived since."},
		{"failed again after the first start", installed, 0, FirstStart{At: installed.At.Add(-time.Minute)}, ""},
		{"an early record, without the first start", installed, 0, FirstStart{}, ""},
		{"an answer that setup mode does not give", Delivery{At: installed.At, Event: "installation", Code: 401}, 0, FirstStart{At: first}, ""},
		{"a new store for a PullCue that was set up before", installed, 1, FirstStart{At: first}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			f.Webhooks = Webhooks{Sent: 2, Accepted: tt.accepted, Failing: 1, FailingNewest: tt.newest, FailingSince: tt.newest.At, Newest: tt.newest}
			f.FirstStart = tt.first
			sec := sectionOf(t, draw(t, f, true).Body.String(), "Webhooks")
			got := problems(sec)
			if tt.want == "" {
				if len(got) == 0 {
					t.Errorf("no problem in %q", sec)
				}
				return
			}
			expectIn(t, "Webhooks", sec, "<p>"+tt.want+"</p>")
			if len(got) != 0 {
				t.Errorf("problems %q, want none", got)
			}
		})
	}
}

// A fact that could not be read says so with the reason, and every other
// fact is still shown.
func TestUnreadable(t *testing.T) {
	err := errors.New("context deadline exceeded")
	tests := []struct {
		section string
		spoil   func(*Facts)
	}{
		{"GitHub App", func(f *Facts) { f.App = App{Err: err} }},
		{"Installed on", func(f *Facts) { f.Installations = Installations{Err: err} }},
		{"Webhooks", func(f *Facts) { f.Webhooks = Webhooks{Err: err} }},
		{"Slack App", func(f *Facts) { f.Slack = Slack{Err: err} }},
		{"Missed webhooks", func(f *Facts) { f.Rounds = Rounds{Err: err} }},
	}
	whole := map[string]string{
		"GitHub App":      "owned by acme.",
		"Installed on":    "github.com/acme, with access to 12 repositories.",
		"Webhooks":        "arrived at",
		"Slack App":       "in the Example workspace",
		"Missed webhooks": "Of the accounts that it asks about, the one finished longest ago was finished at",
	}
	for _, tt := range tests {
		t.Run(tt.section, func(t *testing.T) {
			f := healthy()
			tt.spoil(&f)
			body := draw(t, f, true).Body.String()
			if p := problems(sectionOf(t, body, tt.section)); len(p) != 1 || p[0] != "PullCue could not check this: context deadline exceeded" {
				t.Errorf("problems %q", p)
			}
			for name, want := range whole {
				if name != tt.section {
					expectIn(t, name, sectionOf(t, body, name), want)
				}
			}
			expectIn(t, "Connection to Slack", sectionOf(t, body, "Connection to Slack"), "Connected since")
			if got := summary(t, body); got != "1 thing needs attention: "+tt.section+"." {
				t.Errorf("the summary is %q", got)
			}
		})
	}

	// A refused bot token gives the sentence that says what to do, first.
	f := healthy()
	f.Slack = Slack{Err: errors.New("slack auth.test: invalid_auth"), Reason: "Slack does not recognise this bot token."}
	if p := problems(sectionOf(t, draw(t, f, true).Body.String(), "Slack App")); len(p) != 2 || p[0] != "Slack does not recognise this bot token." ||
		p[1] != "PullCue could not check this: slack auth.test: invalid_auth" {
		t.Errorf("problems %q", p)
	}
}

func TestSocket(t *testing.T) {
	sec := sectionOf(t, draw(t, healthy()).Body.String(), "Connection to Slack")
	if p := problems(sec); len(p) != 1 || p[0] != "Not connected yet. PullCue has just started." {
		t.Errorf("before it reports: %q", p)
	}
	// Connected at 09:01, lost at 09:02, and lost again at 09:03, which
	// keeps the time it was lost first.
	sec = sectionOf(t, draw(t, healthy(), true, false, false).Body.String(), "Connection to Slack")
	if p := problems(sec); len(p) != 1 || p[0] != "Not connected since 2026-12-17 09:02:00 UTC, so <code>/pullcue</code> and the Home tab may not answer. Notifications are still sent. The log says why." {
		t.Errorf("disconnected: %q", p)
	}
	sec = sectionOf(t, draw(t, healthy(), true, false, true).Body.String(), "Connection to Slack")
	expectIn(t, "reconnected", sec, "<p>Connected since 2026-12-17 09:03:00 UTC.</p>")
}

func TestOrgLevelInstall(t *testing.T) {
	org := Slack{OrgLevel: true, Grid: true, Workspace: "ignored", Bot: "PullCue"}
	tests := []struct {
		name       string
		workspaces []string
		err        error
		line       string
		problems   []string
	}{
		{"three workspaces", []string{"Alpha", "Beta", "Gamma"}, nil, "<p>It has been added to 3 workspaces: Alpha, Beta and Gamma.</p>", nil},
		{"one workspace", []string{"Alpha"}, nil, "<p>It has been added to 1 workspace: Alpha.</p>", nil},
		{"no workspace", nil, nil, "",
			[]string{"Nobody can use PullCue yet, because the Slack App has not been added to a workspace. An Org Admin adds it to each workspace that should have it."}},
		{"workspaces unreadable", nil, errors.New("slack auth.teams.list: ratelimited"), "",
			[]string{"PullCue could not check which workspaces the Slack App has been added to: slack auth.teams.list: ratelimited"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			f.Slack = org
			f.Slack.Workspaces, f.Slack.WorkspacesErr = tt.workspaces, tt.err
			sec := sectionOf(t, draw(t, f, true).Body.String(), "Slack App")
			expectIn(t, "Slack App", sec, "<p>Installed for a whole Enterprise Grid organisation. It posts as PullCue.</p>", tt.line)
			if strings.Contains(sec, "ignored") {
				t.Errorf("an org-level install names a workspace:\n%s", sec)
			}
			if got := problems(sec); strings.Join(got, "|") != strings.Join(tt.problems, "|") {
				t.Errorf("problems %q, want %q", got, tt.problems)
			}
		})
	}

	// The install's own problems are shown too, here for one workspace of a
	// Grid organisation.
	f := healthy()
	f.Slack.Grid = true
	f.Slack.Problems = []string{"The bot token lacks the scopes users:read."}
	sec := sectionOf(t, draw(t, f, true).Body.String(), "Slack App")
	expectIn(t, "Slack App", sec, "<p>Installed in the Example workspace, which belongs to an Enterprise Grid organisation. It posts as PullCue.</p>")
	if p := problems(sec); len(p) != 1 || p[0] != f.Slack.Problems[0] {
		t.Errorf("problems %q", p)
	}
}

func TestNotificationsRow(t *testing.T) {
	const none = "No notifications are waiting to be sent."
	read := drawn.Add(-15 * time.Second)
	since := time.Date(2026, 12, 17, 9, 48, 0, 0, time.UTC)
	tests := []struct {
		name string
		q    Queue
		// lines and problems are what the row says.
		lines, problems []string
	}{
		{"nothing waits", Queue{ReadAt: read}, []string{none}, nil},
		{"never read", Queue{}, nil,
			[]string{"PullCue has not been able to read the waiting notifications from its data store since 2026-12-17 09:00:00 UTC. The log says why."}},
		{"unread for too long", Queue{ReadAt: drawn.Add(-2 * time.Minute), Waiting: 3}, nil,
			[]string{"PullCue has not been able to read the waiting notifications from its data store since 2026-12-17 09:58:00 UTC. The log says why."}},
		{"one waits", Queue{ReadAt: read, Waiting: 1, Destinations: 1, Oldest: drawn.Add(-time.Second)},
			[]string{"1 notification is waiting to be sent. It has waited 1 second."}, nil},
		{"held", Queue{ReadAt: read, Waiting: 9, Destinations: 2, Oldest: drawn.Add(-2 * time.Minute), Held: 9, HeldUntil: drawn.Add(8 * time.Minute)},
			[]string{"9 notifications are waiting to be sent, to 2 people or channels. The oldest has waited 2 minutes.",
				"9 late notifications are held back until 2026-12-17 10:08:00 UTC at the latest, while PullCue catches up."}, nil},
		{"one held", Queue{ReadAt: read, Waiting: 2, Destinations: 1, Oldest: drawn.Add(-2 * time.Minute), Held: 1, HeldUntil: drawn.Add(8 * time.Minute)},
			[]string{"2 notifications are waiting to be sent, to 1 person or channel. The oldest has waited 2 minutes.",
				"1 late notification is held back until 2026-12-17 10:08:00 UTC at the latest, while PullCue catches up."}, nil},
		{"Slack is down", Queue{ReadAt: read, Waiting: 14, Destinations: 6, Oldest: drawn.Add(-150 * time.Minute), Refused: 2, Expired: 1,
			Troubles: []Trouble{{Service: "Slack", Since: since, Answer: "HTTP 503 to chat.postMessage", Diagnosis: "Slack answers and takes no messages"}}},
			[]string{"14 notifications are waiting to be sent, to 6 people or channels. The oldest has waited 2 hours.",
				"Since it started, PullCue has dropped 2 notifications that Slack refused and 1 that had waited 24 hours. The log has a line for each."},
			[]string{"PullCue has not been able to send to Slack since 2026-12-17 09:48:00 UTC, and keeps trying. " +
				"Slack&#39;s last answer was <code>HTTP 503 to chat.postMessage</code>. Slack answers and takes no messages."}},
		{"Slack is down, and not asked why", Queue{ReadAt: read, Troubles: []Trouble{{Service: "Slack", Since: since}}},
			[]string{none}, []string{"PullCue has not been able to send to Slack since 2026-12-17 09:48:00 UTC, and keeps trying."}},
		{"one refused", Queue{ReadAt: read, Refused: 1},
			[]string{none, "Since it started, PullCue has dropped 1 notification that Slack refused. The log has a line for each."}, nil},
		{"some expired", Queue{ReadAt: read, Expired: 3},
			[]string{none, "Since it started, PullCue has dropped 3 notifications that had waited 24 hours. The log has a line for each."}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			f.Queue = tt.q
			sec := sectionOf(t, draw(t, f, true).Body.String(), "Notifications")
			var lines []string
			for _, m := range regexp.MustCompile("<p>(.*?)</p>").FindAllStringSubmatch(sec, -1) {
				lines = append(lines, m[1])
			}
			if !slices.Equal(lines, tt.lines) {
				t.Errorf("lines %q, want %q", lines, tt.lines)
			}
			if got := problems(sec); !slices.Equal(got, tt.problems) {
				t.Errorf("problems %q, want %q", got, tt.problems)
			}
		})
	}
}

// TestNotificationsRowAtTheStart covers a copy that has not had the time to
// read the queue.
func TestNotificationsRowAtTheStart(t *testing.T) {
	got := notificationsRow(Queue{}, drawn.Add(-queueStale), drawn).Lines
	want := []line{{Text: "PullCue has just started and has not looked for waiting notifications yet."}}
	if !slices.Equal(got, want) {
		t.Errorf("lines %+v, want %+v", got, want)
	}
}

func TestAlertsRow(t *testing.T) {
	const (
		posted = "PullCue reports problems in the Slack channel <code>#alerts</code>."
		dana   = "PullCue reports problems to the Slack user <code>@dana</code> (<code>U1</code>), in a direct message."
		user   = "PullCue reports problems to the Slack user <code>U1</code>, in a direct message."
	)
	tests := []struct {
		name     string
		to       AlertsTo
		line     string
		problems []string
	}{
		{"off", AlertsTo{}, "Alerts are off. To have problems reported in Slack, set <code>PULLCUE_ALERTS_TO</code> to a channel or a user.", nil},
		{"a user", AlertsTo{UserID: "U1", UserHandle: "@dana", UserKnown: true}, dana, nil},
		{"a user with no name", AlertsTo{UserID: "U1", UserHandle: "U1", UserKnown: true}, user, nil},
		{"a deactivated user", AlertsTo{UserID: "U1", UserHandle: "@dana", UserKnown: true, UserDeactivated: true}, dana,
			[]string{"That user&#39;s Slack account has been deactivated, so the alerts reach nobody. Set <code>PULLCUE_ALERTS_TO</code> to a channel or to another user, and restart PullCue."}},
		{"a user Slack does not know", AlertsTo{UserID: "U1"}, user,
			[]string{"Slack does not show PullCue a user with that ID, so the alerts may reach nobody. Check <code>PULLCUE_ALERTS_TO</code>."}},
		{"a user Slack does not say it of", AlertsTo{UserID: "U1", Err: errors.New("ratelimited")}, user,
			[]string{"PullCue could not check that user: ratelimited"}},
		{"a channel", AlertsTo{ChannelID: "C1", ChannelName: "alerts", InChannel: true}, posted, nil},
		{"a channel the bot is not in", AlertsTo{ChannelID: "C1", ChannelName: "alerts"}, posted,
			[]string{"PullCue is not in that channel, so it cannot post there. It joins a public channel by itself. In a private one, type <code>/invite @PullCue</code>."}},
		{"a channel the bot cannot see", AlertsTo{ChannelID: "C1"}, "PullCue reports problems in the Slack channel <code>C1</code>.",
			[]string{"PullCue is not in that channel, so it cannot post there. It joins a public channel by itself. In a private one, type <code>/invite @PullCue</code>."}},
		{"a channel Slack does not say it of", AlertsTo{ChannelID: "C1", Err: errors.New("ratelimited")}, "PullCue reports problems in the Slack channel <code>C1</code>.",
			[]string{"PullCue could not check whether it is in that channel: ratelimited"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			f.Alerts = tt.to
			body := draw(t, f, true).Body.String()
			sec := sectionOf(t, body, "Alerts")
			expectIn(t, "Alerts", sec, "<p>"+tt.line+"</p>")
			if got := problems(sec); strings.Join(got, "|") != strings.Join(tt.problems, "|") {
				t.Errorf("problems %q, want %q", got, tt.problems)
			}
			if off := strings.Contains(body, "<td class=\"mark off\">"); off != (tt.name == "off") {
				t.Errorf("the row is marked as off: %t", off)
			}
		})
	}
}

// A copy that could not post an alert says so until it can.
func TestAlertFailure(t *testing.T) {
	failed := true
	s := New(func(context.Context) Facts { return healthy() }, func() time.Time { return started }, "1.2.3", "pullcue-0")
	s.SetSocket(true)
	s.AlertFailure = func() (AlertFailure, bool) {
		if !failed {
			return AlertFailure{}, false
		}
		return AlertFailure{At: drawn, Reason: "slack chat.postMessage: not_in_channel"}, true
	}
	want := "The last alert could not be posted, at 2026-12-17 10:00:00 UTC: slack chat.postMessage: not_in_channel"
	for range 2 {
		w := httptest.NewRecorder()
		s.Page(w, httptest.NewRequest(http.MethodGet, Path, nil))
		if got := strings.Join(problems(sectionOf(t, w.Body.String(), "Alerts")), "|"); got != want {
			t.Errorf("problems %q, want %q", got, want)
		}
		failed, want = false, ""
	}
}

// The page says who can open it, on the local port and then at its address.
func TestAccess(t *testing.T) {
	const (
		url      = "<code>https://pullcue.example.com/status</code>"
		local    = "<p>On the machine PullCue runs on, anyone can open it at <code>127.0.0.1:8081</code> without signing in.</p>"
		open     = `<p>Anyone who can reach <code>:8081</code> can open it without signing in. That may include other machines, because the address is not a loopback one.</p>`
		mainNone = "<p>It cannot be opened at " + url + ".</p>"
		proxy    = "<p>At " + url + ", anyone your proxy lets through can open it. PullCue asks for no sign-in there, because <code>PULLCUE_STATUS_BEHIND_PROXY</code> is set.</p>"
		signedIn = " can open it after signing in with GitHub.</p>"
		nobody   = `<p class="problem">Nobody can sign in to open it at ` + url + ", because "
		check    = ". Check <code>PULLCUE_STATUS_GITHUB_TEAM</code>.</p>"
	)
	access := func(a Access) Access {
		a.URL = "https://pullcue.example.com/status"
		return a
	}
	signIn := func(in SignIn) Access {
		return access(Access{LocalAddr: "127.0.0.1:8081", Loopback: true, SignIn: &in})
	}
	for _, tt := range []struct {
		name   string
		access Access
		want   string
	}{
		{"loopback alone", access(Access{LocalAddr: "127.0.0.1:8081", Loopback: true}), local + "\n" + mainNone},
		{"not loopback", access(Access{LocalAddr: ":8081"}), open + "\n" + mainNone},
		{"loopback, and behind a proxy", access(Access{LocalAddr: "127.0.0.1:8081", Loopback: true, BehindProxy: true}), local + "\n" + proxy},
		{"not loopback, and behind a proxy", access(Access{LocalAddr: ":8081", BehindProxy: true}), open + "\n" + proxy},
		{"a team", signIn(SignIn{Org: "acme", Team: "platform", Installed: true, Found: true}),
			local + "\n<p>At " + url + ", members of the GitHub team <code>acme/platform</code>" + signedIn},
		{"not loopback, and a team", access(Access{LocalAddr: ":8081", SignIn: &SignIn{Org: "acme", Team: "platform", Installed: true, Found: true}}),
			open + "\n<p>At " + url + ", members of the GitHub team <code>acme/platform</code>" + signedIn},
		{"everyone in one organisation", signIn(SignIn{Accounts: []string{"acme"}}),
			local + "\n<p>At " + url + ", members of the GitHub organisation acme" + signedIn},
		{"everyone in two organisations", signIn(SignIn{Accounts: []string{"acme", "globex"}}),
			local + "\n<p>At " + url + ", members of the GitHub organisations acme and globex" + signedIn},
		{"everyone in three organisations", signIn(SignIn{Accounts: []string{"acme", "globex", "initech"}}),
			local + "\n<p>At " + url + ", members of the GitHub organisations acme, globex and initech" + signedIn},
		{"everyone, on a personal account", signIn(SignIn{Accounts: []string{"hubot"}, Personal: true}),
			local + "\n<p>At " + url + ", the GitHub user hubot" + signedIn},
		{"a team whose organisation is not installed", signIn(SignIn{Org: "acme", Team: "platform"}),
			local + "\n" + nobody + "the GitHub App is not installed on acme" + check},
		{"a team GitHub does not know", signIn(SignIn{Org: "acme", Team: "platform", Installed: true}),
			local + "\n" + nobody + "PullCue cannot find the GitHub team <code>acme/platform</code>" + check},
		{"everyone, with no installation", signIn(SignIn{}),
			local + "\n" + nobody + "the GitHub App is not installed on any account that PullCue works for.</p>"},
		{"a team that could not be read", signIn(SignIn{Org: "acme", Team: "platform", Installed: true, Err: errors.New("GitHub is down")}),
			local + "\n" + `<p class="problem">PullCue could not check who can sign in: GitHub is down</p>`},
		{"everyone, when the installations could not be read", signIn(SignIn{Err: errors.New("GitHub is down")}),
			local + "\n" + `<p class="problem">PullCue could not check who can sign in: GitHub is down</p>`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			f.Access = tt.access
			body := draw(t, f, true).Body.String()
			_, cell, _ := strings.Cut(sectionOf(t, body, "This page"), "<td>")
			if got := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(cell), "</td>")); got != tt.want {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

// Each draw gathers the facts afresh, with the request's context.
func TestGathersEachTime(t *testing.T) {
	type key struct{}
	calls := 0
	s := New(func(ctx context.Context) Facts {
		if ctx.Value(key{}) != "request" {
			t.Error("the facts were not gathered with the request's context")
		}
		calls++
		return healthy()
	}, time.Now, "1.2.3", "pullcue-0")
	for range 2 {
		r := httptest.NewRequest(http.MethodGet, Path, nil)
		s.Page(httptest.NewRecorder(), r.WithContext(context.WithValue(r.Context(), key{}, "request")))
	}
	if calls != 2 {
		t.Errorf("gathered %d times, want 2", calls)
	}
}

// The row says how far the rounds have got in every state they can be in.
func TestMissedWebhooks(t *testing.T) {
	const what = "Every 5 minutes PullCue asks GitHub which pull requests changed, to find what a missed webhook would have told it."
	fresh, limit := drawn.Add(-2*time.Minute), drawn.Add(-RoundsStale)
	late := limit.Add(-time.Second)
	acme := Account{Login: "acme", Since: fresh}
	with := func(accounts ...Account) Rounds { return Rounds{Listed: true, Accounts: accounts} }
	tests := []struct {
		name   string
		rounds Rounds
		// started is when the copy started, or late if it is zero.
		started time.Time
		// lines are the row's, and those that are a problem begin with "!".
		lines []string
	}{
		{"just started", Rounds{}, fresh, []string{what + " PullCue started at 2026-12-17 09:58:00 UTC and has not read yet which accounts the GitHub App is installed on."}},
		{"a first start after setup", with(Account{Login: "acme", Since: fresh, NotYet: true}), fresh,
			[]string{what, "PullCue has not finished asking about acme for the first time yet."}},
		{"one account", with(acme), time.Time{}, []string{what + " It last finished at 2026-12-17 09:58:00 UTC."}},
		{"two accounts", with(acme, Account{Login: "beta", Since: limit}), time.Time{}, []string{what + " Of the accounts that it asks about, the one finished longest ago was finished at 2026-12-17 08:45:00 UTC."}},
		{"installed nowhere", with(), time.Time{}, []string{what}},
		{"an account that has joined", with(acme, Account{Login: "beta", Since: fresh, NotYet: true}), time.Time{},
			[]string{what + " It last finished at 2026-12-17 09:58:00 UTC.", "PullCue has not finished asking about beta for the first time yet."}},
		{"at GitHub's limit", with(Account{Login: "acme", Since: limit, HeldUntil: drawn.Add(40 * time.Minute)}), time.Time{},
			[]string{what + " It last finished at 2026-12-17 08:45:00 UTC.",
				"GitHub limits how many calls PullCue can make for acme, so PullCue waits until 2026-12-17 10:40:00 UTC before it asks again."}},
		{"at GitHub's limit for too long", with(Account{Login: "acme", Since: late, HeldUntil: drawn.Add(40 * time.Minute)}), time.Time{},
			[]string{what + " It last finished at 2026-12-17 08:44:59 UTC.",
				"!PullCue has not finished asking GitHub what changed in acme since 2026-12-17 08:44:59 UTC. " +
					"GitHub limits how many calls PullCue can make for acme, so PullCue waits until 2026-12-17 10:40:00 UTC before it asks again."}},
		{"suspended", with(acme, Account{Login: "beta", Since: late, Suspended: true, Failing: 1, FailingSince: late}), time.Time{},
			[]string{what + " It last finished at 2026-12-17 09:58:00 UTC.", "PullCue does not ask about beta, because the installation there is suspended."}},
		{"not finished for too long", with(acme, Account{Login: "beta", Since: late}), time.Time{},
			[]string{what + " Of the accounts that it asks about, the one finished longest ago was finished at 2026-12-17 08:44:59 UTC.",
				"!PullCue has not finished asking GitHub what changed in beta since 2026-12-17 08:44:59 UTC."}},
		{"the same, for a copy that has run for less", with(acme, Account{Login: "beta", Since: late}), limit,
			[]string{what + " Of the accounts that it asks about, the one finished longest ago was finished at 2026-12-17 08:44:59 UTC."}},
		{"never finished, for too long", with(Account{Login: "acme", Since: late, NotYet: true}), time.Time{},
			[]string{what, "!PullCue has not finished asking GitHub what changed in acme since 2026-12-17 08:44:59 UTC."}},
		{"a pull request that fails", with(Account{Login: "acme", Since: fresh, Failing: 1, FailingSince: limit}), time.Time{},
			[]string{what + " It last finished at 2026-12-17 09:58:00 UTC.",
				"PullCue has not been able to check 1 pull request in acme since 2026-12-17 08:45:00 UTC. It keeps trying."}},
		{"pull requests that fail for too long", with(Account{Login: "acme", Since: fresh, Failing: 2, FailingSince: late}), time.Time{},
			[]string{what + " It last finished at 2026-12-17 09:58:00 UTC.",
				"!PullCue has not been able to check 2 pull requests in acme, the first of them since 2026-12-17 08:44:59 UTC. It keeps trying, and the log says what fails."}},
		{"two accounts, and others that it has not finished or does not ask about",
			with(acme, Account{Login: "beta", Since: limit}, Account{Login: "gamma", Since: late, Suspended: true}, Account{Login: "delta", Since: late, Resumed: fresh, NotYet: true}), time.Time{},
			[]string{what + " Of the accounts that it asks about, the one finished longest ago was finished at 2026-12-17 08:45:00 UTC.",
				"PullCue does not ask about gamma, because the installation there is suspended.",
				"PullCue has not finished asking about delta for the first time yet."}},
		// The times are the real ones, from before the suspension.
		{"a suspension that ended lately", with(Account{Login: "acme", Since: late, Resumed: fresh, Failing: 2, FailingSince: late}), time.Time{},
			[]string{what + " It last finished at 2026-12-17 08:44:59 UTC.",
				"PullCue has not been able to check 2 pull requests in acme, the first of them since 2026-12-17 08:44:59 UTC. It keeps trying."}},
		{"a suspension that ended too long ago", with(Account{Login: "acme", Since: late.Add(-time.Hour), Resumed: late}), time.Time{},
			[]string{what + " It last finished at 2026-12-17 07:44:59 UTC.",
				"!PullCue has not finished asking GitHub what changed in acme since 2026-12-17 07:44:59 UTC."}},
		{"the accounts not known for too long", Rounds{}, time.Time{},
			[]string{what, "!PullCue started at 2026-12-17 08:44:59 UTC and has not been able to read since then which accounts the GitHub App is installed on."}},
		{"three notifications", Rounds{Listed: true, Accounts: []Account{acme}, Told: 3}, time.Time{},
			[]string{what + " It last finished at 2026-12-17 09:58:00 UTC.", "Since it started, PullCue has sent 3 notifications because of what it found this way."}},
		{"one notification", Rounds{Listed: true, Accounts: []Account{acme}, Told: 1}, time.Time{},
			[]string{what + " It last finished at 2026-12-17 09:58:00 UTC.", "Since it started, PullCue has sent 1 notification because of what it found this way."}},
		{"unread", Rounds{Err: errRead}, time.Time{}, []string{"!PullCue could not check this: context deadline exceeded"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.started.IsZero() {
				tt.started = late
			}
			var lines []string
			for _, l := range missedRow(tt.rounds, tt.started, drawn).Lines {
				if l.Problem {
					l.Text = "!" + l.Text
				}
				lines = append(lines, l.Text)
			}
			if !slices.Equal(lines, tt.lines) {
				t.Errorf("lines\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(tt.lines, "\n"))
			}

			// The page and the alert agree.
			f := healthy()
			f.Rounds = tt.rounds
			present, _ := Alerts(f, tt.started, drawn)
			problem := slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "!") })
			if tt.rounds.Err == nil && problem != (len(present) == 1) {
				t.Errorf("the row shows a problem: %v, and the alerts are %+v", problem, present)
			}
		})
	}
}
