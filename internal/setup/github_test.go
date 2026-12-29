// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
)

const testWeb = "https://github.example"

var (
	testKeyOnce sync.Once
	testKeyPEM  string
)

// testPEM is a private key as GitHub gives one, made once per run.
func testPEM(t *testing.T) string {
	t.Helper()
	testKeyOnce.Do(func() {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		testKeyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	})
	return testKeyPEM
}

// fakeApp is an app the stand-in for GitHub creates for a code.
type fakeApp struct {
	id                                    int64
	slug                                  string
	clientID, clientSecret, webhookSecret string
	noSecret                              bool
	// owner is who GitHub creates the app under: the account it was asked
	// about, unless set.
	owner githubapp.Account
}

// secrets are the app's values that only the block may show.
func (a fakeApp) secrets(pemText string) []string {
	return []string{a.clientID, a.clientSecret, a.webhookSecret, pemText,
		base64.StdEncoding.EncodeToString([]byte(pemText)), "BEGIN RSA PRIVATE KEY"}
}

var (
	firstApp  = fakeApp{id: 101, slug: "pullcue-acme", clientID: "Iv1.clientid101", clientSecret: "client-secret-101", webhookSecret: "webhook-secret-101"}
	secondApp = fakeApp{id: 102, slug: "pullcue-acme-2", clientID: "Iv1.clientid102", clientSecret: "client-secret-102", webhookSecret: "webhook-secret-102"}
)

// fakeGitHub stands in for GitHub's API: the owner's account, the manifest
// conversion, and what the install check reads.
type fakeGitHub struct {
	t   *testing.T
	srv *httptest.Server
	pem string

	mu sync.Mutex
	// accountType is the owner's type, and accountStatus an error status to
	// answer with instead.
	accountType   string
	accountLogin  string
	accountStatus int
	accountCalls  int
	// apps are the apps each code creates, once.
	apps        map[string]fakeApp
	conversions int
	// installations are the created app's installations, by account, with
	// their repository counts. Each is an organisation's, of all its
	// repositories, unless types, selections or suspended say otherwise.
	installations map[string]int
	types         map[string]string
	selections    map[string]string
	suspended     map[string]bool
	// ids are the accounts' IDs. One that is not here has the owner's.
	ids      map[string]int
	appCalls int
	// appStatus, installationsStatus and reposStatus are error statuses to
	// answer GET /app, the list of installations, and an installation's
	// repositories with instead.
	appStatus int
	// gone are the apps, by ID, that GET /app answers 404 for, as GitHub does
	// for an app that was deleted.
	gone                map[int64]bool
	installationsStatus int
	reposStatus         map[string]int
	installationsCalls  int
	// appDelay is how long GET /app takes to answer, and publicDelay how
	// long GET /apps/{slug} does. publicStatus is what the latter answers:
	// 404, as for a private app, unless set, and 200 for a public one.
	// publicCalls counts its calls.
	appDelay     time.Duration
	publicDelay  time.Duration
	publicStatus int
	publicCalls  int
	// ahead is how far the clock of the apps that NewApp returns is ahead
	// of the time.
	ahead time.Duration
}

// appNow is the clock of the apps that NewApp returns.
func (f *fakeGitHub) appNow() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return time.Now().Add(f.ahead)
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{t: t, pem: testPEM(t), accountType: "Organization",
		apps:          map[string]fakeApp{"code-1": firstApp, "code-2": secondApp},
		installations: map[string]int{}, types: map[string]string{}, selections: map[string]string{},
		suspended: map[string]bool{}, reposStatus: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/{login}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.accountCalls++
		if r.Header.Get("Authorization") != "" {
			t.Errorf("the owner's account was read with credentials")
		}
		if f.accountStatus != 0 {
			w.WriteHeader(f.accountStatus)
			_, _ = io.WriteString(w, `{"message":"no"}`)
			return
		}
		login := r.PathValue("login")
		if f.accountLogin != "" {
			login = f.accountLogin
		}
		_, _ = fmt.Fprintf(w, `{"id":9,"login":%q,"type":%q}`, login, f.accountType)
	})
	mux.HandleFunc("POST /app-manifests/{code}/conversions", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.conversions++
		a, ok := f.apps[r.PathValue("code")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		delete(f.apps, r.PathValue("code"))
		secret := any(a.webhookSecret)
		if a.noSecret {
			secret = nil
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": a.id, "slug": a.slug, "name": "PullCue acme", "owner": cmp.Or(a.owner, githubapp.Account{ID: 9, Login: "acme", Type: "Organization"}),
			"html_url": testWeb + "/apps/" + a.slug, "client_id": a.clientID, "client_secret": a.clientSecret,
			"webhook_secret": secret, "pem": f.pem,
		})
	})
	mux.HandleFunc("GET /app", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.appCalls++
		time.Sleep(f.appDelay)
		if f.gone[issuer(r)] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if f.appStatus != 0 {
			w.WriteHeader(f.appStatus)
			return
		}
		_, _ = io.WriteString(w, `{"id":101,"slug":"pullcue-acme","name":"PullCue acme","owner":{"login":"acme","type":"Organization"}}`)
	})
	mux.HandleFunc("GET /apps/{slug}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("whether the app is public was asked with credentials")
		}
		f.mu.Lock()
		f.publicCalls++
		delay, status := f.publicDelay, cmp.Or(f.publicStatus, http.StatusNotFound)
		f.mu.Unlock()
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = io.WriteString(w, `{"id":101,"slug":"pullcue-acme"}`)
			return
		}
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	})
	mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.installationsCalls++
		if f.installationsStatus != 0 {
			w.WriteHeader(f.installationsStatus)
			_, _ = io.WriteString(w, `{"message":"Server Error"}`)
			return
		}
		items := []map[string]any{}
		for i, login := range slices.Sorted(maps.Keys(f.installations)) {
			item := map[string]any{"id": i + 1, "account": map[string]any{"id": f.ids[login], "login": login, "type": cmp.Or(f.types[login], "Organization")},
				"repository_selection": cmp.Or(f.selections[login], "all")}
			if f.suspended[login] {
				item["suspended_at"] = "2026-12-01T10:00:00Z"
			}
			items = append(items, item)
		}
		_ = json.NewEncoder(w).Encode(items)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_%s","expires_at":%q}`, r.PathValue("id"), time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		logins := slices.Sorted(maps.Keys(f.installations))
		var id int
		_, _ = fmt.Sscanf(r.Header.Get("Authorization"), "token ghs_%d", &id)
		login := logins[id-1]
		if status := f.reposStatus[login]; status != 0 {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"message":"Server Error"}`)
			return
		}
		perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		repos := []map[string]any{}
		for i := range min(f.installations[login], perPage) {
			repos = append(repos, map[string]any{"id": i + 1, "full_name": repoName(login, i+1)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": f.installations[login], "repositories": repos})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// repoName is the full name of an installation's nth repository, as the
// stand-in for GitHub names it.
func repoName(login string, n int) string { return fmt.Sprintf("%s/repo-%04d", login, n) }

func (f *fakeGitHub) count(n *int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *n
}

func (f *fakeGitHub) set(do func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	do()
}

// flowWizard returns a wizard whose GitHub half is not set up, for the
// owner acme, against the stand-in.
func flowWizard(t *testing.T, f *fakeGitHub) (*Wizard, *clock, *syncBuffer) {
	t.Helper()
	return newWizard(t, flowDeps(f))
}

// flowDeps is what flowWizard gives the wizard.
func flowDeps(f *fakeGitHub) Deps {
	return Deps{
		Owner:      "acme",
		GitHubWeb:  testWeb,
		GitHubAPI:  f.srv.URL,
		GitHubSpec: githubapp.CurrentSpec(),
		NewApp: func(appID int64, pemText string) (*githubapp.App, error) {
			key, err := config.ParsePrivateKey(pemText)
			if err != nil {
				return nil, err
			}
			return githubapp.NewApp(appID, key, f.srv.URL, f.srv.URL+"/graphql", f.appNow), nil
		},
	}
}

var (
	createFormRE = regexp.MustCompile(`<form method="post" action="([^"]+)">\s*<input type="hidden" name="manifest" value="([^"]*)">`)
	downloadRE   = regexp.MustCompile(`<a href="([^"]+)" download="pullcue-github-secrets.env" class="button secondary">Download</a>`)
	linkRE       = regexp.MustCompile(`<a class="button" href="([^"]+)" target="_blank" rel="noopener">Open GitHub's registration form</a>`)
)

// createForm returns the Create button's form address and manifest.
func createForm(t *testing.T, body string) (*url.URL, string) {
	t.Helper()
	m := createFormRE.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no Create form:\n%s", body)
	}
	u, err := url.Parse(html.UnescapeString(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	return u, html.UnescapeString(m[2])
}

// created comes back from GitHub with code and state, with the cookie if it
// is not nil.
func created(w *Wizard, code, state string, c *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, CreatedPath+"?"+url.Values{"code": {code}, "state": {state}}.Encode(), nil)
	if c != nil {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	w.Created(rec, r)
	return rec
}

// saved presses "I have saved it" for the app the wizard holds.
func saved(w *Wizard, c *http.Cookie, origin string) *httptest.ResponseRecorder {
	var id string
	w.mu.Lock()
	if w.created != nil {
		id = strconv.FormatInt(w.created.app.ID, 10)
	}
	w.mu.Unlock()
	return savedFor(w, c, origin, id)
}

// savedFor presses "I have saved it" on the page that shows the app id.
func savedFor(w *Wizard, c *http.Cookie, origin, id string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, SavedPath, strings.NewReader(url.Values{"app": {id}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if c != nil {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	w.Saved(rec, r)
	return rec
}

// stateOf draws the GitHub half's first screen and returns the state its
// Create form carries.
func stateOf(t *testing.T, w *Wizard, c *http.Cookie) string {
	t.Helper()
	u, _ := createForm(t, githubGet(w, c).Body.String())
	return u.Query().Get("state")
}

// allOf is every response's headers and body as one string.
func allOf(rec *httptest.ResponseRecorder) string {
	var b strings.Builder
	_ = rec.Header().Write(&b)
	b.WriteString(rec.Body.String())
	return b.String()
}

func holdsAny(s string, secrets []string) string {
	for _, v := range secrets {
		if strings.Contains(s, v) {
			return v
		}
	}
	return ""
}

// The whole flow, from the button to the install confirmation, with the
// block shown until it is saved and never after, and the setup home's card
// following each step.
func TestGitHubFlow(t *testing.T) {
	f := newFakeGitHub(t)
	w, clk, logs := flowWizard(t, f)
	secrets := firstApp.secrets(f.pem)
	c := signIn(t, w)
	card := func() string { t.Helper(); return gitHubSection(t, get(w, c).Body.String()) }
	pill := `<a class="pill" href="` + testWeb + `/apps/pullcue-acme" target="_blank" rel="noopener">PullCue acme</a>`

	// The home leads to the GitHub half's first screen.
	if body := card(); !strings.Contains(body, cardButton("/setup/github", "Set up the GitHub App")) {
		t.Errorf("card:\n%s", body)
	}

	// The button: GitHub's form for the organisation, with a state, and the
	// manifest for this deployment.
	rec := githubGet(w, c)
	checkHeaders(t, rec)
	body := rec.Body.String()
	for _, want := range []string{
		"<title>Create the GitHub App - PullCue</title>",
		`<p class="trail"><a href="/setup">Setup home</a> / GitHub App · Step 1 of 4</p>`,
		"<p>PullCue reads pull requests through a GitHub App. Choose by how many organisations PullCue will watch.</p>",
		`<h2 class="step">One organisation</h2>`,
		"<p>The GitHub App will belong to <strong>acme</strong>. This button creates it. You type nothing into GitHub. This is also the way for one organisation that is part of an enterprise.</p>",
		"<p><strong>What happens when you click</strong></p>",
		"It suggests <strong>PullCue acme</strong>, because the name must be unique across GitHub. Change it if you like.</li>",
		"<li>GitHub creates it and sends you back here, to save its secrets.</li>",
		`<p class="note">You need to be an owner of <a href="` + testWeb + `/acme" target="_blank" rel="noopener">` + testWeb + `/acme</a></p>`,
		`<button type="submit">Create the GitHub App</button>`,
		`<h2 class="step">Several organisations in an enterprise</h2>`,
		`<p><a class="button secondary" href="/setup/github/manual?kind=enterprise">Create the GitHub App for an enterprise</a></p>`,
		`<p>If the private key must never pass through a service, <a href="/setup/github/manual">register the GitHub App by hand instead</a>.</p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the screen lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "A GitHub App already exists") || strings.Contains(body, "Install the GitHub App") {
		t.Errorf("the screen speaks of an app before one exists:\n%s", body)
	}
	form, manifest := createForm(t, body)
	state := form.Query().Get("state")
	if form.Scheme+"://"+form.Host+form.Path != testWeb+"/organizations/acme/settings/apps/new" || len(state) < 20 || len(form.Query()) != 1 {
		t.Errorf("form address %s", form)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "form-action 'self' "+testWeb+"/organizations/acme/settings/apps/new;") || strings.Contains(csp, "state") {
		t.Errorf("CSP %q", csp)
	}
	var m struct {
		Name           string               `json:"name"`
		URL            string               `json:"url"`
		HookAttributes struct{ URL string } `json:"hook_attributes"`
		RedirectURL    string               `json:"redirect_url"`
		CallbackURLs   []string             `json:"callback_urls"`
		SetupURL       string               `json:"setup_url"`
		Public         bool                 `json:"public"`
		DefaultEvents  []string             `json:"default_events"`
		Permissions    map[string]string    `json:"default_permissions"`
	}
	if err := json.Unmarshal([]byte(manifest), &m); err != nil {
		t.Fatalf("manifest %q: %v", manifest, err)
	}
	spec := githubapp.CurrentSpec()
	if m.Name != "PullCue acme" || m.URL != githubapp.Homepage || m.HookAttributes.URL != testBase+"/github/webhook" ||
		m.RedirectURL != testBase+"/setup/github/created" || !slices.Equal(m.CallbackURLs, []string{testBase + "/github/connect"}) ||
		m.SetupURL != testBase+"/github/installed" || m.Public ||
		!slices.Equal(m.DefaultEvents, spec.Events) || !maps.Equal(m.Permissions, spec.Permissions) {
		t.Errorf("manifest %+v", m)
	}

	// Back from GitHub, without the sign-in cookie: the code is exchanged,
	// and the screen that shows the block still needs the cookie.
	rec = created(w, "code-1", state, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup/github/secrets" {
		t.Fatalf("created: %d to %q\n%s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	if v := holdsAny(allOf(rec), secrets); v != "" {
		t.Errorf("the redirect holds %q", v)
	}
	for _, rec := range []*httptest.ResponseRecorder{get(w, nil), githubGet(w, nil), secretsGet(w, nil), installGet(w, nil)} {
		if !isSignInForm(rec) || holdsAny(allOf(rec), secrets) != "" {
			t.Errorf("the block without the cookie:\n%s", rec.Body)
		}
	}

	// The block, its Download link and the form that ends the step.
	rec = secretsGet(w, c)
	checkHeaders(t, rec)
	body = rec.Body.String()
	app := githubapp.CreatedApp{ID: 101, ClientID: firstApp.clientID, ClientSecret: firstApp.clientSecret, WebhookSecret: firstApp.webhookSecret, PEM: f.pem}
	block := githubBlock(app)
	for _, want := range []string{
		"<title>Save the GitHub App's secrets - PullCue</title>",
		`<p class="trail"><a href="/setup">Setup home</a> / GitHub App · Step 2 of 4</p>`,
		"<p>GitHub created " + pill + ". These five lines are its credentials.</p>",
		`<div class="notice danger">` + "\n<h2>Save these now. You will not see them again.</h2>",
		"<p>GitHub hands out the private key only this one time. PullCue shows this block until you click <strong>I have saved it</strong>, for an hour at most, and keeps no copy. If PullCue restarts before then, the block is lost and the GitHub App has to be deleted and created again.</p>",
		`<textarea id="pullcue-github-secrets" readonly rows="6" aria-label="The block of secrets">` + html.EscapeString(block) + "</textarea>",
		"Saves it as <code>pullcue-github-secrets.env</code>. Or copy it into your password manager.",
		`<p>Then add the secrets to PullCue, or pass them to the person who will, over a secure channel and not by email or chat. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to add them</a></p>`,
		`<form method="post" action="/setup/github/saved" data-reload>` + "\n" + `<input type="hidden" name="app" value="101">` + "\n" + `<p><label><input type="checkbox" required> I have downloaded the block or copied it somewhere safe.</label></p>` + "\n" +
			`<p><button type="submit">I have saved it</button> <span class="note">Next: install the GitHub App</span></p>` + "\n</form>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the block's screen lacks %q:\n%s", want, body)
		}
	}
	dl := downloadRE.FindStringSubmatch(body)
	if dl == nil {
		t.Fatalf("no Download link:\n%s", body)
	}
	data, ok := strings.CutPrefix(html.UnescapeString(dl[1]), "data:text/plain;charset=utf-8;base64,")
	decoded, err := base64.StdEncoding.DecodeString(data)
	if !ok || err != nil || string(decoded) != block {
		t.Errorf("Download %q", dl[1])
	}

	// The block is on that screen and on no other answer. The first screen
	// says the app exists.
	for name, rec := range map[string]*httptest.ResponseRecorder{"the home": get(w, c), "the first screen": githubGet(w, c), "the install screen": installGet(w, c)} {
		if v := holdsAny(allOf(rec), secrets); v != "" {
			t.Errorf("%s holds %q", name, v)
		}
		if strings.Contains(rec.Body.String(), "I have saved it</button>") || strings.Contains(rec.Body.String(), "download=\"pullcue-github-secrets.env\"") {
			t.Errorf("%s has the block's form or Download:\n%s", name, rec.Body)
		}
	}
	body = githubGet(w, c).Body.String()
	if !strings.Contains(body, "<h2>A GitHub App already exists: PullCue acme</h2>") ||
		!strings.Contains(body, `<a href="`+testWeb+`/organizations/acme/settings/apps/pullcue-acme" target="_blank" rel="noopener">Open the GitHub App's settings</a>`) {
		t.Errorf("no notice that the app exists:\n%s", body)
	}
	createForm(t, body)

	// The home shows the app in progress, and Continue leads to the block.
	body = gitHubSection(t, get(w, c).Body.String())
	for _, want := range []string{`<div class="mark progress" aria-hidden="true"></div>`, `<p class="state progress">In progress</p>`, "<p>" + pill + "</p>",
		"<p><strong>What is left:</strong> save its secrets, then install it.</p>", cardButton("/setup/github/secrets", "Continue")} {
		if !strings.Contains(body, want) {
			t.Errorf("the card lacks %q:\n%s", want, body)
		}
	}

	// Installed before saving: GitHub sends the owner to /github/installed,
	// which leads to the screen that lists the installation, and the home's
	// card lists it too. The block is still shown, and Continue still leads
	// to it.
	f.set(func() { f.installations["acme"] = 12 })
	rec = httptest.NewRecorder()
	w.Installed(rec, httptest.NewRequest(http.MethodGet, "/github/installed?installation_id=999&setup_action=install", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup/github/installed" {
		t.Errorf("installed: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = installedGet(w, c)
	checkHeaders(t, rec)
	if body = rec.Body.String(); !strings.Contains(body, "<h1>The GitHub App is installed</h1>") || !strings.Contains(body, installedOn("acme", " with 12 repositories available.")) ||
		!strings.Contains(body, "<div>acme/repo-0010</div>") || holdsAny(allOf(rec), secrets) != "" {
		t.Errorf("the installed screen:\n%s", body)
	}
	body = card()
	if !strings.Contains(body, installedOn("acme", " with 12 repositories available.")) ||
		!strings.Contains(body, "<p><strong>What is left:</strong> save its secrets.</p>") || !strings.Contains(body, cardButton("/setup/github/secrets", "Continue")) {
		t.Errorf("after installing:\n%s", body)
	}
	if body = secretsGet(w, c).Body.String(); !strings.Contains(body, html.EscapeString(block)) {
		t.Errorf("after installing, no block:\n%s", body)
	}

	// Pressed on a page that shows another app, or none, it changes nothing,
	// and leads to the block that is not saved yet.
	for _, id := range []string{"100", "", "101x"} {
		if rec = savedFor(w, c, testOrigin, id); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup/github/secrets" {
			t.Errorf("saved for app %q: %d to %q", id, rec.Code, rec.Header().Get("Location"))
		}
		if body = secretsGet(w, c).Body.String(); !strings.Contains(body, html.EscapeString(block)) {
			t.Errorf("saved for app %q: no block:\n%s", id, body)
		}
	}

	// Saved, without the tick box, which the browser requires and the
	// handler does not: the block is gone for good, and the owner is led to
	// installing, also by a second press.
	for range 2 {
		if rec = saved(w, c, testOrigin); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup/github/install" {
			t.Fatalf("saved: %d to %q", rec.Code, rec.Header().Get("Location"))
		}
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{"the home": get(w, c), "the first screen": githubGet(w, c),
		"the block's screen": secretsGet(w, c), "the install screen": installGet(w, c), "the installed screen": installedGet(w, c)} {
		if v := holdsAny(allOf(rec), secrets); v != "" {
			t.Errorf("after saving, %s holds %q", name, v)
		}
	}
	body = secretsGet(w, c).Body.String()
	for _, want := range []string{"<p>GitHub created " + pill + ". Its secrets have been saved, and are not shown again.</p>",
		`<p><a class="button" href="/setup/github/install">Install the GitHub App</a></p>`} {
		if !strings.Contains(body, want) {
			t.Errorf("after saving, the block's screen lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "I have saved it</button>") || strings.Contains(body, "Download") || strings.Contains(body, "<textarea") {
		t.Errorf("after saving, the block's screen:\n%s", body)
	}

	// The install screen: the app, the optional icon, and the button to
	// GitHub's install page, in the same tab.
	rec = installGet(w, c)
	checkHeaders(t, rec)
	body = rec.Body.String()
	for _, want := range []string{
		"<title>Install the GitHub App - PullCue</title>",
		`<p class="trail"><a href="/setup">Setup home</a> / GitHub App · Step 3 of 4</p>`,
		"<p>" + pill + " exists, but it sees no repositories until it is installed.</p>",
		`<h2>Give the GitHub App its icon <span class="label">Optional</span></h2>`,
		`<li><a class="button secondary small" href="/setup/assets/github-icon.png" download="github-icon.png">Download github-icon.png</a></li>`,
		`<li><a href="` + testWeb + `/organizations/acme/settings/apps/pullcue-acme" target="_blank" rel="noopener">Open the GitHub App's settings</a>. Under "Display information", click <strong>Upload a logo</strong>, choose github-icon.png, then click <strong>Set new avatar</strong>.</li>` + "\n" +
			`<li>Set <strong>Badge background color</strong>, which appears after the upload, to <code id="badge-color">#1F1B2D</code>. <button type="button" class="secondary small" data-copy="badge-color" data-needs-script hidden>Copy</button> GitHub saves it by itself.</li>`,
		`<p class="note">You can do this later, or skip it. Nothing depends on it.</p>`,
		"<p>GitHub asks which repositories PullCue may see: all of them, or the ones you select. You can change the selection later in GitHub, and PullCue follows the change without a restart.</p>",
		`<p><a class="button" href="` + testWeb + `/apps/pullcue-acme/installations/new">Install the GitHub App</a></p>`,
		`<p class="note">GitHub sends you back here when it is done. Already installed it? <a href="/setup/github/installed">Check the installation</a></p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the install screen lacks %q:\n%s", want, body)
		}
	}
	if strings.Index(body, "Give the GitHub App its icon") > strings.Index(body, ">Install the GitHub App</a>") || strings.Contains(body, "By hand:") {
		t.Errorf("the icon's box is not before the button, or has the way by hand:\n%s", body)
	}

	// The home shows the half finished here: what is left is to add the
	// secrets to PullCue and restart it.
	finished := []string{`<div class="mark done" aria-hidden="true">&#10003;</div>`, `<p class="state done">Created and installed</p>`, "<p>" + pill + "</p>",
		installedOn("acme", " with 12 repositories available."),
		`<p><strong>What is left:</strong> add the GitHub App&#39;s secrets to PullCue, then restart it. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to add them</a></p>`,
		startAgainLink("/setup/github")}
	body = card()
	for _, want := range finished {
		if !strings.Contains(body, want) {
			t.Errorf("the finished card lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Continue") {
		t.Errorf("the finished card leads on:\n%s", body)
	}

	// An hour after creation, the install check stops, and the app's names
	// and what the check found stay until a restart.
	calls := f.count(&f.appCalls)
	clk.t = clk.t.Add(heldFor)
	body = card()
	for _, want := range finished {
		if !strings.Contains(body, want) {
			t.Errorf("an hour on, the finished card lacks %q:\n%s", want, body)
		}
	}
	body = githubGet(w, c).Body.String()
	if !strings.Contains(body, "<h2>A GitHub App already exists: PullCue acme</h2>") || !strings.Contains(body, "Create the GitHub App") {
		t.Errorf("an hour on:\n%s", body)
	}
	if body = installGet(w, c).Body.String(); !strings.Contains(body, "/apps/pullcue-acme/installations/new") {
		t.Errorf("an hour on, the install screen:\n%s", body)
	}
	if f.count(&f.appCalls) != calls {
		t.Errorf("the install check ran an hour after creation")
	}
	if w.created == nil || w.created.client != nil || !w.created.expired || w.created.app.Slug != "pullcue-acme" {
		t.Errorf("an hour on, the app held is %+v", w.created)
	}

	// The owner's account was read once, and no value nor the code reached
	// the log.
	if n := f.count(&f.accountCalls); n != 1 {
		t.Errorf("the owner's account was read %d times", n)
	}
	if v := holdsAny(logs.String(), append(secrets, "code-1")); v != "" {
		t.Errorf("the log holds %q:\n%s", v, logs)
	}
	if !strings.Contains(logs.String(), `msg="GitHub App created"`) || !strings.Contains(logs.String(), "github_app=pullcue-acme") {
		t.Errorf("the creation is not logged:\n%s", logs)
	}
}

// Without "I have saved it", the block is shown for an hour and then gone:
// its screen says the hour has passed, and the half is still in progress.
func TestGitHubBlockExpires(t *testing.T) {
	f := newFakeGitHub(t)
	w, clk, _ := flowWizard(t, f)
	c := signIn(t, w)
	if rec := created(w, "code-1", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	clk.t = clk.t.Add(heldFor - time.Second)
	if body := secretsGet(w, c).Body.String(); !strings.Contains(body, firstApp.clientSecret) {
		t.Errorf("the block is gone before the hour:\n%s", body)
	}
	clk.t = clk.t.Add(time.Second)
	for name, rec := range map[string]*httptest.ResponseRecorder{"the block's screen": secretsGet(w, c), "the GitHub screen": githubGet(w, c),
		"the install screen": installGet(w, c), "the home": get(w, c)} {
		if v := holdsAny(allOf(rec), firstApp.secrets(f.pem)); v != "" || strings.Contains(rec.Body.String(), "I have saved it") {
			t.Errorf("an hour on, %s holds %q:\n%s", name, v, rec.Body)
		}
	}
	body := secretsGet(w, c).Body.String()
	for _, want := range []string{
		`<p>GitHub created <a class="pill" href="` + testWeb + `/apps/pullcue-acme" target="_blank" rel="noopener">PullCue acme</a>. The hour to save its secrets has passed, and they are gone.</p>`,
		`<p><a href="/setup/github/help#not-saved">Help, something went wrong</a></p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("an hour on, the block's screen lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<textarea") || strings.Contains(body, "have been saved") || strings.Contains(body, "Install the GitHub App") ||
		strings.Contains(body, `href="/setup/github/help"`) {
		t.Errorf("an hour on, the block's screen:\n%s", body)
	}
	body = gitHubSection(t, get(w, c).Body.String())
	for _, want := range []string{`<p class="state progress">In progress</p>`,
		"<p><strong>What is left:</strong> the hour to save its secrets has passed.</p>", cardButton("/setup/github/secrets", "Continue")} {
		if !strings.Contains(body, want) {
			t.Errorf("an hour on, the card lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "save its secrets.") || strings.Contains(body, "then install it") {
		t.Errorf("an hour on, the card asks to save the block:\n%s", body)
	}
	if w.created.app.ClientSecret != "" || w.created.app.PEM != "" || w.created.app.WebhookSecret != "" || w.created.app.ClientID != "" {
		t.Errorf("an hour on, the credentials are held")
	}
}

// An app saved within the hour and installed after it, when PullCue no
// longer holds its key to check: the card says it was created, and what is
// left, installing included.
func TestGitHubInstalledAfterTheHour(t *testing.T) {
	f := newFakeGitHub(t)
	w, clk, _ := flowWizard(t, f)
	c := signIn(t, w)
	if rec := created(w, "code-1", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	if rec := saved(w, c, testOrigin); rec.Code != http.StatusSeeOther {
		t.Fatalf("saved: %d", rec.Code)
	}
	if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, "<p><strong>What is left:</strong> install it.</p>") {
		t.Errorf("saved, not installed:\n%s", body)
	}
	clk.t = clk.t.Add(heldFor)
	f.set(func() { f.installations["acme"] = 12 })
	body := gitHubSection(t, get(w, c).Body.String())
	for _, want := range []string{`<div class="mark done" aria-hidden="true">&#10003;</div>`, `<p class="state done">Created</p>`,
		`<p><strong>What is left:</strong> install it on GitHub if you have not, then add its secrets to PullCue and restart PullCue. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to add them</a></p>`,
		startAgainLink("/setup/github")} {
		if !strings.Contains(body, want) {
			t.Errorf("an hour on, the card lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Installed on") || strings.Contains(body, "Continue") || strings.Contains(body, "Created and installed") {
		t.Errorf("an hour on, the card:\n%s", body)
	}
}

// A second app created from the page replaces the first.
func TestSecondCreation(t *testing.T) {
	f := newFakeGitHub(t)
	w, _, _ := flowWizard(t, f)
	c := signIn(t, w)
	first, second := stateOf(t, w, c), stateOf(t, w, c)
	if first == second {
		t.Fatal("two draws gave the same state")
	}
	if rec := created(w, "code-1", first, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("first: %d", rec.Code)
	}
	if rec := saved(w, c, testOrigin); rec.Code != http.StatusSeeOther {
		t.Fatalf("saved: %d", rec.Code)
	}
	if rec := created(w, "code-2", second, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("second: %d", rec.Code)
	}
	body := secretsGet(w, c).Body.String()
	if !strings.Contains(body, secondApp.clientSecret) || strings.Contains(body, firstApp.clientSecret) || !strings.Contains(body, "I have saved it") ||
		!strings.Contains(body, ">PullCue acme</a>. These five lines") || !strings.Contains(body, `href="`+testWeb+`/apps/pullcue-acme-2"`) {
		t.Errorf("after the second creation, the block's screen:\n%s", body)
	}
	body = installGet(w, c).Body.String()
	if !strings.Contains(body, "/apps/pullcue-acme-2/installations/new") || strings.Contains(body, "/apps/pullcue-acme/installations/new") ||
		!strings.Contains(body, "/settings/apps/pullcue-acme-2\"") {
		t.Errorf("after the second creation, the install screen:\n%s", body)
	}
}

// noApp is what the block's screen and the install screen say when PullCue
// holds no app created in this run.
const noApp = "<p>PullCue holds no new GitHub App. None has been created here since PullCue last started.</p>\n" +
	`<p><a href="/setup/github">Create the GitHub App</a></p>` + "\n" +
	`<p><a href="/setup/github/help">Help, something went wrong</a></p>`

// With no app created in this run, as after a restart, the block's screen
// and the install screen say so and lead to the first screen and the help
// screen, whatever the stored variables hold.
func TestScreensWithNoApp(t *testing.T) {
	for _, d := range []Deps{{}, {GitHub: allGitHub, GitHubCheck: accepted(inst("acme", 2))}} {
		d.GitHubWeb = testWeb
		w, _, _ := newWizard(t, d)
		c := signIn(t, w)
		for name, rec := range map[string]*httptest.ResponseRecorder{"the block's screen": secretsGet(w, c), "the install screen": installGet(w, c)} {
			checkHeaders(t, rec)
			body := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(body, noApp) {
				t.Errorf("%s: %d\n%s", name, rec.Code, body)
			}
			for _, notWant := range []string{"<form", "<textarea", "class=\"pill\"", "installations/new", "Give the GitHub App its icon", "class=\"button\""} {
				if strings.Contains(body, notWant) {
					t.Errorf("%s has %q:\n%s", name, notWant, body)
				}
			}
		}
	}
}

// A state works once, for an hour, and only if the page gave it out. A
// refused state never reaches GitHub.
func TestCreatedState(t *testing.T) {
	f := newFakeGitHub(t)
	w, clk, logs := flowWizard(t, f)
	c := signIn(t, w)

	for _, state := range []string{"", "made-up"} {
		rec := created(w, "code-1", state, c)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "cannot be used") ||
			!strings.Contains(rec.Body.String(), "<p>Then click Create the GitHub App again.</p>") ||
			!strings.Contains(rec.Body.String(), `<a href="/setup/github">Back to the setup page</a>`) {
			t.Errorf("state %q: %d\n%s", state, rec.Code, rec.Body)
		}
		checkHeaders(t, rec)
	}
	if n := f.count(&f.conversions); n != 0 {
		t.Errorf("%d conversions for unknown states", n)
	}

	state := stateOf(t, w, c)
	if rec := created(w, "code-1", state, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	if rec := created(w, "code-1", state, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("replayed: %d", rec.Code)
	}
	if n := f.count(&f.conversions); n != 1 {
		t.Errorf("%d conversions", n)
	}

	state = stateOf(t, w, c)
	clk.t = clk.t.Add(heldFor)
	if rec := created(w, "code-2", state, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("an hour-old state: %d", rec.Code)
	}
	if strings.Contains(logs.String(), "made-up") || strings.Contains(logs.String(), state) {
		t.Errorf("the log holds a state:\n%s", logs)
	}
}

// A code GitHub refuses, and an app created without a webhook secret, get a
// page that says what to do, and hold nothing.
func TestCreatedFails(t *testing.T) {
	f := newFakeGitHub(t)
	noSecret := secondApp
	noSecret.noSecret = true
	f.set(func() { f.apps["code-2"] = noSecret })
	w, _, logs := flowWizard(t, f)
	c := signIn(t, w)

	rec := created(w, "made-up-code", stateOf(t, w, c), nil)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "did not hand over") ||
		!strings.Contains(rec.Body.String(), "404") || !strings.Contains(rec.Body.String(), "delete it") {
		t.Errorf("refused code: %d\n%s", rec.Code, rec.Body)
	}
	rec = created(w, "code-2", stateOf(t, w, c), nil)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "pullcue-acme-2 without a webhook secret") ||
		!strings.Contains(rec.Body.String(), `href="`+testWeb+`/apps/pullcue-acme-2"`) {
		t.Errorf("no webhook secret: %d\n%s", rec.Code, rec.Body)
	}
	if v := holdsAny(allOf(rec), noSecret.secrets(f.pem)); v != "" {
		t.Errorf("the page holds %q", v)
	}
	if body := githubGet(w, c).Body.String(); strings.Contains(body, "A GitHub App already exists") {
		t.Errorf("an app is held:\n%s", body)
	}
	for _, rec := range []*httptest.ResponseRecorder{secretsGet(w, c), installGet(w, c)} {
		if body := rec.Body.String(); !strings.Contains(body, noApp) {
			t.Errorf("an app is held:\n%s", body)
		}
	}
	if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, "Not set up") {
		t.Errorf("an app is held:\n%s", body)
	}
	if v := holdsAny(logs.String(), append(noSecret.secrets(f.pem), "made-up-code", "code-2")); v != "" {
		t.Errorf("the log holds %q:\n%s", v, logs)
	}
}

// GitHub's form for a personal account creates the app under whoever is
// signed in there. An app under another account than PULLCUE_GITHUB_OWNER
// gets a page that names both, and its credentials are not held. An app held
// already stays.
func TestCreatedWrongOwner(t *testing.T) {
	f := newFakeGitHub(t)
	wrong := secondApp
	wrong.owner = githubapp.Account{ID: 10, Login: "mallory", Type: "User"}
	f.set(func() {
		f.accountType = "User"
		right := firstApp
		right.owner = githubapp.Account{ID: 9, Login: "acme", Type: "User"}
		f.apps = map[string]fakeApp{"code-1": right, "code-2": wrong, "code-3": wrong}
	})
	w, _, logs := flowWizard(t, f)
	c := signIn(t, w)

	refused := func(code string) {
		t.Helper()
		rec := created(w, code, stateOf(t, w, c), c)
		checkHeaders(t, rec)
		body := rec.Body.String()
		if rec.Code != http.StatusConflict {
			t.Errorf("%d\n%s", rec.Code, body)
		}
		for _, want := range []string{
			"<title>The GitHub App belongs to the wrong account - PullCue</title>",
			"<p>GitHub created PullCue acme under mallory, but PULLCUE_GITHUB_OWNER is acme. ",
			"while you are signed in to GitHub as mallory: open its settings",
			"<p>Then sign in to GitHub as acme, ",
			"Then set PULLCUE_GITHUB_OWNER to mallory, restart PullCue",
			`<a href="` + testWeb + `/settings/apps/pullcue-acme-2" target="_blank" rel="noopener">The GitHub App&#39;s settings</a>`,
			`<a href="/setup/github">Back to the setup page</a>`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("the page lacks %q:\n%s", want, body)
			}
		}
		if strings.Contains(body, HelpPath) || strings.Contains(body, firstApp.slug+`"`) {
			t.Errorf("the page leads to the app held before:\n%s", body)
		}
		if v := holdsAny(allOf(rec), wrong.secrets(f.pem)); v != "" {
			t.Errorf("the page holds %q", v)
		}
	}

	refused("code-2")
	if body := secretsGet(w, c).Body.String(); !strings.Contains(body, noApp) {
		t.Errorf("the app is held:\n%s", body)
	}
	if rec := created(w, "code-1", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("the right owner: %d\n%s", rec.Code, rec.Body)
	}
	refused("code-3")
	if body := secretsGet(w, c).Body.String(); !strings.Contains(body, firstApp.clientSecret) || strings.Contains(body, wrong.clientSecret) {
		t.Errorf("the app held before is gone:\n%s", body)
	}
	if s := logs.String(); !strings.Contains(s, `msg="GitHub App created under the wrong account, so it is not used"`) || !strings.Contains(s, "owner=mallory want=acme") {
		t.Errorf("the log:\n%s", s)
	}
	if v := holdsAny(logs.String(), append(wrong.secrets(f.pem), "code-2", "code-3")); v != "" {
		t.Errorf("the log holds %q:\n%s", v, logs)
	}
}

// The owner is compared by its ID, so neither the case of the configured
// name nor a rename on GitHub matters.
func TestCreatedOwnerByID(t *testing.T) {
	f := newFakeGitHub(t)
	renamed := firstApp
	renamed.owner = githubapp.Account{ID: 9, Login: "Acme-Renamed", Type: "Organization"}
	f.set(func() { f.apps["code-1"] = renamed })
	w, _, _ := flowWizard(t, f)
	if rec := created(w, "code-1", stateOf(t, w, signIn(t, w)), nil); rec.Code != http.StatusSeeOther {
		t.Errorf("%d\n%s", rec.Code, rec.Body)
	}
}

// "I have saved it" needs the page's origin and the sign-in.
func TestSavedRefused(t *testing.T) {
	f := newFakeGitHub(t)
	w, _, _ := flowWizard(t, f)
	c := signIn(t, w)
	if rec := created(w, "code-1", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	if rec := saved(w, c, "https://elsewhere.example.com"); rec.Code != http.StatusForbidden {
		t.Errorf("foreign origin: %d", rec.Code)
	}
	if rec := saved(w, c, ""); rec.Code != http.StatusForbidden {
		t.Errorf("no origin: %d", rec.Code)
	}
	if rec := saved(w, c, "null"); rec.Code != http.StatusForbidden {
		t.Errorf("null origin: %d", rec.Code)
	}
	if rec := saved(w, nil, testOrigin); rec.Code != http.StatusUnauthorized || !isSignInForm(rec) {
		t.Errorf("not signed in: %d", rec.Code)
	}
	if body := secretsGet(w, c).Body.String(); !strings.Contains(body, firstApp.clientSecret) {
		t.Errorf("a refused press hid the block:\n%s", body)
	}
}

// What stands in place of the button when the owner is not known, and the
// form for a personal account.
func TestCreateButtonOwner(t *testing.T) {
	t.Run("no owner", func(t *testing.T) {
		f := newFakeGitHub(t)
		w, _, _ := newWizard(t, Deps{GitHubWeb: testWeb, GitHubAPI: f.srv.URL, GitHubSpec: githubapp.CurrentSpec()})
		rec := githubGet(w, signIn(t, w))
		body := rec.Body.String()
		if !strings.Contains(body, `<p class="wrong">Set PULLCUE_GITHUB_OWNER`) || createFormRE.MatchString(body) || !strings.Contains(body, `<a href="/setup/github/manual">register the GitHub App by hand instead</a>`) ||
			!strings.Contains(body, `href="/setup/github/manual?kind=enterprise">Create the GitHub App for an enterprise</a>`) {
			t.Errorf("screen:\n%s", body)
		}
		for _, notWant := range []string{"will belong to", "What happens when you click", "You need to be an owner of <a", "You need to be signed in"} {
			if strings.Contains(body, notWant) {
				t.Errorf("with no owner, the screen has %q:\n%s", notWant, body)
			}
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self';") {
			t.Errorf("CSP %q", csp)
		}
		if f.count(&f.accountCalls) != 0 {
			t.Error("GitHub was asked about no owner")
		}
	})
	t.Run("no such account", func(t *testing.T) {
		f := newFakeGitHub(t)
		f.set(func() { f.accountStatus = http.StatusNotFound })
		w, _, _ := flowWizard(t, f)
		body := githubGet(w, signIn(t, w)).Body.String()
		if !strings.Contains(body, `<p class="wrong">GitHub has no account named acme`) || createFormRE.MatchString(body) ||
			strings.Contains(body, "You need to be an owner of <a") || strings.Contains(body, "will belong to") || strings.Contains(body, "What happens when you click") ||
			!strings.Contains(body, `<h2 class="step">One organisation, or a personal account</h2>`) ||
			!strings.Contains(body, "Create the GitHub App for an enterprise</a>") {
			t.Errorf("screen:\n%s", body)
		}
	})
	t.Run("GitHub unreachable, then reached", func(t *testing.T) {
		f := newFakeGitHub(t)
		f.set(func() { f.accountStatus = http.StatusBadGateway })
		w, _, _ := flowWizard(t, f)
		c := signIn(t, w)
		rec := githubGet(w, c)
		body := rec.Body.String()
		if !strings.Contains(body, "GitHub could not be asked whether acme is an organisation") || createFormRE.MatchString(body) {
			t.Errorf("screen:\n%s", body)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self';") {
			t.Errorf("CSP %q", csp)
		}
		f.set(func() { f.accountStatus = 0 })
		createForm(t, githubGet(w, c).Body.String())
		createForm(t, githubGet(w, c).Body.String())
		if n := f.count(&f.accountCalls); n != 2 {
			t.Errorf("the account was read %d times", n)
		}
	})
	t.Run("a personal account", func(t *testing.T) {
		f := newFakeGitHub(t)
		f.set(func() { f.accountType = "User" })
		w, _, _ := flowWizard(t, f)
		rec := githubGet(w, signIn(t, w))
		u, _ := createForm(t, rec.Body.String())
		if u.Scheme+"://"+u.Host+u.Path != testWeb+"/settings/apps/new" || u.Query().Get("state") == "" {
			t.Errorf("form %s", u)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' "+testWeb+"/settings/apps/new;") {
			t.Errorf("CSP %q", csp)
		}
		if body := rec.Body.String(); !strings.Contains(body, `<p class="note">You need to be signed in to GitHub as acme.</p>`) || strings.Contains(body, "an owner of <a") ||
			!strings.Contains(body, `<h2 class="step">A personal account</h2>`) || strings.Contains(body, "One organisation") || strings.Contains(body, "is part of an enterprise") || strings.Contains(body, "by hand instead") {
			t.Errorf("screen:\n%s", body)
		}
	})
}

// GitHub's logins ignore case. Once GitHub has named the owner, the screen
// writes it as GitHub does, and suggests the name the manifest asks for.
func TestCreateScreenOwnerAsGitHubWritesIt(t *testing.T) {
	f := newFakeGitHub(t)
	f.set(func() { f.accountLogin = "acme" })
	w, _, _ := newWizard(t, Deps{Owner: "ACME", GitHubWeb: testWeb, GitHubAPI: f.srv.URL, GitHubSpec: githubapp.CurrentSpec()})
	body := githubGet(w, signIn(t, w)).Body.String()
	_, manifest := createForm(t, body)
	for _, want := range []string{"will belong to <strong>acme</strong>.", "It suggests <strong>PullCue acme</strong>,", `You need to be an owner of <a href="` + testWeb + `/acme" target="_blank" rel="noopener">` + testWeb + `/acme</a></p>`} {
		if !strings.Contains(body, want) {
			t.Errorf("the screen lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "ACME") || !strings.Contains(manifest, `"name":"PullCue acme"`) {
		t.Errorf("the screen or the manifest keeps the configured case:\n%s", body)
	}
}

// A stored app whose check could not reach GitHub is checked again when the
// GitHub screen is drawn, so that the notice names it and links to it. A
// Slack half that could not be reached is left for the home.
func TestCreateScreenRechecks(t *testing.T) {
	f := newFakeGitHub(t)
	calls := 0
	slackUnreachable := slackAccepted()
	slackUnreachable.Bot = slackapp.TokenCheck{Given: true, Err: errors.New("connection refused")}
	w, _, _ := newWizard(t, Deps{Owner: "acme", GitHubWeb: testWeb, GitHubAPI: f.srv.URL, GitHubSpec: githubapp.CurrentSpec(),
		GitHub: allGitHub, GitHubCheck: &githubapp.AppCheck{Err: githubError(502)},
		RecheckGitHub: func(context.Context) githubapp.AppCheck { calls++; return *accepted(inst("acme", 1)) },
		Slack:         allSlack, SlackCheck: slackUnreachable,
		RecheckSlack: func(context.Context) slackapp.Check {
			t.Error("the GitHub screen asked Slack")
			return *slackUnreachable
		}})
	body := githubGet(w, signIn(t, w)).Body.String()
	if calls != 1 || !strings.Contains(body, "<h2>A GitHub App already exists: PullCue acme</h2>") ||
		!strings.Contains(body, `href="`+testWeb+`/organizations/acme/settings/apps/pullcue-acme"`) {
		t.Errorf("%d checks:\n%s", calls, body)
	}
	githubGet(w, signIn(t, w))
	if calls != 1 {
		t.Errorf("a conclusive check was made again: %d", calls)
	}
}

// The setup home holds no form of its own, in any state of either half, and
// asks GitHub nothing about the owner. Its cards lead to the halves'
// screens.
func TestHomeHasNoForm(t *testing.T) {
	f := newFakeGitHub(t)
	refused := slackAccepted()
	refused.Bot = slackapp.TokenCheck{Given: true, Err: errors.New("invalid_auth"), Refused: true, Reason: "Slack does not recognise this bot token."}
	for _, d := range []Deps{
		{},
		{GitHub: allGitHub, GitHubCheck: accepted(inst("acme", 2)), Slack: allSlack, SlackCheck: slackAccepted()},
		{GitHub: allGitHub, GitHubCheck: &githubapp.AppCheck{Err: githubError(401)}, Slack: allSlack, SlackCheck: refused},
	} {
		d.Owner, d.GitHubWeb, d.GitHubAPI, d.GitHubSpec = "acme", testWeb, f.srv.URL, githubapp.CurrentSpec()
		w, _, _ := newWizard(t, d)
		rec := get(w, signIn(t, w))
		body := rec.Body.String()
		if strings.Contains(body, "<form") || strings.Contains(body, "<input") {
			t.Errorf("the home has a form:\n%s", body)
		}
		if !strings.Contains(body, `href="/setup/github"`) || !strings.Contains(body, `href="/setup/slack"`) {
			t.Errorf("the home does not lead to both halves:\n%s", body)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self';") {
			t.Errorf("CSP %q", csp)
		}
	}
	if f.count(&f.accountCalls) != 0 {
		t.Error("GitHub was asked about the owner")
	}
}

// The setup home's banner, introduction and foot, with nothing set up and
// with both halves working: setup mode lasts until the token is removed.
func TestHomeWording(t *testing.T) {
	for name, tt := range map[string]struct {
		d       Deps
		working int
	}{
		"nothing set up": {Deps{}, 0},
		"both working":   {Deps{GitHub: allGitHub, Slack: allSlack, GitHubCheck: accepted(inst("acme", 12)), SlackCheck: slackAccepted()}, 2},
	} {
		w, _, _ := newWizard(t, tt.d)
		body := get(w, signIn(t, w)).Body.String()
		for _, want := range []string{
			"<title>Set up PullCue - PullCue</title>",
			"<h2>This server is in setup mode</h2>\n" +
				`<p>When everything is ready, remove or empty the setup token, <code>PULLCUE_SETUP_TOKEN</code>, and restart PullCue. <a href="https://pullcue.dev/docs/installation/verify/#1-remove-the-setup-token" target="_blank" rel="noopener">How to remove it</a></p>`,
			"<p>PullCue needs a GitHub App and a Slack App. Set up each one below, in either order. Each ends with secrets for you to add to PullCue. After a restart, this page says whether they work.</p>",
			`<p class="note"><a href="https://pullcue.dev/docs/installation/" target="_blank" rel="noopener">Install guide</a></p>`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the home lacks %q:\n%s", name, want, body)
			}
		}
		if strings.Contains(body, `class="trail"`) {
			t.Errorf("%s: the home has a trail:\n%s", name, body)
		}
		if got := strings.Count(body, `<p class="state done">Working</p>`); got != tt.working {
			t.Errorf("%s: %d cards say Working, want %d:\n%s", name, got, tt.working, body)
		}
	}
}

// The card of an app created in this run, in each state the run can be in,
// with and without stored variables that are wrong.
func TestGitHubRunCard(t *testing.T) {
	app := githubapp.CreatedApp{ID: 101, Slug: "pullcue-acme", Name: "PullCue acme", HTMLURL: testWeb + "/apps/pullcue-acme"}
	found := []githubapp.InstallationCheck{inst("acme", 3)}
	wrong := halfView{HalfState: HalfState{State: Wrong, Reasons: []string{"GitHub refused the App ID and private key."}}}
	stored := "add the GitHub App's secrets to PullCue, then restart it."
	tests := []struct {
		name        string
		run         createdApp
		stored      halfView
		look, label string
		left        string
		button      bool
	}{
		{"created", createdApp{app: app}, halfView{}, "progress", "In progress", "save its secrets, then install it.", true},
		{"installed, not saved", createdApp{app: app, found: found, installed: true}, halfView{}, "progress", "In progress", "save its secrets.", true},
		{"saved, not installed", createdApp{app: app, saved: true}, halfView{}, "progress", "In progress", "install it.", true},
		{"saved, installed once and no longer", createdApp{app: app, saved: true, installed: true}, halfView{}, "done", "Created and installed", stored, false},
		{"saved and installed", createdApp{app: app, saved: true, found: found, installed: true}, halfView{}, "done", "Created and installed", stored, false},
		{"saved and installed, the hour passed", createdApp{app: app, saved: true, expired: true, found: found, installed: true}, halfView{}, "done", "Created and installed", stored, false},
		{"saved and installed, the stored variables wrong", createdApp{app: app, saved: true, found: found, installed: true}, wrong, "done", "Created and installed", stored, false},
		{"saved, the hour passed, never seen installed", createdApp{app: app, saved: true, expired: true}, halfView{}, "done", "Created",
			"install it on GitHub if you have not, then add its secrets to PullCue and restart PullCue.", false},
		{"not saved, the hour passed", createdApp{app: app, expired: true}, halfView{}, "progress", "In progress", "the hour to save its secrets has passed.", true},
		{"installed, not saved, the hour passed", createdApp{app: app, expired: true, found: found, installed: true}, halfView{}, "progress", "In progress",
			"the hour to save its secrets has passed.", true},
		{"created, the stored variables wrong", createdApp{app: app}, wrong, "progress", "In progress", "save its secrets, then install it.", true},
		{"the stored variables working", createdApp{app: app}, halfView{HalfState: HalfState{State: Working}}, "progress", "In progress", "save its secrets, then install it.", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := githubCard(testWeb, "", tt.stored, accepted(), &tt.run, nil, false)
			if k.Look != tt.look || k.Label != tt.label || k.Left != tt.left || (k.Button != nil) != tt.button ||
				(k.LeftLink != nil) == tt.button || (k.StartAgain != "") == tt.button {
				t.Errorf("card %+v", k)
			}
			next := "/setup/github/secrets"
			if tt.run.saved {
				next = "/setup/github/install"
			}
			if tt.button && *k.Button != (link{URL: next, Text: "Continue"}) {
				t.Errorf("button %+v, want Continue to %s", k.Button, next)
			}
			if !slices.Equal(k.Stored, tt.stored.Reasons) || k.Reasons != nil {
				t.Errorf("stored %q, reasons %q", k.Stored, k.Reasons)
			}
			body := draw(t, screen{file: "home", data: home{Cards: []card{k}}})
			if !strings.Contains(body, `<a class="pill" href="`+testWeb+`/apps/pullcue-acme" target="_blank" rel="noopener">PullCue acme</a>`) {
				t.Errorf("no pill:\n%s", body)
			}
			left := "<p><strong>What is left:</strong> " + html.EscapeString(tt.left)
			if !tt.button {
				left += ` <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to add them</a>`
			}
			if !strings.Contains(body, left+"</p>") {
				t.Errorf("what is left is not %q:\n%s", left, body)
			}
			if len(tt.run.found) == 0 && strings.Contains(body, "Installed on") {
				t.Errorf("an installation that was never seen:\n%s", body)
			}
			if len(tt.run.found) > 0 && !strings.Contains(body, installedOn("acme", " with 3 repositories available.")) {
				t.Errorf("no installation:\n%s", body)
			}
			if hasStored := strings.Contains(body, "<p>What PullCue has now is wrong:</p>\n<p class=\"wrong\">GitHub refused the App ID and private key.</p>"); hasStored != (tt.stored.State == Wrong) {
				t.Errorf("what is stored shown %v:\n%s", hasStored, body)
			}
		})
	}
}

// When an app already exists, the GitHub screen says to delete it first,
// and links to its settings when it knows where they are.
func TestStartAgainNotice(t *testing.T) {
	byHand := "By hand: the organisation's Settings, Developer settings, GitHub Apps, then its name. For an enterprise: the enterprise's Settings, GitHub Apps, then its name."
	owned := func(owner githubapp.Account) *githubapp.AppCheck {
		c := accepted()
		c.Registration.Owner = owner
		return c
	}
	tests := []struct {
		name     string
		half     Half
		check    *githubapp.AppCheck
		heading  string
		settings string
	}{
		{"not set up", noGitHub, nil, "", ""},
		{"an organisation's app", allGitHub, accepted(inst("acme", 1)), "A GitHub App already exists: PullCue acme", "/organizations/acme/settings/apps/pullcue-acme"},
		{"a personal account's app", allGitHub, owned(githubapp.Account{Login: "someone", Type: "User"}), "A GitHub App already exists: PullCue acme", "/settings/apps/pullcue-acme"},
		{"an enterprise's app", allGitHub, owned(githubapp.Account{Slug: "acme-ent"}), "A GitHub App already exists: PullCue acme", "/enterprises/acme-ent/settings/apps/pullcue-acme"},
		{"an owner of no known kind", allGitHub, owned(githubapp.Account{Login: "acme", Type: "Bot"}), "A GitHub App already exists: PullCue acme", ""},
		{"credentials refused", allGitHub, &githubapp.AppCheck{Err: githubError(401)}, "A GitHub App already exists", ""},
		{"GitHub unreachable", allGitHub, &githubapp.AppCheck{Err: githubError(502)}, "A GitHub App already exists", ""},
		{"a variable missing", Half{Names: githubNames, Missing: []string{"PULLCUE_GITHUB_WEBHOOK_SECRET"}}, nil, "A GitHub App already exists", ""},
		{"no app with the app ID", allGitHub, &githubapp.AppCheck{Err: githubError(404)}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeGitHub(t)
			w, _, _ := newWizard(t, Deps{Owner: "acme", GitHubWeb: testWeb, GitHubAPI: f.srv.URL, GitHubSpec: githubapp.CurrentSpec(),
				GitHub: tt.half, GitHubCheck: tt.check})
			body := githubGet(w, signIn(t, w)).Body.String()
			createForm(t, body)
			if tt.heading == "" {
				if strings.Contains(body, "already exists") {
					t.Errorf("a notice:\n%s", body)
				}
				return
			}
			for _, want := range []string{
				`<div class="notice warning">` + "\n<h2>" + tt.heading + "</h2>",
				"<p>Delete it first, or you will have two.</p>",
				"<li>Come back and create a new one here.</li>",
				"<li>If you had added the old secrets to PullCue, replace them with the new ones, then restart PullCue.</li>",
				", choose <strong>Advanced</strong>, then <strong>Delete GitHub App</strong>.",
			} {
				if !strings.Contains(body, want) {
					t.Errorf("the notice lacks %q:\n%s", want, body)
				}
			}
			if strings.Index(body, "already exists") > strings.Index(body, "Create the GitHub App</button>") {
				t.Errorf("the notice is not above the button:\n%s", body)
			}
			link := `<a href="` + testWeb + tt.settings + `" target="_blank" rel="noopener">Open the GitHub App's settings</a>`
			if tt.settings != "" && (!strings.Contains(body, link) || strings.Contains(body, byHand)) {
				t.Errorf("no link to %s:\n%s", tt.settings, body)
			}
			if tt.settings == "" && (strings.Contains(body, "Open the GitHub App's settings</a>") || !strings.Contains(body, byHand)) {
				t.Errorf("not the way by hand:\n%s", body)
			}
		})
	}
}

// manualGet draws the screen that registers the app by hand, with the
// query q.
func manualGet(w *Wizard, q string, c *http.Cookie) *httptest.ResponseRecorder {
	return getPage(w.Manual, ManualPath+"?"+q, c)
}

// onlyThisAccount is what the screen says of the form's last question, for
// an organisation's app.
const onlyThisAccount = "<p>The answer to <strong>Where can this GitHub App be installed?</strong> should be <strong>Only on this account</strong>.</p>\n"

// Register by hand: one screen, with the owner's box, the five steps, and
// the link to GitHub's form filled in for the owner in the box, which is
// the organisation named by PULLCUE_GITHUB_OWNER until another is chosen.
func TestManual(t *testing.T) {
	f := newFakeGitHub(t)
	w, _, _ := flowWizard(t, f)
	c := signIn(t, w)
	spec := githubapp.CurrentSpec()
	checked := map[bool]string{true: " checked", false: ""}
	for _, tt := range []struct {
		query, name, path string
		enterprise        bool
	}{
		{"", "acme", "/organizations/acme/settings/apps/new", false},
		{"kind=organization&name=+other+", "other", "/organizations/other/settings/apps/new", false},
		{"name=other", "other", "/organizations/other/settings/apps/new", false},
		{"kind=enterprise&name=acme-ent", "acme-ent", "/enterprises/acme-ent/settings/apps/new", true},
	} {
		rec := manualGet(w, tt.query, c)
		checkHeaders(t, rec)
		body := rec.Body.String()
		m := linkRE.FindStringSubmatch(body)
		if rec.Code != http.StatusOK || m == nil {
			t.Fatalf("%q: %d\n%s", tt.query, rec.Code, body)
		}
		u, err := url.Parse(html.UnescapeString(m[1]))
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if u.Scheme+"://"+u.Host+u.Path != testWeb+tt.path || q.Get("name") != "PullCue "+tt.name ||
			q.Get("url") != "https://pullcue.dev/" || q.Get("description") != githubapp.Description ||
			q.Get("setup_url") != testBase+"/github/installed" || q.Get("webhook_url") != testBase+"/github/webhook" ||
			q.Get("callback_urls[]") != testBase+"/github/connect" || q.Get("webhook_active") != "true" ||
			!slices.Equal(q["events[]"], spec.Events) || q.Has("public") == tt.enterprise || q.Has("webhook_secret") {
			t.Errorf("%q: link %s", tt.query, u)
		}
		for perm, level := range spec.Permissions {
			if q.Get(perm) != level {
				t.Errorf("%q: %s = %q", tt.query, perm, q.Get(perm))
			}
		}
		title, trail, intro := "Register the GitHub App by hand", "Register by hand", "For when the private key must never pass through a service."
		if tt.enterprise {
			title, trail, intro = "Create the GitHub App for an enterprise", "For an enterprise", "An enterprise's GitHub App can be installed on several of its organisations, and PullCue then watches them all."
		}
		if note := "after " + testWeb + "/enterprises/</p>"; strings.Contains(body, note) != tt.enterprise {
			t.Errorf("%q: the note on an enterprise's name is there: %v", tt.query, !tt.enterprise)
		}
		for _, want := range []string{
			"<title>" + title + " - PullCue</title>",
			`<p class="trail"><a href="/setup">Setup home</a> / <a href="/setup/github">GitHub App</a> / ` + trail + `</p>`,
			"<p>" + intro + " <strong>No secret you type on this page is sent to PullCue.</strong></p>",
			"<h2>Who will own the GitHub App?</h2>",
			`<input type="radio" name="kind" value="organization"` + checked[!tt.enterprise] + `> Organisation</label>`,
			`<input type="radio" name="kind" value="enterprise"` + checked[tt.enterprise] + `> Enterprise</label>`,
			`<input id="name" name="name" value="` + tt.name + `" aria-label="Its name on GitHub" required>`,
			`<button type="submit" class="secondary">Update</button>`,
			`<button type="button" class="secondary" data-make-secret="webhook-secret" data-fill="PULLCUE_GITHUB_WEBHOOK_SECRET">Generate a webhook secret</button>`,
			`<div id="secret-here" data-needs-script hidden>`,
			`<pre id="webhook-secret"></pre>`,
			`<pre id="webhook-secret-command">openssl rand -hex 32</pre>`,
			"<p>Keep the output. You need it in steps 2 and 5.</p>",
			// What is easy to miss comes before the button that leads away.
			`<div class="notice warning">` + "\n<h2>Important: You must set a webhook secret!</h2>\n" +
				"<p>It is the one field of GitHub's form that is not filled in, because GitHub does not allow it. Scroll to <strong>Webhook</strong> and paste the secret from step 1 into the <strong>Secret</strong> box. Without it, PullCue refuses everything GitHub sends, and sends no notifications.</p>\n</div>\n" +
				`<p><a class="button" href="` + m[1] + `"`,
			"<p>Every other field is filled in for <strong>PullCue " + tt.name + "</strong>. Once you have pasted the secret, click <strong>Create GitHub App</strong> at the bottom.</p>",
			"<p>GitHub now shows the new GitHub App's settings page. On it:</p>",
			// In the order GitHub's pages are gone through: the first settings
			// page, then Credentials.
			"<li>Note the <strong>App ID</strong> and the <strong>Client ID</strong>, near the top.</li>\n" +
				`<li>Optional: under "Display information", upload its icon, then set <strong>Badge background color</strong> to <code>#1F1B2D</code>. <a href="/setup/assets/github-icon.png" download="github-icon.png">Download github-icon.png</a></li>` + "\n" +
				"<li>In the left sidebar click <strong>Credentials</strong>. Under <strong>Client secrets</strong>, generate a new client secret and copy it. GitHub shows it once.</li>\n" +
				"<li>Under <strong>Key pairs</strong>, click <strong>New key</strong>. GitHub downloads a <code>.pem</code> file.</li>\n",
			"<p>In the left sidebar click <strong>Install App</strong>, and install it on each organisation that will use PullCue. An owner of each organisation has to do this. GitHub sends you to a PullCue page afterwards. Come back to this tab.</p>",
			`<label for="tab-generate" data-needs-script hidden>Generate env file</label>`,
			`<label for="tab-write" data-needs-script hidden>I'll write it myself</label>`,
			`<a class="button secondary" data-generate download="pullcue-github-secrets.env">Download</a> <span class="note">The file is made in your browser.</span>`,
			"PULLCUE_GITHUB_PRIVATE_KEY=&lt;the private key, base64-encoded on one line&gt;\n",
			`<pre id="encode-linux">base64 -w0 &lt; key.pem</pre>`,
			`<pre id="encode-macos">base64 -i key.pem</pre>`,
			`<p>Then add the secrets to PullCue and restart it. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to add them</a></p>`,
			`<form method="post" action="/setup/github/manual/saved">` + "\n" +
				"<p><label><input type=\"checkbox\" required> I have downloaded the file or saved the five lines somewhere safe.</label></p>\n" +
				`<p><button type="submit">I have saved it</button> <span class="note">Back to setup home</span></p>` + "\n</form>\n" +
				`<p><a href="/setup/github/help">Help, something went wrong</a></p>`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%q: the screen lacks %q:\n%s", tt.query, want, body)
			}
		}
		if later := "You can install it on more of the enterprise's organisations at any time."; strings.Contains(body, later) != tt.enterprise {
			t.Errorf("%q: that it can be installed on more organisations is said: %v", tt.query, !tt.enterprise)
		}
		// Where the app can be installed is said for an organisation's app,
		// straight after the form's other fields, and not for an
		// enterprise's.
		if said := strings.Contains(body, "</strong> at the bottom.</p>\n"+onlyThisAccount); said == tt.enterprise || strings.Contains(body, "Where can this") == tt.enterprise {
			t.Errorf("%q: where the app can be installed is said %v:\n%s", tt.query, said, body)
		}
		// The steps are in order, and the steps of the generator's boxes are
		// those of the block.
		last := 0
		for _, step := range []string{"1. Generate a webhook secret", "2. Register the GitHub App", "3. Collect the credentials", "4. Install the GitHub App", "5. Make the block of secrets"} {
			i := strings.Index(body, `<h2 class="step">`+step+"</h2>")
			if strings.HasPrefix(step, "5.") {
				// The step the help screen links to.
				i = strings.Index(body, `<h2 class="step" id="make-the-block">`+step+"</h2>")
			}
			if i < last {
				t.Errorf("%q: %s is missing or out of order", tt.query, step)
			}
			last = i
		}
	}

	// A name that cannot be used: a red line in place of the button, and
	// the rest of the screen as it is.
	noOwner, _, _ := newWizard(t, Deps{GitHubWeb: testWeb, GitHubSpec: spec})
	for _, tt := range []struct {
		w     *Wizard
		query string
		why   string
	}{
		{w, "kind=organization&name=+", "the owner&#39;s name is empty"},
		{w, "kind=user&name=acme", "a GitHub App is registered by hand for an organisation or an enterprise, not &#34;user&#34;"},
		{w, "kind=enterprise&name=", "the owner&#39;s name is empty"},
		{noOwner, "", "the owner&#39;s name is empty"},
	} {
		rec := manualGet(tt.w, tt.query, signIn(t, tt.w))
		body := rec.Body.String()
		if rec.Code != http.StatusOK || linkRE.MatchString(body) || strings.Contains(body, "Every other field is filled in") || strings.Contains(body, "Where can this") ||
			!strings.Contains(body, `<p class="wrong">There is no link to GitHub&#39;s form: `+tt.why+". Choose Organisation or Enterprise above, enter its name, and click Update. Steps 1 and 2 are then here.</p>") ||
			strings.Contains(body, "data-make-secret") ||
			!strings.Contains(body, "3. Collect the credentials") || !strings.Contains(body, "Generate env file") {
			t.Errorf("%q: %d\n%s", tt.query, rec.Code, body)
		}
	}

	// An enterprise whose name nobody has given yet, as the first screen's
	// button leads to: the box is empty, not filled in with the organisation,
	// and the screen asks for the name with no error.
	body := manualGet(w, "kind=enterprise", c).Body.String()
	if linkRE.MatchString(body) || strings.Contains(body, `class="wrong"`) || strings.Contains(body, "acme") ||
		!strings.Contains(body, `value="enterprise" checked>`) || !strings.Contains(body, `<input id="name" name="name" value="" `) ||
		!strings.Contains(body, "<p>Enter the enterprise's name and click <strong>Update</strong>. The steps then appear here.</p>") ||
		strings.Contains(body, `class="step"`) || strings.Contains(body, "data-make-secret") {
		t.Errorf("an enterprise with no name yet:\n%s", body)
	}
	if rec := manualGet(w, "kind=organization&name=acme", nil); !isSignInForm(rec) {
		t.Errorf("not signed in:\n%s", rec.Body)
	}
}

// PullCue asks GitHub about an enterprise's name once there is one, and warns if
// GitHub has none. The steps are there all the same, and a failure to ask says
// nothing.
func TestManualUnknownEnterprise(t *testing.T) {
	d := flowDeps(newFakeGitHub(t))
	d.GitHubWeb = "https://github.com"
	w, _, logs := newWizard(t, d)
	c := signIn(t, w)
	var asked []string
	var missing bool
	var failed error
	w.noSuchForm = func(_ context.Context, form string) (bool, error) {
		asked = append(asked, form)
		return missing, failed
	}
	const warning = "GitHub seems to have no enterprise at"

	for _, q := range []string{"", "kind=organization&name=acme", "kind=enterprise", "kind=enterprise&name="} {
		manualGet(w, q, c)
	}
	manualGet(w, "kind=enterprise&name=acme", nil)
	if len(asked) != 0 {
		t.Errorf("GitHub was asked about %q", asked)
	}
	body := manualGet(w, "kind=enterprise&name=acme", c).Body.String()
	if len(asked) != 1 || !strings.HasPrefix(asked[0], "https://github.com/enterprises/acme/settings/apps/new?") || strings.Contains(body, warning) {
		t.Errorf("a name GitHub knows: asked %q\n%s", asked, body)
	}

	missing = true
	body = manualGet(w, "kind=enterprise&name=ac+me", c).Body.String()
	if !strings.Contains(body, `<p class="wrong">`+warning+` https://github.com/enterprises/ac%20me. Check the name. If it is wrong, GitHub's form in step 2 shows "404".</p>`) ||
		!linkRE.MatchString(body) || !strings.Contains(body, "data-make-secret") {
		t.Errorf("a name GitHub does not know:\n%s", body)
	}

	missing, failed = false, errors.New("connection refused")
	body = manualGet(w, "kind=enterprise&name=acme", c).Body.String()
	if strings.Contains(body, warning) || !linkRE.MatchString(body) || !strings.Contains(logs.String(), "GitHub could not be asked whether the enterprise exists") {
		t.Errorf("GitHub not reached:\n%s\n%s", body, logs)
	}

	// How another host answers is not known, so it is not asked.
	w, _, _ = flowWizard(t, newFakeGitHub(t))
	w.noSuchForm = func(context.Context, string) (bool, error) {
		t.Error("GitHub Enterprise Server was asked")
		return true, nil
	}
	if body := manualGet(w, "kind=enterprise&name=acme", signIn(t, w)).Body.String(); strings.Contains(body, warning) || !linkRE.MatchString(body) {
		t.Errorf("GitHub Enterprise Server:\n%s", body)
	}
}

// New has the enterprise's name checked by asking GitHub, which newWizard
// replaces for the other tests.
func TestNewAsksAboutTheForm(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	d := flowDeps(newFakeGitHub(t))
	d.BaseURL, d.Token, d.GitHub, d.Slack, d.Now, d.Log = testBase, testToken, noGitHub, noSlack, time.Now, slog.New(slog.DiscardHandler)
	if missing, err := New(context.Background(), d).noSuchForm(context.Background(), srv.URL+"/enterprises/acme/settings/apps/new"); !missing || err != nil {
		t.Errorf("missing %v, %v", missing, err)
	}
}

// byHand posts "I have saved it" on the screen for registering by hand.
func byHand(w *Wizard, c *http.Cookie, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, ByHandPath, nil)
	r.Header.Set("Origin", origin)
	if c != nil {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	w.ByHand(rec, r)
	return rec
}

// "I have saved it" at the end of registering by hand gives the home's card a
// tick, though PullCue has seen nothing of the app, and it is kept over a
// restart.
func TestByHand(t *testing.T) {
	st := holding(t, records.SetupProgress{})
	w, _, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), st.store())
	if rec := byHand(w, c, "https://elsewhere.example"); rec.Code != http.StatusForbidden {
		t.Errorf("from another origin: %d", rec.Code)
	}
	if rec := byHand(w, nil, testOrigin); rec.Code != http.StatusUnauthorized || !isSignInForm(rec) {
		t.Errorf("not signed in: %d\n%s", rec.Code, rec.Body)
	}
	if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, "Not set up") {
		t.Errorf("before it, the card:\n%s", body)
	}
	if rec := byHand(w, c, testOrigin); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != Path {
		t.Errorf("%d to %q", rec.Code, rec.Header().Get("Location"))
	}
	if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, uncheckedCard) {
		t.Errorf("after it, the card is not\n%s\n%s", uncheckedCard, body)
	}
	if gh, _ := w.States(); gh.State != NotSetUp {
		t.Errorf("the half's state is %q", gh.State)
	}

	// PullCue restarts.
	w, _, _, c = keptWizard(t, newFakeGitHub(t), newFakeSlack(t), st.store())
	if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, uncheckedCard) {
		t.Errorf("after a restart, the card is not\n%s\n%s", uncheckedCard, body)
	}
}

// An app created here before the one registered by hand does not hide it. One
// that was deleted gives its card up, and one that still exists has a line
// about the other, whatever its own state.
func TestByHandAfterAnAppCreatedHere(t *testing.T) {
	const line = "A GitHub App was registered by hand after this one was created. PullCue cannot check that one until it has its secrets."
	for _, finished := range []bool{false, true} {
		f, w, clk, c, _ := madeHere(t)
		label := "In progress"
		if finished {
			saved(w, c, testOrigin)
			clk.t = clk.t.Add(heldFor)
			label = "Created</p>"
		}
		if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, label) || strings.Contains(body, line) {
			t.Errorf("before it, the card:\n%s", body)
		}
		byHand(w, c, testOrigin)
		if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, label) || !strings.Contains(body, line) {
			t.Errorf("after it, the card lacks %q or %q:\n%s", label, line, body)
		}
		if finished {
			continue
		}
		f.set(func() { f.appStatus = http.StatusNotFound })
		if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, uncheckedCard) {
			t.Errorf("the first one deleted, the card is not\n%s\n%s", uncheckedCard, body)
		}
		if body := githubGet(w, c).Body.String(); !strings.Contains(body, unnamedNotice) {
			t.Errorf("the first one deleted, the first screen lacks\n%s\n%s", unnamedNotice, body)
		}
	}
}

var (
	elementNameRE = regexp.MustCompile(`<(?:input|select|textarea|button)\b[^>]*\sname="([^"]*)"`)
	ownAddressRE  = regexp.MustCompile(`\s(?:href|src|action)="(/[^"]*)"`)
)

// Nothing the screen that registers the app by hand sends to PullCue carries
// more than the owner's kind and name. One form asks PullCue for the screen
// again with those two, and the other, "I have saved it", has nothing in it to
// send. The generator's boxes are in no form and have
// no name, so a browser sends none of them, and the screen's addresses on
// PullCue carry no query.
func TestManualSendsOnlyTheOwner(t *testing.T) {
	f := newFakeGitHub(t)
	w, _, _ := flowWizard(t, f)
	body := manualGet(w, "kind=enterprise&name=acme-ent", signIn(t, w)).Body.String()
	forms := formBlockRE.FindAllString(body, -1)
	if len(forms) != 2 || !strings.HasPrefix(forms[0], `<form method="get" action="/setup/github/manual">`) ||
		!strings.HasPrefix(forms[1], `<form method="post" action="/setup/github/manual/saved">`) {
		t.Fatalf("forms %q", forms)
	}
	var sent []string
	for _, m := range elementNameRE.FindAllStringSubmatch(forms[0], -1) {
		sent = append(sent, m[1])
	}
	if !slices.Equal(slices.Compact(sent), []string{"kind", "name"}) {
		t.Errorf("the form sends %q", sent)
	}
	outside := strings.Replace(body, forms[0], "", 1)
	for _, m := range elementNameRE.FindAllStringSubmatch(outside, -1) {
		if m[1] != "block-tab" {
			t.Errorf("a box outside the owner's form is named %q", m[1])
		}
	}
	for _, name := range githubNames {
		box := regexp.MustCompile(`<input id="` + name + `"[^>]*>`).FindString(outside)
		if box == "" || strings.Contains(box, "name=") || strings.Contains(forms[0]+forms[1], name) {
			t.Errorf("the box for %s is %q", name, box)
		}
		if !strings.Contains(body, `<label for="`+name+`">`) || !strings.Contains(body, `id="`+name+`-ok"`) {
			t.Errorf("the box for %s has no label or no tick", name)
		}
	}
	for _, m := range ownAddressRE.FindAllStringSubmatch(body, -1) {
		if strings.Contains(m[1], "?") {
			t.Errorf("the screen links to %s", m[1])
		}
	}
}

// In normal mode, the address GitHub sends the owner to after installing
// says so, and reads no parameter. Normal mode serves no path under /setup,
// so the page needs none.
func TestInstalledPage(t *testing.T) {
	for _, target := range []string{"/github/installed", "/github/installed?installation_id=forged-id&setup_action=install"} {
		rec := httptest.NewRecorder()
		InstalledPage(rec, httptest.NewRequest(http.MethodGet, target, nil))
		checkHeaders(t, rec)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "PullCue is installed") ||
			!strings.Contains(rec.Body.String(), "close this tab") || strings.Contains(rec.Body.String(), "forged") {
			t.Errorf("%s: %d\n%s", target, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "/setup") || strings.Contains(rec.Body.String(), "<script") ||
			strings.Contains(rec.Header().Get("Content-Security-Policy"), "img-src") || strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src") {
			t.Errorf("%s uses the setup pages' assets, which normal mode does not serve:\n%s", target, rec.Body)
		}
	}
}

// madeHere returns a signed-in wizard that holds an app created in this
// run, against the stand-in, and the sign-in cookie.
func madeHere(t *testing.T) (*fakeGitHub, *Wizard, *clock, *http.Cookie, *syncBuffer) {
	t.Helper()
	f := newFakeGitHub(t)
	w, clk, logs := flowWizard(t, f)
	c := signIn(t, w)
	if rec := created(w, "code-1", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	return f, w, clk, c, logs
}

// reposBox is the box of repositories the installed screen shows for an
// installation on login that covers total repositories, of which the
// stand-in gave read.
func reposBox(login string, total, read int) string {
	if total == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<div class="repos">` + "\n")
	for n := 1; n <= min(read, shownRepositories); n++ {
		b.WriteString("<div>" + repoName(login, n) + "</div>\n")
	}
	beyond := ""
	if total > read {
		beyond = `<div class="beyond">and ` + thousands(total-read) + " more</div>\n"
	}
	if read > shownRepositories {
		b.WriteString("<details>\n<summary>" + strconv.Itoa(read-shownRepositories) + " more...</summary>\n")
		for n := shownRepositories + 1; n <= read; n++ {
			b.WriteString("<div>" + repoName(login, n) + "</div>\n")
		}
		b.WriteString(beyond + "</details>\n")
	} else {
		b.WriteString(beyond)
	}
	b.WriteString("</div>\n")
	return b.String()
}

// The lines the installed screen ends with when the app is installed.
const (
	whatIsLeft = "<hr>\n<p><strong>What is left</strong></p>\n<ol>\n" +
		`<li>Add the secrets you saved to PullCue. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to add them</a></li>` +
		"\n<li>Restart PullCue.</li>\n</ol>\n"
	finishButton = `<p><a class="button" href="/setup">Finish</a> <span class="note">Back to setup home</span></p>`
	happyFace    = `<div class="mark done face" aria-hidden="true">&#9786;&#xFE0E;</div>`
	reloadLink   = `<p><a href="/setup/github/installed">Reload this page to ask again</a></p>`
	acmePill     = `<a class="pill" href="` + testWeb + `/apps/pullcue-acme" target="_blank" rel="noopener">PullCue acme</a>`
)

// selectionLine is the line under an installation's repositories.
func selectionLine(selection string, installation int, account string) string {
	chose := "You chose selected repositories."
	if selection == "all" {
		chose = "You chose all repositories, so ones created later are included."
	}
	page := testWeb + "/organizations/" + account + "/settings/installations/" + strconv.Itoa(installation)
	if account == "" {
		page = testWeb + "/settings/installations/" + strconv.Itoa(installation)
	}
	return `<p class="note">` + chose + ` <a href="` + page + `" target="_blank" rel="noopener">Change the selection on GitHub</a> at any time, and PullCue follows it without a restart.</p>`
}

// The installed screen lists, for each installation, the first ten
// repositories, the rest of the first hundred behind "more...", and how
// many there are beyond those, for an installation of all repositories and
// of selected ones.
func TestInstalledScreenRepositories(t *testing.T) {
	for _, total := range []int{0, 1, 10, 11, 100, 1240} {
		for _, selection := range []string{"all", "selected"} {
			t.Run(fmt.Sprintf("%d %s", total, selection), func(t *testing.T) {
				f, w, _, c, _ := madeHere(t)
				f.set(func() { f.installations["acme"], f.selections["acme"] = total, selection })
				rec := installedGet(w, c)
				checkHeaders(t, rec)
				body := rec.Body.String()
				count := " with " + thousands(total) + " repositories available."
				if total == 1 {
					count = " with 1 repository available."
				}
				want := "<p>" + acmePill + "</p>\n<p>" + installedOn("acme", count) + "</p>\n" + reposBox("acme", total, min(total, 100)) +
					selectionLine(selection, 1, "acme") + "\n" + whatIsLeft + finishButton
				for _, s := range []string{"<title>The GitHub App is installed - PullCue</title>", "<h1>The GitHub App is installed</h1>", happyFace,
					`<p class="trail"><a href="/setup">Setup home</a> / GitHub App · Step 4 of 4</p>`, want} {
					if !strings.Contains(body, s) {
						t.Errorf("the screen lacks %q:\n%s", s, body)
					}
				}
				if strings.Contains(body, `<img src="/setup/assets/icon.svg"`) || strings.Contains(body, "Reload") || strings.Contains(body, `class="wrong"`) {
					t.Errorf("the screen:\n%s", body)
				}
				if total == 1240 && (!strings.Contains(body, `<div class="beyond">and 1,140 more</div>`) || !strings.Contains(body, "<summary>90 more...</summary>") ||
					!strings.Contains(body, " with 1,240 repositories available.") || strings.Contains(body, repoName("acme", 101))) {
					t.Errorf("past 100:\n%s", body)
				}
			})
		}
	}
}

// Each installation is listed, in turn: two of them, a suspended one, and
// one whose repositories GitHub did not give.
func TestInstalledScreenInstallations(t *testing.T) {
	t.Run("two", func(t *testing.T) {
		f, w, _, c, _ := madeHere(t)
		f.set(func() {
			f.installations["acme"], f.selections["acme"] = 3, "selected"
			f.installations["octo"], f.types["octo"] = 12, "User"
		})
		body := installedGet(w, c).Body.String()
		want := "<p>" + installedOn("acme", " with 3 repositories available.") + "</p>\n" + reposBox("acme", 3, 3) + selectionLine("selected", 1, "acme") + "\n" +
			"<p>" + installedOn("octo", " with 12 repositories available.") + "</p>\n" + reposBox("octo", 12, 12) + selectionLine("all", 2, "") + "\n" + whatIsLeft
		if !strings.Contains(body, want) || !strings.Contains(body, happyFace) {
			t.Errorf("the screen lacks\n%s\n%s", want, body)
		}
	})
	t.Run("suspended", func(t *testing.T) {
		f, w, _, c, _ := madeHere(t)
		f.set(func() {
			f.installations["acme"] = 2
			f.installations["globex"], f.suspended["globex"] = 5, true
		})
		body := installedGet(w, c).Body.String()
		want := "<p>" + installedOn("acme", " with 2 repositories available.") + "</p>\n" + reposBox("acme", 2, 2) + selectionLine("all", 1, "acme") + "\n" +
			"<p>" + installedOn("globex", ", suspended. Unsuspend it in GitHub, in the organisation&#39;s settings under GitHub Apps.") + "</p>\n" + whatIsLeft
		if !strings.Contains(body, want) {
			t.Errorf("the screen lacks\n%s\n%s", want, body)
		}
		if strings.Contains(body, "globex/repo") || strings.Count(body, "You chose") != 1 {
			t.Errorf("a suspended installation's repositories:\n%s", body)
		}
	})
	t.Run("one not read", func(t *testing.T) {
		f, w, _, c, _ := madeHere(t)
		f.set(func() {
			f.installations["acme"], f.reposStatus["acme"] = 4, http.StatusInternalServerError
			f.installations["octo"] = 2
		})
		body := installedGet(w, c).Body.String()
		want := "<p>" + installedOn("acme", ". Its repositories could not be counted: GitHub GET /installation/repositories: 500 Internal Server Error: Server Error.") + "</p>\n" +
			"<p>" + installedOn("octo", " with 2 repositories available.") + "</p>\n" + reposBox("octo", 2, 2) + selectionLine("all", 2, "octo") + "\n" +
			reloadLink + "\n" + whatIsLeft + finishButton
		if !strings.Contains(body, want) || !strings.Contains(body, happyFace) || strings.Contains(body, "acme/repo") {
			t.Errorf("the screen lacks\n%s\n%s", want, body)
		}
	})
}

// The installed screen's other cases: not installed yet, GitHub not
// reached, PullCue unable to ask, and no app held.
func TestInstalledScreenOtherCases(t *testing.T) {
	t.Run("not installed yet", func(t *testing.T) {
		_, w, _, c, _ := madeHere(t)
		rec := installedGet(w, c)
		checkHeaders(t, rec)
		body := rec.Body.String()
		for _, want := range []string{"<h1>The GitHub App is not installed yet</h1>", `<p class="trail"><a href="/setup">Setup home</a> / GitHub App · Step 4 of 4</p>`,
			"<main>\n" + `<p><a class="button" href="/setup/github/install">Back to Install the GitHub App</a></p>` + "\n</main>", `<img src="/setup/assets/icon.svg"`} {
			if !strings.Contains(body, want) {
				t.Errorf("the screen lacks %q:\n%s", want, body)
			}
		}
		if strings.Contains(body, happyFace) || strings.Contains(body, "Finish") {
			t.Errorf("the screen:\n%s", body)
		}
	})
	t.Run("GitHub not reached", func(t *testing.T) {
		f, w, _, c, logs := madeHere(t)
		f.set(func() { f.installations["acme"], f.installationsStatus = 3, http.StatusBadGateway })
		rec := installedGet(w, c)
		checkHeaders(t, rec)
		body := rec.Body.String()
		want := "<main>\n" + `<p class="wrong">GitHub could not list the new GitHub App&#39;s installations: GitHub GET /app/installations: 502 Bad Gateway: Server Error.</p>` + "\n" + reloadLink + "\n</main>"
		if !strings.Contains(body, want) || !strings.Contains(body, "<h1>Check the installation</h1>") || strings.Contains(body, happyFace) {
			t.Errorf("the screen lacks %q:\n%s", want, body)
		}
		if !strings.Contains(logs.String(), "the new GitHub App's installations could not be listed") || !strings.Contains(logs.String(), "github_app=pullcue-acme") {
			t.Errorf("not logged:\n%s", logs)
		}
		// Reloading asks again.
		f.set(func() { f.installationsStatus = 0 })
		if body := installedGet(w, c).Body.String(); !strings.Contains(body, "<h1>The GitHub App is installed</h1>") {
			t.Errorf("reloaded:\n%s", body)
		}
	})
	t.Run("the key cannot be used", func(t *testing.T) {
		f := newFakeGitHub(t)
		w, _, _ := newWizard(t, Deps{Owner: "acme", GitHubWeb: testWeb, GitHubAPI: f.srv.URL, GitHubSpec: githubapp.CurrentSpec(),
			NewApp: func(int64, string) (*githubapp.App, error) { return nil, errors.New("the key is not RSA") }})
		c := signIn(t, w)
		if rec := created(w, "code-1", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
			t.Fatalf("created: %d", rec.Code)
		}
		body := installedGet(w, c).Body.String()
		want := "<main>\n" + `<p class="wrong">PullCue cannot check where the GitHub App is installed: the key is not RSA. Check it in GitHub.</p>` + "\n</main>"
		if !strings.Contains(body, want) || strings.Contains(body, "Reload") || f.count(&f.installationsCalls) != 0 {
			t.Errorf("the screen lacks %q:\n%s", want, body)
		}
	})
	unchecked := "<p>GitHub has saved the installation. The setup home will show what the GitHub App sees once PullCue has its secrets and has restarted.</p>\n"
	byHandLine := "<p>If you are registering the GitHub App by hand and have not saved its secrets yet, go back to the tab with the steps.</p>\n"
	t.Run("no app held", func(t *testing.T) {
		for _, d := range []Deps{{}, {GitHub: allGitHub, GitHubCheck: accepted(inst("acme", 2))}} {
			d.GitHubWeb = testWeb
			w, _, _ := newWizard(t, d)
			rec := installedGet(w, signIn(t, w))
			checkHeaders(t, rec)
			body := rec.Body.String()
			if !strings.Contains(body, "<main>\n"+unchecked+byHandLine+finishButton+"\n</main>") || !strings.Contains(body, "<h1>Check the installation</h1>") ||
				strings.Contains(body, happyFace) || !strings.Contains(body, `<img src="/setup/assets/icon.svg"`) {
				t.Errorf("the screen:\n%s", body)
			}
		}
	})
	t.Run("an hour on", func(t *testing.T) {
		f, w, clk, c, _ := madeHere(t)
		f.set(func() { f.installations["acme"] = 3 })
		clk.t = clk.t.Add(heldFor)
		body := installedGet(w, c).Body.String()
		if !strings.Contains(body, "<main>\n<p>"+acmePill+"</p>\n"+unchecked+finishButton+"\n</main>") || !strings.Contains(body, "<h1>Check the installation</h1>") ||
			strings.Contains(body, happyFace) || f.count(&f.installationsCalls) != 0 {
			t.Errorf("the screen:\n%s", body)
		}
	})
	t.Run("not signed in", func(t *testing.T) {
		f, w, _, _, _ := madeHere(t)
		f.set(func() { f.installations["acme"] = 3 })
		if rec := installedGet(w, nil); !isSignInForm(rec) || strings.Contains(rec.Body.String(), "acme/repo") || f.count(&f.installationsCalls) != 0 {
			t.Errorf("not signed in:\n%s", rec.Body)
		}
	})
}

// The installed screen reads no parameter: whatever GitHub, or anyone,
// adds to the address, the answer is the same, and a forged installation
// ID appears nowhere in it.
func TestInstalledScreenIgnoresParameters(t *testing.T) {
	f, w, _, c, _ := madeHere(t)
	f.set(func() { f.installations["acme"] = 2 })
	plain := installedGet(w, c).Body.String()
	for _, q := range []string{"installation_id=forged-777&setup_action=install", "installation_id=2&setup_action=update&state=forged-777", "code=forged-777"} {
		rec := getPage(w.InstallationsPage, InstallationsPath+"?"+q, c)
		if body := rec.Body.String(); body != plain || strings.Contains(allOf(rec), "forged") {
			t.Errorf("%s:\n%s", q, body)
		}
		rec = httptest.NewRecorder()
		w.Installed(rec, httptest.NewRequest(http.MethodGet, "/github/installed?"+q, nil))
		if rec.Header().Get("Location") != "/setup/github/installed" || strings.Contains(allOf(rec), "forged") {
			t.Errorf("redirect for %s: %q\n%s", q, rec.Header().Get("Location"), rec.Body)
		}
	}
}

// What the installed screen finds is kept for the setup home's card, as is
// what the home's own check finds, and an installation seen once leaves
// the half finished.
func TestInstalledScreenKeepsWhatItFound(t *testing.T) {
	f, w, _, c, _ := madeHere(t)
	if rec := saved(w, c, testOrigin); rec.Code != http.StatusSeeOther {
		t.Fatalf("saved: %d", rec.Code)
	}
	card := func() string { t.Helper(); return gitHubSection(t, get(w, c).Body.String()) }
	if body := card(); !strings.Contains(body, "<p><strong>What is left:</strong> install it.</p>") {
		t.Fatalf("saved, not installed:\n%s", body)
	}
	// The home's own check stops at the registration, so only the screen
	// sees the installation.
	f.set(func() { f.installations["acme"], f.appStatus = 12, http.StatusBadGateway })
	if body := card(); !strings.Contains(body, "<p><strong>What is left:</strong> install it.</p>") {
		t.Errorf("the home's check failed, and the card:\n%s", body)
	}
	installedGet(w, c)
	body := card()
	for _, want := range []string{`<p class="state done">Created and installed</p>`, installedOn("acme", " with 12 repositories available.")} {
		if !strings.Contains(body, want) {
			t.Errorf("after the screen, the card lacks %q:\n%s", want, body)
		}
	}
	// Uninstalled since: the screen says so, and the half stays finished.
	f.set(func() { delete(f.installations, "acme") })
	if body := installedGet(w, c).Body.String(); !strings.Contains(body, "<h1>The GitHub App is not installed yet</h1>") {
		t.Errorf("uninstalled:\n%s", body)
	}
	body = card()
	if !strings.Contains(body, `<p class="state done">Created and installed</p>`) || strings.Contains(body, "Installed on") {
		t.Errorf("uninstalled, the card:\n%s", body)
	}
}

// wasDeleted is what the home's card and the installed screen say of an app
// made here and deleted on GitHub since.
const wasDeleted = "<p><strong>PullCue acme</strong> was deleted on GitHub. Create a new GitHub App here.</p>\n" +
	"<p>If you have since registered another GitHub App by hand, add its secrets to PullCue, then restart it.</p>\n"

// An app made here and deleted on GitHub since: the home's card is as if
// none had been made, the first screen has no notice to delete it, the
// installed screen says so in place of GitHub's error, and the help screen
// does not link to its settings. Each screen finds it out by itself,
// whichever of the two calls GitHub answers 404.
func TestAppDeletedOnGitHub(t *testing.T) {
	const settingsLink = "/organizations/acme/settings/apps/pullcue-acme"
	for name, gone := range map[string]func(*fakeGitHub){
		"the registration":  func(f *fakeGitHub) { f.appStatus, f.installationsStatus = http.StatusNotFound, http.StatusNotFound },
		"the installations": func(f *fakeGitHub) { f.installationsStatus = http.StatusNotFound },
	} {
		start := func(t *testing.T) (*Wizard, *http.Cookie) {
			t.Helper()
			f, w, _, c, _ := madeHere(t)
			f.set(func() { f.installations["acme"] = 2 })
			saved(w, c, testOrigin)
			if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, "Created and installed") {
				t.Fatalf("before it is deleted:\n%s", body)
			}
			f.set(func() { gone(f) })
			return w, c
		}
		t.Run(name+", the home", func(t *testing.T) {
			w, c := start(t)
			body := gitHubSection(t, get(w, c).Body.String())
			for _, want := range []string{`<div class="mark empty" aria-hidden="true"></div>`, `<p class="state empty">Not set up</p>` + "\n" + wasDeleted + "<p>" + cardButton("/setup/github", "Set up the GitHub App") + "</p>"} {
				if !strings.Contains(body, want) {
					t.Errorf("the card lacks %q:\n%s", want, body)
				}
			}
			for _, notWant := range []string{"then install it", "Installed on", "What is left", "Start again", `class="pill"`} {
				if strings.Contains(body, notWant) {
					t.Errorf("the card has %q:\n%s", notWant, body)
				}
			}
		})
		t.Run(name+", the first screen", func(t *testing.T) {
			w, c := start(t)
			body := githubGet(w, c).Body.String()
			createForm(t, body)
			if strings.Contains(body, "already exists") {
				t.Errorf("a notice:\n%s", body)
			}
		})
		t.Run(name+", the help screen", func(t *testing.T) {
			w, c := start(t)
			if body := helpGet(w, c).Body.String(); strings.Contains(body, settingsLink) {
				t.Errorf("a link to the settings:\n%s", body)
			}
		})
		t.Run(name+", the installed screen", func(t *testing.T) {
			w, c := start(t)
			rec := installedGet(w, c)
			checkHeaders(t, rec)
			body := rec.Body.String()
			want := "<main>\n" + wasDeleted + `<p><a href="/setup/github">Create the GitHub App</a></p>` + "\n</main>"
			if !strings.Contains(body, want) || !strings.Contains(body, "<h1>Check the installation</h1>") || strings.Contains(body, happyFace) {
				t.Errorf("the screen lacks %q:\n%s", want, body)
			}
			// What it found is kept for the home.
			if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, wasDeleted) {
				t.Errorf("the card after the installed screen:\n%s", body)
			}
		})
	}
}

// With variables stored, they decide what is shown once the app made here
// is deleted: the card their state gives, and the notice for the app they
// name.
func TestAppDeletedWithStoredVariables(t *testing.T) {
	for _, tt := range []struct {
		name   string
		check  *githubapp.AppCheck
		label  string
		exists bool
	}{
		{"working", accepted(inst("stored", 4)), "Working", true},
		{"refused", &githubapp.AppCheck{Err: githubError(401)}, "Wrong", true},
		{"deleted too", &githubapp.AppCheck{Err: githubError(404)}, "Wrong", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, w, _, c, _ := madeHere(t)
			w.d.GitHub, w.github = allGitHub, tt.check
			f.set(func() { f.appStatus = http.StatusNotFound })
			body := gitHubSection(t, get(w, c).Body.String())
			if !strings.Contains(body, ">"+tt.label+"</p>") || strings.Contains(body, "was deleted on GitHub") || strings.Contains(body, "What PullCue has now is wrong") {
				t.Errorf("the card:\n%s", body)
			}
			if body := githubGet(w, c).Body.String(); strings.Contains(body, "already exists") != tt.exists {
				t.Errorf("a notice, want %v:\n%s", tt.exists, body)
			}
		})
	}
}

// GitHub may not know an app it has only just created. A 404 costs nothing:
// the block is still shown, and can be saved, and the next check that
// succeeds puts everything back.
func TestAppNotFoundThenFound(t *testing.T) {
	f, w, _, c, _ := madeHere(t)
	f.set(func() { f.appStatus, f.installationsStatus = http.StatusNotFound, http.StatusNotFound })
	for _, draw := range []func(*Wizard, *http.Cookie) *httptest.ResponseRecorder{get, githubGet, installedGet, helpGet} {
		draw(w, c)
	}
	if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, wasDeleted) {
		t.Fatalf("after a 404, the card:\n%s", body)
	}
	body := secretsGet(w, c).Body.String()
	for _, want := range []string{firstApp.clientID, firstApp.clientSecret, firstApp.webhookSecret, base64.StdEncoding.EncodeToString([]byte(f.pem)), "I have saved it</button>"} {
		if !strings.Contains(html.UnescapeString(body), want) {
			t.Errorf("after a 404, the block's screen lacks part of the block")
		}
	}

	f.set(func() { f.appStatus, f.installationsStatus, f.installations["acme"] = 0, 0, 2 })
	if body := gitHubSection(t, get(w, c).Body.String()); strings.Contains(body, "was deleted") ||
		!strings.Contains(body, "save its secrets.") || !strings.Contains(body, installedOn("acme", " with 2 repositories available.")) {
		t.Errorf("found again, the card:\n%s", body)
	}
	if body := githubGet(w, c).Body.String(); !strings.Contains(body, "A GitHub App already exists: PullCue acme") {
		t.Errorf("found again, no notice:\n%s", body)
	}

	// The installed screen's own answer clears the mark too.
	f.set(func() { f.installationsStatus = http.StatusNotFound })
	installedGet(w, c)
	if !w.created.deleted {
		t.Error("a 404 for the installed screen left no mark")
	}
	f.set(func() { f.installationsStatus = 0 })
	if body := installedGet(w, c).Body.String(); !strings.Contains(body, "<h1>The GitHub App is installed</h1>") || w.created.deleted {
		t.Errorf("found again, marked %v:\n%s", w.created.deleted, body)
	}
}

// A failure that says nothing of the app neither marks it deleted nor
// clears the mark, on any screen that checks it.
func TestAppDeletedMarkSurvivesFailures(t *testing.T) {
	for _, marked := range []bool{false, true} {
		f, w, _, c, _ := madeHere(t)
		if marked {
			f.set(func() { f.appStatus = http.StatusNotFound })
			get(w, c)
		}
		check := func(when string) {
			t.Helper()
			for name, draw := range map[string]func(*Wizard, *http.Cookie) *httptest.ResponseRecorder{
				"the home": get, "the first screen": githubGet, "the installed screen": installedGet, "the help screen": helpGet} {
				body := draw(w, c).Body.String()
				if w.created.deleted != marked {
					t.Fatalf("%s, %s: marked %v, want %v", when, name, w.created.deleted, marked)
				}
				if name == "the home" || name == "the installed screen" {
					if strings.Contains(body, wasDeleted) != marked {
						t.Errorf("%s, %s, marked %v:\n%s", when, name, marked, body)
					}
				}
			}
		}
		for _, status := range []int{http.StatusUnauthorized, http.StatusInternalServerError, http.StatusBadGateway} {
			f.set(func() { f.appStatus, f.installationsStatus = status, status })
			check(strconv.Itoa(status))
			f.set(func() { f.appStatus = 0 })
			check(strconv.Itoa(status) + " for the installations alone")
		}
		f.srv.Close()
		check("no connection")
	}
}

// After the hour there is no key to ask with, and the last mark stays.
func TestAppDeletedAfterTheHour(t *testing.T) {
	f, w, clk, c, _ := madeHere(t)
	saved(w, c, testOrigin)
	f.set(func() { f.appStatus = http.StatusNotFound })
	get(w, c)
	f.set(func() { f.appStatus = 0 })
	clk.t = clk.t.Add(heldFor)
	calls := f.count(&f.appCalls)
	if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, wasDeleted) {
		t.Errorf("an hour on, the card:\n%s", body)
	}
	if body := installedGet(w, c).Body.String(); !strings.Contains(body, wasDeleted) || strings.Contains(body, "GitHub has saved the installation") {
		t.Errorf("an hour on, the installed screen:\n%s", body)
	}
	if body := githubGet(w, c).Body.String(); strings.Contains(body, "already exists") {
		t.Errorf("an hour on, a notice:\n%s", body)
	}
	if f.count(&f.appCalls) != calls || f.count(&f.installationsCalls) != 0 {
		t.Error("GitHub was asked an hour after creation")
	}
}

// What a check of the first app finds is not put on a second that replaced
// it while the check ran, and a new app starts with no mark.
func TestAppDeletedThenReplaced(t *testing.T) {
	f, w, _, c, _ := madeHere(t)
	old := w.made(w.d.Now())
	f.set(func() { f.appStatus = http.StatusNotFound })
	if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, wasDeleted) {
		t.Fatalf("the card:\n%s", body)
	}
	if rec := created(w, "code-2", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("second: %d", rec.Code)
	}
	if w.created.deleted {
		t.Error("the new app starts marked")
	}
	w.keepDeleted(context.Background(), old)
	if !old.deleted || w.created.deleted {
		t.Errorf("the old app marked %v, the new one %v", old.deleted, w.created.deleted)
	}
	w.keepFound(context.Background(), old, []githubapp.InstallationCheck{{Repositories: 3}})
	if kept := w.progress.GitHubApp; kept.ID != 102 || kept.Deleted || kept.Installs != nil || w.created.found != nil {
		t.Errorf("the old app's checks are kept of the new one: %+v", kept)
	}
	f.set(func() { f.appStatus = 0 })
	if body := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(body, "In progress") || !strings.Contains(body, "/apps/pullcue-acme-2") {
		t.Errorf("the new app's card:\n%s", body)
	}
}

// Pages drawn at once, while GitHub's answer changes, do not race.
func TestAppDeletedConcurrently(t *testing.T) {
	f, w, _, c, _ := madeHere(t)
	var wg sync.WaitGroup
	for n := range 4 {
		for _, draw := range []func(*Wizard, *http.Cookie) *httptest.ResponseRecorder{get, githubGet, secretsGet, installGet, installedGet, helpGet} {
			wg.Go(func() {
				f.set(func() { f.appStatus = []int{0, http.StatusNotFound}[n%2] })
				draw(w, c)
			})
		}
	}
	wg.Wait()
}

// GitHub shows a private app to nobody without its credentials. Its 404 to
// that question, or any other failure there, does not mean that the app was
// deleted, and does not keep a check that finds the app from clearing the
// mark.
func TestPrivateAppNotDeleted(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		f, w, _, c, _ := madeHere(t)
		f.set(func() { f.publicStatus, f.installations = status, map[string]int{"acme": 2} })
		for name, body := range map[string]string{
			"the home": get(w, c).Body.String(), "the first screen": githubGet(w, c).Body.String(), "the installed screen": installedGet(w, c).Body.String(),
		} {
			if strings.Contains(body, wasDeleted) || w.created.deleted {
				t.Errorf("%d, %s: marked as deleted:\n%s", status, name, body)
			}
		}
		if f.count(&f.publicCalls) == 0 {
			t.Errorf("%d: GitHub was not asked whether the app is public", status)
		}
		f.set(func() { f.appStatus = http.StatusNotFound })
		if body := get(w, c).Body.String(); !strings.Contains(body, wasDeleted) {
			t.Fatalf("%d: a deleted app is not marked:\n%s", status, body)
		}
		f.set(func() { f.appStatus = 0 })
		if body := get(w, c).Body.String(); strings.Contains(body, wasDeleted) || !strings.Contains(body, installedOn("acme", " with 2 repositories available.")) {
			t.Errorf("%d: the mark was not cleared:\n%s", status, body)
		}
	}
}

// The question whether the app is public ends with the limit the page's
// other calls share, and does not outlast it.
func TestPublicCheckWithinTheLimit(t *testing.T) {
	const limit = 100 * time.Millisecond
	f, w, _, _, _ := madeHere(t)
	f.set(func() { f.publicDelay = time.Minute })
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	start := time.Now()
	w.installCheck(ctx)
	// Without the limit, the call would end at its own, 3 seconds.
	if took := time.Since(start); f.count(&f.publicCalls) != 1 || took > 2*time.Second {
		t.Errorf("%d calls, and the check took %v with a limit of %v", f.count(&f.publicCalls), took, limit)
	}
	if w.created.deleted {
		t.Error("the app is marked as deleted")
	}
}

// The calls made while a page is drawn share one limit: the time the check
// of the app made here takes, with its question whether the app is public,
// is gone from the stored variables' check.
func TestChecksShareOneLimit(t *testing.T) {
	const slow = 50 * time.Millisecond
	for name, draw := range map[string]func(*Wizard, *http.Cookie) *httptest.ResponseRecorder{"the home": get, "the first screen": githubGet, "the help screen": helpGet} {
		f, w, _, c, _ := madeHere(t)
		f.set(func() { f.appDelay, f.publicDelay = slow, slow })
		var left time.Duration
		w.d.GitHub, w.github = allGitHub, &githubapp.AppCheck{Err: githubError(502)}
		w.d.RecheckGitHub = func(ctx context.Context) githubapp.AppCheck {
			deadline, _ := ctx.Deadline()
			left = time.Until(deadline)
			return githubapp.AppCheck{Err: githubError(502)}
		}
		draw(w, c)
		if left <= 0 || left > recheckTimeout-2*slow {
			t.Errorf("%s: %v left after a check that took %v", name, left, 2*slow)
		}
	}
}

// uncheckedCard is what the home's GitHub card says once there is a sign of
// an app that PullCue cannot check.
const uncheckedCard = `<div class="mark unchecked" aria-hidden="true">&#10003;</div>
<div>
<h2>GitHub App</h2>
<p class="state unchecked">Created, not checked</p>
<p>PullCue cannot check the GitHub App until it has its secrets and has restarted.</p>
<p><strong>What is left:</strong> install the GitHub App on GitHub and save its secrets, if you have not. Then add the secrets to PullCue and restart it. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to add them</a></p>
<p class="small"><a href="/setup/github">Start again</a></p>
</div>`

// unnamedNotice is what the first screen says of an app that exists, when
// PullCue does not know its name or where its settings are.
const unnamedNotice = `<div class="notice warning">
<h2>A GitHub App already exists</h2>
<p>Delete it first, or you will have two.</p>
<ol>
<li>Open the GitHub App's settings, choose <strong>Advanced</strong>, then <strong>Delete GitHub App</strong>.<br><span class="note">By hand: the organisation's Settings, Developer settings, GitHub Apps, then its name. For an enterprise: the enterprise's Settings, GitHub Apps, then its name.</span></li>
<li>Come back and create a new one here.</li>
<li>If you had added the old secrets to PullCue, replace them with the new ones, then restart PullCue.</li>
</ol>
</div>`

// With no app made here, as for one registered by hand, a signed-in browser
// that reaches the installed screen leaves a mark for the home. One that is
// not signed in leaves none, and nor does GitHub's redirect by itself.
func TestInstalledUnchecked(t *testing.T) {
	w, _, _ := flowWizard(t, newFakeGitHub(t))
	c := signIn(t, w)
	card := func() string { t.Helper(); return gitHubSection(t, get(w, c).Body.String()) }
	slack := slackSection(t, get(w, c).Body.String())

	w.Installed(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/github/installed?installation_id=1", nil))
	// Whoever installed it may not be the one setting PullCue up.
	const closeIt = "<p>If you have just installed the GitHub App, GitHub has saved the installation. You can close this page, unless you are setting up PullCue.</p>"
	if rec := installedGet(w, nil); !isSignInForm(rec) || !strings.Contains(rec.Body.String(), closeIt) {
		t.Fatalf("not signed in:\n%s", rec.Body)
	}
	if rec := get(w, nil); !isSignInForm(rec) || strings.Contains(rec.Body.String(), closeIt) {
		t.Errorf("the home, not signed in:\n%s", rec.Body)
	}
	if body := card(); !strings.Contains(body, "Not set up") || strings.Contains(body, "not checked") {
		t.Errorf("with no signed-in visit, the card:\n%s", body)
	}
	if body := githubGet(w, c).Body.String(); strings.Contains(body, "already exists") {
		t.Errorf("with no signed-in visit, a notice:\n%s", body)
	}

	if body := installedGet(w, c).Body.String(); !strings.Contains(body, "GitHub has saved the installation.") {
		t.Fatalf("the installed screen:\n%s", body)
	}
	if body := card(); !strings.Contains(body, uncheckedCard) || strings.Contains(body, "Set up the GitHub App") {
		t.Errorf("after a signed-in visit, the card is not\n%s\n%s", uncheckedCard, body)
	}
	if body := slackSection(t, get(w, c).Body.String()); body != slack {
		t.Errorf("the Slack card changed:\n%s", body)
	}
	if gh, _ := w.States(); gh.State != NotSetUp {
		t.Errorf("the half's state is %q", gh.State)
	}

	// Start again leads to a screen that says an app exists, without its
	// name or a link, and still has the button.
	body := githubGet(w, c).Body.String()
	createForm(t, body)
	if !strings.Contains(body, unnamedNotice) {
		t.Errorf("the first screen lacks\n%s\n%s", unnamedNotice, body)
	}
	if body := helpGet(w, c).Body.String(); strings.Contains(body, "Open the GitHub App's settings</a>") {
		t.Errorf("the help screen links to settings PullCue does not know:\n%s", body)
	}

	// An app made here takes the mark's place for good.
	if rec := created(w, "code-1", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	if body := card(); !w.progress.UncheckedInstallAt.IsZero() || !strings.Contains(body, "In progress") || strings.Contains(body, "not checked") {
		t.Errorf("an app created, marked %v, the card:\n%s", !w.progress.UncheckedInstallAt.IsZero(), body)
	}
}

// An app made here leaves no mark, its key gone or not, and nor does a visit
// that was under way when it was created.
func TestInstalledUncheckedNotForARun(t *testing.T) {
	_, w, clk, c, _ := madeHere(t)
	saved(w, c, testOrigin)
	installedGet(w, c)
	clk.t = clk.t.Add(heldFor)
	if body := installedGet(w, c).Body.String(); !strings.Contains(body, "GitHub has saved the installation.") {
		t.Fatalf("an hour on, the installed screen:\n%s", body)
	}
	w.keepUnchecked(context.Background())
	if body := gitHubSection(t, get(w, c).Body.String()); !w.progress.UncheckedInstallAt.IsZero() || !strings.Contains(body, `<p class="state done">Created</p>`) {
		t.Errorf("an hour on, marked %v, the card:\n%s", !w.progress.UncheckedInstallAt.IsZero(), body)
	}
}

// Stored variables decide the card, whatever the mark says, and so does an
// app made here, unless it was deleted on GitHub.
func TestInstalledUncheckedGivesWay(t *testing.T) {
	for _, tt := range []struct {
		name  string
		half  Half
		check *githubapp.AppCheck
		label string
	}{
		{"working", allGitHub, accepted(inst("acme", 2)), "Working"},
		{"refused", allGitHub, &githubapp.AppCheck{Err: githubError(401)}, "Wrong"},
		{"a variable missing", Half{Names: githubNames, Missing: githubNames[:1]}, nil, "Wrong"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w, _, _ := newWizard(t, Deps{GitHubWeb: testWeb, GitHub: tt.half, GitHubCheck: tt.check})
			c := signIn(t, w)
			installedGet(w, c)
			if body := gitHubSection(t, get(w, c).Body.String()); w.progress.UncheckedInstallAt.IsZero() || !strings.Contains(body, ">"+tt.label+"</p>") || strings.Contains(body, "not checked") {
				t.Errorf("marked %v, the card:\n%s", !w.progress.UncheckedInstallAt.IsZero(), body)
			}
		})
	}
	app := githubapp.CreatedApp{ID: 101, Slug: "pullcue-acme", Name: "PullCue acme"}
	notSetUp := halfView{HalfState: HalfState{State: NotSetUp}}
	for label, run := range map[string]*createdApp{"In progress": {app: app}, "Created, not checked": {app: app, deleted: true}} {
		if k := githubCard(testWeb, "", notSetUp, nil, run, nil, true); k.Label != label {
			t.Errorf("an app made here, the card is %q, want %q", k.Label, label)
		}
	}
}

// The mark, the home and an app being created do not race, and the app wins.
func TestInstalledUncheckedConcurrently(t *testing.T) {
	w, _, _ := flowWizard(t, newFakeGitHub(t))
	c := signIn(t, w)
	state := stateOf(t, w, c)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { installedGet(w, c) })
		wg.Go(func() { get(w, c) })
	}
	wg.Go(func() { created(w, "code-1", state, nil) })
	wg.Wait()
	if w.created == nil || !w.progress.UncheckedInstallAt.IsZero() {
		t.Errorf("app held %v, marked %v", w.created != nil, !w.progress.UncheckedInstallAt.IsZero())
	}
}

// issuer is the app a request is signed as: the iss claim of its token.
func issuer(r *http.Request) int64 {
	parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
	if len(parts) != 3 {
		return 0
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0
	}
	var claims struct {
		Iss json.Number `json:"iss"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return 0
	}
	id, _ := claims.Iss.Int64()
	return id
}

// The second app created without deleting the first: the setup home and the
// second app's secrets screen say the first still exists, until GitHub says
// it is gone.
func TestEarlierAppStillExists(t *testing.T) {
	f, w, _, c, _ := madeHere(t)
	f.set(func() { f.gone = map[int64]bool{} })
	if rec := created(w, "code-2", stateOf(t, w, c), c); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	notice := "An earlier GitHub App still exists: "
	for name, body := range map[string]string{"the home": get(w, c).Body.String(), "the secrets screen": secretsGet(w, c).Body.String()} {
		if !strings.Contains(body, notice) || !strings.Contains(body, "PullCue acme") || !strings.Contains(body, "created on 17 December 2026. Delete it.") {
			t.Errorf("%s:\n%s", name, body)
		}
	}
	w.mu.Lock()
	earlier := slices.Clone(w.progress.EarlierGitHubApps)
	w.mu.Unlock()
	if len(earlier) != 1 || earlier[0].ID != 101 || earlier[0].Slug != "pullcue-acme" || earlier[0].Deleted {
		t.Errorf("earlier apps kept: %+v", earlier)
	}

	// GitHub no longer knows the first app: the notice goes, from every page.
	f.set(func() { f.gone[101] = true })
	for name, body := range map[string]string{"the home": get(w, c).Body.String(), "the secrets screen": secretsGet(w, c).Body.String()} {
		if strings.Contains(body, notice) {
			t.Errorf("%s still has the notice:\n%s", name, body)
		}
	}
	w.mu.Lock()
	earlier = slices.Clone(w.progress.EarlierGitHubApps)
	w.mu.Unlock()
	if len(earlier) != 1 || !earlier[0].Deleted {
		t.Errorf("earlier apps kept: %+v", earlier)
	}
}

// Once the key of the first app is gone, PullCue cannot tell whether it still
// exists, so the notice stays.
func TestEarlierAppNoticeStaysAfterTheKeyIsGone(t *testing.T) {
	f, w, clk, c, _ := madeHere(t)
	f.set(func() { f.gone = map[int64]bool{} })
	if rec := created(w, "code-2", stateOf(t, w, c), c); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	clk.t = clk.t.Add(heldFor + time.Minute)
	f.set(func() { f.gone[101] = true })
	if body := get(w, c).Body.String(); strings.Contains(body, "An earlier GitHub App still exists") ||
		!strings.Contains(body, "An earlier GitHub App was created here on 17 December 2026: ") || !strings.Contains(body, "PullCue cannot check whether it still exists. If it does, delete it.") {
		t.Errorf("the home:\n%s", body)
	}
}

// The app the stored variables name is in use, and is not an earlier app to
// delete.
func TestEarlierAppInUseIsNotToBeDeleted(t *testing.T) {
	f, w, _, c, _ := madeHere(t)
	f.set(func() { f.gone = map[int64]bool{} })
	if rec := created(w, "code-2", stateOf(t, w, c), c); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	w.mu.Lock()
	w.github = &githubapp.AppCheck{AppID: 101, Registration: githubapp.Registration{ID: 101, Slug: "pullcue-acme", Name: "PullCue acme", Owner: githubapp.Account{Login: "acme", Type: "Organization"}}}
	w.mu.Unlock()
	if got := w.earlierApps(t.Context()); len(got) != 0 {
		t.Errorf("earlier apps shown: %+v", got)
	}
}

// An app from before a restart that is replaced is kept as an earlier app, at
// most five are kept, and the same app is kept once.
func TestEarlierAppsKept(t *testing.T) {
	_, w, _, _, _ := madeHere(t)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.created = nil // as after a restart
	for id := int64(200); id < 208; id++ {
		w.setGitHubApp(records.SetupGitHubApp{ID: id, Name: "n", Slug: "s", Owner: "acme", CreatedAt: w.nowUTC()})
		w.retire(nil, w.progress.GitHubApp, id+1)
	}
	got := w.progress.EarlierGitHubApps
	if len(got) != records.EarlierAppsKept || got[0].ID != 207 || got[4].ID != 203 {
		t.Errorf("kept %+v, want the five newest, newest first", got)
	}
	w.retire(nil, &records.SetupGitHubApp{ID: 205, Name: "n", Slug: "s"}, 300)
	n := 0
	for _, e := range w.progress.EarlierGitHubApps {
		if e.ID == 205 {
			n++
		}
	}
	if n != 1 || w.progress.EarlierGitHubApps[0].ID != 205 {
		t.Errorf("kept %+v, want 205 once, first", w.progress.EarlierGitHubApps)
	}
	w.retire(nil, &records.SetupGitHubApp{ID: 400}, 400)
	w.retire(nil, &records.SetupGitHubApp{ID: 401, Deleted: true}, 402)
	for _, e := range w.progress.EarlierGitHubApps {
		if e.ID == 400 || e.ID == 401 {
			t.Errorf("kept %+v, which is the current app or a deleted one", e)
		}
	}
}

// An app created in this run and replaced keeps no credential but the client,
// and that goes when its hour has passed, whatever page is drawn.
func TestReplacedAppKeepsNoCredentials(t *testing.T) {
	f, w, clk, c, _ := madeHere(t)
	f.set(func() { f.gone = map[int64]bool{} })
	if rec := created(w, "code-2", stateOf(t, w, c), c); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	w.mu.Lock()
	n := len(w.earlierRuns)
	w.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d earlier runs held", n)
	}
	clk.t = clk.t.Add(heldFor + time.Minute)
	githubGet(w, c) // a page that does not ask about earlier apps
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.earlierRuns) != 0 {
		t.Errorf("%d earlier runs still held after the hour", len(w.earlierRuns))
	}
}

// An app that GitHub said it does not know, when the stored variables were
// checked, is gone already, so it is not kept as one to delete.
func TestRetireLeavesOutAnUnknownStoredApp(t *testing.T) {
	_, w, _, _, _ := madeHere(t)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.github = &githubapp.AppCheck{AppID: 500, Err: &githubapp.Error{Status: http.StatusNotFound}}
	if !w.github.NoSuchApp() {
		t.Fatal("the check does not say that GitHub knows no such app")
	}
	w.retire(nil, &records.SetupGitHubApp{ID: 500, Name: "n", Slug: "s"}, 501)
	if got := w.progress.EarlierGitHubApps; len(got) != 0 {
		t.Errorf("kept %+v", got)
	}
	w.retire(nil, &records.SetupGitHubApp{ID: 502, Name: "n", Slug: "s"}, 503)
	if got := w.progress.EarlierGitHubApps; len(got) != 1 {
		t.Errorf("another app is not kept: %+v", got)
	}
}

// A check that ends after the app's hour has passed keeps no installations on
// other accounts, since nothing would clear them.
func TestIgnoredNotKeptAfterTheHour(t *testing.T) {
	_, w, clk, _, _ := madeHere(t)
	c := w.made(clk.t)
	elsewhere := []githubapp.Installation{{ID: 9, Account: githubapp.Account{ID: 9, Slug: "big-corp"}}}
	w.keepIgnored(c, elsewhere)
	if got := w.made(clk.t).ignored; len(got) != 1 {
		t.Fatalf("within the hour: %+v", got)
	}
	clk.t = clk.t.Add(heldFor + time.Minute)
	if got := w.made(clk.t).ignored; len(got) != 0 {
		t.Errorf("once the hour has passed: %+v", got)
	}
	w.keepIgnored(c, elsewhere)
	if got := w.made(clk.t).ignored; len(got) != 0 {
		t.Errorf("from a check that ended later: %+v", got)
	}
}

// An enterprise has no login, so a page names it by its slug.
func TestElsewhereNamesAnEnterprise(t *testing.T) {
	e := elsewhereFor(testWeb, githubapp.Account{ID: 1, Login: "acme", Type: "Organization"}, "pullcue",
		[]githubapp.Installation{{ID: 9, Account: githubapp.Account{ID: 9, Slug: "big-corp"}}})
	if e == nil || len(e.Accounts) != 1 || e.Accounts[0].Login != "big-corp" {
		t.Errorf("got %+v", e)
	}
}

// The screens name some of the other accounts, since anyone can add to them.
func TestElsewhereNamesSome(t *testing.T) {
	var many []githubapp.Installation
	for n := range elsewhereShown + 2 {
		many = append(many, githubapp.Installation{ID: int64(n + 1), Account: githubapp.Account{ID: int64(n + 1), Login: fmt.Sprintf("other%d", n)}})
	}
	e := elsewhereFor(testWeb, githubapp.Account{ID: 100, Login: "acme", Type: "Organization"}, "pullcue", many)
	if len(e.Accounts) != elsewhereShown || e.More != 2 {
		t.Errorf("%d named and %d more", len(e.Accounts), e.More)
	}
	// The screen says how many are left out.
	f, w, _, c, _ := madeHere(t)
	f.set(func() {
		f.installations, f.ids = map[string]int{}, map[string]int{}
		for n, i := range many {
			f.installations[i.Account.Login], f.ids[i.Account.Login] = 1, 60+n
		}
	})
	if body := installedGet(w, c).Body.String(); !strings.Contains(body, " and 2 more. This PullCue serves only the account") ||
		!strings.Contains(body, `<a href="/setup/github/manual?kind=enterprise">create another for the enterprise</a>`) {
		t.Errorf("the installed screen:\n%s", body)
	}
}

// The key of a replaced app goes an hour after that app was created, not an hour
// after it was replaced, and one that is replaced later than that is not kept.
func TestReplacedAppKeyGoesAfterItsOwnHour(t *testing.T) {
	held := func(w *Wizard) int {
		w.made(w.d.Now())
		w.mu.Lock()
		defer w.mu.Unlock()
		return len(w.earlierRuns)
	}
	f, w, clk, c, _ := madeHere(t)
	f.set(func() { f.gone = map[int64]bool{} })
	clk.t = clk.t.Add(heldFor - time.Minute)
	if rec := created(w, "code-2", stateOf(t, w, c), c); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	if n := held(w); n != 1 {
		t.Fatalf("%d held within the hour", n)
	}
	clk.t = clk.t.Add(2 * time.Minute)
	if n := held(w); n != 0 {
		t.Errorf("%d held after the first app's hour", n)
	}

	_, w, clk, _, _ = madeHere(t)
	clk.t = clk.t.Add(heldFor + time.Minute)
	w.mu.Lock()
	w.retire(w.created, w.progress.GitHubApp, 999)
	n := len(w.earlierRuns)
	w.mu.Unlock()
	if n != 0 {
		t.Errorf("%d held of an app replaced after its hour", n)
	}
}

// The earlier apps are in the setup progress, so that a restart keeps them, and
// that GitHub no longer knows one too.
func TestEarlierAppsSurviveARestart(t *testing.T) {
	f := newFakeGitHub(t)
	prog := &fakeProgress{}
	d := flowDeps(f)
	d.Store = Store{Name: "a store", Open: func(context.Context) (Progress, error) { return prog, nil }}
	start := func() (*Wizard, *http.Cookie) {
		w, _, _ := newWizard(t, d)
		return w, signIn(t, w)
	}
	w, c := start()
	get(w, c) // opens the store
	if rec := created(w, "code-1", stateOf(t, w, c), c); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}

	// After a restart, the app of before is replaced without the home being drawn.
	w, c = start()
	if rec := created(w, "code-2", stateOf(t, w, c), c); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	const notice = "An earlier GitHub App was created here on"
	if body := get(w, c).Body.String(); !strings.Contains(body, notice) {
		t.Errorf("after replacing the app of before a restart:\n%s", body)
	}
	w, c = start()
	if body := get(w, c).Body.String(); !strings.Contains(body, notice) {
		t.Errorf("after another restart:\n%s", body)
	}
}

// GitHub not answering says nothing of an earlier app. A 404 says that it is gone,
// for good.
func TestEarlierAppGoneIsKept(t *testing.T) {
	f := newFakeGitHub(t)
	prog := &fakeProgress{}
	d := flowDeps(f)
	d.Store = Store{Name: "a store", Open: func(context.Context) (Progress, error) { return prog, nil }}
	w, _, _ := newWizard(t, d)
	c := signIn(t, w)
	get(w, c)
	for _, code := range []string{"code-1", "code-2"} {
		if rec := created(w, code, stateOf(t, w, c), c); rec.Code != http.StatusSeeOther {
			t.Fatalf("created: %d", rec.Code)
		}
	}
	f.set(func() { f.appStatus = http.StatusBadGateway })
	if body := get(w, c).Body.String(); strings.Contains(body, "still exists: ") || !strings.Contains(body, "PullCue cannot check whether it still exists") {
		t.Errorf("GitHub down:\n%s", body)
	}
	f.set(func() { f.appStatus, f.gone = 0, map[int64]bool{101: true} })
	if body := get(w, c).Body.String(); strings.Contains(body, "An earlier GitHub App") {
		t.Errorf("deleted:\n%s", body)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	kept, _, err := prog.SetupProgress(ctx, time.Time{})
	if err != nil || len(kept.EarlierGitHubApps) != 1 || !kept.EarlierGitHubApps[0].Deleted {
		t.Errorf("kept %+v, %v", kept.EarlierGitHubApps, err)
	}
}

// While the setup progress cannot be read, an app that is created may replace one
// that PullCue does not know of. Once it can be read, what was kept and what this
// run did both stand.
func TestEarlierAppsWhenTheProgressIsReadLate(t *testing.T) {
	prog := &fakeProgress{}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	keep := func(deleted bool) {
		t.Helper()
		if err := prog.PutSetupProgress(ctx, records.SetupProgress{
			GitHubApp:         &records.SetupGitHubApp{ID: 50, Name: "PullCue of before", Slug: "before", Owner: "acme", CreatedAt: eighteenth, Deleted: deleted},
			EarlierGitHubApps: []records.SetupEarlierApp{{ID: 40, Name: "PullCue of long before", Slug: "long-before", Owner: "acme", CreatedAt: eighteenth}},
		}, eighteenth); err != nil {
			t.Fatal(err)
		}
	}
	// earlier are the IDs of the earlier apps in the data store.
	earlier := func() (ids []int64) {
		t.Helper()
		kept, _, err := prog.SetupProgress(ctx, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range kept.EarlierGitHubApps {
			ids = append(ids, e.ID)
		}
		return ids
	}
	keep(false)
	readable := func(ok bool) {
		prog.mu.Lock()
		defer prog.mu.Unlock()
		prog.readErr = nil
		if !ok {
			prog.readErr = errors.New("no store")
		}
	}
	start := func() (*Wizard, *http.Cookie, string) {
		readable(false)
		d := flowDeps(newFakeGitHub(t))
		d.Store = Store{Name: "a store", Open: func(context.Context) (Progress, error) { return prog, nil }}
		w, _, _ := newWizard(t, d)
		c := signIn(t, w)
		get(w, c) // opens the store
		return w, c, stateOf(t, w, c)
	}

	// It can be read again as the new app comes back from GitHub.
	w, c, state := start()
	readable(true)
	if rec := created(w, "code-1", state, c); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	if body := get(w, c).Body.String(); !strings.Contains(body, "PullCue of before") {
		t.Errorf("the app of before is not named:\n%s", body)
	}

	// It can be read again only after an app was created.
	for _, deleted := range []bool{false, true} {
		keep(deleted)
		w, c, state = start()
		if rec := created(w, "code-1", state, c); rec.Code != http.StatusSeeOther {
			t.Fatalf("created: %d", rec.Code)
		}
		readable(true)
		body := get(w, c).Body.String()
		if !strings.Contains(body, "PullCue of long before") || strings.Contains(body, "PullCue of before") == deleted {
			t.Errorf("read after an app was created, the one of before deleted %v:\n%s", deleted, body)
		}
		want := []int64{50, 40}
		if deleted {
			want = want[1:]
		}
		if got := earlier(); !slices.Equal(got, want) {
			t.Errorf("the one of before deleted %v: earlier apps %v, want %v", deleted, got, want)
		}
	}

	// It can be read again only after two apps were created.
	keep(false)
	w, c, state = start()
	if rec := created(w, "code-1", state, c); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	if rec := created(w, "code-2", stateOf(t, w, c), c); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	readable(true)
	get(w, c)
	if got, want := earlier(), []int64{101, 50, 40}; !slices.Equal(got, want) {
		t.Errorf("earlier apps %v, want %v: the first one of this run, then those kept", got, want)
	}
}
