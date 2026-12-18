package setup

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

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
)

// slackRun is a Slack App created from the setup pages, held in memory only.
// Which Slack App it is, whether it is installed and what the check of its
// tokens found are kept until PullCue restarts. Its secrets are not: they go
// once heldFor has passed since it was created, or since it was installed.
type slackRun struct {
	// app is the Slack App. What it needs to be installed goes with the
	// install, or with the hour, and its ID and workspace remain. Its
	// methods are called only while installable says so.
	app slackapp.CreatedApp
	// at is when it was created, or when it was installed once it is.
	at        time.Time
	installed bool
	// expired is set once heldFor has passed since at, and the secrets with
	// it.
	expired bool
	// tokens gives the bot token and the app-level token once it is
	// installed, until heldFor has passed. It is a function so that fmt and
	// slog show only its address.
	tokens func() (bot, app string)
	// connected is where the bot connects, and problems why the check of the
	// two tokens did not pass, if it did not.
	connected connection
	problems  []string
}

// installable reports whether PullCue holds what installing the Slack App
// needs.
func (r *slackRun) installable() bool { return r != nil && !r.installed && !r.expired }

// withoutSecrets is the Slack App without its secrets.
func withoutSecrets(a slackapp.CreatedApp) slackapp.CreatedApp {
	return slackapp.CreatedApp{ID: a.ID, Workspace: a.Workspace}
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

// slackPill is the name of the Slack App created in this run, as a pill that
// links to its settings.
func (w *Wizard) slackPill(r *slackRun) *link {
	return &link{URL: slackSettingsURL(r.app.ID), Text: w.d.SlackSpec.Name, Away: true}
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
}

// slackCreatePage is the Slack half's first screen, after the creation c
// failed if it is not nil.
func (w *Wizard) slackCreatePage(c *slackCreation) screen {
	var p slackCreateScreen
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
	w.render(rw, http.StatusOK, w.slackCreatePage(nil))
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
// The configuration token is used for the one call, and is kept nowhere.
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
		w.d.Log.Info("Slack App creation", "outcome", "bad form", "status", http.StatusBadRequest)
		w.render(rw, http.StatusBadRequest, screen{file: "message", data: message{
			Title: "The Slack App was not created",
			Lines: []string{"The form could not be read. Go back to the setup page and paste the token again."},
			Links: []link{{URL: SlackPath, Text: "Back to the setup page"}},
		}})
		return
	}
	if !w.secure {
		w.render(rw, http.StatusOK, w.slackCreatePage(nil))
		return
	}
	c := w.createSlack(r.Context(), strings.TrimSpace(r.PostForm.Get("config")))
	if c.reason != "" {
		w.render(rw, http.StatusOK, w.slackCreatePage(c))
		return
	}
	rw.Header().Set("Cache-Control", "no-store")
	http.Redirect(rw, r, SlackInstallPath, http.StatusSeeOther)
}

// createSlack creates a Slack App with a configuration token and holds it in
// place of any other. Only one is created at a time: a second click on the
// button while Slack is creating one waits for it and has the same outcome.
// The call goes on if the browser stops waiting for it, as it does on that
// second click, since Slack may already have the request.
func (w *Wizard) createSlack(ctx context.Context, configToken string) *slackCreation {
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
	app, err := slackapp.CreateApp(ctx, w.d.SlackAPI, configToken, w.d.SlackSpec, w.d.BaseURL+SlackInstalledPath)
	if err != nil {
		attrs := []any{"outcome", "not created", "err", err}
		c.reason = slackapp.CreateReason(err)
		if errors.Is(err, slackapp.ErrIncomplete) {
			attrs = append(attrs, "app", app)
			c.settings = slackSettingsURL(app.ID)
		}
		w.d.Log.Warn("Slack App creation", attrs...)
		return c
	}
	w.d.Log.Info("Slack App creation", "outcome", "created", "app", app)
	run := &slackRun{app: app, at: w.d.Now()}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.slackRun = run
	// A return to the Slack App this one replaces is of no use.
	clear(w.slackStates)
	return c
}

// slackInstallScreen is what the screen that leads to installing the Slack
// App shows. App is nil when PullCue holds no Slack App created in this run.
type slackInstallScreen struct {
	App       *link
	Workspace string
	// InstallURL is Slack's page for installing it, with a state of its own,
	// or "" when it is installed or the hour to install it has passed.
	InstallURL string
	Installed  bool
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
		p.App, p.Workspace, p.Installed = w.slackPill(run), run.app.Workspace, run.installed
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
		w.d.Log.Info("Slack App install", "outcome", "unknown state", "status", http.StatusBadRequest)
		w.render(rw, http.StatusBadRequest, screen{file: "message", data: message{
			Title: "This return from Slack cannot be used",
			Lines: []string{
				"It was used already, it is more than an hour old, or PullCue restarted after the button was clicked.",
				"If the Slack App's secrets are not saved yet, go back to the setup home and click Continue.",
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
		w.d.Log.Info("Slack App install", "outcome", "no longer held", "status", http.StatusBadRequest)
		w.render(rw, http.StatusBadRequest, slackNotInstalled("PullCue no longer holds what it needs to finish the install."))
		return
	case reason == "access_denied":
		w.d.Log.Info("Slack App install", "outcome", "cancelled on Slack", "app", run.app)
		w.render(rw, http.StatusOK, slackNotInstalled("You clicked Cancel on Slack, so nothing was installed. The Slack App still exists, and PullCue still holds what it needs to install it."))
		return
	case reason != "":
		what := "Slack sent you back without installing the Slack App."
		attrs := []any{"outcome", "refused by Slack", "app", run.app}
		if slackapp.IsCode(reason) {
			what += " Its reason was " + reason + "."
			attrs = append(attrs, "reason", reason)
		}
		w.d.Log.Warn("Slack App install", attrs...)
		w.render(rw, http.StatusOK, slackNotInstalled(what))
		return
	}

	// As in createSlack, the calls go on if the browser stops waiting.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), recheckTimeout)
	defer cancel()
	bot, err := run.app.Exchange(ctx, w.d.SlackAPI, q.Get("code"))
	if err != nil {
		w.d.Log.Warn("Slack App install", "outcome", "exchange failed", "app", run.app, "err", err, "status", http.StatusBadGateway)
		w.render(rw, http.StatusBadGateway, slackNotInstalled(slackapp.ExchangeReason(err)))
		return
	}
	app := run.app.AppToken()
	c := slackapp.CheckTokens(ctx, w.d.SlackAPI, bot, app, w.d.SlackSpec)
	done := &slackRun{app: withoutSecrets(run.app), at: w.d.Now(), installed: true, connected: connectedTo(c),
		tokens: func() (string, string) { return bot, app }}
	if !c.Working() {
		done.problems = slackReasons(c)
	}
	if !w.keepInstalled(done) {
		w.d.Log.Info("Slack App install", "outcome", "replaced by another Slack App", "app", done.app, "status", http.StatusBadRequest)
		w.render(rw, http.StatusBadRequest, slackNotInstalled("PullCue no longer holds what it needs to finish the install."))
		return
	}
	w.d.Log.Info("Slack App install", "outcome", "installed", "app", done.app,
		"bot_token", tokenOutcome(c.Bot), "app_token", tokenOutcome(c.App), "problems", len(c.Problems()))
	w.toSlackSecrets(rw, r)
}

// keepInstalled holds the Slack App created in this run as installed, and
// with that forgets what installing it needed. It reports false if another
// Slack App has been created since. Of two returns at once, the first to end
// is kept.
func (w *Wizard) keepInstalled(done *slackRun) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.slackRun == nil || w.slackRun.app.ID != done.app.ID {
		return false
	}
	if !w.slackRun.installed {
		w.slackRun = done
	}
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

// slackSaveScreen is what the screen that shows the Slack App's secrets
// shows: where the bot connects, or why the check of the tokens did not
// pass, and the block. Block is nil once the hour to save it has passed.
type slackSaveScreen struct {
	App       *link
	Connected connection
	Problems  []string
	Block     *secretBlock
}

// SlackSecretsPage serves GET /setup/slack/secrets, the screen that shows
// the block of secrets of the Slack App created in this run, once it is
// installed. Until then it leads to the screen that installs it.
func (w *Wizard) SlackSecretsPage(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	run := w.slackMade(w.d.Now())
	if run == nil || !run.installed {
		rw.Header().Set("Cache-Control", "no-store")
		http.Redirect(rw, r, SlackInstallPath, http.StatusSeeOther)
		return
	}
	p := slackSaveScreen{App: w.slackPill(run), Connected: run.connected, Problems: run.problems}
	if run.tokens != nil {
		p.Block = newBlock(slackBlock(run.tokens()), slackBlockFile)
	}
	w.render(rw, http.StatusOK, screen{file: "slack-save", data: p, trail: slackTrail, step: "Step 3 of 3"})
}
