// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// SetupMux is app's route table of setup mode.
var SetupMux func(*Wizard) *http.ServeMux

// browserTests are the tests that need a browser: what the others cannot
// see, because a browser does it with the pages.
var browserTests = []struct {
	name string
	test func(*testing.T, *site, *page)
}{
	{"Back does not bring back a setup token", testBackSetupToken},
	{"Back does not bring back a configuration token", testBackConfigurationToken},
	{"Back does not bring back the Slack tokens typed by hand", testBackSlackTokens},
	{"A block checked by hand is marked as saved once the box is ticked", testSavedByHand},
	{"Back does not bring back a saved GitHub block", testBackGitHubBlock},
	{"Back does not bring back a saved Slack block", testBackSlackBlock},
	{"Copy copies the whole block", testCopy},
	{"Download saves the exact block", testDownload},
	{"Download saves the exact block with the script blocked", testDownloadWithoutScript},
	{"Download still works after Back", testDownloadAfterBack},
	{"The address of a block ends when its page is left or the block changes", testBlockAddressEnds},
	{"Show shows a token and Hide hides it", testShow},
	{"A token of the wrong kind gets a warning", testPrefixWarnings},
	{"The webhook secret is made in the browser, once", testMakeSecret},
	{"The block made in the browser is the one the server writes", testGenerator},
	{"I have saved it ends registering by hand with a tick on the home", testByHand},
	{"A value that looks wrong gets a warning", testGeneratorWarnings},
	{"A disclosure opens and only then loads its picture", testDisclosure},
	{"A link to a question of the help screen opens it", testHelpLink},
	{"Every page fits a phone and breaks no policy", testEveryPage},
	{"Every page works with the script blocked", testEveryPageWithoutScript},
}

// TestInBrowser draws the setup pages in a real browser: the route table and
// the handlers of setup mode, against the stand-ins for GitHub and Slack.
func TestInBrowser(t *testing.T) {
	command := os.Getenv("PULLCUE_BROWSER")
	if command == "" {
		t.Skip("needs a browser, which dev/browser/test.sh runs in a container: run that instead")
	}
	s := &site{}
	srv := httptest.NewUnstartedServer(s)
	// A browser drops connections as it likes, which the server logs.
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	b := startBrowser(t, command, srv.Listener.Addr().String())
	for _, tt := range browserTests {
		t.Run(tt.name, func(t *testing.T) {
			s.reset(t, Deps{})
			tt.test(t, s, b.newPage(t))
		})
	}
}

// site is everything the browser can reach: PullCue, and the few pages of
// GitHub's and Slack's sites that the way through setup passes.
type site struct {
	mu     sync.Mutex
	t      *testing.T
	github *fakeGitHub
	slack  *fakeSlack
	mux    *http.ServeMux
	// requested are the paths of PullCue the browser asked for.
	requested []string
}

// reset puts a new PullCue in place, with nothing set up but what d says of
// the two halves.
func (s *site) reset(t *testing.T, d Deps) {
	t.Helper()
	gh, sl := newFakeGitHub(t), newFakeSlack(t)
	gh.installations["acme"] = 12
	d.Owner, d.GitHubWeb, d.GitHubAPI, d.GitHubSpec = "acme", testWeb, gh.srv.URL, githubapp.CurrentSpec()
	d.SlackAPI, d.SlackSpec = sl.srv.URL+"/api/", slackapp.CurrentSpec()
	d.NewApp = func(appID int64, pemText string) (*githubapp.App, error) {
		key, err := config.ParsePrivateKey(pemText)
		if err != nil {
			return nil, err
		}
		return githubapp.NewApp(appID, key, gh.srv.URL, gh.srv.URL+"/graphql", gh.appNow), nil
	}
	w, _, _ := newWizard(t, d)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.t, s.github, s.slack, s.mux, s.requested = t, gh, sl, SetupMux(w), nil
}

func (s *site) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	t, mux := s.t, s.mux
	if "https://"+r.Host == testOrigin {
		s.requested = append(s.requested, r.URL.Path)
	}
	s.mu.Unlock()
	// A person clicks on GitHub's or Slack's page to come back, so the way
	// back starts on another site, which decides what cookies are sent.
	back := func(path string, q url.Values) {
		rw.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(rw, `<link rel="icon" href="data:,"><p>%s</p><main><a class="button" href="%s">Allow</a></main>`, onOtherSite, html.EscapeString(testBase+path+"?"+q.Encode()))
	}
	state := r.URL.Query().Get("state")
	switch at := "https://" + r.Host + r.URL.Path; {
	case strings.HasPrefix(at, testOrigin+"/"):
		mux.ServeHTTP(rw, r)
	case at == testWeb+"/organizations/acme/settings/apps/new" && r.Method == http.MethodPost:
		back(CreatedPath, url.Values{"code": {"code-1"}, "state": {state}})
	case at == testIcon:
		rw.Header().Set("Content-Type", "image/svg+xml")
		_, _ = rw.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"/>`))
	case at == testWeb+"/apps/pullcue-acme/installations/new":
		back(githubapp.InstalledPath, url.Values{"installation_id": {"1"}})
	case at == "https://slack.com/oauth/v2/authorize":
		back(SlackInstalledPath, url.Values{"code": {slackCode}, "state": {state}})
	case strings.HasPrefix(at, testWeb+"/"), strings.HasPrefix(at, "https://slack.com/"):
		t.Errorf("the browser asked for %s %s", r.Method, at)
		http.NotFound(rw, r)
	default:
		// Chromium calls home now and then. It gets no further than this.
		http.NotFound(rw, r)
	}
}

// asked reports whether the browser asked PullCue for a path.
func (s *site) asked(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.requested, path)
}

// wantGitHubBlock is the block of the GitHub App the stand-in creates.
func (s *site) wantGitHubBlock() string {
	return githubBlock(githubapp.CreatedApp{ID: firstApp.id, ClientID: firstApp.clientID, ClientSecret: firstApp.clientSecret,
		WebhookSecret: firstApp.webhookSecret, PEM: s.github.pem})
}

// slackAnswersCreate sets what Slack answers to creating a Slack App.
func (s *site) slackAnswersCreate(body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.slack.create = body
}

// What the tests click: a screen's own button, the link that leads on, and
// the tick box under a block of secrets.
const (
	submitButton = "main form[method=post] button[type=submit]"
	nextLink     = "main a.button"
	savedBox     = "main input[type=checkbox]"
)

// What only one screen says, for telling which one is open.
const (
	onOtherSite     = "This stands in for GitHub or Slack."
	onSignIn        = "Enter the setup token."
	onHome          = "PullCue needs a GitHub App and a Slack App."
	onGitHubInstall = "Give the GitHub App its icon"
	onGitHubBlock   = "These five lines are its credentials."
	onSlackCreate   = "1. Generate a configuration token"
	onSlackInstall  = "PullCue has used the configuration token and forgotten it."
	onSlackBlock    = "Save these now. PullCue keeps no copy."
	onSlackManual   = "2. Create the app-level token"
	onSlackChecked  = "Save this block now. PullCue has not kept the tokens."
	onManual        = "5. Make the block of secrets"
	onceSaved       = "Its secrets have been saved, and are not shown again."
)

func browserSignIn(p *page) {
	p.t.Helper()
	p.open(Path, onSignIn)
	p.fill("#token", testToken)
	p.click(submitButton)
	p.sees(onHome)
}

// browserGitHubBlock goes from the first screen of the GitHub half, by way
// of GitHub, to the new app's block.
func browserGitHubBlock(p *page) {
	p.t.Helper()
	p.open(GitHubPath, "What happens when you click")
	p.click(submitButton)
	p.sees(onOtherSite)
	p.click(nextLink)
	p.sees(onGitHubBlock)
}

// browserSlackBlock goes from the first screen of the Slack half, by way of
// Slack, to the new Slack App's block.
func browserSlackBlock(p *page) {
	p.t.Helper()
	p.open(SlackPath, onSlackCreate)
	p.fill("#config", goodConfig)
	p.click(submitButton)
	p.sees(onSlackInstall)
	p.click(nextLink)
	p.sees(onOtherSite)
	p.click(nextLink)
	p.sees(onSlackBlock)
}

// browserSaved clicks "I have saved it", which leads to the screen with next.
func browserSaved(p *page, next string) {
	p.t.Helper()
	p.click(savedBox)
	p.click(submitButton)
	p.sees(next)
}

// holds reports whether a page, as the browser showed it, held any part of
// the secrets.
func (s shownPage) holds(secrets ...string) string {
	return holdsAny(s.Text+"\n"+strings.Join(s.Values, "\n"), secrets)
}

func testBackSetupToken(t *testing.T, _ *site, p *page) {
	const mistyped = "the-setup-token-for-testt"
	p.open(Path, onSignIn)
	p.fill("#token", mistyped)
	p.rest()
	p.click(submitButton)
	p.sees("That is not the setup token.")
	if held := p.back(1).holds(mistyped); held != "" {
		t.Errorf("the box holds %q again", held)
	}
}

func testBackConfigurationToken(t *testing.T, _ *site, p *page) {
	browserSignIn(p)
	p.open(SlackPath, onSlackCreate)
	p.fill("#config", goodConfig)
	p.rest()
	p.click(submitButton)
	p.sees(onSlackInstall)
	if held := p.back(1).holds(goodConfig); held != "" {
		t.Errorf("the box holds %q again", held)
	}
}

func testBackSlackTokens(t *testing.T, _ *site, p *page) {
	browserSignIn(p)
	p.open(SlackManualPath, onSlackManual)
	p.fill("#app", goodApp)
	p.fill("#bot", goodBot)
	p.rest()
	p.click(submitButton)
	p.sees(onSlackChecked)
	if held := p.back(1).holds(goodApp, goodBot); held != "" {
		t.Errorf("a box holds %q again", held)
	}
}

// The block is the answer to the form that took the tokens, which Chromium
// never keeps, so there is no kept page to go back to.
func testSavedByHand(t *testing.T, _ *site, p *page) {
	browserSignIn(p)
	p.open(SlackManualPath, onSlackManual)
	p.fill("#app", goodApp)
	p.fill("#bot", goodBot)
	p.click(submitButton)
	p.sees(onSlackChecked)
	p.click(submitButton)
	p.rest()
	var ticked bool
	if p.eval(element(savedBox)+".checkValidity()", &ticked); ticked {
		t.Error("the button does not need the tick")
	}
	p.sees(onSlackChecked)
	browserSaved(p, "Its secrets were marked as saved.")
}

func testBackGitHubBlock(t *testing.T, s *site, p *page) {
	browserSignIn(p)
	browserGitHubBlock(p)
	p.rest()
	browserSaved(p, onGitHubInstall)
	if held := p.back(1).holds(firstApp.secrets(s.github.pem)...); held != "" {
		t.Errorf("the page the browser kept still holds %q", held)
	}
	p.sees(onceSaved)
}

func testBackSlackBlock(t *testing.T, _ *site, p *page) {
	browserSignIn(p)
	browserSlackBlock(p)
	// Until the block is saved, Back shows it again, from PullCue.
	p.rest()
	p.open(Path, onHome)
	if held := p.back(1).holds(goodBot, goodApp); held != "" {
		t.Errorf("the page the browser kept still holds %q", held)
	}
	p.sees(onSlackBlock)

	// "I have saved it" leads to the address it is on, and Chromium keeps no
	// page that gives way to one at its own address. So the page left here is
	// the one to go back to, and the block is saved on another.
	p.rest()
	p.open(Path, onHome)
	p.open(SlackSecretsPath, onSlackBlock)
	browserSaved(p, onceSaved)
	if held := p.back(3).holds(goodBot, goodApp); held != "" {
		t.Errorf("the page the browser kept still holds %q", held)
	}
	p.sees(onceSaved)
}

func testCopy(t *testing.T, s *site, p *page) {
	check := func(id, want string) {
		t.Helper()
		button := "button[data-copy=" + id + "]"
		p.click(button)
		p.until(element(button) + `.textContent === "Copied"`)
		if got := p.clipboard(); got != want {
			t.Errorf("%s: copied %q, want %q", id, got, want)
		}
	}
	browserSignIn(p)
	browserGitHubBlock(p)
	check("pullcue-github-secrets", s.wantGitHubBlock())
	p.open(InstallPath, onGitHubInstall)
	check("badge-color", "#1F1B2D")
	browserSlackBlock(p)
	check("pullcue-slack-secrets", slackBlock(goodBot, goodApp))
	// A command is copied from an element that is not a box.
	p.open(ManualPath, onManual)
	p.click("label[for=tab-write]")
	check("encode-macos", "base64 -i key.pem")
}

// A block's Download link, and the generator's.
const (
	blockDownload     = "main a[download]"
	generatorDownload = "a[data-generate]"
)

// checkDownload clicks Download, which must lead to an address of the scheme
// and save the block under its name.
func checkDownload(t *testing.T, p *page, link, scheme, name, want string) {
	t.Helper()
	if at := p.address(link); !strings.HasPrefix(at, scheme) {
		t.Errorf("Download leads to %q, want a %s address", at, scheme)
	}
	if got := p.download(link, name); got != want {
		t.Errorf("%s was saved as\n%s\nwant\n%s", name, got, want)
	}
}

// With the script, Download leads to a blob: address, since Safari on an
// iPhone does not save a file from a data: address.
func testDownload(t *testing.T, s *site, p *page) { downloadBlocks(t, s, p, "blob:") }

func testDownloadWithoutScript(t *testing.T, s *site, p *page) {
	p.do("Emulation.setScriptExecutionDisabled", map[string]any{"value": true})
	downloadBlocks(t, s, p, "data:")
}

func downloadBlocks(t *testing.T, s *site, p *page, scheme string) {
	t.Helper()
	browserSignIn(p)
	browserGitHubBlock(p)
	checkDownload(t, p, blockDownload, scheme, githubBlockFile, s.wantGitHubBlock())
	browserSlackBlock(p)
	checkDownload(t, p, blockDownload, scheme, slackBlockFile, slackBlock(goodBot, goodApp))
}

func testDownloadAfterBack(t *testing.T, s *site, p *page) {
	browserSignIn(p)
	// The page of an unsaved block is loaded again.
	browserSlackBlock(p)
	p.rest()
	p.open(Path, onHome)
	p.back(1)
	p.sees(onSlackBlock)
	checkDownload(t, p, blockDownload, "blob:", slackBlockFile, slackBlock(goodBot, goodApp))

	// The generator's page is shown as it was left.
	p.open(ManualPath, onManual)
	app := typedApp
	app.PEM = s.github.pem
	fillGenerator(p, "1234567", app.ClientID, app.ClientSecret, app.PEM, app.WebhookSecret)
	p.rest()
	p.open(Path, onHome)
	p.back(1)
	checkDownload(t, p, generatorDownload, "blob:", githubBlockFile, githubBlock(app))
}

func testBlockAddressEnds(t *testing.T, s *site, p *page) {
	browserSignIn(p)
	browserSlackBlock(p)
	left := p.address(blockDownload)
	p.rest()
	p.open(Path, onHome)
	if p.opens(left) {
		t.Error("a block opens at its address after its page was left")
	}

	// The generator's block changes, and then lacks a value.
	p.open(ManualPath, onManual)
	fillGenerator(p, "1234567", typedApp.ClientID, typedApp.ClientSecret, s.github.pem, typedApp.WebhookSecret)
	first := p.address(generatorDownload)
	p.fill("#PULLCUE_GITHUB_APP_ID", "12345678")
	second := p.address(generatorDownload)
	p.fill("#PULLCUE_GITHUB_APP_ID", "")
	if at := p.address(generatorDownload); at != "" {
		t.Errorf("Download leads to %q with a box empty", at)
	}
	p.rest()
	for _, old := range []string{first, second} {
		if p.opens(old) {
			t.Errorf("the generator's block opens at %s after a box changed", old)
		}
	}
}

func testShow(t *testing.T, _ *site, p *page) {
	browserSignIn(p)
	for _, tt := range []struct{ path, on, box string }{
		{SlackPath, onSlackCreate, "config"},
		{SlackManualPath, onSlackManual, "app"},
		{SlackManualPath, onSlackManual, "bot"},
		{ManualPath, onManual, "PULLCUE_GITHUB_CLIENT_SECRET"},
		{ManualPath, onManual, "PULLCUE_GITHUB_WEBHOOK_SECRET"},
	} {
		p.open(tt.path, tt.on)
		p.fill("#"+tt.box, "typed")
		button := "button[data-show=" + tt.box + "]"
		for _, want := range []string{"password Show typed", "text Hide typed", "password Show typed"} {
			var got string
			p.eval("["+element("#"+tt.box)+".type, "+element(button)+".textContent, "+element("#"+tt.box)+`.value].join(" ")`, &got)
			if got != want {
				t.Errorf("%s: the box and its button are %q, want %q", tt.box, got, want)
			}
			p.click(button)
		}
	}
}

func testPrefixWarnings(t *testing.T, _ *site, p *page) {
	browserSignIn(p)
	for _, tt := range []struct{ path, on, box, right, wrong string }{
		{SlackPath, onSlackCreate, "config", goodConfig, goodBot},
		{SlackManualPath, onSlackManual, "app", goodApp, goodBot},
		{SlackManualPath, onSlackManual, "bot", goodBot, goodApp},
	} {
		p.open(tt.path, tt.on)
		warning := "#" + tt.box + " ~ .prefix"
		if p.visible(warning) {
			t.Errorf("%s: an empty box has a warning", tt.box)
		}
		p.fill("#"+tt.box, tt.wrong)
		if !p.visible(warning) {
			t.Errorf("%s: no warning for %s", tt.box, tt.wrong)
		}
		p.fill("#"+tt.box, " "+tt.right)
		if p.visible(warning) {
			t.Errorf("%s: a warning for %s", tt.box, tt.right)
		}
	}
	// The browser sends the form in spite of a warning.
	p.open(SlackPath, onSlackCreate)
	p.fill("#config", goodBot)
	p.click(submitButton)
	p.sees("This token belongs to a Slack App that already exists.")
}

// The values typed in the generator's boxes, all but the key, which is a
// file.
var typedApp = githubapp.CreatedApp{ID: 1234567, ClientID: "Iv23liAbCdEf0123",
	ClientSecret: "0123456789abcdef0123456789abcdef01234567", WebhookSecret: strings.Repeat("0123456789abcdef", 4)}

// fillGenerator fills the five boxes, the key's with a file that holds key.
func fillGenerator(p *page, appID, clientID, clientSecret, key, webhookSecret string) {
	p.t.Helper()
	p.fill("#PULLCUE_GITHUB_APP_ID", appID)
	p.fill("#PULLCUE_GITHUB_CLIENT_ID", clientID)
	p.fill("#PULLCUE_GITHUB_CLIENT_SECRET", clientSecret)
	file := filepath.Join(p.b.dir, "key.pem")
	p.must(os.WriteFile(file, []byte(key), 0o600))
	p.choose("#PULLCUE_GITHUB_PRIVATE_KEY", file)
	p.fill("#PULLCUE_GITHUB_WEBHOOK_SECRET", webhookSecret)
	// The browser reads the file in its own time.
	p.until(element(generatorDownload) + `.hasAttribute("href")`)
}

func testGenerator(t *testing.T, s *site, p *page) {
	browserSignIn(p)
	p.open(ManualPath, onManual)
	if !p.visible("#panel-generate") || p.visible("#panel-write") {
		t.Error("the screen does not open on the generator alone")
	}
	var offered bool
	if p.eval(element(generatorDownload)+`.hasAttribute("href")`, &offered); offered {
		t.Error("Download works with every box empty")
	}
	app := typedApp
	app.PEM = s.github.pem
	fillGenerator(p, " 1234567 ", app.ClientID+" ", " "+app.ClientSecret, app.PEM, app.WebhookSecret+" ")
	for _, name := range githubNames {
		if !p.visible("#"+name+"-ok") || p.visible("#"+name+"-warn") {
			t.Errorf("%s: no tick, or a warning, for a good value", name)
		}
	}
	checkDownload(t, p, generatorDownload, "blob:", githubBlockFile, githubBlock(app))

	p.click("label[for=tab-write]")
	if p.visible("#panel-generate") || !p.visible("#panel-write") {
		t.Error("the other tab does not show its own panel alone")
	}
}

// The webhook secret is made in the browser, when its button is clicked and
// once for each time the page is loaded, and is the one the block gets. A page
// loaded again has none until the button is clicked again.
func testMakeSecret(t *testing.T, _ *site, p *page) {
	const makeSecret = "button[data-make-secret]"
	browserSignIn(p)
	made := map[string]bool{}
	for range 2 {
		p.open(ManualPath, onManual)
		if !p.visible(makeSecret) || p.visible("#webhook-secret-made") || p.visible("#secret-command") {
			t.Error("the screen does not open with the button alone")
		}
		var box, shown string
		if p.eval(element("#PULLCUE_GITHUB_WEBHOOK_SECRET")+".value", &box); box != "" {
			t.Error("the box is filled in before the button is clicked")
		}
		p.click(makeSecret)
		p.eval(element("#webhook-secret")+".textContent", &shown)
		p.eval(element("#PULLCUE_GITHUB_WEBHOOK_SECRET")+".value", &box)
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(shown) || box != shown || made[shown] {
			t.Errorf("shown %q, and the box has %q", shown, box)
		}
		made[shown] = true
		if p.visible(makeSecret) || !p.visible("#webhook-secret") || !p.visible("button[data-copy=webhook-secret]") || !p.visible("#PULLCUE_GITHUB_WEBHOOK_SECRET-ok") {
			t.Error("the button is still there, or the secret, its Copy button or its tick is not")
		}
	}
}

func testByHand(t *testing.T, s *site, p *page) {
	browserSignIn(p)
	p.open(ManualPath, onManual)
	app := typedApp
	app.PEM = s.github.pem
	fillGenerator(p, "1234567", app.ClientID, app.ClientSecret, app.PEM, app.WebhookSecret)
	p.click(savedBox)
	p.click(submitButton)
	p.sees("Created, not checked")
	// What was typed is still there for someone who goes back for the file.
	p.back(1)
	checkDownload(t, p, generatorDownload, "blob:", githubBlockFile, githubBlock(app))
}

func testGeneratorWarnings(t *testing.T, _ *site, p *page) {
	browserSignIn(p)
	p.open(ManualPath, onManual)
	for _, name := range githubNames {
		if p.visible("#" + name + "-warn") {
			t.Errorf("%s: an empty box has a warning", name)
		}
	}
	// Each is close to a good value. Download is offered all the same.
	fillGenerator(p, "1234567a", "1234567", typedApp.ClientSecret[1:], "ssh-rsa AAAA", typedApp.WebhookSecret[1:])
	for _, name := range githubNames {
		if p.visible("#"+name+"-ok") || !p.visible("#"+name+"-warn") {
			t.Errorf("%s: a tick, or no warning, for a bad value", name)
		}
	}
}

func testDisclosure(t *testing.T, s *site, p *page) {
	browserSignIn(p)
	p.open(SlackManualPath, onSlackManual)
	for _, name := range []string{"slack-app-token.png", "slack-bot-token.png"} {
		picture := `img[src$="` + name + `"]`
		if p.visible(picture) || s.asked(AssetsPath+name) {
			t.Errorf("%s is shown or loaded before its disclosure is opened", name)
		}
		p.click("details:has(" + picture + ") summary")
		p.until(element(picture) + ".naturalWidth > 0")
		if !p.visible(picture) {
			t.Errorf("%s is not shown in its open disclosure", name)
		}
	}
}

func testHelpLink(t *testing.T, _ *site, p *page) {
	browserSignIn(p)
	p.open(HelpPath+"#not-saved", "Nothing here is beyond repair.")
	if !p.visible("#not-saved") {
		t.Error("the question the address names is closed")
	}
	if p.visible("#start-over") {
		t.Error("another question is open")
	}
}

func testEveryPage(t *testing.T, s *site, p *page) { everyPage(t, s, p, true) }

func testEveryPageWithoutScript(t *testing.T, s *site, p *page) {
	p.do("Emulation.setScriptExecutionDisabled", map[string]any{"value": true})
	everyPage(t, s, p, false)
}

// everyPage goes through setup from signing in to both apps set up, clicking
// as a person does, on a window as narrow as a small phone's. On each screen
// nothing may be wider than the window, and what needs the script shows only
// when there is one. That no screen makes the browser complain, as it does of
// a breach of the content security policy, is checked of every test.
func everyPage(t *testing.T, s *site, p *page, script bool) {
	// Variables that are set and wrong make the cards say the most, and the
	// first screens warn of the apps that exist. The data store opens the
	// second time it is tried, and its name has no place to break.
	const storeFile = "the file /var/lib/a-directory-with-a-name-wider-than-the-window-of-a-small-phone/pullcue.db"
	storeErr := errors.New("opening the store: permission denied")
	tries := 0
	s.reset(t, Deps{
		Store: Store{Name: storeFile, InFile: true, Err: storeErr, Open: func(context.Context) (Progress, error) {
			if tries++; tries > 1 {
				return &fakeProgress{}, nil
			}
			return nil, storeErr
		}},
		GitHub: Half{Names: githubNames, Invalid: []string{"PULLCUE_GITHUB_WEBHOOK_SECRET and PULLCUE_GITHUB_WEBHOOK_SECRET_FILE are both set"}},
		Slack:  Half{Names: slackNames, Invalid: []string{"PULLCUE_SLACK_BOT_TOKEN and PULLCUE_SLACK_BOT_TOKEN_FILE are both set"}},
	})
	p.do("Emulation.setDeviceMetricsOverride", map[string]any{"width": 320, "height": 640, "deviceScaleFactor": 1, "mobile": false})

	sees := func(text string) {
		t.Helper()
		p.sees(text)
		if wide := p.tooWide(); wide != "" {
			t.Errorf("the screen with %q is wider than a phone's window:\n%s", text, wide)
		}
		var shown, hidden int
		p.eval(`Array.from(document.querySelectorAll("[data-needs-script]")).filter((el) => !el.hidden).length`, &shown)
		p.eval(`document.querySelectorAll("[data-needs-script][hidden]").length`, &hidden)
		if script && hidden > 0 || !script && shown > 0 {
			t.Errorf("the screen with %q, script %v: of what needs the script, %d shown and %d hidden", text, script, shown, hidden)
		}
	}
	open := func(path, text string) {
		t.Helper()
		p.open(path, text)
		sees(text)
	}
	click := func(selector, text string) {
		t.Helper()
		p.click(selector)
		sees(text)
	}

	open(Path, onSignIn)
	p.fill("#token", "wrong")
	click(submitButton, "That is not the setup token.")
	p.fill("#token", testToken)
	click(submitButton, onHome)
	p.sees("Cannot be opened")
	open(Path, "PullCue opened its data store, "+storeFile+", and can write to it.")

	open(ManualPath, onManual)
	if p.visible("#secret-command") == script || p.visible("button[data-make-secret]") != script {
		t.Errorf("script %v, and the ways to a webhook secret are the other way round", script)
	}
	if p.visible("#panel-write") == script {
		t.Errorf("script %v, and the lines to write by hand are the other way round", script)
	}
	if script {
		click("button[data-make-secret]", "Step 5 already has it.")
	}
	open(GitHubPath, "Several organisations in an enterprise")
	click(`a[href="/setup/github/manual?kind=enterprise"]`, "The steps then appear here.")
	p.fill("#name", "an-enterprise-with-a-long-name")
	click(`form[action="/setup/github/manual"] button`, "Open GitHub's registration form")
	open(HelpPath, "Nothing here is beyond repair.")
	p.click("details.question summary")
	if !p.visible("#wrong-values") {
		t.Error("a question of the help screen does not open")
	}
	open(GitHubPath, "A GitHub App already exists")
	p.click(submitButton)
	p.sees(onOtherSite)
	click(nextLink, onGitHubBlock)
	p.click(savedBox)
	click(submitButton, onGitHubInstall)
	open(SecretsPath, onceSaved)
	click(nextLink, onGitHubInstall)
	p.click(`main a[href^="https://github.example/apps/"][href$="/installations/new"]`)
	p.sees(onOtherSite)
	click(nextLink, "You chose all repositories")
	click(nextLink, "What is left: add the GitHub App's secrets")
	// The longest name GitHub allows an account.
	otherAccount := strings.Repeat("w", 39)
	// PullCue has used GitHub's answer that the app is private since the home was
	// drawn, so its clock moves on.
	s.github.set(func() {
		s.github.publicStatus, s.github.ahead = http.StatusOK, privateFor
		s.github.installations[otherAccount], s.github.ids = 3, map[string]int{otherAccount: 66}
	})
	open(Path, "It has no need to be public, and should be private.")
	sees("but it is installed on " + otherAccount)
	open(InstallationsPath, "but it is installed on "+otherAccount)
	s.github.set(func() {
		s.github.publicStatus, s.github.ahead = 0, 0
		delete(s.github.installations, otherAccount)
	})

	open(SlackManualPath, onSlackManual)
	p.fill("#app", goodApp)
	p.fill("#bot", "xoxb-cut-short")
	click(submitButton, "The tokens did not pass")
	p.fill("#app", goodApp)
	p.fill("#bot", goodBot)
	click(submitButton, onSlackChecked)

	open(SlackPath, "A Slack App already exists")
	s.slackAnswersCreate(`{"ok":false,"error":"this_workspace_lets_nobody_create_a_slack_app"}`)
	p.fill("#config", goodConfig)
	click(submitButton, "The Slack App was not created")
	s.slackAnswersCreate(createAnswer("A1", goodApp))
	p.fill("#config", goodConfig)
	click(submitButton, onSlackInstall)
	open(SlackInstalledPath+"?error=access_denied", "This return from Slack cannot be used")
	open(SlackInstallPath, onSlackInstall)
	p.click(nextLink)
	p.sees(onOtherSite)
	click(nextLink, onSlackBlock)
	p.click(savedBox)
	click(submitButton, onceSaved)
	click(nextLink, "Created and installed")

	// What a home remembers from before a restart, with each mark a card can
	// have, and then the secrets of other apps.
	before := records.SetupProgress{GitHubApp: gitHubApp(appSaved, appInstalled), SlackApp: slackApp(slackInstalled(records.SetupTokensPassed))}
	s.reset(t, Deps{Store: holding(t, before).store()})
	open(Path, "Created here on 18 December 2026")
	p.sees("Installed, secrets not saved")
	s.reset(t, Deps{Store: holding(t, records.SetupProgress{GitHubApp: gitHubApp(), SlackCheck: slackByHand(twentieth)}).store()})
	open(Path, "Created, secrets not saved")
	p.sees("Checked on 18 December 2026")
	other, otherSlack := accepted(inst("acme", 1)), slackAccepted()
	otherSlack.AppID = "A9"
	s.reset(t, Deps{Store: holding(t, before).store(), GitHub: allGitHub, GitHubCheck: other, Slack: allSlack, SlackCheck: otherSlack})
	open(Path, "another GitHub App than the one created here")
	p.sees("another Slack App than the one created here")
}
