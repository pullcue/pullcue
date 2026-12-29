// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package signin

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/signed"
	"github.com/pullcue/pullcue/internal/status"
)

const (
	testSecret = "test-client-secret"
	testCode   = "the-code"
	// base is the address the test browser uses.
	base = "https://pullcue.example"
	// protected is what the protected page says.
	protected = "the status page"
)

var (
	start   = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	octocat = Account{ID: 101, Login: "octocat", Type: "User"}
)

// harness is a Gate with fakes around it, and one browser that keeps cookies
// as a real one does. Its clock moves only when a test moves it.
type harness struct {
	gate *Gate
	jar  *cookiejar.Jar
	log  bytes.Buffer
	now  time.Time

	// acct and exchangeErr are what the exchange answers, and may and mayErr
	// what the question "may this account" does.
	acct        Account
	exchangeErr error
	may         bool
	mayErr      error
	// limited is whether there have been too many sign-ins, and counted how
	// many were counted.
	limited bool
	counted int

	// codes are the codes exchanged, and asked the accounts asked about.
	codes []string
	asked []Account
	// drawn is how often the protected page was drawn.
	drawn int
	// secrets are the values that no page and no log line may hold.
	secrets []string
}

// AuthorizeURL and Exchange make the harness the OAuth flow.
func (h *harness) AuthorizeURL(state string) string {
	return "https://github.example/login/oauth/authorize?" + url.Values{"state": {state}}.Encode()
}

func (h *harness) Exchange(_ context.Context, code string) (Account, error) {
	h.codes = append(h.codes, code)
	return h.acct, h.exchangeErr
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{now: start, acct: octocat, may: true, secrets: []string{testCode, testSecret}}
	h.forgetCookies(t)
	h.restart(t, true)
	t.Cleanup(func() {
		for _, s := range h.secrets {
			if strings.Contains(h.log.String(), s) {
				t.Errorf("the log holds the secret value %q:\n%s", s, h.log.String())
			}
		}
	})
	return h
}

// restart replaces the Gate with a new one, as a restart or another copy of
// PullCue would.
func (h *harness) restart(t *testing.T, secure bool) {
	t.Helper()
	h.gate = NewGate(Deps{
		OAuth:  h,
		Signer: newSigner(t, testSecret),
		May: func(_ context.Context, a Account) (bool, error) {
			h.asked = append(h.asked, a)
			return h.may, h.mayErr
		},
		Allow: func() bool {
			h.counted++
			return !h.limited
		},
		Secure: secure,
		Now:    func() time.Time { return h.now },
		Log:    slog.New(slog.NewTextHandler(&h.log, nil)),
	})
}

// forgetCookies gives the harness another browser.
func (h *harness) forgetCookies(t *testing.T) {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	h.jar = jar
}

func newSigner(t *testing.T, secret string) *signed.Signer {
	t.Helper()
	s, err := NewSigner(secret)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sign(t *testing.T, s *signed.Signer, kind signed.Kind, value any, expires time.Time) string {
	t.Helper()
	tok, err := s.Sign(kind, value, expires)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// answer is what the browser got for one request.
type answer struct {
	status  int
	header  http.Header
	cookies []*http.Cookie
	body    string
}

// get serves a path to the browser and keeps the cookies it is given. It
// checks that the answer's body holds no secret value.
func (h *harness) get(t *testing.T, target string) answer {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", h.gate.Protect(func(w http.ResponseWriter, _ *http.Request) {
		h.drawn++
		_, _ = io.WriteString(w, protected)
	}))
	mux.HandleFunc("GET /status/signin", h.gate.Start)
	mux.HandleFunc("GET /github/connect", h.gate.Callback)

	u, err := url.Parse(base + target)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, u.String(), nil)
	for _, c := range h.jar.Cookies(u) {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	resp := w.Result()
	defer func() { _ = resp.Body.Close() }()
	a := answer{status: resp.StatusCode, header: resp.Header, cookies: resp.Cookies(), body: w.Body.String()}
	h.jar.SetCookies(u, a.cookies)
	for _, c := range a.cookies {
		if c.Value != "" {
			h.secrets = append(h.secrets, c.Value)
		}
	}
	if loc, err := resp.Location(); err == nil && loc.Query().Get("state") != "" {
		h.secrets = append(h.secrets, loc.Query().Get("state"))
	}
	for _, s := range h.secrets {
		if strings.Contains(a.body, s) {
			t.Errorf("the answer to %s holds the secret value %q", u.Path, s)
		}
	}
	return a
}

// begin starts a sign-in and returns the state sent to GitHub.
func (h *harness) begin(t *testing.T) string {
	t.Helper()
	resp := h.get(t, StartPath)
	loc, err := url.Parse(resp.header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	state := loc.Query().Get("state")
	if resp.status != http.StatusSeeOther || state == "" {
		t.Fatalf("the start answered %d with %q", resp.status, loc)
	}
	return state
}

// callback serves GitHub's redirect with the test's code and state.
func (h *harness) callback(t *testing.T, state string) answer {
	t.Helper()
	h.secrets = append(h.secrets, state)
	return h.get(t, callbackPath+"?"+url.Values{"code": {testCode}, "state": {state}}.Encode())
}

// setCookie puts a cookie in the browser.
func (h *harness) setCookie(name, value, path string) {
	u, _ := url.Parse(base + path)
	h.jar.SetCookies(u, []*http.Cookie{{Name: name, Value: value, Path: path}})
	if value != "" {
		h.secrets = append(h.secrets, value)
	}
}

// cookies names the cookies the browser would send to a path.
func (h *harness) cookies(path string) []string {
	u, _ := url.Parse(base + path)
	var names []string
	for _, c := range h.jar.Cookies(u) {
		names = append(names, c.Name)
	}
	return names
}

// logLines are the lines logged, without their time.
func (h *harness) logLines() []string {
	var out []string
	for line := range strings.Lines(h.log.String()) {
		_, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		out = append(out, rest)
	}
	return out
}

var (
	titleTag = regexp.MustCompile(`<title>([^<]*)</title>`)
	heading  = regexp.MustCompile(`<h1>([^<]*)</h1>`)
	lineTag  = regexp.MustCompile(`<p>([^<]*)</p>`)
	linkTag  = regexp.MustCompile(`<a href="([^"]*)">([^<]*)</a>`)
)

// wantPage checks a page's status, headers and whole text. linkTo is the path
// and the text of its link, or nothing.
func wantPage(t *testing.T, resp answer, status int, title string, lines []string, linkTo ...string) {
	t.Helper()
	body := resp.body
	if resp.status != status {
		t.Errorf("status %d, want %d", resp.status, status)
	}
	for name, want := range map[string]string{
		"Content-Type":            "text/html; charset=utf-8",
		"Cache-Control":           "no-store",
		"Referrer-Policy":         "no-referrer",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'",
	} {
		if got := resp.header.Get(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	for _, re := range []*regexp.Regexp{titleTag, heading} {
		if m := re.FindStringSubmatch(body); m == nil || html.UnescapeString(m[1]) != title {
			t.Errorf("%v found %q, want %q", re, m, title)
		}
	}
	var gotLines []string
	for _, m := range lineTag.FindAllStringSubmatch(body, -1) {
		gotLines = append(gotLines, html.UnescapeString(m[1]))
	}
	if !slices.Equal(gotLines, lines) {
		t.Errorf("lines %q, want %q", gotLines, lines)
	}
	var gotLink []string
	for _, m := range linkTag.FindAllStringSubmatch(body, -1) {
		gotLink = append(gotLink, m[1:]...)
	}
	if !slices.Equal(gotLink, linkTo) {
		t.Errorf("link %q, want %q", gotLink, linkTo)
	}
	if n := strings.Count(body, "<a"); n != len(linkTo)/2 {
		t.Errorf("%d links", n)
	}
	for _, tag := range []string{"<form", "<script", "<img", "<link", "http:", "https:"} {
		if strings.Contains(body, tag) {
			t.Errorf("the page holds %s:\n%s", tag, body)
		}
	}
}

func wantSignInPage(t *testing.T, resp answer) {
	t.Helper()
	wantPage(t, resp, http.StatusUnauthorized, "PullCue status",
		[]string{"Sign in with GitHub to see this page."}, "/status/signin", "Sign in with GitHub")
}

// wantRedirect checks a redirect, which has no body.
func wantRedirect(t *testing.T, resp answer) *url.URL {
	t.Helper()
	if resp.status != http.StatusSeeOther || resp.body != "" {
		t.Errorf("status %d with the body %q, want an empty 303", resp.status, resp.body)
	}
	if resp.header.Get("Cache-Control") != "no-store" || resp.header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("headers %v", resp.header)
	}
	u, err := url.Parse(resp.header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// wantCookie finds a cookie the answer sets and checks its attributes.
func wantCookie(t *testing.T, resp answer, name, path string, maxAge int, secure bool) string {
	t.Helper()
	for _, c := range resp.cookies {
		if c.Name != name {
			continue
		}
		if c.Path != path || c.MaxAge != maxAge || c.Domain != "" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure != secure {
			t.Errorf("cookie %s: path %q, max age %d, domain %q, http only %t, same site %d, secure %t",
				name, c.Path, c.MaxAge, c.Domain, c.HttpOnly, c.SameSite, c.Secure)
		}
		return c.Value
	}
	t.Fatalf("no cookie %s in %v", name, resp.header.Values("Set-Cookie"))
	return ""
}

// The paths the cookies and the links use are those PullCue serves the status
// page and GitHub's redirect at.
func TestPaths(t *testing.T) {
	if pagePath != status.Path || callbackPath != githubapp.ConnectPath {
		t.Errorf("the page is at %s and the callback at %s, want %s and %s", pagePath, callbackPath, status.Path, githubapp.ConnectPath)
	}
}

func TestWholeFlow(t *testing.T) {
	h := newHarness(t)
	resp := h.get(t, "/status")
	wantSignInPage(t, resp)
	if len(resp.cookies) != 0 {
		t.Errorf("the sign-in page set %v", resp.cookies)
	}

	// Nothing is kept in memory, so each step may be another copy's.
	h.restart(t, true)
	state := h.begin(t)
	h.restart(t, true)
	if loc := wantRedirect(t, h.callback(t, state)); loc.String() != "/status" {
		t.Errorf("the callback redirects to %q", loc)
	}
	if len(h.codes) != 1 || h.codes[0] != testCode {
		t.Errorf("exchanged %q", h.codes)
	}
	if len(h.asked) != 1 || h.asked[0] != octocat {
		t.Errorf("asked about %v", h.asked)
	}
	if got := h.cookies(callbackPath); len(got) != 0 {
		t.Errorf("after signing in the callback still gets %q", got)
	}
	if got := h.cookies("/status"); !slices.Equal(got, []string{"pullcue_status"}) {
		t.Errorf("after signing in the page gets %q", got)
	}

	h.restart(t, true)
	resp = h.get(t, "/status")
	if resp.status != http.StatusOK || resp.body != protected {
		t.Errorf("signed in, the page is %d %q", resp.status, resp.body)
	}
	if want := []string{`level=INFO msg="signed in to the status page" github_login=octocat`}; !slices.Equal(h.logLines(), want) {
		t.Errorf("logged %q, want %q", h.logLines(), want)
	}
}

func TestStart(t *testing.T) {
	for _, secure := range []bool{true, false} {
		t.Run(fmt.Sprintf("secure %t", secure), func(t *testing.T) {
			h := newHarness(t)
			h.restart(t, secure)
			resp := h.get(t, "/status/signin")
			value := wantCookie(t, resp, "pullcue_status_state", "/github/connect", 600, secure)
			loc := wantRedirect(t, resp)
			if loc.Host != "github.example" || loc.Path != "/login/oauth/authorize" {
				t.Errorf("redirects to %q", loc)
			}
			if len(resp.cookies) != 1 || !resp.cookies[0].Expires.Equal(start.Add(10*time.Minute)) {
				t.Errorf("cookies %v", resp.cookies)
			}
			state := loc.Query().Get("state")
			var v stateValue
			if err := h.gate.signer.Verify("status-state", state, start.Add(10*time.Minute-time.Second), &v); err != nil {
				t.Fatal(err)
			}
			if v.Value != value || len(value) < 26 {
				t.Errorf("the state holds %q and the cookie %q", v.Value, value)
			}
			if err := h.gate.signer.Verify("status-state", state, start.Add(10*time.Minute), &v); !errors.Is(err, signed.ErrExpired) {
				t.Errorf("after 10 minutes the state gives %v", err)
			}
			if second := wantCookie(t, h.get(t, "/status/signin"), "pullcue_status_state", "/github/connect", 600, secure); second == value {
				t.Error("two sign-ins share a value")
			}
		})
	}
}

func TestSessionCookie(t *testing.T) {
	for _, secure := range []bool{true, false} {
		t.Run(fmt.Sprintf("secure %t", secure), func(t *testing.T) {
			h := newHarness(t)
			h.restart(t, secure)
			resp := h.callback(t, h.begin(t))
			session := wantCookie(t, resp, "pullcue_status", "/status", 12*60*60, secure)
			if cleared := wantCookie(t, resp, "pullcue_status_state", "/github/connect", -1, secure); cleared != "" {
				t.Errorf("the state cookie is cleared with the value %q", cleared)
			}
			for _, c := range resp.cookies {
				if c.Name == "pullcue_status" && !c.Expires.Equal(start.Add(12*time.Hour)) {
					t.Errorf("the session cookie expires at %v", c.Expires)
				}
			}
			var v sessionValue
			if err := h.gate.signer.Verify("status-session", session, start, &v); err != nil {
				t.Fatal(err)
			}
			if v != (sessionValue{GitHubID: 101, Login: "octocat"}) {
				t.Errorf("the session holds %+v", v)
			}
		})
	}
}

// tryLaterText is the line of both pages that say GitHub failed.
const tryLaterText = "Try again in a moment. If it keeps failing, whoever runs PullCue can open the status page on its local port, which needs no sign-in."

func TestCallbackRefuses(t *testing.T) {
	const expiredTitle = "This sign-in has expired, or was started in another browser"
	nothing := []string{"Nothing was changed."}
	again := []string{"/status", "Try again"}

	// exchanged and asked are whether the callback got as far as exchanging
	// the code, and as far as asking about the account.
	tests := []struct {
		name string
		// arrange changes the harness after the sign-in started, and may
		// replace the state.
		arrange   func(t *testing.T, h *harness, state string) string
		query     string
		status    int
		title     string
		lines     []string
		link      []string
		log       string
		exchanged bool
		asked     bool
		// counted is whether it was counted against the limit though the code
		// was not exchanged.
		counted bool
	}{
		{
			name: "GitHub sent an error", query: "&error=access_denied",
			status: 400, title: "GitHub did not sign you in", lines: nothing, link: again,
			log: `level=INFO msg="sign-in to the status page not completed" reason="PullCue was not authorised on GitHub"`,
		},
		{
			name: "GitHub sent an error that is not the person's doing", query: "&error=redirect_uri_mismatch&error_description=The+redirect_uri+MUST+match",
			status: 400, title: "GitHub did not sign you in", lines: nothing, link: again,
			log: `level=INFO msg="sign-in to the status page not completed" reason="PullCue was not authorised on GitHub"`,
		},
		{
			name: "an error is looked at before the state", query: "&error=access_denied",
			arrange: func(_ *testing.T, h *harness, state string) string { h.now = h.now.Add(time.Hour); return state },
			status:  400, title: "GitHub did not sign you in", lines: nothing, link: again,
			log: `level=INFO msg="sign-in to the status page not completed" reason="PullCue was not authorised on GitHub"`,
		},
		{
			name:    "the state has expired",
			arrange: func(_ *testing.T, h *harness, state string) string { h.now = h.now.Add(10 * time.Minute); return state },
			status:  400, title: expiredTitle, lines: nothing, link: again,
			log: `level=INFO msg="sign-in to the status page not completed" reason="the sign-in took too long"`,
		},
		{
			name: "the expiry is looked at before the cookie",
			arrange: func(t *testing.T, h *harness, state string) string {
				h.now = h.now.Add(10 * time.Minute)
				h.forgetCookies(t)
				return state
			},
			status: 400, title: expiredTitle, lines: nothing, link: again,
			log: `level=INFO msg="sign-in to the status page not completed" reason="the sign-in took too long"`,
		},
		{
			name: "the state was signed with another secret",
			arrange: func(t *testing.T, h *harness, _ string) string {
				h.setCookie(stateCookie, "forged-value", callbackPath)
				return sign(t, newSigner(t, "other-secret"), kindState, stateValue{Value: "forged-value"}, start.Add(time.Minute))
			},
			status: 400, title: expiredTitle, lines: nothing, link: again,
			log: `level=INFO msg="sign-in to the status page not completed" reason="the address is not valid"`,
		},
		{
			name: "a session sent as the state",
			arrange: func(t *testing.T, h *harness, _ string) string {
				return sign(t, h.gate.signer, kindSession, sessionValue{GitHubID: 101, Login: "octocat"}, start.Add(time.Hour))
			},
			status: 400, title: expiredTitle, lines: nothing, link: again,
			log: `level=INFO msg="sign-in to the status page not completed" reason="the address is not valid"`,
		},
		{
			name:    "another browser",
			arrange: func(t *testing.T, h *harness, state string) string { h.forgetCookies(t); return state },
			status:  400, title: expiredTitle, lines: nothing, link: again,
			log: `level=INFO msg="sign-in to the status page not completed" reason="another browser started the sign-in"`,
		},
		{
			name: "a browser that started another sign-in",
			arrange: func(t *testing.T, h *harness, state string) string {
				h.begin(t)
				return state
			},
			status: 400, title: expiredTitle, lines: nothing, link: again,
			log: `level=INFO msg="sign-in to the status page not completed" reason="another browser started the sign-in"`,
		},
		{
			name: "an empty cookie",
			arrange: func(_ *testing.T, h *harness, state string) string {
				h.setCookie(stateCookie, "", callbackPath)
				return state
			},
			status: 400, title: expiredTitle, lines: nothing, link: again,
			log: `level=INFO msg="sign-in to the status page not completed" reason="another browser started the sign-in"`,
		},
		{
			name:    "too many sign-ins",
			arrange: func(_ *testing.T, h *harness, state string) string { h.limited = true; return state },
			status:  429, title: "Too many sign-ins in the last minute",
			lines:   []string{"Try again in a minute. If it keeps failing, whoever runs PullCue can open the status page on its local port, which needs no sign-in."},
			link:    again,
			log:     `level=WARN msg="sign-in to the status page not completed" reason="too many sign-ins in the last minute"`,
			counted: true,
		},
		{
			name: "the code could not be exchanged",
			arrange: func(_ *testing.T, h *harness, state string) string {
				h.exchangeErr = errors.New("incorrect_client_credentials")
				return state
			},
			status: 502, title: "PullCue could not confirm your GitHub account", lines: []string{tryLaterText}, link: again,
			log:       `level=ERROR msg="sign-in to the status page not completed" reason="could not ask GitHub who it is" err=incorrect_client_credentials`,
			exchanged: true,
		},
		{
			name: "GitHub's return is loaded again",
			arrange: func(_ *testing.T, h *harness, state string) string {
				h.exchangeErr = fmt.Errorf("%w: bad_verification_code", ErrCodeRefused)
				return state
			},
			status: 502, title: "PullCue could not confirm your GitHub account", lines: []string{tryLaterText}, link: again,
			log:       `level=INFO msg="sign-in to the status page not completed" reason="GitHub's answer is old or was used already"`,
			exchanged: true,
		},
		{
			name: "a bot",
			arrange: func(_ *testing.T, h *harness, state string) string {
				h.acct = Account{ID: 102, Login: "hubot", Type: "Bot"}
				return state
			},
			status: 400, title: "Bot accounts cannot sign in", lines: []string{"Sign in to GitHub as a person."}, link: again,
			log:       `level=INFO msg="sign-in to the status page not completed" github_login=hubot reason="the GitHub account is a bot"`,
			exchanged: true,
		},
		{
			name:    "an account that may not",
			arrange: func(_ *testing.T, h *harness, state string) string { h.may = false; return state },
			status:  403, title: "@octocat may not see this page",
			lines:     []string{"It is for the people who look after this PullCue. If that is you, ask whoever runs it."},
			log:       `level=INFO msg="sign-in to the status page not completed" github_login=octocat reason="the account may not see the page"`,
			exchanged: true, asked: true,
		},
		{
			name: "an account that could not be checked",
			arrange: func(_ *testing.T, h *harness, state string) string {
				// An error wins, whatever comes with it.
				h.may, h.mayErr = true, errors.New("the GitHub App is not installed on acme")
				return state
			},
			status: 502, title: "PullCue could not check whether @octocat may see this page", lines: []string{tryLaterText}, link: again,
			log:       `level=ERROR msg="sign-in to the status page not completed" github_login=octocat reason="could not check whether the account may see the page" err="the GitHub App is not installed on acme"`,
			exchanged: true, asked: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			state := h.begin(t)
			if tt.arrange != nil {
				state = tt.arrange(t, h, state)
			}
			h.secrets = append(h.secrets, state)
			resp := h.get(t, callbackPath+"?"+url.Values{"code": {testCode}, "state": {state}}.Encode()+tt.query)
			wantPage(t, resp, tt.status, tt.title, tt.lines, tt.link...)
			if len(resp.cookies) != 0 {
				t.Errorf("a refused sign-in set %v", resp.header.Values("Set-Cookie"))
			}
			if got := h.logLines(); !slices.Equal(got, []string{tt.log}) {
				t.Errorf("logged %q, want %q", got, tt.log)
			}
			if (len(h.codes) == 1) != tt.exchanged || (len(h.asked) == 1) != tt.asked {
				t.Errorf("exchanged %d codes and asked about %d accounts", len(h.codes), len(h.asked))
			}
			if (h.counted == 1) != (tt.exchanged || tt.counted) {
				t.Errorf("counted %d sign-ins", h.counted)
			}
			wantSignInPage(t, h.get(t, "/status"))
			if h.drawn != 0 {
				t.Error("a refused sign-in saw the page")
			}
		})
	}
}

// A page that the person closed before GitHub had answered is no failure.
func TestBrowserGoesAway(t *testing.T) {
	gone := fmt.Errorf("asking GitHub: %w", context.Canceled)
	for name, change := range map[string]func(*harness){
		"while the code is exchanged":             func(h *harness) { h.exchangeErr = gone },
		"while GitHub is asked about the account": func(h *harness) { h.mayErr = gone },
	} {
		h := newHarness(t)
		change(h)
		h.callback(t, h.begin(t))
		if got := h.logLines(); len(got) != 1 || !strings.HasPrefix(got[0], `level=INFO msg="sign-in to the status page not completed"`) ||
			!strings.Contains(got[0], "the browser went away") {
			t.Errorf("%s: logged %q", name, got)
		}
	}
}

func TestStateLastsTenMinutes(t *testing.T) {
	h := newHarness(t)
	state := h.begin(t)
	h.now = start.Add(10*time.Minute - time.Second)
	if loc := wantRedirect(t, h.callback(t, state)); loc.String() != "/status" {
		t.Errorf("redirects to %q", loc)
	}
}

func TestSession(t *testing.T) {
	value := sessionValue{GitHubID: 101, Login: "octocat"}
	good := func(t *testing.T) string {
		return sign(t, newSigner(t, testSecret), kindSession, value, start.Add(12*time.Hour))
	}
	linkingSigner, err := signed.NewSigner(testSecret, "pullcue linking signer v1")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		cookie func(t *testing.T) string
		after  time.Duration
		want   bool
	}{
		{name: "good", cookie: good, want: true},
		{name: "in its last second", cookie: good, after: 12*time.Hour - time.Second, want: true},
		{name: "expired", cookie: good, after: 12 * time.Hour},
		{name: "empty", cookie: func(*testing.T) string { return "" }},
		{name: "rubbish", cookie: func(*testing.T) string { return "rubbish" }},
		{name: "a state", cookie: func(t *testing.T) string {
			return sign(t, newSigner(t, testSecret), kindState, value, start.Add(time.Hour))
		}},
		{name: "signed with another secret", cookie: func(t *testing.T) string {
			return sign(t, newSigner(t, "other-secret"), kindSession, value, start.Add(time.Hour))
		}},
		{name: "signed under another label", cookie: func(t *testing.T) string {
			return sign(t, linkingSigner, kindSession, value, start.Add(time.Hour))
		}},
		{name: "cut short", cookie: func(t *testing.T) string { s := good(t); return s[:len(s)-4] }},
		{name: "without its signature", cookie: func(t *testing.T) string { s, _, _ := strings.Cut(good(t), "."); return s }},
		{name: "with another expiry", cookie: func(t *testing.T) string {
			_, sig, _ := strings.Cut(good(t), ".")
			enc, _, _ := strings.Cut(sign(t, newSigner(t, "other-secret"), kindSession, value, start.Add(99*time.Hour)), ".")
			return enc + "." + sig
		}},
		{name: "not signed", cookie: func(*testing.T) string {
			return base64.RawURLEncoding.EncodeToString([]byte(`{"kind":"status-session","exp":9999999999,"value":{}}`)) + "."
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.setCookie("pullcue_status", tt.cookie(t), "/status")
			h.now = start.Add(tt.after)
			resp := h.get(t, "/status")
			if !tt.want {
				wantSignInPage(t, resp)
			} else if resp.status != http.StatusOK {
				t.Errorf("status %d", resp.status)
			}
			if (h.drawn == 1) != tt.want {
				t.Errorf("the page was drawn %d times", h.drawn)
			}
			if h.log.Len() != 0 {
				t.Errorf("logged %s", h.log.String())
			}
		})
	}
}

// TestLoginIsEscaped gives a login that GitHub would never allow.
func TestLoginIsEscaped(t *testing.T) {
	const login = "x</title><script>alert(1)</script>\"'&\nlevel=ERROR"
	for _, mayErr := range []error{nil, errors.New("no")} {
		h := newHarness(t)
		h.acct.Login, h.may, h.mayErr = login, false, mayErr
		resp := h.callback(t, h.begin(t))
		body := resp.body
		if strings.Contains(body, "<script") || strings.Count(body, "</title>") != 1 {
			t.Errorf("the login is not escaped:\n%s", body)
		}
		if n := strings.Count(body, "x&lt;/title&gt;&lt;script&gt;"); n != 2 {
			t.Errorf("the login is shown %d times, want in the title and the heading:\n%s", n, body)
		}
		if n := len(h.logLines()); n != 1 {
			t.Errorf("the login made %d log lines:\n%s", n, h.log.String())
		}
	}
}

func TestOwns(t *testing.T) {
	h := newHarness(t)
	state := h.begin(t)
	linkingSigner, err := signed.NewSigner(testSecret, "pullcue linking signer v1")
	if err != nil {
		t.Fatal(err)
	}
	expires := start.Add(10 * time.Minute)
	tests := []struct {
		name  string
		state string
		after time.Duration
		want  bool
	}{
		{"a sign-in state", state, 0, true},
		{"an expired one", state, time.Hour, true},
		{"a linking state", sign(t, linkingSigner, "state", stateValue{Value: "x"}, expires), 0, false},
		{"an expired linking state", sign(t, linkingSigner, "state", stateValue{Value: "x"}, expires), time.Hour, false},
		{"a session", sign(t, h.gate.signer, kindSession, sessionValue{}, expires), 0, false},
		{"one signed with another secret", sign(t, newSigner(t, "other-secret"), kindState, stateValue{Value: "x"}, expires), 0, false},
		{"rubbish", "rubbish", 0, false},
		{"nothing", "", 0, false},
	}
	for _, tt := range tests {
		h.now = start.Add(tt.after)
		if got := h.gate.Owns(tt.state); got != tt.want {
			t.Errorf("%s: Owns = %t, want %t", tt.name, got, tt.want)
		}
	}
}
