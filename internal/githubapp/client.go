package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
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
}

// Team is a team in an organisation.
type Team struct {
	ID   int64
	Slug string
	// Org is the login of the organisation the team belongs to.
	Org string
	// Secret is whether only the team's members and the organisation's
	// owners can see it. Every member of the organisation can see any
	// other team.
	Secret bool
}

// Repository reads a repository. ok is false if it does not exist or the
// installation cannot see it.
func (c *Client) Repository(ctx context.Context, owner, name string) (repo Repository, ok bool, err error) {
	_, err = c.call(ctx, http.MethodGet, repoPath(owner, name), nil, &repo)
	return found(repo, err)
}

// RepositoryByID reads a repository by its ID. ok is false if it does not
// exist or the installation cannot see it.
func (c *Client) RepositoryByID(ctx context.Context, id int64) (repo Repository, ok bool, err error) {
	_, err = c.call(ctx, http.MethodGet, "/repositories/"+strconv.FormatInt(id, 10), nil, &repo)
	return found(repo, err)
}

// Repositories lists every repository the installation covers.
func (c *Client) Repositories(ctx context.Context) ([]Repository, error) {
	var all []Repository
	path := "/installation/repositories?per_page=" + strconv.Itoa(perPage)
	for path != "" {
		var page struct {
			Repositories []Repository `json:"repositories"`
		}
		h, err := c.call(ctx, http.MethodGet, path, nil, &page)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Repositories...)
		if path, err = c.app.nextPage(h); err != nil {
			return nil, err
		}
	}
	return all, nil
}

// Team reads a team by its organisation and slug. ok is false if there is
// no such team.
func (c *Client) Team(ctx context.Context, org, slug string) (team Team, ok bool, err error) {
	var body struct {
		ID           int64   `json:"id"`
		Slug         string  `json:"slug"`
		Organization Account `json:"organization"`
		Privacy      string  `json:"privacy"`
	}
	path := "/orgs/" + url.PathEscape(org) + "/teams/" + url.PathEscape(slug)
	_, err = c.call(ctx, http.MethodGet, path, nil, &body)
	return found(Team{ID: body.ID, Slug: body.Slug, Org: body.Organization.Login, Secret: body.Privacy == "secret"}, err)
}

// IsMember reports whether a user is a member of an organisation.
func (c *Client) IsMember(ctx context.Context, org, login string) (bool, error) {
	path := "/orgs/" + url.PathEscape(org) + "/members/" + url.PathEscape(login)
	_, err := c.call(ctx, http.MethodGet, path, nil, nil)
	if IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// TeamMember reports whether a user is a member of a team, or of one of its
// child teams. Someone who has been invited and has not accepted yet is not.
// GitHub answers not found both for a user who is no member and for a team
// that does not exist, and neither is an error.
func (c *Client) TeamMember(ctx context.Context, org, slug, login string) (bool, error) {
	var body struct {
		State string `json:"state"`
	}
	path := "/orgs/" + url.PathEscape(org) + "/teams/" + url.PathEscape(slug) + "/memberships/" + url.PathEscape(login)
	_, err := c.call(ctx, http.MethodGet, path, nil, &body)
	switch {
	case IsNotFound(err):
		return false, nil
	case err != nil:
		return false, err
	case body.State != "active" && body.State != "pending":
		return false, fmt.Errorf("GitHub GET %s: unknown membership state %q", path, body.State)
	}
	return body.State == "active", nil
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
// above. A user who is not a collaborator on a public repository has
// PermissionRead. GitHub answers not found if the repository or the user does
// not exist.
func (c *Client) Permission(ctx context.Context, owner, name, login string) (string, error) {
	var body struct {
		Permission string `json:"permission"`
	}
	path := repoPath(owner, name) + "/collaborators/" + url.PathEscape(login) + "/permission"
	if _, err := c.call(ctx, http.MethodGet, path, nil, &body); err != nil {
		return "", err
	}
	return body.Permission, nil
}

// User reads a GitHub account by its login. ok is false if there is none.
func (c *Client) User(ctx context.Context, login string) (user Account, ok bool, err error) {
	_, err = c.call(ctx, http.MethodGet, "/users/"+url.PathEscape(login), nil, &user)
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
