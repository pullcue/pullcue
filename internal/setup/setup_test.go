// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"bytes"
	"context"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/slackapp"
)

const (
	testToken  = "the-setup-token-for-tests"
	testBase   = "https://pullcue.example.com"
	testOrigin = "https://pullcue.example.com"
)

var (
	githubNames = []string{"PULLCUE_GITHUB_APP_ID", "PULLCUE_GITHUB_CLIENT_ID", "PULLCUE_GITHUB_CLIENT_SECRET",
		"PULLCUE_GITHUB_PRIVATE_KEY", "PULLCUE_GITHUB_WEBHOOK_SECRET"}
	slackNames = []string{"PULLCUE_SLACK_BOT_TOKEN", "PULLCUE_SLACK_APP_TOKEN"}
	noGitHub   = Half{Names: githubNames, Missing: githubNames}
	noSlack    = Half{Names: slackNames, Missing: slackNames}
	allGitHub  = Half{Names: githubNames}
	allSlack   = Half{Names: slackNames}
)

// clock is a settable clock.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

// syncBuffer collects the log.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newWizard(t *testing.T, d Deps) (*Wizard, *clock, *syncBuffer) {
	t.Helper()
	c := &clock{t: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
	logs := &syncBuffer{}
	if d.BaseURL == "" {
		d.BaseURL = testBase
	}
	d.Token = testToken
	if d.GitHub.Names == nil {
		d.GitHub = noGitHub
	}
	if d.Slack.Names == nil {
		d.Slack = noSlack
	}
	d.Now = c.now
	d.Log = slog.New(slog.NewTextHandler(logs, nil))
	w := New(context.Background(), d)
	w.noSuchForm = func(context.Context, string) (bool, error) { return false, nil }
	return w, c, logs
}

func signInRequest(token, origin string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/setup/signin", strings.NewReader(url.Values{"token": {token}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	return r
}

// signIn signs in and returns the cookie.
func signIn(t *testing.T, w *Wizard) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	w.SignIn(rec, signInRequest(testToken, testOrigin))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup" {
		t.Fatalf("sign-in: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("%d cookies", len(cookies))
	}
	return cookies[0]
}

// getPage draws a page with its handler, with the cookie if it is not nil.
func getPage(h http.HandlerFunc, target string, c *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	if c != nil {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec
}

// get draws the setup home, githubGet the GitHub half's first screen,
// secretsGet, installGet and installedGet its next three, slackGet the Slack
// half's first, and slackManualGet the one for the way by hand.
func get(w *Wizard, c *http.Cookie) *httptest.ResponseRecorder { return getPage(w.Page, Path, c) }

func githubGet(w *Wizard, c *http.Cookie) *httptest.ResponseRecorder {
	return getPage(w.GitHubPage, GitHubPath, c)
}

func secretsGet(w *Wizard, c *http.Cookie) *httptest.ResponseRecorder {
	return getPage(w.SecretsPage, SecretsPath, c)
}

func installGet(w *Wizard, c *http.Cookie) *httptest.ResponseRecorder {
	return getPage(w.InstallPage, InstallPath, c)
}

func installedGet(w *Wizard, c *http.Cookie) *httptest.ResponseRecorder {
	return getPage(w.InstallationsPage, InstallationsPath, c)
}

func slackGet(w *Wizard, c *http.Cookie) *httptest.ResponseRecorder {
	return getPage(w.SlackPage, SlackPath, c)
}

func slackManualGet(w *Wizard, c *http.Cookie) *httptest.ResponseRecorder {
	return getPage(w.SlackManual, SlackManualPath, c)
}

func checkHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	h := rec.Header()
	for name, want := range map[string]string{
		"Cache-Control":          "no-store",
		"Referrer-Policy":        "same-origin",
		"X-Content-Type-Options": "nosniff",
		"Content-Type":           "text/html; charset=utf-8",
	} {
		if got := h.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	// A browser takes the meta element's policy over the header's, so the
	// two must agree.
	if m := metaReferrerRE.FindStringSubmatch(rec.Body.String()); m != nil && m[1] != h.Get("Referrer-Policy") {
		t.Errorf("meta referrer %q, header %q", m[1], h.Get("Referrer-Policy"))
	}
	if csp := h.Get("Content-Security-Policy"); !strings.HasPrefix(csp, "default-src 'none'") {
		t.Errorf("Content-Security-Policy = %q", csp)
	}
	checkLinks(t, "the page", rec.Body.String())
	checkAppNames(t, "the page", rec.Body.String())
}

func isSignInForm(rec *httptest.ResponseRecorder) bool {
	body := rec.Body.String()
	return strings.Contains(body, `action="/setup/signin"`) && !strings.Contains(body, "<h2>GitHub App</h2>")
}

func TestSignIn(t *testing.T) {
	w, clk, logs := newWizard(t, Deps{})

	rec := get(w, nil)
	if rec.Code != http.StatusOK || !isSignInForm(rec) {
		t.Fatalf("without the cookie: %d\n%s", rec.Code, rec.Body)
	}
	checkHeaders(t, rec)

	c := signIn(t, w)
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/setup" || c.MaxAge != 12*3600 {
		t.Errorf("cookie = %+v", c)
	}
	if strings.Contains(c.Value, testToken) {
		t.Error("the cookie holds the token")
	}
	rec = get(w, c)
	if rec.Code != http.StatusOK || isSignInForm(rec) || !strings.Contains(rec.Body.String(), "<h2>GitHub App</h2>") ||
		!strings.Contains(rec.Body.String(), "<h2>Slack App</h2>") {
		t.Fatalf("signed in: %d\n%s", rec.Code, rec.Body)
	}
	checkHeaders(t, rec)

	// A restart keeps the sign-in: a new wizard with the same token accepts
	// the cookie.
	w2, clk2, _ := newWizard(t, Deps{})
	clk2.t = clk.t.Add(time.Hour)
	if rec := get(w2, c); isSignInForm(rec) {
		t.Error("a restart signed the browser out")
	}

	// The cookie lasts twelve hours.
	clk.t = clk.t.Add(12*time.Hour - time.Second)
	if rec := get(w, c); isSignInForm(rec) {
		t.Error("signed out before twelve hours")
	}
	clk.t = clk.t.Add(time.Second)
	if rec := get(w, c); !isSignInForm(rec) {
		t.Error("an expired cookie was accepted")
	}

	if strings.Contains(logs.String(), testToken) {
		t.Errorf("the log shows the token:\n%s", logs)
	}
}

func TestSignInRefused(t *testing.T) {
	w, clk, logs := newWizard(t, Deps{})
	tests := []struct {
		name   string
		req    *http.Request
		status int
	}{
		{"wrong token", signInRequest("not-the-setup-token-at-all", testOrigin), http.StatusUnauthorized},
		{"empty token", signInRequest("", testOrigin), http.StatusUnauthorized},
		{"the token with a space", signInRequest(testToken+" ", testOrigin), http.StatusUnauthorized},
		{"foreign origin", signInRequest(testToken, "https://evil.example.com"), http.StatusForbidden},
		{"origin of plain HTTP", signInRequest(testToken, "http://pullcue.example.com"), http.StatusForbidden},
		{"no origin", signInRequest(testToken, ""), http.StatusForbidden},
		{"null origin", signInRequest(testToken, "null"), http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			w.SignIn(rec, tt.req)
			if rec.Code != tt.status {
				t.Errorf("status = %d, want %d", rec.Code, tt.status)
			}
			if len(rec.Result().Cookies()) != 0 {
				t.Error("a cookie was set")
			}
			checkHeaders(t, rec)
			body := rec.Body.String()
			if tt.status == http.StatusUnauthorized && (!isSignInForm(rec) || !strings.Contains(body, "That is not the setup token.")) {
				t.Errorf("the form does not say the token was wrong:\n%s", body)
			}
			if strings.Contains(body, testToken) {
				t.Error("the page shows the token")
			}
		})
	}

	if !strings.Contains(logs.String(), `msg="a form of the setup page was refused" reason="it was not sent from the setup page" origin=null status=403`) {
		t.Errorf("the log does not name the Origin refused:\n%s", logs)
	}

	// A cookie signed with another token, and cookies that are not cookies.
	other, _, _ := newWizard(t, Deps{})
	other.d.Token = "another-setup-token-entirely"
	forged := &http.Cookie{Name: cookieName, Value: other.session(clk.t.Add(time.Hour))}
	for _, c := range []*http.Cookie{
		forged,
		{Name: cookieName, Value: "garbage"},
		{Name: cookieName, Value: "99999999999.AAAA"},
		{Name: cookieName, Value: ""},
	} {
		if rec := get(w, c); !isSignInForm(rec) {
			t.Errorf("cookie %q was accepted", c.Value)
		}
	}
	if strings.Contains(logs.String(), testToken) {
		t.Errorf("the log shows the token:\n%s", logs)
	}
}

func TestCookieOverPlainHTTP(t *testing.T) {
	w, _, _ := newWizard(t, Deps{BaseURL: "http://localhost:8080"})
	rec := httptest.NewRecorder()
	w.SignIn(rec, signInRequest(testToken, "http://localhost:8080"))
	cookies := rec.Result().Cookies()
	if rec.Code != http.StatusSeeOther || len(cookies) != 1 || cookies[0].Secure {
		t.Errorf("%d, cookies %+v", rec.Code, cookies)
	}
}

// A browser sends the origin with the host in lower case and no default
// port, however the base URL writes them.
func TestSignInOriginAsBrowsersSendIt(t *testing.T) {
	tests := []struct{ base, origin string }{
		{"https://PullCue.Example.com", "https://pullcue.example.com"},
		{"https://pullcue.example.com:443", "https://pullcue.example.com"},
		{"http://pullcue.example.com:80/pullcue", "http://pullcue.example.com"},
		{"https://pullcue.example.com:8443", "https://pullcue.example.com:8443"},
		{"http://[::1]:8080", "http://[::1]:8080"},
	}
	for _, tt := range tests {
		w, _, _ := newWizard(t, Deps{BaseURL: tt.base})
		rec := httptest.NewRecorder()
		w.SignIn(rec, signInRequest(testToken, tt.origin))
		if rec.Code != http.StatusSeeOther {
			t.Errorf("base %s, origin %s: %d", tt.base, tt.origin, rec.Code)
		}
	}
}

// githubError is GitHub answering with status.
func githubError(status int) error {
	return &githubapp.Error{Method: "GET", Path: "/app", Status: status}
}

func inst(login string, repos int) githubapp.InstallationCheck {
	return githubapp.InstallationCheck{Installation: githubapp.Installation{ID: 1, Account: githubapp.Account{Login: login}}, Repositories: repos}
}

func accepted(insts ...githubapp.InstallationCheck) *githubapp.AppCheck {
	return &githubapp.AppCheck{
		Registration:  githubapp.Registration{Slug: "pullcue-acme", Name: "PullCue acme", Owner: githubapp.Account{Login: "acme", Type: "Organization"}},
		Installations: insts,
	}
}

// installedOn is how a card or a screen writes an installation on the
// account login, with the rest of its sentence.
func installedOn(login, rest string) string {
	return `Installed on <a href="` + testWeb + "/" + login + `" target="_blank" rel="noopener">` + testWeb + "/" + login + "</a>" + rest
}

// The buttons and the small link that lead from a card to a half's screens.
func cardButton(path, text string) string {
	return `<a class="button" href="` + path + `">` + text + "</a>"
}

func startAgainLink(path string) string {
	return `<p class="small"><a href="` + path + `">Start again</a></p>`
}

func TestGitHubHalf(t *testing.T) {
	suspended := inst("acme", 0)
	suspended.SuspendedAt = time.Now()
	uncounted := inst("acme", 0)
	uncounted.RepositoriesErr = errors.New("count failed")
	differs := accepted(inst("acme", 2))
	differs.Differences = []string{"this version of PullCue needs the event status, and the GitHub App is not subscribed to it"}
	noList := accepted()
	noList.InstallationsErr = errors.New("GitHub GET /app/installations: 502 Bad Gateway")
	pill := `<p><a class="pill" href="` + testWeb + `/apps/pullcue-acme" target="_blank" rel="noopener">PullCue acme</a></p>`
	wrong := []string{`<div class="mark wrong" aria-hidden="true">&#10005;</div>`, `<p class="state wrong">Wrong</p>`, cardButton("/setup/github", "Start again")}
	working := []string{`<div class="mark done" aria-hidden="true">&#10003;</div>`, `<p class="state done">Working</p>`, pill,
		"proven later", startAgainLink("/setup/github")}

	tests := []struct {
		name    string
		half    Half
		check   *githubapp.AppCheck
		state   State
		want    []string
		notWant []string
	}{
		{"not set up", noGitHub, nil, NotSetUp, []string{`<div class="mark empty" aria-hidden="true"></div>`, `<p class="state empty">Not set up</p>`,
			"<p>Create the GitHub App here, then install it.</p>", cardButton("/setup/github", "Set up the GitHub App")},
			[]string{"not set:", "Start again", "What is left"}},
		{"some missing", Half{Names: githubNames, Missing: []string{"PULLCUE_GITHUB_WEBHOOK_SECRET"}}, nil, Wrong,
			append(wrong, `<p class="wrong">These variables are not set: PULLCUE_GITHUB_WEBHOOK_SECRET.`), nil},
		{"a key that does not parse", Half{Names: githubNames, Invalid: []string{"PULLCUE_GITHUB_PRIVATE_KEY: the key is not PEM"}}, nil, Wrong,
			append(wrong, "PULLCUE_GITHUB_PRIVATE_KEY: the key is not PEM"), nil},
		{"refused", allGitHub, &githubapp.AppCheck{Err: githubError(401)}, Wrong, append(wrong, "GitHub refused the App ID and private key"), nil},
		{"no app with the app ID", allGitHub, &githubapp.AppCheck{Err: githubError(404)}, Wrong,
			append(wrong, "No GitHub App has this App ID", "mistyped, or the GitHub App has been deleted"), []string{"could not check", "asks again"}},
		{"unreachable", allGitHub, &githubapp.AppCheck{Err: githubError(502)}, Wrong, append(wrong, "PullCue could not check the GitHub App with GitHub", "502"), nil},
		{"a difference", allGitHub, differs, Wrong, append(wrong, "This version of PullCue needs the event status, and the GitHub App is not subscribed to it.</p>",
			"<p>GitHub accepted the credentials of the GitHub App PullCue acme, owned by acme.</p>"), []string{"Working", "class=\"pill\""}},
		{"installations not listed", allGitHub, noList, Wrong, append(wrong, "could not list the GitHub App&#39;s installations"), nil},
		{"working, installed nowhere", allGitHub, accepted(), Working,
			append(working, "<p>The GitHub App is not installed anywhere yet.</p>"), []string{"Installed on", "What is left", "class=\"button\""}},
		{"working, two installations", allGitHub, accepted(inst("acme", 12), inst("octo", 1)), Working,
			append(working, installedOn("acme", " with 12 repositories available.</p>"), installedOn("octo", " with 1 repository available.</p>")),
			[]string{"not installed", "accepted the credentials"}},
		{"working, suspended", allGitHub, accepted(suspended), Working, append(working, installedOn("acme", ", suspended. Unsuspend it")), nil},
		{"working, not counted", allGitHub, accepted(uncounted), Working,
			append(working, installedOn("acme", ". Its repositories could not be counted: count failed.")), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, _, _ := newWizard(t, Deps{GitHubWeb: testWeb, GitHub: tt.half, GitHubCheck: tt.check})
			if g, _ := w.States(); g.State != tt.state {
				t.Errorf("state = %q, want %q (%q)", g.State, tt.state, g.Reasons)
			}
			body := gitHubSection(t, get(w, signIn(t, w)).Body.String())
			for _, s := range tt.want {
				if !strings.Contains(body, s) {
					t.Errorf("the card lacks %q:\n%s", s, body)
				}
			}
			for _, s := range tt.notWant {
				if strings.Contains(body, s) {
					t.Errorf("the card has %q:\n%s", s, body)
				}
			}
		})
	}
}

// gitHubSection and slackSection cut one half's card out of the setup
// home, from its section's start.
func gitHubSection(t *testing.T, body string) string {
	t.Helper()
	i, j := strings.Index(body, "<h2>GitHub App</h2>"), strings.Index(body, "<h2>Slack App</h2>")
	if i < 0 || j < i {
		t.Fatalf("no cards:\n%s", body)
	}
	return body[strings.LastIndex(body[:i], "<section"):strings.LastIndex(body[:j], "<section")]
}

func slackSection(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, "<h2>Slack App</h2>")
	if i < 0 {
		t.Fatalf("no Slack card:\n%s", body)
	}
	return body[strings.LastIndex(body[:i], "<section"):]
}

func slackAccepted() *slackapp.Check {
	return &slackapp.Check{
		Bot:       slackapp.TokenCheck{Given: true},
		App:       slackapp.TokenCheck{Given: true},
		Workspace: "Example",
		BotName:   "PullCue",
		Scopes:    []string{"commands"},
	}
}

func TestSlackHalf(t *testing.T) {
	refusedBot := slackAccepted()
	refusedBot.Bot = slackapp.TokenCheck{Given: true, Err: errors.New("invalid_auth"), Refused: true, Reason: "Slack does not recognise this bot token."}
	swapped := slackAccepted()
	swapped.App = slackapp.TokenCheck{Given: true, Err: errors.New("not_allowed_token_type"), Refused: true, Reason: "The two tokens may be swapped."}
	unreachable := slackAccepted()
	unreachable.Bot = slackapp.TokenCheck{Given: true, Err: errors.New("connection refused")}
	scopes := slackAccepted()
	scopes.MissingScopes = []string{"reactions:write"}
	orgLevel := slackAccepted()
	orgLevel.Install.OrgLevel = true
	orgLevel.Workspace = "Acme Grid"
	wrong := []string{`<div class="mark wrong" aria-hidden="true">&#10005;</div>`, `<p class="state wrong">Wrong</p>`, cardButton("/setup/slack", "Start again")}
	working := []string{`<div class="mark done" aria-hidden="true">&#10003;</div>`, `<p class="state done">Working</p>`, startAgainLink("/setup/slack")}

	tests := []struct {
		name    string
		half    Half
		check   *slackapp.Check
		state   State
		want    []string
		notWant []string
	}{
		{"not set up", noSlack, nil, NotSetUp, []string{`<div class="mark empty" aria-hidden="true"></div>`, `<p class="state empty">Not set up</p>`,
			"<p>Create the Slack App here, then install it.</p>", cardButton("/setup/slack", "Set up the Slack App")}, []string{"Start again"}},
		{"one missing", Half{Names: slackNames, Missing: []string{"PULLCUE_SLACK_APP_TOKEN"}}, nil, Wrong,
			append(wrong, "These variables are not set: PULLCUE_SLACK_APP_TOKEN."), nil},
		{"both set together with their files", Half{Names: slackNames, Invalid: []string{"PULLCUE_SLACK_BOT_TOKEN and PULLCUE_SLACK_BOT_TOKEN_FILE are both set"}}, nil, Wrong,
			append(wrong, "are both set"), nil},
		{"bot token refused", allSlack, refusedBot, Wrong, append(wrong, "does not recognise this bot token"), []string{"Connected"}},
		{"swapped", allSlack, swapped, Wrong, append(wrong, "may be swapped", "<p>Connected to the Example workspace as PullCue.</p>"), nil},
		{"unreachable", allSlack, unreachable, Wrong, append(wrong, "could not be asked about the bot token", "connection refused"), nil},
		{"a scope missing", allSlack, scopes, Wrong, append(wrong, "reactions:write"), nil},
		{"working", allSlack, slackAccepted(), Working,
			append(working, `<p>Connected to the Example workspace as <span class="pill">PullCue</span>.</p>`), []string{"Wrong", "class=\"button\""}},
		{"working, org-level", allSlack, orgLevel, Working,
			append(working, `<p>Connected to the Acme Grid organisation as <span class="pill">PullCue</span>.</p>`), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, _, _ := newWizard(t, Deps{Slack: tt.half, SlackCheck: tt.check})
			if _, s := w.States(); s.State != tt.state {
				t.Errorf("state = %q, want %q (%q)", s.State, tt.state, s.Reasons)
			}
			body := slackSection(t, get(w, signIn(t, w)).Body.String())
			for _, s := range tt.want {
				if !strings.Contains(body, s) {
					t.Errorf("the card lacks %q:\n%s", s, body)
				}
			}
			for _, s := range tt.notWant {
				if strings.Contains(body, s) {
					t.Errorf("the card has %q:\n%s", s, body)
				}
			}
		})
	}
}

// A check that could not reach the service is made again when the page is
// drawn, and a conclusive one is not.
func TestRecheck(t *testing.T) {
	var githubCalls, slackCalls int
	w, _, _ := newWizard(t, Deps{
		GitHubWeb:   testWeb,
		GitHub:      allGitHub,
		Slack:       allSlack,
		GitHubCheck: &githubapp.AppCheck{Err: githubError(503)},
		SlackCheck:  slackAccepted(),
		RecheckGitHub: func(context.Context) githubapp.AppCheck {
			githubCalls++
			return *accepted(inst("acme", 2))
		},
		RecheckSlack: func(context.Context) slackapp.Check {
			slackCalls++
			return *slackAccepted()
		},
	})
	if g, _ := w.States(); g.State != Wrong {
		t.Fatalf("before drawing: %q", g.State)
	}
	c := signIn(t, w)
	if rec := get(w, nil); !isSignInForm(rec) || githubCalls != 0 {
		t.Fatalf("the sign-in form checked again: %d calls", githubCalls)
	}
	body := get(w, c).Body.String()
	if githubCalls != 1 || !strings.Contains(gitHubSection(t, body), installedOn("acme", " with 2 repositories available.")) {
		t.Errorf("%d calls, page:\n%s", githubCalls, body)
	}
	_ = get(w, c)
	if githubCalls != 1 || slackCalls != 0 {
		t.Errorf("a conclusive check was made again: GitHub %d, Slack %d", githubCalls, slackCalls)
	}
	if g, s := w.States(); g.State != Working || s.State != Working {
		t.Errorf("states = %q, %q", g.State, s.State)
	}
}

// Setup mode verifies no signature, so what it does with a webhook is logged
// at Debug only.
func TestWebhookLoggedAtDebug(t *testing.T) {
	logs := &syncBuffer{}
	d := Deps{BaseURL: testBase, Token: testToken, GitHub: noGitHub, Slack: noSlack,
		Log: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	w := New(context.Background(), d)
	r := httptest.NewRequest(http.MethodPost, "/github/webhook", strings.NewReader(`{"zen":"x"}`))
	r.Header.Set("X-GitHub-Delivery", "guid-1")
	w.Webhook(httptest.NewRecorder(), r)
	if !strings.Contains(logs.String(), "level=DEBUG") || !strings.Contains(logs.String(), "github_delivery=guid-1") {
		t.Errorf("log: %s", logs)
	}
}

func TestOtherPaths(t *testing.T) {
	w, _, logs := newWizard(t, Deps{})

	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/github/webhook", strings.NewReader(`{"zen":"x"}`))
	r.Header.Set("X-GitHub-Event", "ping")
	r.Header.Set("X-GitHub-Delivery", "guid-1")
	w.Webhook(rec, r)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("webhook: %d", rec.Code)
	}
	if strings.Contains(logs.String(), "github_delivery=guid-1") {
		t.Errorf("a webhook in setup mode is logged at Info:\n%s", logs)
	}

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec = httptest.NewRecorder()
		w.Callback(rec, httptest.NewRequest(method, "/github/connect?state=x&code=y", nil))
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "PullCue is being set up") {
			t.Errorf("callback by %s: %d\n%s", method, rec.Code, rec.Body)
		}
		checkHeaders(t, rec)
	}

	rec = httptest.NewRecorder()
	w.Installed(rec, httptest.NewRequest(http.MethodGet, "/github/installed?installation_id=1&setup_action=install", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup/github/installed" {
		t.Errorf("installed: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
}

// No answer of the wizard, nor its log, holds the setup token.
func TestNoSecretInAnswers(t *testing.T) {
	w, _, logs := newWizard(t, Deps{GitHub: allGitHub, GitHubCheck: accepted(inst("acme", 1)), Slack: allSlack, SlackCheck: slackAccepted()})
	c := signIn(t, w)
	reqs := []func() *httptest.ResponseRecorder{
		func() *httptest.ResponseRecorder { return slackGet(w, c) },
		func() *httptest.ResponseRecorder { return slackInstallGet(w, c) },
		func() *httptest.ResponseRecorder { return slackSecretsGet(w, c) },
		func() *httptest.ResponseRecorder { return slackManualGet(w, c) },
		func() *httptest.ResponseRecorder { return slackSaved(w, c, testOrigin) },
		func() *httptest.ResponseRecorder { return get(w, nil) },
		func() *httptest.ResponseRecorder { return get(w, c) },
		func() *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			w.SignIn(rec, signInRequest(testToken, testOrigin))
			return rec
		},
		func() *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			w.SignIn(rec, signInRequest("wrong-token-wrong-token", testOrigin))
			return rec
		},
		func() *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			w.Callback(rec, httptest.NewRequest(http.MethodGet, "/github/connect", nil))
			return rec
		},
		func() *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			w.Webhook(rec, httptest.NewRequest(http.MethodPost, "/github/webhook", nil))
			return rec
		},
	}
	for i, do := range reqs {
		rec := do()
		var all strings.Builder
		_ = rec.Header().Write(&all)
		_, _ = io.Copy(&all, rec.Body)
		if strings.Contains(all.String(), testToken) {
			t.Errorf("answer %d holds the setup token", i)
		}
	}
	if strings.Contains(logs.String(), testToken) {
		t.Errorf("the log holds the setup token:\n%s", logs)
	}
}

var (
	metaReferrerRE = regexp.MustCompile(`<meta name="referrer" content="([^"]*)">`)
	formRE         = regexp.MustCompile(`<form method="(get|post)" action="([^"]*)"[^>]*>`)
	anchorRE       = regexp.MustCompile(`<a href="([^"]*)"`)
)

// originOnPost is the Origin header a browser sends with a form's POST from
// a page at from to a page at to, both origins, when the page's referrer
// policy is policy. It follows the Fetch standard's "append a request
// `Origin` header": a form's POST is a navigation, not a CORS request, so
// the referrer policy decides, and "no-referrer" makes the header "null"
// even for a POST to the page's own origin.
func originOnPost(policy, from, to string) string {
	switch policy {
	case "no-referrer":
		return "null"
	case "same-origin":
		if from != to {
			return "null"
		}
	case "", "no-referrer-when-downgrade", "strict-origin", "strict-origin-when-cross-origin":
		if strings.HasPrefix(from, "https:") && !strings.HasPrefix(to, "https:") {
			return "null"
		}
	case "origin", "origin-when-cross-origin", "unsafe-url":
	default:
		return "null"
	}
	return from
}

// sendsReferrer reports whether a browser sends a Referer header from a page
// at from to a page at to, both origins, under the referrer policy.
func sendsReferrer(policy, from, to string) bool {
	switch policy {
	case "no-referrer":
		return false
	case "same-origin":
		return from == to
	}
	return true
}

// Every form on the setup pages that posts back to PullCue must reach the
// Origin check with PullCue's own origin, as a real browser sends it, and
// nothing that leaves PullCue may carry a referrer. A browser takes the
// page's referrer policy from its meta element, or else from its header,
// and under "no-referrer" it sends "Origin: null" with every form's POST,
// which the check refuses: requests made by hand with an Origin header
// cannot show that.
func TestBrowserFormsPassTheOriginCheck(t *testing.T) {
	f := newFakeGitHub(t)
	w, _, _ := flowWizard(t, f)
	pages := map[string]*httptest.ResponseRecorder{"sign-in": get(w, nil)}
	wrong := httptest.NewRecorder()
	w.SignIn(wrong, signInRequest("not-the-setup-token-at-all", testOrigin))
	pages["wrong token"] = wrong
	refused := httptest.NewRecorder()
	w.SignIn(refused, signInRequest(testToken, "null"))
	pages["refused"] = refused

	// Signing in as a browser would from the sign-in page.
	policy := pagePolicy(pages["sign-in"])
	rec := httptest.NewRecorder()
	w.SignIn(rec, signInRequest(testToken, originOnPost(policy, testOrigin, testOrigin)))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("sign-in from the page under %q: %d", policy, rec.Code)
	}
	c := rec.Result().Cookies()[0]
	pages["both halves not set up"] = get(w, c)
	pages["create the Slack App"] = slackGet(w, c)
	pages["the Slack tokens"] = slackManualGet(w, c)
	pages["create the GitHub App"] = githubGet(w, c)
	if rec := created(w, "code-1", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	pages["the block"] = secretsGet(w, c)
	pages["the GitHub App in progress"] = get(w, c)
	pages["install the app"] = installGet(w, c)

	posts, away := 0, 0
	for name, rec := range pages {
		checkHeaders(t, rec)
		policy := pagePolicy(rec)
		body := rec.Body.String()
		page, _ := url.Parse(testBase + Path)
		targets := map[string]string{}
		for _, m := range formRE.FindAllStringSubmatch(body, -1) {
			targets[html.UnescapeString(m[2])] = m[1]
		}
		for _, m := range anchorRE.FindAllStringSubmatch(body, -1) {
			targets[html.UnescapeString(m[1])] = "link"
		}
		for target, method := range targets {
			u, err := page.Parse(target)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
				continue
			}
			to := u.Scheme + "://" + u.Host
			if to != testOrigin {
				away++
				if sendsReferrer(policy, testOrigin, to) {
					t.Errorf("%s: %s to %s sends a referrer under %q", name, method, target, policy)
				}
				continue
			}
			if method != "post" {
				continue
			}
			posts++
			r := httptest.NewRequest(http.MethodPost, u.Path, nil)
			r.Header.Set("Origin", originOnPost(policy, testOrigin, to))
			if !w.sameOrigin(r) {
				t.Errorf("%s: a browser's POST to %s carries Origin %q under %q, which the check refuses", name, target, r.Header.Get("Origin"), policy)
			}
		}
	}
	// Sign-in twice, I have saved it, Create the Slack App, Check the
	// tokens; Create the GitHub App and Install the GitHub App leave PullCue.
	if posts < 5 || away < 2 {
		t.Errorf("%d forms posting to PullCue and %d targets elsewhere: the pages changed", posts, away)
	}
}

// pagePolicy is the referrer policy a browser applies to a page: its meta
// element's, or else its header's.
func pagePolicy(rec *httptest.ResponseRecorder) string {
	if m := metaReferrerRE.FindStringSubmatch(rec.Body.String()); m != nil {
		return m[1]
	}
	return rec.Header().Get("Referrer-Policy")
}
