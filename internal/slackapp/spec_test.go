// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestManifest(t *testing.T) {
	for _, orgLevel := range []bool{false, true} {
		raw, err := CurrentSpec().Manifest(orgLevel)
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			DisplayInformation struct {
				Name string `json:"name"`
			} `json:"display_information"`
			Features struct {
				AppHome struct {
					HomeTab          bool `json:"home_tab_enabled"`
					MessagesTab      bool `json:"messages_tab_enabled"`
					MessagesReadOnly bool `json:"messages_tab_read_only_enabled"`
				} `json:"app_home"`
				BotUser struct {
					DisplayName string `json:"display_name"`
				} `json:"bot_user"`
				SlashCommands []struct {
					Command string `json:"command"`
				} `json:"slash_commands"`
			} `json:"features"`
			OAuthConfig struct {
				Scopes struct {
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
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if m.DisplayInformation.Name != "PullCue" || m.Features.BotUser.DisplayName != "PullCue" {
			t.Errorf("names %q and %q", m.DisplayInformation.Name, m.Features.BotUser.DisplayName)
		}
		if a := m.Features.AppHome; !a.HomeTab || !a.MessagesTab || !a.MessagesReadOnly {
			t.Errorf("app home %+v", a)
		}
		if len(m.Features.SlashCommands) != 1 || m.Features.SlashCommands[0].Command != "/pullcue" {
			t.Errorf("commands %+v", m.Features.SlashCommands)
		}
		if want := []string{"commands", "chat:write", "reactions:write", "users:read", "channels:read", "groups:read", "channels:join", "usergroups:read"}; !reflect.DeepEqual(m.OAuthConfig.Scopes.Bot, want) {
			t.Errorf("scopes %v, want %v", m.OAuthConfig.Scopes.Bot, want)
		}
		if want := []string{"app_home_opened", "user_change"}; !reflect.DeepEqual(m.Settings.EventSubscriptions.BotEvents, want) {
			t.Errorf("events %v, want %v", m.Settings.EventSubscriptions.BotEvents, want)
		}
		if !m.Settings.Interactivity.IsEnabled || !m.Settings.SocketModeEnabled {
			t.Errorf("settings %+v", m.Settings)
		}
		if m.Settings.OrgDeployEnabled != orgLevel {
			t.Errorf("org_deploy_enabled %v with orgLevel %v", m.Settings.OrgDeployEnabled, orgLevel)
		}
	}
}

// TestManifestsDifferByOneSetting checks that the workspace and org-level
// manifests differ only in org_deploy_enabled.
func TestManifestsDifferByOneSetting(t *testing.T) {
	decode := func(orgLevel bool) map[string]any {
		raw, err := CurrentSpec().Manifest(orgLevel)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		delete(m["settings"].(map[string]any), "org_deploy_enabled")
		return m
	}
	if a, b := decode(false), decode(true); !reflect.DeepEqual(a, b) {
		t.Errorf("the manifests differ in more than org_deploy_enabled:\n%v\n%v", a, b)
	}
}

// TestRedirectManifest checks that the manifest for an install through
// OAuth is the plain manifest with one redirect address, for one workspace and
// for an organisation, and that the plain manifests do not mention one.
func TestRedirectManifest(t *testing.T) {
	const redirect = "https://pullcue.example/setup/slack/installed"
	for _, orgLevel := range []bool{true, false} {
		var got, want map[string]any
		if err := json.Unmarshal([]byte(CurrentSpec().redirectManifest(orgLevel, redirect)), &got); err != nil {
			t.Fatal(err)
		}
		oauth := got["oauth_config"].(map[string]any)
		if u := oauth["redirect_urls"]; !reflect.DeepEqual(u, []any{redirect}) {
			t.Errorf("redirect addresses %v", u)
		}
		delete(oauth, "redirect_urls")
		raw, err := CurrentSpec().Manifest(orgLevel)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "redirect_urls") || strings.Contains(CurrentSpec().CreateURL(orgLevel), "redirect_urls") {
			t.Errorf("a manifest with orgLevel %v names redirect addresses", orgLevel)
		}
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("but for the redirect address, the manifest with orgLevel %v is\n%v\nwant\n%v", orgLevel, got, want)
		}
	}
}
