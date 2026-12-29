// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/signin"
	"github.com/pullcue/pullcue/internal/status"
)

// The installations a site can have.
const (
	onAcme     = `{"id":7,"account":{"login":"Acme","id":70,"type":"Organization"}}`
	onGlobex   = `{"id":8,"account":{"login":"globex","id":80,"type":"Organization"}}`
	onBroken   = `{"id":9,"account":{"login":"broken","id":90,"type":"Organization"}}`
	onHubot    = `{"id":6,"account":{"login":"hubot","id":60,"type":"User"}}`
	onStranger = `{"id":5,"account":{"login":"stranger","id":50,"type":"Organization"}}`
)

// gitHubSite stands in for GitHub: its API, its authorisation page and its token
// exchange. Acme has the team platform, with octocat in it. monalisa is in
// globex alone. GitHub answers 502 for anything about the organisation broken.
type gitHubSite struct {
	*httptest.Server
	// owner owns the app, and installations are where it is installed.
	owner, installations string

	mu sync.Mutex
	// user is who is signed in to GitHub in the browser.
	user string
	// listDown is whether GitHub fails to list the installations.
	listDown bool
	// requests are the method and path of every request so far.
	requests []string
}

const (
	siteCode  = "the-oauth-code"
	siteToken = "ghu_USERTOKEN"
)

func newGitHubSite(t *testing.T, owner string, installations ...string) *gitHubSite {
	t.Helper()
	s := &gitHubSite{owner: owner, installations: "[" + strings.Join(installations, ",") + "]"}
	s.as("octocat", 1)
	mux := http.NewServeMux()
	answer := func(pattern, body string) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
	}
	answer("GET /app", strings.Replace(fullRegistration, `{"login":"pullcue"}`, s.owner, 1))
	answer("GET /app/installations", s.installations)
	answer("GET /app/hook/deliveries", `[]`)
	answer("GET /installation/repositories", `{"total_count":2,"repositories":[{"id":1}]}`)
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"token":"ghs_INSTALLATIONTOKEN","expires_at":"2099-01-01T00:00:00Z"}`)
	})
	mux.HandleFunc("/orgs/broken/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	answer("GET /orgs/Acme/teams/platform", `{"id":3,"slug":"platform","organization":{"login":"Acme"}}`)
	answer("GET /organizations/70/team/3", `{"id":3,"slug":"platform","organization":{"login":"Acme","id":70}}`)
	answer("GET /orgs/Acme/teams/platform/memberships/octocat", `{"state":"active","role":"member"}`)
	answer("GET /orgs/Acme/teams/platform/memberships/invited", `{"state":"pending","role":"member"}`)
	answer("GET /orgs/Acme/memberships/octocat", `{"state":"active","user":{"login":"octocat","id":1}}`)
	answer("GET /orgs/Acme/memberships/invited", `{"state":"active","user":{"login":"invited","id":3}}`)
	answer("GET /orgs/globex/memberships/monalisa", `{"state":"active","user":{"login":"monalisa","id":2}}`)
	answer("GET /user/1", `{"login":"octocat","id":1,"type":"User"}`)
	answer("GET /user/2", `{"login":"monalisa","id":2,"type":"User"}`)
	answer("GET /user/5", `{"login":"octo-new","id":5,"type":"User"}`)
	answer("GET /orgs/Acme/memberships/octo-new", `{"state":"active","user":{"login":"octo-new","id":5}}`)
	answer("GET /orgs/Acme/teams/platform/memberships/octo-new", `{"state":"active","role":"member"}`)
	mux.HandleFunc("GET /login/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		back := url.Values{"code": {siteCode}, "state": {q.Get("state")}}
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+back.Encode(), http.StatusFound)
	})
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("code") != siteCode || r.FormValue("client_secret") != "client-secret-value" {
			_, _ = io.WriteString(w, `{"error":"incorrect_client_credentials"}`)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"`+siteToken+`"}`)
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+siteToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		_, _ = io.WriteString(w, s.user)
	})
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, r.Method+" "+r.URL.Path)
		down := s.listDown && r.URL.Path == "/app/installations"
		s.mu.Unlock()
		if down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

// as signs someone else in to GitHub.
func (s *gitHubSite) as(login string, id int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.user = fmt.Sprintf(`{"login":%q,"id":%d,"type":"User"}`, login, id)
}

// asked returns the requests since it was last called, sorted.
func (s *gitHubSite) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := slices.Sorted(slices.Values(s.requests))
	s.requests = nil
	return r
}

// config is a configuration for the site, with PullCue at http://pullcue.test.
func (s *gitHubSite) config(t *testing.T, team config.StatusTeam) config.Config {
	t.Helper()
	cfg := fullConfig(t)
	cfg.BaseURL = "http://pullcue.test"
	cfg.GitHub.APIURL, cfg.GitHub.GraphQLURL, cfg.GitHub.WebURL = s.URL, s.URL+"/graphql", s.URL
	cfg.StatusTeam = team
	return cfg
}

// build builds PullCue around the site, and serves its main port.
func (s *gitHubSite) build(t *testing.T, cfg config.Config, log *slog.Logger) (*App, string) {
	t.Helper()
	_, slack, _ := standIns(t, http.StatusOK)
	a, err := buildOver(t, cfg, log, "dev", NewGitHubApp(cfg), slack)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	a.statusAddr = &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8081}
	srv := httptest.NewServer(a.Handler)
	t.Cleanup(srv.Close)
	return a, srv.Listener.Addr().String()
}

// browser is a client that keeps cookies and follows redirects, and finds
// pullcue.test at addr.
func browser(t *testing.T, addr string) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, network, to string) (net.Conn, error) {
		if to == "pullcue.test:80" {
			to = addr
		}
		return new(net.Dialer).DialContext(ctx, network, to)
	}}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Jar: jar, Timeout: 30 * time.Second}
}

// visit opens a URL, and checks the path the browser ends at, the status and
// what the page says.
func visit(t *testing.T, c *http.Client, target, path string, status int, says string) string {
	t.Helper()
	resp, err := c.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return wantAnswer(t, resp, path, status, says)
}

func wantAnswer(t *testing.T, resp *http.Response, path string, status int, says string) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	body := html.UnescapeString(string(b))
	if resp.Request.URL.Path != path || resp.StatusCode != status || !strings.Contains(body, says) {
		t.Errorf("ended at %s with %d, want %s with %d and %q:\n%s", resp.Request.URL.Path, resp.StatusCode, path, status, says, body)
	}
	return body
}

var platform = config.StatusTeam{Org: "acme", Slug: "platform"}

const acmeOwner = `{"login":"Acme","id":70,"type":"Organization"}`

// With a team set, a running PullCue draws the status page on the main port
// for a member of the team who signs in with GitHub, and for nobody else. The
// local port still asks for nothing.
func TestStartSignIn(t *testing.T) {
	site := newGitHubSite(t, acmeOwner, onAcme)
	cfg := site.config(t, platform)
	_, slack, _ := standIns(t, http.StatusOK)
	logs := newWaitLog(`msg="status page is being served"`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- start(ctx, slog.New(slog.NewTextHandler(logs, nil)), "dev", cfg, NewGitHubApp(cfg), slack)
	}()
	select {
	case <-logs.seen:
	case err := <-done:
		t.Fatalf("stopped before opening the local port: %v\n%s", err, logs)
	case <-time.After(30 * time.Second):
		t.Fatalf("no local port after 30 seconds:\n%s", logs)
	}
	mainPort := logged(t, logs.String(), `msg="web server is listening" addr=(\S+)`)
	local := logged(t, logs.String(), `msg="status page is being served" addr=(\S+) main_port="sign in with GitHub"`)
	const page, start = "http://pullcue.test/status", "http://pullcue.test/status/signin"
	const asks, drawn = "Sign in with GitHub to see this page.", "Connection to Slack"
	const who = "members of the GitHub team <code>acme/platform</code> can open it after signing in with GitHub.</p>"

	member := browser(t, mainPort)
	if body := visit(t, member, page, "/status", 401, asks); strings.Contains(body, drawn) || strings.Contains(body, "acme") {
		t.Errorf("the sign-in page shows something of the deployment:\n%s", body)
	}
	visit(t, member, start, "/status", 200, drawn)
	visit(t, member, page, "/status", 200, who)

	site.as("monalisa", 2)
	other := browser(t, mainPort)
	visit(t, other, start, "/github/connect", 403, "@monalisa may not see this page")
	visit(t, other, page, "/status", 401, asks)

	visit(t, http.DefaultClient, "http://"+local+"/status", "/status", 200, who)
	visit(t, http.DefaultClient, "http://"+local+"/status/signin", "/status/signin", 404, "")

	cancel()
	if err := <-done; err != nil {
		t.Errorf("stopped with %v", err)
	}
	log := logs.String()
	for _, want := range []string{
		`msg="signed in to the status page" component=signin github_login=octocat`,
		`msg="sign-in to the status page not completed" component=signin github_login=monalisa reason="the account may not see the page"`,
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %s:\n%s", want, log)
		}
	}
	secrets := []string{siteCode, siteToken, "client-secret-value", "ghs_INSTALLATIONTOKEN"}
	u, _ := url.Parse(page)
	for _, c := range member.Jar.Cookies(u) {
		secrets = append(secrets, c.Value)
	}
	if len(secrets) != 5 {
		t.Errorf("the member's browser does not hold one cookie for the page")
	}
	for _, s := range secrets {
		if strings.Contains(log, s) {
			t.Errorf("the log holds the secret value %q", s)
		}
	}
}

// A sign-in that GitHub's side of things stops says so, and the log says why.
func TestSignInFails(t *testing.T) {
	for _, tt := range []struct {
		name         string
		installation string
		team         config.StatusTeam
		secret       string
		says, log    string
	}{
		{"a wrong client secret", onAcme, platform, "another-secret",
			"PullCue could not confirm your GitHub account", "incorrect_client_credentials"},
		{"a team on an organisation without the GitHub App", onAcme, config.StatusTeam{Org: "initech", Slug: "platform"}, "client-secret-value",
			"PullCue could not check whether @octocat may see this page", "not installed on initech, so check PULLCUE_STATUS_GITHUB_TEAM"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			site := newGitHubSite(t, acmeOwner, tt.installation)
			cfg := site.config(t, tt.team)
			cfg.GitHub.ClientSecret = config.NewSecret(tt.secret)
			logs := newWaitLog("")
			_, addr := site.build(t, cfg, slog.New(slog.NewTextHandler(logs, nil)))
			visit(t, browser(t, addr), "http://pullcue.test/status/signin", "/github/connect", 502, tt.says)
			if !strings.Contains(logs.String(), tt.log) {
				t.Errorf("the log lacks %q:\n%s", tt.log, logs)
			}
		})
	}
}

// GitHub's word that an account is a bot reaches the sign-in.
func TestSignInBot(t *testing.T) {
	site := newGitHubSite(t, acmeOwner, onAcme)
	site.user = `{"login":"octocat","id":1,"type":"Bot"}`
	_, addr := site.build(t, site.config(t, platform), quietLog())
	visit(t, browser(t, addr), "http://pullcue.test/status/signin", "/github/connect", 400, "Bot accounts cannot sign in")
}

// The cookies are for HTTPS alone when PullCue's address is.
func TestSignInSecureCookies(t *testing.T) {
	site := newGitHubSite(t, acmeOwner, onAcme)
	for base, want := range map[string]bool{"https://pullcue.test": true, "HTTPS://pullcue.test": true, "http://pullcue.test": false} {
		cfg := site.config(t, platform)
		cfg.BaseURL = base
		a, _ := site.build(t, cfg, quietLog())
		w := httptest.NewRecorder()
		a.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/status/signin", nil))
		if c := w.Result().Cookies(); len(c) != 1 || c[0].Secure != want {
			t.Errorf("%s: cookies %v", base, c)
		}
	}
}

// A running PullCue says on the page before GitHub's that it can only read when
// the GitHub App's registration bears that out, and not otherwise.
func TestStartConnectPage(t *testing.T) {
	site := newGitHubSite(t, acmeOwner, onAcme)
	cfg := site.config(t, config.StatusTeam{})
	const readOnly, otherwise = "PullCue only has read access", "PullCue does not use this."
	for _, tt := range []struct {
		name          string
		gh            *githubapp.App
		says, without string
	}{
		{"read-only", NewGitHubApp(cfg), readOnly, otherwise},
		{"with a permission to write", excessApp(t), otherwise, readOnly},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, slack, _ := standIns(t, http.StatusOK)
			logs := newWaitLog(`msg="web server is listening"`)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- start(ctx, slog.New(slog.NewTextHandler(logs, nil)), "dev", cfg, tt.gh, slack) }()
			select {
			case <-logs.seen:
			case err := <-done:
				t.Fatalf("stopped before listening: %v\n%s", err, logs)
			case <-time.After(30 * time.Second):
				t.Fatalf("not listening after 30 seconds:\n%s", logs)
			}
			signer, err := linking.NewSigner("client-secret-value")
			if err != nil {
				t.Fatal(err)
			}
			state, err := signer.Sign(linking.KindState, map[string]string{"id": "one"}, time.Now().Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			addr := logged(t, logs.String(), `msg="web server is listening" addr=(\S+)`)
			body := visit(t, browser(t, addr), "http://pullcue.test/github/connect?state="+state, "/github/connect", 200, tt.says)
			if strings.Contains(body, tt.without) {
				t.Errorf("the page also says %q:\n%s", tt.without, body)
			}
			cancel()
			if err := <-done; err != nil {
				t.Errorf("stopped with %v", err)
			}
			if strings.Contains(logs.String(), state) {
				t.Errorf("the log holds the state:\n%s", logs)
			}
		})
	}
}

var continueLink = regexp.MustCompile(`<a class="button" href="([^"]+)">Continue to GitHub</a>`)

var confirmField = regexp.MustCompile(`name="confirm" value="([^"]+)"`)

// Linking goes the same way whether or not the sign-in shares its callback,
// and each feature's state reaches that feature alone.
func TestLinkingBesideSignIn(t *testing.T) {
	for _, team := range []config.StatusTeam{{}, platform} {
		t.Run(fmt.Sprintf("sign-in %v", team.IsSet()), func(t *testing.T) {
			site := newGitHubSite(t, acmeOwner, onAcme)
			a, addr := site.build(t, site.config(t, team), quietLog())
			user := chat.User{Tenant: "T1", ID: "U1"}
			link, err := a.Linker.Begin(user)
			if err != nil {
				t.Fatal(err)
			}
			c := browser(t, addr)
			// The page before GitHub's leads to GitHub, which comes back.
			body := visit(t, c, link, "/github/connect", 200, "Connect your GitHub account to PullCue")
			next := continueLink.FindStringSubmatch(body)
			if next == nil {
				t.Fatalf("no link to GitHub:\n%s", body)
			}
			body = visit(t, c, next[1], "/github/connect", 200,
				"Link your Slack account (U1) to the GitHub account "+strings.TrimPrefix(site.URL, "http://")+"/octocat?")
			m := confirmField.FindStringSubmatch(body)
			if m == nil {
				t.Fatalf("no confirmation form:\n%s", body)
			}
			resp, err := c.PostForm("http://pullcue.test/github/connect", url.Values{"confirm": {m[1]}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			wantAnswer(t, resp, "/github/connect", 200, "GitHub @octocat is linked")
			if links, err := a.Records.LinksFor(t.Context(), user); err != nil || len(links) != 1 || links[0].GitHubUserID != 1 {
				t.Errorf("links %+v, %v", links, err)
			}

			// What is not the sign-in's own stays the linker's.
			visit(t, c, link, "/github/connect", 400, "This link has expired or was already used")
			visit(t, c, next[1], "/github/connect", 400, "This link has expired or was already used")
			const connect = "http://pullcue.test/github/connect"
			for query, says := range map[string]string{
				"":                              "This link is not valid",
				"?state=x.y&code=z":             "This link is not valid",
				"?error=access_denied":          "GitHub did not authorise PullCue",
				"?error=access_denied&state=xy": "GitHub did not authorise PullCue",
			} {
				visit(t, c, connect+query, "/github/connect", 400, says)
			}

			// A state of the sign-in's own is its alone, and only while it is on.
			signer, err := signin.NewSigner("client-secret-value")
			if err != nil {
				t.Fatal(err)
			}
			for _, expires := range []time.Time{time.Now().Add(time.Minute), time.Now().Add(-time.Minute)} {
				state, err := signer.Sign("status-state", map[string]string{"value": "v"}, expires)
				if err != nil {
					t.Fatal(err)
				}
				says := "This link is not valid"
				if team.IsSet() {
					says = "This sign-in has expired, or was started in another browser"
				}
				visit(t, c, connect+"?code=z&state="+state, "/github/connect", 400, says)
			}
			visit(t, c, "http://pullcue.test/status", "/status", map[bool]int{false: 404, true: 401}[team.IsSet()], "")
		})
	}
}

// With neither variable set, the main port answers /status and the sign-in's
// path exactly as a path PullCue has never served, and drawing the page on the
// local port asks GitHub for what the page shows and nothing more. With a team
// set, it asks for the team as well.
func TestSignInOff(t *testing.T) {
	site := newGitHubSite(t, acmeOwner, onAcme)
	facts := []string{"GET /app", "GET /app/hook/deliveries", "GET /app/installations", "GET /apps/pullcue",
		"GET /installation/repositories", "POST /app/installations/7/access_tokens"}
	draw := func(a *App, says string) {
		t.Helper()
		site.asked()
		if body := getStatus(t, a); !strings.Contains(body, says) {
			t.Errorf("the page lacks %q:\n%s", says, body)
		}
	}
	a, _ := site.build(t, site.config(t, config.StatusTeam{}), quietLog())
	draw(a, "/status</code>.</p>")
	if got := site.asked(); !slices.Equal(got, facts) {
		t.Errorf("drawing the page asked GitHub for\n%q, want\n%q", got, facts)
	}

	answer := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		a.Handler.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut} {
		want := answer(method, "/never-served")
		for _, path := range []string{"/status", "/status/", "/status/signin", "/%73tatus"} {
			got := answer(method, path)
			if got.Code != 404 || got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
				t.Errorf("%s %s: %d %v %q, want %d %v %q", method, path, got.Code, got.Header(), got.Body, want.Code, want.Header(), want.Body)
			}
		}
	}
	if got := site.asked(); len(got) != 0 {
		t.Errorf("the main port asked GitHub for %q", got)
	}

	on, _ := site.build(t, site.config(t, platform), quietLog())
	draw(on, "members of the GitHub team <code>acme/platform</code> can open it after signing in with GitHub.</p>")
	want := slices.Sorted(slices.Values(append(slices.Clone(facts), "GET /orgs/Acme/teams/platform")))
	if got := site.asked(); !slices.Equal(got, want) {
		t.Errorf("with a team, drawing the page asked GitHub for\n%q, want\n%q", got, want)
	}

	// A check for alerts has no use for who can sign in. It asks whether
	// the app is public, though drawing the page has just been told.
	on.alertFacts(t.Context())
	if got, want := site.asked(), []string{"GET /app", "GET /app/hook/deliveries", "GET /app/installations", "GET /apps/pullcue"}; !slices.Equal(got, want) {
		t.Errorf("with a team, a check for alerts asked GitHub for\n%q, want\n%q", got, want)
	}
	// Drawing the page uses the answer, until the alert that the app is
	// public is open.
	draw(on, "members of the GitHub team <code>acme/platform</code> can open it after signing in with GitHub.</p>")
	if got := site.asked(); slices.Contains(got, "GET /apps/pullcue") {
		t.Errorf("after a check for alerts, drawing the page asked GitHub for\n%q", got)
	}
	if _, err := on.Records.CreateAlert(t.Context(), records.Alert{Key: status.KeyGitHubPublic, FirstSeen: time.Now()}); err != nil {
		t.Fatal(err)
	}
	draw(on, "members of the GitHub team <code>acme/platform</code> can open it after signing in with GitHub.</p>")
	if got := site.asked(); !slices.Contains(got, "GET /apps/pullcue") {
		t.Errorf("with the alert open, drawing the page asked GitHub for\n%q", got)
	}
}

// A running PullCue with neither variable set asks GitHub, from its start on,
// for nothing that belongs to the sign-in.
func TestStartSignInOff(t *testing.T) {
	site := newGitHubSite(t, acmeOwner, onAcme)
	cfg := site.config(t, config.StatusTeam{})
	_, slack, _ := standIns(t, http.StatusOK)
	runUntilListening(t, func(ctx context.Context, log *slog.Logger) error {
		return start(ctx, log, "dev", cfg, NewGitHubApp(cfg), slack)
	})
	for _, r := range site.asked() {
		if !slices.Contains([]string{"GET /app", "GET /apps/pullcue", "GET /app/hook/deliveries"}, r) {
			t.Errorf("GitHub was asked for %s", r)
		}
	}
}

func TestMaySeeStatus(t *testing.T) {
	everyone := config.StatusTeam{Everyone: true}
	octocat := signin.Account{ID: 1, Login: "octocat", Type: "User"}
	monalisa := signin.Account{ID: 2, Login: "monalisa", Type: "User"}
	invited := signin.Account{ID: 3, Login: "invited", Type: "User"}
	hubot := signin.Account{ID: 60, Login: "hubot", Type: "User"}
	const enterprise, hubotOwner = enterpriseOwner, `{"login":"hubot","id":60,"type":"User"}`
	for _, tt := range []struct {
		name  string
		owner string
		insts []string
		team  config.StatusTeam
		acct  signin.Account
		want  bool
		// err is what the reason says when GitHub could not be asked.
		err string
	}{
		{"a member of the team", acmeOwner, []string{onAcme}, platform, octocat, true, ""},
		{"the organisation in another case", acmeOwner, []string{onAcme}, config.StatusTeam{Org: "aCME", Slug: "platform"}, octocat, true, ""},
		{"not a member of the team", acmeOwner, []string{onAcme}, platform, monalisa, false, ""},
		{"invited to the team", acmeOwner, []string{onAcme}, platform, invited, false, ""},
		{"renamed since signing in", acmeOwner, []string{onAcme}, platform, signin.Account{ID: 5, Login: "octo-old", Type: "User"}, true, ""},
		{"a login that a member has now", acmeOwner, []string{onAcme}, platform, signin.Account{ID: 4, Login: "octocat", Type: "User"}, false, ""},
		{"everyone: a login that a member has now", acmeOwner, []string{onAcme}, everyone, signin.Account{ID: 4, Login: "octocat", Type: "User"}, false, ""},
		{"everyone: renamed since signing in", acmeOwner, []string{onAcme}, everyone, signin.Account{ID: 5, Login: "octocat", Type: "User"}, true, ""},
		{"no such team", acmeOwner, []string{onAcme}, config.StatusTeam{Org: "acme", Slug: "none"}, octocat, false, ""},
		{"a team where the app is not installed", enterprise, []string{onGlobex}, platform, octocat, false, "not installed on acme, so check PULLCUE_STATUS_GITHUB_TEAM"},
		{"a team where PullCue serves no installation", acmeOwner, []string{onAcme, onStranger}, config.StatusTeam{Org: "stranger", Slug: "x"}, octocat, false, "not installed on stranger"},
		{"a team that cannot be read", enterprise, []string{onBroken}, config.StatusTeam{Org: "broken", Slug: "x"}, octocat, false, "502"},
		{"a team on a personal account", hubotOwner, []string{onHubot}, config.StatusTeam{Org: "hubot", Slug: "x"}, hubot, false, ""},
		{"everyone: a member", acmeOwner, []string{onAcme}, everyone, octocat, true, ""},
		{"everyone: not a member", acmeOwner, []string{onAcme}, everyone, monalisa, false, ""},
		{"everyone: a member of the second organisation", enterprise, []string{onAcme, onGlobex}, everyone, monalisa, true, ""},
		{"everyone: a member, after one that cannot be read", enterprise, []string{onBroken, onGlobex}, everyone, monalisa, true, ""},
		{"everyone: not a member where it can be read", enterprise, []string{onBroken, onAcme}, everyone, monalisa, false, "502"},
		{"everyone: the same, the other way round", enterprise, []string{onAcme, onBroken}, everyone, monalisa, false, "502"},
		{"everyone: the owner of a personal account", hubotOwner, []string{onHubot}, everyone, hubot, true, ""},
		{"everyone: someone else, on a personal account", hubotOwner, []string{onHubot}, everyone, octocat, false, ""},
		{"everyone: the personal account's old name", hubotOwner, []string{onHubot}, everyone, signin.Account{ID: 61, Login: "hubot", Type: "User"}, false, ""},
		{"everyone: no installation", acmeOwner, nil, everyone, octocat, false, ""},
		{"everyone: an installation PullCue does not serve", hubotOwner, []string{onHubot, onAcme}, everyone, octocat, false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			site := newGitHubSite(t, tt.owner, tt.insts...)
			got, err := newViewers(site.config(t, tt.team)).maySee(t.Context(), tt.acct)
			if got != tt.want || (err != nil) != (tt.err != "") || (err != nil && !strings.Contains(err.Error(), tt.err)) {
				t.Errorf("%v, %v; want %v, %q", got, err, tt.want, tt.err)
			}
		})
	}

	// With no answer from GitHub at all, nobody is let in.
	site := newGitHubSite(t, acmeOwner, onAcme)
	cfg := site.config(t, everyone)
	site.Close()
	if got, err := newViewers(cfg).maySee(t.Context(), octocat); got || err == nil {
		t.Errorf("GitHub down: %v, %v", got, err)
	}
}

func newViewers(cfg config.Config) *viewers {
	return &viewers{gh: installations{NewGitHubApp(cfg)}, team: cfg.StatusTeam, now: time.Now, log: quietLog()}
}

// What GitHub says of who may see the status page is used for 5 minutes, and a
// failure to ask is not.
func TestMaySeeStatusRemembers(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	const list, token = "GET /app/installations", "POST /app/installations/7/access_tokens"
	const inAcme, inTeam = "GET /orgs/Acme/memberships/", "GET /orgs/Acme/teams/platform/memberships/"
	octocat := signin.Account{ID: 1, Login: "octocat", Type: "User"}
	monalisa := signin.Account{ID: 2, Login: "monalisa", Type: "User"}
	noneOfAcme := []string{inAcme + "monalisa", "GET /user/2"}

	site := newGitHubSite(t, acmeOwner, onAcme)
	v := newViewers(site.config(t, platform))
	v.now = func() time.Time { return now }
	site.asked()
	for _, step := range []struct {
		name  string
		after time.Duration
		acct  signin.Account
		want  bool
		asks  []string
	}{
		{"a member", 0, octocat, true, []string{"GET /app", list, inAcme + "octocat", inTeam + "octocat", token}},
		{"the same member", 0, octocat, true, nil},
		{"the member under another login", 0, signin.Account{ID: 1, Login: "octo-new", Type: "User"}, true, nil},
		{"someone else, with the installations known", 2 * time.Minute, monalisa, false, noneOfAcme},
		{"the member, at the end of the 5 minutes", 5*time.Minute - time.Second, octocat, true, nil},
		{"the member, after 5 minutes", 5 * time.Minute, octocat, true, []string{list, inAcme + "octocat", inTeam + "octocat"}},
		{"someone else, whose answer came from the installations of before", 5 * time.Minute, monalisa, false, noneOfAcme},
		{"someone else, again", 6 * time.Minute, monalisa, false, nil},
	} {
		now = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC).Add(step.after)
		got, err := v.maySee(t.Context(), step.acct)
		if err != nil || got != step.want {
			t.Errorf("%s: %v, %v; want %v", step.name, got, err, step.want)
		}
		if asks := site.asked(); !slices.Equal(asks, slices.Sorted(slices.Values(step.asks))) {
			t.Errorf("%s: asked GitHub for\n%q, want\n%q", step.name, asks, step.asks)
		}
	}
	// What is too old is not kept, for one account or for many at once.
	now = now.Add(time.Hour)
	var all sync.WaitGroup
	for range 8 {
		all.Go(func() {
			if got, err := v.maySee(t.Context(), octocat); err != nil || !got {
				t.Errorf("many at once: %v, %v", got, err)
			}
		})
	}
	all.Wait()
	if len(v.answers) != 1 {
		t.Errorf("after an hour %d answers are kept", len(v.answers))
	}

	// A list of installations that could not be read is asked for again.
	site.mu.Lock()
	site.listDown = true
	site.mu.Unlock()
	now = now.Add(time.Hour)
	if got, err := v.maySee(t.Context(), octocat); got || err == nil {
		t.Errorf("with no list of installations: %v, %v", got, err)
	}
	site.mu.Lock()
	site.listDown = false
	site.mu.Unlock()
	if got, err := v.maySee(t.Context(), octocat); !got || err != nil {
		t.Errorf("once the list can be read again: %v, %v", got, err)
	}

	broken := newGitHubSite(t, enterpriseOwner, onBroken)
	v = newViewers(broken.config(t, config.StatusTeam{Org: "broken", Slug: "x"}))
	for range 2 {
		broken.asked()
		if got, err := v.maySee(t.Context(), octocat); got || err == nil {
			t.Errorf("an organisation that cannot be asked: %v, %v", got, err)
		}
		if asks := broken.asked(); !slices.Contains(asks, "GET /orgs/broken/memberships/octocat") {
			t.Errorf("after a failure GitHub was asked for %q", asks)
		}
	}
}

// One browser that calls the callback over and over with one state, which needs
// no GitHub account, is stopped at 30 a minute.
func TestSignInLimit(t *testing.T) {
	site := newGitHubSite(t, acmeOwner, onAcme)
	a, _ := site.build(t, site.config(t, platform), quietLog())
	now := time.Now()
	a.now = func() time.Time { return now }
	w := httptest.NewRecorder()
	a.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/status/signin", nil))
	to, err := w.Result().Location()
	if err != nil {
		t.Fatal(err)
	}
	callback := func() int {
		r := httptest.NewRequest(http.MethodGet, "/github/connect?"+url.Values{"code": {"made-up"}, "state": {to.Query().Get("state")}}.Encode(), nil)
		for _, c := range w.Result().Cookies() {
			r.AddCookie(c)
		}
		got := httptest.NewRecorder()
		a.Handler.ServeHTTP(got, r)
		return got.Code
	}
	site.asked()
	for i := range 40 {
		now = now.Add(time.Second)
		if got, want := callback(), map[bool]int{true: 502, false: 429}[i < 30]; got != want {
			t.Errorf("callback %d answered %d, want %d", i+1, got, want)
		}
	}
	if n := len(site.asked()); n != 30 {
		t.Errorf("GitHub was asked %d times, want 30", n)
	}
	now = now.Add(time.Minute)
	if got := callback(); got != 502 {
		t.Errorf("a minute later the callback answered %d", got)
	}
}

// What the status page says of who can sign in comes from the installations it
// has read already and, for a team, from asking for the team.
func TestSignInFacts(t *testing.T) {
	everyone := config.StatusTeam{Everyone: true}
	const hubotOwner = `{"login":"hubot","id":60,"type":"User"}`
	for _, tt := range []struct {
		name  string
		owner string
		insts []string
		team  config.StatusTeam
		want  *status.SignIn
		err   string
	}{
		{"off", acmeOwner, []string{onAcme}, config.StatusTeam{}, nil, ""},
		{"a team", acmeOwner, []string{onAcme}, platform, &status.SignIn{Org: "acme", Team: "platform", Installed: true, Found: true}, ""},
		{"no such team", acmeOwner, []string{onAcme}, config.StatusTeam{Org: "acme", Slug: "none"}, &status.SignIn{Org: "acme", Team: "none", Installed: true}, ""},
		{"not installed", acmeOwner, []string{onAcme, onStranger}, config.StatusTeam{Org: "stranger", Slug: "x"}, &status.SignIn{Org: "stranger", Team: "x"}, ""},
		{"a team on a personal account", hubotOwner, []string{onHubot}, config.StatusTeam{Org: "hubot", Slug: "x"}, &status.SignIn{Org: "hubot", Team: "x", Installed: true}, ""},
		{"a team that cannot be read", enterpriseOwner, []string{onBroken}, config.StatusTeam{Org: "broken", Slug: "x"}, &status.SignIn{Org: "broken", Team: "x", Installed: true}, "502"},
		{"everyone", enterpriseOwner, []string{onAcme, onGlobex}, everyone, &status.SignIn{Accounts: []string{"Acme", "globex"}}, ""},
		{"everyone, in one organisation", acmeOwner, []string{onAcme}, everyone, &status.SignIn{Accounts: []string{"Acme"}}, ""},
		{"everyone, on a personal account", hubotOwner, []string{onHubot}, everyone, &status.SignIn{Accounts: []string{"hubot"}, Personal: true}, ""},
		{"everyone, with no installation", acmeOwner, nil, everyone, &status.SignIn{}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			site := newGitHubSite(t, tt.owner, tt.insts...)
			cfg := site.config(t, tt.team)
			a := &App{Config: cfg, GitHub: NewGitHubApp(cfg)}
			check := a.GitHub.Check(t.Context(), githubapp.CurrentSpec())
			site.asked()
			got := a.signInFacts(t.Context(), check)
			if tt.err != "" {
				if got.Err == nil || !strings.Contains(got.Err.Error(), tt.err) {
					t.Errorf("err %v, want %q", got.Err, tt.err)
				}
				got.Err = nil
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("%+v, want %+v", got, tt.want)
			}
			if asked := site.asked(); slices.ContainsFunc(asked, func(r string) bool { return !strings.Contains(r, "/teams/") }) || len(asked) > 1 {
				t.Errorf("asked GitHub for %q", asked)
			}
		})
	}

	// Without the installations, nothing is known and nothing is asked.
	a := &App{Config: config.Config{StatusTeam: platform}}
	for _, check := range []githubapp.AppCheck{{Err: context.DeadlineExceeded}, {InstallationsErr: context.DeadlineExceeded}} {
		if f := a.signInFacts(t.Context(), check); !errors.Is(f.Err, context.DeadlineExceeded) {
			t.Errorf("%+v", f)
		}
	}
}

// A team is read by its organisation's ID and its own, in that order.
func TestInstallationsTeamByID(t *testing.T) {
	site := newGitHubSite(t, acmeOwner, onAcme)
	g := installations{NewGitHubApp(site.config(t, platform))}
	team, ok, err := g.TeamByID(t.Context(), 7, 70, 3)
	if err != nil || !ok || team.ID != 3 || team.OrgID != 70 {
		t.Errorf("team %+v, found %v, %v", team, ok, err)
	}
}
