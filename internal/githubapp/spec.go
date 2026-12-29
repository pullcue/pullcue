// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"fmt"
	"slices"
	"strings"
)

// The paths under the base URL that the app's registration points at.
const (
	WebhookPath = "/github/webhook"
	// ConnectPath is the app's callback address, where GitHub sends a user
	// back after authorising. Linking an account starts there too.
	ConnectPath = "/github/connect"
	// InstalledPath is where GitHub sends the owner after installing the app.
	InstalledPath = "/github/installed"
)

// Spec is what this release of PullCue expects of its GitHub App: the
// permissions, the webhook events and the URL paths.
type Spec struct {
	// Permissions maps each permission to the lowest level that will do.
	Permissions map[string]string
	// Events are the webhook events the app must be subscribed to. GitHub
	// sends installation, installation_repositories and ping to every app
	// without a subscription, so they are not listed.
	Events       []string
	WebhookPath  string
	CallbackPath string
}

// CurrentSpec returns what this release expects.
func CurrentSpec() Spec {
	return Spec{
		Permissions: map[string]string{
			"metadata":      "read",
			"pull_requests": "read",
			"checks":        "read",
			"statuses":      "read",
			"actions":       "read",
			"members":       "read",
		},
		Events: []string{
			"check_run",
			"organization",
			"pull_request",
			"pull_request_review",
			"status",
			"workflow_run",
		},
		WebhookPath:  WebhookPath,
		CallbackPath: ConnectPath,
	}
}

// levels orders permission levels. A level that is not listed meets no
// requirement.
var levels = map[string]int{"read": 1, "write": 2, "admin": 3}

// permissionNames are GitHub's own names, on an app's settings page and
// registration form, for the permissions a Spec asks for, and whether each
// is an organisation permission rather than a repository one. A permission
// added to CurrentSpec needs a line here, which a test checks.
var permissionNames = map[string]struct {
	name         string
	organization bool
}{
	"actions":       {"Actions", false},
	"checks":        {"Checks", false},
	"statuses":      {"Commit statuses", false},
	"issues":        {"Issues", false},
	"metadata":      {"Metadata", false},
	"pull_requests": {"Pull requests", false},
	"members":       {"Members", true},
}

// extraNames are GitHub's names for permissions PullCue never asks for, where
// the permission's key does not give the name. The rest are named from the key.
var extraNames = map[string]string{
	"actions_variables":            "Variables",
	"emails":                       "Email addresses",
	"organization_hooks":           "Organization webhooks",
	"repository_advisories":        "Repository security advisories",
	"repository_custom_properties": "Custom properties",
	"repository_hooks":             "Webhooks",
	"security_events":              "Code scanning alerts",
	"vulnerability_alerts":         "Dependabot alerts",
}

// levelNames are GitHub's names for the permission levels.
var levelNames = map[string]string{"read": "Read-only", "write": "Read and write", "admin": "Admin"}

// Permission is one of a Spec's permissions as GitHub's pages name it.
type Permission struct {
	// Name is GitHub's name for the permission, such as "Commit statuses",
	// and Level its name for the level, such as "Read-only".
	Name  string
	Level string
	// Organization says it is an organisation permission, not a
	// repository one.
	Organization bool
}

// Named returns the spec's permissions as GitHub's pages name them, in the
// order of their names. A permission or level whose name GitHub's pages use
// is not known here keeps the spec's.
func (s Spec) Named() []Permission {
	perms := make([]Permission, 0, len(s.Permissions))
	for perm, level := range s.Permissions {
		p := Permission{Name: perm, Level: level}
		if n, ok := permissionNames[perm]; ok {
			p.Name, p.Organization = n.name, n.organization
		}
		if n, ok := levelNames[level]; ok {
			p.Level = n
		}
		perms = append(perms, p)
	}
	slices.SortFunc(perms, func(a, b Permission) int { return strings.Compare(a.Name, b.Name) })
	return perms
}

// EventNames returns GitHub's names for the spec's events, as its pages
// show them, in the spec's order: check_run is "Check run".
func (s Spec) EventNames() []string {
	names := make([]string, len(s.Events))
	for n, e := range s.Events {
		name := strings.ReplaceAll(e, "_", " ")
		if name != "" {
			name = strings.ToUpper(name[:1]) + name[1:]
		}
		names[n] = name
	}
	return names
}

// Diff lists, in a stable order, each way the registration falls short of
// the spec: a permission missing or at a lower level, or an event not
// subscribed to. Excess reports a higher level, or a permission the spec does
// not ask for. An event the spec does not ask for is not reported.
func (s Spec) Diff(reg Registration) []string {
	var diffs []string
	names := make([]string, 0, len(s.Permissions))
	for name := range s.Permissions {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		want := s.Permissions[name]
		has, ok := reg.Permissions[name]
		switch {
		case !ok || has == "none":
			diffs = append(diffs, fmt.Sprintf("this version of PullCue needs %s access to %s, and the GitHub App has none", want, name))
		case levels[has] < levels[want]:
			diffs = append(diffs, fmt.Sprintf("this version of PullCue needs %s access to %s, and the GitHub App has only %s", want, name, has))
		}
	}
	for _, event := range s.Events {
		if !slices.Contains(reg.Events, event) {
			diffs = append(diffs, fmt.Sprintf("this version of PullCue needs the event %s, and the GitHub App is not subscribed to it", event))
		}
	}
	return diffs
}

// Excess lists, in the order of their names, each permission the registration
// has beyond the spec: one the spec does not ask for, or one at a higher level.
// PullCue works all the same, but whoever got hold of its credentials could do
// more with them.
func (s Spec) Excess(reg Registration) []string {
	var excess []string
	for perm, has := range reg.Permissions {
		want, asked := s.Permissions[perm]
		switch {
		case has == "none":
		case !asked:
			excess = append(excess, fmt.Sprintf("%s: %s, which PullCue does not need", permissionName(perm), levelName(has)))
		case levels[has] > levels[want]:
			excess = append(excess, fmt.Sprintf("%s: %s, but PullCue needs %s", permissionName(perm), levelName(has), levelName(want)))
		}
	}
	slices.Sort(excess)
	return excess
}

// ReadOnly reports whether every permission the app has is for reading alone. It
// is false for a registration that holds none, which is one that could not be
// read.
func (r Registration) ReadOnly() bool {
	for _, level := range r.Permissions {
		if level != "read" && level != "none" {
			return false
		}
	}
	return len(r.Permissions) > 0
}

// permissionName is GitHub's name for a permission, or one made from its key,
// such as "Contents" from contents, if its name is not known here.
func permissionName(perm string) string {
	if n, ok := permissionNames[perm]; ok {
		return n.name
	}
	if n, ok := extraNames[perm]; ok {
		return n
	}
	name := strings.ReplaceAll(perm, "_", " ")
	if name == "" {
		return perm
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// levelName is GitHub's name for a permission level, or the level itself if it
// is not in levelNames.
func levelName(level string) string {
	if n, ok := levelNames[level]; ok {
		return n
	}
	return level
}

// ExcessWarning is what to tell whoever runs PullCue when the app has the
// permissions in excess, which Spec.Excess gives: sentences for the log and
// PullCue's pages. It is nil if there are none. web is GitHub's web address.
func (r Registration) ExcessWarning(web string, excess []string) []string {
	if len(excess) == 0 {
		return nil
	}
	fix := "PullCue does not use them. To take them away, open the GitHub App's settings on GitHub, choose Permissions & events, and set each one to what PullCue needs, or to No access."
	if u := r.Owner.AppSettingsURL(web, r.Slug); u != "" {
		fix += " The settings are at " + u + "."
	}
	return []string{"The GitHub App has more permissions than PullCue needs. " + strings.Join(excess, ". ") + ".", fix}
}
