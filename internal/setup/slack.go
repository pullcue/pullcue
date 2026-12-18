package setup

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/pullcue/pullcue/internal/slackapp"
)

// CheckPath is where the Slack section's form posts the two tokens.
const CheckPath = Path + "/slack/check"

// CheckSlack serves the Slack section's form: it asks Slack about the two
// tokens and answers with what Slack said and, if both work, the block to
// store. The tokens are used for the check and this one answer, then
// dropped: nothing is kept, and the answer is the only one that holds them.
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
			Links: []link{{URL: Path, Text: "Back to the setup page"}},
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
	w.render(rw, http.StatusOK, screen{file: "message", data: slackResult(c, bot, app)})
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

// slackResult is the answer to the Slack check: what Slack said about each
// token and, if both work, the block that holds them.
func slackResult(c slackapp.Check, bot, app string) message {
	p := message{
		Title: "The Slack tokens",
		Links: []link{{URL: Path, Text: "Back to the setup page"}},
	}
	p.Reasons = append(p.Reasons, resultReasons("bot token", c.Bot)...)
	p.Reasons = append(p.Reasons, resultReasons("app-level token", c.App)...)
	if c.Bot.Accepted() {
		p.Lines = append(p.Lines, connectedLine(c))
	}
	if c.App.Accepted() {
		p.Lines = append(p.Lines, "Slack accepted the app-level token, so PullCue can open its connection to Slack.")
	}
	if len(p.Reasons) == 0 {
		p.Reasons = c.Problems()
	}
	if !c.Working() {
		p.Note = "PullCue kept neither token. Correct what is wrong above, then go back to the setup page and check the tokens again."
		return p
	}
	p.BlockIntro = "Checked. Not saved: store this block now."
	p.Block = newBlock(slackBlock(bot, app), slackBlockFile)
	p.Note = "Store the block where you keep secrets, then restart PullCue. Once both halves are stored, PullCue leaves setup mode."
	return p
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
