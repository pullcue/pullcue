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
		Slack:   Slack{Model: "workspace install", Workspace: "Example", Bot: "PullCue"},
		Queue:   Queue{ReadAt: drawn.Add(-10 * time.Second)},
		CatchUp: CatchUp{Found: true, FinishedAt: time.Date(2026, 12, 17, 9, 50, 0, 0, time.UTC)},
		Access:  Access{LocalAddr: "127.0.0.1:8081", Loopback: true},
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

// sectionOf returns the HTML of the page's section with the heading name.
func sectionOf(t *testing.T, body, name string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, "<h2>"+name+"</h2>")
	if !ok {
		t.Fatalf("no section %q in\n%s", name, body)
	}
	s, _, _ := strings.Cut(rest, "</section>")
	return s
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
	expectIn(t, "the page", body, "Read at 2026-12-17 10:00:00 UTC.")
	expectIn(t, "GitHub App", sectionOf(t, body, "GitHub App"),
		"PullCue acme (pullcue-acme), owned by acme.", "Its permissions and events are what this release needs.")
	expectIn(t, "Webhooks", sectionOf(t, body, "Webhooks"),
		"GitHub&#39;s most recent webhooks, and whether PullCue accepted them.",
		"PullCue accepted 4 of GitHub&#39;s 5 most recent webhooks.",
		"The newest, pull_request.closed at 2026-12-17 09:58:07 UTC, was accepted.")
	expectIn(t, "Installations", sectionOf(t, body, "Installations"), "acme: 12 repositories.", "octocat: 1 repository.")
	expectIn(t, "Slack", sectionOf(t, body, "Slack"), "Workspace install, in the Example workspace, as PullCue.")
	expectIn(t, "Queue", sectionOf(t, body, "Queue"), "The notifications that are waiting to be sent.",
		"<p>Waiting: nothing.</p>", "<p>This copy: sending.</p>", "<p>Since this copy started: 0 refused, 0 expired.</p>")
	expectIn(t, "Catch-up", sectionOf(t, body, "Catch-up"), "The last pass finished at 2026-12-17 09:50:00 UTC.")
	expectIn(t, "This copy", sectionOf(t, body, "This copy"),
		"Version 1.2.3, started at 2026-12-17 09:00:00 UTC.", "Slack socket: connected since 2026-12-17 09:01:00 UTC.")
}

func TestDifferences(t *testing.T) {
	f := healthy()
	f.App.Differences = []string{
		"permission checks: this release needs read, and the GitHub App does not have it",
		"event workflow_run: this release needs it, and the GitHub App is not subscribed to it",
	}
	sec := sectionOf(t, draw(t, f, true).Body.String(), "GitHub App")
	got := problems(sec)
	want := []string{
		"Permission checks: this release needs read, and the GitHub App does not have it.",
		"Event workflow_run: this release needs it, and the GitHub App is not subscribed to it.",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("problems %q, want %q", got, want)
	}
	if strings.Contains(sec, "what this release needs.</p>\n<p>") || strings.Contains(sec, "Its permissions") {
		t.Errorf("the section still says the registration is right:\n%s", sec)
	}
}

// The warning that the app is public stands above everything else on the
// page.
func TestDanger(t *testing.T) {
	f := healthy()
	if body := draw(t, f, true).Body.String(); strings.Contains(body, `class="danger"`) {
		t.Errorf("a healthy page shows the warning:\n%s", body)
	}
	f.App.Danger = []string{"DANGER: public.", "Make it private."}
	body := draw(t, f, true).Body.String()
	at := strings.Index(body, "<section class=\"danger\" role=\"alert\">\n<p>DANGER: public.</p>\n<p>Make it private.</p>\n</section>")
	if at < 0 || at > strings.Index(body, "<h2>") {
		t.Errorf("the warning is not first:\n%s", body)
	}

	f = healthy()
	f.App.PublicErr = errors.New("rate limited")
	sec := sectionOf(t, draw(t, f, true).Body.String(), "GitHub App")
	expectIn(t, "not checked", sec, "<p>Whether the app is public, so that anyone can install it, could not be checked: rate limited</p>")
}

func TestInstallations(t *testing.T) {
	f := healthy()
	f.Installations.List = nil
	expectIn(t, "no installations", sectionOf(t, draw(t, f, true).Body.String(), "Installations"),
		`<p class="problem">The app is installed nowhere. Open the app in GitHub and choose Install App.</p>`)

	f.Installations.List = []Installation{
		{Account: "acme", Repositories: 3},
		{Account: "suspended-org", Suspended: true},
		{Account: "empty-org"},
		{Account: "slow-org", RepositoriesErr: errors.New("GitHub GET /installation/repositories: 502")},
	}
	sec := sectionOf(t, draw(t, f, true).Body.String(), "Installations")
	expectIn(t, "installations", sec, "<p>acme: 3 repositories.</p>")
	if p := problems(sec); len(p) != 3 ||
		!strings.Contains(p[0], "suspended-org: suspended") ||
		!strings.Contains(p[1], "empty-org: no repositories") ||
		!strings.Contains(p[2], "slow-org: the repositories could not be counted: GitHub GET /installation/repositories: 502") {
		t.Errorf("problems %q", p)
	}
}

// Installations on other accounts than the app's owner are a problem, with
// the first few named.
func TestIgnoredInstallations(t *testing.T) {
	f := healthy()
	f.Installations.List = []Installation{{Account: "acme", Repositories: 3}}
	f.Installations.Ignored = []string{"stranger", "someone"}
	sec := sectionOf(t, draw(t, f, true).Body.String(), "Installations")
	expectIn(t, "ignored", sec, "<p>acme: 3 repositories.</p>",
		`<p class="problem">Ignored, because PullCue serves only the account that owns the app: stranger, someone.</p>`)

	f.Installations.List = nil
	for len(f.Installations.Ignored) < ignoredShown+2 {
		f.Installations.Ignored = append(f.Installations.Ignored, "more")
	}
	sec = sectionOf(t, draw(t, f, true).Body.String(), "Installations")
	expectIn(t, "only ignored", sec, "not installed on the account that owns it", "more and 2 more.</p>")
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
			[]string{"PullCue accepted 2 of GitHub&#39;s 3 most recent webhooks."},
			[]string{"The newest, pull_request.opened at 2026-12-17 10:00:00 UTC, was not accepted: 503 Service Unavailable."}},
		{"no connection",
			Webhooks{Sent: 1, Newest: Delivery{At: drawn, Event: "ping", Outcome: "failed to connect to host", Code: 502}},
			nil,
			[]string{"No webhook has arrived. PullCue accepted none of GitHub&#39;s 1 most recent webhook.",
				"The newest, ping at 2026-12-17 10:00:00 UTC, was not accepted: 502 failed to connect to host."}},
		{"nothing listening behind a proxy",
			Webhooks{Sent: 2, Accepted: 1, Newest: Delivery{At: drawn, Event: "check_run", Action: "completed", Outcome: "502 ", Code: 502}},
			nil,
			[]string{"The newest, check_run.completed at 2026-12-17 10:00:00 UTC, was not accepted: 502."}},
		{"none sent",
			Webhooks{},
			nil,
			[]string{"No webhook has arrived. GitHub&#39;s log of recent webhooks is empty."}},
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

// A fact that could not be read says so with the reason, and every other
// fact is still shown.
func TestUnreadable(t *testing.T) {
	err := errors.New("context deadline exceeded")
	tests := []struct {
		section string
		spoil   func(*Facts)
	}{
		{"GitHub App", func(f *Facts) { f.App = App{Err: err} }},
		{"Installations", func(f *Facts) { f.Installations = Installations{Err: err} }},
		{"Webhooks", func(f *Facts) { f.Webhooks = Webhooks{Err: err} }},
		{"Slack", func(f *Facts) { f.Slack = Slack{Err: err} }},
		{"Catch-up", func(f *Facts) { f.CatchUp = CatchUp{Err: err} }},
	}
	whole := map[string]string{
		"GitHub App":    "owned by acme.",
		"Installations": "acme: 12 repositories.",
		"Webhooks":      "was accepted.",
		"Slack":         "in the Example workspace",
		"Catch-up":      "The last pass finished",
	}
	for _, tt := range tests {
		t.Run(tt.section, func(t *testing.T) {
			f := healthy()
			tt.spoil(&f)
			body := draw(t, f, true).Body.String()
			if p := problems(sectionOf(t, body, tt.section)); len(p) != 1 || p[0] != "Could not be read: context deadline exceeded" {
				t.Errorf("problems %q", p)
			}
			for name, want := range whole {
				if name != tt.section {
					expectIn(t, name, sectionOf(t, body, name), want)
				}
			}
			expectIn(t, "This copy", sectionOf(t, body, "This copy"), "connected since")
		})
	}

	// A refused bot token gives the sentence that says what to do.
	f := healthy()
	f.Slack = Slack{Err: errors.New("slack auth.test: invalid_auth"), Reason: "Slack does not recognise this bot token."}
	if p := problems(sectionOf(t, draw(t, f, true).Body.String(), "Slack")); len(p) != 2 || p[1] != "Slack does not recognise this bot token." {
		t.Errorf("problems %q", p)
	}
}

func TestSocket(t *testing.T) {
	sec := sectionOf(t, draw(t, healthy()).Body.String(), "This copy")
	if p := problems(sec); len(p) != 1 || p[0] != "Slack socket: not connected yet." {
		t.Errorf("before it reports: %q", p)
	}
	// Connected at 09:01, lost at 09:02, and lost again at 09:03, which
	// keeps the time it was lost first.
	sec = sectionOf(t, draw(t, healthy(), true, false, false).Body.String(), "This copy")
	if p := problems(sec); len(p) != 1 || p[0] != "Slack socket: not connected since 2026-12-17 09:02:00 UTC. The log says why." {
		t.Errorf("disconnected: %q", p)
	}
	sec = sectionOf(t, draw(t, healthy(), true, false, true).Body.String(), "This copy")
	expectIn(t, "reconnected", sec, "Slack socket: connected since 2026-12-17 09:03:00 UTC.")
}

func TestOrgLevelInstall(t *testing.T) {
	org := Slack{Model: "org-level install", OrgLevel: true, Workspace: "ignored", Bot: "PullCue"}
	tests := []struct {
		name       string
		workspaces []string
		err        error
		line       string
		problems   []string
	}{
		{"two workspaces", []string{"Alpha", "Beta"}, nil, "Added to 2 workspaces: Alpha, Beta.", nil},
		{"one workspace", []string{"Alpha"}, nil, "Added to 1 workspace: Alpha.", nil},
		{"no workspace", nil, nil, "",
			[]string{"It has been added to no workspace, so nobody can use it. An Org Admin adds it to each workspace that should have it."}},
		{"workspaces unreadable", nil, errors.New("slack auth.teams.list: ratelimited"), "",
			[]string{"The workspaces it has been added to could not be read: slack auth.teams.list: ratelimited"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			f.Slack = org
			f.Slack.Workspaces, f.Slack.WorkspacesErr = tt.workspaces, tt.err
			sec := sectionOf(t, draw(t, f, true).Body.String(), "Slack")
			expectIn(t, "Slack", sec, "<p>Org-level install, as PullCue.</p>", tt.line)
			if strings.Contains(sec, "ignored") {
				t.Errorf("an org-level install names a workspace:\n%s", sec)
			}
			if got := problems(sec); strings.Join(got, "|") != strings.Join(tt.problems, "|") {
				t.Errorf("problems %q, want %q", got, tt.problems)
			}
		})
	}

	// The install's own problems are shown too.
	f := healthy()
	f.Slack.Problems = []string{"The bot token lacks the scopes users:read."}
	if p := problems(sectionOf(t, draw(t, f, true).Body.String(), "Slack")); len(p) != 1 || p[0] != f.Slack.Problems[0] {
		t.Errorf("problems %q", p)
	}
}

func TestQueueSection(t *testing.T) {
	const none, sending, dropped = "Waiting: nothing.", "This copy: sending.", "Since this copy started: 0 refused, 0 expired."
	read := drawn.Add(-15 * time.Second)
	since := time.Date(2026, 12, 17, 9, 48, 0, 0, time.UTC)
	tests := []struct {
		name string
		q    Queue
		// lines and problems are what the section says.
		lines, problems []string
	}{
		{"nothing waits", Queue{ReadAt: read}, []string{none, sending, dropped}, nil},
		{"never read", Queue{}, []string{dropped}, []string{"The queue could not be read since 2026-12-17 09:00:00 UTC. The log says why."}},
		{"unread for too long", Queue{ReadAt: drawn.Add(-2 * time.Minute), Waiting: 3},
			[]string{dropped}, []string{"The queue could not be read since 2026-12-17 09:58:00 UTC. The log says why."}},
		{"one waits", Queue{ReadAt: read, Waiting: 1, Destinations: 1, Oldest: drawn.Add(-time.Second)},
			[]string{"Waiting: 1 entry for 1 person or channel. The oldest has waited 1 second.", sending, dropped}, nil},
		{"held", Queue{ReadAt: read, Waiting: 9, Destinations: 2, Oldest: drawn.Add(-2 * time.Minute), Held: 9, HeldUntil: drawn.Add(8 * time.Minute)},
			[]string{"Waiting: 9 entries for 2 people and channels. The oldest has waited 2 minutes.",
				"Late: 9 entries held, until 2026-12-17 10:08:00 UTC at the latest.", sending, dropped}, nil},
		{"Slack is down", Queue{ReadAt: read, Waiting: 14, Destinations: 6, Oldest: drawn.Add(-150 * time.Minute), Refused: 2, Expired: 1,
			Troubles: []Trouble{{Service: "Slack", Since: since, Answer: "HTTP 503 to chat.postMessage", Diagnosis: "Slack answers and takes no messages"}}},
			[]string{"Waiting: 14 entries for 6 people and channels. The oldest has waited 2 hours.", "Since this copy started: 2 refused, 1 expired."},
			[]string{"This copy: sending to Slack has failed since 2026-12-17 09:48:00 UTC. The last answer from Slack: HTTP 503 to chat.postMessage. Slack answers and takes no messages."}},
		{"Slack is down, and not asked why", Queue{ReadAt: read, Troubles: []Trouble{{Service: "Slack", Since: since}}},
			[]string{none, dropped}, []string{"This copy: sending to Slack has failed since 2026-12-17 09:48:00 UTC."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			f.Queue = tt.q
			body := draw(t, f, true).Body.String()
			sec := sectionOf(t, body, "Queue")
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
			if s, q, c := strings.Index(body, "<h2>Slack</h2>"), strings.Index(body, "<h2>Queue</h2>"), strings.Index(body, "<h2>Catch-up</h2>"); q < s || c < q {
				t.Error("the section is not between Slack and Catch-up")
			}
		})
	}
}

// TestQueueSectionAtTheStart covers a copy that has not had the time to read the
// queue.
func TestQueueSectionAtTheStart(t *testing.T) {
	got := queueSection(Queue{}, drawn.Add(-queueStale), drawn).Lines
	want := []line{{Text: "Waiting: not read yet."}, {Text: "This copy: sending."}, {Text: "Since this copy started: 0 refused, 0 expired."}}
	if !slices.Equal(got, want) {
		t.Errorf("lines %+v, want %+v", got, want)
	}
}

func TestAlertsSection(t *testing.T) {
	const posted = "Problems are posted to the channel C1."
	tests := []struct {
		name     string
		to       AlertsTo
		line     string
		problems []string
	}{
		{"off", AlertsTo{}, "Alerts are off. PullCue posts in Slack when something here needs attention, once PULLCUE_ALERTS_TO names a channel or a user.", nil},
		{"a user", AlertsTo{UserID: "U1"}, "Problems are sent to the user U1.", nil},
		{"a channel", AlertsTo{ChannelID: "C1", InChannel: true}, posted, nil},
		{"a channel the bot is not in", AlertsTo{ChannelID: "C1"}, posted,
			[]string{"PullCue is not in the channel. It joins a public channel by itself. If the channel is private, type /invite @PullCue there."}},
		{"a channel Slack does not say it of", AlertsTo{ChannelID: "C1", Err: errors.New("ratelimited")}, posted,
			[]string{"Could not be read: ratelimited"}},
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
			if c, a := strings.Index(body, "<h2>Catch-up</h2>"), strings.Index(body, "<h2>Alerts</h2>"); a < c {
				t.Error("the section is not after Catch-up")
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
	want := "Alerts: the last post failed at 2026-12-17 10:00:00 UTC: slack chat.postMessage: not_in_channel"
	for range 2 {
		w := httptest.NewRecorder()
		s.Page(w, httptest.NewRequest(http.MethodGet, Path, nil))
		if got := strings.Join(problems(sectionOf(t, w.Body.String(), "This copy")), "|"); got != want {
			t.Errorf("problems %q, want %q", got, want)
		}
		failed, want = false, ""
	}
}

func TestCatchUpNeverRun(t *testing.T) {
	f := healthy()
	f.CatchUp = CatchUp{}
	sec := sectionOf(t, draw(t, f, true).Body.String(), "Catch-up")
	expectIn(t, "Catch-up", sec, "<p>No pass has finished yet.</p>")
}

// Catch-up is a problem once no pass has finished for more than an hour,
// counted from the last pass or from this copy's start, whichever is later.
func TestCatchUpStale(t *testing.T) {
	const rest = ", so webhooks PullCue missed are not being asked for again. The log says why."
	finished := func(at time.Time) CatchUp { return CatchUp{Found: true, FinishedAt: at} }
	tests := []struct {
		name    string
		catchUp CatchUp
		now     time.Time
		want    string
	}{
		{"an hour after the last pass", finished(started.Add(time.Minute)), started.Add(time.Minute + CatchUpStale), ""},
		{"more than an hour after it", finished(started.Add(time.Minute)), started.Add(time.Minute + CatchUpStale + time.Second),
			"No catch-up pass has finished since 2026-12-17 09:01:00 UTC" + rest},
		{"an old pass, an hour after the start", finished(started.Add(-48 * time.Hour)), started.Add(CatchUpStale), ""},
		{"an old pass, more than an hour after the start", finished(started.Add(-48 * time.Hour)), started.Add(CatchUpStale + time.Second),
			"No catch-up pass has finished since 2026-12-15 09:00:00 UTC" + rest},
		{"no pass, an hour after the start", CatchUp{}, started.Add(CatchUpStale), ""},
		{"no pass, more than an hour after the start", CatchUp{}, started.Add(CatchUpStale + time.Second),
			"No catch-up pass has finished since PullCue started at 2026-12-17 09:00:00 UTC" + rest},
		{"a record that could not be read", CatchUp{Err: errors.New("locked")}, started.Add(2 * CatchUpStale), "Could not be read: locked"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := started
			f := healthy()
			f.CatchUp = tt.catchUp
			s := New(func(context.Context) Facts { return f }, func() time.Time { return now }, "1.2.3", "pullcue-0")
			now = tt.now
			w := httptest.NewRecorder()
			s.Page(w, httptest.NewRequest(http.MethodGet, Path, nil))
			sec := sectionOf(t, w.Body.String(), "Catch-up")
			if got := strings.Join(problems(sec), "|"); got != tt.want {
				t.Errorf("problems %q, want %q", got, tt.want)
			}
			if tt.catchUp.Found {
				expectIn(t, "Catch-up", sec, "<p>The last pass finished at "+at(tt.catchUp.FinishedAt)+".</p>")
			}
		})
	}
}

// The page says who can read it on each port. It comes after the alerts and
// before what belongs to this copy.
func TestAccess(t *testing.T) {
	const (
		local    = "<p>Served without sign-in on the local port, 127.0.0.1:8081.</p>"
		open     = `<p class="problem">Served without sign-in on :8081, which is not a loopback address, so anyone who can reach that port can read this page.</p>`
		mainNone = "<p>Not served on the main port.</p>"
		proxy    = "<p>Served on the main port without sign-in, because PULLCUE_STATUS_BEHIND_PROXY is set. What is in front of PullCue must protect it.</p>"
	)
	signIn := func(in SignIn) Access { return Access{LocalAddr: "127.0.0.1:8081", Loopback: true, SignIn: &in} }
	for _, tt := range []struct {
		name   string
		access Access
		want   string
	}{
		{"loopback alone", Access{LocalAddr: "127.0.0.1:8081", Loopback: true}, local + "\n" + mainNone},
		{"not loopback", Access{LocalAddr: ":8081"}, open + "\n" + mainNone},
		{"loopback, and behind a proxy", Access{LocalAddr: "127.0.0.1:8081", Loopback: true, BehindProxy: true}, local + "\n" + proxy},
		{"not loopback, and behind a proxy", Access{LocalAddr: ":8081", BehindProxy: true}, open + "\n" + proxy},
		{"a team", signIn(SignIn{Org: "acme", Team: "platform", Installed: true, Found: true}),
			local + "\n<p>Served on the main port to members of the GitHub team acme/platform, who sign in with GitHub.</p>"},
		{"not loopback, and a team", Access{LocalAddr: ":8081", SignIn: &SignIn{Org: "acme", Team: "platform", Installed: true, Found: true}},
			open + "\n<p>Served on the main port to members of the GitHub team acme/platform, who sign in with GitHub.</p>"},
		{"everyone in one organisation", signIn(SignIn{Accounts: []string{"acme"}}),
			local + "\n<p>Served on the main port to members of acme, who sign in with GitHub.</p>"},
		{"everyone in two organisations", signIn(SignIn{Accounts: []string{"acme", "globex"}}),
			local + "\n<p>Served on the main port to members of acme and globex, who sign in with GitHub.</p>"},
		{"everyone in three organisations", signIn(SignIn{Accounts: []string{"acme", "globex", "initech"}}),
			local + "\n<p>Served on the main port to members of acme, globex and initech, who sign in with GitHub.</p>"},
		{"everyone, on a personal account", signIn(SignIn{Accounts: []string{"hubot"}, Personal: true}),
			local + "\n<p>Served on the main port to hubot, who signs in with GitHub.</p>"},
		{"a team whose organisation is not installed", signIn(SignIn{Org: "acme", Team: "platform"}),
			local + "\n" + `<p class="problem">The GitHub App is not installed on acme, so nobody can sign in. Check PULLCUE_STATUS_GITHUB_TEAM.</p>`},
		{"a team GitHub does not know", signIn(SignIn{Org: "acme", Team: "platform", Installed: true}),
			local + "\n" + `<p class="problem">acme has no team platform that PullCue can see, so nobody can sign in. Check PULLCUE_STATUS_GITHUB_TEAM.</p>`},
		{"everyone, with no installation", signIn(SignIn{}),
			local + "\n" + `<p class="problem">PullCue serves no installation, so nobody can sign in.</p>`},
		{"a team that could not be read", signIn(SignIn{Org: "acme", Team: "platform", Installed: true, Err: errors.New("GitHub is down")}),
			local + "\n" + `<p class="problem">Who can sign in could not be read: GitHub is down</p>`},
		{"everyone, when the installations could not be read", signIn(SignIn{Err: errors.New("GitHub is down")}),
			local + "\n" + `<p class="problem">Who can sign in could not be read: GitHub is down</p>`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			f.Access = tt.access
			body := draw(t, f, true).Body.String()
			if got := strings.TrimSpace(sectionOf(t, body, "This page")); got != tt.want {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want)
			}
			var names []string
			for _, m := range regexp.MustCompile("<h2>(.*?)</h2>").FindAllStringSubmatch(body, -1) {
				names = append(names, m[1])
			}
			if last := strings.Join(names[max(0, len(names)-3):], ", "); last != "Alerts, This page, This copy" {
				t.Errorf("the last sections are %s", last)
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
