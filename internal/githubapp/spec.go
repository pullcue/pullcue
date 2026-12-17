package githubapp

import (
	"fmt"
	"slices"
)

// The paths under the base URL that the app's registration points at.
const (
	WebhookPath  = "/github/webhook"
	CallbackPath = "/github/callback"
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
			"issues":        "read",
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
		CallbackPath: CallbackPath,
	}
}

// levels orders permission levels. A level that is not listed meets no
// requirement.
var levels = map[string]int{"read": 1, "write": 2, "admin": 3}

// Diff lists, in a stable order, each way the registration falls short of
// the spec: a permission missing or at a lower level, or an event not
// subscribed to. A higher level, or a permission or event the spec does not
// ask for, is not reported.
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
		case !ok:
			diffs = append(diffs, fmt.Sprintf("permission %s: this release needs %s, and the app does not have it", name, want))
		case levels[has] < levels[want]:
			diffs = append(diffs, fmt.Sprintf("permission %s: this release needs %s, and the app has %s", name, want, has))
		}
	}
	for _, event := range s.Events {
		if !slices.Contains(reg.Events, event) {
			diffs = append(diffs, fmt.Sprintf("event %s: this release needs it, and the app is not subscribed to it", event))
		}
	}
	return diffs
}
