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
)

// SlackManual serves GET /setup/slack/manual, the screen for creating the
// Slack App by hand: the link that creates it on Slack, and the form that
// takes its two tokens. It holds no token.
func (w *Wizard) SlackManual(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	w.render(rw, http.StatusOK, w.tokensPage(nil))
}

// tokensScreen is what the screen for the way by hand shows: CreateApp,
// which opens Slack's page for creating the Slack App, the steps to each
// token, and the form that takes them. Reasons, if any, say why the tokens
// just checked did not pass. The screen never holds a token.
type tokensScreen struct {
	CreateApp link
	Grid      link
	Reasons   []string
}

// tokensPage is the screen for the way by hand, with the reasons the tokens
// just checked did not pass, if there are any.
func (w *Wizard) tokensPage(reasons []string) screen {
	create := link{URL: w.d.SlackSpec.CreateURL(false), Text: "Create the Slack App", Away: true}
	return screen{file: "slack-tokens", data: tokensScreen{CreateApp: create, Grid: slackGrid, Reasons: reasons},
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
		w.d.Log.Info("Slack token check", "outcome", "bad form", "status", http.StatusBadRequest)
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

	outcome := "working"
	if !c.Working() {
		outcome = "not working"
	}
	w.d.Log.Info("Slack token check", "outcome", outcome,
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
		Connected: conn, Block: newBlock(slackBlock(bot, app), slackBlockFile), Store: howToStore,
	}, trail: slackManualTrail, face: true})
}

// slackChecked is where the bot connected in the last Slack check that
// passed in this run, or nil if none has.
func (w *Wizard) slackChecked() *connection {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.checked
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
	Block     *secretBlock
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
