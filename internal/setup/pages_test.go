package setup

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pullcue/pullcue/assets"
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
	// An app whose address GitHub did not give: its name is a pill with no
	// link.
	noAddress := &githubSteps{NoCreate: "GitHub could not be asked.", App: &link{Text: "pullcue-acme"},
		Block: newBlock("PULLCUE_GITHUB_APP_ID=1\n", "github.env"), InstallURL: testWeb + "/apps/pullcue-acme/installations/new"}
	githubSteps := []*githubSteps{
		{FormURL: testWeb + "/organizations/acme/settings/apps/new?state=s", Manifest: `{"name":"PullCue acme"}`, Owner: "acme"},
		{NoCreate: "Set PULLCUE_GITHUB_OWNER."},
		{FormURL: testWeb + "/settings/apps/new?state=s", Manifest: "{}",
			App:   &link{URL: testWeb + "/apps/pullcue-acme", Text: "PullCue acme", Away: true},
			Block: newBlock("PULLCUE_GITHUB_APP_ID=1\n", "github.env"), InstallURL: testWeb + "/apps/pullcue-acme/installations/new",
			Installed: []string{"The app is not installed yet."}},
		{NoCreate: "GitHub could not be asked.", App: &link{Text: "pullcue-acme"}, InstallURL: testWeb + "/apps/pullcue-acme/installations/new",
			Installed: []string{"Installed on acme, 12 repositories"}},
		noAddress,
	}
	var homes []home
	for _, st := range githubSteps {
		homes = append(homes, home{Halves: []halfView{{Name: "GitHub", GitHub: st}, {Name: "Slack", SlackForm: true}}})
	}
	homes = append(homes,
		home{Halves: []halfView{
			{Name: "GitHub", HalfState: HalfState{State: Working}, Found: []string{"GitHub accepted the credentials."}},
			{Name: "Slack", HalfState: HalfState{State: Wrong, Reasons: []string{"Slack refused the bot token."}}, SlackForm: true},
		}},
		home{})

	cases := []screen{
		{file: "signin", data: signInForm{}},
		{file: "signin", data: signInForm{Refused: true}},
		{file: "message", data: message{Title: "A title"}},
		{file: "message", data: message{Title: "A title", Lines: []string{"A line."}, Reasons: []string{"A reason."},
			BlockIntro: "The block.", Block: newBlock("PULLCUE_SLACK_BOT_TOKEN=x\nPULLCUE_SLACK_APP_TOKEN=y\n", "slack.env"),
			Links: []link{{URL: testWeb, Text: "Away", Away: true}, {URL: Path, Text: "Home"}}, Note: "A note."}},
	}
	for _, h := range homes {
		cases = append(cases, screen{file: "home", data: h})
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
			if links := strings.Contains(body, `<link rel="icon" href="/setup/assets/favicon.svg"`) && strings.Contains(body, `<img src="/setup/assets/icon.svg"`); links == bare {
				t.Errorf("%s, bare %v: favicon and logo shown %v", s.file, bare, links)
			}
		}
	}
	for _, name := range screens {
		if !drawn[name] {
			t.Errorf("the screen %s is not drawn by this test", name)
		}
	}
	body := draw(t, screen{file: "home", data: home{Halves: []halfView{{Name: "GitHub", GitHub: noAddress}}}})
	if !strings.Contains(body, `<span class="pill">pullcue-acme</span>`) {
		t.Errorf("an app with no address is not a pill without a link:\n%s", body)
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
			"Content-Security-Policy": contentPolicy("", true),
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

func TestAssets(t *testing.T) {
	for name, want := range map[string]struct{ file, contentType string }{
		"favicon.svg":       {"favicons/favicon.svg", "image/svg+xml"},
		"favicon-32x32.png": {"favicons/favicon-32x32.png", "image/png"},
		"icon.svg":          {"icon.svg", "image/svg+xml"},
		"icon.png":          {"icon.png", "image/png"},
	} {
		rec := getAsset(AssetsPath + name)
		file, err := fs.ReadFile(assets.FS, want.file)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusOK || rec.Body.String() != string(file) {
			t.Errorf("%s: %d, %d bytes, want the %d of %s", name, rec.Code, rec.Body.Len(), len(file), want.file)
		}
		for header, value := range map[string]string{
			"Content-Type":            want.contentType,
			"X-Content-Type-Options":  "nosniff",
			"Cache-Control":           "max-age=3600",
			"Content-Security-Policy": "default-src 'none'; frame-ancestors 'none'",
		} {
			if got := rec.Header().Get(header); got != value {
				t.Errorf("%s: %s = %q, want %q", name, header, got, value)
			}
		}
	}
	for _, name := range []string{"", "setup.css", "layout.html", "favicon.ico", "logo-dark.svg", "assets.go", "..%2Fsetup.go", "favicons%2Ffavicon.svg"} {
		if rec := getAsset(AssetsPath + name); rec.Code != http.StatusNotFound {
			t.Errorf("%q: %d", name, rec.Code)
		}
	}
}

var assetRefRE = regexp.MustCompile(`(?:href|src)="(/setup/assets/[^"]*)"`)

// Each wizard page links a favicon and shows a logo that the assets serve,
// and its policy lets it show them.
func TestPagesUseServedAssets(t *testing.T) {
	w, _, _ := newWizard(t, Deps{})
	for name, rec := range map[string]*httptest.ResponseRecorder{"sign-in": get(w, nil), "setup home": get(w, signIn(t, w))} {
		checkHeaders(t, rec)
		if csp := rec.Header().Get("Content-Security-Policy"); csp != "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'" {
			t.Errorf("%s: Content-Security-Policy %q", name, csp)
		}
		refs := assetRefRE.FindAllStringSubmatch(rec.Body.String(), -1)
		if len(refs) != 3 {
			t.Errorf("%s refers to %d assets, want the two favicons and the logo", name, len(refs))
		}
		for _, m := range refs {
			if a := getAsset(m[1]); a.Code != http.StatusOK || a.Body.Len() == 0 {
				t.Errorf("%s refers to %s, which answers %d", name, m[1], a.Code)
			}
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
