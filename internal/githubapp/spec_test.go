// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// matching returns a registration that has exactly what the spec asks for.
func matching() Registration {
	s := CurrentSpec()
	return Registration{
		Slug:        "pullcue",
		Permissions: maps.Clone(s.Permissions),
		Events:      slices.Clone(s.Events),
	}
}

func TestSpecDiff(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Registration)
		want   []string
	}{
		{"matching", func(*Registration) {}, nil},
		{"missing permission", func(r *Registration) { delete(r.Permissions, "checks") },
			[]string{"this version of PullCue needs read access to checks, and the GitHub App has none"}},
		{"lower level", func(r *Registration) { r.Permissions["members"] = "none" },
			[]string{"this version of PullCue needs read access to members, and the GitHub App has none"}},
		{"missing event", func(r *Registration) {
			r.Events = slices.DeleteFunc(r.Events, func(e string) bool { return e == "status" })
		},
			[]string{"this version of PullCue needs the event status, and the GitHub App is not subscribed to it"}},
		{"several, in a stable order", func(r *Registration) {
			delete(r.Permissions, "statuses")
			delete(r.Permissions, "actions")
			r.Events = r.Events[:0]
		}, []string{
			"this version of PullCue needs read access to actions, and the GitHub App has none",
			"this version of PullCue needs read access to statuses, and the GitHub App has none",
			"this version of PullCue needs the event check_run, and the GitHub App is not subscribed to it",
			"this version of PullCue needs the event organization, and the GitHub App is not subscribed to it",
			"this version of PullCue needs the event pull_request, and the GitHub App is not subscribed to it",
			"this version of PullCue needs the event pull_request_review, and the GitHub App is not subscribed to it",
			"this version of PullCue needs the event status, and the GitHub App is not subscribed to it",
			"this version of PullCue needs the event workflow_run, and the GitHub App is not subscribed to it",
		}},
		{"extras and higher levels are not reported", func(r *Registration) {
			r.Permissions["contents"] = "read"
			r.Permissions["pull_requests"] = "write"
			r.Permissions["metadata"] = "admin"
			r.Events = append(r.Events, "push", "issue_comment")
		}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := matching()
			tt.change(&reg)
			if got := CurrentSpec().Diff(reg); !slices.Equal(got, tt.want) {
				t.Errorf("Diff =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

func TestSpecExcess(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Registration)
		want   []string
	}{
		{"matching", func(*Registration) {}, nil},
		{"a missing permission is no excess", func(r *Registration) { delete(r.Permissions, "checks") }, nil},
		{"no access", func(r *Registration) { r.Permissions["contents"] = "none" }, nil},
		{"an extra event", func(r *Registration) { r.Events = append(r.Events, "push") }, nil},
		{"extra permissions and a higher level, in order", func(r *Registration) {
			r.Permissions["pull_requests"] = "write"
			r.Permissions["organization_administration"] = "read"
			r.Permissions["contents"] = "write"
			r.Permissions["members"] = "admin"
		}, []string{
			"Contents: Read and write, which PullCue does not need",
			"Members: Admin, but PullCue needs Read-only",
			"Organization administration: Read-only, which PullCue does not need",
			"Pull requests: Read and write, but PullCue needs Read-only",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := matching()
			tt.change(&reg)
			if got := CurrentSpec().Excess(reg); !slices.Equal(got, tt.want) {
				t.Errorf("Excess =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

// A permission PullCue never asks for has GitHub's own name where its key does
// not give it.
func TestPermissionName(t *testing.T) {
	for perm, want := range map[string]string{
		"contents": "Contents", "security_events": "Code scanning alerts",
		"repository_hooks": "Webhooks", "secret_scanning_alerts": "Secret scanning alerts",
		"statuses": "Commit statuses",
	} {
		if got := permissionName(perm); got != want {
			t.Errorf("permissionName(%q) = %q, want %q", perm, got, want)
		}
	}
}

func TestExcessWarning(t *testing.T) {
	reg := Registration{Slug: "pullcue", Owner: Account{Login: "acme", Type: "Organization"}}
	if w := reg.ExcessWarning("https://github.com", nil); w != nil {
		t.Errorf("a warning about nothing: %q", w)
	}
	w := strings.Join(reg.ExcessWarning("https://github.com", []string{"Contents: Read-only, which PullCue does not need"}), " ")
	for _, want := range []string{"Contents: Read-only, which PullCue does not need.", "https://github.com/organizations/acme/settings/apps/pullcue."} {
		if !strings.Contains(w, want) {
			t.Errorf("the warning lacks %q: %s", want, w)
		}
	}
	// The registration may not say where its settings are.
	if w := strings.Join((Registration{}).ExcessWarning("https://github.com", []string{"x"}), " "); strings.Contains(w, "settings are at") {
		t.Errorf("the warning gives an address it does not know: %s", w)
	}
}

func TestRegistrationReadOnly(t *testing.T) {
	for _, tt := range []struct {
		perms map[string]string
		want  bool
	}{
		{CurrentSpec().Permissions, true},
		{map[string]string{"metadata": "read", "contents": "read", "issues": "none"}, true},
		{map[string]string{"metadata": "read", "issues": "write"}, false},
		{map[string]string{"organization_projects": "admin"}, false},
		// The registration could not be read.
		{nil, false},
	} {
		if got := (Registration{Permissions: tt.perms}).ReadOnly(); got != tt.want {
			t.Errorf("%v: %v, want %v", tt.perms, got, tt.want)
		}
	}
}

func TestSpecPaths(t *testing.T) {
	s := CurrentSpec()
	if s.WebhookPath != "/github/webhook" || s.CallbackPath != "/github/connect" {
		t.Errorf("paths = %q, %q", s.WebhookPath, s.CallbackPath)
	}
	if len(s.Events) != 6 || len(s.Permissions) != 6 {
		t.Errorf("%d events and %d permissions", len(s.Events), len(s.Permissions))
	}
}

// Every permission of the current spec has GitHub's name, and Named lists
// them by that name, with GitHub's name for the level. A permission or level
// it does not know keeps the spec's.
func TestSpecNamed(t *testing.T) {
	for perm := range CurrentSpec().Permissions {
		if _, ok := permissionNames[perm]; !ok {
			t.Errorf("permissionNames has no name for %s", perm)
		}
	}
	got := CurrentSpec().Named()
	want := []Permission{
		{"Actions", "Read-only", false}, {"Checks", "Read-only", false}, {"Commit statuses", "Read-only", false},
		{"Members", "Read-only", true}, {"Metadata", "Read-only", false},
		{"Pull requests", "Read-only", false},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Named =\n%v\nwant\n%v", got, want)
	}
	s := Spec{Permissions: map[string]string{"contents": "write", "new_thing": "read", "issues": "maintain"}}
	want = []Permission{{"Issues", "maintain", false}, {"contents", "Read and write", false}, {"new_thing", "Read-only", false}}
	if got := s.Named(); !slices.Equal(got, want) {
		t.Errorf("Named =\n%v\nwant\n%v", got, want)
	}
}

func TestSpecEventNames(t *testing.T) {
	want := []string{"Check run", "Organization", "Pull request", "Pull request review", "Status", "Workflow run"}
	if got := CurrentSpec().EventNames(); !slices.Equal(got, want) {
		t.Errorf("EventNames = %q, want %q", got, want)
	}
}
