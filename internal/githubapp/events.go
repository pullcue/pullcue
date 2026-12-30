// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"time"
)

// Event is a webhook decoded into one of the event types below. Each holds
// IDs and the facts that cannot go stale, and nothing else: a webhook is a
// prompt to read GitHub's current state, not the state itself.
type Event interface {
	// LogValue gives the event's fields for the webhook's log line. None of
	// them is a secret or a message's text.
	slog.LogValuer
	isEvent()
}

// RepoRef is a repository as a webhook names it.
type RepoRef struct {
	ID    int64
	Owner string
	Name  string
	// OwnerType is "Organization" or "User".
	OwnerType string
}

// FullName is the repository's name as owner/name.
func (r RepoRef) FullName() string { return r.Owner + "/" + r.Name }

// UserRef is a GitHub account as a webhook names it.
type UserRef struct {
	ID    int64
	Login string
	// Type is "User", "Bot" or "Organization".
	Type string
}

// TeamRef is a team as a webhook names it.
type TeamRef struct {
	ID   int64
	Slug string
}

// PullRequestEvent is a pull_request webhook.
type PullRequestEvent struct {
	Action         string
	InstallationID int64
	Repository     RepoRef
	Number         int
	Author         UserRef
	// RequestedTeam is set only for the review_requested action, when the
	// review was requested from a team rather than a person.
	RequestedTeam *TeamRef
	// UpdatedAt is when the pull request last changed. Like every time that an
	// event has, it is zero if the payload gives none that can be read.
	UpdatedAt time.Time
}

// PullRequestReviewEvent is a pull_request_review webhook.
type PullRequestReviewEvent struct {
	Action         string
	InstallationID int64
	Repository     RepoRef
	Number         int
	// SubmittedAt is when the review was submitted, whatever the action is.
	SubmittedAt time.Time
}

// CheckRunEvent is a check_run webhook.
type CheckRunEvent struct {
	Action         string
	InstallationID int64
	Repository     RepoRef
	// HeadSHA is the commit the check ran on.
	HeadSHA string
	Name    string
	// Conclusion is GitHub's, such as "success" or "failure", and empty
	// until the check has completed.
	Conclusion string
}

// StatusEvent is a status webhook: a commit status was set.
type StatusEvent struct {
	InstallationID int64
	Repository     RepoRef
	SHA            string
	Context        string
	// State is "pending", "success", "failure" or "error".
	State string
	// UpdatedAt is when the status was set.
	UpdatedAt time.Time
}

// WorkflowRunEvent is a workflow_run webhook.
type WorkflowRunEvent struct {
	Action         string
	InstallationID int64
	Repository     RepoRef
	RunID          int64
	// Name is the workflow's name.
	Name       string
	HeadSHA    string
	HeadBranch string
	// Conclusion is GitHub's, such as "success" or "failure", and empty
	// until the run has completed.
	Conclusion string
	// StartedAt is when the run, or its latest attempt, started.
	StartedAt time.Time
	// UpdatedAt is when the run last changed, which for one that has completed
	// is when it did.
	UpdatedAt time.Time
	// URL is the run's page.
	URL string
}

// InstallationEvent is an installation webhook.
type InstallationEvent struct {
	Action         string
	InstallationID int64
}

// InstallationRepositoriesEvent is an installation_repositories webhook.
type InstallationRepositoriesEvent struct {
	Action         string
	InstallationID int64
	// RemovedRepositoryIDs are the repositories taken out of the
	// installation, for the removed action.
	RemovedRepositoryIDs []int64
}

// OrganizationEvent is an organization webhook.
type OrganizationEvent struct {
	Action         string
	InstallationID int64
	Organization   string
	// Member is the member the action is about, for the member actions.
	Member UserRef
}

// PingEvent is the ping GitHub sends when a webhook is set up.
type PingEvent struct{}

func (PullRequestEvent) isEvent()              {}
func (PullRequestReviewEvent) isEvent()        {}
func (CheckRunEvent) isEvent()                 {}
func (StatusEvent) isEvent()                   {}
func (WorkflowRunEvent) isEvent()              {}
func (InstallationEvent) isEvent()             {}
func (InstallationRepositoriesEvent) isEvent() {}
func (OrganizationEvent) isEvent()             {}
func (PingEvent) isEvent()                     {}

// The payload's shape, as far as the decoder reads it. Fields not named here
// are ignored.
type (
	wireAccount struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Type  string `json:"type"`
	}
	wireRepo struct {
		ID    int64       `json:"id"`
		Name  string      `json:"name"`
		Owner wireAccount `json:"owner"`
	}
	wireInstallation struct {
		ID int64 `json:"id"`
	}
	wireCommon struct {
		Action       string           `json:"action"`
		Installation wireInstallation `json:"installation"`
		Repository   wireRepo         `json:"repository"`
	}
	// wireWorkflowRun is a workflow run, which the API's list gives with the same
	// fields as a webhook.
	wireWorkflowRun struct {
		ID           int64     `json:"id"`
		Name         string    `json:"name"`
		HeadSHA      string    `json:"head_sha"`
		HeadBranch   string    `json:"head_branch"`
		Conclusion   string    `json:"conclusion"`
		RunStartedAt time.Time `json:"run_started_at"`
		UpdatedAt    wireTime  `json:"updated_at"`
		HTMLURL      string    `json:"html_url"`
	}
	// wireFrom is where a payload may name the account it comes from.
	wireFrom struct {
		Installation struct {
			Account wireAccount `json:"account"`
		} `json:"installation"`
		Repository struct {
			Owner wireAccount `json:"owner"`
		} `json:"repository"`
		Organization wireAccount `json:"organization"`
	}
)

// wireTime is a time that says only when an event took place. One that cannot be
// read is zero, since a webhook is worth handling without it.
type wireTime struct{ time.Time }

// UnmarshalJSON reads a time as GitHub writes it. It never fails.
func (t *wireTime) UnmarshalJSON(b []byte) error {
	var at time.Time
	if json.Unmarshal(b, &at) == nil {
		t.Time = at
	}
	return nil
}

func (r wireRepo) ref() RepoRef {
	return RepoRef{ID: r.ID, Owner: r.Owner.Login, Name: r.Name, OwnerType: r.Owner.Type}
}

func (a wireAccount) ref() UserRef { return UserRef(a) }

// ParseEvent decodes a webhook's body by its event name. An event PullCue
// does not handle gives a nil Event and no error. A body that does not decode
// is an error.
func ParseEvent(name string, body []byte) (Event, error) {
	var ev Event
	var err error
	switch name {
	case "pull_request":
		ev, err = parsePullRequest(body)
	case "pull_request_review":
		ev, err = parsePullRequestReview(body)
	case "check_run":
		ev, err = parseCheckRun(body)
	case "status":
		ev, err = parseStatus(body)
	case "workflow_run":
		ev, err = parseWorkflowRun(body)
	case "installation":
		ev, err = parseInstallation(body)
	case "installation_repositories":
		ev, err = parseInstallationRepositories(body)
	case "organization":
		ev, err = parseOrganization(body)
	case "ping":
		var p struct{}
		ev, err = PingEvent{}, json.Unmarshal(body, &p)
	default:
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("decoding a %s webhook: %w", name, err)
	}
	return ev, nil
}

// parseFrom returns the account a webhook comes from: the one the app is
// installed on. The installation events name it. Any other event names only
// the installation's ID, but an installation covers only its own account's
// repositories, so the account is the repository's owner, or for an
// organization event the organisation. It is the zero value if the webhook
// names none, as a ping does not.
func parseFrom(body []byte) (UserRef, error) {
	var p wireFrom
	if err := json.Unmarshal(body, &p); err != nil {
		return UserRef{}, err
	}
	for _, a := range []wireAccount{p.Installation.Account, p.Repository.Owner, p.Organization} {
		if a.ID != 0 {
			return a.ref(), nil
		}
	}
	return UserRef{}, nil
}

func parsePullRequest(body []byte) (Event, error) {
	var p struct {
		wireCommon
		Number      int `json:"number"`
		PullRequest struct {
			User      wireAccount `json:"user"`
			UpdatedAt wireTime    `json:"updated_at"`
		} `json:"pull_request"`
		RequestedTeam *struct {
			ID   int64  `json:"id"`
			Slug string `json:"slug"`
		} `json:"requested_team"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	ev := PullRequestEvent{
		Action:         p.Action,
		InstallationID: p.Installation.ID,
		Repository:     p.Repository.ref(),
		Number:         p.Number,
		Author:         p.PullRequest.User.ref(),
		UpdatedAt:      p.PullRequest.UpdatedAt.Time,
	}
	if p.Action == "review_requested" && p.RequestedTeam != nil {
		ev.RequestedTeam = &TeamRef{ID: p.RequestedTeam.ID, Slug: p.RequestedTeam.Slug}
	}
	return ev, nil
}

func parsePullRequestReview(body []byte) (Event, error) {
	var p struct {
		wireCommon
		PullRequest struct {
			Number int `json:"number"`
		} `json:"pull_request"`
		Review struct {
			SubmittedAt wireTime `json:"submitted_at"`
		} `json:"review"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	return PullRequestReviewEvent{
		Action:         p.Action,
		InstallationID: p.Installation.ID,
		Repository:     p.Repository.ref(),
		Number:         p.PullRequest.Number,
		SubmittedAt:    p.Review.SubmittedAt.Time,
	}, nil
}

func parseCheckRun(body []byte) (Event, error) {
	var p struct {
		wireCommon
		CheckRun struct {
			HeadSHA    string `json:"head_sha"`
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
		} `json:"check_run"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	return CheckRunEvent{
		Action:         p.Action,
		InstallationID: p.Installation.ID,
		Repository:     p.Repository.ref(),
		HeadSHA:        p.CheckRun.HeadSHA,
		Name:           p.CheckRun.Name,
		Conclusion:     p.CheckRun.Conclusion,
	}, nil
}

func parseStatus(body []byte) (Event, error) {
	var p struct {
		wireCommon
		SHA       string   `json:"sha"`
		Context   string   `json:"context"`
		State     string   `json:"state"`
		UpdatedAt wireTime `json:"updated_at"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	return StatusEvent{
		InstallationID: p.Installation.ID,
		Repository:     p.Repository.ref(),
		SHA:            p.SHA,
		Context:        p.Context,
		State:          p.State,
		UpdatedAt:      p.UpdatedAt.Time,
	}, nil
}

func parseWorkflowRun(body []byte) (Event, error) {
	var p struct {
		wireCommon
		WorkflowRun wireWorkflowRun `json:"workflow_run"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	return p.WorkflowRun.event(p.Action, p.Installation.ID, p.Repository), nil
}

// event is the event of a webhook about the run.
func (r wireWorkflowRun) event(action string, installation int64, repo wireRepo) WorkflowRunEvent {
	return WorkflowRunEvent{
		Action:         action,
		InstallationID: installation,
		Repository:     repo.ref(),
		RunID:          r.ID,
		Name:           r.Name,
		HeadSHA:        r.HeadSHA,
		HeadBranch:     r.HeadBranch,
		Conclusion:     r.Conclusion,
		StartedAt:      r.RunStartedAt,
		UpdatedAt:      r.UpdatedAt.Time,
		URL:            r.HTMLURL,
	}
}

func parseInstallation(body []byte) (Event, error) {
	var p wireCommon
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	return InstallationEvent{Action: p.Action, InstallationID: p.Installation.ID}, nil
}

func parseInstallationRepositories(body []byte) (Event, error) {
	var p struct {
		wireCommon
		RepositoriesRemoved []struct {
			ID int64 `json:"id"`
		} `json:"repositories_removed"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	ev := InstallationRepositoriesEvent{Action: p.Action, InstallationID: p.Installation.ID}
	for _, r := range p.RepositoriesRemoved {
		ev.RemovedRepositoryIDs = append(ev.RemovedRepositoryIDs, r.ID)
	}
	return ev, nil
}

func parseOrganization(body []byte) (Event, error) {
	var p struct {
		wireCommon
		Organization struct {
			Login string `json:"login"`
		} `json:"organization"`
		Membership struct {
			User wireAccount `json:"user"`
		} `json:"membership"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	return OrganizationEvent{
		Action:         p.Action,
		InstallationID: p.Installation.ID,
		Organization:   p.Organization.Login,
		Member:         p.Membership.User.ref(),
	}, nil
}

// LogValue gives the event's fields for the log.
func (e PullRequestEvent) LogValue() slog.Value {
	attrs := []slog.Attr{
		slog.String("action", e.Action),
		slog.Int64("installation", e.InstallationID),
		slog.String("repository", e.Repository.FullName()),
		slog.Int64("repository_id", e.Repository.ID),
		slog.Int("pr", e.Number),
		slog.String("author", e.Author.Login),
		slog.Int64("author_id", e.Author.ID),
		slog.String("author_type", e.Author.Type),
	}
	if e.RequestedTeam != nil {
		attrs = append(attrs, slog.String("team", e.RequestedTeam.Slug), slog.Int64("team_id", e.RequestedTeam.ID))
	}
	return slog.GroupValue(attrs...)
}

// LogValue gives the event's fields for the log.
func (e PullRequestReviewEvent) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("action", e.Action),
		slog.Int64("installation", e.InstallationID),
		slog.String("repository", e.Repository.FullName()),
		slog.Int64("repository_id", e.Repository.ID),
		slog.Int("pr", e.Number),
	)
}

// LogValue gives the event's fields for the log.
func (e CheckRunEvent) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("action", e.Action),
		slog.Int64("installation", e.InstallationID),
		slog.String("repository", e.Repository.FullName()),
		slog.Int64("repository_id", e.Repository.ID),
		slog.String("sha", e.HeadSHA),
		slog.String("check", e.Name),
		slog.String("conclusion", e.Conclusion),
	)
}

// LogValue gives the event's fields for the log.
func (e StatusEvent) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Int64("installation", e.InstallationID),
		slog.String("repository", e.Repository.FullName()),
		slog.Int64("repository_id", e.Repository.ID),
		slog.String("sha", e.SHA),
		slog.String("context", e.Context),
		slog.String("state", e.State),
	)
}

// LogValue gives the event's fields for the log.
func (e WorkflowRunEvent) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("action", e.Action),
		slog.Int64("installation", e.InstallationID),
		slog.String("repository", e.Repository.FullName()),
		slog.Int64("repository_id", e.Repository.ID),
		slog.Int64("run_id", e.RunID),
		slog.String("workflow", e.Name),
		slog.String("sha", e.HeadSHA),
		slog.String("branch", e.HeadBranch),
		slog.String("conclusion", e.Conclusion),
		slog.Time("started_at", e.StartedAt),
	)
}

// LogValue gives the event's fields for the log.
func (e InstallationEvent) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("action", e.Action),
		slog.Int64("installation", e.InstallationID),
	)
}

// LogValue gives the event's fields for the log.
func (e InstallationRepositoriesEvent) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("action", e.Action),
		slog.Int64("installation", e.InstallationID),
		slog.Any("removed", e.RemovedRepositoryIDs),
	)
}

// LogValue gives the event's fields for the log.
func (e OrganizationEvent) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("action", e.Action),
		slog.Int64("installation", e.InstallationID),
		slog.String("organization", e.Organization),
		slog.String("member", e.Member.Login),
		slog.Int64("member_id", e.Member.ID),
	)
}

// LogValue gives the event's fields for the log. A ping has none.
func (PingEvent) LogValue() slog.Value { return slog.GroupValue() }
