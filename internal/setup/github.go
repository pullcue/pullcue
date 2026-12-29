// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// The setup pages' GitHub paths.
const (
	// GitHubPath is the GitHub half's first screen, which creates the app.
	GitHubPath = Path + "/github"
	// CreatedPath is where GitHub sends the owner back after creating the
	// app from the manifest, with the code to exchange.
	CreatedPath = Path + "/github/created"
	// SecretsPath is the screen that shows the new app's block of secrets.
	SecretsPath = Path + "/github/secrets"
	// SavedPath is where "I have saved it" posts.
	SavedPath = Path + "/github/saved"
	// InstallPath is the screen that leads to the app's install page on
	// GitHub.
	InstallPath = Path + "/github/install"
	// InstallationsPath is the screen that says where the app is installed
	// and what it can see. GitHub's redirect after installing leads to it.
	InstallationsPath = Path + "/github/installed"
	// ManualPath is the screen that leads through registering the app by
	// hand.
	ManualPath = Path + "/github/manual"
	// ByHandPath is where that screen's "I have saved it" posts.
	ByHandPath = ManualPath + "/saved"
	// HelpPath is the screen that answers what can go wrong with the GitHub
	// App.
	HelpPath = Path + "/github/help"
)

// heldFor is how long the credentials of an app created from the setup
// pages are held: its block is shown until the owner says it is saved or for
// this long, and its ID and key are kept for the install check for this
// long. It is also how long a manifest flow's state is good for, and how
// long GitHub takes the code. What PullCue holds of a Slack App, and the
// state of its install, last as long.
const heldFor = time.Hour

// appAddresses are the addresses the GitHub App's registration points at,
// under PullCue's base URL.
func appAddresses(baseURL string, spec githubapp.Spec) githubapp.Addresses {
	return githubapp.Addresses{
		Homepage: githubapp.Homepage,
		Webhook:  baseURL + spec.WebhookPath,
		Callback: baseURL + spec.CallbackPath,
		Redirect: baseURL + CreatedPath,
		Setup:    baseURL + githubapp.InstalledPath,
	}
}

// createdApp is an app created from the setup pages, held in memory only.
// Its names, whether its block was saved, and what its install check found
// are kept until PullCue restarts. Its credentials are not: see heldFor.
type createdApp struct {
	// app is the app and its credentials. Once the owner has saved the
	// block, or heldFor has passed, only its names remain.
	app   githubapp.CreatedApp
	at    time.Time
	saved bool
	// expired is set once heldFor has passed, and the credentials with it.
	expired bool
	// client calls GitHub as the app, for the install check. It holds the
	// app's ID and key until heldFor has passed. clientErr is why there is
	// none.
	client    *githubapp.App
	clientErr error
	// found is what the last install check that reached GitHub found, and
	// installed whether any check found the app installed.
	found     []githubapp.InstallationCheck
	installed bool
	// deleted says GitHub knew no such app when it was last asked and
	// answered. It is a mark and no more: GitHub may not know an app it has
	// only just created, so the app and its credentials are kept, and a
	// later check that succeeds clears it.
	deleted bool
	// public is the warning that the app is public, if it was when GitHub
	// last said, and nil otherwise. It goes when the client does: PullCue
	// asks GitHub nothing more about the app then.
	public *githubapp.PublicWarning
	// ignored are the installations the last install check found on accounts
	// other than the app's owner, which PullCue does not serve.
	ignored []githubapp.Installation
}

// names is the app without its credentials.
func names(a githubapp.CreatedApp) githubapp.CreatedApp {
	return githubapp.CreatedApp{ID: a.ID, Slug: a.Slug, Name: a.Name, Owner: a.Owner, HTMLURL: a.HTMLURL}
}

// createScreen is what the GitHub half's first screen shows, in its order.
type createScreen struct {
	// Owner is the account that will own the app, and AppName the name
	// GitHub is asked to give it, as GitHub writes the account's login once
	// it has named the account. Personal says the owner is a personal
	// account, once GitHub has said so, and OwnerPage links to the account
	// on GitHub.
	Owner     string
	AppName   string
	Personal  bool
	OwnerPage link
	// Exists is the notice that an app already exists, if one does.
	Exists *existingApp
	// FormURL is the address the manifest is posted to, with the state in
	// its query, and Manifest the manifest. NoCreate stands in place of the
	// button when there is no form.
	FormURL  string
	Manifest string
	NoCreate string
}

// existingApp is an app that already exists, which the person deletes
// before creating another: its name and its settings page on GitHub, when
// PullCue knows them.
type existingApp struct {
	Name     string
	Settings string
}

// GitHubPage serves GET /setup/github, the GitHub half's first screen: the
// button that creates an app for one account, and the way to create one for an
// enterprise, with a notice to delete the app that already
// exists, if one does. Like the home, it checks the stored GitHub variables
// again if their last check is worth making again, so that the notice can
// name the app, and it checks the app created in this run, so that there is
// no notice for one deleted since. It leaves the Slack half alone.
func (w *Wizard) GitHubPage(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), recheckTimeout)
	defer cancel()
	p := &createScreen{Owner: w.d.Owner, AppName: githubapp.AppName(w.d.Owner)}
	target := w.createForm(ctx, w.d.Now(), p)
	p.Exists = w.existing(ctx, false)
	w.render(rw, http.StatusOK, screen{file: "github-create", data: p,
		trail: githubTrail, step: "Step 1 of 4", formTarget: target})
}

// githubTrail leads from the GitHub half's screens to the setup home.
var githubTrail = []link{{URL: Path, Text: "Setup home"}, {Text: "GitHub App"}}

// secretsScreen is what the screen that saves the new app's secrets shows:
// the block while it may be shown, and otherwise why it is not. App is nil
// when PullCue holds no app created in this run.
type secretsScreen struct {
	App   *link
	Block *secretBlock
	// ID is the app's ID, which "I have saved it" posts.
	ID int64
	// Saved says the block was saved, and Expired that the hour to save it
	// passed first.
	Saved   bool
	Expired bool
	// Store links to the install guide's page on storing secrets.
	Store link
	// Earlier are the GitHub Apps created here before this one that may still
	// exist.
	Earlier []earlierApp
}

// SecretsPage serves GET /setup/github/secrets, the screen that shows the
// block of secrets of the app created in this run, until it is saved or for
// an hour after the app was created. It is the only answer that holds the
// block.
func (w *Wizard) SecretsPage(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	p := secretsScreen{Store: howToStore}
	ctx, cancel := context.WithTimeout(r.Context(), recheckTimeout)
	defer cancel()
	p.Earlier = w.earlierApps(ctx)
	if run := w.made(w.d.Now()); run != nil {
		p.App, p.ID = runApp(run), run.app.ID
		p.Saved, p.Expired = run.saved, run.expired
		if !run.saved && !run.expired {
			p.Block = newBlock(githubBlock(run.app), githubBlockFile)
		}
	}
	w.render(rw, http.StatusOK, screen{file: "github-secrets", data: p, trail: githubTrail, step: "Step 2 of 4"})
}

// installScreen is what the screen that leads to the app's install page
// shows. App is nil when PullCue holds no app created in this run.
type installScreen struct {
	App *link
	// Settings is the app's settings page on GitHub, where its icon is
	// uploaded, or "" when PullCue does not know where it is.
	Settings string
	// Icon is the address of the icon GitHub generated for the app, which it
	// keeps serving after a logo is uploaded, or "" when PullCue does not
	// know it.
	Icon string
	// InstallURL is the app's install page on GitHub, and Check where to
	// see what the app can see once it is installed.
	InstallURL string
	Check      string
}

// InstallPage serves GET /setup/github/install, the screen that leads to
// the install page on GitHub of the app created in this run, with an
// optional step that gives the app its icon. The browser loads the
// icon GitHub generated for the app from GitHub, so this page's policy
// allows images from there. It holds no secret.
func (w *Wizard) InstallPage(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	var p installScreen
	var iconOrigin string
	if run := w.made(w.d.Now()); run != nil {
		p.App = runApp(run)
		p.Settings = run.app.Owner.AppSettingsURL(w.d.GitHubWeb, run.app.Slug)
		p.Icon, iconOrigin = generatedIcon(w.d.GitHubWeb, run.app.Slug)
		p.InstallURL = appPage(w.d.GitHubWeb, run.app.Slug) + "/installations/new"
		p.Check = InstallationsPath
	}
	w.render(rw, http.StatusOK, screen{file: "github-install", data: p, trail: githubTrail, step: "Step 3 of 4", imageOrigin: iconOrigin})
}

// runApp is the name of the app created in this run, as a pill that links
// to the app on GitHub.
func runApp(run *createdApp) *link {
	return &link{URL: run.app.HTMLURL, Text: appName(run.app.Name, run.app.Slug), Away: true}
}

// continuePath is the screen the GitHub card's Continue button leads to for
// the app created in this run: the block until it is saved, and then
// installing.
func continuePath(run *createdApp) string {
	if run.saved {
		return InstallPath
	}
	return SecretsPath
}

// existing is the app that already exists, checked first where that may
// tell more: the one created in this run, or else the one the stored
// variables name, or else the one remembered from before PullCue last
// started. An app GitHub does not know is passed over, for the one
// remembered if that is another. With none of them, it
// is an app PullCue cannot name, if there is a sign of one that it cannot
// check. askOwner says to ask GitHub about the owner's account if the app
// remembered needs it and no answer is known, which a page that has just
// asked does not do a second time. The caller bounds ctx.
func (w *Wizard) existing(ctx context.Context, askOwner bool) *existingApp {
	run := w.installCheck(ctx)
	w.recheck(ctx, true, false)
	if run != nil && !run.deleted {
		return &existingApp{Name: appName(run.app.Name, run.app.Slug), Settings: run.app.Owner.AppSettingsURL(w.d.GitHubWeb, run.app.Slug)}
	}
	before := w.remembered().github
	known := func() *existingApp {
		if before.Deleted {
			return nil
		}
		return &existingApp{Name: appName(before.Name, before.Slug), Settings: w.rememberedSettings(ctx, before, askOwner)}
	}
	if w.d.GitHub.notSetUp() {
		if before != nil && !before.Deleted {
			return known()
		}
		if w.installedUnchecked() {
			return &existingApp{}
		}
		return nil
	}
	c, _ := w.checks()
	e := &existingApp{}
	switch {
	case c == nil:
	case c.NoSuchApp():
		if before != nil && before.ID != c.AppID {
			return known()
		}
		return nil
	case c.Accepted():
		e.Name = appName(c.Registration.Name, c.Registration.Slug)
		e.Settings = c.Registration.Owner.AppSettingsURL(w.d.GitHubWeb, c.Registration.Slug)
	}
	return e
}

// createForm fills in the Create button's form, or the line that stands in
// its place, and returns the form's address without its query, for the
// page's content security policy.
func (w *Wizard) createForm(ctx context.Context, now time.Time, st *createScreen) string {
	if w.d.Owner == "" {
		st.NoCreate = "Set PULLCUE_GITHUB_OWNER to the one that will own the GitHub App, then restart PullCue. The button to create it appears here once that is set."
		return ""
	}
	owner, problem := w.ownerAccount(ctx)
	if problem != "" {
		st.NoCreate = problem
		return ""
	}
	state := rand.Text()
	form, err := githubapp.ManifestFormURL(w.d.GitHubWeb, owner, state)
	if err != nil {
		st.NoCreate = sentence(err.Error()) + " Set PULLCUE_GITHUB_OWNER to an organisation or a personal account, then restart PullCue."
		return ""
	}
	u, err := url.Parse(form)
	if err != nil {
		st.NoCreate = "The address of GitHub's form could not be read. Check PULLCUE_GITHUB_HOST."
		return ""
	}
	w.keepState(w.states, state, now)
	st.Owner, st.AppName = owner.Login, githubapp.AppName(owner.Login)
	st.Personal = owner.Type == "User"
	st.OwnerPage = accountLink(w.d.GitHubWeb, owner.Login)
	st.FormURL = form
	st.Manifest = string(w.d.GitHubSpec.Manifest(githubapp.AppName(owner.Login), appAddresses(w.d.BaseURL, w.d.GitHubSpec)))
	u.RawQuery = ""
	return u.String()
}

// knownOwner is the owner's account, if GitHub has said what it is, or nil.
func (w *Wizard) knownOwner() *githubapp.Account {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.owner
}

// ownerAccount reads the owner's account from GitHub, to tell an
// organisation from a personal account, or says why it could not. The
// lookup is unauthenticated, and GitHub allows few of those, so the answer
// is kept once GitHub has given it: the owner does not change until a
// restart, and an account does not change type. The caller bounds ctx.
func (w *Wizard) ownerAccount(ctx context.Context) (githubapp.Account, string) {
	if known := w.knownOwner(); known != nil {
		return *known, ""
	}
	acct, ok, err := w.registrar.Account(ctx, w.d.Owner)
	switch {
	case err != nil:
		w.d.Log.Warn("the GitHub App's owner could not be read", "owner", w.d.Owner, "err", err)
		return acct, fmt.Sprintf("GitHub could not be asked whether %s is an organisation or a personal account: %v. This page asks again when it is reloaded.", w.d.Owner, err)
	case !ok:
		w.d.Log.Warn("the GitHub App's owner does not exist", "owner", w.d.Owner)
		return acct, fmt.Sprintf("GitHub has no account named %s. Set PULLCUE_GITHUB_OWNER to the organisation or personal account that will own the GitHub App, then restart PullCue.", w.d.Owner)
	}
	w.mu.Lock()
	w.owner = &acct
	w.mu.Unlock()
	return acct, ""
}

// keepState remembers a state in states, the GitHub flow's or the Slack
// flow's, for heldFor, and forgets those that have expired.
func (w *Wizard) keepState(states map[string]time.Time, state string, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for s, expires := range states {
		if !now.Before(expires) {
			delete(states, s)
		}
	}
	states[state] = now.Add(heldFor)
}

// takeState reports whether state is one of states, so that a page gave it
// out, and has not expired. It forgets it, so that it works once.
func (w *Wizard) takeState(states map[string]time.Time, state string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	expires, ok := states[state]
	delete(states, state)
	return ok && now.Before(expires)
}

// forgetLater has the credentials of what was created or installed at the time
// at forgotten once heldFor has passed since, also if no page is drawn by then.
func (w *Wizard) forgetLater(at time.Time) {
	// The time they are due is what counts, and not the clock when the timer
	// fires, which may have been set back.
	due := at.Add(heldFor)
	w.after(heldFor, func() {
		w.made(due)
		w.slackMade(due)
	})
}

// made returns a copy of the app created in this run, if there is one. Once
// heldFor has passed since its creation, it first forgets the app's
// credentials and the client that holds its ID and key, and keeps the rest.
func (w *Wizard) made(now time.Time) *createdApp {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dropEarlierRuns(now)
	c := w.created
	if c == nil {
		return nil
	}
	if !c.expired && !now.Before(c.at.Add(heldFor)) {
		c.app = names(c.app)
		c.expired = true
		c.client, c.clientErr, c.public, c.ignored = nil, nil, nil, nil
	}
	cp := *c
	return &cp
}

// installCheck returns a copy of the app created in this run, if there is
// one, having asked GitHub as that app where it is installed and how many
// repositories each installation covers, while PullCue still holds its key.
// It keeps what it found, or that GitHub knows no such app, and whether the
// app is public. Any other failure keeps nothing, and the next drawing asks
// again. The caller bounds ctx.
func (w *Wizard) installCheck(ctx context.Context) *createdApp {
	c := w.made(w.d.Now())
	if c == nil || c.client == nil {
		return c
	}
	chk := c.client.Check(ctx, w.d.GitHubSpec)
	w.keep(c, func(a *createdApp) {
		// Another page may have seen the hour pass since this check began.
		if !a.expired {
			a.public = publicWarning(w.d.GitHubWeb, chk, a.public)
		}
	})
	switch {
	case chk.NoSuchApp() || githubapp.IsNotFound(chk.InstallationsErr):
		w.keepDeleted(ctx, c)
	case chk.Err == nil && chk.InstallationsErr == nil:
		w.keepIgnored(c, chk.Ignored)
		w.keepFound(ctx, c, chk.Installations)
	}
	return c
}

// keepFound keeps the installations a check of the app created in this run
// found, and that the app exists.
func (w *Wizard) keepFound(ctx context.Context, c *createdApp, found []githubapp.InstallationCheck) {
	w.keep(c, func(a *createdApp) {
		a.found = found
		a.installed = a.installed || len(found) > 0
		a.deleted = false
	})
	w.mu.Lock()
	w.changeGitHubApp(c.app.ID, func(a *records.SetupGitHubApp) {
		a.Installs, a.CheckedAt, a.Deleted = keptInstalls(found), w.nowUTC(), false
	})
	w.mu.Unlock()
	w.keepProgress(ctx)
}

// keepIgnored keeps the installations a check found on accounts that do not own
// the app, unless another page has seen the hour pass since the check began:
// nothing would clear them then.
func (w *Wizard) keepIgnored(c *createdApp, ignored []githubapp.Installation) {
	w.keep(c, func(a *createdApp) {
		if !a.expired {
			a.ignored = ignored
		}
	})
}

// keepDeleted keeps that GitHub knows no such app as the one created in
// this run, and leaves the rest of what is held of it.
func (w *Wizard) keepDeleted(ctx context.Context, c *createdApp) {
	w.keep(c, func(a *createdApp) { a.deleted = true })
	w.mu.Lock()
	w.changeGitHubApp(c.app.ID, func(a *records.SetupGitHubApp) { a.Deleted = true })
	w.mu.Unlock()
	w.keepProgress(ctx)
}

// keep makes a change to c, a copy of the app created in this run, and to
// the app held, unless another app has replaced it since.
func (w *Wizard) keep(c *createdApp, change func(*createdApp)) {
	change(c)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.created != nil && w.created.app.ID == c.app.ID {
		change(w.created)
	}
}

// shownRepositories is how many of an installation's repositories its list
// shows before "more...".
const shownRepositories = 10

// installedScreen is what the screen that says where the app is installed
// shows. Which case it is decides its title and what it holds.
type installedScreen struct {
	// App is the app created in this run, or nil when PullCue holds none.
	App *link
	// Installs are the app's installations, when GitHub listed some.
	Installs []installation
	// NotInstalled says GitHub listed no installation PullCue serves, and
	// Back leads to the screen that installs the app.
	NotInstalled bool
	Back         string
	// Elsewhere says that the app is installed on accounts that do not own
	// it, which PullCue serves none of, whether or not it is installed on
	// the account that does.
	Elsewhere *elsewhere
	// Deleted is the app's name, when GitHub knows no such app.
	Deleted string
	// Problem says why PullCue could not ask GitHub, and Retry that
	// reloading the page asks again, as Reload does.
	Problem string
	Retry   bool
	Reload  string
	// Unchecked says PullCue cannot ask GitHub, because it holds no app
	// created in this run or no longer holds its key.
	Unchecked bool
	// Store links to the install guide's page on storing secrets, and
	// Trouble to its page that says how to make the app private.
	Store   link
	Trouble link
}

// elsewhere is what the screen says when the app is installed on an account
// other than its owner's: who owns the app and who has it installed, and
// where to go on GitHub to put it right.
type elsewhere struct {
	// Owner is the login of the account that owns the app, and Settings the
	// app's settings page on GitHub, if PullCue can tell where it is.
	Owner    string
	Settings string
	// Accounts are the accounts it is installed on that do not own it, and
	// More is how many are left out.
	Accounts []elsewhereAccount
	More     int
}

// elsewhereShown is how many of those accounts are named. Anyone can add to them
// while the app is public.
const elsewhereShown = 10

// elsewhereAccount is an account the app is installed on that does not own it.
type elsewhereAccount struct {
	// Login is its login or, for an enterprise, its slug.
	Login string
	// Page is the installation's page on GitHub.
	Page string
}

// elsewhereFor says what a screen or card says about installations on other
// accounts, or nil if there are none. owner is the account that owns the app
// and slug is its name in addresses on GitHub.
func elsewhereFor(web string, owner githubapp.Account, slug string, ignored []githubapp.Installation) *elsewhere {
	if len(ignored) == 0 {
		return nil
	}
	e := &elsewhere{Owner: owner.Login, Settings: owner.AppSettingsURL(web, slug)}
	shown := ignored[:min(len(ignored), elsewhereShown)]
	e.More = len(ignored) - len(shown)
	for _, i := range shown {
		e.Accounts = append(e.Accounts, elsewhereAccount{Login: i.Account.Name(), Page: i.SettingsURL(web)})
	}
	return e
}

// installation is one installation as the screen shows it: what it covers,
// the repositories PullCue read, and how to change the selection.
type installation struct {
	Line installLine
	// Shown are the first repositories' full names, and More the rest of
	// those read, behind MoreText. Beyond is how many there are past those
	// read, as "and 1,140 more", or "".
	Shown    []string
	More     []string
	MoreText string
	Beyond   string
	// Selection is "all" or "selected", and Change the installation's page
	// on GitHub. Both are empty for an installation whose repositories
	// were not read.
	Selection string
	Change    string
}

// InstallationsPage serves GET /setup/github/installed, the screen GitHub's
// redirect after installing leads to: where the app created in this run is
// installed, and the repositories each installation lets it see. It asks
// GitHub each time it is drawn, while PullCue holds the app's key, and
// keeps what it found for the setup home. For an app GitHub last said it does
// not know, it says the app was deleted. With no app created in this run, it
// keeps for the setup home that the screen was reached. It reads no
// parameter, since anyone can forge them.
func (w *Wizard) InstallationsPage(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, installedSignInPage())
		return
	}
	p := installedScreen{Store: howToStore, Trouble: troubleshooting, Back: InstallPath, Reload: InstallationsPath}
	if run := w.made(w.d.Now()); run != nil {
		p.App = runApp(run)
		w.listInstallations(r.Context(), run, &p)
		if run.deleted {
			p = installedScreen{Deleted: appName(run.app.Name, run.app.Slug)}
		}
	} else {
		p.Unchecked = true
		w.keepUnchecked(r.Context())
	}
	face := len(p.Installs) > 0
	w.render(rw, http.StatusOK, screen{file: "github-installed", data: p, trail: githubTrail, step: "Step 4 of 4", face: face})
}

// keepUnchecked keeps that there is an app that PullCue cannot check, because
// one was installed, unless an app has been created in this run: it may be that
// one.
func (w *Wizard) keepUnchecked(ctx context.Context) {
	w.mu.Lock()
	if w.created == nil {
		w.setUnchecked(w.nowUTC())
	}
	w.mu.Unlock()
	w.keepProgress(ctx)
}

// installedUnchecked reports whether there is an app that PullCue cannot
// check. The mark goes when an app is created on the setup page, so it was
// always made later than the app PullCue knows of.
func (w *Wizard) installedUnchecked() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.progress.UncheckedInstallAt.IsZero()
}

// listInstallations asks GitHub, as the app created in this run, where it
// is installed and for the start of each installation's list of
// repositories, and fills in the screen with what it found or why it could
// not ask.
func (w *Wizard) listInstallations(ctx context.Context, run *createdApp, p *installedScreen) {
	switch {
	case run.clientErr != nil:
		p.Problem = fmt.Sprintf("PullCue cannot check where the GitHub App is installed: %v. Check it in GitHub.", run.clientErr)
		return
	case run.client == nil:
		p.Unchecked = true
		return
	}
	ctx, cancel := context.WithTimeout(ctx, recheckTimeout)
	defer cancel()
	found, ignored, err := run.client.InstalledRepositories(ctx)
	if err != nil {
		if githubapp.IsNotFound(err) {
			w.keepDeleted(ctx, run)
		}
		w.d.Log.Warn("the new GitHub App's installations could not be listed", slog.Any("", run.app), "err", err)
		p.Problem = fmt.Sprintf("GitHub could not list the new GitHub App's installations: %v.", err)
		p.Retry = true
		return
	}
	checks := make([]githubapp.InstallationCheck, len(found))
	for n, f := range found {
		checks[n] = githubapp.InstallationCheck{Installation: f.Installation, Repositories: f.Total, RepositoriesErr: f.Err}
	}
	w.keepIgnored(run, ignored)
	w.keepFound(ctx, run, checks)
	p.Elsewhere = elsewhereFor(w.d.GitHubWeb, run.app.Owner, run.app.Slug, ignored)
	if len(found) == 0 {
		p.NotInstalled = true
		return
	}
	lines := installLines(w.d.GitHubWeb, checks)
	for n, f := range found {
		in := installation{Line: lines[n]}
		switch {
		case f.Suspended():
		case f.Err != nil:
			p.Retry = true
		default:
			in.Shown = f.Names[:min(len(f.Names), shownRepositories)]
			in.More = f.Names[len(in.Shown):]
			if len(in.More) > 0 {
				in.MoreText = thousands(len(in.More)) + " more..."
			}
			if beyond := f.Total - len(f.Names); beyond > 0 {
				in.Beyond = "and " + thousands(beyond) + " more"
			}
			in.Selection, in.Change = f.RepositorySelection, f.SettingsURL(w.d.GitHubWeb)
		}
		p.Installs = append(p.Installs, in)
	}
}

// thousands writes a count with a comma between each group of three
// digits, such as 1,140.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// dataURL is a block as a data: address, for the Download link, so that no
// path of PullCue's serves a secret. Safari on an iPhone does not save a file
// from a data: address, so setup.js puts a blob: address in its place.
func dataURL(block string) template.URL {
	// template.URL is safe here: the address is a base64 encoding built here.
	return template.URL("data:text/plain;charset=utf-8;base64," + base64.StdEncoding.EncodeToString([]byte(block)))
}

// sentence makes an error's text a sentence.
func sentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// Created serves the address GitHub sends the owner back to after creating
// the app, with a code and the state. It needs no sign-in: the state, which
// only the signed-in page gave out, works once, and a lost sign-in must not
// waste the code, which GitHub takes once. It exchanges the code for the
// app's credentials, holds them, and sends the owner to the screen that
// shows them, which does need the sign-in. The credentials of an app that
// another account owns are dropped: GitHub's form for a personal account
// creates the app under whoever is signed in there.
func (w *Wizard) Created(rw http.ResponseWriter, r *http.Request) {
	now := w.d.Now()
	q := r.URL.Query()
	if !w.takeState(w.states, q.Get("state"), now) {
		w.d.Log.Info("a return from GitHub to the setup page cannot be used", "reason", "it is old, was used already or is from before a restart", "status", http.StatusBadRequest)
		w.render(rw, http.StatusBadRequest, createdFailed(
			"This return from GitHub cannot be used. It was used already, it is more than an hour old, or PullCue restarted after the button was clicked.", ""))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), recheckTimeout)
	defer cancel()
	app, err := w.registrar.Convert(ctx, q.Get("code"))
	if err != nil {
		attrs := []any{"reason", "GitHub did not give the new GitHub App's credentials", "err", err, "status", http.StatusBadGateway}
		if app.ID != 0 {
			attrs = append(attrs, slog.Any("", app))
		}
		w.d.Log.Error("GitHub App not set up, but it may exist on GitHub", attrs...)
		if errors.Is(err, githubapp.ErrNoWebhookSecret) {
			w.render(rw, http.StatusBadGateway, createdFailed(
				fmt.Sprintf("GitHub created %s without a webhook secret, so PullCue could not check its webhooks.", app.Slug), app.HTMLURL))
			return
		}
		w.render(rw, http.StatusBadGateway, createdFailed(
			fmt.Sprintf("GitHub did not hand over the new GitHub App's credentials: %v.", err), ""))
		return
	}
	// The state was given out with the form, after the owner was read, so this
	// is the answer kept then, and there is no problem to tell.
	owner, _ := w.ownerAccount(ctx)
	if app.Owner.ID != owner.ID {
		w.d.Log.Warn("GitHub App created under the wrong account, so it is not used", slog.Any("", app), "owner", app.Owner.Login, "want", w.d.Owner, "status", http.StatusConflict)
		w.render(rw, http.StatusConflict, wrongOwner(app, owner.Login, w.d.GitHubWeb))
		return
	}
	c := &createdApp{app: app, at: now}
	c.client, c.clientErr = w.d.NewApp(app.ID, app.PEM)
	if c.clientErr != nil {
		w.d.Log.Warn("the new GitHub App's key cannot be used for the install check", slog.Any("", app), "err", c.clientErr)
	}
	w.keepProgress(ctx) // reads what was kept, so that a replaced app is known
	w.mu.Lock()
	w.retire(w.created, w.progress.GitHubApp, app.ID)
	w.created = c
	w.setGitHubApp(records.SetupGitHubApp{ID: app.ID, Name: app.Name, Slug: app.Slug, Owner: app.Owner.Login, CreatedAt: now.UTC()})
	w.setUnchecked(time.Time{})
	w.mu.Unlock()
	w.forgetLater(c.at)
	w.d.Log.Info("GitHub App created", slog.Any("", app))
	w.keepProgress(ctx)
	rw.Header().Set("Cache-Control", "no-store")
	rw.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(rw, r, SecretsPath, http.StatusSeeOther)
}

// createdFailed is the page for a return from GitHub that did not give an
// app: what happened, and what to do. appPage is the app's page on GitHub,
// if GitHub named one.
func createdFailed(what, appPage string) screen {
	p := message{
		Title: "The GitHub App was not set up",
		Lines: []string{
			what,
			"If a GitHub App was created, delete it: in GitHub, open the organisation's settings, then Developer settings, then GitHub Apps. Open it, choose Advanced, and delete it.",
			"Then click Create the GitHub App again.",
		},
		Links: []link{{URL: GitHubPath, Text: "Back to the setup page"}, helpLink},
	}
	if appPage != "" {
		p.Links = append([]link{{URL: appPage, Text: "The GitHub App's page", Away: true}}, p.Links...)
	}
	return screen{file: "message", data: p}
}

// wrongOwner is the page for an app that GitHub created under another
// account than owner, the one PULLCUE_GITHUB_OWNER names. web is GitHub's web
// address. It has no link to the help screen, which would link to the settings
// of the app held before, if there is one, as the app to delete.
func wrongOwner(app githubapp.CreatedApp, owner, web string) screen {
	actual := app.Owner.Login
	p := message{
		Title: "The GitHub App belongs to the wrong account",
		Lines: []string{
			fmt.Sprintf("GitHub created %s under %s, but PULLCUE_GITHUB_OWNER is %s. GitHub creates a personal account's GitHub App under whichever account is signed in. PullCue has not kept this one's credentials.", appName(app.Name, app.Slug), actual, owner),
			fmt.Sprintf("First delete the GitHub App, while you are signed in to GitHub as %s: open its settings, choose Advanced, then Delete GitHub App.", actual),
			fmt.Sprintf("Then sign in to GitHub as %s, go back to the setup page and click Create the GitHub App again.", owner),
			fmt.Sprintf("If %s is the right account, delete the GitHub App all the same. Then set PULLCUE_GITHUB_OWNER to %s, restart PullCue, and create it again.", actual, actual),
		},
		Links: []link{{URL: GitHubPath, Text: "Back to the setup page"}},
	}
	if settings := app.Owner.AppSettingsURL(web, app.Slug); settings != "" {
		p.Links = append([]link{{URL: settings, Text: "The GitHub App's settings", Away: true}}, p.Links...)
	}
	return screen{file: "message", data: p}
}

// Saved serves "I have saved it": the block is not shown again, and of the
// credentials only the app's ID and key remain, in the install check's
// client. It leads on to installing the app. The form names the app its page
// showed, and for any other than the one held, as from a tab left open on an
// app since replaced, nothing is dropped, and it leads to the screen of the
// one held, whose block may not be saved yet. With none created in this run,
// the page may be from before PullCue last started: the app remembered is then
// marked as saved, if it is the form's, and the way on is the setup home. The
// screen's tick box guards against a slip in the browser, and is not a check.
func (w *Wizard) Saved(rw http.ResponseWriter, r *http.Request) {
	if !w.sameOrigin(r) {
		w.refuseOrigin(rw, r)
		return
	}
	if !w.signedIn(r) {
		w.render(rw, http.StatusUnauthorized, signInPage(false))
		return
	}
	r.Body = http.MaxBytesReader(rw, r.Body, maxFormBody)
	id := r.PostFormValue("app")
	ctx, cancel := context.WithTimeout(r.Context(), recheckTimeout)
	defer cancel()
	if w.made(w.d.Now()) == nil {
		w.openStore(ctx)
	}
	next := SecretsPath
	w.mu.Lock()
	// This is the app created in this run, if there is one.
	app := w.progress.GitHubApp
	known := app != nil && strconv.FormatInt(app.ID, 10) == id
	if known {
		next = Path
		if w.created != nil {
			next = InstallPath
			w.created.app = names(w.created.app)
			w.created.saved = true
		}
		w.changeGitHubApp(app.ID, func(a *records.SetupGitHubApp) { a.SavedAt = w.nowUTC() })
	}
	w.mu.Unlock()
	if known {
		w.d.Log.Info("the person installing has saved the GitHub credentials")
		w.keepProgress(ctx)
	}
	rw.Header().Set("Cache-Control", "no-store")
	http.Redirect(rw, r, next, http.StatusSeeOther)
}

// manualScreen is what the screen that leads through registering the app by
// hand shows: who will own the app, and GitHub's registration form filled
// in for it, or why there is no link to the form.
type manualScreen struct {
	// Kind and Name are the owner, as the owner's box shows them.
	Kind githubapp.OwnerKind
	Name string
	// AppName is the name the form gives the app, and FormURL the form's
	// address. NoForm stands in place of the form's button when there is
	// no address.
	AppName string
	FormURL string
	NoForm  string
	// Enterprises is the start of an enterprise's address on GitHub, for the
	// note on its name, and "" for an organisation. NoName says that nobody
	// has given the enterprise's name yet, which is no mistake.
	Enterprises string
	NoName      bool
	// NoEnterprise is the enterprise's address on GitHub, if GitHub seems to
	// have none there, and "" otherwise.
	NoEnterprise string
	// File is the name the block made in the browser is downloaded as, and
	// Store links to the install guide's page on storing secrets.
	File  string
	Store link
}

// manualTrail leads from the screen that registers the app by hand to the
// GitHub half's first screen and the setup home.
var manualTrail = []link{{URL: Path, Text: "Setup home"}, {URL: GitHubPath, Text: "GitHub App"}, {Text: "Register by hand"}}

// enterpriseTrail is manualTrail for an app that an enterprise will own.
var enterpriseTrail = []link{{URL: Path, Text: "Setup home"}, {URL: GitHubPath, Text: "GitHub App"}, {Text: "For an enterprise"}}

// Manual serves GET /setup/github/manual, the screen that leads through
// registering the app by hand, with a link to GitHub's registration form
// filled in for the organisation or enterprise in its kind and name
// parameters. Without them it is filled in for the organisation named by
// PULLCUE_GITHUB_OWNER. With an enterprise and no name, it asks for the name,
// which PullCue has no setting for. It warns if GitHub seems to have no such
// enterprise. The two are all that reaches PullCue from the screen, apart from
// "I have saved it", which carries nothing: the block of secrets is made in the
// browser, by the script. The screen holds no secret.
func (w *Wizard) Manual(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	q := r.URL.Query()
	p := manualScreen{Kind: githubapp.Organization, Name: w.d.Owner, File: githubBlockFile, Store: howToStore}
	if kind := q.Get("kind"); kind != "" {
		p.Kind = githubapp.OwnerKind(kind)
	}
	if q.Has("name") {
		p.Name = strings.TrimSpace(q.Get("name"))
	}
	trail := manualTrail
	if p.Kind == githubapp.Enterprise {
		trail = enterpriseTrail
		p.Enterprises = strings.TrimRight(w.d.GitHubWeb, "/") + "/enterprises/"
		if !q.Has("name") {
			p.Name, p.NoName = "", true
		}
	}
	form, err := w.d.GitHubSpec.RegistrationURL(w.d.GitHubWeb, p.Kind, p.Name, appAddresses(w.d.BaseURL, w.d.GitHubSpec))
	if err != nil {
		p.NoForm = "There is no link to GitHub's form: " + err.Error() + ". Choose Organisation or Enterprise above, enter its name, and click Update. Steps 1 and 2 are then here."
	} else {
		p.AppName, p.FormURL = githubapp.AppName(p.Name), form
		// How GitHub Enterprise Server answers has not been tried.
		if p.Kind == githubapp.Enterprise && w.d.GitHubWeb == gitHubDotCom && w.noEnterprise(r.Context(), form) {
			p.NoEnterprise = p.Enterprises + url.PathEscape(p.Name)
		}
	}
	w.render(rw, http.StatusOK, screen{file: "github-manual", data: p, trail: trail})
}

// gitHubDotCom is GitHub's own site.
const gitHubDotCom = "https://github.com"

// noEnterprise reports whether GitHub seems to have no enterprise that the
// registration form is for. If GitHub cannot be asked, it does not say so.
func (w *Wizard) noEnterprise(ctx context.Context, form string) bool {
	missing, err := w.noSuchForm(ctx, form)
	if err != nil {
		w.d.Log.Warn("GitHub could not be asked whether the enterprise exists", "err", err)
	}
	return missing
}

// ByHand serves "I have saved it", at the end of the screen for registering
// the app by hand. PullCue has seen nothing of that app, so it keeps only that
// there is one it cannot check, for the setup home, and leads there. An app
// created in this run is another one, deleted or not.
func (w *Wizard) ByHand(rw http.ResponseWriter, r *http.Request) {
	if !w.sameOrigin(r) {
		w.refuseOrigin(rw, r)
		return
	}
	if !w.signedIn(r) {
		w.render(rw, http.StatusUnauthorized, signInPage(false))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), recheckTimeout)
	defer cancel()
	w.mu.Lock()
	w.setUnchecked(w.nowUTC())
	w.mu.Unlock()
	w.d.Log.Info("GitHub App registered by hand")
	w.keepProgress(ctx)
	rw.Header().Set("Cache-Control", "no-store")
	http.Redirect(rw, r, Path, http.StatusSeeOther)
}

// helpLink is the link to the GitHub half's help screen.
var helpLink = link{URL: HelpPath, Text: "Help, something went wrong"}

// helpScreen is what the GitHub half's help screen shows: the app's
// settings on GitHub, when PullCue knows the app, and the values the app's
// registration must have, from this install's addresses and the spec.
type helpScreen struct {
	// Settings is the app's settings page on GitHub, or "" when PullCue
	// does not know it.
	Settings string
	// Homepage, Callback, Setup and Webhook are the app's addresses, and
	// BaseURL is PullCue's own.
	Homepage string
	Callback string
	Setup    string
	Webhook  string
	BaseURL  string
	// Repository and Organisation are the permissions of each kind, as
	// GitHub names them, grouped by level. Events are the events.
	Repository   []string
	Organization []string
	Events       string
	// Guide links to the install guide's troubleshooting page.
	Guide link
}

// helpTrail leads from the help screen to the GitHub half's first screen
// and the setup home.
var helpTrail = []link{{URL: Path, Text: "Setup home"}, {URL: GitHubPath, Text: "GitHub App"}, {Text: "Help"}}

// Help serves GET /setup/github/help, the screen that answers what can go
// wrong with the GitHub App, with this install's own values. Like the
// GitHub half's first screen, it checks the stored GitHub variables again
// if their last check is worth making again, and the app created in this
// run, so that it can link to the settings of an app that exists. It holds
// no secret.
func (w *Wizard) Help(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	spec := w.d.GitHubSpec
	a := appAddresses(w.d.BaseURL, spec)
	p := helpScreen{Homepage: a.Homepage, Callback: a.Callback, Setup: a.Setup, Webhook: a.Webhook, BaseURL: w.d.BaseURL,
		Events: strings.Join(spec.EventNames(), ", "), Guide: troubleshooting}
	p.Repository, p.Organization = permissionLines(spec.Named())
	ctx, cancel := context.WithTimeout(r.Context(), recheckTimeout)
	defer cancel()
	if e := w.existing(ctx, true); e != nil {
		p.Settings = e.Settings
	}
	w.render(rw, http.StatusOK, screen{file: "github-help", data: p, trail: helpTrail})
}

// permissionLines writes the repository and the organisation permissions
// each as one line for each level, such as "Read-only: Actions, Checks",
// with the levels in the order their permissions first come.
func permissionLines(perms []githubapp.Permission) (repository, organization []string) {
	group := func(org bool) []string {
		var levels []string
		byLevel := map[string][]string{}
		for _, p := range perms {
			if p.Organization != org {
				continue
			}
			if _, ok := byLevel[p.Level]; !ok {
				levels = append(levels, p.Level)
			}
			byLevel[p.Level] = append(byLevel[p.Level], p.Name)
		}
		lines := make([]string, len(levels))
		for n, level := range levels {
			lines[n] = level + ": " + strings.Join(byLevel[level], ", ")
		}
		return lines
	}
	return group(false), group(true)
}
