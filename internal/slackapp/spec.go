// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
)

// Spec is what this release of PullCue expects of its Slack App: its
// names, the bot's scopes and events, the slash command, and the settings
// that turn on interactivity, Socket Mode and the App Home tabs.
type Spec struct {
	// Name is the app's name in Slack.
	Name string
	// Description is the short description Slack shows for the app.
	Description string
	// BotName is the name the bot's messages are shown under.
	BotName string
	// Scopes are the bot token's scopes.
	Scopes []string
	// BotEvents are the events the bot is subscribed to.
	BotEvents []string
	// Command is the slash command, with its description and usage hint.
	Command            string
	CommandDescription string
	CommandUsageHint   string
	// Interactivity lets buttons and forms reach the app.
	Interactivity bool
	// SocketMode delivers events, commands and interactions over the
	// websocket, so Slack needs no request URL.
	SocketMode bool
	// HomeTab and MessagesTab turn on the App Home's two tabs. The Messages
	// tab holds PullCue's DMs. With MessagesTabReadOnly nobody can write in
	// it, since PullCue reads no message sent to it.
	HomeTab             bool
	MessagesTab         bool
	MessagesTabReadOnly bool
}

// CurrentSpec returns what this release expects.
func CurrentSpec() Spec {
	return Spec{
		Name:                "PullCue",
		Description:         "Tells you in Slack when a pull request needs your attention.",
		BotName:             "PullCue",
		Scopes:              slices.Concat([]string{"commands", "chat:write", reactScope, "users:read"}, membershipScopes, []string{joinScope, groupsScope}),
		BotEvents:           []string{"app_home_opened", "user_change"},
		Command:             "/pullcue",
		CommandDescription:  "Link your GitHub account, or manage this channel's notifications",
		CommandUsageHint:    "connect | disconnect | list | add",
		Interactivity:       true,
		SocketMode:          true,
		HomeTab:             true,
		MessagesTab:         true,
		MessagesTabReadOnly: true,
	}
}

// The parts of a Slack App manifest that PullCue sets, in Slack's JSON
// format.
type manifest struct {
	DisplayInformation struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"display_information"`
	Features struct {
		AppHome struct {
			HomeTabEnabled             bool `json:"home_tab_enabled"`
			MessagesTabEnabled         bool `json:"messages_tab_enabled"`
			MessagesTabReadOnlyEnabled bool `json:"messages_tab_read_only_enabled"`
		} `json:"app_home"`
		BotUser struct {
			DisplayName string `json:"display_name"`
		} `json:"bot_user"`
		SlashCommands []manifestCommand `json:"slash_commands"`
	} `json:"features"`
	OAuthConfig struct {
		RedirectURLs []string `json:"redirect_urls,omitempty"`
		Scopes       struct {
			Bot []string `json:"bot"`
		} `json:"scopes"`
	} `json:"oauth_config"`
	Settings struct {
		EventSubscriptions struct {
			BotEvents []string `json:"bot_events"`
		} `json:"event_subscriptions"`
		Interactivity struct {
			IsEnabled bool `json:"is_enabled"`
		} `json:"interactivity"`
		OrgDeployEnabled  bool `json:"org_deploy_enabled"`
		SocketModeEnabled bool `json:"socket_mode_enabled"`
	} `json:"settings"`
}

type manifestCommand struct {
	Command      string `json:"command"`
	Description  string `json:"description"`
	UsageHint    string `json:"usage_hint"`
	ShouldEscape bool   `json:"should_escape"`
}

// Manifest renders the spec as a Slack App manifest in JSON. With orgLevel
// the app can be installed on a whole Enterprise Grid organisation. That
// is the only difference between the two.
func (s Spec) Manifest(orgLevel bool) ([]byte, error) {
	return json.MarshalIndent(s.manifest(orgLevel), "", "  ")
}

// CreateURL is the address of Slack's page for creating an app, filled in
// with the spec's manifest, so that whoever opens it has only to pick a
// workspace and confirm. orgLevel is as for Manifest.
func (s Spec) CreateURL(orgLevel bool) string {
	// A manifest is strings, lists of strings and booleans, which always
	// encode.
	m, _ := json.Marshal(s.manifest(orgLevel))
	return "https://api.slack.com/apps?new_app=1&manifest_json=" + strings.ReplaceAll(url.QueryEscape(string(m)), "+", "%20")
}

// redirectManifest is the manifest with one redirect address, for a Slack App
// that is installed through OAuth. orgLevel is as for Manifest.
func (s Spec) redirectManifest(orgLevel bool, redirect string) string {
	m := s.manifest(orgLevel)
	m.OAuthConfig.RedirectURLs = []string{redirect}
	// It always encodes, as in CreateURL.
	data, _ := json.Marshal(m)
	return string(data)
}

func (s Spec) manifest(orgLevel bool) manifest {
	var m manifest
	m.DisplayInformation.Name = s.Name
	m.DisplayInformation.Description = s.Description
	m.Features.AppHome.HomeTabEnabled = s.HomeTab
	m.Features.AppHome.MessagesTabEnabled = s.MessagesTab
	m.Features.AppHome.MessagesTabReadOnlyEnabled = s.MessagesTabReadOnly
	m.Features.BotUser.DisplayName = s.BotName
	m.Features.SlashCommands = []manifestCommand{{
		Command:     s.Command,
		Description: s.CommandDescription,
		UsageHint:   s.CommandUsageHint,
	}}
	m.OAuthConfig.Scopes.Bot = s.Scopes
	m.Settings.EventSubscriptions.BotEvents = s.BotEvents
	m.Settings.Interactivity.IsEnabled = s.Interactivity
	m.Settings.OrgDeployEnabled = orgLevel
	m.Settings.SocketModeEnabled = s.SocketMode
	return m
}
