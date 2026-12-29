// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// TokenCheck is what Slack said about one token. Neither its error nor its
// reason holds the token.
type TokenCheck struct {
	// Given is false when the token was empty, and was not checked.
	Given bool
	// Err is why the token was not accepted: Slack refused it, or could not
	// be asked. It is nil when Slack accepted the token.
	Err error
	// Refused is true when Slack refused the token itself. Reason then says,
	// in a sentence a person can act on, what is likely wrong and what to do.
	Refused bool
	Reason  string
}

// Accepted reports whether Slack accepted the token.
func (t TokenCheck) Accepted() bool { return t.Given && t.Err == nil }

// Check is what Slack says about the two tokens, as Client.Check found it.
type Check struct {
	// Bot is the bot token's check, by auth.test.
	Bot TokenCheck
	// App is the app-level token's check, by apps.connections.open.
	App TokenCheck

	// What the bot token tells, once Slack accepted it.
	Install Install
	// Workspace is the workspace's name, and BotName the bot's.
	Workspace string
	BotName   string
	// AppID is the Slack App the bot belongs to, from bots.info. AppIDErr is
	// why it could not be read.
	AppID    string
	AppIDErr error
	// Scopes are the bot token's scopes, as Slack reports them. It is nil if
	// Slack reported none. MissingScopes are those of the spec that the token
	// does not have.
	Scopes        []string
	MissingScopes []string

	// TokenAppID is the Slack App the app-level token belongs to, from
	// auth.test called with that token, or empty if it is not known.
	TokenAppID string
}

// OtherApps reports whether the two tokens are known to belong to two
// different Slack Apps.
func (c Check) OtherApps() bool {
	return c.AppID != "" && c.TokenAppID != "" && c.AppID != c.TokenAppID
}

// Problems are the ways the two tokens, both accepted, still fall short, as
// sentences a person can act on.
func (c Check) Problems() []string {
	var p []string
	if len(c.MissingScopes) > 0 {
		p = append(p, fmt.Sprintf("The bot token lacks the scopes %s. Add them under OAuth & permissions, reinstall the Slack App and copy the bot token again.",
			strings.Join(c.MissingScopes, ", ")))
	}
	if c.OtherApps() {
		p = append(p, "The two tokens belong to different Slack Apps. Take both from the same Slack App's settings.")
	}
	return p
}

// Working reports whether Slack accepted both tokens and nothing else is
// wrong.
func (c Check) Working() bool {
	return c.Bot.Accepted() && c.App.Accepted() && len(c.Problems()) == 0
}

// scopesHeader is the header in which Slack's answers list the scopes of the
// token the call was made with. Slack does not document it, so a missing
// header means only that the scopes are not known.
const scopesHeader = "X-Oauth-Scopes"

// The prefixes Slack gives each kind of token.
const (
	botTokenPrefix = "xoxb-"
	appTokenPrefix = "xapp-"
)

// CheckTokens checks a bot token and an app-level token against spec, as
// Client.Check does, with a client of its own that is then dropped. apiURL
// is the Web API's root with a trailing slash. Empty means Slack's own.
//
// A token with the other kind's prefix, an app-level token where the bot
// token belongs or the reverse, is refused as swapped before any call, and
// is not sent to Slack. Only the swap is caught by prefix: a rotated token
// starts xoxe.xoxb-, so a token without xoxb- is not refused for that. A
// token auth.test accepts but names no bot for, such as a user token, is
// refused as not a bot token.
func CheckTokens(ctx context.Context, apiURL, botToken, appToken string, spec Spec) Check {
	botSwapped := strings.HasPrefix(botToken, appTokenPrefix)
	appSwapped := strings.HasPrefix(appToken, botTokenPrefix)
	if botSwapped {
		botToken = ""
	}
	if appSwapped {
		appToken = ""
	}
	c := NewClient(botToken, apiURL).Check(ctx, appToken, spec)
	if c.Bot.Accepted() && c.Install.BotID == "" {
		c.Bot = TokenCheck{Given: true, Refused: true, Reason: notBot,
			Err: errors.New("slack auth.test: the token names no bot, so it is not a bot token")}
	}
	if botSwapped {
		c.Bot = TokenCheck{Given: true, Refused: true, Reason: swappedBot,
			Err: errors.New("slack: the bot token starts with " + appTokenPrefix + ", as an app-level token does")}
	}
	if appSwapped {
		c.App = TokenCheck{Given: true, Refused: true, Reason: swappedApp,
			Err: errors.New("slack: the app-level token starts with " + botTokenPrefix + ", as a bot token does")}
	}
	return c
}

// Check checks the client's bot token and the given app-level token against
// spec. An empty token is not checked.
//
// The bot token is checked with auth.test, which also gives the install
// model, the names and the scopes. The client keeps the install model, as
// CheckInstall does, and the app's ID, as CheckApp does. The app-level token
// is checked with apps.connections.open, which proves it can open the socket.
// The connection it offers is not used. auth.test called with the app-level
// token then names its app.
func (c *Client) Check(ctx context.Context, appToken string, spec Spec) Check {
	var res Check
	if c.token != "" {
		c.checkBotToken(ctx, spec, &res)
	}
	if appToken != "" {
		res.App = c.checkAppToken(ctx, appToken)
		if res.App.Accepted() {
			if a, _, err := c.authTest(ctx, appToken); err == nil {
				res.TokenAppID = a.AppID
			}
		}
	}
	return res
}

func (c *Client) checkBotToken(ctx context.Context, spec Spec, res *Check) {
	res.Bot.Given = true
	a, h, err := c.authTest(ctx, c.token)
	if err != nil {
		res.Bot.Err = err
		res.Bot.Reason, res.Bot.Refused = botReason(errorCode(err))
		return
	}
	if a.AppID != "" && a.UserID == "" {
		// auth.test accepts an app-level token too, and then names only
		// the app.
		res.Bot.Err = errors.New("slack auth.test: the token is an app-level token, not a bot token")
		res.Bot.Refused = true
		res.Bot.Reason = swappedBot
		return
	}
	res.Install = a.install()
	c.mu.Lock()
	c.install = res.Install
	c.mu.Unlock()
	res.Workspace = a.Team
	res.BotName = a.User
	res.Scopes = scopes(h)
	if res.Scopes != nil {
		for _, s := range spec.Scopes {
			if !slices.Contains(res.Scopes, s) {
				res.MissingScopes = append(res.MissingScopes, s)
			}
		}
	}
	bot, err := c.checkBot(ctx)
	if err != nil {
		res.AppIDErr = err
		return
	}
	res.AppID = bot.AppID
	if bot.Name != "" {
		res.BotName = bot.Name
	}
}

func (c *Client) checkAppToken(ctx context.Context, token string) TokenCheck {
	t := TokenCheck{Given: true}
	_, t.Err = c.callWith(ctx, "apps.connections.open", token, nil)
	if t.Err != nil {
		t.Reason, t.Refused = appReason(errorCode(t.Err))
	}
	return t
}

// scopes reads the scopes header, or returns nil if there is none.
func scopes(h http.Header) []string {
	if len(h.Values(scopesHeader)) == 0 {
		return nil
	}
	list := []string{}
	for s := range strings.SplitSeq(h.Get(scopesHeader), ",") {
		if s = strings.TrimSpace(s); s != "" {
			list = append(list, s)
		}
	}
	return list
}

// The sentences for a refused token. Each says what is likely wrong and
// what to do, in the words of the Slack App's settings.
const (
	swappedBot = "This is the app-level token, not the bot token. The two tokens look swapped: the bot token starts with xoxb- and the app-level token with xapp-."
	swappedApp = "This is not an app-level token. The two tokens may be swapped: the app-level token starts with xapp- and the bot token with xoxb-."

	unknownBot = "Slack does not recognise this bot token. It may be cut short, or have quotes or spaces around it. Copy the Bot User OAuth Token again from OAuth & permissions."
	unknownApp = "Slack does not recognise this app-level token. It may be cut short, or have quotes or spaces around it. Copy it again from Basic information, under App-Level Tokens."

	revokedBot = "This bot token no longer works: it was revoked, or the Slack App was uninstalled. Install it again and copy the new Bot User OAuth Token."
	revokedApp = "This app-level token no longer works: it was revoked. Generate a new one under Basic information, App-Level Tokens, with the connections:write scope."

	notBot = "Slack does not accept this kind of token as the bot token. Copy the Bot User OAuth Token, which starts with xoxb-, from OAuth & permissions."

	noScopeApp = "This app-level token lacks the connections:write scope. Generate a new one under Basic information, App-Level Tokens, with that scope."
)

// botReason turns Slack's error code for the bot token into a sentence. ok
// is false if the code is not about the token, such as a rate limit.
func botReason(code string) (reason string, ok bool) {
	switch code {
	case "invalid_auth", "not_authed":
		return unknownBot, true
	case "token_revoked", "token_expired", "account_inactive":
		return revokedBot, true
	case "not_allowed_token_type":
		return notBot, true
	}
	return "", false
}

// appReason turns Slack's error code for the app-level token into a
// sentence. ok is false if the code is not about the token.
func appReason(code string) (reason string, ok bool) {
	switch code {
	case "not_allowed_token_type":
		return swappedApp, true
	case "invalid_auth", "not_authed":
		return unknownApp, true
	case "token_revoked", "token_expired", "account_inactive":
		return revokedApp, true
	case "missing_scope":
		return noScopeApp, true
	}
	return "", false
}
