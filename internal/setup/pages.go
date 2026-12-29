// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/pullcue/pullcue/assets"
	"github.com/pullcue/pullcue/internal/legal"
)

// pageFS holds the setup pages: one HTML file for each screen, the layout
// and the partials they are drawn with, the stylesheet and the script.
//
//go:embed pages/*.html pages/setup.css pages/setup.js
var pageFS embed.FS

// screens are the files in pages/ that are drawn as a page of their own.
// Each defines "title" and "body", which layout.html draws.
var screens = []string{"signin", "home", "message", "github-create", "github-secrets", "github-install", "github-installed", "github-manual", "github-help",
	"slack-create", "slack-install", "slack-save", "slack-tokens", "slack-secrets"}

// stylesheet is setup.css, inlined into every page, so that a page needs no
// second request to look right and the policy needs no style source beyond
// 'unsafe-inline'.
var stylesheet = template.CSS(mustRead(pageFS, "pages/setup.css"))

// templates holds each screen, parsed once with the layout and the
// partials, into a set of its own.
var templates = parseScreens()

// pageFuncs gives the layout the legal line it ends with.
var pageFuncs = template.FuncMap{"legal": func() template.HTML { return legal.HTML }}

func parseScreens() map[string]*template.Template {
	t := make(map[string]*template.Template, len(screens))
	for _, name := range screens {
		t[name] = template.Must(template.New("layout.html").Funcs(pageFuncs).ParseFS(pageFS, "pages/layout.html", "pages/partials.html", "pages/"+name+".html"))
	}
	return t
}

func mustRead(fsys fs.FS, name string) []byte {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		panic(err)
	}
	return b
}

// screen is one answer: the screen drawn, what it shows, and what its
// policy allows besides the frame's own.
type screen struct {
	// file is the screen, one of screens.
	file string
	// data is what the screen's file reads as .Page.
	data any
	// trail leads from the setup home to this screen, and step says where
	// the screen is in its half, such as "Step 2 of 4".
	trail []link
	step  string
	// formTarget is a form address outside PullCue that the page's forms
	// may post to, if any.
	formTarget string
	// imageOrigin is an origin outside PullCue that the page loads an
	// image from, if any.
	imageOrigin string
	// bare leaves out the favicon, the logo and the script, for the one
	// page of normal mode, which does not serve the setup pages' assets.
	bare bool
	// face shows the happy face beside the title, in place of the logo,
	// for a screen that ends a half.
	face bool
}

// frame is what layout.html reads.
type frame struct {
	CSS template.CSS
	// Assets links the favicon, shows the logo and loads the script, from
	// AssetsPath.
	Assets bool
	// Face shows the happy face in place of the logo.
	Face  bool
	Trail []link
	Step  string
	Page  any
}

// link is a link on a page. Away marks one that leaves PullCue, which opens
// in a new tab.
type link struct {
	URL  string
	Text string
	Away bool
}

// guide is the install guide, which the setup pages link to.
const guide = "https://pullcue.dev/docs/installation/"

// The links to the install guide's pages. Every one is in guideLinks, which
// a test compares with docs/installation.
var (
	installGuide    = link{URL: guide, Text: "Install guide", Away: true}
	howToStore      = link{URL: guide + "secrets/", Text: "How to add them", Away: true}
	howToLeave      = link{URL: guide + "verify/#1-remove-the-setup-token", Text: "How to remove it", Away: true}
	byHandGuide     = link{URL: guide + "github-app-manual/", Text: "How an enterprise registers the GitHub App", Away: true}
	troubleshooting = link{URL: guide + "troubleshooting/", Text: "Troubleshooting", Away: true}
	howToFixStore   = link{URL: guide + "troubleshooting/", Text: "How to fix the data store", Away: true}
	changeStore     = link{URL: guide + "datastore/#changing-to-the-other-store", Text: "Change data store", Away: true}
	slackGrid       = link{URL: guide + "slack-app/#enterprise-grid", Text: "How that works", Away: true}
	guideLinks      = []link{installGuide, howToStore, howToLeave, byHandGuide, troubleshooting, howToFixStore, changeStore, slackGrid}
)

// secretBlock is a block of secrets as a page shows it: its lines, in the
// box whose element ID is ID, for its Copy button, and Download, the same as
// a data: address, saving them as File.
type secretBlock struct {
	ID       string
	Lines    string
	File     string
	Download template.URL
}

// newBlock is the block of lines, downloaded as file.
func newBlock(lines, file string) *secretBlock {
	return &secretBlock{ID: strings.TrimSuffix(file, ".env"), Lines: lines, File: file, Download: dataURL(lines)}
}

// Rows is how many rows the block's box needs.
func (b secretBlock) Rows() int { return strings.Count(b.Lines, "\n") + 1 }

// render writes a page, and logs a failure to draw or write it.
func (w *Wizard) render(rw http.ResponseWriter, status int, s screen) {
	if err := writePage(rw, status, s); err != nil {
		w.d.Log.Warn("could not write a setup page", "page", s.file, "err", err)
	}
}

// referrerPolicy is the setup pages' referrer policy, in the header and in
// the layout's meta element. With "same-origin" a browser sends no referrer
// to GitHub, Slack or anywhere else, whether it follows a link there or
// loads an image from there, and sends the page's own origin in the
// Origin header of a form posting back to PullCue, which the Origin check
// needs. "no-referrer" would make that Origin "null": the Fetch standard
// sets it so for any POST that is not a CORS request, a form's included,
// even to the same origin.
const referrerPolicy = "same-origin"

// writePage draws a page, then writes it with headers that keep it out of
// caches and out of other sites' referrers. A page that cannot be drawn is
// answered 500, with the same headers.
func writePage(rw http.ResponseWriter, status int, s screen) error {
	h := rw.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", referrerPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", contentPolicy(s.formTarget, s.imageOrigin, !s.bare))
	var page bytes.Buffer
	err := fmt.Errorf("no screen named %q", s.file)
	if t, ok := templates[s.file]; ok {
		err = t.Execute(&page, frame{CSS: stylesheet, Assets: !s.bare, Face: s.face, Trail: s.trail, Step: s.step, Page: s.data})
	}
	if err != nil {
		http.Error(rw, "The page could not be drawn.", http.StatusInternalServerError)
		return err
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	rw.WriteHeader(status)
	_, err = rw.Write(page.Bytes())
	return err
}

// contentPolicy is a page's content security policy. It allows the inline
// stylesheet, forms posting to the same origin or to the one form target,
// and, when the page uses them, the script and images from PullCue's own
// address, with images from the one image origin too. No inline script is
// allowed.
func contentPolicy(formTarget, imageOrigin string, assets bool) string {
	formAction := "'self'"
	if formTarget != "" {
		formAction += " " + formTarget
	}
	own := ""
	if assets {
		own = "script-src 'self'; img-src 'self'"
		if imageOrigin != "" {
			own += " " + imageOrigin
		}
		own += "; "
	}
	return "default-src 'none'; style-src 'unsafe-inline'; " + own + "form-action " + formAction + "; base-uri 'none'; frame-ancestors 'none'"
}

// AssetsPath is where the setup pages' script, favicon, icons and
// screenshots are served.
const AssetsPath = Path + "/assets/"

// asset is a file the setup pages use, as it is served.
type asset struct {
	body        []byte
	contentType string
	// etag names the content, so that a browser can ask whether its copy is
	// still the one served.
	etag string
}

func newAsset(body []byte, contentType string) asset {
	return asset{body, contentType, fmt.Sprintf(`"%x"`, sha256.Sum256(body))}
}

// slackIcon is the name of the Slack App's icon among the assets.
const slackIcon = "slack-icon.png"

// assetFiles are the assets by the name they are served at. No other name
// is served.
var assetFiles = map[string]asset{
	"favicon.svg":         newAsset(mustRead(assets.FS, "favicons/favicon.svg"), "image/svg+xml"),
	"favicon-32x32.png":   newAsset(mustRead(assets.FS, "favicons/favicon-32x32.png"), "image/png"),
	"icon.svg":            newAsset(mustRead(assets.FS, "icon.svg"), "image/svg+xml"),
	"github-icon.png":     newAsset(mustRead(assets.FS, "github-icon.png"), "image/png"),
	slackIcon:             newAsset(mustRead(assets.FS, "icon.png"), "image/png"),
	"slack-app-token.png": newAsset(mustRead(assets.FS, "screenshots/slack-app-token.png"), "image/png"),
	"slack-bot-token.png": newAsset(mustRead(assets.FS, "screenshots/slack-bot-token.png"), "image/png"),
	"setup.js":            newAsset(mustRead(pageFS, "pages/setup.js"), "text/javascript; charset=utf-8"),
}

// Asset serves GET /setup/assets/{name}: one of the assets, to anyone, since
// the sign-in form uses them and none is a secret. A browser may keep one,
// but asks each time whether it has changed, and gets a 304 if not: a page of
// a new version of PullCue must never run the script of the old one.
func Asset(rw http.ResponseWriter, r *http.Request) {
	a, ok := assetFiles[r.PathValue("name")]
	if !ok {
		http.NotFound(rw, r)
		return
	}
	h := rw.Header()
	h.Set("Content-Type", a.contentType)
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", a.etag)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	http.ServeContent(rw, r, "", time.Time{}, bytes.NewReader(a.body))
}

// ToPage serves GET /setup/, which leads to the setup page.
func ToPage(rw http.ResponseWriter, r *http.Request) {
	http.Redirect(rw, r, Path, http.StatusSeeOther)
}
