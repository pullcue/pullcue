// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// Homepage is the homepage every PullCue app's registration names.
const Homepage = "https://pullcue.dev/"

// Description is the description of every PullCue app's registration, the
// same sentence as the Slack App's.
const Description = "Tells you in Slack when a pull request needs your attention."

// AppName is the name suggested for the app of an owner, an organisation,
// enterprise or personal account. A GitHub App's name must be unique across
// GitHub, so the owner's name is part of it.
func AppName(owner string) string { return "PullCue " + owner }

// Addresses are the addresses an app's registration points at.
type Addresses struct {
	// Homepage is the app's homepage.
	Homepage string
	// Webhook and Callback are PullCue's webhook and account-linking
	// callback.
	Webhook  string
	Callback string
	// Redirect is where GitHub sends the owner after creating the app from a
	// manifest, with the code to exchange.
	Redirect string
	// Setup is where GitHub sends the owner after installing the app.
	Setup string
}

// manifest is a GitHub App manifest. The fields are in the order GitHub's
// documentation lists them.
type manifest struct {
	Name           string            `json:"name"`
	URL            string            `json:"url"`
	HookAttributes hookAttributes    `json:"hook_attributes"`
	RedirectURL    string            `json:"redirect_url"`
	CallbackURLs   []string          `json:"callback_urls"`
	SetupURL       string            `json:"setup_url"`
	Description    string            `json:"description"`
	Public         bool              `json:"public"`
	DefaultEvents  []string          `json:"default_events"`
	Permissions    map[string]string `json:"default_permissions"`
}

type hookAttributes struct {
	URL    string `json:"url"`
	Active bool   `json:"active"`
}

// Manifest returns the manifest that creates the app named name, as JSON:
// the spec's permissions and events, an active webhook, the addresses, the
// description, and private to its owner. A user authorising on install and
// a redirect on update are left off, as GitHub has them by default.
func (s Spec) Manifest(name string, a Addresses) []byte {
	m := manifest{
		Name:           name,
		URL:            a.Homepage,
		HookAttributes: hookAttributes{URL: a.Webhook, Active: true},
		RedirectURL:    a.Redirect,
		CallbackURLs:   []string{a.Callback},
		SetupURL:       a.Setup,
		Description:    Description,
		Public:         false,
		DefaultEvents:  slices.Clone(s.Events),
		Permissions:    s.Permissions,
	}
	// Strings, a slice of strings and a map of strings always marshal.
	data, _ := json.Marshal(m)
	return data
}

// OwnerKind says what owns an app registered by hand.
type OwnerKind string

// The owners an app can be registered for by hand.
const (
	Organization OwnerKind = "organization"
	Enterprise   OwnerKind = "enterprise"
)

// RegistrationURL returns the address of GitHub's registration form for an
// app owned by the organisation or enterprise called name, with every field
// filled in from the spec and the addresses except the webhook secret, which
// cannot be passed this way. web is GitHub's site, such as
// https://github.com. The setup address is filled in, so that GitHub sends
// the owner to PullCue after installing, as for an app created from a
// manifest. The redirect address is not used, since the form has no
// redirect. The app is private to an organisation. For an enterprise,
// GitHub decides which organisations may install it, so nothing is said.
func (s Spec) RegistrationURL(web string, kind OwnerKind, name string, a Addresses) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New("the owner's name is empty")
	}
	var form string
	switch kind {
	case Organization:
		form = "/organizations/"
	case Enterprise:
		form = "/enterprises/"
	default:
		return "", fmt.Errorf("a GitHub App is registered by hand for an organisation or an enterprise, not %q", kind)
	}
	q := url.Values{
		"name":                     {AppName(name)},
		"url":                      {a.Homepage},
		"description":              {Description},
		"callback_urls[]":          {a.Callback},
		"setup_url":                {a.Setup},
		"request_oauth_on_install": {"false"},
		"webhook_active":           {"true"},
		"webhook_url":              {a.Webhook},
		"events[]":                 slices.Clone(s.Events),
	}
	if kind == Organization {
		q.Set("public", "false")
	}
	for perm, level := range s.Permissions {
		q.Set(perm, level)
	}
	return strings.TrimRight(web, "/") + form + url.PathEscape(name) + "/settings/apps/new?" + q.Encode(), nil
}

// ManifestFormURL returns the address the browser posts a manifest to, to
// create an app owned by owner: an organisation's form, or the personal
// account's own. GitHub sends state back unchanged. A personal account's app
// belongs to whoever is signed in to GitHub, so the account's login is not
// in its address.
func ManifestFormURL(web string, owner Account, state string) (string, error) {
	var form string
	switch owner.Type {
	case "Organization":
		form = "/organizations/" + url.PathEscape(owner.Login) + "/settings/apps/new"
	case "User":
		form = "/settings/apps/new"
	default:
		return "", fmt.Errorf("GitHub account %s is a %s, which cannot own a GitHub App", owner.Login, owner.Type)
	}
	return strings.TrimRight(web, "/") + form + "?" + url.Values{"state": {state}}.Encode(), nil
}
