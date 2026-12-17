// Package setup serves the setup page, which PullCue shows in setup mode
// until both the GitHub App and the Slack App are working. It stores
// nothing: whoever runs PullCue stores each app's credentials, and PullCue
// reads them when it starts.
package setup

import (
	"context"
	"embed"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/slackapp"
)

//go:embed pages/page.html
var pageFS embed.FS

var pageTemplate = template.Must(template.ParseFS(pageFS, "pages/page.html"))

// Path is the setup page's own path.
const Path = "/setup"

// recheckTimeout bounds a check made again when the page is drawn.
const recheckTimeout = 15 * time.Second

// Half is what PullCue's configuration holds of one half: the GitHub App's
// variables or the Slack App's.
type Half struct {
	// Names are the half's variables, in the order the page lists them.
	Names []string
	// Missing are those of Names that are not set.
	Missing []string
	// Invalid are the reasons why variables that are set cannot be used. Each
	// names its variable and holds no part of the value.
	Invalid []string
}

// notSetUp reports whether none of the half's variables is set.
func (h Half) notSetUp() bool { return len(h.Invalid) == 0 && len(h.Missing) == len(h.Names) }

// Complete reports whether every one of the half's variables is set and
// usable, so that its credentials can be checked.
func (h Half) Complete() bool { return len(h.Invalid) == 0 && len(h.Missing) == 0 }

// Deps is what the wizard is given.
type Deps struct {
	// BaseURL is PullCue's address, with no trailing slash.
	BaseURL string
	// Owner is the organization or account that will own the GitHub App.
	Owner string
	// GitHubWeb and GitHubAPI are the GitHub host's site and REST API.
	GitHubWeb string
	GitHubAPI string
	// Token is the setup token that signing in asks for.
	Token string
	// GitHubSpec and SlackSpec are what this release needs of each app.
	GitHubSpec githubapp.Spec
	SlackSpec  slackapp.Spec

	// GitHub and Slack are what the configuration holds of each half.
	GitHub Half
	Slack  Half
	// GitHubCheck and SlackCheck are what the check made at startup found,
	// for a complete half. They are nil for any other half.
	GitHubCheck *githubapp.AppCheck
	SlackCheck  *slackapp.Check
	// RecheckGitHub and RecheckSlack check a complete half again. The page
	// calls them when the last check could not reach the service.
	RecheckGitHub func(context.Context) githubapp.AppCheck
	RecheckSlack  func(context.Context) slackapp.Check

	Now func() time.Time
	Log *slog.Logger
}

// Wizard serves the setup page and the paths that answer differently while
// PullCue is in setup mode. It keeps the latest check of each half in
// memory, which is enough because setup mode runs as one copy.
type Wizard struct {
	d      Deps
	origin string
	secure bool

	mu     sync.Mutex
	github *githubapp.AppCheck
	slack  *slackapp.Check
}

// New returns the wizard.
func New(d Deps) *Wizard {
	w := &Wizard{d: d, github: d.GitHubCheck, slack: d.SlackCheck}
	if u, err := url.Parse(d.BaseURL); err == nil {
		w.origin = origin(u)
		w.secure = u.Scheme == "https"
	}
	return w
}

// origin is the base URL's origin as a browser sends it in the Origin
// header: the host in lower case, and no port when it is the scheme's
// default.
func origin(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	defaultPort := map[string]string{"https": "443", "http": "80"}[u.Scheme]
	if port := u.Port(); port != "" && port != defaultPort {
		host += ":" + port
	}
	return u.Scheme + "://" + host
}

// State is one half's state, as the page shows it and the log names it.
type State string

// The three states of a half.
const (
	NotSetUp State = "not set up"
	Working  State = "working"
	Wrong    State = "wrong"
)

// HalfState is one half's state and, when it is wrong, the reasons why.
type HalfState struct {
	State   State
	Reasons []string
}

// States returns each half's state, as the setup page would show it now.
func (w *Wizard) States() (github, slack HalfState) {
	g, s := w.views()
	return g.HalfState, s.HalfState
}

// views returns what the page shows of each half.
func (w *Wizard) views() (github, slack halfView) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return githubView(w.d.GitHub, w.github), slackView(w.d.Slack, w.slack)
}

// recheck checks again each complete half whose last check could not reach
// the service.
func (w *Wizard) recheck(ctx context.Context) {
	w.mu.Lock()
	gh := w.d.GitHub.Complete() && w.d.RecheckGitHub != nil && (w.github == nil || githubUnreached(*w.github))
	sl := w.d.Slack.Complete() && w.d.RecheckSlack != nil && (w.slack == nil || slackUnreached(*w.slack))
	w.mu.Unlock()
	if !gh && !sl {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, recheckTimeout)
	defer cancel()
	if gh {
		c := w.d.RecheckGitHub(ctx)
		w.mu.Lock()
		w.github = &c
		w.mu.Unlock()
	}
	if sl {
		c := w.d.RecheckSlack(ctx)
		w.mu.Lock()
		w.slack = &c
		w.mu.Unlock()
	}
}

// page is what one page shows.
type page struct {
	Title string
	Lines []string
	// SignIn shows the sign-in form, and Refused the line saying the token
	// was wrong.
	SignIn  bool
	Refused bool
	// Halves are the two sections of the setup page.
	Halves []halfView
	Note   string
}

// Page serves GET /setup: the sign-in form to a browser that is not signed
// in, and otherwise the state of each half.
func (w *Wizard) Page(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	w.recheck(r.Context())
	g, s := w.views()
	w.render(rw, http.StatusOK, page{
		Title: "Set up PullCue",
		Lines: []string{
			"PullCue is in setup mode. Each half below ends with a block of lines to store where you keep secrets. Restart PullCue after storing one.",
			"Once both halves are working, PullCue leaves setup mode and this page stops answering.",
		},
		Halves: []halfView{g, s},
	})
}

// Webhook serves GitHub's webhooks in setup mode. It answers 503, so that
// GitHub records a failure and PullCue asks for the webhook again once it
// runs normally.
func (w *Wizard) Webhook(rw http.ResponseWriter, r *http.Request) {
	w.d.Log.Info("webhook not handled in setup mode", "event", r.Header.Get("X-GitHub-Event"),
		"delivery", r.Header.Get("X-GitHub-Delivery"), "status", http.StatusServiceUnavailable)
	rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
	rw.WriteHeader(http.StatusServiceUnavailable)
	_, _ = rw.Write([]byte("PullCue is being set up\n"))
}

// Callback serves the account-linking callback in setup mode, which cannot
// link anyone.
func (w *Wizard) Callback(rw http.ResponseWriter, _ *http.Request) {
	w.d.Log.Info("linking callback", "outcome", "setup mode", "status", http.StatusServiceUnavailable)
	w.render(rw, http.StatusServiceUnavailable, page{
		Title: "PullCue is being set up",
		Lines: []string{"Nothing was linked. Once PullCue is set up, run /pullcue connect again."},
	})
}

// Installed serves the address GitHub sends the owner to after installing
// the app. In setup mode it is the setup page, which lists the
// installations. It reads no parameter, since anyone can forge them.
func (w *Wizard) Installed(rw http.ResponseWriter, r *http.Request) {
	http.Redirect(rw, r, Path, http.StatusSeeOther)
}

// render writes a page with headers that keep it out of caches and
// referrers, and allow nothing but its own style and a form posting to the
// same origin.
func (w *Wizard) render(rw http.ResponseWriter, status int, p page) {
	h := rw.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	rw.WriteHeader(status)
	if err := pageTemplate.Execute(rw, p); err != nil {
		w.d.Log.Warn("could not write a setup page", "err", err)
	}
}
