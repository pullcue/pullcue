// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/setup"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
)

// What was done on the setup page is in the data store that PullCue is
// configured with, so a PullCue started after another one has it.
func TestSetupModeReadsItsProgress(t *testing.T) {
	cfg := setupConfig("file:" + filepath.Join(t.TempDir(), "pullcue.db"))
	const read = `msg="read the setup progress that is kept in the data store" component=setup github_kept=true slack_kept=false`
	s := startSetup(t, cfg)
	if a := s.send(http.MethodGet, setup.InstallationsPath, nil); a.status != http.StatusOK {
		t.Fatalf("%d", a.status)
	}
	if err := s.stop(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.logs.String(), "setup progress") {
		t.Errorf("the first start has in its log:\n%s", s.logs)
	}
	if s := startSetup(t, cfg); !strings.Contains(s.logs.String(), read) {
		t.Errorf("the log of the second start lacks %q:\n%s", read, s.logs)
	}
}

// secretStandIn is a secret the stand-ins hand out or the person types, with
// what it is.
type secretStandIn struct{ name, value string }

// The secrets of the two apps, as the stand-ins give them.
const (
	madeGitHubCode     = "github-code-8f14e45fce"
	madeClientSecret   = "github-client-secret-c9f0f895fb"
	madeWebhookSecret  = "github-webhook-secret-45c48cce2e"
	madeConfigToken    = "xoxe.xoxp-1-d3d9446802a44259755d"
	madeSlackCode      = "6512.bd43.d9caa6e02c990b0a"
	madeSlackSecret    = "slack-client-secret-c20ad4d76f"
	madeVerification   = "slack-verification-c51ce410c1"
	madeSigningSecret  = "slack-signing-secret-aab3238922"
	madeBotToken       = "xoxb-9bf31c7ff0-62936a12"
	madeAppToken       = "xapp-1-A1-c74d97b01e-ae27e44d"
	madeInstallToken   = "ghs_70efdf2ec9b086079795c442636b55fb"
	madeSlackClientID  = "6f4922f455.68161a8cdf"
	madeGitHubClientID = "Iv1.1f0e3dad99908345"
)

// setupStandIns serves what creating both apps asks of GitHub and Slack, and
// gives the address of each.
func setupStandIns(t *testing.T, key string) (gh, slack string) {
	t.Helper()
	serve := func(answers map[string]string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, ok := answers[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				body = `{"message":"Not Found"}`
			}
			if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app") {
				w.WriteHeader(http.StatusCreated)
			}
			w.Header().Set("X-OAuth-Scopes", strings.Join(slackapp.CurrentSpec().Scopes, ","))
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	app, err := json.Marshal(map[string]any{"id": 101, "slug": "pullcue-acme", "name": "PullCue acme",
		"owner": map[string]any{"id": 9, "login": "acme", "type": "Organization"}, "html_url": "https://github.example/apps/pullcue-acme",
		"client_id": madeGitHubClientID, "client_secret": madeClientSecret, "webhook_secret": madeWebhookSecret, "pem": key})
	if err != nil {
		t.Fatal(err)
	}
	gh = serve(map[string]string{
		"/users/acme": `{"id":9,"login":"acme","type":"Organization"}`,
		"/app-manifests/" + madeGitHubCode + "/conversions": string(app),
		"/app":               `{"id":101,"slug":"pullcue-acme","name":"PullCue acme","owner":{"login":"acme","type":"Organization"}}`,
		"/app/installations": `[{"id":1,"account":{"login":"acme","type":"Organization"},"repository_selection":"all"}]`,
		"/app/installations/1/access_tokens": fmt.Sprintf(`{"token":%q,"expires_at":%q}`, madeInstallToken,
			time.Now().Add(time.Hour).Format(time.RFC3339)),
		"/installation/repositories": `{"total_count":1,"repositories":[{"id":1,"full_name":"acme/one"}]}`,
	})
	slack = serve(map[string]string{
		"/api/apps.manifest.create": fmt.Sprintf(`{"ok":true,"app_id":"A1","app_token":%q,"team_id":"T1","team_domain":"example",
			"credentials":{"client_id":%q,"client_secret":%q,"verification_token":%q,"signing_secret":%q},
			"oauth_authorize_url":"https://slack.com/oauth/v2/authorize?client_id=x&scope=commands"}`,
			madeAppToken, madeSlackClientID, madeSlackSecret, madeVerification, madeSigningSecret),
		"/api/oauth.v2.access":       fmt.Sprintf(`{"ok":true,"access_token":%q,"token_type":"bot"}`, madeBotToken),
		"/api/auth.test":             `{"ok":true,"team":"Example","user":"pull_cue","team_id":"T1","user_id":"U0BOT","bot_id":"B1","app_id":"A1"}`,
		"/api/apps.connections.open": `{"ok":true,"url":"wss://wss.example/link/?ticket=t"}`,
		"/api/bots.info":             `{"ok":true,"bot":{"id":"B1","app_id":"A1","user_id":"U0BOT","name":"PullCue"}}`,
	})
	return gh, slack
}

var (
	// A state is in the address of GitHub's form or of Slack's install page.
	stateRE   = regexp.MustCompile(`[?&]state=([A-Za-z0-9_-]+)`)
	blockLine = regexp.MustCompile(`(?m)^PULLCUE_GITHUB_PRIVATE_KEY=(.*)$`)
)

// No secret is ever in the data store, nor in the log. A person goes through
// each way of setting the halves up, to its end, against stand-ins for GitHub
// and Slack whose secrets the test knows. After every step the test searches
// each key and value in the store for every one of them.
func TestSetupStoresNoSecret(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	key := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)}))
	gh, slack := setupStandIns(t, key)
	secrets := []secretStandIn{
		{"the setup token", testSetupToken}, {"the configuration token", madeConfigToken},
		{"the code from GitHub", madeGitHubCode}, {"the code from Slack", madeSlackCode},
		{"the GitHub client secret", madeClientSecret}, {"the webhook secret", madeWebhookSecret},
		{"the installation token", madeInstallToken},
		// The client IDs are no secrets, and are not kept all the same.
		{"the GitHub client ID", madeGitHubClientID}, {"the Slack client ID", madeSlackClientID},
		{"the private key in base64", base64.StdEncoding.EncodeToString([]byte(key))},
		{"the Slack client secret", madeSlackSecret}, {"the verification token", madeVerification}, {"the signing secret", madeSigningSecret},
		{"the bot token", madeBotToken}, {"the bot token without its prefix", strings.TrimPrefix(madeBotToken, "xoxb-")},
		{"the app-level token", madeAppToken}, {"the app-level token without its prefix", strings.TrimPrefix(madeAppToken, "xapp-1-A1-")},
		{"the configuration token without its prefix", strings.TrimPrefix(madeConfigToken, "xoxe.xoxp-1-")},
	}
	for n, line := range strings.Split(strings.TrimSpace(key), "\n") {
		secrets = append(secrets, secretStandIn{fmt.Sprintf("line %d of the private key", n+1), line})
	}

	st, err := store.Open(context.Background(), "mem:", store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	logs := newWaitLog("nothing waits for this")
	start := func() *http.ServeMux {
		return SetupMux(setup.New(context.Background(), setup.Deps{
			BaseURL: "https://pullcue.example.com", Owner: "acme", Token: testSetupToken,
			GitHubWeb: "https://github.example", GitHubAPI: gh, SlackAPI: slack + "/api/",
			GitHubSpec: githubapp.CurrentSpec(), SlackSpec: slackapp.CurrentSpec(),
			GitHub: setup.Half{Names: githubVars, Missing: githubVars},
			Slack:  setup.Half{Names: slackVars, Missing: slackVars},
			NewApp: func(appID int64, pemText string) (*githubapp.App, error) {
				k, err := config.ParsePrivateKey(pemText)
				if err != nil {
					return nil, err
				}
				return githubapp.NewApp(appID, k, gh, gh+"/graphql", time.Now), nil
			},
			Store: setup.Store{Name: "memory", Open: func(context.Context) (setup.Progress, error) { return records.New(st), nil }},
			Now:   time.Now,
			Log:   slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		}))
	}
	mux := start()

	// do sends a request as the browser does, checks that it is answered with
	// want, and then searches the store and the log.
	var cookie *http.Cookie
	do := func(method, path string, form url.Values, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", "https://pullcue.example.com")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("%s %s: %d, want %d\n%s", method, path, rec.Code, want, rec.Body)
		}
		if cookies := rec.Result().Cookies(); len(cookies) == 1 {
			cookie = cookies[0]
			_, signature, _ := strings.Cut(cookie.Value, ".")
			secrets = append(secrets, secretStandIn{"the sign-in's cookie", signature})
		}
		recs, err := st.List(context.Background(), "")
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range secrets {
			for _, r := range recs {
				if strings.Contains(r.Key, s.value) || strings.Contains(string(r.Value), s.value) {
					t.Errorf("after %s %s, the store has %s in %s", method, path, s.name, r.Key)
				}
			}
			if strings.Contains(logs.String(), s.value) {
				t.Errorf("after %s %s, the log has %s", method, path, s.name)
			}
		}
		return html.UnescapeString(rec.Body.String())
	}
	// state is the state a page gave out, which is a secret from then on.
	state := func(page string) string {
		t.Helper()
		m := stateRE.FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("the page gives out no state:\n%s", page)
		}
		secrets = append(secrets, secretStandIn{"a state", m[1]})
		return m[1]
	}
	// kept is the one record of the store.
	kept := func() string {
		t.Helper()
		recs, err := st.List(context.Background(), "")
		if err != nil || len(recs) != 1 {
			t.Fatalf("the store has %d records (%v), want 1", len(recs), err)
		}
		return string(recs[0].Value)
	}

	do(http.MethodPost, setup.Path+"/signin", url.Values{"token": {testSetupToken}}, 303)
	do(http.MethodGet, setup.Path, nil, 200)

	s := state(do(http.MethodGet, setup.GitHubPath, nil, 200))
	do(http.MethodGet, setup.CreatedPath+"?"+url.Values{"code": {madeGitHubCode}, "state": {s}}.Encode(), nil, 303)
	page := do(http.MethodGet, setup.SecretsPath, nil, 200)
	if m := blockLine.FindStringSubmatch(page); m == nil || m[1] != base64.StdEncoding.EncodeToString([]byte(key)) {
		t.Fatal("the block does not have the private key the test searches for")
	}
	do(http.MethodPost, setup.SavedPath, url.Values{"app": {"101"}}, 303)
	do(http.MethodGet, setup.InstallPath, nil, 200)
	do(http.MethodGet, setup.InstallationsPath, nil, 200)
	do(http.MethodGet, setup.Path, nil, 200)
	for _, want := range []string{`"saved_at"`, `"login":"acme"`, `"repositories":1`} {
		if doc := kept(); !strings.Contains(doc, want) {
			t.Fatalf("the GitHub half did not get to its end: the record lacks %s:\n%s", want, doc)
		}
	}

	do(http.MethodPost, setup.CheckPath, url.Values{"bot": {madeBotToken}, "app": {madeAppToken}}, 200)
	if doc := kept(); !strings.Contains(doc, `"slack_check"`) {
		t.Fatalf("the check by hand did not pass:\n%s", doc)
	}
	do(http.MethodPost, setup.ManualSavedPath, url.Values{"app": {"A1"}}, 303)
	if doc := kept(); strings.Count(doc, `"saved_at"`) != 2 {
		t.Fatalf("the check by hand was not marked as saved:\n%s", doc)
	}

	do(http.MethodPost, setup.SlackCreatePath, url.Values{"config": {madeConfigToken}}, 303)
	s = state(do(http.MethodGet, setup.SlackInstallPath, nil, 200))
	do(http.MethodGet, setup.SlackInstalledPath+"?"+url.Values{"code": {madeSlackCode}, "state": {s}}.Encode(), nil, 303)
	if page := do(http.MethodGet, setup.SlackSecretsPath, nil, 200); !strings.Contains(page, madeBotToken) {
		t.Fatal("the block does not have the bot token the test searches for")
	}
	do(http.MethodPost, setup.SlackSavedPath, url.Values{"app": {"A1"}}, 303)
	do(http.MethodGet, setup.Path, nil, 200)
	doc := kept()
	for _, want := range []string{`"github_app"`, `"slack_app"`, `"installed_at"`, `"token_check":"passed"`} {
		if !strings.Contains(doc, want) {
			t.Fatalf("the Slack half did not get to its end: the record lacks %s:\n%s", want, doc)
		}
	}

	// A restart writes nothing more.
	mux = start()
	do(http.MethodGet, setup.Path, nil, 200)
	if got := kept(); got != doc {
		t.Errorf("after a restart the record is\n%s\nand was\n%s", got, doc)
	}
}
