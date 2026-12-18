package setup

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
)

// The setup page's GitHub paths.
const (
	// CreatedPath is where GitHub sends the owner back after creating the
	// app from the manifest, with the code to exchange.
	CreatedPath = Path + "/github/created"
	// SavedPath is where "I have saved it" posts.
	SavedPath = Path + "/github/saved"
	// ManualPath answers the hand-registration form with GitHub's
	// pre-filled registration link.
	ManualPath = Path + "/github/manual"
)

// heldFor is how long an app created from the setup page is held: its block
// is shown until the owner says it is saved or for this long, and its ID and
// key are kept for the install check for this long. It is also how long a
// manifest flow's state is good for, and how long GitHub takes the code.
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

// createdApp is an app created from the setup page, held in memory only.
type createdApp struct {
	// app is the app and its credentials. Once the owner has saved the
	// block, only its names remain.
	app   githubapp.CreatedApp
	at    time.Time
	saved bool
	// client calls GitHub as the app, for the install check. It holds the
	// app's ID and key. clientErr is why there is none.
	client    *githubapp.App
	clientErr error
}

// githubSteps is what the GitHub section shows while the half is not
// working, in the order of the page that describes it.
type githubSteps struct {
	// FormURL is the address the manifest is posted to, with the state in
	// its query, and Manifest the manifest. NoCreate stands in place of the
	// button when there is no form.
	FormURL  string
	Manifest string
	NoCreate string

	// App names an app created from this page, while it is held, and links
	// to it on GitHub.
	App *link
	// Block is its block, while it may be shown.
	Block *secretBlock
	// InstallURL is the app's install page, and Installed what the install
	// check found.
	InstallURL string
	Installed  []string

	// Owner is the name the hand-registration form starts with.
	Owner string
}

// githubSteps returns the GitHub section's steps, and the address the
// manifest form posts to without its query, for the page's content security
// policy.
func (w *Wizard) githubSteps(ctx context.Context) (*githubSteps, string) {
	now := w.d.Now()
	st := &githubSteps{Owner: w.d.Owner}
	target := w.createForm(ctx, now, st)
	if c := w.held(now); c != nil {
		st.App = &link{URL: c.app.HTMLURL, Text: c.app.Name, Away: true}
		if st.App.Text == "" {
			st.App.Text = c.app.Slug
		}
		if !c.saved {
			st.Block = newBlock(githubBlock(c.app), githubBlockFile)
		}
		st.InstallURL = strings.TrimRight(w.d.GitHubWeb, "/") + "/apps/" + url.PathEscape(c.app.Slug) + "/installations/new"
		st.Installed = w.installCheck(ctx, c)
	}
	return st, target
}

// createForm fills in the Create button's form, or the line that stands in
// its place, and returns the form's address without its query.
func (w *Wizard) createForm(ctx context.Context, now time.Time, st *githubSteps) string {
	if w.d.Owner == "" {
		st.NoCreate = "Set PULLCUE_GITHUB_OWNER to the organization or personal account that will own the app, then restart PullCue. The button to create the app appears here once it is set."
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
		st.NoCreate = sentence(err.Error()) + " Set PULLCUE_GITHUB_OWNER to an organization or a personal account, then restart PullCue."
		return ""
	}
	u, err := url.Parse(form)
	if err != nil {
		st.NoCreate = "The address of GitHub's form could not be read. Check PULLCUE_GITHUB_HOST."
		return ""
	}
	w.keepState(state, now)
	st.FormURL = form
	st.Manifest = string(w.d.GitHubSpec.Manifest(githubapp.AppName(owner.Login), appAddresses(w.d.BaseURL, w.d.GitHubSpec)))
	u.RawQuery = ""
	return u.String()
}

// ownerAccount reads the owner's account from GitHub, to tell an
// organization from a personal account, or says why it could not. The
// lookup is unauthenticated, and GitHub allows few of those, so the answer
// is kept once GitHub has given it: the owner does not change until a
// restart, and an account does not change type.
func (w *Wizard) ownerAccount(ctx context.Context) (githubapp.Account, string) {
	w.mu.Lock()
	known := w.owner
	w.mu.Unlock()
	if known != nil {
		return *known, ""
	}
	ctx, cancel := context.WithTimeout(ctx, recheckTimeout)
	defer cancel()
	acct, ok, err := w.registrar.Account(ctx, w.d.Owner)
	switch {
	case err != nil:
		w.d.Log.Warn("the GitHub App's owner could not be read", "owner", w.d.Owner, "err", err)
		return acct, fmt.Sprintf("GitHub could not be asked whether %s is an organization or a personal account: %v. This page asks again when it is reloaded.", w.d.Owner, err)
	case !ok:
		w.d.Log.Warn("the GitHub App's owner does not exist", "owner", w.d.Owner)
		return acct, fmt.Sprintf("GitHub has no account named %s. Set PULLCUE_GITHUB_OWNER to the organization or personal account that will own the app, then restart PullCue.", w.d.Owner)
	}
	w.mu.Lock()
	w.owner = &acct
	w.mu.Unlock()
	return acct, ""
}

// keepState remembers a manifest flow's state for heldFor, and forgets
// those that have expired.
func (w *Wizard) keepState(state string, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for s, expires := range w.states {
		if !now.Before(expires) {
			delete(w.states, s)
		}
	}
	w.states[state] = now.Add(heldFor)
}

// takeState reports whether state is one the page gave out and has not
// expired, and forgets it, so that it works once.
func (w *Wizard) takeState(state string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	expires, ok := w.states[state]
	delete(w.states, state)
	return ok && now.Before(expires)
}

// held returns a copy of the app created from the page, if it is still
// held, and forgets it once heldFor has passed since its creation.
func (w *Wizard) held(now time.Time) *createdApp {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.created == nil {
		return nil
	}
	if !now.Before(w.created.at.Add(heldFor)) {
		w.created = nil
		return nil
	}
	c := *w.created
	return &c
}

// installCheck says where the created app is installed.
func (w *Wizard) installCheck(ctx context.Context, c *createdApp) []string {
	if c.client == nil {
		return []string{fmt.Sprintf("PullCue cannot check where the app is installed: %v. Check it in GitHub.", c.clientErr)}
	}
	ctx, cancel := context.WithTimeout(ctx, recheckTimeout)
	defer cancel()
	chk := c.client.Check(ctx, w.d.GitHubSpec)
	switch {
	case chk.Err != nil:
		return []string{fmt.Sprintf("GitHub could not be asked about the new app: %v. This page asks again when it is reloaded.", chk.Err)}
	case chk.InstallationsErr != nil:
		return []string{fmt.Sprintf("GitHub could not list the new app's installations: %v. This page asks again when it is reloaded.", chk.InstallationsErr)}
	case len(chk.Installations) == 0:
		return []string{"The app is not installed yet."}
	}
	lines := make([]string, 0, len(chk.Installations))
	for _, inst := range chk.Installations {
		lines = append(lines, installationLine(inst))
	}
	return lines
}

// dataURL is a block as a data: address, for the Download link, so that no
// path of PullCue's serves a secret.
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
// app's credentials, holds them, and sends the owner to the setup page,
// which does need the sign-in to show them.
func (w *Wizard) Created(rw http.ResponseWriter, r *http.Request) {
	now := w.d.Now()
	q := r.URL.Query()
	if !w.takeState(q.Get("state"), now) {
		w.d.Log.Info("GitHub App creation", "outcome", "unknown state", "status", http.StatusBadRequest)
		w.render(rw, http.StatusBadRequest, createdFailed(
			"This return from GitHub cannot be used. It was used already, it is more than an hour old, or PullCue restarted after the button was clicked.", ""))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), recheckTimeout)
	defer cancel()
	app, err := w.registrar.Convert(ctx, q.Get("code"))
	if err != nil {
		attrs := []any{"outcome", "exchange failed", "err", err, "status", http.StatusBadGateway}
		if app.ID != 0 {
			attrs = append(attrs, "app", app)
		}
		w.d.Log.Warn("GitHub App creation", attrs...)
		if errors.Is(err, githubapp.ErrNoWebhookSecret) {
			w.render(rw, http.StatusBadGateway, createdFailed(
				fmt.Sprintf("GitHub created the app %s without a webhook secret, so PullCue could not check its webhooks.", app.Slug), app.HTMLURL))
			return
		}
		w.render(rw, http.StatusBadGateway, createdFailed(
			fmt.Sprintf("GitHub did not hand over the new app's credentials: %v.", err), ""))
		return
	}
	c := &createdApp{app: app, at: now}
	c.client, c.clientErr = w.d.NewApp(app.ID, app.PEM)
	if c.clientErr != nil {
		w.d.Log.Warn("the new GitHub App's key cannot be used for the install check", "app", app, "err", c.clientErr)
	}
	w.mu.Lock()
	w.created = c
	w.mu.Unlock()
	w.d.Log.Info("GitHub App creation", "outcome", "created", "app", app)
	rw.Header().Set("Cache-Control", "no-store")
	rw.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(rw, r, Path, http.StatusSeeOther)
}

// createdFailed is the page for a return from GitHub that did not give an
// app: what happened, and what to do. appPage is the app's page on GitHub,
// if GitHub named one.
func createdFailed(what, appPage string) screen {
	p := message{
		Title: "The GitHub App was not set up",
		Lines: []string{
			what,
			"If GitHub created an app, delete it: in GitHub, open the organization's settings, then Developer settings, then GitHub Apps. Open the app, choose Advanced, and delete it.",
			"Then click Create the GitHub App again on the setup page.",
		},
		Links: []link{{URL: Path, Text: "Back to the setup page"}},
	}
	if appPage != "" {
		p.Links = append([]link{{URL: appPage, Text: "The app on GitHub", Away: true}}, p.Links...)
	}
	return screen{file: "message", data: p}
}

// Saved serves "I have saved it": the block is not shown again, and only
// the app's ID and key remain, for the install check.
func (w *Wizard) Saved(rw http.ResponseWriter, r *http.Request) {
	if !w.sameOrigin(r) {
		w.refuseOrigin(rw, r)
		return
	}
	if !w.signedIn(r) {
		w.render(rw, http.StatusUnauthorized, signInPage(false))
		return
	}
	w.mu.Lock()
	if w.created != nil {
		a := w.created.app
		w.created.app = githubapp.CreatedApp{ID: a.ID, Slug: a.Slug, Name: a.Name, Owner: a.Owner, HTMLURL: a.HTMLURL}
		w.created.saved = true
	}
	w.mu.Unlock()
	w.d.Log.Info("GitHub block saved")
	rw.Header().Set("Cache-Control", "no-store")
	http.Redirect(rw, r, Path, http.StatusSeeOther)
}

// Manual answers the hand-registration form with the link to GitHub's
// registration form, filled in for the organization or enterprise named.
// The link holds no secret.
func (w *Wizard) Manual(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	q := r.URL.Query()
	kind, name := githubapp.OwnerKind(q.Get("kind")), strings.TrimSpace(q.Get("name"))
	p := message{Title: "Register the GitHub App by hand"}
	form, err := w.d.GitHubSpec.RegistrationURL(w.d.GitHubWeb, kind, name, appAddresses(w.d.BaseURL, w.d.GitHubSpec))
	if err != nil {
		p.Lines = []string{"The link could not be built: " + sentence(err.Error()), "Go back, choose organization or enterprise, and enter its name."}
		p.Links = []link{{URL: Path, Text: "Back to the setup page"}}
		w.render(rw, http.StatusBadRequest, screen{file: "message", data: p})
		return
	}
	p.Lines = []string{
		fmt.Sprintf("This link opens GitHub's form to register %s for the %s %s, with every field filled in except the webhook secret.", githubapp.AppName(name), kind, name),
		"Generate a webhook secret first, with openssl rand -hex 32. Paste it into the form, check the values, and create the app. Then collect the credentials and write the block of five lines.",
	}
	p.Links = []link{{URL: form, Text: "Open GitHub's registration form", Away: true}, {URL: Path, Text: "Back to the setup page"}}
	w.render(rw, http.StatusOK, screen{file: "message", data: p})
}
