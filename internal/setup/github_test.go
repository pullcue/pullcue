package setup

import (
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

	// The button: GitHub's form for the organization, with a state, and the
	// manifest for this deployment.
	rec := githubGet(w, c)
	checkHeaders(t, rec)
	body := rec.Body.String()
	for _, want := range []string{
		"<title>Create the GitHub App - PullCue</title>",
		`<p class="trail"><a href="/setup">Setup home</a> / GitHub App · Step 1 of 4</p>`,
		"<p>PullCue reads pull requests through a GitHub App that belongs to <strong>acme</strong>. This button creates it. You type nothing into GitHub.</p>",
		"<p><strong>What happens when you click</strong></p>",
		"It suggests <strong>PullCue acme</strong>, because a GitHub App's name must be unique across GitHub. Change it if you like.</li>",
		"<li>GitHub creates the app and sends you back here, to save its secrets.</li>",
		`<p class="note">You need to be an owner of acme on GitHub.</p>`,
		`<button type="submit">Create the GitHub App</button>`,
		`<a href="#by-hand">Register the app by hand instead</a>, for an app owned by a GitHub enterprise, or when the private key must never pass through a service.`,
		`<h2 id="by-hand">Register by hand</h2>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the screen lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "An app already exists") || strings.Contains(body, "Install the app") {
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
		m.RedirectURL != testBase+"/setup/github/created" || !slices.Equal(m.CallbackURLs, []string{testBase + "/github/callback"}) ||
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
		"<title>Save the app's secrets - PullCue</title>",
		`<p class="trail"><a href="/setup">Setup home</a> / GitHub App · Step 2 of 4</p>`,
		"<p>GitHub created " + pill + ". These five lines are its credentials.</p>",
		`<div class="notice danger">` + "\n<h2>Save these now. You will not see them again.</h2>",
		"<p>GitHub hands out the private key only this one time. PullCue shows this block until you click <strong>I have saved it</strong>, for an hour at most, and keeps no copy. If PullCue restarts before then, the block is lost and the app has to be deleted and created again.</p>",
		`<textarea id="pullcue-github-secrets" readonly rows="6" aria-label="The block of secrets">` + html.EscapeString(block) + "</textarea>",
		"Saves it as <code>pullcue-github-secrets.env</code>. Or copy it into your password manager.",
		`<p>Then store it where PullCue reads its secrets, or pass it to the person who will, over a secure channel and not by email or chat. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to store it</a></p>`,
		`<form method="post" action="/setup/github/saved">` + "\n" + `<p><label><input type="checkbox" required> I have downloaded the block or copied it somewhere safe.</label></p>` + "\n" +
			`<p><button type="submit">I have saved it</button> <span class="note">Next: install the app</span></p>` + "\n</form>",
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
	if !strings.Contains(body, "<h2>An app already exists: PullCue acme</h2>") ||
		!strings.Contains(body, `<a href="`+testWeb+`/organizations/acme/settings/apps/pullcue-acme" target="_blank" rel="noopener">Open the app's settings on GitHub</a>`) {
		t.Errorf("no notice that the app exists:\n%s", body)
	}
	createForm(t, body)

	// The home shows the app in progress, and Continue leads to the block.
	body = gitHubSection(t, get(w, c).Body.String())
	for _, want := range []string{`<div class="mark progress" aria-hidden="true"></div>`, `<p class="state progress">In progress</p>`, "<p>" + pill + "</p>",
		"<p><strong>What is left:</strong> save its block of secrets, then install it.</p>", cardButton("/setup/github/secrets", "Continue")} {
		if !strings.Contains(body, want) {
			t.Errorf("the card lacks %q:\n%s", want, body)
		}
	}

	// Installed before saving: GitHub sends the owner to /github/installed,
	// which leads to the home, whose card lists the installation. The block
	// is still shown, and Continue still leads to it.
	f.set(func() { f.installations["acme"] = 12 })
	rec = httptest.NewRecorder()
	w.Installed(rec, httptest.NewRequest(http.MethodGet, "/github/installed?installation_id=999&setup_action=install", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup" {
		t.Errorf("installed: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	body = card()
	if !strings.Contains(body, installedOn("acme", " with 12 repositories available.")) ||
		!strings.Contains(body, "<p><strong>What is left:</strong> save its block of secrets.</p>") || !strings.Contains(body, cardButton("/setup/github/secrets", "Continue")) {
		t.Errorf("after installing:\n%s", body)
	}
	if body = secretsGet(w, c).Body.String(); !strings.Contains(body, html.EscapeString(block)) {
		t.Errorf("after installing, no block:\n%s", body)
	}

	// Saved, without the tick box, which the browser requires and the
	// handler does not: the block is gone for good, and the owner is led to
	// installing.
	if rec = saved(w, c, testOrigin); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup/github/install" {
		t.Fatalf("saved: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{"the home": get(w, c), "the first screen": githubGet(w, c),
		"the block's screen": secretsGet(w, c), "the install screen": installGet(w, c)} {
		if v := holdsAny(allOf(rec), secrets); v != "" {
			t.Errorf("after saving, %s holds %q", name, v)
		}
	}
	body = secretsGet(w, c).Body.String()
	for _, want := range []string{"<p>GitHub created " + pill + ". Its block of secrets has been saved, and is not shown again.</p>",
		`<p><a class="button" href="/setup/github/install">Install the app</a></p>`} {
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
		"<title>Install the app - PullCue</title>",
		`<p class="trail"><a href="/setup">Setup home</a> / GitHub App · Step 3 of 4</p>`,
		"<p>" + pill + " exists, but it sees no repositories until it is installed.</p>",
		`<h2>Give the app its icon <span class="label">Optional</span></h2>`,
		`<li><a class="button secondary small" href="/setup/assets/icon.png" download="icon.png">Download icon.png</a></li>`,
		`<li><a href="` + testWeb + `/organizations/acme/settings/apps/pullcue-acme" target="_blank" rel="noopener">Open the app's settings on GitHub</a>. Under "Display information", click <strong>Upload a logo</strong>, choose icon.png, then click <strong>Set new avatar</strong>.</li>`,
		`<p class="note">You can do this later, or skip it. Nothing depends on it.</p>`,
		"<p>GitHub asks which repositories PullCue may see: all of them, or the ones you select. You can change the selection later in GitHub, and PullCue follows the change without a restart.</p>",
		`<p><a class="button" href="` + testWeb + `/apps/pullcue-acme/installations/new">Install the app on GitHub</a></p>`,
		`<p class="note">GitHub sends you back here when it is done. Already installed it? <a href="/setup">Check the installation</a></p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the install screen lacks %q:\n%s", want, body)
		}
	}
	if strings.Index(body, "Give the app its icon") > strings.Index(body, "Install the app on GitHub") || strings.Contains(body, "By hand:") {
		t.Errorf("the icon's box is not before the button, or has the way by hand:\n%s", body)
	}

	// The home shows the half finished here: what is left is to store the
	// block and restart.
	finished := []string{`<div class="mark done" aria-hidden="true">&#10003;</div>`, `<p class="state done">Created and installed</p>`, "<p>" + pill + "</p>",
		installedOn("acme", " with 12 repositories available."),
		`<p><strong>What is left:</strong> store its block of secrets, then restart PullCue. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to store it</a></p>`,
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
	if !strings.Contains(body, "<h2>An app already exists: PullCue acme</h2>") || !strings.Contains(body, "Create the GitHub App") {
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
	if !strings.Contains(logs.String(), "outcome=created") || !strings.Contains(logs.String(), "app.slug=pullcue-acme") {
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
		`<p>GitHub created <a class="pill" href="` + testWeb + `/apps/pullcue-acme" target="_blank" rel="noopener">PullCue acme</a>. The hour to save its block of secrets has passed, and the block is gone.</p>`,
		`<p><a href="/setup/github">Create the GitHub App</a></p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("an hour on, the block's screen lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<textarea") || strings.Contains(body, "has been saved") || strings.Contains(body, "Install the app") {
		t.Errorf("an hour on, the block's screen:\n%s", body)
	}
	body = gitHubSection(t, get(w, c).Body.String())
	for _, want := range []string{`<p class="state progress">In progress</p>`,
		"<p><strong>What is left:</strong> the hour to save its block of secrets has passed.</p>", cardButton("/setup/github/secrets", "Continue")} {
		if !strings.Contains(body, want) {
			t.Errorf("an hour on, the card lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "save its block of secrets.") || strings.Contains(body, "then install it") {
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
		`<p><strong>What is left:</strong> install it on GitHub if you have not, store its block of secrets, then restart PullCue. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to store it</a></p>`,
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
	`<p><a href="/setup/github">Create the GitHub App</a></p>`

// With no app created in this run, as after a restart, the block's screen
// and the install screen say so and lead to the first screen, whatever the
// stored variables hold.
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
			for _, notWant := range []string{"<form", "<textarea", "class=\"pill\"", "installations/new", "Give the app its icon", "class=\"button\""} {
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
	if body := githubGet(w, c).Body.String(); strings.Contains(body, "An app already exists") {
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
		if !strings.Contains(body, `<p class="wrong">Set PULLCUE_GITHUB_OWNER`) || createFormRE.MatchString(body) || !strings.Contains(body, "Register by hand") {
			t.Errorf("screen:\n%s", body)
		}
		for _, notWant := range []string{"belongs to", "What happens when you click", "You need to"} {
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
			strings.Contains(body, "You need to") || !strings.Contains(body, "belongs to <strong>acme</strong>") {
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
		if !strings.Contains(body, "GitHub could not be asked whether acme is an organization") || createFormRE.MatchString(body) {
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
		if body := rec.Body.String(); !strings.Contains(body, `<p class="note">You need to be signed in to GitHub as acme.</p>`) || strings.Contains(body, "an owner of") {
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
	for _, want := range []string{"belongs to <strong>acme</strong>.", "It suggests <strong>PullCue acme</strong>,", "You need to be an owner of acme on GitHub.",
		`<input id="name" name="name" value="acme" required>`} {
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
	if calls != 1 || !strings.Contains(body, "<h2>An app already exists: PullCue acme</h2>") ||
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

// The setup home's introduction and foot.
func TestHomeWording(t *testing.T) {
	w, _, _ := newWizard(t, Deps{})
	body := get(w, signIn(t, w)).Body.String()
	for _, want := range []string{
		"<title>Set up PullCue - PullCue</title>",
		"<p>PullCue needs two apps: a GitHub App and a Slack App. Set up each one below, in either order. Each ends with a block of secrets for you to store. When both are stored, restart PullCue and it starts work.</p>",
		`<p class="note">Once both are working, PullCue leaves setup mode and this page stops answering. <a href="https://pullcue.dev/docs/installation/" target="_blank" rel="noopener">Install guide</a></p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the home lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `class="trail"`) {
		t.Errorf("the home has a trail:\n%s", body)
	}
}

// The card of an app created in this run, in each state the run can be in,
// with and without stored variables that are wrong.
func TestGitHubRunCard(t *testing.T) {
	app := githubapp.CreatedApp{ID: 101, Slug: "pullcue-acme", Name: "PullCue acme", HTMLURL: testWeb + "/apps/pullcue-acme"}
	found := []githubapp.InstallationCheck{inst("acme", 3)}
	wrong := halfView{HalfState: HalfState{State: Wrong, Reasons: []string{"GitHub refused the app's credentials."}}}
	stored := "store its block of secrets, then restart PullCue."
	tests := []struct {
		name        string
		run         createdApp
		stored      halfView
		look, label string
		left        string
		button      bool
	}{
		{"created", createdApp{app: app}, halfView{}, "progress", "In progress", "save its block of secrets, then install it.", true},
		{"installed, not saved", createdApp{app: app, found: found, installed: true}, halfView{}, "progress", "In progress", "save its block of secrets.", true},
		{"saved, not installed", createdApp{app: app, saved: true}, halfView{}, "progress", "In progress", "install it.", true},
		{"saved, installed once and no longer", createdApp{app: app, saved: true, installed: true}, halfView{}, "done", "Created and installed", stored, false},
		{"saved and installed", createdApp{app: app, saved: true, found: found, installed: true}, halfView{}, "done", "Created and installed", stored, false},
		{"saved and installed, the hour passed", createdApp{app: app, saved: true, expired: true, found: found, installed: true}, halfView{}, "done", "Created and installed", stored, false},
		{"saved and installed, the stored variables wrong", createdApp{app: app, saved: true, found: found, installed: true}, wrong, "done", "Created and installed", stored, false},
		{"saved, the hour passed, never seen installed", createdApp{app: app, saved: true, expired: true}, halfView{}, "done", "Created",
			"install it on GitHub if you have not, store its block of secrets, then restart PullCue.", false},
		{"not saved, the hour passed", createdApp{app: app, expired: true}, halfView{}, "progress", "In progress", "the hour to save its block of secrets has passed.", true},
		{"installed, not saved, the hour passed", createdApp{app: app, expired: true, found: found, installed: true}, halfView{}, "progress", "In progress",
			"the hour to save its block of secrets has passed.", true},
		{"created, the stored variables wrong", createdApp{app: app}, wrong, "progress", "In progress", "save its block of secrets, then install it.", true},
		{"the stored variables working", createdApp{app: app}, halfView{HalfState: HalfState{State: Working}}, "progress", "In progress", "save its block of secrets, then install it.", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := githubCard(testWeb, tt.stored, accepted(), &tt.run)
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
			left := "<p><strong>What is left:</strong> " + tt.left
			if !tt.button {
				left += ` <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to store it</a>`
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
			if hasStored := strings.Contains(body, "<p>What is stored now is wrong:</p>\n<p class=\"wrong\">GitHub refused the app&#39;s credentials.</p>"); hasStored != (tt.stored.State == Wrong) {
				t.Errorf("what is stored shown %v:\n%s", hasStored, body)
			}
		})
	}
}

// When an app already exists, the GitHub screen says to delete it first,
// and links to its settings when it knows where they are.
func TestStartAgainNotice(t *testing.T) {
	byHand := "By hand: the organization's Settings, Developer settings, GitHub Apps, then the app."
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
		{"an organization's app", allGitHub, accepted(inst("acme", 1)), "An app already exists: PullCue acme", "/organizations/acme/settings/apps/pullcue-acme"},
		{"a personal account's app", allGitHub, owned(githubapp.Account{Login: "someone", Type: "User"}), "An app already exists: PullCue acme", "/settings/apps/pullcue-acme"},
		{"an enterprise's app", allGitHub, owned(githubapp.Account{Slug: "acme-ent"}), "An app already exists: PullCue acme", "/enterprises/acme-ent/settings/apps/pullcue-acme"},
		{"an owner of no known kind", allGitHub, owned(githubapp.Account{Login: "acme", Type: "Bot"}), "An app already exists: PullCue acme", ""},
		{"credentials refused", allGitHub, &githubapp.AppCheck{Err: githubError(401)}, "An app already exists", ""},
		{"GitHub unreachable", allGitHub, &githubapp.AppCheck{Err: githubError(502)}, "An app already exists", ""},
		{"a variable missing", Half{Names: githubNames, Missing: []string{"PULLCUE_GITHUB_WEBHOOK_SECRET"}}, nil, "An app already exists", ""},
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
				"<li>Come back and click <strong>Create the GitHub App</strong>.</li>",
				"<li>Replace the block you stored with the new one, then restart PullCue.</li>",
				", choose <strong>Advanced</strong>, then <strong>Delete GitHub App</strong>.",
			} {
				if !strings.Contains(body, want) {
					t.Errorf("the notice lacks %q:\n%s", want, body)
				}
			}
			if strings.Index(body, "already exists") > strings.Index(body, "Create the GitHub App</button>") {
				t.Errorf("the notice is not above the button:\n%s", body)
			}
			link := `<a href="` + testWeb + tt.settings + `" target="_blank" rel="noopener">Open the app's settings on GitHub</a>`
			if tt.settings != "" && (!strings.Contains(body, link) || strings.Contains(body, byHand)) {
				t.Errorf("no link to %s:\n%s", tt.settings, body)
			}
			if tt.settings == "" && (strings.Contains(body, "Open the app's settings on GitHub</a>") || !strings.Contains(body, byHand)) {
				t.Errorf("not the way by hand:\n%s", body)
			}
		})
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
	if rec := manual("kind=organization&name=acme", c); !strings.Contains(rec.Body.String(), `<a href="/setup/github">Back to the setup page</a>`) {
		t.Errorf("the link does not lead back to the GitHub screen:\n%s", rec.Body)
	}
	if rec := manual("kind=organization&name=", c); rec.Code != http.StatusBadRequest || linkRE.MatchString(rec.Body.String()) ||
		!strings.Contains(rec.Body.String(), `<a href="/setup/github">Back to the setup page</a>`) {
		t.Errorf("no name: %d\n%s", rec.Code, rec.Body)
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
