package githubapp

import (
	"maps"
	"slices"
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
			[]string{"permission checks: this release needs read, and the app does not have it"}},
		{"lower level", func(r *Registration) { r.Permissions["members"] = "none" },
			[]string{"permission members: this release needs read, and the app has none"}},
		{"missing event", func(r *Registration) {
			r.Events = slices.DeleteFunc(r.Events, func(e string) bool { return e == "status" })
		},
			[]string{"event status: this release needs it, and the app is not subscribed to it"}},
		{"several, in a stable order", func(r *Registration) {
			delete(r.Permissions, "statuses")
			delete(r.Permissions, "actions")
			r.Events = r.Events[:0]
		}, []string{
			"permission actions: this release needs read, and the app does not have it",
			"permission statuses: this release needs read, and the app does not have it",
			"event check_run: this release needs it, and the app is not subscribed to it",
			"event organization: this release needs it, and the app is not subscribed to it",
			"event pull_request: this release needs it, and the app is not subscribed to it",
			"event pull_request_review: this release needs it, and the app is not subscribed to it",
			"event status: this release needs it, and the app is not subscribed to it",
			"event workflow_run: this release needs it, and the app is not subscribed to it",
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

func TestSpecPaths(t *testing.T) {
	s := CurrentSpec()
	if s.WebhookPath != "/github/webhook" || s.CallbackPath != "/github/callback" {
		t.Errorf("paths = %q, %q", s.WebhookPath, s.CallbackPath)
	}
	if len(s.Events) != 6 || len(s.Permissions) != 7 {
		t.Errorf("%d events and %d permissions", len(s.Events), len(s.Permissions))
	}
}
