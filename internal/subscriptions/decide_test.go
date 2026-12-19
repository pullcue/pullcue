package subscriptions

import (
	"reflect"
	"testing"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

func TestWants(t *testing.T) {
	sub := func(state records.SubscriptionState, f func(*records.SubscriptionSettings)) records.Subscription {
		s := records.Subscription{Repository: 100, State: state, Settings: Defaults()}
		if f != nil {
			f(&s.Settings)
		}
		return s
	}
	pr := func(labels ...string) records.PullRequest {
		return records.PullRequest{Ref: records.PRRef{Installation: 7, Repository: 100, Number: 5}, Labels: labels}
	}
	off := func(e Event) func(*records.SubscriptionSettings) {
		return func(s *records.SubscriptionSettings) {
			switch e {
			case ReviewsComplete:
				s.ReviewsComplete = false
			case ChangesRequested:
				s.ChangesRequested = false
			case ChecksFailed:
				s.ChecksFailed = false
			case WorkflowFailed:
				s.WorkflowFailed = false
			}
		}
	}
	labels := func(require, exclude []string) func(*records.SubscriptionSettings) {
		return func(s *records.SubscriptionSettings) {
			s.RequireLabels, s.ExcludeLabels = require, exclude
		}
	}
	tests := []struct {
		name  string
		sub   records.Subscription
		event Event
		pr    records.PullRequest
		want  bool
	}{
		{"subscribed, reviews complete", sub(records.SubscriptionSubscribed, nil), ReviewsComplete, pr(), true},
		{"subscribed, changes requested", sub(records.SubscriptionSubscribed, nil), ChangesRequested, pr(), true},
		{"subscribed, checks failed", sub(records.SubscriptionSubscribed, nil), ChecksFailed, pr(), true},
		{"subscribed, workflow failed", sub(records.SubscriptionSubscribed, nil), WorkflowFailed, pr(), true},
		{"offered", sub(records.SubscriptionOffered, nil), ReviewsComplete, pr(), false},
		{"declined", sub(records.SubscriptionDeclined, nil), ChecksFailed, pr(), false},
		{"no state", sub("", nil), WorkflowFailed, pr(), false},
		{"reviews complete off", sub(records.SubscriptionSubscribed, off(ReviewsComplete)), ReviewsComplete, pr(), false},
		{"changes requested off", sub(records.SubscriptionSubscribed, off(ChangesRequested)), ChangesRequested, pr(), false},
		{"changes requested, a skip label", sub(records.SubscriptionSubscribed, labels(nil, []string{"wip"})), ChangesRequested, pr("wip"), false},
		{"checks failed off", sub(records.SubscriptionSubscribed, off(ChecksFailed)), ChecksFailed, pr(), false},
		{"workflow failed off", sub(records.SubscriptionSubscribed, off(WorkflowFailed)), WorkflowFailed, pr(), false},
		{"another event off", sub(records.SubscriptionSubscribed, off(ChecksFailed)), ReviewsComplete, pr(), true},
		{"unknown event", sub(records.SubscriptionSubscribed, nil), Event("other"), pr(), false},
		{"required label on", sub(records.SubscriptionSubscribed, labels([]string{"backend"}, nil)), ReviewsComplete, pr("backend"), true},
		{"required label in another case", sub(records.SubscriptionSubscribed, labels([]string{"Backend"}, nil)), ReviewsComplete, pr("BACKEND"), true},
		{"required label missing", sub(records.SubscriptionSubscribed, labels([]string{"backend"}, nil)), ChecksFailed, pr("frontend"), false},
		{"one of two required labels", sub(records.SubscriptionSubscribed, labels([]string{"backend", "urgent"}, nil)), ChecksFailed, pr("backend"), false},
		{"both required labels", sub(records.SubscriptionSubscribed, labels([]string{"backend", "urgent"}, nil)), ChecksFailed, pr("urgent", "x", "backend"), true},
		{"skip label absent", sub(records.SubscriptionSubscribed, labels(nil, []string{"wontfix"})), WorkflowFailed, pr("backend"), true},
		{"skip label present", sub(records.SubscriptionSubscribed, labels(nil, []string{"wontfix"})), WorkflowFailed, pr("backend", "wontfix"), false},
		{"skip label in another case", sub(records.SubscriptionSubscribed, labels(nil, []string{"WontFix"})), ReviewsComplete, pr("wontfix"), false},
		{"required and skip labels", sub(records.SubscriptionSubscribed, labels([]string{"backend"}, []string{"wontfix"})), ReviewsComplete, pr("backend", "wontfix"), false},
		{"labels but switched off", sub(records.SubscriptionDeclined, labels([]string{"backend"}, nil)), ReviewsComplete, pr("backend"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Wants(tt.sub, tt.event, tt.pr); got != tt.want {
				t.Errorf("Wants = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNameMatches(t *testing.T) {
	tests := []struct {
		pattern, name string
		want          bool
	}{
		{"test (*)", "test (ubuntu-latest, 1.27)", true},
		{"test (*)", "test ()", true},
		{"test (*)", "test", false},
		{"test (*)", "lint (ubuntu-latest)", false},
		{"build", "build", true},
		{"build", "build-docs", false},
		{"build", "prebuild", false},
		{"Build", "BUILD", true},
		{"test / *", "TEST / Integration", true},
		{"ci/circleci: build", "ci/circleci: build", true},
		{"*", "anything at all", true},
		{"*", "", true},
		{"**", "x", true},
		{"", "", false},
		{"", "build", false},
		{"req*", "required", true},
		{"req*", "optional", false},
		{"*ed", "required", true},
		{"*ed", "requires", false},
		{"*quir*", "required", true},
		{"r*q*d", "required", true},
		{"r*x*d", "required", false},
		{"a*a", "a", false},
		{"a*a", "aa", true},
		{"a*b*a", "aba", true},
		{"a*b*a", "aab", false},
		{"[abc]", "[abc]", true},
		{"[abc]", "a", false},
		{"test?", "test?", true},
		{"test?", "tests", false},
		{"t?st", "test", false},
		{"[*]", "[x]", true},
		{"[*]", "x", false},
		{"a.b", "axb", false},
		{"post-merge", "Post-Merge", true},
	}
	for _, tt := range tests {
		if got := NameMatches(tt.pattern, tt.name); got != tt.want {
			t.Errorf("NameMatches(%q, %q) = %v, want %v", tt.pattern, tt.name, got, tt.want)
		}
	}
}

func TestFailedChecks(t *testing.T) {
	failedReq := githubapp.Check{Name: "required", Result: "FAILURE", Required: true}
	failedOpt := githubapp.Check{Name: "optional", Result: "TIMED_OUT"}
	passedReq := githubapp.Check{Name: "build", Result: "SUCCESS", Required: true}
	statusErr := githubapp.Check{Name: "ci/circleci: build", Result: "ERROR", Required: true}
	matrix1 := githubapp.Check{Name: "test (ubuntu-latest, 1.27)", Result: "FAILURE"}
	matrix2 := githubapp.Check{Name: "test (macos-latest, 1.27)", Result: "STARTUP_FAILURE"}
	running := githubapp.Check{Name: "slow", Result: "IN_PROGRESS", Required: true}
	all := []githubapp.Check{failedReq, failedOpt, passedReq, statusErr, matrix1, matrix2, running}

	tests := []struct {
		name         string
		checks       []githubapp.Check
		requiredOnly bool
		ignored      []string
		want         []githubapp.Check
	}{
		{"all checks", all, false, nil, []githubapp.Check{failedReq, failedOpt, statusErr, matrix1, matrix2}},
		{"required only", all, true, nil, []githubapp.Check{failedReq, statusErr}},
		{"a matrix ignored", all, false, []string{"test (*)"}, []githubapp.Check{failedReq, failedOpt, statusErr}},
		{"ignored in another case", all, false, []string{"REQUIRED", "Optional"}, []githubapp.Check{statusErr, matrix1, matrix2}},
		{"required only and ignored", all, true, []string{"req*"}, []githubapp.Check{statusErr}},
		{"required only, ignoring an optional one", all, true, []string{"optional"}, []githubapp.Check{failedReq, statusErr}},
		{"everything ignored", all, false, []string{"*"}, nil},
		{"an empty pattern ignores nothing", all, true, []string{""}, []githubapp.Check{failedReq, statusErr}},
		{"a passed check ignored", []githubapp.Check{passedReq}, false, []string{"build"}, nil},
		{"none failed", []githubapp.Check{passedReq, running}, false, nil, nil},
		{"no checks", nil, false, []string{"x"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FailedChecks(tt.checks, tt.requiredOnly, tt.ignored); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("FailedChecks =\n%v\nwant\n%v", got, tt.want)
			}
		})
	}
}

func TestIgnoresWorkflow(t *testing.T) {
	tests := []struct {
		name    string
		ignored []string
		run     string
		want    bool
	}{
		{"ignored", []string{"post-merge"}, "post-merge", true},
		{"another name", []string{"post-merge"}, "deploy", false},
		{"case ignored", []string{"Post-Merge"}, "POST-MERGE", true},
		{"a pattern", []string{"post-*"}, "post-merge", true},
		{"a part of the name only", []string{"post"}, "post-merge", false},
		{"one of several", []string{"deploy", "post-merge"}, "post-merge", true},
		{"none ignored", nil, "post-merge", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := Defaults()
			s.IgnoreWorkflows = tt.ignored
			if got := IgnoresWorkflow(s, tt.run); got != tt.want {
				t.Errorf("IgnoresWorkflow(%q, %q) = %v, want %v", tt.ignored, tt.run, got, tt.want)
			}
		})
	}
}
