// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
)

// testAddresses are the addresses of a deployment at pullcue.example.com.
var testAddresses = Addresses{
	Homepage: Homepage,
	Webhook:  "https://pullcue.example.com/github/webhook",
	Callback: "https://pullcue.example.com/github/connect",
	Redirect: "https://pullcue.example.com/setup/github/created",
	Setup:    "https://pullcue.example.com/github/installed",
}

func TestManifestGolden(t *testing.T) {
	got := CurrentSpec().Manifest(AppName("example-org"), testAddresses)
	want, err := os.ReadFile("testdata/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, want); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, compact.Bytes()) {
		t.Errorf("manifest =\n%s\nwant\n%s", got, compact.Bytes())
	}
}

func TestManifestHasTheSpec(t *testing.T) {
	spec := CurrentSpec()
	var m struct {
		Name           string `json:"name"`
		URL            string `json:"url"`
		HookAttributes struct {
			URL    string `json:"url"`
			Active bool   `json:"active"`
		} `json:"hook_attributes"`
		RedirectURL   string            `json:"redirect_url"`
		CallbackURLs  []string          `json:"callback_urls"`
		SetupURL      string            `json:"setup_url"`
		Description   string            `json:"description"`
		Public        *bool             `json:"public"`
		Events        []string          `json:"default_events"`
		Permissions   map[string]string `json:"default_permissions"`
		RequestOAuth  *bool             `json:"request_oauth_on_install"`
		SetupOnUpdate *bool             `json:"setup_on_update"`
	}
	if err := json.Unmarshal(spec.Manifest("PullCue acme", testAddresses), &m); err != nil {
		t.Fatal(err)
	}
	if m.Name != "PullCue acme" || m.URL != "https://pullcue.dev/" || m.Description != "Tells you in Slack when a pull request needs your attention." {
		t.Errorf("name %q, url %q, description %q", m.Name, m.URL, m.Description)
	}
	if m.HookAttributes.URL != testAddresses.Webhook || !m.HookAttributes.Active {
		t.Errorf("hook %+v", m.HookAttributes)
	}
	if m.RedirectURL != testAddresses.Redirect || m.SetupURL != testAddresses.Setup ||
		!slices.Equal(m.CallbackURLs, []string{testAddresses.Callback}) {
		t.Errorf("redirect %q, setup %q, callbacks %q", m.RedirectURL, m.SetupURL, m.CallbackURLs)
	}
	if m.Public == nil || *m.Public {
		t.Errorf("public = %v, want false", m.Public)
	}
	if m.RequestOAuth != nil || m.SetupOnUpdate != nil {
		t.Errorf("request_oauth_on_install %v, setup_on_update %v: want both left out", m.RequestOAuth, m.SetupOnUpdate)
	}
	for _, e := range spec.Events {
		if !slices.Contains(m.Events, e) {
			t.Errorf("event %s is missing", e)
		}
	}
	if len(m.Events) != len(spec.Events) {
		t.Errorf("events %q, want %q", m.Events, spec.Events)
	}
	if !maps.Equal(m.Permissions, spec.Permissions) {
		t.Errorf("permissions %v, want %v", m.Permissions, spec.Permissions)
	}
	// A manifest built from it compares equal with the spec.
	if d := spec.Diff(Registration{Permissions: m.Permissions, Events: m.Events}); len(d) != 0 {
		t.Errorf("differences %q", d)
	}
}

func TestRegistrationURL(t *testing.T) {
	spec := CurrentSpec()
	tests := []struct {
		kind   OwnerKind
		path   string
		public []string
	}{
		{Organization, "/organizations/example-org/settings/apps/new", []string{"false"}},
		{Enterprise, "/enterprises/example-org/settings/apps/new", nil},
	}
	for _, tt := range tests {
		t.Run(string(tt.kind), func(t *testing.T) {
			link, err := spec.RegistrationURL("https://github.com/", tt.kind, "example-org", testAddresses)
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(link)
			if err != nil {
				t.Fatal(err)
			}
			if u.Scheme != "https" || u.Host != "github.com" || u.Path != tt.path {
				t.Errorf("address %s://%s%s, want https://github.com%s", u.Scheme, u.Host, u.Path, tt.path)
			}
			q := u.Query()
			want := url.Values{
				"name":                     {"PullCue example-org"},
				"url":                      {"https://pullcue.dev/"},
				"description":              {"Tells you in Slack when a pull request needs your attention."},
				"callback_urls[]":          {"https://pullcue.example.com/github/connect"},
				"setup_url":                {"https://pullcue.example.com/github/installed"},
				"request_oauth_on_install": {"false"},
				"webhook_active":           {"true"},
				"webhook_url":              {"https://pullcue.example.com/github/webhook"},
				"events[]":                 spec.Events,
			}
			if tt.public != nil {
				want["public"] = tt.public
			}
			for perm, level := range spec.Permissions {
				want[perm] = []string{level}
			}
			for k, v := range want {
				if !slices.Equal(q[k], v) {
					t.Errorf("%s = %q, want %q", k, q[k], v)
				}
			}
			for k := range q {
				if _, ok := want[k]; !ok {
					t.Errorf("unexpected parameter %s = %q", k, q[k])
				}
			}
			for _, absent := range []string{"redirect_url", "webhook_secret", "created"} {
				if strings.Contains(link, absent) {
					t.Errorf("the link names %s: %s", absent, link)
				}
			}
		})
	}
}

func TestRegistrationURLEscapesAndRefuses(t *testing.T) {
	spec := CurrentSpec()
	link, err := spec.RegistrationURL("https://ghe.example.com", Enterprise, "a b/c", testAddresses)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(link, "https://ghe.example.com/enterprises/a%20b%2Fc/settings/apps/new?") {
		t.Errorf("link %s", link)
	}
	if _, err := spec.RegistrationURL("https://github.com", "user", "jane", testAddresses); err == nil {
		t.Error("a personal account was accepted")
	}
	if _, err := spec.RegistrationURL("https://github.com", Organization, " ", testAddresses); err == nil {
		t.Error("an empty name was accepted")
	}
}

func TestManifestFormURL(t *testing.T) {
	tests := []struct {
		owner Account
		want  string
	}{
		{Account{Login: "pullcue", Type: "Organization"}, "https://github.com/organizations/pullcue/settings/apps/new?state=s%2B1"},
		{Account{Login: "jane", Type: "User"}, "https://github.com/settings/apps/new?state=s%2B1"},
	}
	for _, tt := range tests {
		got, err := ManifestFormURL("https://github.com/", tt.owner, "s+1")
		if err != nil || got != tt.want {
			t.Errorf("%s: %q, %v, want %q", tt.owner.Type, got, err, tt.want)
		}
	}
	if _, err := ManifestFormURL("https://github.com", Account{Login: "a-bot", Type: "Bot"}, "s"); err == nil {
		t.Error("a bot was accepted as an owner")
	}
}
