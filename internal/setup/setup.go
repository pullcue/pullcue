// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package setup serves the setup page, which PullCue shows in setup mode,
// where the GitHub App and the Slack App are created. It keeps what was done
// there, so that a restart does not lose it, and never a credential: whoever
// runs PullCue stores each app's credentials, and PullCue reads them when it
// starts.
package setup

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// Path is the setup page's own path.
const Path = "/setup"

// recheckTimeout bounds the calls to GitHub and Slack made while a page is
// drawn, all of them together. Only a test changes it.
var recheckTimeout = 15 * time.Second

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
	// Owner is the organisation or account that will own the GitHub App.
	Owner string
	// GitHubWeb and GitHubAPI are the GitHub host's site and REST API.
	GitHubWeb string
	GitHubAPI string
	// SlackAPI is Slack's Web API root with a trailing slash. Empty means
	// Slack's own.
	SlackAPI string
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
	// calls them when the last check could not reach the service, and
	// RecheckGitHub also when the GitHub App was public, or GitHub did not
	// say, or it had more permissions than PullCue needs.
	RecheckGitHub func(context.Context) githubapp.AppCheck
	RecheckSlack  func(context.Context) slackapp.Check
	// NewApp returns the client that calls GitHub as an app created from
	// the setup page, for the install check. pem is the private key as
	// GitHub gave it.
	NewApp func(appID int64, pem string) (*githubapp.App, error)

	// Store is PullCue's data store. Without its Open there is none, and the
	// setup home does not mention one.
	Store Store

	Now func() time.Time
	Log *slog.Logger
}

// Wizard serves the setup pages and the paths that answer differently while
// PullCue is in setup mode. It keeps in memory the latest check of each
// half, the manifest flow's states, the owner's account once GitHub has
// named it, an app created from the pages: its credentials for up to an
// hour, and its names and what its install check found until PullCue
// restarts, a sign of an app it cannot check, and
// where the Slack bot connects once a check of the two tokens has passed,
// until PullCue restarts. Of a Slack App created from the pages it keeps the
// states of its install, its secrets for up to an hour, and which one it is,
// how far its setup got and what the check of its tokens found until PullCue
// restarts. It never keeps a token someone typed in. That is enough because
// setup mode runs as one copy. What was done is also kept in the data store,
// as facts and without any secret: see keepProgress.
type Wizard struct {
	d         Deps
	origin    string
	secure    bool
	registrar *githubapp.Registrar
	// noSuchForm asks GitHub whether an enterprise's registration form is
	// missing, so that nobody has the enterprise's name. Tests replace it.
	noSuchForm func(ctx context.Context, form string) (bool, error)
	// after calls a function once a duration has passed. Tests replace it.
	after func(time.Duration, func())

	mu     sync.Mutex
	github *githubapp.AppCheck
	// public is the warning that the app the stored variables name is
	// public, if it was when GitHub last said, and nil otherwise.
	public  *githubapp.PublicWarning
	slack   *slackapp.Check
	owner   *githubapp.Account
	states  map[string]time.Time
	created *createdApp
	// earlierRuns are the apps created in this run and then replaced by
	// another, by ID, while PullCue still holds their keys, so that it can
	// tell when GitHub no longer knows them.
	earlierRuns map[int64]earlierRun
	// checked is where the bot connected in the last Slack check of two
	// tokens that passed, in this run. It is cleared when a Slack App is
	// created or installed, so that the later of the two decides the card.
	checked *connection
	// slackRun is the Slack App created in this run, slackStates the states
	// of its install links, and slackCreating the creation under way.
	slackRun      *slackRun
	slackStates   map[string]time.Time
	slackCreating *slackCreation
	// slackUnfinished is the last Slack App that Slack created and PullCue
	// could not finish, until one is created. It exists and has to be
	// deleted.
	slackUnfinished *existingSlackApp
	// store reads and writes the setup progress in the data store, and is nil
	// until the store is open. storeErr is why it is not, and nil if it is.
	store    Progress
	storeErr error
	// progress is what was done on the setup page: what the data store held,
	// with what this run has changed. Its parts are replaced, never changed.
	// progressRead is set once the data store was read, changed says which
	// parts this run has changed, unsaved that the data store lacks a change,
	// and saving is the saving under way, if there is one.
	progress     records.SetupProgress
	progressRead bool
	changed      progressParts
	unsaved      bool
	saving       *progressSave
}

// New returns the wizard. If the data store is open, it first reads what was
// done on the setup page before.
func New(ctx context.Context, d Deps) *Wizard {
	w := &Wizard{d: d, github: d.GitHubCheck, slack: d.SlackCheck, storeErr: d.Store.Err,
		registrar: githubapp.NewRegistrar(d.GitHubAPI), after: func(d time.Duration, f func()) { time.AfterFunc(d, f) }, states: map[string]time.Time{}, slackStates: map[string]time.Time{}}
	w.noSuchForm = w.registrar.NoSuchForm
	if d.GitHubCheck != nil {
		w.public = publicWarning(d.GitHubWeb, *d.GitHubCheck, nil)
	}
	if u, err := url.Parse(d.BaseURL); err == nil {
		w.origin = origin(u)
		w.secure = u.Scheme == "https"
	}
	if d.Store.Err == nil {
		w.openStore(ctx)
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

// States returns each half's state, as its variables and their latest
// check give it.
func (w *Wizard) States() (github, slack HalfState) {
	gc, sc := w.checks()
	return githubView(w.d.GitHub, gc).HalfState, slackView(w.d.Slack, sc).HalfState
}

// checks returns the latest check of each half. A check is replaced, never
// changed, so the two may be read without the lock.
func (w *Wizard) checks() (*githubapp.AppCheck, *slackapp.Check) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.github, w.slack
}

// recheck checks again each complete half asked for, the GitHub half if
// github is set and the Slack half if slack is, whose last check could not
// reach the service, or found the GitHub App public, could not tell, or found
// more permissions than PullCue needs. The caller bounds ctx.
func (w *Wizard) recheck(ctx context.Context, github, slack bool) {
	w.mu.Lock()
	gh := github && w.d.GitHub.Complete() && w.d.RecheckGitHub != nil && (w.github == nil || githubAgain(*w.github))
	sl := slack && w.d.Slack.Complete() && w.d.RecheckSlack != nil && (w.slack == nil || slackUnreached(*w.slack))
	w.mu.Unlock()
	if !gh && !sl {
		return
	}
	if gh {
		c := w.d.RecheckGitHub(ctx)
		w.mu.Lock()
		w.github = &c
		w.public = publicWarning(w.d.GitHubWeb, c, w.public)
		w.mu.Unlock()
	}
	if sl {
		c := w.d.RecheckSlack(ctx)
		w.mu.Lock()
		w.slack = &c
		w.mu.Unlock()
	}
}

// home is what the setup home shows: above all else the warnings that a
// GitHub App is public, then the banner that says PullCue is in setup mode
// and how to leave it, a card for each half, the section on the data store
// and the link to the install guide. Trouble links to the guide's page that
// says what to do when GitHub refuses to make the GitHub App private, and
// Leave to the one that says how to remove the setup token.
type home struct {
	Public  []githubapp.PublicWarning
	Trouble link
	Leave   link
	Cards   []card
	Store   *storeSection
	Guide   link
}

// message is what a short answer shows, drawn from message.html.
type message struct {
	Title string
	Lines []string
	// Links are links shown below the lines.
	Links []link
}

// Page serves GET /setup, the setup home: the sign-in form to a browser
// that is not signed in, and otherwise a card for each half, which leads to
// the half's own screens. The home has no form of its own.
func (w *Wizard) Page(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), recheckTimeout)
	defer cancel()
	run := w.installCheck(ctx)
	w.recheck(ctx, true, true)
	w.openStore(ctx)
	gc, sc := w.checks()
	slack, before := w.slackMade(w.d.Now()), w.remembered()
	checked, checkSaved := w.slackChecked()
	var slackName *link
	switch {
	case slack != nil:
		slackName = w.slackPill(slack.app.ID)
	case before.slack != nil:
		slackName = w.slackPill(before.slack.ID)
	}
	githubSection := githubCard(w.d.GitHubWeb, w.d.Owner, githubView(w.d.GitHub, gc), gc, run, before.github, w.installedUnchecked())
	githubSection.Earlier = w.earlierApps(ctx)
	w.render(rw, http.StatusOK, screen{file: "home", data: home{
		Public:  w.publicWarnings(run),
		Trouble: troubleshooting,
		Leave:   howToLeave,
		Cards: []card{
			githubSection,
			slackCard(slackView(w.d.Slack, sc), sc, checked, checkSaved, slack, before, slackName),
		},
		Store: w.storeSection(),
		Guide: installGuide,
	}})
}

// Webhook serves GitHub's webhooks in setup mode. It answers 503, so that
// GitHub records a failure and PullCue asks for the webhook again once it
// runs normally.
func (w *Wizard) Webhook(rw http.ResponseWriter, r *http.Request) {
	w.d.Log.Debug("webhook not handled in setup mode", "event", r.Header.Get("X-GitHub-Event"),
		"github_delivery", r.Header.Get("X-GitHub-Delivery"), "status", http.StatusServiceUnavailable)
	rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
	rw.WriteHeader(http.StatusServiceUnavailable)
	_, _ = rw.Write([]byte("PullCue is being set up\n"))
}

// Callback serves the path for linking an account in setup mode, which cannot
// link anyone.
func (w *Wizard) Callback(rw http.ResponseWriter, _ *http.Request) {
	w.d.Log.Info("GitHub account not linked", "reason", "PullCue is in setup mode", "status", http.StatusServiceUnavailable)
	w.render(rw, http.StatusServiceUnavailable, screen{file: "message", data: message{
		Title: "PullCue is being set up",
		Lines: []string{"Nothing was linked. Once PullCue is set up, run /pullcue connect again."},
	}})
}

// Installed serves the address GitHub sends the owner to after installing
// the app. In setup mode it leads to the screen that says where the app is
// installed. It reads no parameter, since anyone can forge them, and passes
// none on.
func (w *Wizard) Installed(rw http.ResponseWriter, r *http.Request) {
	http.Redirect(rw, r, InstallationsPath, http.StatusSeeOther)
}

// UninstalledPage is the page for the person whose installation of the GitHub
// App PullCue removed because their account does not own it. owner is the login
// of the account that owns the app, or "" if it is not known. GitHub does not
// say whether two accounts are in one enterprise, so the page says what holds
// if they are.
func UninstalledPage(rw http.ResponseWriter, account, owner string) {
	lines := []string{"PullCue doesn't support multiple organisations for one PullCue installation, and will now uninstall itself from " + account + "."}
	if owner != "" {
		lines = append(lines, "This PullCue serves "+owner+", which owns the GitHub App.")
	}
	lines = append(lines, "If this account and the one that owns the GitHub App are organisations of one GitHub enterprise, one PullCue can serve them all. For that, the enterprise has to own the GitHub App.")
	_ = writePage(rw, http.StatusOK, screen{file: "message", bare: true, data: message{Title: "PullCue does not serve this account", Lines: lines, Links: []link{byHandGuide}}})
}

// InstalledPage serves the address GitHub sends the owner to after
// installing the app, in normal mode: PullCue is running and follows the
// installation without a restart. It reads no parameter; the page for an
// installation PullCue removed is UninstalledPage. Normal mode serves none of
// the setup pages' assets, so the page uses none.
func InstalledPage(rw http.ResponseWriter, _ *http.Request) {
	_ = writePage(rw, http.StatusOK, screen{file: "message", bare: true, data: message{
		Title: "PullCue is installed",
		Lines: []string{"GitHub has saved the installation, and PullCue follows it without a restart. You can close this tab."},
	}})
}
