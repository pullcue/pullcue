// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The sandbox repository, as the recorded webhooks name it.
var sandbox = RepoRef{ID: 1499947447, Owner: "pullcue", Name: "sandbox", OwnerType: "Organization"}

const sandboxInstallation = 193863221

var squirrel = UserRef{ID: 365590094, Login: "vibesquirrel", Type: "User"}

func prEvent(action string, number int) PullRequestEvent {
	return PullRequestEvent{Action: action, InstallationID: sandboxInstallation, Repository: sandbox, Number: number, Author: squirrel}
}

// mergeCommitRun is a failed run on a merge commit, as its webhook and GitHub's list
// of runs both give it.
var mergeCommitRun = WorkflowRunEvent{
	Action: "completed", InstallationID: sandboxInstallation,
	Repository: RepoRef{ID: 1516768902, Owner: "pullcue", Name: "outage-test", OwnerType: "Organization"},
	RunID:      52548059343, Name: "post-merge", HeadSHA: "a4396e3a382a997393f163b7504f6d8a18db5236", HeadBranch: "main", Conclusion: "failure",
	StartedAt: time.Date(2026, 12, 29, 15, 4, 30, 0, time.UTC),
	UpdatedAt: time.Date(2026, 12, 29, 15, 4, 43, 0, time.UTC),
	URL:       "https://github.com/pullcue/outage-test/actions/runs/52548059343",
}

// fixtureEvents is what each file in testdata/webhooks decodes to. Its name
// begins with the event's name. Files marked unverified are built from
// GitHub's documentation, not recorded.
var fixtureEvents = map[string]Event{
	"pull_request.opened.json":           prEvent("opened", 8),
	"pull_request.opened.draft.json":     prEvent("opened", 7),
	"pull_request.ready_for_review.json": prEvent("ready_for_review", 7),
	"pull_request.labeled.json":          prEvent("labeled", 7),
	"pull_request.unlabeled.json":        prEvent("unlabeled", 7),
	"pull_request.review_requested.team.json": func() Event {
		ev := prEvent("review_requested", 7)
		ev.RequestedTeam = &TeamRef{ID: 21222860, Slug: "testers"}
		return ev
	}(),
	"pull_request.synchronize.json":   prEvent("synchronize", 7),
	"pull_request.closed.json":        prEvent("closed", 7),
	"pull_request.reopened.json":      prEvent("reopened", 7),
	"pull_request.closed.merged.json": prEvent("closed", 8),
	"pull_request_review.submitted.json": PullRequestReviewEvent{
		Action: "submitted", InstallationID: sandboxInstallation, Repository: sandbox, Number: 7,
	},
	"pull_request_review.dismissed.json": PullRequestReviewEvent{
		Action: "dismissed", InstallationID: sandboxInstallation, Repository: sandbox, Number: 7,
	},
	"check_run.completed.success.json": CheckRunEvent{
		Action: "completed", InstallationID: sandboxInstallation, Repository: sandbox,
		HeadSHA: "535bde1a6333b05fea59e73f4a63ddc7ebe48472", Name: "required", Conclusion: "success",
	},
	"check_run.completed.failure.json": CheckRunEvent{
		Action: "completed", InstallationID: sandboxInstallation, Repository: sandbox,
		HeadSHA: "535bde1a6333b05fea59e73f4a63ddc7ebe48472", Name: "optional", Conclusion: "failure",
	},
	"status.json": StatusEvent{
		InstallationID: sandboxInstallation, Repository: sandbox,
		SHA: "57240a0c92b31ddf6322b73f144ab5479f71e145", Context: "test/status", State: "failure",
	},
	"workflow_run.completed.success.json": WorkflowRunEvent{
		Action: "completed", InstallationID: sandboxInstallation, Repository: sandbox,
		RunID: 49953989373, Name: "approve", HeadSHA: "f3eca71a729e8765bfe6c20b08988d86420b98b9", HeadBranch: "main", Conclusion: "success",
		StartedAt: time.Date(2026, 12, 17, 1, 49, 32, 0, time.UTC),
		URL:       "https://github.com/pullcue/sandbox/actions/runs/49953989373",
	},
	"workflow_run.completed.failure.json": WorkflowRunEvent{
		Action: "completed", InstallationID: sandboxInstallation, Repository: sandbox,
		RunID: 49953922134, Name: "ci", HeadSHA: "535bde1a6333b05fea59e73f4a63ddc7ebe48472",
		HeadBranch: "test/events", Conclusion: "failure",
		StartedAt: time.Date(2026, 12, 17, 1, 49, 4, 0, time.UTC),
		URL:       "https://github.com/pullcue/sandbox/actions/runs/49953922134",
	},
	"workflow_run.completed.merge_commit.json": mergeCommitRun,
	"installation.deleted.unverified.json":     InstallationEvent{Action: "deleted", InstallationID: sandboxInstallation},
	"installation_repositories.removed.unverified.json": InstallationRepositoriesEvent{
		Action: "removed", InstallationID: sandboxInstallation, RemovedRepositoryIDs: []int64{1499947447, 1499900725},
	},
	"organization.member_removed.unverified.json": OrganizationEvent{
		Action: "member_removed", InstallationID: sandboxInstallation, Organization: "pullcue",
		Member: UserRef{ID: 583231, Login: "octocat", Type: "User"},
	},
	"ping.unverified.json": PingEvent{},
}

func TestParseFixtures(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "webhooks", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, path := range files {
		file := filepath.Base(path)
		seen[file] = true
		t.Run(file, func(t *testing.T) {
			want, ok := fixtureEvents[file]
			if !ok {
				t.Fatal("no expected event for this fixture")
			}
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			name, _, _ := strings.Cut(file, ".")
			got, err := ParseEvent(name, body)
			if err != nil {
				t.Fatalf("ParseEvent: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got  %#v\nwant %#v", got, want)
			}
			// Every webhook but the ping says which account it comes from.
			from, err := parseFrom(body)
			if err != nil || (from.ID == 370073078) == (name == "ping") {
				t.Errorf("from %+v, err %v", from, err)
			}
		})
	}
	for file := range fixtureEvents {
		if !seen[file] {
			t.Errorf("fixture %s is missing", file)
		}
	}
}

// Fields PullCue does not read, at any depth, change nothing.
func TestParseIgnoresUnknownFields(t *testing.T) {
	body := []byte(`{"action":"review_requested","number":3,"brand_new":{"x":[1,2]},` +
		`"installation":{"id":1,"extra":true},` +
		`"repository":{"id":2,"name":"r","owner":{"login":"o","type":"User","new_field":"v"},"topics":["a"]},` +
		`"pull_request":{"user":{"id":4,"login":"u","type":"Bot","site_admin":false},"auto_merge":null},` +
		`"requested_team":{"id":5,"slug":"t","parent":{"id":6}}}`)
	got, err := ParseEvent("pull_request", body)
	if err != nil {
		t.Fatal(err)
	}
	want := PullRequestEvent{
		Action: "review_requested", InstallationID: 1,
		Repository: RepoRef{ID: 2, Owner: "o", Name: "r", OwnerType: "User"},
		Number:     3, Author: UserRef{ID: 4, Login: "u", Type: "Bot"},
		RequestedTeam: &TeamRef{ID: 5, Slug: "t"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
}

// The time an event took place is where GitHub's reference has it. A payload
// whose time is missing, null or cannot be read is decoded without it.
func TestParseEventTimes(t *testing.T) {
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		event, body string
		time        func(Event) time.Time
	}{
		{"pull_request", `{"pull_request":{"updated_at":%s}}`, func(e Event) time.Time { return e.(PullRequestEvent).UpdatedAt }},
		{"pull_request_review", `{"review":{"submitted_at":%s}}`, func(e Event) time.Time { return e.(PullRequestReviewEvent).SubmittedAt }},
		{"status", `{"updated_at":%s}`, func(e Event) time.Time { return e.(StatusEvent).UpdatedAt }},
		{"workflow_run", `{"workflow_run":{"updated_at":%s}}`, func(e Event) time.Time { return e.(WorkflowRunEvent).UpdatedAt }},
	} {
		for value, want := range map[string]time.Time{`"2026-12-17T12:00:00Z"`: at, `null`: {}, `"yesterday"`: {}, `17`: {}, `{}`: {}} {
			e, err := ParseEvent(tc.event, fmt.Appendf(nil, tc.body, value))
			if err != nil {
				t.Errorf("%s with the time %s: %v", tc.event, value, err)
				continue
			}
			if got := tc.time(e); !got.Equal(want) {
				t.Errorf("%s with the time %s gives %v, want %v", tc.event, value, got, want)
			}
		}
		if e, err := ParseEvent(tc.event, []byte(`{}`)); err != nil || !tc.time(e).IsZero() {
			t.Errorf("%s with no time: %+v, err %v", tc.event, e, err)
		}
	}
}

// Only review_requested carries the requested team. Removing a team's
// request is not a request.
func TestParseTeamOnlyWhenRequested(t *testing.T) {
	body := []byte(`{"action":"review_request_removed","number":3,"requested_team":{"id":5,"slug":"t"}}`)
	got, err := ParseEvent("pull_request", body)
	if err != nil {
		t.Fatal(err)
	}
	if team := got.(PullRequestEvent).RequestedTeam; team != nil {
		t.Errorf("requested team = %+v, want none", team)
	}
	body = []byte(`{"action":"review_requested","number":3,"requested_reviewer":{"id":9,"login":"p"}}`)
	got, err = ParseEvent("pull_request", body)
	if err != nil {
		t.Fatal(err)
	}
	if team := got.(PullRequestEvent).RequestedTeam; team != nil {
		t.Errorf("a person's review request gave team %+v", team)
	}
}

// An event PullCue does not use is not an error, and its body is not read.
func TestParseUnknownEvent(t *testing.T) {
	for _, name := range []string{"fork", "push", "issues", ""} {
		ev, err := ParseEvent(name, []byte(`not even JSON`))
		if ev != nil || err != nil {
			t.Errorf("ParseEvent(%q) = %v, %v, want nil and no error", name, ev, err)
		}
	}
}

func TestParseBadBody(t *testing.T) {
	for _, name := range []string{
		"pull_request", "pull_request_review", "check_run", "status", "workflow_run",
		"installation", "installation_repositories", "organization", "ping",
	} {
		if _, err := ParseEvent(name, []byte(`{"action":`)); err == nil {
			t.Errorf("%s: a truncated body decoded", name)
		}
	}
	if _, err := ParseEvent("workflow_run", []byte(`{"workflow_run":{"run_started_at":"yesterday"}}`)); err == nil {
		t.Error("a bad time decoded")
	}
}

// Every event's log fields come out as plain key=value pairs, inlined.
func TestEventLogValue(t *testing.T) {
	for file, ev := range fixtureEvents {
		var buf bytes.Buffer
		slog.New(slog.NewTextHandler(&buf, nil)).Info("x", slog.Any("", ev))
		line := buf.String()
		if strings.Contains(line, "{") || strings.Contains(line, "!BADKEY") {
			t.Errorf("%s: fields not inlined: %s", file, line)
		}
		if _, ok := ev.(PingEvent); !ok && !strings.Contains(line, " installation=") {
			t.Errorf("%s: no installation in %s", file, line)
		}
	}
}
