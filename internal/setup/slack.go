package setup

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/pullcue/pullcue/internal/slackapp"
)

// The setup pages' Slack paths.
const (
	// SlackPath is the Slack half's first screen, which takes the two
	// tokens.
	SlackPath = Path + "/slack"
	// CheckPath is where its form posts the two tokens.
	CheckPath = SlackPath + "/check"
)

// SlackPage serves GET /setup/slack, the Slack half's first screen: the
// form that takes the two tokens. It holds no token.
func (w *Wizard) SlackPage(rw http.ResponseWriter, r *http.Request) {
	if !w.signedIn(r) {
		w.render(rw, http.StatusOK, signInPage(false))
		return
	}
	w.render(rw, http.StatusOK, tokensPage(nil))
}

// tokensScreen is what the Slack half's first screen shows: the steps to
// each token and the form that takes them. Reasons, if any, say why the
// tokens just checked did not pass. The screen never holds a token.
type tokensScreen struct {
	CreateApp link
	Grid      link
	Reasons   []string
}

// tokensPage is the Slack half's first screen, with the reasons the tokens
// just checked did not pass, if there are any.
func tokensPage(reasons []string) screen {
	return screen{file: "slack-tokens", data: tokensScreen{CreateApp: createSlackApp, Grid: slackGrid, Reasons: reasons},
		trail: []link{{URL: Path, Text: "Setup home"}, {Text: "Slack App"}}, step: "Step 1 of 2"}
}

// CheckSlack serves the Slack half's form: it asks Slack about the two
// tokens. If both work, it answers with what Slack said and the block to
// store. Otherwise it answers with the form again, empty, under the reasons.
// The tokens are used for the check and this one answer, then dropped:
// nothing is kept, and the answer to a check that passed is the only one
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
			Links: []link{{URL: SlackPath, Text: "Back to the setup page"}},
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
		w.render(rw, http.StatusOK, tokensPage(slackReasons(c)))
		return
	}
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

// slackResult is the answer to a Slack check that passed: what Slack said
// about each token, and the block that holds them. It leads to the setup
// home.
func slackResult(c slackapp.Check, bot, app string) message {
	return message{
		Title: "The Slack tokens",
		Lines: []string{connectedLine(c),
			"Slack accepted the app-level token, so PullCue can open its connection to Slack."},
		Links:      []link{{URL: Path, Text: "Back to the setup page"}},
		BlockIntro: "Checked. Not saved: store this block now.",
		Block:      newBlock(slackBlock(bot, app), slackBlockFile),
		Note:       "Store the block where you keep secrets, then restart PullCue. Once both halves are stored, PullCue leaves setup mode.",
	}
}

// slackReasons says why a Slack check did not pass: what is wrong with each
// token, or, if neither is wrong, the check's problems.
func slackReasons(c slackapp.Check) []string {
	var reasons []string
	reasons = append(reasons, resultReasons("bot token", c.Bot)...)
	reasons = append(reasons, resultReasons("app-level token", c.App)...)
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
