// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
)

// Repository is a repository as GitHub has it now.
type Repository struct {
	ID int64 `json:"id"`
	// FullName is the current owner/name. It differs from the name asked for
	// if the repository was renamed or moved.
	FullName string  `json:"full_name"`
	Private  bool    `json:"private"`
	Owner    Account `json:"owner"`
	// Visibility is "public", "private" or VisibilityInternal. Private is true
	// for the last two.
	Visibility string `json:"visibility"`
}

// VisibilityInternal is the visibility of a repository that the members of every
// organisation in its enterprise can read.
const VisibilityInternal = "internal"

// Team is a team in an organisation.
type Team struct {
	ID   int64
	Slug string
	// Org is the login of the organisation the team belongs to, and OrgID its
	// ID. OrgID is 0 for a team that a pull request requests.
	Org   string
	OrgID int64
	// Secret is whether only the team's members and the organisation's
	// owners can see it. Every member of the organisation can see any
	// other team.
	Secret bool
}

// Repository reads a repository. ok is false if it does not exist or the
// installation cannot see it.
func (c *Client) Repository(ctx context.Context, owner, name string) (repo Repository, ok bool, err error) {
	_, err = c.call(ctx, "get_repository", http.MethodGet, repoPath(owner, name), nil, &repo)
	return found(repo, err)
}

// RepositoryByID reads a repository by its ID. ok is false if it does not
// exist or the installation cannot see it.
func (c *Client) RepositoryByID(ctx context.Context, id int64) (repo Repository, ok bool, err error) {
	_, err = c.call(ctx, "get_repository", http.MethodGet, "/repositories/"+strconv.FormatInt(id, 10), nil, &repo)
	return found(repo, err)
}

// Repositories lists every repository the installation covers.
func (c *Client) Repositories(ctx context.Context) ([]Repository, error) {
	var all []Repository
	err := c.repositoryPages(ctx, func(page []Repository, _ int) (more bool) {
		all = append(all, page...)
		return true
	})
	if err != nil {
		return nil, err
	}
	return all, nil
}

// EveryRepository is Repositories for a caller that takes a repository which is not in the
// list to have left the installation. It is an error if the list does not have as many
// repositories as GitHub counts, on each page of it. That can happen when one is added or
// removed while the pages are read. If one is added and another removed, the list can lack
// one and still have the right length.
func (c *Client) EveryRepository(ctx context.Context) ([]Repository, error) {
	var all []Repository
	var totals []int
	err := c.repositoryPages(ctx, func(page []Repository, total int) (more bool) {
		all, totals = append(all, page...), append(totals, total)
		return true
	})
	if err != nil {
		return nil, err
	}
	ids := map[int64]bool{}
	for _, repo := range all {
		ids[repo.ID] = true
	}
	for _, total := range totals {
		if total != len(ids) {
			return nil, fmt.Errorf("GitHub counts %d repositories and lists %d", total, len(ids))
		}
	}
	return all, nil
}

// InternalRepository gives the first internal repository in the list of those
// that the installation covers. ok is false if there is none.
func (c *Client) InternalRepository(ctx context.Context) (repo Repository, ok bool, err error) {
	err = c.repositoryPages(ctx, func(page []Repository, _ int) (more bool) {
		i := slices.IndexFunc(page, func(r Repository) bool { return r.Visibility == VisibilityInternal })
		if i >= 0 {
			repo, ok = page[i], true
		}
		return !ok
	})
	return repo, ok, err
}

// repositoryPages calls each with one page after another of the repositories that
// the installation covers, until each returns false. total is how many there are as
// the page says, or -1 if it does not say.
func (c *Client) repositoryPages(ctx context.Context, each func(page []Repository, total int) (more bool)) error {
	path := "/installation/repositories?per_page=" + strconv.Itoa(perPage)
	for path != "" {
		page := struct {
			TotalCount   int          `json:"total_count"`
			Repositories []Repository `json:"repositories"`
		}{TotalCount: -1}
		h, err := c.call(ctx, "list_repositories", http.MethodGet, path, nil, &page)
		if err != nil {
			return err
		}
		if !each(page.Repositories, page.TotalCount) {
			return nil
		}
		if path, err = c.app.nextPage(h); err != nil {
			return err
		}
	}
	return nil
}

// FinishedRuns is what Client.FinishedRuns gives.
type FinishedRuns struct {
	// NotModified is whether the answer that the caller's ETag is from still holds.
	// Runs is then empty.
	NotModified bool
	Runs        []WorkflowRunEvent
	// ETag is what the next call for the same commit can be made with. It is empty if
	// that call has to read everything again.
	ETag string
}

// FinishedRuns lists the workflow runs on a commit that have finished, each as the
// event that GitHub's webhook at its end decodes to. GitHub lists a run that was run
// again once, with its last attempt, so it is left out while that is still going. GitHub
// documents that it gives up to 1,000 runs, and not which. It was seen to give the
// newest first.
//
// etag is the ETag of an earlier call for the commit, or empty. If nothing about the
// commit's runs has changed since, the answer says so and has no runs, and GitHub does
// not count the call against the installation's limit. An ETag was seen to hold for the
// token that it came with and for no other, and a token is used for 55 minutes at most,
// so everything is read again after that. An answer of more than one page comes with no
// ETag. GitHub gives each page an ETag of its own, and that of the first says nothing of
// a run on another that has finished.
//
// ok is false if the installation can see no such repository. The error matches
// ErrNoPermission if the installation may not read Actions. GitHub sends no webhook
// about a run without that permission either.
func (c *Client) FinishedRuns(ctx context.Context, owner, name, sha, etag string) (runs FinishedRuns, ok bool, err error) {
	path := repoPath(owner, name) + "/actions/runs?head_sha=" + url.QueryEscape(sha) + "&per_page=" + strconv.Itoa(perPage)
	for first := true; path != ""; first = false {
		var page struct {
			WorkflowRuns []struct {
				wireWorkflowRun
				Status     string   `json:"status"`
				Repository wireRepo `json:"repository"`
			} `json:"workflow_runs"`
		}
		h, changed, err := c.getIfChanged(ctx, "list_workflow_runs", path, etag, &page)
		if IsNotFound(err) {
			return FinishedRuns{}, false, nil
		}
		if err != nil {
			return FinishedRuns{}, false, err
		}
		if !changed {
			return FinishedRuns{NotModified: true, ETag: etag}, true, nil
		}
		for _, r := range page.WorkflowRuns {
			if r.Status == "completed" {
				runs.Runs = append(runs.Runs, r.event("completed", c.installation, r.Repository))
			}
		}
		if path, err = c.app.nextPage(h); err != nil {
			return FinishedRuns{}, false, err
		}
		if first && path == "" {
			runs.ETag = h.Get("ETag")
		}
		etag = ""
	}
	return runs, true, nil
}

// Team reads a team by its organisation and slug. ok is false if there is
// no such team.
func (c *Client) Team(ctx context.Context, org, slug string) (team Team, ok bool, err error) {
	return c.team(ctx, "/orgs/"+url.PathEscape(org)+"/teams/"+url.PathEscape(slug))
}

// TeamByID reads a team by its organisation's ID and its own. ok is false if
// there is no such team.
func (c *Client) TeamByID(ctx context.Context, org, id int64) (team Team, ok bool, err error) {
	return c.team(ctx, "/organizations/"+strconv.FormatInt(org, 10)+"/team/"+strconv.FormatInt(id, 10))
}

func (c *Client) team(ctx context.Context, path string) (Team, bool, error) {
	var body struct {
		ID           int64   `json:"id"`
		Slug         string  `json:"slug"`
		Organization Account `json:"organization"`
		Privacy      string  `json:"privacy"`
	}
	_, err := c.call(ctx, "get_team", http.MethodGet, path, nil, &body)
	return found(Team{ID: body.ID, Slug: body.Slug, Org: body.Organization.Login, OrgID: body.Organization.ID,
		Secret: body.Privacy == "secret"}, err)
}

// Membership reports whether a user is a member of an organisation, and gives
// the ID of the account that GitHub's answer is about, or 0 if it names none.
// Someone who has been invited and has not accepted yet is not a member. GitHub
// answers not found, which is an error, both for a user who is no member and for
// a login that no account has. Only People calls it.
func (c *Client) Membership(ctx context.Context, org, login string) (member bool, account int64, err error) {
	var body struct {
		State string  `json:"state"`
		User  Account `json:"user"`
	}
	path := "/orgs/" + url.PathEscape(org) + "/memberships/" + url.PathEscape(login)
	if _, err := c.call(ctx, "get_organization_membership", http.MethodGet, path, nil, &body); err != nil {
		return false, 0, err
	}
	member, err = active(path, body.State)
	return member, body.User.ID, err
}

// Members lists the members of an organisation. GitHub gives an installation those
// who conceal their membership too, but its reference does not say so. An account
// that is not in the list is therefore to be asked about before it is taken for no
// member.
func (c *Client) Members(ctx context.Context, org string) ([]Account, error) {
	var all []Account
	path := "/orgs/" + url.PathEscape(org) + "/members?per_page=" + strconv.Itoa(perPage)
	for path != "" {
		var page []Account
		h, err := c.call(ctx, "list_organization_members", http.MethodGet, path, nil, &page)
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		if path, err = c.app.nextPage(h); err != nil {
			return nil, err
		}
	}
	return all, nil
}

// active reads the state of a membership: active, or pending for someone who has
// been invited and has not accepted yet.
func active(path, state string) (bool, error) {
	if state != "active" && state != "pending" {
		return false, fmt.Errorf("GitHub GET %s: unknown membership state %q", path, state)
	}
	return state == "active", nil
}

// TeamMember reports whether a user is a member of a team, or of one of its
// child teams. Someone who has been invited and has not accepted yet is not.
// GitHub answers not found both for a user who is no member and for a team
// that does not exist, and neither is an error. The answer does not name the
// account it is about. Only People calls it.
func (c *Client) TeamMember(ctx context.Context, org, slug, login string) (bool, error) {
	var body struct {
		State string `json:"state"`
	}
	path := "/orgs/" + url.PathEscape(org) + "/teams/" + url.PathEscape(slug) + "/memberships/" + url.PathEscape(login)
	_, err := c.call(ctx, "get_team_membership", http.MethodGet, path, nil, &body)
	if IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return active(path, body.State)
}

// Permission levels, as Permission returns them. Anything but PermissionNone
// can read the repository.
const (
	PermissionAdmin = "admin"
	PermissionWrite = "write"
	PermissionRead  = "read"
	PermissionNone  = "none"
)

// Permission returns a user's permission on a repository: one of the levels
// above. account is the ID of the account that GitHub's answer is about, or 0 if
// it names none. A user who is not a collaborator on a public repository has
// PermissionRead. GitHub answers not found if the repository or the user does
// not exist. Only People calls it.
func (c *Client) Permission(ctx context.Context, owner, name, login string) (level string, account int64, err error) {
	var body struct {
		Permission string  `json:"permission"`
		User       Account `json:"user"`
	}
	path := repoPath(owner, name) + "/collaborators/" + url.PathEscape(login) + "/permission"
	if _, err := c.call(ctx, "get_repository_permission", http.MethodGet, path, nil, &body); err != nil {
		return "", 0, err
	}
	return body.Permission, body.User.ID, nil
}

// User reads a GitHub account by its login. ok is false if there is none.
func (c *Client) User(ctx context.Context, login string) (user Account, ok bool, err error) {
	_, err = c.call(ctx, "get_user", http.MethodGet, "/users/"+url.PathEscape(login), nil, &user)
	return found(user, err)
}

// UserByID reads a GitHub account by its ID. ok is false if there is none, or if
// it is one that the app may not see.
func (c *Client) UserByID(ctx context.Context, id int64) (user Account, ok bool, err error) {
	_, err = c.call(ctx, "get_user", http.MethodGet, "/user/"+strconv.FormatInt(id, 10), nil, &user)
	return found(user, err)
}

func repoPath(owner, name string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

// found turns GitHub's "not found" into ok being false.
func found[T any](v T, err error) (T, bool, error) {
	var zero T
	if IsNotFound(err) {
		return zero, false, nil
	}
	if err != nil {
		return zero, false, err
	}
	return v, true, nil
}
