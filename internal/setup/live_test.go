// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

//go:build live

package setup

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// TestLiveSlackCheckForm posts the development Slack App's two tokens to
// the Slack check, as the form would, and expects them accepted. The
// tokens are read from the configuration in the repository root, so none
// passes through whoever runs the test. The result page holds both tokens,
// so nothing of it is printed: failures say only what was missing.
func TestLiveSlackCheckForm(t *testing.T) {
	cfg, _, err := config.Load("../..", os.Environ())
	if err != nil {
		t.Fatalf("loading the configuration: %v", err)
	}
	if !cfg.Slack.BotToken.IsSet() || !cfg.Slack.AppToken.IsSet() {
		t.Skip("the Slack tokens are not set")
	}
	bot, app := cfg.Slack.BotToken.Reveal(), cfg.Slack.AppToken.Reveal()
	w, _, logs := newWizard(t, Deps{SlackSpec: slackapp.CurrentSpec()})
	c := signIn(t, w)

	rec := checkTokens(w, c, testOrigin, bot, app)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Errorf("status %d", rec.Code)
	}
	for _, want := range []string{
		`Connected to the <strong>PullCue</strong> workspace as <span class="pill">PullCue</span>.`,
		"The app-level token works too",
		"Save this block now. PullCue has not kept the tokens.",
		`download="pullcue-slack-secrets.env"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the result lacks %q", want)
		}
	}
	if strings.Contains(body, `class="wrong"`) {
		t.Error("the result says something is wrong")
	}
	if !strings.Contains(body, "PULLCUE_SLACK_BOT_TOKEN="+bot+"\nPULLCUE_SLACK_APP_TOKEN="+app+"\n") {
		t.Error("the result lacks the block")
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control %q", rec.Header().Get("Cache-Control"))
	}

	rec = checkTokens(w, c, testOrigin, app, bot)
	body = rec.Body.String()
	for _, want := range []string{"The two tokens look swapped", "The two tokens may be swapped"} {
		if !strings.Contains(body, want) {
			t.Errorf("swapped: the result lacks %q", want)
		}
	}
	if strings.Contains(body, bot) || strings.Contains(body, app) {
		t.Error("swapped: the result holds a token")
	}

	if log := logs.String(); strings.Contains(log, bot) || strings.Contains(log, app) {
		t.Error("the log holds a token")
	}
	if !strings.Contains(logs.String(), `msg="Slack token check" outcome=working bot_token=accepted app_token=accepted`) {
		t.Error("the log lacks the accepted check")
	}
	t.Log("checked: the development tokens are accepted, and swapped they are refused")
}
