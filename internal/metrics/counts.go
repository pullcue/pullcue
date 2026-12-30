// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package metrics

// What the counts' labels can say. The names are those that the packages which do
// the work report, written there beside each call. A test reads their code, and
// fails if a name there is not here or the other way round.
var (
	webhookEvents = []string{
		"check_run", "installation", "installation_repositories", "organization", pingEvent,
		"pull_request", "pull_request_review", "status", "workflow_run",
	}
	webhookOutcomes = []string{"handled", "ignored", "failed", "refused"}
	// pingEvent comes from GitHub about the app itself, so it is never ignored for
	// its account.
	pingEvent = "ping"
	// otherOutcomes are those of a webhook counted as otherEvent, which never
	// reaches a handler.
	otherOutcomes = []string{"ignored", "refused"}

	deliveries        = []string{"slack"}
	notificationKinds = []string{
		"reviews_complete", "changes_requested", "checks_failed", "workflow_failed", "offer",
		"needs_review", "approved", "review_again", "merged", "closed",
	}
	notificationOutcomes = []string{"told", "not_told", "refused", "expired"}
	// quietKind tells nobody anything, so it is counted only as one of
	// quietOutcomes.
	quietKind     = "changed"
	quietOutcomes = []string{"refused", "expired"}

	githubOperations = []string{
		"create_installation_token", "create_user_token", "delete_installation", "get_app",
		"get_authenticated_user", "get_installation", "get_merged_pull_request",
		"get_organization_membership", "get_public_app", "get_pull_request", "get_repository",
		"get_repository_installation", "get_repository_permission",
		"get_requested_reviewers", "get_team", "get_team_membership", "get_user", "list_checks",
		"list_installations", "list_organization_members", "list_pull_requests", "list_repositories",
		"list_webhook_deliveries", "list_workflow_runs", "redeliver_webhook", "search_pull_requests",
	}
	githubOutcomes = []string{"ok", "not_found", "rate_limited", "failed"}

	slackMethods = []string{
		"apps.connections.open", "auth.teams.list", "auth.test", "bots.info", "chat.postMessage",
		"chat.update", "conversations.info", "conversations.join", "reactions.add", "usergroups.list", "users.info",
		"views.open", "views.publish", "views.push", "views.update",
	}
	slackOutcomes = []string{"ok", "rate_limited", "refused", "failed"}

	// storeOutcomes are the outcomes that each operation can have. Only Firestore is
	// asked for expired. With the data file, its two counts stay at 0.
	storeOutcomes = map[string][]string{
		"get":     {"ok", "not_found", "failed"},
		"put":     {"ok", "conflict", "failed"},
		"create":  {"ok", "conflict", "failed"},
		"delete":  {"ok", "failed"},
		"list":    {"ok", "failed"},
		"expired": {"ok", "failed"},
	}
)

// StartCounts serves each count from now on, at 0 until there is something to
// count. Without it a count's first value would be 1, and Prometheus, which looks at
// how much a number grew, would miss the first failure of each kind. Setup mode does
// not call it, because it counts nothing. The histograms and gauges are left out:
// the first are many, and a gauge that nobody has set would say something untrue.
func (m *Metrics) StartCounts() {
	for _, event := range webhookEvents {
		for _, outcome := range webhookOutcomes {
			if event == pingEvent && outcome == "ignored" {
				continue
			}
			m.webhooks.WithLabelValues(event, outcome)
		}
	}
	for _, outcome := range otherOutcomes {
		m.webhooks.WithLabelValues(otherEvent, outcome)
	}
	for _, delivery := range deliveries {
		for _, kind := range notificationKinds {
			for _, outcome := range notificationOutcomes {
				m.notifications.WithLabelValues(kind, delivery, outcome)
			}
		}
		for _, outcome := range quietOutcomes {
			m.notifications.WithLabelValues(quietKind, delivery, outcome)
		}
	}
	for _, operation := range githubOperations {
		for _, outcome := range githubOutcomes {
			m.github.total.WithLabelValues(operation, outcome)
		}
	}
	for _, method := range slackMethods {
		for _, outcome := range slackOutcomes {
			m.slack.total.WithLabelValues(method, outcome)
		}
	}
	m.caughtUpChanges.WithLabelValues()
	for operation, outcomes := range storeOutcomes {
		for _, outcome := range outcomes {
			m.store.total.WithLabelValues(operation, outcome)
		}
	}
}
