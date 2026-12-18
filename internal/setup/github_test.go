package setup

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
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
	accountStatus int
	accountCalls  int
	// apps are the apps each code creates, once.
	apps        map[string]fakeApp
	conversions int
	// installations are the created app's installations, by account, with
	// their repository counts.
	installations map[string]int
	appCalls      int
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{t: t, pem: testPEM(t), accountType: "Organization",
		apps:          map[string]fakeApp{"code-1": firstApp, "code-2": secondApp},
		installations: map[string]int{}}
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
		_, _ = fmt.Fprintf(w, `{"id":9,"login":%q,"type":%q}`, r.PathValue("login"), f.accountType)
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
			"id": a.id, "slug": a.slug, "name": "PullCue acme", "owner": map[string]any{"login": "acme", "type": "Organization"},
			"html_url": testWeb + "/apps/" + a.slug, "client_id": a.clientID, "client_secret": a.clientSecret,
			"webhook_secret": secret, "pem": f.pem,
		})
	})
	mux.HandleFunc("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		f.appCalls++
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{"id":101,"slug":"pullcue-acme","name":"PullCue acme","owner":{"login":"acme","type":"Organization"}}`)
	})
	mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var items []map[string]any
		for i, login := range slices.Sorted(maps.Keys(f.installations)) {
			items = append(items, map[string]any{"id": i + 1, "account": map[string]any{"login": login, "type": "Organization"}, "repository_selection": "all"})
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
		_, _ = fmt.Fprintf(w, `{"total_count":%d,"repositories":[]}`, f.installations[logins[id-1]])
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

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
	return newWizard(t, Deps{
		Owner:      "acme",
		GitHubWeb:  testWeb,
		GitHubAPI:  f.srv.URL,
		GitHubSpec: githubapp.CurrentSpec(),
		NewApp: func(appID int64, pemText string) (*githubapp.App, error) {
			key, err := config.ParsePrivateKey(pemText)
			if err != nil {
				return nil, err
			}
			return githubapp.NewApp(appID, key, f.srv.URL, f.srv.URL+"/graphql", time.Now), nil
		},
	})
}

var (
	createFormRE = regexp.MustCompile(`<form method="post" action="([^"]+)">\s*<input type="hidden" name="manifest" value="([^"]*)">`)
	downloadRE   = regexp.MustCompile(`<a href="([^"]+)" download="pullcue-github-secrets.env" class="button secondary">Download</a>`)
	linkRE       = regexp.MustCompile(`<a href="([^"]+)" target="_blank" rel="noopener">Open GitHub&#39;s registration form</a>`)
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

// saved presses "I have saved it".
func saved(w *Wizard, c *http.Cookie, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, SavedPath, nil)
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

// stateOf draws the page and returns the state its Create form carries.
func stateOf(t *testing.T, w *Wizard, c *http.Cookie) string {
	t.Helper()
	u, _ := createForm(t, get(w, c).Body.String())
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
// block shown until it is saved and never after.
func TestGitHubFlow(t *testing.T) {
	f := newFakeGitHub(t)
	w, clk, logs := flowWizard(t, f)
	secrets := firstApp.secrets(f.pem)
	c := signIn(t, w)

	// The button: GitHub's form for the organization, with a state, and the
	// manifest for this deployment.
	rec := get(w, c)
	body := gitHubSection(t, rec.Body.String())
	if !strings.Contains(body, "Create the GitHub App") || !strings.Contains(body, "Register by hand") {
		t.Fatalf("section:\n%s", body)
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
		m.RedirectURL != testBase+"/setup/github/created" || !slices.Equal(m.CallbackURLs, []string{testBase + "/github/callback"}) ||
		m.SetupURL != testBase+"/github/installed" || m.Public ||
		!slices.Equal(m.DefaultEvents, spec.Events) || !maps.Equal(m.Permissions, spec.Permissions) {
		t.Errorf("manifest %+v", m)
	}

	// Back from GitHub, without the sign-in cookie: the code is exchanged,
	// and the page still needs the cookie to show the block.
	rec = created(w, "code-1", state, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup" {
		t.Fatalf("created: %d to %q\n%s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	if v := holdsAny(allOf(rec), secrets); v != "" {
		t.Errorf("the redirect holds %q", v)
	}
	if rec = get(w, nil); !isSignInForm(rec) || holdsAny(allOf(rec), secrets) != "" {
		t.Errorf("the block without the cookie:\n%s", rec.Body)
	}

	// The block, its Download link, and the install link.
	rec = get(w, c)
	checkHeaders(t, rec)
	body = gitHubSection(t, rec.Body.String())
	app := githubapp.CreatedApp{ID: 101, ClientID: firstApp.clientID, ClientSecret: firstApp.clientSecret, WebhookSecret: firstApp.webhookSecret, PEM: f.pem}
	block := githubBlock(app)
	if !strings.Contains(body, html.EscapeString(block)) || !strings.Contains(body, "I have saved it") || !strings.Contains(body, "for an hour at most") {
		t.Errorf("no block:\n%s", body)
	}
	if pill := `<a class="pill" href="` + testWeb + `/apps/pullcue-acme" target="_blank" rel="noopener">PullCue acme</a>`; !strings.Contains(body, pill) {
		t.Errorf("the app's name is not the pill %s:\n%s", pill, body)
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
	if !strings.Contains(body, `<a href="`+testWeb+`/apps/pullcue-acme/installations/new">Install the app</a>`) ||
		!strings.Contains(body, "The app is not installed yet.") {
		t.Errorf("no install link:\n%s", body)
	}

	// Installed: GitHub sends the owner to /github/installed, which leads to
	// the page, which lists the installation. The block is still shown.
	f.set(func() { f.installations["acme"] = 12 })
	rec = httptest.NewRecorder()
	w.Installed(rec, httptest.NewRequest(http.MethodGet, "/github/installed?installation_id=999&setup_action=install", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup" {
		t.Errorf("installed: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	body = gitHubSection(t, get(w, c).Body.String())
	if !strings.Contains(body, "Installed on acme, 12 repositories") || !strings.Contains(body, html.EscapeString(block)) {
		t.Errorf("after installing:\n%s", body)
	}

	// Saved: the block is gone for good, and the install check goes on.
	if rec = saved(w, c, testOrigin); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup" {
		t.Fatalf("saved: %d", rec.Code)
	}
	rec = get(w, c)
	if v := holdsAny(allOf(rec), secrets); v != "" {
		t.Errorf("after saving, the page holds %q", v)
	}
	body = gitHubSection(t, rec.Body.String())
	if strings.Contains(body, "I have saved it") || strings.Contains(body, "Download") ||
		!strings.Contains(body, "Installed on acme, 12 repositories") || !strings.Contains(body, "Install the app") {
		t.Errorf("after saving:\n%s", body)
	}

	// An hour after creation, the install check stops and only the button
	// is left.
	calls := f.count(&f.appCalls)
	clk.t = clk.t.Add(heldFor)
	body = gitHubSection(t, get(w, c).Body.String())
	if strings.Contains(body, "Install the app") || strings.Contains(body, "Installed on") || !strings.Contains(body, "Create the GitHub App") {
		t.Errorf("an hour on:\n%s", body)
	}
	if f.count(&f.appCalls) != calls {
		t.Errorf("the install check ran an hour after creation")
	}
	if w.created != nil {
		t.Errorf("the app is still held")
	}

	// The owner's account was read once, and no value nor the code reached
	// the log.
	if n := f.count(&f.accountCalls); n != 1 {
		t.Errorf("the owner's account was read %d times", n)
	}
	if v := holdsAny(logs.String(), append(secrets, "code-1")); v != "" {
		t.Errorf("the log holds %q:\n%s", v, logs)
	}
	if !strings.Contains(logs.String(), "outcome=created") || !strings.Contains(logs.String(), "app.slug=pullcue-acme") {
		t.Errorf("the creation is not logged:\n%s", logs)
	}
}

// Without "I have saved it", the block is shown for an hour and then gone.
func TestGitHubBlockExpires(t *testing.T) {
	f := newFakeGitHub(t)
	w, clk, _ := flowWizard(t, f)
	c := signIn(t, w)
	if rec := created(w, "code-1", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	clk.t = clk.t.Add(heldFor - time.Second)
	if body := get(w, c).Body.String(); !strings.Contains(body, firstApp.clientSecret) {
		t.Errorf("the block is gone before the hour:\n%s", body)
	}
	clk.t = clk.t.Add(time.Second)
	rec := get(w, c)
	if v := holdsAny(allOf(rec), firstApp.secrets(f.pem)); v != "" || strings.Contains(rec.Body.String(), "Install the app") {
		t.Errorf("an hour on, the page holds %q:\n%s", v, rec.Body)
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
	body := gitHubSection(t, get(w, c).Body.String())
	if !strings.Contains(body, secondApp.clientSecret) || !strings.Contains(body, "/apps/pullcue-acme-2/installations/new") ||
		strings.Contains(body, "/apps/pullcue-acme/installations/new") || !strings.Contains(body, "I have saved it") {
		t.Errorf("after the second creation:\n%s", body)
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
			!strings.Contains(rec.Body.String(), "Create the GitHub App again") {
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
	if body := gitHubSection(t, get(w, c).Body.String()); strings.Contains(body, "Install the app") {
		t.Errorf("an app is held:\n%s", body)
	}
	if v := holdsAny(logs.String(), append(noSecret.secrets(f.pem), "made-up-code", "code-2")); v != "" {
		t.Errorf("the log holds %q:\n%s", v, logs)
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
	if body := get(w, c).Body.String(); !strings.Contains(body, firstApp.clientSecret) {
		t.Errorf("a refused press hid the block:\n%s", body)
	}
}

// What stands in place of the button when the owner is not known, and the
// form for a personal account.
func TestCreateButtonOwner(t *testing.T) {
	t.Run("no owner", func(t *testing.T) {
		f := newFakeGitHub(t)
		w, _, _ := newWizard(t, Deps{GitHubWeb: testWeb, GitHubAPI: f.srv.URL, GitHubSpec: githubapp.CurrentSpec()})
		rec := get(w, signIn(t, w))
		body := gitHubSection(t, rec.Body.String())
		if !strings.Contains(body, "Set PULLCUE_GITHUB_OWNER") || createFormRE.MatchString(body) || !strings.Contains(body, "Register by hand") {
			t.Errorf("section:\n%s", body)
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
		body := gitHubSection(t, get(w, signIn(t, w)).Body.String())
		if !strings.Contains(body, "GitHub has no account named acme") || createFormRE.MatchString(body) {
			t.Errorf("section:\n%s", body)
		}
	})
	t.Run("GitHub unreachable, then reached", func(t *testing.T) {
		f := newFakeGitHub(t)
		f.set(func() { f.accountStatus = http.StatusBadGateway })
		w, _, _ := flowWizard(t, f)
		c := signIn(t, w)
		rec := get(w, c)
		body := gitHubSection(t, rec.Body.String())
		if !strings.Contains(body, "GitHub could not be asked whether acme is an organization") || createFormRE.MatchString(body) {
			t.Errorf("section:\n%s", body)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self';") {
			t.Errorf("CSP %q", csp)
		}
		f.set(func() { f.accountStatus = 0 })
		createForm(t, get(w, c).Body.String())
		createForm(t, get(w, c).Body.String())
		if n := f.count(&f.accountCalls); n != 2 {
			t.Errorf("the account was read %d times", n)
		}
	})
	t.Run("a personal account", func(t *testing.T) {
		f := newFakeGitHub(t)
		f.set(func() { f.accountType = "User" })
		w, _, _ := flowWizard(t, f)
		rec := get(w, signIn(t, w))
		u, _ := createForm(t, rec.Body.String())
		if u.Scheme+"://"+u.Host+u.Path != testWeb+"/settings/apps/new" || u.Query().Get("state") == "" {
			t.Errorf("form %s", u)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' "+testWeb+"/settings/apps/new;") {
			t.Errorf("CSP %q", csp)
		}
	})
}

// A working GitHub half shows no form.
func TestGitHubWorkingNoForms(t *testing.T) {
	f := newFakeGitHub(t)
	w, _, _ := newWizard(t, Deps{Owner: "acme", GitHubWeb: testWeb, GitHubAPI: f.srv.URL, GitHubSpec: githubapp.CurrentSpec(),
		GitHub: allGitHub, GitHubCheck: accepted(inst("acme", 2))})
	rec := get(w, signIn(t, w))
	body := gitHubSection(t, rec.Body.String())
	if strings.Contains(body, "<form") || strings.Contains(body, "Create the GitHub App") {
		t.Errorf("section:\n%s", body)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self';") {
		t.Errorf("CSP %q", csp)
	}
	if f.count(&f.accountCalls) != 0 {
		t.Error("GitHub was asked about the owner")
	}
}

// Register by hand: the link to GitHub's form, filled in for the
// organization or enterprise named.
func TestManual(t *testing.T) {
	f := newFakeGitHub(t)
	w, _, _ := flowWizard(t, f)
	c := signIn(t, w)
	manual := func(q string, c *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, ManualPath+"?"+q, nil)
		if c != nil {
			r.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		w.Manual(rec, r)
		return rec
	}
	spec := githubapp.CurrentSpec()
	for _, tt := range []struct {
		kind, name, path string
		public           bool
	}{
		{"organization", "acme", "/organizations/acme/settings/apps/new", true},
		{"enterprise", "acme-ent", "/enterprises/acme-ent/settings/apps/new", false},
	} {
		rec := manual(url.Values{"kind": {tt.kind}, "name": {" " + tt.name + " "}}.Encode(), c)
		checkHeaders(t, rec)
		m := linkRE.FindStringSubmatch(rec.Body.String())
		if rec.Code != http.StatusOK || m == nil {
			t.Fatalf("%s: %d\n%s", tt.kind, rec.Code, rec.Body)
		}
		u, err := url.Parse(html.UnescapeString(m[1]))
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if u.Scheme+"://"+u.Host+u.Path != testWeb+tt.path || q.Get("name") != "PullCue "+tt.name ||
			q.Get("url") != githubapp.Homepage || q.Get("webhook_url") != testBase+"/github/webhook" ||
			q.Get("callback_urls[]") != testBase+"/github/callback" || q.Get("webhook_active") != "true" ||
			!slices.Equal(q["events[]"], spec.Events) || q.Has("public") != tt.public || q.Has("setup_url") || q.Has("webhook_secret") {
			t.Errorf("%s: link %s", tt.kind, u)
		}
		for perm, level := range spec.Permissions {
			if q.Get(perm) != level {
				t.Errorf("%s: %s = %q", tt.kind, perm, q.Get(perm))
			}
		}
	}
	if rec := manual("kind=organization&name=", c); rec.Code != http.StatusBadRequest || linkRE.MatchString(rec.Body.String()) {
		t.Errorf("no name: %d", rec.Code)
	}
	if rec := manual("kind=user&name=acme", c); rec.Code != http.StatusBadRequest {
		t.Errorf("a user: %d", rec.Code)
	}
	if rec := manual("kind=organization&name=acme", nil); !isSignInForm(rec) {
		t.Errorf("not signed in:\n%s", rec.Body)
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
