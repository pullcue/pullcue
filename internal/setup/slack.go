// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// The setup pages' Slack paths.
const (
	// SlackPath is the Slack half's first screen, which creates the Slack
	// App.
	SlackPath = Path + "/slack"
	// SlackManualPath is the screen that leads through creating the Slack App
	// by hand and takes its two tokens.
	SlackManualPath = SlackPath + "/manual"
	// CheckPath is where its form posts the two tokens.
	CheckPath = SlackPath + "/check"
	// ManualSavedPath is where "I have saved it" posts, under the block of
	// two tokens that passed.
	ManualSavedPath = SlackManualPath + "/saved"
)

// SlackManual serves GET /setup/slack/manual, the screen for creating the
// Slack App by hand: the links that create it on Slack, and the form that
// takes its two tokens. It holds no token.
func (w *Wizard) SlackManual(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	w.render(rw, http.StatusOK, w.tokensPage(nil))
}

// tokensScreen is what the screen for the way by hand shows: CreateApp,
// which opens Slack's page for creating the Slack App for one workspace,
// CreateForOrg, which does the same for an Enterprise Grid organisation, with
// Grid, the install guide's section on that, the steps to each token, and the
// form that takes them. Reasons, if any, say why the tokens just checked did
// not pass. The screen never holds a token.
type tokensScreen struct {
	CreateApp    link
	CreateForOrg link
	Grid         link
	Reasons      []string
}

// tokensPage is the screen for the way by hand, with the reasons the tokens
// just checked did not pass, if there are any.
func (w *Wizard) tokensPage(reasons []string) screen {
	create := link{URL: w.d.SlackSpec.CreateURL(false), Text: "Create the Slack App for one workspace", Away: true}
	forOrg := link{URL: w.d.SlackSpec.CreateURL(true), Text: "Create the Slack App for an organisation", Away: true}
	return screen{file: "slack-tokens", data: tokensScreen{CreateApp: create, CreateForOrg: forOrg, Grid: slackGrid, Reasons: reasons},
		trail: slackManualTrail}
}

// slackTrail leads from the Slack half's screens to the setup home.
var slackTrail = []link{{URL: Path, Text: "Setup home"}, {Text: "Slack App"}}

// slackManualTrail leads from the screens for the way by hand to the Slack
// half's first screen and the setup home.
var slackManualTrail = []link{{URL: Path, Text: "Setup home"}, {URL: SlackPath, Text: "Slack App"}, {Text: "By hand"}}

// CheckSlack serves the form of the way by hand: it asks Slack about the two
// tokens. If both work, it answers with what Slack said and the block to
// store, and keeps where the bot connects, for the setup home's card.
// Otherwise it answers with the form again, empty, under the reasons. The
// tokens are used for the check and this one answer, then dropped: nothing
// of them is kept, and the answer to a check that passed is the only one
// that holds them.
func (w *Wizard) CheckSlack(rw http.ResponseWriter, r *http.Request) {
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
		w.d.Log.Info("Slack tokens not checked", "reason", "the form could not be read", "status", http.StatusBadRequest)
		w.render(rw, http.StatusBadRequest, screen{file: "message", data: message{
			Title: "The Slack tokens were not checked",
			Lines: []string{"The form could not be read. Go back to the setup page and paste the two tokens again."},
			Links: []link{{URL: SlackManualPath, Text: "Back to the setup page"}},
		}})
		return
	}
	bot := strings.TrimSpace(r.PostForm.Get("bot"))
	app := strings.TrimSpace(r.PostForm.Get("app"))

	ctx, cancel := context.WithTimeout(r.Context(), recheckTimeout)
	defer cancel()
	c := slackapp.CheckTokens(ctx, w.d.SlackAPI, bot, app, w.d.SlackSpec)

	line := "Slack tokens checked, both work"
	if !c.Working() {
		line = "Slack tokens checked, something is wrong with them"
	}
	w.d.Log.Info(line,
		"bot_token", tokenOutcome(c.Bot), "app_token", tokenOutcome(c.App), "problems", len(c.Problems()))
	if !c.Working() {
		w.render(rw, http.StatusOK, w.tokensPage(slackReasons(c)))
		return
	}
	conn := connectedTo(c)
	w.mu.Lock()
	w.checked = &conn
	w.setSlackCheck(&records.SetupSlackCheck{PassedAt: w.nowUTC(), Connection: conn.kept(), AppID: c.AppID})
	w.mu.Unlock()
	w.keepProgress(ctx)
	w.render(rw, http.StatusOK, screen{file: "slack-secrets", data: slackSecretsScreen{
		Connected: conn, App: c.AppID, Block: newBlock(slackBlock(bot, app), slackBlockFile), Settings: slackSettingsURL(c.AppID), Store: howToStore,
	}, trail: slackManualTrail, face: true})
}

// ManualSaved serves "I have saved it" under the block of two tokens that
// passed their check. PullCue has kept neither, so it drops nothing: it marks
// the last check that passed as saved, in this run or before PullCue last
// started, and leads to the setup home. With no such check, or one of another
// Slack App than the page's, as a tab left open can have, it changes nothing.
// It opens the store first if that is still to do, since PullCue may have
// started again while the page was open.
func (w *Wizard) ManualSaved(rw http.ResponseWriter, r *http.Request) {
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
	w.openStore(ctx)
	w.mu.Lock()
	check := w.progress.SlackCheck
	held := check != nil && check.AppID == id
	if held {
		saved := *check
		saved.SavedAt = w.nowUTC()
		w.setSlackCheck(&saved)
	}
	w.mu.Unlock()
	if held {
		w.d.Log.Info("the person installing has saved the Slack credentials")
		w.keepProgress(ctx)
	}
	rw.Header().Set("Cache-Control", "no-store")
	http.Redirect(rw, r, Path, http.StatusSeeOther)
}

// slackChecked is where the bot connected in the last Slack check that
// passed in this run, or nil if none has, and whether its block was marked as
// saved.
func (w *Wizard) slackChecked() (conn *connection, saved bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	check := w.progress.SlackCheck
	return w.checked, w.checked != nil && check != nil && !check.SavedAt.IsZero()
}

// tokenOutcome names what Slack said about a token, for the log.
func tokenOutcome(t slackapp.TokenCheck) string {
	switch {
	case !t.Given:
		return "not given"
	case t.Accepted():
		return "accepted"
	case t.Refused:
		return "refused"
	default:
		return "not reached"
	}
}

// slackSecretsScreen is the last screen of the way by hand, the answer to a
// check that passed: where the bot token connects, and the block that holds
// both tokens, which PullCue has not kept.
type slackSecretsScreen struct {
	Connected connection
	// App is the ID of the Slack App the tokens belong to, which "I have
	// saved it" posts, or "" if Slack did not say.
	App   string
	Block *secretBlock
	// Settings is the Slack App's settings page, or Slack's list of them.
	Settings string
	// Store links to the install guide's page on storing secrets.
	Store link
}

// slackReasons says why a Slack check did not pass: what is wrong with each
// token, in the order the screen asks for them, or, if neither is wrong, the check's problems.
func slackReasons(c slackapp.Check) []string {
	var reasons []string
	reasons = append(reasons, resultReasons("app-level token", c.App)...)
	reasons = append(reasons, resultReasons("bot token", c.Bot)...)
	if len(reasons) == 0 {
		reasons = c.Problems()
	}
	return reasons
}

// resultReasons says why a token did not pass the check, if it did not.
func resultReasons(name string, t slackapp.TokenCheck) []string {
	switch {
	case t.Accepted():
		return nil
	case !t.Given:
		return []string{fmt.Sprintf("No %s was entered. Paste both tokens.", name)}
	case t.Refused:
		return []string{t.Reason}
	default:
		return []string{fmt.Sprintf("Slack could not be asked about the %s: %v. Try again in a moment.", name, t.Err)}
	}
}
