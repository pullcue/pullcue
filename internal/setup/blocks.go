// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"encoding/base64"
	"strconv"
	"strings"

	"github.com/pullcue/pullcue/internal/githubapp"
)

// A block is a half's credentials as KEY=value lines, in the env file format
// PullCue reads, each line ending with a line feed. It is what the owner
// stores, and the only text the setup page shows that holds a secret.

// The names a block is downloaded as. They name no app, so that the
// install guide's commands work as written.
const (
	githubBlockFile = "pullcue-github-secrets.env"
	slackBlockFile  = "pullcue-slack-secrets.env"
)

// githubBlock is the GitHub half's five lines, in the order the page shows
// them. The private key is the PEM, base64-encoded on one line.
func githubBlock(app githubapp.CreatedApp) string {
	return block(
		"PULLCUE_GITHUB_APP_ID", strconv.FormatInt(app.ID, 10),
		"PULLCUE_GITHUB_CLIENT_ID", app.ClientID,
		"PULLCUE_GITHUB_CLIENT_SECRET", app.ClientSecret,
		"PULLCUE_GITHUB_PRIVATE_KEY", base64.StdEncoding.EncodeToString([]byte(app.PEM)),
		"PULLCUE_GITHUB_WEBHOOK_SECRET", app.WebhookSecret,
	)
}

// slackBlock is the Slack half's two lines.
func slackBlock(botToken, appToken string) string {
	return block(
		"PULLCUE_SLACK_BOT_TOKEN", botToken,
		"PULLCUE_SLACK_APP_TOKEN", appToken,
	)
}

// block writes name and value pairs as lines.
func block(pairs ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		b.WriteString(pairs[i] + "=" + pairs[i+1] + "\n")
	}
	return b.String()
}
