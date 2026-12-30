// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// queries is the GraphQL document holding every query PullCue makes.
//
//go:embed queries.graphql
var queries string

// PRState is whether a pull request is open, closed or merged, in GitHub's
// words.
type PRState string

// The states of a pull request.
const (
	PROpen   PRState = "OPEN"
	PRClosed PRState = "CLOSED"
	PRMerged PRState = "MERGED"
)

// Review decisions and review states, in GitHub's words. A review decision
// is one of the first three, or empty when the base branch requires no
// review. A review's state is approved, changes requested or dismissed.
const (
	ReviewApproved         = "APPROVED"
	ReviewChangesRequested = "CHANGES_REQUESTED"
	ReviewRequired         = "REVIEW_REQUIRED"
	ReviewDismissed        = "DISMISSED"
)

// PullRequest is a pull request's current state, as one query reads it,
// with a REST call for the merge commit once it has merged.
type PullRequest struct {
	RepositoryID int64
	// Repository is the repository's current name, as owner/name.
	Repository string
	Number     int
	Title      string
	// Description is the pull request's description as plain text, with no
	// markup.
	Description string
	URL         string
	State       PRState
	Draft       bool
	// Author is empty if the author's account has been deleted.
	Author Account
	// AuthorURL and AuthorAvatar are the author's page and picture.
	AuthorURL    string
	AuthorAvatar string
	BaseBranch   string
	HeadSHA      string
	// ReadyAt is when the pull request was opened, or when it was last marked
	// ready for review if it was a draft.
	ReadyAt time.Time
	// UpdatedAt is when GitHub says it was last changed. A finished check does not
	// change it.
	UpdatedAt time.Time
	// MergeSHA and MergedAt are set once the pull request has merged, and
	// ClosedAt once it has closed or merged.
	MergeSHA string
	MergedAt time.Time
	ClosedAt time.Time
	// ReviewDecision is one of ReviewApproved, ReviewChangesRequested and
	// ReviewRequired, or empty when GitHub gives none.
	ReviewDecision string
	Labels         []string
	// RequestedTeams are the teams whose review is requested now.
	RequestedTeams []Team
	// ReviewRequests counts the outstanding review requests, of teams and of
	// people.
	ReviewRequests int
	// Reviews holds each reviewer's latest review that approves or requests
	// changes.
	Reviews []Review
	// Dismissed are the reviews that have been dismissed, the last 40 of them.
	Dismissed []Review
	// Checks are the checks on the head commit of an open pull request, and none are
	// given of another. If ChecksErr is set, GitHub did not say which there are, for that
	// reason, and Checks is empty.
	Checks    []Check
	ChecksErr error
}

// Review is a reviewer's latest review.
type Review struct {
	// ID is GitHub's node ID for the review. A reviewer who reviews again
	// makes a new review, with another ID.
	ID string
	// URL is the review's place on the pull request's page.
	URL string
	// ReviewerID is the ID of the reviewer's account. It is 0 if the account has
	// been deleted, or is of a kind that GitHub gives no ID for. Login is empty
	// if the account has been deleted. The ID is what tells reviewers apart.
	ReviewerID int64
	Login      string
	// State is ReviewApproved or ReviewChangesRequested, or ReviewDismissed.
	State string
	// Text is what the reviewer wrote in the review itself, as plain text. It is
	// empty if they wrote nothing there, though they may have commented on lines.
	// It is not read for a dismissed review.
	Text string
	// Teams are the IDs of the teams the review was made for. GitHub adds them
	// a second or two after the review, so they may be missing from one that has
	// just been made.
	Teams []int64
}

// Check is a check run or a commit status on a commit.
type Check struct {
	// Name is the check run's name or the status's context.
	Name string
	// Result is GitHub's: a check run's conclusion, or its status while it
	// has none, such as "IN_PROGRESS", or a commit status's state.
	Result string
	// Required is whether the pull request's base branch requires the check.
	Required bool
	// URL is the check's page. It may be empty.
	URL string
}

// Failed reports whether the check has failed.
func (c Check) Failed() bool {
	switch c.Result {
	case "FAILURE", "TIMED_OUT", "STARTUP_FAILURE", "ERROR":
		return true
	}
	return false
}

// GraphQLError is GraphQL's array of errors, for a query GitHub answered
// without success.
type GraphQLError struct {
	Errors []GraphQLMessage
	// LimitedUntil is when a query can be made again, if GitHub refused this one for
	// a rate limit, and zero otherwise. See RateLimitedUntil.
	LimitedUntil time.Time
}

// GraphQLMessage is one error in a GraphQL answer.
type GraphQLMessage struct {
	// Type is GitHub's classification, such as "NOT_FOUND". It may be empty.
	Type    string `json:"type"`
	Message string `json:"message"`
	// Path leads to the field that the error is about, by names and by places in
	// lists. It is empty for an error about the whole query.
	Path []any `json:"path"`
}

// hidesReviewer reports whether the error says only that the app may not see
// who one review request is for. GitHub answers so for a team that an
// enterprise owns, gives null for that reviewer, and gives the rest of the pull
// request as usual.
func (m GraphQLMessage) hidesReviewer() bool {
	if m.Type != "FORBIDDEN" || len(m.Path) != 6 {
		return false
	}
	_, place := m.Path[4].(float64)
	return place && m.Path[0] == "repository" && m.Path[1] == "pullRequest" && m.Path[2] == "reviewRequests" &&
		m.Path[3] == "nodes" && m.Path[5] == "requestedReviewer"
}

// onHeadChecks reports whether the error is about the checks on the head commit of the
// one pull request that a query reads. The rest of the answer can be used then. A rate
// limit is never about the checks alone.
func (m GraphQLMessage) onHeadChecks() bool {
	return len(m.Path) > 2 && m.Path[0] == "repository" && m.Path[1] == "pullRequest" && m.Path[2] == "statusCheckRollup" && !m.limitsRate()
}

func (e *GraphQLError) Error() string {
	msgs := make([]string, len(e.Errors))
	for i, m := range e.Errors {
		msgs[i] = m.Message
	}
	return "GitHub GraphQL: " + strings.Join(msgs, "; ")
}

// notFound reports whether every error says that something does not exist.
func (e *GraphQLError) notFound() bool {
	for _, m := range e.Errors {
		if m.Type != "NOT_FOUND" {
			return false
		}
	}
	return len(e.Errors) > 0
}

// noRepository reports whether every error says that the repository itself does not
// exist, and not something in it.
func (e *GraphQLError) noRepository() bool {
	return e.notFound() && !slices.ContainsFunc(e.Errors, func(m GraphQLMessage) bool {
		return len(m.Path) != 1 || m.Path[0] != "repository"
	})
}

// PullRequest reads a pull request's current state, with the checks on its
// head commit if it is open. ok is false if the repository or the pull request does not
// exist, or the installation cannot see it. If only the checks cannot be read, the pull
// request has the reason in ChecksErr.
func (c *Client) PullRequest(ctx context.Context, owner, name string, number int) (pr PullRequest, ok bool, err error) {
	var data struct {
		Repository *struct {
			DatabaseID    int64        `json:"databaseId"`
			NameWithOwner string       `json:"nameWithOwner"`
			PullRequest   *gqlPullData `json:"pullRequest"`
		} `json:"repository"`
	}
	vars := map[string]any{"owner": owner, "name": name, "number": number}
	errs, err := c.queryPart(ctx, "get_pull_request", "PullRequest", vars, &data)
	if err != nil {
		if qe, isQE := errors.AsType[*GraphQLError](err); isQE && qe.notFound() {
			return PullRequest{}, false, nil
		}
		return PullRequest{}, false, err
	}
	checksErr := headChecksErr(errs)
	if data.Repository == nil || data.Repository.PullRequest == nil {
		return PullRequest{}, false, checksErr
	}
	p := data.Repository.PullRequest
	pr = p.pullRequest()
	pr.RepositoryID = data.Repository.DatabaseID
	pr.Repository = data.Repository.NameWithOwner
	if p.hasHiddenReviewer() {
		if pr.RequestedTeams, err = c.requestedTeams(ctx, owner, name, number, pr.RequestedTeams); err != nil {
			return PullRequest{}, false, err
		}
	}
	if pr.State == PRMerged {
		if pr.MergeSHA, err = c.mergeSHA(ctx, owner, name, number); err != nil {
			return PullRequest{}, false, err
		}
	}

	pr.Checks = []Check{}
	if pr.State != PROpen {
		return pr, true, nil
	}
	if checksErr == nil {
		var checks []Check
		checks, checksErr = c.checks(ctx, owner, name, number, pr.HeadSHA, p.StatusCheckRollup.contexts())
		if endsRead(ctx, checksErr) {
			return PullRequest{}, false, checksErr
		}
		pr.Checks = append(pr.Checks, checks...)
	}
	pr.ChecksErr = checksErr
	return pr, true, nil
}

// headChecksErr gives the error of an answer whose checks are missing, or nil if none of
// its errors is about them.
func headChecksErr(errs []GraphQLMessage) error {
	var about []GraphQLMessage
	for _, m := range errs {
		if m.onHeadChecks() {
			about = append(about, m)
		}
	}
	if len(about) == 0 {
		return nil
	}
	return &GraphQLError{Errors: about}
}

// errHeadMoved means that a pull request got another head commit while its checks were
// read. The next read gets them right.
var errHeadMoved = errors.New("the head commit changed while its checks were read")

// endsRead reports whether an error from a further page of checks fails the whole read
// of the pull request, and not only that of its checks. It does if another read is
// needed, if the caller has to wait before the next call or stop making any, or if ctx is
// done.
func endsRead(ctx context.Context, err error) bool {
	return err != nil && (ctx.Err() != nil || IsRateLimited(err) || errors.Is(err, errHeadMoved) ||
		errors.Is(err, ErrInstallationSuspended) || errors.Is(err, ErrInstallationGone))
}

// checks gives the checks of a first page and of those after it, or none if one of them
// cannot be read.
func (c *Client) checks(ctx context.Context, owner, name string, number int, sha string, page gqlChecks) ([]Check, error) {
	checks := page.checks()
	for page.PageInfo.HasNextPage {
		var err error
		if page, err = c.moreChecks(ctx, owner, name, number, sha, page.PageInfo.EndCursor); err != nil {
			return nil, err
		}
		checks = append(checks, page.checks()...)
	}
	return checks, nil
}

// requestedTeams adds to known, the teams that GraphQL named, the others whose
// review of the pull request is requested. It asks by REST, which names an
// enterprise's team too, with the Pull requests permission.
func (c *Client) requestedTeams(ctx context.Context, owner, name string, number int, known []Team) ([]Team, error) {
	var requested struct {
		Teams []struct {
			ID   int64  `json:"id"`
			Slug string `json:"slug"`
		} `json:"teams"`
	}
	path := repoPath(owner, name) + "/pulls/" + strconv.Itoa(number) + "/requested_reviewers"
	if _, err := c.call(ctx, "get_requested_reviewers", http.MethodGet, path, nil, &requested); err != nil {
		return nil, err
	}
	for _, t := range requested.Teams {
		if !slices.ContainsFunc(known, func(k Team) bool { return k.ID == t.ID }) {
			known = append(known, Team{ID: t.ID, Slug: t.Slug, Org: owner})
		}
	}
	return known, nil
}

// mergeSHA reads a merged pull request's merge commit by REST, which needs
// only the Pull requests permission. GraphQL gives it only as a Commit
// object, which GitHub refuses on a private repository without Contents.
func (c *Client) mergeSHA(ctx context.Context, owner, name string, number int) (string, error) {
	var pull struct {
		MergeCommitSHA string `json:"merge_commit_sha"`
	}
	path := repoPath(owner, name) + "/pulls/" + strconv.Itoa(number)
	if _, err := c.call(ctx, "get_merged_pull_request", http.MethodGet, path, nil, &pull); err != nil {
		return "", err
	}
	return pull.MergeCommitSHA, nil
}

// moreChecks reads the page of checks after cursor on the pull request's
// head commit, which must still be sha.
func (c *Client) moreChecks(ctx context.Context, owner, name string, number int, sha, cursor string) (gqlChecks, error) {
	var data struct {
		Repository *struct {
			PullRequest *struct {
				HeadRefOid        string     `json:"headRefOid"`
				StatusCheckRollup *gqlRollup `json:"statusCheckRollup"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	vars := map[string]any{"owner": owner, "name": name, "number": number, "after": cursor}
	errs, err := c.queryPart(ctx, "list_checks", "Checks", vars, &data)
	if err != nil {
		return gqlChecks{}, err
	}
	checksErr := headChecksErr(errs)
	missing := data.Repository == nil || data.Repository.PullRequest == nil
	if missing && checksErr != nil {
		return gqlChecks{}, checksErr
	}
	if missing || data.Repository.PullRequest.HeadRefOid != sha {
		return gqlChecks{}, fmt.Errorf("pull request %s/%s#%d at %s: %w", owner, name, number, sha, errHeadMoved)
	}
	return data.Repository.PullRequest.StatusCheckRollup.contexts(), checksErr
}

// UpdatedPullRequests is a repository's pull requests in the order of their last
// update, the latest first.
type UpdatedPullRequests struct {
	// RepositoryID is the repository that GitHub's answer is about. It differs from
	// the one the caller meant if another repository has taken the name since.
	RepositoryID int64
	PullRequests []UpdatedPullRequest
}

// UpdatedPullRequest is what UpdatedPullRequests says of one pull request.
type UpdatedPullRequest struct {
	Number int
	// UpdatedAt is when GitHub says it was last changed. A finished check does not
	// change it.
	UpdatedAt time.Time
	State     PRState
	// ClosedAt is when it closed or merged, and zero while it is open.
	ClosedAt time.Time
}

// PullRequestsUpdatedSince lists a repository's pull requests that were last updated
// at since or later. It asks GitHub for no page after the one that reaches since. ok
// is false if the repository does not exist or the installation cannot see it.
func (c *Client) PullRequestsUpdatedSince(ctx context.Context, owner, name string, since time.Time) (list UpdatedPullRequests, ok bool, err error) {
	vars := map[string]any{"owner": owner, "name": name, "after": nil}
	for {
		var data struct {
			Repository *struct {
				DatabaseID   int64      `json:"databaseId"`
				PullRequests gqlUpdated `json:"pullRequests"`
			} `json:"repository"`
		}
		err := c.query(ctx, "list_pull_requests", "UpdatedPullRequests", vars, &data)
		if qe, isQE := errors.AsType[*GraphQLError](err); isQE && qe.noRepository() {
			return UpdatedPullRequests{}, false, nil
		}
		if err != nil {
			return UpdatedPullRequests{}, false, err
		}
		if data.Repository == nil {
			return UpdatedPullRequests{}, false, fmt.Errorf("GitHub gave neither the pull requests of %s/%s nor a reason", owner, name)
		}
		if vars["after"] != nil && data.Repository.DatabaseID != list.RepositoryID {
			return UpdatedPullRequests{}, false, fmt.Errorf("another repository has come to be %s/%s while its pull requests were listed", owner, name)
		}
		list.RepositoryID = data.Repository.DatabaseID
		page := data.Repository.PullRequests
		for _, n := range page.Nodes {
			if n == nil {
				return UpdatedPullRequests{}, false, fmt.Errorf("GitHub left a pull request out of the list for %s/%s", owner, name)
			}
			if n.UpdatedAt.Before(since) {
				return list, true, nil
			}
			list.PullRequests = append(list.PullRequests, n.pullRequest())
		}
		if !page.PageInfo.HasNextPage {
			return list, true, nil
		}
		vars["after"] = page.PageInfo.EndCursor
	}
}

// query runs one operation from queries as the installation and decodes its
// data into out. An answer with errors is a *GraphQLError, unless they only hide
// a requested reviewer, or are each about one result of a search or about the checks of
// a pull request. The call is reported to Observe as observed.
func (c *Client) query(ctx context.Context, observed, operation string, vars map[string]any, out any) error {
	_, err := c.queryPart(ctx, observed, operation, vars, out)
	return err
}

// queryPart is query for a caller that has to know of the errors in an answer that is
// used all the same.
func (c *Client) queryPart(ctx context.Context, observed, operation string, vars map[string]any, out any) ([]GraphQLMessage, error) {
	creds, err := c.credentials(ctx)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	errs, err := c.app.graph(ctx, creds, operation, vars, out)
	c.app.Observe.call(observed, start, err)
	return errs, err
}

// graph does the work of queryPart with the credentials.
func (a *App) graph(ctx context.Context, creds credentials, operation string, vars map[string]any, out any) ([]GraphQLMessage, error) {
	req := struct {
		Query         string         `json:"query"`
		OperationName string         `json:"operationName"`
		Variables     map[string]any `json:"variables"`
	}{queries, operation, vars}
	var resp struct {
		Data   json.RawMessage  `json:"data"`
		Errors []GraphQLMessage `json:"errors"`
		// Message can be all that a refusal has. GitHub's documentation says that one
		// for a secondary rate limit can have the status 200 and a message, and not
		// where the message is.
		Message string `json:"message"`
	}
	h, err := a.send(ctx, http.MethodPost, a.graphQL, creds, req, &resp)
	if err != nil {
		return nil, err
	}
	noData := len(resp.Data) == 0 || string(resp.Data) == "null"
	if noData && len(resp.Errors) == 0 && resp.Message != "" {
		resp.Errors = []GraphQLMessage{{Message: resp.Message}}
	}
	if slices.ContainsFunc(resp.Errors, func(m GraphQLMessage) bool { return !m.hidesReviewer() && !m.onHeadChecks() && m.result() < 0 }) {
		e := &GraphQLError{Errors: resp.Errors}
		if e.rateLimited() {
			e.LimitedUntil = limitedUntil(h, a.now())
		}
		return nil, e
	}
	if err := json.Unmarshal(resp.Data, out); err != nil {
		return nil, fmt.Errorf("GitHub GraphQL %s: decoding the answer: %w", operation, err)
	}
	return resp.Errors, nil
}

// gqlPullData is a pull request as the PullRequest query gives it.
type gqlPullData struct {
	Number    int        `json:"number"`
	Title     string     `json:"title"`
	BodyText  string     `json:"bodyText"`
	URL       string     `json:"url"`
	State     PRState    `json:"state"`
	IsDraft   bool       `json:"isDraft"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	MergedAt  *time.Time `json:"mergedAt"`
	ClosedAt  *time.Time `json:"closedAt"`
	Author    *struct {
		Login      string `json:"login"`
		URL        string `json:"url"`
		AvatarURL  string `json:"avatarUrl"`
		Typename   string `json:"__typename"`
		DatabaseID int64  `json:"databaseId"`
	} `json:"author"`
	BaseRefName    string  `json:"baseRefName"`
	HeadRefOid     string  `json:"headRefOid"`
	ReviewDecision *string `json:"reviewDecision"`
	Labels         struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	ReviewRequests struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			RequestedReviewer *struct {
				Typename     string `json:"__typename"`
				DatabaseID   int64  `json:"databaseId"`
				Slug         string `json:"slug"`
				Organization struct {
					Login string `json:"login"`
				} `json:"organization"`
			} `json:"requestedReviewer"`
		} `json:"nodes"`
	} `json:"reviewRequests"`
	LatestOpinionatedReviews gqlReviews `json:"latestOpinionatedReviews"`
	// Reviews are the dismissed ones.
	Reviews           gqlReviews `json:"reviews"`
	StatusCheckRollup *gqlRollup `json:"statusCheckRollup"`
	// TimelineItems holds the last time a draft was marked ready.
	TimelineItems struct {
		Nodes []struct {
			CreatedAt time.Time `json:"createdAt"`
		} `json:"nodes"`
	} `json:"timelineItems"`
}

// hasHiddenReviewer reports whether GitHub left out who a review request is for.
func (p *gqlPullData) hasHiddenReviewer() bool {
	for _, n := range p.ReviewRequests.Nodes {
		if n.RequestedReviewer == nil {
			return true
		}
	}
	return false
}

func (p *gqlPullData) pullRequest() PullRequest {
	pr := PullRequest{
		Number:         p.Number,
		Title:          p.Title,
		Description:    p.BodyText,
		URL:            p.URL,
		State:          p.State,
		Draft:          p.IsDraft,
		BaseBranch:     p.BaseRefName,
		HeadSHA:        p.HeadRefOid,
		ReadyAt:        p.CreatedAt.UTC(),
		UpdatedAt:      p.UpdatedAt.UTC(),
		ReviewRequests: p.ReviewRequests.TotalCount,
		Labels:         []string{},
		RequestedTeams: []Team{},
	}
	for _, n := range p.TimelineItems.Nodes {
		if n.CreatedAt.After(pr.ReadyAt) {
			pr.ReadyAt = n.CreatedAt.UTC()
		}
	}
	if p.MergedAt != nil {
		pr.MergedAt = p.MergedAt.UTC()
	}
	if p.ClosedAt != nil {
		pr.ClosedAt = p.ClosedAt.UTC()
	}
	if a := p.Author; a != nil {
		pr.Author = Account{ID: a.DatabaseID, Login: a.Login, Type: a.Typename}
		pr.AuthorURL, pr.AuthorAvatar = a.URL, a.AvatarURL
	}
	if p.ReviewDecision != nil {
		pr.ReviewDecision = *p.ReviewDecision
	}
	for _, l := range p.Labels.Nodes {
		pr.Labels = append(pr.Labels, l.Name)
	}
	for _, n := range p.ReviewRequests.Nodes {
		if r := n.RequestedReviewer; r != nil && r.Typename == "Team" {
			pr.RequestedTeams = append(pr.RequestedTeams, Team{ID: r.DatabaseID, Slug: r.Slug, Org: r.Organization.Login})
		}
	}
	pr.Reviews = p.LatestOpinionatedReviews.reviews()
	pr.Dismissed = p.Reviews.reviews()
	return pr
}

// gqlUpdated is one page of pull requests, as the UpdatedPullRequests query gives it.
type gqlUpdated struct {
	PageInfo gqlPageInfo `json:"pageInfo"`
	// Nodes can hold a null, which would otherwise be read as a pull request last
	// updated in the year 1, and so as the end of the list.
	Nodes []*gqlUpdatedPull `json:"nodes"`
}

type gqlUpdatedPull struct {
	Number    int        `json:"number"`
	UpdatedAt time.Time  `json:"updatedAt"`
	State     PRState    `json:"state"`
	ClosedAt  *time.Time `json:"closedAt"`
}

func (p gqlUpdatedPull) pullRequest() UpdatedPullRequest {
	u := UpdatedPullRequest{Number: p.Number, UpdatedAt: p.UpdatedAt.UTC(), State: p.State}
	if p.ClosedAt != nil {
		u.ClosedAt = p.ClosedAt.UTC()
	}
	return u
}

// gqlPageInfo says whether a list goes on after a page, and from where.
type gqlPageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

// gqlReviews is a list of reviews.
type gqlReviews struct {
	Nodes []struct {
		ID       string `json:"id"`
		URL      string `json:"url"`
		State    string `json:"state"`
		BodyText string `json:"bodyText"`
		Author   *struct {
			Login      string `json:"login"`
			DatabaseID int64  `json:"databaseId"`
		} `json:"author"`
		OnBehalfOf struct {
			Nodes []struct {
				DatabaseID int64 `json:"databaseId"`
			} `json:"nodes"`
		} `json:"onBehalfOf"`
	} `json:"nodes"`
}

func (g gqlReviews) reviews() []Review {
	out := []Review{}
	for _, n := range g.Nodes {
		r := Review{ID: n.ID, URL: n.URL, State: n.State, Text: n.BodyText}
		if n.Author != nil {
			r.ReviewerID, r.Login = n.Author.DatabaseID, n.Author.Login
		}
		for _, t := range n.OnBehalfOf.Nodes {
			r.Teams = append(r.Teams, t.DatabaseID)
		}
		out = append(out, r)
	}
	return out
}

// gqlRollup is the checks on a pull request's head commit. GitHub gives
// none when nothing has reported on the commit.
type gqlRollup struct {
	Contexts gqlChecks `json:"contexts"`
}

// contexts returns the rollup's page of checks, which is empty if there is
// no rollup.
func (r *gqlRollup) contexts() gqlChecks {
	if r == nil {
		return gqlChecks{}
	}
	return r.Contexts
}

// gqlChecks is one page of checks, as the Checks fragment gives it.
type gqlChecks struct {
	PageInfo gqlPageInfo `json:"pageInfo"`
	Nodes    []struct {
		Typename   string `json:"__typename"`
		IsRequired bool   `json:"isRequired"`
		// A check run.
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		DetailsURL string `json:"detailsUrl"`
		// A commit status.
		Context   string `json:"context"`
		State     string `json:"state"`
		TargetURL string `json:"targetUrl"`
	} `json:"nodes"`
}

func (g gqlChecks) checks() []Check {
	var out []Check
	for _, n := range g.Nodes {
		switch n.Typename {
		case "CheckRun":
			result := n.Conclusion
			if result == "" {
				result = n.Status
			}
			out = append(out, Check{Name: n.Name, Result: result, Required: n.IsRequired, URL: n.DetailsURL})
		case "StatusContext":
			out = append(out, Check{Name: n.Context, Result: n.State, Required: n.IsRequired, URL: n.TargetURL})
		}
	}
	return out
}
