// Package subscriptions holds a chat user's subscriptions to the personal
// notifications of a repository: the decisions about what a subscription
// asks to be sent, the offer's messages, and the service that lists and
// changes subscriptions.
package subscriptions

import (
	"strings"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// Event is a kind of personal notification.
type Event string

// The personal notifications.
const (
	ReviewsComplete  Event = "reviews_complete"
	ChangesRequested Event = "changes_requested"
	ChecksFailed     Event = "checks_failed"
	WorkflowFailed   Event = "workflow_failed"
)

// Defaults are the settings of a new subscription: every event, required
// checks only, and no labels or names to filter by.
func Defaults() records.SubscriptionSettings {
	return records.SubscriptionSettings{
		ReviewsComplete:    true,
		ChangesRequested:   true,
		ChecksFailed:       true,
		RequiredChecksOnly: true,
		WorkflowFailed:     true,
	}
}

// Wants says whether a subscription asks for an event about a pull request:
// the user is subscribed, the event is switched on, and the pull request's
// labels pass the subscription's label filters. For a post-merge failure,
// pr's labels are the ones it had when it merged.
//
// The subscription is the one for the pull request's repository, which is
// for the caller to read.
func Wants(sub records.Subscription, event Event, pr records.PullRequest) bool {
	if sub.State != records.SubscriptionSubscribed {
		return false
	}
	var on bool
	switch event {
	case ReviewsComplete:
		on = sub.Settings.ReviewsComplete
	case ChangesRequested:
		on = sub.Settings.ChangesRequested
	case ChecksFailed:
		on = sub.Settings.ChecksFailed
	case WorkflowFailed:
		on = sub.Settings.WorkflowFailed
	}
	return on && pr.LabelsMatch(sub.Settings.RequireLabels, sub.Settings.ExcludeLabels)
}

// NameMatches says whether a check's or a workflow's name matches a pattern
// from a subscription's ignore lists. A * in the pattern matches any run of
// characters, including none, and nothing else is special. A pattern
// without * must match the whole name. Case is ignored. An empty pattern
// matches nothing.
func NameMatches(pattern, name string) bool {
	if pattern == "" {
		return false
	}
	pattern, name = strings.ToLower(pattern), strings.ToLower(name)
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == name
	}
	first, last := parts[0], parts[len(parts)-1]
	if !strings.HasPrefix(name, first) {
		return false
	}
	rest := name[len(first):]
	// Each part between two stars is taken at its first place, which leaves
	// the most of the name for the parts after it.
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(rest, p)
		if i < 0 {
			return false
		}
		rest = rest[i+len(p):]
	}
	return strings.HasSuffix(rest, last)
}

// matchesAny says whether the name matches any of the patterns.
func matchesAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if NameMatches(p, name) {
			return true
		}
	}
	return false
}

// IgnoresWorkflow says whether a subscription's settings ignore the failed
// runs of a workflow, by the workflow's name.
func IgnoresWorkflow(s records.SubscriptionSettings, name string) bool {
	return matchesAny(s.IgnoreWorkflows, name)
}

// FailedChecks returns the checks a checks failed DM is about: the ones
// that have failed, only the required ones if requiredOnly is true, and
// none whose name matches a pattern in ignored.
func FailedChecks(checks []githubapp.Check, requiredOnly bool, ignored []string) []githubapp.Check {
	var out []githubapp.Check
	for _, c := range checks {
		if !c.Failed() || (requiredOnly && !c.Required) || matchesAny(ignored, c.Name) {
			continue
		}
		out = append(out, c)
	}
	return out
}
