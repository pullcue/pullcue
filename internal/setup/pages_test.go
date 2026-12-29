// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"bytes"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/assets"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/legal"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// Every HTML file in pages/ but the layout and the partials is a screen,
// and every screen has its file.
func TestScreenFiles(t *testing.T) {
	files, err := fs.Glob(pageFS, "pages/*.html")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		name := strings.TrimSuffix(path.Base(f), ".html")
		if name != "layout" && name != "partials" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	want := slices.Sorted(slices.Values(screens))
	if !slices.Equal(names, want) {
		t.Errorf("pages/ holds the screens %q, and screens lists %q", names, want)
	}
}

// draw draws a screen as an answer would, and fails the test if it cannot.
func draw(t *testing.T, s screen) string {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := writePage(rec, http.StatusOK, s); err != nil {
		t.Fatalf("%s with %+v: %v", s.file, s.data, err)
	}
	return rec.Body.String()
}

// Every screen is drawn with data for each of its cases, with the assets and
// without them, so that a mistake in a template fails here and not in a
// request.
func TestScreensDraw(t *testing.T) {
	installs := installLines(testWeb, []githubapp.InstallationCheck{inst("acme", 12), inst("octo", 1)})
	creates := []*createScreen{
		{Owner: "acme", AppName: "PullCue acme", OwnerPage: accountLink(testWeb, "acme"), FormURL: testWeb + "/organizations/acme/settings/apps/new?state=s", Manifest: `{"name":"PullCue acme"}`},
		{NoCreate: "Set PULLCUE_GITHUB_OWNER."},
		{Owner: "acme", AppName: "PullCue acme", Personal: true, OwnerPage: accountLink(testWeb, "acme"), FormURL: testWeb + "/settings/apps/new?state=s", Manifest: "{}",
			Exists: &existingApp{Name: "PullCue acme", Settings: testWeb + "/settings/apps/pullcue-acme"}},
		{Owner: "acme", AppName: "PullCue acme", NoCreate: "GitHub could not be asked.", Exists: &existingApp{}},
	}
	// An app whose address GitHub did not give: its name is a pill with no
	// link.
	noAddress := &link{Text: "pullcue-acme"}
	app := &link{URL: testWeb + "/apps/pullcue-acme", Text: "PullCue acme", Away: true}
	secretScreens := []secretsScreen{
		{Store: howToStore},
		{App: app, Block: newBlock("PULLCUE_GITHUB_APP_ID=1\n", githubBlockFile), Store: howToStore},
		{App: noAddress, Block: newBlock("PULLCUE_GITHUB_APP_ID=1\n", githubBlockFile), Store: howToStore},
		{App: app, Saved: true, Store: howToStore},
		{App: app, Saved: true, Expired: true, Store: howToStore},
		{App: app, Expired: true, Store: howToStore},
	}
	installScreens := []installScreen{
		{},
		{App: app, Settings: testWeb + "/organizations/acme/settings/apps/pullcue-acme", Icon: testIcon, InstallURL: testWeb + "/apps/pullcue-acme/installations/new", Check: InstallationsPath},
		{App: noAddress, InstallURL: testWeb + "/apps/pullcue-acme/installations/new", Check: InstallationsPath},
	}
	installed := installedScreen{Store: howToStore, Trouble: troubleshooting, Back: InstallPath, Reload: InstallationsPath}
	withApp := func(p installedScreen) installedScreen { p.App = app; return p }
	listed := withApp(installed)
	listed.Installs = []installation{
		{Line: installs[0], Shown: []string{"acme/one"}, More: []string{"acme/two"}, MoreText: "1 more...", Beyond: "and 10 more", Selection: "all", Change: testWeb + "/organizations/acme/settings/installations/1"},
		{Line: installs[1], Shown: []string{"octo/one"}, Selection: "selected"},
		{Line: installLine{Account: link{URL: testWeb + "/globex", Text: testWeb + "/globex", Away: true}, Rest: ", suspended."}},
		{Line: installs[0], Beyond: "and 5 more", Selection: "other"},
	}
	listed.Retry = true
	notInstalled, problem, unchecked := withApp(installed), withApp(installed), installed
	notInstalled.NotInstalled = true
	foreign := notInstalled
	foreign.Elsewhere = &elsewhere{Owner: "acme", Settings: testWeb + "/organizations/acme/settings/apps/pullcue",
		Accounts: []elsewhereAccount{{Login: "stranger", Page: testWeb + "/settings/installations/8"}}}
	problem.Problem, problem.Retry = "GitHub could not list the new GitHub App's installations.", true
	unchecked.Unchecked = true
	installedScreens := []screen{
		{file: "github-installed", data: listed, face: true},
		{file: "github-installed", data: notInstalled},
		{file: "github-installed", data: foreign},
		{file: "github-installed", data: problem},
		{file: "github-installed", data: installedScreen{Deleted: "PullCue acme"}},
		{file: "github-installed", data: unchecked},
		{file: "github-installed", data: withApp(unchecked)},
	}
	pill := &link{URL: testWeb + "/apps/pullcue-acme", Text: "PullCue acme", Away: true}
	cards := []card{
		{Title: "GitHub App", Look: "empty", Label: "Not set up", Line: "Create the GitHub App here, then install it.", Button: &link{URL: GitHubPath, Text: "Set up the GitHub App"}},
		{Title: "GitHub App", Look: "empty", Label: "Not set up", Deleted: "PullCue acme", Button: &link{URL: GitHubPath, Text: "Set up the GitHub App"}},
		{Title: "GitHub App", Look: "progress", Label: "In progress", App: pill, Left: "install it.", Stored: []string{"A reason."}, Button: &link{URL: GitHubPath, Text: "Continue"}},
		{Title: "GitHub App", Look: "done", Label: "Created and installed", App: pill, Installs: installs,
			Left: "add its secrets to PullCue, then restart it.", LeftLink: &howToStore, StartAgain: GitHubPath},
		{Title: "GitHub App", Look: "done", Label: "Working", App: &link{Text: "pullcue-acme"}, Found: []string{"Proven later."}, StartAgain: GitHubPath},
		{Title: "GitHub App", Look: "wrong", Label: "Wrong", Reasons: []string{"A reason."}, Found: []string{"Found."}, Button: &link{URL: GitHubPath, Text: "Start again"}},
		{Title: "GitHub App", Look: "unchecked", Label: "Installed, not checked", Line: "A line.", Left: "store it.", LeftLink: &howToStore, StartAgain: GitHubPath},
		{Title: "Slack App", Look: "done", Label: "Working", Connected: &connection{Workspace: "Example", Kind: "workspace", Bot: &link{Text: "PullCue"}}, StartAgain: SlackPath},
		{Title: "Slack App", Look: "done", Label: "Working", Connected: &connection{}, StartAgain: SlackPath},
		{Title: "Slack App", Look: "done", Label: "Working", Connected: &connection{}, StartAgain: SlackPath,
			Other: &otherApp{Kind: "Slack App", On: "18 December 2026", App: link{URL: slackSettingsURL("A1"), Text: "PullCue", Away: true}, Service: "Slack"}},
		{Title: "GitHub App", Look: "unchecked", Label: "Created here on 18 December 2026", App: pill, Installs: installs, Note: "A note.", NoteLink: &howToStore,
			Kept: []string{"One line.", "Another."}, Left: "add it.", LeftLink: &howToStore, StartAgain: GitHubPath},
		{Title: "Slack App", Look: "progress", Label: "In progress", Note: "A note.", Left: "save its secrets.", Button: &link{URL: SlackSecretsPath, Text: "Continue"}},
		{Title: "Slack App", Look: "unchecked", Label: "Installed, not checked", Note: "A note.", NoteLink: &link{URL: SlackManualPath, Text: "A link"}, Left: "store it.", LeftLink: &howToStore, StartAgain: SlackPath},
		{Title: "Slack App", Look: "done", Label: "Checked", Connected: &connection{Workspace: "Acme Grid", Kind: "organisation"},
			Left: "add its secrets to PullCue, then restart it.", LeftLink: &howToStore, Stored: []string{"A reason."}, StartAgain: SlackPath},
	}
	slackPill := &link{URL: slackSettingsURL("A1"), Text: "PullCue", Away: true}
	slackBlockShown := newBlock("PULLCUE_SLACK_BOT_TOKEN=x\nPULLCUE_SLACK_APP_TOKEN=y\n", slackBlockFile)

	createApp := link{URL: "https://api.slack.com/apps?new_app=1", Text: "Create the Slack App for one workspace", Away: true}
	createForOrg := link{URL: "https://api.slack.com/apps?new_app=1&org=1", Text: "Create the Slack App for an organisation", Away: true}

	cases := []screen{
		{file: "signin", data: signInForm{}},
		{file: "signin", data: signInForm{Refused: true}},
		{file: "message", data: message{Title: "A title"}},
		{file: "message", data: message{Title: "A title", Lines: []string{"A line."},
			Links: []link{{URL: testWeb, Text: "Away", Away: true}, {URL: Path, Text: "Home"}}}},
		{file: "home", data: home{Cards: cards, Leave: howToLeave, Guide: installGuide}},
		{file: "home", data: home{}},
		{file: "home", data: home{Cards: cards, Leave: howToLeave, Guide: installGuide, Trouble: troubleshooting, Public: []githubapp.PublicWarning{
			{Danger: "A danger.", Why: "Why.", Fix: "A fix.", SettingsURL: testWeb + "/organizations/acme/settings/apps/pullcue-acme"},
			{Danger: "Another.", Why: "Why.", Fix: "A fix."}}}},
		{file: "slack-tokens", data: tokensScreen{CreateApp: createApp, CreateForOrg: createForOrg, Grid: slackGrid}},
		{file: "slack-tokens", data: tokensScreen{CreateApp: createApp, CreateForOrg: createForOrg, Grid: slackGrid, Reasons: []string{"A reason.", "Another."}}},
		{file: "slack-tokens", data: tokensScreen{}},
		{file: "slack-secrets", data: slackSecretsScreen{Connected: connection{Workspace: "Example", Kind: "workspace", Bot: &link{Text: "PullCue"}},
			Block: slackBlockShown, Settings: slackAppsURL, Store: howToStore}, trail: slackManualTrail, face: true},
		{file: "slack-secrets", data: slackSecretsScreen{Block: slackBlockShown, Store: howToStore}, face: true},
		{file: "slack-create", data: slackCreateScreen{}, trail: slackTrail, step: "Step 1 of 3"},
		{file: "slack-create", data: slackCreateScreen{NotHTTPS: "http://localhost:8080"}},
		{file: "slack-create", data: slackCreateScreen{Reason: "A reason.", OrgLevel: true}},
		{file: "slack-create", data: slackCreateScreen{Reason: "A reason.", Settings: slackSettingsURL("A1")}},
		{file: "slack-install", data: slackInstallScreen{}, trail: slackTrail, step: "Step 2 of 3"},
		{file: "slack-install", data: slackInstallScreen{App: slackPill, Workspace: "example", InstallURL: "https://slack.com/oauth/v2/authorize?state=s"}},
		{file: "slack-install", data: slackInstallScreen{App: slackPill, InstallURL: "https://slack.com/oauth/v2/authorize?state=s"}},
		{file: "slack-install", data: slackInstallScreen{App: slackPill, Workspace: "example"}},
		{file: "slack-install", data: slackInstallScreen{App: slackPill, Workspace: "example", OrgLevel: true, InstallURL: "https://slack.com/oauth/v2/authorize?state=s"}},
		{file: "slack-install", data: slackInstallScreen{App: slackPill, Workspace: "example", OrgLevel: true}},
		slackOnOneWorkspace,
		{file: "slack-install", data: slackInstallScreen{App: slackPill, Workspace: "example", Installed: true}},
		{file: "slack-create", data: slackCreateScreen{Exists: &existingSlackApp{}}},
		{file: "slack-create", data: slackCreateScreen{NotHTTPS: "http://localhost:8080", Exists: &existingSlackApp{}}},
		{file: "slack-create", data: slackCreateScreen{Reason: "A reason.", Exists: &existingSlackApp{Settings: slackSettingsURL("A1")}}},
		{file: "slack-install", data: slackInstallScreen{App: slackPill, Workspace: "example", Installed: true, Saved: true}},
		{file: "slack-save", data: slackSaveScreen{Store: howToStore}, trail: slackTrail, step: "Step 3 of 3"},
		{file: "slack-save", data: slackSaveScreen{App: slackPill, Store: howToStore}},
		{file: "slack-save", data: slackSaveScreen{App: slackPill, Installed: true, Connected: &connection{Workspace: "Example", Kind: "workspace", Bot: &link{Text: "PullCue"}}, Block: slackBlockShown, Store: howToStore}, face: true},
		{file: "slack-save", data: slackSaveScreen{App: slackPill, Installed: true, Connected: &connection{}, Block: slackBlockShown, Store: howToStore}},
		{file: "slack-save", data: slackSaveScreen{App: slackPill, Installed: true, Trouble: &tokenTrouble{Reasons: []string{"A reason.", "Another."}, Found: true}, Block: slackBlockShown, Store: howToStore}},
		{file: "slack-save", data: slackSaveScreen{App: slackPill, Installed: true, Trouble: &tokenTrouble{Reasons: []string{"A reason."}, Unchecked: true}, Block: slackBlockShown, Store: howToStore}},
		{file: "slack-save", data: slackSaveScreen{App: slackPill, Installed: true, Saved: true, Trouble: &tokenTrouble{Reasons: []string{"A reason."}, Unchecked: true}, Store: howToStore}},
		{file: "slack-save", data: slackSaveScreen{App: slackPill, Installed: true, Saved: true, Store: howToStore}, face: true},
		{file: "slack-save", data: slackSaveScreen{App: slackPill, Installed: true, Store: howToStore}},
		{file: "slack-save", data: slackSaveScreen{App: slackPill, OrgLevel: true, Installed: true, Connected: &connection{Workspace: "Acme Grid", Kind: kindOrganization}, NoIcon: true, Block: slackBlockShown, Store: howToStore}, face: true},
	}
	for _, c := range creates {
		cases = append(cases, screen{file: "github-create", data: c})
	}
	for _, p := range secretScreens {
		cases = append(cases, screen{file: "github-secrets", data: p})
	}
	for _, p := range installScreens {
		cases = append(cases, screen{file: "github-install", data: p})
	}
	cases = append(cases, installedScreens...)
	for _, p := range []manualScreen{
		{Kind: githubapp.Organization, Name: "acme", AppName: "PullCue acme", FormURL: testWeb + "/organizations/acme/settings/apps/new?name=PullCue+acme", File: githubBlockFile, Store: howToStore},
		{Kind: githubapp.Enterprise, Name: "acme-ent", AppName: "PullCue acme-ent", FormURL: testWeb + "/enterprises/acme-ent/settings/apps/new", File: githubBlockFile, Store: howToStore},
		{Kind: githubapp.Enterprise, Name: "acme-ent", AppName: "PullCue acme-ent", FormURL: testWeb + "/enterprises/acme-ent/settings/apps/new", Enterprises: testWeb + "/enterprises/", NoEnterprise: testWeb + "/enterprises/acme-ent", File: githubBlockFile, Store: howToStore},
		{Kind: githubapp.Enterprise, NoName: true, Enterprises: testWeb + "/enterprises/", NoForm: "There is no link to GitHub's form.", File: githubBlockFile, Store: howToStore},
		{Kind: "user", Name: "", NoForm: "There is no link to GitHub's form.", File: githubBlockFile, Store: howToStore},
	} {
		cases = append(cases, screen{file: "github-manual", data: p, trail: manualTrail})
	}
	for _, p := range []helpScreen{
		{Homepage: githubapp.Homepage, Callback: testBase + "/github/connect", Setup: testBase + "/github/installed", Webhook: testBase + "/github/webhook",
			BaseURL: testBase, Repository: []string{"Read-only: Checks"}, Organization: []string{"Read-only: Members"}, Events: "Check run", Guide: troubleshooting},
		{Settings: testWeb + "/organizations/acme/settings/apps/pullcue-acme", BaseURL: testBase,
			Repository: []string{"Read-only: Checks", "Read and write: Issues"}, Guide: troubleshooting},
		{},
	} {
		cases = append(cases, screen{file: "github-help", data: p, trail: helpTrail})
	}
	drawn := map[string]bool{}
	for _, s := range cases {
		drawn[s.file] = true
		for _, bare := range []bool{false, true} {
			s.bare = bare
			body := draw(t, s)
			if !strings.HasPrefix(body, "<!DOCTYPE html>") || !strings.Contains(body, "</html>") || !strings.Contains(body, " - PullCue</title>") {
				t.Errorf("%s is not a whole page:\n%s", s.file, body)
			}
			if favicon := strings.Contains(body, `<link rel="icon" href="/setup/assets/favicon.svg"`); favicon == bare {
				t.Errorf("%s, bare %v: favicon shown %v", s.file, bare, favicon)
			}
			if logo := strings.Contains(body, `<img src="/setup/assets/icon.svg"`); logo != (!bare && !s.face) {
				t.Errorf("%s, bare %v, face %v: logo shown %v", s.file, bare, s.face, logo)
			}
			if face := strings.Contains(body, `<div class="mark done face" aria-hidden="true">&#9786;&#xFE0E;</div>`); face != s.face {
				t.Errorf("%s, face %v: face shown %v", s.file, s.face, face)
			}
			if !strings.Contains(body, "<footer>"+string(legal.HTML)+"</footer>") {
				t.Errorf("%s, bare %v: does not end with the legal line", s.file, bare)
			}
			checkScriptUse(t, s.file, body, !bare)
			checkLinks(t, s.file, body)
			checkAppNames(t, s.file, body)
		}
	}
	for _, name := range screens {
		if !drawn[name] {
			t.Errorf("the screen %s is not drawn by this test", name)
		}
	}
	for _, s := range []screen{{file: "github-secrets", data: secretScreens[2]}, {file: "github-install", data: installScreens[2]}} {
		if body := draw(t, s); !strings.Contains(body, `<span class="pill">pullcue-acme</span>`) {
			t.Errorf("%s: an app with no address is not a pill without a link:\n%s", s.file, body)
		}
	}
	// With no settings page known, the install screen gives the way there by
	// hand.
	body := draw(t, screen{file: "github-install", data: installScreens[2]})
	if !strings.Contains(body, "<li>Open the GitHub App's settings. Under \"Display information\", click <strong>Upload a logo</strong>, choose github-icon.png, then click <strong>Set new avatar</strong>.<br>"+
		`<span class="note">By hand: the organisation's Settings, Developer settings, GitHub Apps, then its name.</span></li>`) {
		t.Errorf("the install screen without the app's settings:\n%s", body)
	}
	// Saved, then the hour passed: still saved.
	if body := draw(t, screen{file: "github-secrets", data: secretScreens[4]}); !strings.Contains(body, "have been saved") || strings.Contains(body, "has passed") {
		t.Errorf("a block saved before the hour passed:\n%s", body)
	}
}

// The trail under the title leads back to the setup home, and says which
// step a screen is.
func TestTrail(t *testing.T) {
	for _, tt := range []struct {
		trail []link
		step  string
		want  string
	}{
		{[]link{{URL: Path, Text: "Setup home"}, {URL: Path + "/github", Text: "GitHub App"}}, "Step 2 of 4",
			`<p class="trail"><a href="/setup">Setup home</a> / <a href="/setup/github">GitHub App</a> · Step 2 of 4</p>`},
		{[]link{{URL: Path, Text: "Setup home"}, {URL: Path + "/github", Text: "GitHub App"}, {Text: "Register by hand"}}, "",
			`<p class="trail"><a href="/setup">Setup home</a> / <a href="/setup/github">GitHub App</a> / Register by hand</p>`},
		{nil, "Step 1 of 2", `<p class="trail">Step 1 of 2</p>`},
	} {
		body := draw(t, screen{file: "message", data: message{Title: "A title"}, trail: tt.trail, step: tt.step})
		if !strings.Contains(body, tt.want) {
			t.Errorf("the trail is not %s:\n%s", tt.want, body)
		}
	}
	if body := draw(t, screen{file: "message", data: message{Title: "A title"}}); strings.Contains(body, `class="trail"`) {
		t.Errorf("a page with no trail has one:\n%s", body)
	}
}

// A page that cannot be drawn, or a screen that does not exist, is answered
// 500, with nothing of the page and the headers of a page.
func TestPageNotDrawn(t *testing.T) {
	for _, s := range []screen{{file: "signin", data: 42}, {file: "no-such-screen"}} {
		rec := httptest.NewRecorder()
		err := writePage(rec, http.StatusOK, s)
		if err == nil || rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "<html") {
			t.Errorf("%s: %v, %d:\n%s", s.file, err, rec.Code, rec.Body)
		}
		for header, want := range map[string]string{
			"Cache-Control":           "no-store",
			"Referrer-Policy":         "same-origin",
			"X-Content-Type-Options":  "nosniff",
			"Content-Security-Policy": contentPolicy("", "", true),
		} {
			if got := rec.Header().Get(header); got != want {
				t.Errorf("%s: %s = %q, want %q", s.file, header, got, want)
			}
		}
	}
}

// assetMux serves the assets as setup mode does.
func assetMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+AssetsPath+"{name}", Asset)
	return mux
}

func getAsset(target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	assetMux().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

// A browser that kept an asset gets a 304 for as long as it is the one served,
// and the whole asset once it is another, as after PullCue is replaced by a
// new version.
func TestAssetsKeptByABrowser(t *testing.T) {
	ask := func(etag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, AssetsPath+"setup.js", nil)
		r.Header.Set("If-None-Match", etag)
		rec := httptest.NewRecorder()
		assetMux().ServeHTTP(rec, r)
		return rec
	}
	script := assetFiles["setup.js"]
	current := getAsset(AssetsPath + "setup.js").Header().Get("ETag")
	if rec := ask(current); rec.Code != http.StatusNotModified || rec.Body.Len() != 0 || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("unchanged: %d, %d bytes, %v", rec.Code, rec.Body.Len(), rec.Header())
	}
	old := newAsset(append([]byte("// An older version.\n"), script.body...), script.contentType)
	if rec := ask(old.etag); rec.Code != http.StatusOK || rec.Body.String() != string(script.body) {
		t.Errorf("changed: %d, %d bytes", rec.Code, rec.Body.Len())
	}
}

func TestAssets(t *testing.T) {
	for name, want := range map[string]struct {
		fsys              fs.FS
		file, contentType string
	}{
		"favicon.svg":         {assets.FS, "favicons/favicon.svg", "image/svg+xml"},
		"favicon-32x32.png":   {assets.FS, "favicons/favicon-32x32.png", "image/png"},
		"icon.svg":            {assets.FS, "icon.svg", "image/svg+xml"},
		"github-icon.png":     {assets.FS, "github-icon.png", "image/png"},
		"slack-icon.png":      {assets.FS, "icon.png", "image/png"},
		"slack-app-token.png": {assets.FS, "screenshots/slack-app-token.png", "image/png"},
		"slack-bot-token.png": {assets.FS, "screenshots/slack-bot-token.png", "image/png"},
		"setup.js":            {pageFS, "pages/setup.js", "text/javascript; charset=utf-8"},
	} {
		rec := getAsset(AssetsPath + name)
		file, err := fs.ReadFile(want.fsys, want.file)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusOK || rec.Body.String() != string(file) {
			t.Errorf("%s: %d, %d bytes, want the %d of %s", name, rec.Code, rec.Body.Len(), len(file), want.file)
		}
		for header, value := range map[string]string{
			"Content-Type":            want.contentType,
			"X-Content-Type-Options":  "nosniff",
			"Cache-Control":           "no-cache",
			"Content-Security-Policy": "default-src 'none'; frame-ancestors 'none'",
		} {
			if got := rec.Header().Get(header); got != value {
				t.Errorf("%s: %s = %q, want %q", name, header, got, value)
			}
		}
	}
	for _, name := range []string{"", "setup.css", "layout.html", "favicon.ico", "logo-dark.svg", "assets.go", "messages.png", "screenshots%2Fslack-bot-token.png", "..%2Fsetup.go", "favicons%2Ffavicon.svg"} {
		if rec := getAsset(AssetsPath + name); rec.Code != http.StatusNotFound {
			t.Errorf("%q: %d", name, rec.Code)
		}
	}
}

// The image to upload as the GitHub App's logo is square, under GitHub's limit
// of 1 MB and opaque, and its edge has the badge background colour that both
// pages offering it name, so that it blends into the circle around it.
func TestGitHubAppIcon(t *testing.T) {
	data := assetFiles["github-icon.png"].body
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if size := img.Bounds().Size(); size != image.Pt(512, 512) || len(data) >= 1<<20 {
		t.Errorf("the image is %v, in %d bytes", size, len(data))
	}
	edge := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA)
	for i := range 512 {
		for _, at := range []image.Point{{X: i}, {Y: i}, {X: i, Y: 511}, {X: 511, Y: i}} {
			if got := color.NRGBAModel.Convert(img.At(at.X, at.Y)); got != edge {
				t.Fatalf("%v is %v, and the corner %v", at, got, edge)
			}
		}
	}
	if edge.A != 255 {
		t.Errorf("the edge is %v, which is not opaque", edge)
	}
	want := fmt.Sprintf(">#%02X%02X%02X</code>", edge.R, edge.G, edge.B)
	for _, page := range []string{"github-install", "github-manual"} {
		if !strings.Contains(string(mustRead(pageFS, "pages/"+page+".html")), want) {
			t.Errorf("%s does not name the colour %s", page, want)
		}
	}
}

// The Slack App's icon is a square image of a size Slack takes.
func TestSlackAppIcon(t *testing.T) {
	config, err := png.DecodeConfig(bytes.NewReader(assetFiles[slackIcon].body))
	if err != nil {
		t.Fatal(err)
	}
	if config.Width != config.Height || config.Width < 512 || config.Width > 2000 {
		t.Errorf("the image is %d by %d", config.Width, config.Height)
	}
}

// testIcon is the icon GitHub generates for the app the tests create, the
// one thing a page loads from outside PullCue.
const testIcon = testWeb + "/identicons/app/app/pullcue-acme"

// The install screen shows the icon GitHub generated for the app beside
// PullCue's, just below the box's heading, and only its policy allows images
// from GitHub. With no slug known it shows PullCue's alone, and its policy
// is the other pages'.
func TestInstallScreenIcons(t *testing.T) {
	policy := func(images, forms string) string {
		return "default-src 'none'; style-src 'unsafe-inline'; script-src 'self'; img-src " + images + "; form-action " + forms + "; base-uri 'none'; frame-ancestors 'none'"
	}
	const (
		heading = `<h2>Give the GitHub App its icon <span class="label">Optional</span></h2>` + "\n"
		now     = `<img src="` + testIcon + `" alt="GitHub's default icon" width="64" height="64"> <span aria-hidden="true">&rarr;</span> `
		after   = `<img src="/setup/assets/github-icon.png" alt="The PullCue icon" width="64" height="64">`
	)
	f := newFakeGitHub(t)
	w, _, _ := flowWizard(t, f)
	c := signIn(t, w)
	if rec := created(w, "code-1", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	check := func(name string, rec *httptest.ResponseRecorder, want string) {
		t.Helper()
		checkHeaders(t, rec)
		if csp := rec.Header().Get("Content-Security-Policy"); csp != want {
			t.Errorf("%s: Content-Security-Policy %q, want %q", name, csp, want)
		}
	}
	rec := installGet(w, c)
	check("the install screen", rec, policy("'self' "+testWeb, "'self'"))
	if body := rec.Body.String(); !strings.Contains(body, heading+`<p class="icons">`+now+after+"</p>\n") {
		t.Errorf("the install screen lacks the two icons:\n%s", body)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{"the home": get(w, c), "the installed screen": installedGet(w, c)} {
		check(name, rec, policy("'self'", "'self'"))
	}
	check("the first screen", githubGet(w, c), policy("'self'", "'self' "+testWeb+"/organizations/acme/settings/apps/new"))

	w.created.app.Slug = ""
	rec = installGet(w, c)
	check("the install screen, no slug", rec, policy("'self'", "'self'"))
	if body := rec.Body.String(); !strings.Contains(body, heading+`<p class="icons">`+after+"</p>\n") || strings.Contains(body, "identicons") {
		t.Errorf("the install screen with no slug:\n%s", body)
	}
}

// The generated icon's address comes from the configured GitHub, and a host
// that a policy cannot name safely gives neither an address nor an origin.
func TestGeneratedIcon(t *testing.T) {
	for _, tt := range []struct{ web, slug, icon, origin string }{
		{"https://github.com", "pullcue-acme", "https://github.com/identicons/app/app/pullcue-acme", "https://github.com"},
		{"https://github.example.com:8443/", "pullcue-acme", "https://github.example.com:8443/identicons/app/app/pullcue-acme", "https://github.example.com:8443"},
		{"https://github.com", `a/b"c`, "https://github.com/identicons/app/app/a%2Fb%22c", "https://github.com"},
		{"https://github.com", "", "", ""},
		{"", "pullcue-acme", "", ""},
		{"github.com", "pullcue-acme", "", ""},
		{"https://*", "pullcue-acme", "", ""},
		{"https://github.com;script-src", "pullcue-acme", "", ""},
		{"https://github.com,x", "pullcue-acme", "", ""},
		{"https://github.com\n", "pullcue-acme", "", ""},
		{"javascript:alert(1)", "pullcue-acme", "", ""},
	} {
		if icon, origin := generatedIcon(tt.web, tt.slug); icon != tt.icon || origin != tt.origin {
			t.Errorf("%q, %q: %q from %q, want %q from %q", tt.web, tt.slug, icon, origin, tt.icon, tt.origin)
		}
	}
}

var assetRefRE = regexp.MustCompile(`(?:href|src)="(/setup/assets/[^"]*)"`)

// Each wizard page links a favicon, shows a logo and loads the script, all
// of which the assets serve, and its policy lets it use them. The install
// screen also shows and offers the icon, and the screen for creating the
// Slack App by hand shows the two screenshots of Slack's pages.
func TestPagesUseServedAssets(t *testing.T) {
	f := newFakeGitHub(t)
	w, _, _ := flowWizard(t, f)
	c := signIn(t, w)
	pages := map[string]*httptest.ResponseRecorder{"sign-in": get(w, nil), "setup home": get(w, c),
		"the Slack screen": slackGet(w, c), "Slack by hand": slackManualGet(w, c), "the block's screen, no app": secretsGet(w, c), "the install screen, no app": installGet(w, c)}
	if rec := created(w, "code-1", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	pages["the block's screen"], pages["the install screen"] = secretsGet(w, c), installGet(w, c)
	if rec := saved(w, c, testOrigin); rec.Code != http.StatusSeeOther {
		t.Fatalf("saved: %d", rec.Code)
	}
	pages["the block's screen, saved"] = secretsGet(w, c)
	pages["register by hand"] = manualGet(w, "", c)
	pages["help"] = helpGet(w, c)
	noOwner, _, _ := newWizard(t, Deps{})
	pages["the GitHub screen, no owner"] = githubGet(noOwner, signIn(t, noOwner))
	layout := []string{"/setup/assets/favicon.svg", "/setup/assets/favicon-32x32.png", "/setup/assets/icon.svg", "/setup/assets/setup.js"}
	for name, rec := range pages {
		checkHeaders(t, rec)
		images := "'self'"
		if name == "the install screen" {
			images += " " + testWeb
		}
		if csp := rec.Header().Get("Content-Security-Policy"); csp != "default-src 'none'; style-src 'unsafe-inline'; script-src 'self'; img-src "+images+"; form-action 'self'; base-uri 'none'; frame-ancestors 'none'" {
			t.Errorf("%s: Content-Security-Policy %q", name, csp)
		}
		var refs []string
		for _, m := range assetRefRE.FindAllStringSubmatch(rec.Body.String(), -1) {
			refs = append(refs, m[1])
		}
		want := layout
		switch name {
		case "the install screen":
			want = append(slices.Clone(layout), "/setup/assets/github-icon.png", "/setup/assets/github-icon.png")
		case "register by hand":
			want = append(slices.Clone(layout), "/setup/assets/github-icon.png")
		case "Slack by hand":
			want = append(slices.Clone(layout), "/setup/assets/slack-app-token.png", "/setup/assets/slack-bot-token.png")
		}
		if !slices.Equal(slices.Sorted(slices.Values(refs)), slices.Sorted(slices.Values(want))) {
			t.Errorf("%s refers to the assets %q, want %q", name, refs, want)
		}
		for _, ref := range refs {
			if a := getAsset(ref); a.Code != http.StatusOK || a.Body.Len() == 0 {
				t.Errorf("%s refers to %s, which answers %d", name, ref, a.Code)
			}
		}
	}
}

// ownPathRE finds where a page leads to, or loads from, an address of
// PullCue's own: a link, an image, a script or a form's action, with the
// attribute that names it and the address's path alone.
var ownPathRE = regexp.MustCompile(`\s(href|src|action)="(/[^"?#]*)`)

// checkLinks checks where a page leads: every address of PullCue's own that
// it links to or loads from is a page or an asset that setup mode serves to
// a browser opening it, and every form posts, or for the owner's box on the
// screen for registering by hand sends its GET, to a path that takes it, so
// that no link or form leads nowhere. A link to another site opens in a new
// tab, and nothing is loaded from another site but the icon GitHub
// generated for the app.
func checkLinks(t *testing.T, name, body string) {
	t.Helper()
	opened := map[string]bool{}
	for _, p := range []string{Path, GitHubPath, SecretsPath, InstallPath, InstallationsPath, ManualPath, HelpPath,
		SlackPath, SlackInstallPath, SlackSecretsPath, SlackManualPath} {
		opened[p] = true
	}
	for asset := range assetFiles {
		opened[AssetsPath+asset] = true
	}
	forms := map[string]bool{Path + "/signin": true, SavedPath: true, CheckPath: true, ManualPath: true, SlackCreatePath: true, SlackSavedPath: true, ManualSavedPath: true, ByHandPath: true}
	for _, m := range ownPathRE.FindAllStringSubmatch(body, -1) {
		switch attr, path := m[1], m[2]; {
		case attr == "action" && !forms[path]:
			t.Errorf("%s has a form sent to %s, which takes no form", name, path)
		case attr != "action" && !opened[path]:
			t.Errorf("%s leads to %s, which setup mode does not serve to a browser opening it", name, path)
		}
	}
	for _, m := range awaySrcRE.FindAllStringSubmatch(body, -1) {
		if m[1] != testIcon {
			t.Errorf("%s loads %s from outside PullCue", name, m[1])
		}
	}
	// A link that leaves PullCue opens in a new tab, but for the links to the
	// GitHub App's and the Slack App's install pages, which hand the browser
	// to GitHub or Slack, and they send it back.
	for _, a := range awayLinkRE.FindAllString(body, -1) {
		if !strings.Contains(a, `/installations/new"`) && !strings.Contains(a, `href="https://slack.com/oauth/`) && !strings.Contains(a, ` target="_blank" rel="noopener"`) {
			t.Errorf("%s: %s leaves PullCue in the same tab", name, a)
		}
	}
}

// tagRE finds a page's head and each tag in its body, and spokenRE the
// attributes whose words a person reads or hears. knownAppRE finds the names
// and addresses in which the word "app" says which one is meant, and appRE
// the word anywhere else.
var (
	tagRE      = regexp.MustCompile(`(?s)<style>.*?</style>|<[^>]*>`)
	spokenRE   = regexp.MustCompile(`\s(?:alt|aria-label)="([^"]*)"`)
	knownAppRE = regexp.MustCompile(`https?://\S+|GitHub GET /\S+|apps\.connections\.open|api\.slack\.com/apps|(?:GitHub|Slack) Apps?|(?:Install|Delete) App|Installed apps|Org Level Apps|App ID|[Aa]pp-[Ll]evel|Your App Configuration Tokens`)
	appRE      = regexp.MustCompile(`.{0,40}\b[Aa]pps?\b.{0,40}`)
)

// checkAppNames checks that a page never says only "app", which could mean
// the GitHub App, the Slack App or PullCue.
func checkAppNames(t *testing.T, name, body string) {
	t.Helper()
	text := tagRE.ReplaceAllString(body, "")
	for _, m := range spokenRE.FindAllStringSubmatch(body, -1) {
		text += "\n" + m[1]
	}
	for _, m := range appRE.FindAllString(knownAppRE.ReplaceAllString(html.UnescapeString(text), "..."), -1) {
		t.Errorf("%s does not say which app it means: %q", name, m)
	}
}

// awaySrcRE finds what a page loads from anywhere but a path of PullCue's
// own.
var awaySrcRE = regexp.MustCompile(`\ssrc="([^/"][^"]*|//[^"]*)"`)

// awayLinkRE finds a page's links to other sites.
var awayLinkRE = regexp.MustCompile(`<a\s[^>]*href="https?://[^>]*>`)

var (
	scriptTagRE   = regexp.MustCompile(`<script\b[^>]*>`)
	handlerAttrRE = regexp.MustCompile(`(?i)<[a-z][^>]*\son[a-z]+\s*=`)
	needsScriptRE = regexp.MustCompile(`<[a-z]+\b[^>]*\bdata-needs-script\b[^>]*>`)
	hiddenAttrRE  = regexp.MustCompile(`\shidden[\s>]`)
	formBlockRE   = regexp.MustCompile(`(?s)<form\b.*?</form>`)
	showTargetRE  = regexp.MustCompile(`\sdata-show="([^"]*)"`)
	scriptTargets = regexp.MustCompile(`\sdata-(?:copy|show)="([^"]*)"`)
)

// checkScriptUse checks how a page uses the script: one script tag, for the
// script PullCue serves, or none on a bare page; no script in an attribute;
// everything that needs the script drawn hidden, so that a browser without
// it shows none of it, and none of it inside a form but a button that sends
// nothing, such as Show; what is typed in a form's hidden box cleared when
// the page is left; the page of a block that is being saved marked to be loaded
// again; and every button the script powers naming an
// element of the page. It checks too that no hidden box is one whose content
// Chrome offers to save as a password.
func checkScriptUse(t *testing.T, name, body string, assets bool) {
	t.Helper()
	tags := scriptTagRE.FindAllString(body, -1)
	switch {
	case !assets && len(tags) != 0:
		t.Errorf("%s, bare: has script tags %q", name, tags)
	case assets && (len(tags) != 1 || !strings.Contains(body, `<script src="/setup/assets/setup.js" defer></script>`)):
		t.Errorf("%s: script tags %q, want the one for setup.js", name, tags)
	}
	if m := handlerAttrRE.FindString(body); m != "" {
		t.Errorf("%s has an event-handler attribute: %s", name, m)
	}
	for _, tag := range needsScriptRE.FindAllString(body, -1) {
		if !hiddenAttrRE.MatchString(tag) {
			t.Errorf("%s: %s needs the script and is not hidden without it", name, tag)
		}
	}
	for _, form := range formBlockRE.FindAllString(body, -1) {
		for _, tag := range needsScriptRE.FindAllString(form, -1) {
			if !strings.HasPrefix(tag, `<button type="button" `) {
				t.Errorf("%s: a form needs the script for %s:\n%s", name, tag, form)
			}
		}
	}
	// A box with a Show button is emptied when the page is left if its form
	// is posted. One in no form is never sent, and keeps what was typed.
	sent := strings.Join(formBlockRE.FindAllString(body, -1), "\n")
	for _, m := range showTargetRE.FindAllStringSubmatch(body, -1) {
		box := regexp.MustCompile(`<input id="` + m[1] + `"[^>]*>`).FindString(body)
		if posted := strings.Contains(sent, m[0]); strings.Contains(box, " data-clear") != posted {
			t.Errorf("%s: in a posted form: %v, and the box is %s", name, posted, box)
		}
	}
	// So is every other box for a token in a posted form.
	for _, box := range regexp.MustCompile(`<input [^>]*type="password"[^>]*>`).FindAllString(sent, -1) {
		if !strings.Contains(box, " data-clear") {
			t.Errorf("%s: a token is posted from a box that is not emptied: %s", name, box)
		}
	}
	// Chrome offers to save what is typed in a password box, whatever
	// autocomplete="off" says, but not a one-time code.
	for _, box := range regexp.MustCompile(`<input [^>]*type="password"[^>]*>`).FindAllString(body, -1) {
		if !strings.Contains(box, ` autocomplete="one-time-code"`) {
			t.Errorf("%s: a browser may offer to save what is typed in %s", name, box)
		}
	}
	// The page that shows a block until it is saved is loaded again when the
	// browser brings it back. The screen for registering the GitHub App by hand
	// is not, since what was typed into it would be lost.
	for _, m := range formRE.FindAllStringSubmatch(body, -1) {
		if saves := strings.HasSuffix(m[2], "/saved") && m[2] != ByHandPath; strings.Contains(m[0], " data-reload") != saves {
			t.Errorf("%s: saves a block: %v, and the form is %s", name, saves, m[0])
		}
	}
	for _, m := range scriptTargets.FindAllStringSubmatch(body, -1) {
		if !strings.Contains(body, ` id="`+m[1]+`"`) {
			t.Errorf("%s: %s names no element of the page", name, m[0])
		}
	}
}

// The script finds what to do from the attributes the pages use, and sends
// nothing anywhere.
func TestScriptFile(t *testing.T) {
	js := string(mustRead(pageFS, "pages/setup.js"))
	// The webhook secret the script makes and openssl prints, and so the manual screen's warning
	// for any other.
	if !strings.Contains(js, `{ name: "PULLCUE_GITHUB_WEBHOOK_SECRET", good: /^[0-9a-f]{64}$/ }`) {
		t.Error("setup.js does not warn of a webhook secret that is not 64 characters of 0-9 and a-f")
	}
	for _, want := range []string{`"[data-needs-script]"`, `"button[data-copy]"`, `"button[data-show]"`, `"data-copy"`, `"data-show"`, `"pagehide"`, `"input[data-clear]"`, `"pageshow"`, `"form[data-reload]"`, `event.persisted && emptied`, `emptied = true;`, `document.querySelector("main").replaceChildren();`, `history.go(0);`, `"a[data-generate]"`,
		`"button[data-make-secret]"`, `crypto.getRandomValues(new Uint8Array(32))`,
		`'a[download][href^="data:"]'`, `URL.createObjectURL(`, `URL.revokeObjectURL(link.href)`, `URL.revokeObjectURL(download.href)`} {
		if !strings.Contains(js, want) {
			t.Errorf("setup.js does not use %s", want)
		}
	}
	for _, notWant := range []string{"fetch", "XMLHttpRequest", "sendBeacon", "WebSocket", "EventSource", "import", "eval", "Function(",
		"innerHTML", "document.write", "location", "localStorage", "sessionStorage", "cookie", "://"} {
		if strings.Contains(js, notWant) {
			t.Errorf("setup.js uses %s", notWant)
		}
	}
}

// directives splits a content security policy into its directives.
func directives(policy string) map[string]string {
	d := map[string]string{}
	for part := range strings.SplitSeq(policy, ";") {
		name, value, _ := strings.Cut(strings.TrimSpace(part), " ")
		d[name] = value
	}
	return d
}

// A wizard page's policy allows a script from PullCue's own address and from
// nowhere else, and no inline script. A bare page allows no script.
func TestScriptPolicy(t *testing.T) {
	for _, target := range []string{"", testWeb + "/organizations/acme/settings/apps/new"} {
		d := directives(contentPolicy(target, "", true))
		if d["default-src"] != "'none'" || d["script-src"] != "'self'" {
			t.Errorf("form target %q: default-src %q, script-src %q", target, d["default-src"], d["script-src"])
		}
		for name := range d {
			if strings.HasPrefix(name, "script-src-") {
				t.Errorf("form target %q: the policy has %s", target, name)
			}
		}
		if bare := directives(contentPolicy(target, "", false)); bare["default-src"] != "'none'" || bare["script-src"] != "" {
			t.Errorf("form target %q, bare: default-src %q, script-src %q", target, bare["default-src"], bare["script-src"])
		}
	}
}

func TestToPage(t *testing.T) {
	rec := httptest.NewRecorder()
	ToPage(rec, httptest.NewRequest(http.MethodGet, "/setup/", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != Path {
		t.Errorf("%d to %q", rec.Code, rec.Header().Get("Location"))
	}
}

// heldApp is the form "I have saved it" posts from a page: the app it names.
func heldApp(page *httptest.ResponseRecorder) url.Values {
	m := regexp.MustCompile(`<input type="hidden" name="app" value="([^"]+)">`).FindStringSubmatch(page.Body.String())
	if m == nil {
		return nil
	}
	return url.Values{"app": {m[1]}}
}

// With the script's asset made to fail, as when a browser blocks it, every
// page still answers, needs nothing the script would show, and its forms
// still work: signing in, saving the GitHub block, checking the Slack
// tokens, and creating the Slack App. The tick box that guards saving the block needs no script.
func TestPagesWithoutScript(t *testing.T) {
	gh, sl := newFakeGitHub(t), newFakeSlack(t)
	w, _, _ := newWizard(t, Deps{
		Owner: "acme", GitHubWeb: testWeb, GitHubAPI: gh.srv.URL, GitHubSpec: githubapp.CurrentSpec(),
		NewApp: func(appID int64, pemText string) (*githubapp.App, error) {
			key, err := config.ParsePrivateKey(pemText)
			if err != nil {
				return nil, err
			}
			return githubapp.NewApp(appID, key, gh.srv.URL, gh.srv.URL+"/graphql", time.Now), nil
		},
		SlackAPI: sl.srv.URL + "/api/", SlackSpec: slackapp.CurrentSpec(),
	})
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+Path, w.Page)
	mux.HandleFunc("GET "+GitHubPath, w.GitHubPage)
	mux.HandleFunc("GET "+SlackPath, w.SlackPage)
	mux.HandleFunc("POST "+SlackCreatePath, w.CreateSlack)
	mux.HandleFunc("GET "+SlackInstallPath, w.SlackInstallPage)
	mux.HandleFunc("GET "+SlackInstalledPath, w.SlackInstalled)
	mux.HandleFunc("GET "+SlackSecretsPath, w.SlackSecretsPage)
	mux.HandleFunc("POST "+SlackSavedPath, w.SlackSaved)
	mux.HandleFunc("GET "+SlackManualPath, w.SlackManual)
	mux.HandleFunc("POST "+Path+"/signin", w.SignIn)
	mux.HandleFunc("GET "+CreatedPath, w.Created)
	mux.HandleFunc("GET "+SecretsPath, w.SecretsPage)
	mux.HandleFunc("POST "+SavedPath, w.Saved)
	mux.HandleFunc("GET "+InstallPath, w.InstallPage)
	mux.HandleFunc("GET "+ManualPath, w.Manual)
	mux.HandleFunc("POST "+ByHandPath, w.ByHand)
	mux.HandleFunc("GET "+HelpPath, w.Help)
	mux.HandleFunc("POST "+CheckPath, w.CheckSlack)
	mux.HandleFunc("POST "+ManualSavedPath, w.ManualSaved)
	mux.HandleFunc("GET "+AssetsPath+"{name}", func(rw http.ResponseWriter, r *http.Request) {
		if r.PathValue("name") == "setup.js" {
			http.Error(rw, "blocked", http.StatusInternalServerError)
			return
		}
		Asset(rw, r)
	})

	var cookie *http.Cookie
	do := func(method, target string, form url.Values) *httptest.ResponseRecorder {
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		r := httptest.NewRequest(method, target, body)
		if form != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if method == http.MethodPost {
			r.Header.Set("Origin", testOrigin)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}
	page := func(name string, rec *httptest.ResponseRecorder, status int, want ...string) {
		t.Helper()
		body := rec.Body.String()
		if rec.Code != status {
			t.Errorf("%s: %d, want %d:\n%s", name, rec.Code, status, body)
		}
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q:\n%s", name, w, body)
			}
		}
		checkScriptUse(t, name, body, true)
	}
	copyButton := func(id string) string {
		return `<button type="button" class="secondary copy" data-copy="` + id + `" data-needs-script hidden>Copy</button>`
	}

	if rec := do(http.MethodGet, AssetsPath+"setup.js", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("the script answers %d", rec.Code)
	}
	page("sign-in", do(http.MethodGet, Path, nil), http.StatusOK, `<form method="post" action="/setup/signin">`)
	page("refused", do(http.MethodPost, Path+"/signin", url.Values{"token": {"wrong"}}), http.StatusUnauthorized, "That is not the setup token.")
	rec := do(http.MethodPost, Path+"/signin", url.Values{"token": {testToken}})
	if rec.Code != http.StatusSeeOther || len(rec.Result().Cookies()) != 1 {
		t.Fatalf("sign-in: %d", rec.Code)
	}
	cookie = rec.Result().Cookies()[0]

	page("both not set up", do(http.MethodGet, Path, nil), http.StatusOK, `<a class="button" href="/setup/github">`, `<a class="button" href="/setup/slack">`)
	page("the Slack tokens", do(http.MethodGet, SlackManualPath, nil), http.StatusOK, `<form method="post" action="/setup/slack/check" novalidate>`,
		`<button type="button" class="secondary small" data-show="bot" data-needs-script hidden>Show</button>`)
	rec = do(http.MethodGet, GitHubPath, nil)
	page("create the GitHub App", rec, http.StatusOK, "Create the GitHub App</button>")
	form, _ := createForm(t, rec.Body.String())
	// Registering by hand: without the script, no tabs and no generator,
	// and the block to write by hand.
	page("manual", do(http.MethodGet, ManualPath, nil), http.StatusOK, "Open GitHub's registration form</a>",
		`<input type="radio" name="block-tab" id="tab-generate" checked data-needs-script hidden>`,
		`<label for="tab-generate" data-needs-script hidden>Generate env file</label>`,
		`<div class="panel" id="panel-generate" data-needs-script hidden>`, `<div class="panel" id="panel-write">`,
		"PULLCUE_GITHUB_APP_ID=&lt;the App ID&gt;\n", copyButton("block-lines"), copyButton("encode-linux"), copyButton("encode-macos"))

	// The help screen's questions open in place, with no script.
	page("help", do(http.MethodGet, HelpPath, nil), http.StatusOK, `<details class="card question">`+"\n<summary>I got some values wrong on the GitHub App</summary>")

	if rec := do(http.MethodGet, CreatedPath+"?"+url.Values{"code": {"code-1"}, "state": {form.Query().Get("state")}}.Encode(), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d\n%s", rec.Code, rec.Body)
	}
	page("the GitHub block", do(http.MethodGet, SecretsPath, nil), http.StatusOK, `download="`+githubBlockFile+`"`,
		`<textarea id="pullcue-github-secrets" readonly`, copyButton("pullcue-github-secrets"),
		"Saves it as <code>pullcue-github-secrets.env</code>. Or copy it into your password manager.")
	if rec := do(http.MethodPost, SavedPath, heldApp(do(http.MethodGet, SecretsPath, nil))); rec.Code != http.StatusSeeOther {
		t.Fatalf("saved: %d", rec.Code)
	}
	page("saved", do(http.MethodGet, SecretsPath, nil), http.StatusOK, "have been saved")
	page("install the app", do(http.MethodGet, InstallPath, nil), http.StatusOK, `download="github-icon.png">Download github-icon.png</a>`, "Install the GitHub App</a>")
	page("in progress", do(http.MethodGet, Path, nil), http.StatusOK, "In progress")

	page("Slack refused", do(http.MethodPost, CheckPath, url.Values{"bot": {"xoxb-cut-short"}, "app": {goodApp}}), http.StatusOK, "PullCue kept neither token",
		`<form method="post" action="/setup/slack/check" novalidate>`)
	page("the Slack block", do(http.MethodPost, CheckPath, url.Values{"bot": {goodBot}, "app": {goodApp}}), http.StatusOK, `download="`+slackBlockFile+`"`,
		`<textarea id="pullcue-slack-secrets" readonly`, copyButton("pullcue-slack-secrets"),
		"Saves it as <code>pullcue-slack-secrets.env</code>. Or copy it into your password manager.")

	// From a configuration token to both tokens.
	page("create the Slack App", do(http.MethodGet, SlackPath, nil), http.StatusOK, `<form method="post" action="/setup/slack/create" novalidate>`,
		`<button type="button" class="secondary small" data-show="config" data-needs-script hidden>Show</button>`)
	page("no Slack App created", do(http.MethodPost, SlackCreatePath, url.Values{"config": {""}}), http.StatusOK, "No token was entered.")
	if rec := do(http.MethodPost, SlackCreatePath, url.Values{"config": {goodConfig}}); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != SlackInstallPath {
		t.Fatalf("create the Slack App: %d\n%s", rec.Code, rec.Body)
	}
	rec = do(http.MethodGet, SlackInstallPath, nil)
	page("install the Slack App", rec, http.StatusOK, "Install the Slack App on Slack</a>")
	back := SlackInstalledPath + "?" + url.Values{"code": {slackCode}, "state": {installLink(t, rec).Query().Get("state")}}.Encode()
	if rec := do(http.MethodGet, back, nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != SlackSecretsPath {
		t.Fatalf("the return from Slack: %d\n%s", rec.Code, rec.Body)
	}
	page("the created Slack App's block", do(http.MethodGet, SlackSecretsPath, nil), http.StatusOK, `download="`+slackBlockFile+`"`,
		`<textarea id="pullcue-slack-secrets" readonly`, copyButton("pullcue-slack-secrets"), `<input type="checkbox" required>`)
	if rec := do(http.MethodPost, SlackSavedPath, heldApp(do(http.MethodGet, SlackSecretsPath, nil))); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != SlackSecretsPath {
		t.Fatalf("saved: %d\n%s", rec.Code, rec.Body)
	}
	page("the created Slack App's secrets, saved", do(http.MethodGet, SlackSecretsPath, nil), http.StatusOK, "have been saved", "Finish</a>")
}

// Every link to the install guide names a page of it, as docs/installation
// holds it: the guide's address for index.md, and a page's name followed by
// a slash for the page's file. A link to a section ends with its heading's
// anchor, as the guide's own links write it.
func TestGuideLinks(t *testing.T) {
	if len(guideLinks) == 0 {
		t.Fatal("no links to the guide")
	}
	for _, l := range guideLinks {
		page, ok := strings.CutPrefix(l.URL, guide)
		if !ok || !l.Away {
			t.Errorf("%s is not a page of the guide that opens in a new tab", l.URL)
			continue
		}
		page, section, _ := strings.Cut(page, "#")
		file := "index"
		if page != "" {
			name, ok := strings.CutSuffix(page, "/")
			if !ok || name == "" || strings.Contains(name, "/") {
				t.Errorf("%s does not name one page", l.URL)
				continue
			}
			file = name
		}
		md, err := os.ReadFile(filepath.Join("..", "..", "docs", "installation", file+".md"))
		if err != nil {
			t.Errorf("%s names no page of docs/installation: %v", l.URL, err)
			continue
		}
		if section != "" && !slices.Contains(headingAnchors(string(md)), section) {
			t.Errorf("%s names no heading of %s.md", l.URL, file)
		}
	}
}

// headingAnchors are the anchors of a page's headings, as the guide's links
// write them: in lower case, with spaces as hyphens and other punctuation
// left out.
func headingAnchors(md string) []string {
	var anchors []string
	for line := range strings.Lines(md) {
		heading, ok := strings.CutPrefix(strings.TrimLeft(line, "#"), " ")
		if !ok || !strings.HasPrefix(line, "#") {
			continue
		}
		var b strings.Builder
		for _, r := range strings.ToLower(strings.TrimSpace(heading)) {
			switch {
			case r == ' ' || r == '-':
				b.WriteRune('-')
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
				b.WriteRune(r)
			}
		}
		anchors = append(anchors, b.String())
	}
	return anchors
}
