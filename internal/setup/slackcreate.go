// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// The setup pages' paths for creating the Slack App from a configuration
// token. Its first screen is SlackPath.
const (
	// SlackCreatePath is where the first screen's form posts the
	// configuration token.
	SlackCreatePath = SlackPath + "/create"
	// SlackInstallPath is the screen that leads to installing the Slack App
	// on Slack.
	SlackInstallPath = SlackPath + "/install"
	// SlackInstalledPath is where Slack sends the browser back after the
	// install, with the code to exchange.
	SlackInstalledPath = SlackPath + "/installed"
	// SlackSecretsPath is the screen that shows the Slack App's block of
	// secrets.
	SlackSecretsPath = SlackPath + "/secrets"
	// SlackSavedPath is where "I have saved it" posts.
	SlackSavedPath = SlackPath + "/saved"
)

// slackRun is a Slack App created from the setup pages, held in memory only.
// Which Slack App it is, whether it is installed, whether its block was saved
// and what the check of its tokens found are kept until PullCue restarts. Its
// secrets are not: they go once the block is saved, or once heldFor has
// passed since it was created, or since it was installed.
type slackRun struct {
	// app is the Slack App. What it needs to be installed goes with the
	// install, or with the hour, and the rest remains. Its
	// methods are called only while installable says so.
	app slackapp.CreatedApp
	// at is when it was created, or when it was installed once it is.
	at        time.Time
	installed bool
	saved     bool
	// expired is set once heldFor has passed since at, and the secrets with
	// it.
	expired bool
	// noIcon is set if Slack did not take the Slack App's icon.
	noIcon bool
	// tokens gives the bot token and the app-level token once it is
	// installed, until the block is saved or heldFor has passed. It is a
	// function so that fmt and slog show only its address.
	tokens func() (bot, app string)
	// connected is where the bot connects, if the check of the two tokens
	// passed, and trouble is why it did not.
	connected *connection
	trouble   *tokenTrouble
}

// tokenTrouble is why the check of the two tokens made after an install did
// not pass.
type tokenTrouble struct {
	// Reasons are what is wrong, one sentence each.
	Reasons []string
	// Found says the check found something wrong, and Unchecked that Slack
	// could not be reached for at least one of the tokens.
	Found     bool
	Unchecked bool
}

// installable reports whether PullCue holds what installing the Slack App
// needs.
func (r *slackRun) installable() bool { return r != nil && !r.installed && !r.expired }

// withoutSecrets is the Slack App without its secrets.
func withoutSecrets(a slackapp.CreatedApp) slackapp.CreatedApp {
	return slackapp.CreatedApp{ID: a.ID, Workspace: a.Workspace, OrgLevel: a.OrgLevel}
}

// slackMade returns a copy of the Slack App created in this run, if there is
// one. Once heldFor has passed, it first forgets the Slack App's secrets.
func (w *Wizard) slackMade(now time.Time) *slackRun {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.slackRun
	if r == nil {
		return nil
	}
	if !r.expired && !now.Before(r.at.Add(heldFor)) {
		r.app, r.tokens, r.expired = withoutSecrets(r.app), nil, true
	}
	cp := *r
	return &cp
}

// slackAppsURL is Slack's list of a person's Slack Apps.
const slackAppsURL = "https://api.slack.com/apps"

// slackSettingsURL is a Slack App's settings page, or the list it is in when
// its ID is not known.
func slackSettingsURL(id string) string {
	if id == "" {
		return slackAppsURL
	}
	return slackAppsURL + "/" + url.PathEscape(id)
}

// slackPill is the name of the Slack App with this ID, created here, as a
// pill that links to its settings.
func (w *Wizard) slackPill(id string) *link {
	return &link{URL: slackSettingsURL(id), Text: w.d.SlackSpec.Name, Away: true}
}

// slackCreateScreen is what the Slack half's first screen shows. It never
// holds the configuration token.
type slackCreateScreen struct {
	// NotHTTPS is PullCue's address when it is not HTTPS, which takes the
	// place of the steps.
	NotHTTPS string
	// Reason says why the Slack App was not created, if one just was not.
	// Settings is the settings page of one that Slack created all the same
	// and that has to be deleted.
	Reason   string
	Settings string
	// OrgLevel says the person chose a whole organisation before that.
	OrgLevel bool
	// Exists is the notice that a Slack App already exists, if one does.
	Exists *existingSlackApp
}

// existingSlackApp is a Slack App that already exists, which the person
// deletes before creating another: its settings page, when PullCue knows
// which one it is.
type existingSlackApp struct{ Settings string }

// existingSlack is the Slack App that already exists: one that Slack created
// and PullCue could not finish, unless told says the screen names it already,
// or the one created in this run. Failing those, if none of the Slack
// variables is set, it is the one of the last check by hand that passed, or
// the one remembered from before PullCue last started. Otherwise it is one
// PullCue cannot name, if a check passed or any of the variables is set.
func (w *Wizard) existingSlack(told bool) *existingSlackApp {
	w.mu.Lock()
	unfinished, app, check := w.slackUnfinished, w.progress.SlackApp, w.progress.SlackCheck
	w.mu.Unlock()
	if unfinished != nil && !told {
		return unfinished
	}
	if run := w.slackMade(w.d.Now()); run != nil {
		return &existingSlackApp{Settings: slackSettingsURL(run.app.ID)}
	}
	switch {
	case !w.d.Slack.notSetUp():
		return &existingSlackApp{}
	case check != nil && check.AppID != "":
		return &existingSlackApp{Settings: slackSettingsURL(check.AppID)}
	case app != nil:
		return &existingSlackApp{Settings: slackSettingsURL(app.ID)}
	case check != nil:
		return &existingSlackApp{}
	}
	return nil
}

// slackCreatePage is the Slack half's first screen, after the creation c
// failed if it is not nil. orgLevel is what the person chose.
func (w *Wizard) slackCreatePage(c *slackCreation, orgLevel bool) screen {
	p := slackCreateScreen{OrgLevel: orgLevel, Exists: w.existingSlack(c != nil && c.settings != "")}
	if !w.secure {
		p.NotHTTPS = w.d.BaseURL
	} else if c != nil {
		p.Reason, p.Settings = c.reason, c.settings
	}
	return screen{file: "slack-create", data: p, trail: slackTrail, step: "Step 1 of 3"}
}

// SlackPage serves GET /setup/slack, the Slack half's first screen: the form
// that takes a configuration token and creates the Slack App with it. Slack
// sends the browser back only to an HTTPS address, so without one the screen
// leads to the way by hand.
func (w *Wizard) SlackPage(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	w.render(rw, http.StatusOK, w.slackCreatePage(nil, false))
}

// slackCreation is one creation of a Slack App. done is closed once it has
// ended, and the rest is set before that.
type slackCreation struct {
	done chan struct{}
	// reason says why no Slack App is held, or is empty if one is, and
	// settings is the settings page of one that has to be deleted.
	reason   string
	settings string
}

// CreateSlack serves the Slack half's first form: it creates the Slack App
// with the configuration token in the form, and leads on to installing it.
// If that fails, it answers with the form again, empty, under the reason.
// The configuration token is used for that and for the Slack App's icon, and
// is kept nowhere.
func (w *Wizard) CreateSlack(rw http.ResponseWriter, r *http.Request) {
	if !w.sameOrigin(r) {
		w.refuseOrigin(rw, r)
		return
	}
	if !w.signedIn(r) {
		w.render(rw, http.StatusUnauthorized, signInPage(false))
		return
	}
	r.Body = http.MaxBytesReader(rw, r.Body, maxFormBody)
	if err := r.ParseForm(); err != nil {
		w.d.Log.Info("Slack App not created", "reason", "the form could not be read", "status", http.StatusBadRequest)
		w.render(rw, http.StatusBadRequest, screen{file: "message", data: message{
			Title: "The Slack App was not created",
			Lines: []string{"The form could not be read. Go back to the setup page and paste the token again."},
			Links: []link{{URL: SlackPath, Text: "Back to the setup page"}},
		}})
		return
	}
	if !w.secure {
		w.render(rw, http.StatusOK, w.slackCreatePage(nil, false))
		return
	}
	orgLevel := r.PostForm.Get("for") == "organization"
	c := w.createSlack(r.Context(), strings.TrimSpace(r.PostForm.Get("config")), orgLevel)
	if c.reason != "" {
		w.render(rw, http.StatusOK, w.slackCreatePage(c, orgLevel))
		return
	}
	rw.Header().Set("Cache-Control", "no-store")
	http.Redirect(rw, r, SlackInstallPath, http.StatusSeeOther)
}

// createSlack creates a Slack App with a configuration token and holds it in
// place of any other. orgLevel says it is for a whole Enterprise Grid
// organisation. Only one is created at a time: a second click on the
// button while Slack is creating one waits for it and has the same outcome.
// The call goes on if the browser stops waiting for it, as it does on that
// second click, since Slack may already have the request.
func (w *Wizard) createSlack(ctx context.Context, configToken string, orgLevel bool) *slackCreation {
	w.mu.Lock()
	if c := w.slackCreating; c != nil {
		w.mu.Unlock()
		<-c.done
		return c
	}
	c := &slackCreation{done: make(chan struct{})}
	w.slackCreating = c
	w.mu.Unlock()
	// Also after a panic, or every later click would wait for this one.
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.slackCreating = nil
		close(c.done)
	}()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recheckTimeout)
	defer cancel()
	app, err := slackapp.CreateApp(ctx, w.d.SlackAPI, configToken, w.d.SlackSpec, orgLevel, w.d.BaseURL+SlackInstalledPath)
	if err != nil {
		attrs := []any{"err", err}
		line := "Slack App not created"
		c.reason = slackapp.CreateReason(err)
		if errors.Is(err, slackapp.ErrIncomplete) {
			attrs = append(attrs, slog.Any("", app))
			line = "Slack App created, but Slack's answer lacks what PullCue needs to install it"
			c.settings = slackSettingsURL(app.ID)
			w.mu.Lock()
			w.slackUnfinished = &existingSlackApp{}
			if app.ID != "" {
				w.slackUnfinished.Settings = c.settings
			}
			w.mu.Unlock()
		}
		switch {
		case slackapp.PersonsDoing(err):
			w.d.Log.Info(line, attrs...)
		case slackapp.MayExist(err):
			w.d.Log.Error("Slack App not set up, but it may exist on Slack", attrs...)
		default:
			w.d.Log.Error(line, attrs...)
		}
		return c
	}
	w.d.Log.Info("Slack App created", slog.Any("", app), "org_level", orgLevel)
	run := &slackRun{app: app, at: w.d.Now()}
	w.mu.Lock()
	w.slackRun, w.slackUnfinished = run, nil
	w.checked = nil
	// A return to the Slack App this one replaces is of no use.
	clear(w.slackStates)
	w.setSlackApp(records.SetupSlackApp{ID: app.ID, Workspace: app.Workspace, CreatedAt: run.at.UTC()})
	w.setSlackCheck(nil)
	w.mu.Unlock()
	w.forgetLater(run.at)
	w.keepProgress(ctx)
	w.setSlackIcon(ctx, configToken, app)
	return c
}

// iconTimeout is how long Slack may take over the Slack App's icon.
var iconTimeout = 10 * time.Second

// setSlackIcon gives the Slack App just created its icon, which its manifest
// cannot. The Slack App works without one, so a failure stops nothing, and
// the last screen says how to add the icon by hand.
func (w *Wizard) setSlackIcon(ctx context.Context, configToken string, app slackapp.CreatedApp) {
	// Creating the Slack App may have used up most of ctx's time.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), iconTimeout)
	defer cancel()
	err := slackapp.SetIcon(ctx, w.d.SlackAPI, configToken, app.ID, assetFiles[slackIcon].body)
	if err == nil {
		w.d.Log.Info("icon of the new Slack App set", slog.Any("", app))
		return
	}
	w.d.Log.Warn("could not set the icon of the new Slack App", slog.Any("", app), "err", err)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.slackRun != nil && w.slackRun.app.ID == app.ID {
		w.slackRun.noIcon = true
	}
}

// slackInstallScreen is what the screen that leads to installing the Slack
// App shows. App is nil when PullCue holds no Slack App created in this run.
type slackInstallScreen struct {
	App       *link
	Workspace string
	// OrgLevel says it was created for a whole organisation.
	OrgLevel bool
	// InstallURL is Slack's page for installing it, with a state of its own,
	// or "" when it is installed or the hour to install it has passed.
	InstallURL string
	Installed  bool
	Saved      bool
}

// SlackInstallPage serves GET /setup/slack/install, the screen that leads to
// installing the Slack App created in this run. It holds no secret. Each
// drawing gives the link a state of its own.
func (w *Wizard) SlackInstallPage(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	var p slackInstallScreen
	now := w.d.Now()
	if run := w.slackMade(now); run != nil {
		p.App, p.Workspace, p.OrgLevel = w.slackPill(run.app.ID), run.app.Workspace, run.app.OrgLevel
		p.Installed, p.Saved = run.installed, run.saved
		if run.installable() {
			state := rand.Text()
			w.keepState(w.slackStates, state, now)
			p.InstallURL = run.app.InstallURL(state)
		}
	}
	w.render(rw, http.StatusOK, screen{file: "slack-install", data: p, trail: slackTrail, step: "Step 2 of 3"})
}

// SlackInstalled serves the address Slack sends the browser back to from its
// install page, with a code and the state. Unlike the return from GitHub it
// needs the sign-in, since a lost code costs one more click: a signed-out
// browser gets the form, and the state stays good. It exchanges the code for
// the bot token, checks both tokens, holds them, and leads on to the screen
// that shows them.
func (w *Wizard) SlackInstalled(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	now := w.d.Now()
	q := r.URL.Query()
	if !w.takeState(w.slackStates, q.Get("state"), now) {
		w.d.Log.Info("a return from Slack to the setup page cannot be used", "reason", "it is old, was used already or is from before a restart", "status", http.StatusBadRequest)
		w.render(rw, http.StatusBadRequest, screen{file: "message", data: message{
			Title: "This return from Slack cannot be used",
			Lines: []string{
				"It was used already, it is more than an hour old, or PullCue restarted after the button was clicked.",
				"If the Slack App's secrets are not saved yet, go back to the setup home, which says what is left.",
			},
			Links: []link{{URL: Path, Text: "Setup home"}},
		}})
		return
	}
	run := w.slackMade(now)
	switch reason := q.Get("error"); {
	case run != nil && run.installed:
		// A second click on the button came back after the first.
		w.toSlackSecrets(rw, r)
		return
	case !run.installable():
		w.d.Log.Info("Slack App not installed", "reason", "PullCue no longer holds what it needs to finish", "status", http.StatusBadRequest)
		w.render(rw, http.StatusBadRequest, slackNotInstalled("PullCue no longer holds what it needs to finish the install."))
		return
	case reason == "access_denied":
		w.d.Log.Info("Slack App not installed", "reason", "it was cancelled on Slack", slog.Any("", run.app))
		w.render(rw, http.StatusOK, slackNotInstalled("You clicked Cancel on Slack, so nothing was installed. The Slack App still exists, and PullCue still holds what it needs to install it."))
		return
	case reason != "":
		what := "Slack sent you back without installing the Slack App."
		attrs := []any{"reason", "Slack sent the person back without installing it", slog.Any("", run.app)}
		if slackapp.IsCode(reason) {
			what += " Its reason was " + reason + "."
			attrs = append(attrs, "err", reason)
		}
		w.d.Log.Error("Slack App not installed", attrs...)
		w.render(rw, http.StatusOK, slackNotInstalled(what))
		return
	}

	// As in createSlack, the calls go on if the browser stops waiting.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), recheckTimeout)
	defer cancel()
	bot, orgLevel, err := run.app.Exchange(ctx, w.d.SlackAPI, q.Get("code"))
	if err != nil {
		w.d.Log.Error("Slack App not installed", "reason", "Slack did not give the bot token", slog.Any("", run.app), "err", err, "status", http.StatusBadGateway)
		w.render(rw, http.StatusBadGateway, slackNotInstalled(slackapp.ExchangeReason(err)))
		return
	}
	if run.app.OrgLevel && !orgLevel {
		// The bot token works, but in that workspace alone. It is dropped, and
		// what the install needs is kept for another.
		w.d.Log.Warn("Slack App installed on one workspace and not the organisation, so it is not used", slog.Any("", run.app))
		w.render(rw, http.StatusOK, slackOnOneWorkspace)
		return
	}
	app := run.app.AppToken()
	c := slackapp.CheckTokens(ctx, w.d.SlackAPI, bot, app, w.d.SlackSpec)
	done := &slackRun{app: withoutSecrets(run.app), at: w.d.Now(), installed: true,
		tokens: func() (string, string) { return bot, app }}
	if c.Working() {
		conn := connectedTo(c)
		done.connected = &conn
	} else {
		done.trouble = troubleWith(c)
	}
	if !w.keepInstalled(ctx, done) {
		w.d.Log.Info("Slack App installed, but not used", "reason", "another Slack App has replaced it", slog.Any("", done.app), "status", http.StatusBadRequest)
		w.render(rw, http.StatusBadRequest, slackNotInstalled("PullCue no longer holds what it needs to finish the install."))
		return
	}
	w.d.Log.Info("Slack App installed", slog.Any("", run.app),
		"bot_token", tokenOutcome(c.Bot), "app_token", tokenOutcome(c.App), "problems", len(c.Problems()))
	w.toSlackSecrets(rw, r)
}

// troubleWith says why the check of a new Slack App's two tokens did not
// pass. It differs from slackReasons where Slack could not be reached: the
// install is done, so there is nothing here to try again.
func troubleWith(c slackapp.Check) *tokenTrouble {
	t := &tokenTrouble{}
	var unchecked []string
	for _, token := range []struct {
		name  string
		check slackapp.TokenCheck
	}{{"app-level token", c.App}, {"bot token", c.Bot}} {
		if token.check.Err != nil && !token.check.Refused {
			unchecked = append(unchecked, fmt.Sprintf("Slack could not be asked about the %s: %v.", token.name, token.check.Err))
			continue
		}
		t.Reasons = append(t.Reasons, resultReasons(token.name, token.check)...)
	}
	if len(t.Reasons) == 0 {
		t.Reasons = c.Problems()
	}
	t.Found, t.Unchecked = len(t.Reasons) > 0, len(unchecked) > 0
	t.Reasons = append(t.Reasons, unchecked...)
	return t
}

// keepInstalled holds the Slack App created in this run as installed, and
// with that forgets what installing it needed. It reports false if another
// Slack App has been created since. Of two returns at once, the first to end
// is kept.
func (w *Wizard) keepInstalled(ctx context.Context, done *slackRun) bool {
	w.mu.Lock()
	if w.slackRun == nil || w.slackRun.app.ID != done.app.ID {
		w.mu.Unlock()
		return false
	}
	if !w.slackRun.installed {
		// It may have been set since the install began.
		done.noIcon = w.slackRun.noIcon
		w.slackRun = done
		w.checked = nil
		w.changeSlackApp(done.app.ID, func(a *records.SetupSlackApp) {
			a.InstalledAt, a.TokenCheck = done.at.UTC(), done.tokenCheck()
			if done.connected != nil {
				conn := done.connected.kept()
				a.Connection = &conn
			}
		})
		w.setSlackCheck(nil)
		w.forgetLater(done.at)
	}
	w.mu.Unlock()
	w.keepProgress(ctx)
	return true
}

// toSlackSecrets leads from Slack's return to the screen that shows the
// secrets. The return's address holds the code, so no referrer is sent.
func (w *Wizard) toSlackSecrets(rw http.ResponseWriter, r *http.Request) {
	rw.Header().Set("Cache-Control", "no-store")
	rw.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(rw, r, SlackSecretsPath, http.StatusSeeOther)
}

// slackNotInstalled is the page for a return from Slack that did not give a
// bot token.
func slackNotInstalled(what string) screen {
	return screen{file: "message", data: message{
		Title: "The Slack App was not installed",
		Lines: []string{what},
		Links: []link{{URL: SlackInstallPath, Text: "Install the Slack App"}},
	}}
}

// slackOnOneWorkspace is the page for a return from Slack that installed a
// Slack App made for a whole organisation on one workspace.
var slackOnOneWorkspace = screen{file: "message", data: message{
	Title: "The Slack App was installed on one workspace",
	Lines: []string{
		"You chose a whole organisation, but on Slack's page the Slack App was allowed for one workspace. PullCue would work in that workspace alone.",
		"Install it again, and on Slack's page keep \"An organization\" selected. Only an Org Admin or Org Owner can install it for the organisation.",
		"If one workspace is all you need, create another Slack App, for one workspace. That page says how to delete this one first.",
	},
	Links: []link{{URL: SlackInstallPath, Text: "Install the Slack App again"}, {URL: SlackPath, Text: "Create one for one workspace"}},
}}

// slackSaveScreen is what the screen that saves the Slack App's secrets
// shows: where the bot connects, or why the check of the tokens did not
// pass, and the block while it may be shown, and otherwise why it is not.
// App is nil when PullCue holds no Slack App created in this run.
type slackSaveScreen struct {
	App *link
	// ID is the Slack App's ID, which "I have saved it" posts.
	ID       string
	OrgLevel bool
	// NoIcon says Slack did not take the Slack App's icon.
	NoIcon    bool
	Installed bool
	Connected *connection
	Trouble   *tokenTrouble
	Block     *secretBlock
	// Saved says the block was saved. With neither it nor a block, the hour
	// to save it passed first.
	Saved bool
	// Store links to the install guide's page on storing secrets.
	Store link
}

// SlackSecretsPage serves GET /setup/slack/secrets, the screen that shows
// the block of secrets of the Slack App created in this run, from its
// install until it is saved or for an hour. It is the only answer that holds
// the block.
func (w *Wizard) SlackSecretsPage(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	p := slackSaveScreen{Store: howToStore}
	if run := w.slackMade(w.d.Now()); run != nil {
		p.App, p.ID, p.OrgLevel, p.NoIcon = w.slackPill(run.app.ID), run.app.ID, run.app.OrgLevel, run.noIcon
		p.Installed, p.Saved = run.installed, run.saved
		p.Connected, p.Trouble = run.connected, run.trouble
		if run.tokens != nil {
			p.Block = newBlock(slackBlock(run.tokens()), slackBlockFile)
		}
	}
	w.render(rw, http.StatusOK, screen{file: "slack-save", data: p, trail: slackTrail, step: "Step 3 of 3",
		face: p.Trouble == nil && (p.Saved || p.Block != nil)})
}

// SlackSaved serves "I have saved it" for the Slack App created in this run:
// both tokens are dropped, and the block is not shown again. It leads back
// to the same screen, which then says what is left. With none installed, or
// for a Slack App other than the one held, as in Saved, it changes nothing.
// As there, a page from before PullCue last started marks the Slack App
// remembered, and leads to the setup home.
func (w *Wizard) SlackSaved(rw http.ResponseWriter, r *http.Request) {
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
	if w.slackMade(w.d.Now()) == nil {
		w.openStore(ctx)
	}
	next := SlackSecretsPath
	w.mu.Lock()
	// This is the Slack App created in this run, if there is one.
	app := w.progress.SlackApp
	known := app != nil && !app.InstalledAt.IsZero() && app.ID == id
	if known {
		next = Path
		if w.slackRun != nil {
			next = SlackSecretsPath
			w.slackRun.tokens = nil
			w.slackRun.saved = true
		}
		w.changeSlackApp(id, func(a *records.SetupSlackApp) { a.SavedAt = w.nowUTC() })
	}
	w.mu.Unlock()
	if known {
		w.d.Log.Info("the person installing has saved the Slack credentials")
		w.keepProgress(ctx)
	}
	rw.Header().Set("Cache-Control", "no-store")
	http.Redirect(rw, r, next, http.StatusSeeOther)
}

// slackContinuePath is the screen the Slack card's Continue button leads to
// for the Slack App created in this run: installing until it is installed,
// and then the block.
func slackContinuePath(run *slackRun) string {
	if run.installed {
		return SlackSecretsPath
	}
	return SlackInstallPath
}
