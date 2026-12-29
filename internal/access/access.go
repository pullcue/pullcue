// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package access says whether a user may act on a repository: whether an
// installation of the GitHub App covers it, and whether one of the user's
// linked GitHub accounts can read it. Channel rules and people's settings both
// ask it, so that the check is written once.
package access

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// GitHub is what the check asks GitHub. What is asked about people goes through a
// githubapp.People.
type GitHub interface {
	githubapp.PeopleGitHub
	// RepositoryInstallation finds the app's installation that covers a
	// repository, asking as the app. ok is false if none does.
	RepositoryInstallation(ctx context.Context, owner, name string) (inst githubapp.Installation, ok bool, err error)
	// RepositoryInstallationByID does the same for a repository named by its
	// ID.
	RepositoryInstallationByID(ctx context.Context, id int64) (inst githubapp.Installation, ok bool, err error)
	// Repository reads a repository as an installation. ok is false if it is
	// not found.
	Repository(ctx context.Context, installation int64, owner, name string) (repo githubapp.Repository, ok bool, err error)
	// RepositoryByID does the same for a repository named by its ID.
	RepositoryByID(ctx context.Context, installation int64, id int64) (repo githubapp.Repository, ok bool, err error)
}

// NewPeople returns what asks GitHub about people for one operation, such as
// saving one form. An account that turns out to have another login gets it
// written to its link.
func NewPeople(github githubapp.PeopleGitHub, db *records.DB, log *slog.Logger) *githubapp.People {
	return githubapp.NewPeople(github, log, func(ctx context.Context, id int64, login string) {
		if err := db.LoginSeen(ctx, records.GitHubUserID(id), login); err != nil {
			log.Warn("could not write a GitHub account's new login to its link", "github_user_id", id, "github_login", login, "err", err)
		}
	})
}

// Accounts are the GitHub accounts of a user's links, as People is asked about
// them.
func Accounts(links []records.Link) []githubapp.Account {
	out := make([]githubapp.Account, len(links))
	for i, l := range links {
		out[i] = githubapp.Account{ID: int64(l.GitHubUserID), Login: l.GitHubLogin}
	}
	return out
}

// Repo names a repository to check, as owner/name. ID is set for one that
// is stored, which is then looked up by its ID, not its name, so that a
// rename, or another repository taking its name, changes nothing.
type Repo struct {
	Owner, Name string
	ID          records.RepositoryID
}

func (r Repo) String() string { return r.Owner + "/" + r.Name }

// Result is what GitHub said about one repository.
type Result struct {
	Asked        Repo
	Installation int64
	Repository   githubapp.Repository
	// Readable is true if the app covers the repository, it is the one a
	// stored ID names, and one of the user's accounts can read it.
	Readable bool
	// Uncovered is true only if GitHub answered that no installation covers
	// the repository, or that the installation that covered it no longer
	// finds it: the repository was deleted or left the installation. It is
	// never set for a repository an installation covers, whoever can read it,
	// nor when GitHub could not be asked.
	Uncovered bool
	Err       error
}

// Checker checks repositories against a user's GitHub accounts.
type Checker struct {
	github GitHub
}

// NewChecker returns a Checker that asks github.
func NewChecker(github GitHub) *Checker {
	return &Checker{github: github}
}

// CheckAll checks every repository at the same time, and returns the
// results in the order asked. people is the operation's.
func (c *Checker) CheckAll(ctx context.Context, people *githubapp.People, repos []Repo, accounts []githubapp.Account) []Result {
	out := make([]Result, len(repos))
	var wg sync.WaitGroup
	for i, r := range repos {
		wg.Go(func() { out[i] = c.Check(ctx, people, r, accounts) })
	}
	wg.Wait()
	return out
}

// Check finds the installation that covers a repository, reads it as that
// installation, and asks for each of the user's accounts in turn whether it
// can read it. A repository with an ID is found by its ID.
func (c *Checker) Check(ctx context.Context, people *githubapp.People, r Repo, accounts []githubapp.Account) Result {
	res := Result{Asked: r}
	var inst githubapp.Installation
	var ok bool
	var err error
	if r.ID != 0 {
		inst, ok, err = c.github.RepositoryInstallationByID(ctx, int64(r.ID))
	} else {
		inst, ok, err = c.github.RepositoryInstallation(ctx, r.Owner, r.Name)
	}
	if err != nil {
		res.Err = err
		return res
	}
	if !ok {
		res.Uncovered = true
		return res
	}
	res.Installation = inst.ID
	var repo githubapp.Repository
	if r.ID != 0 {
		repo, ok, err = c.github.RepositoryByID(ctx, inst.ID, int64(r.ID))
	} else {
		repo, ok, err = c.github.Repository(ctx, inst.ID, r.Owner, r.Name)
	}
	if err != nil {
		res.Err = err
		return res
	}
	if !ok {
		res.Uncovered = true
		return res
	}
	res.Repository = repo
	if r.ID != 0 && records.RepositoryID(repo.ID) != r.ID {
		return res
	}
	owner, name, _ := strings.Cut(repo.FullName, "/")
	for _, a := range accounts {
		res.Readable, res.Err = people.CanRead(ctx, inst.ID, owner, name, a)
		if res.Readable || res.Err != nil {
			return res
		}
	}
	return res
}

// Available says whether an installation covers a repository, found by its
// ID. It is false only if GitHub answered that none does, because the
// repository was deleted or left every installation. It reads nothing about
// the user.
func (c *Checker) Available(ctx context.Context, id records.RepositoryID) (bool, error) {
	_, ok, err := c.github.RepositoryInstallationByID(ctx, int64(id))
	if err != nil {
		return false, err
	}
	return ok, nil
}

// FirstError is the first result's error, naming its repository, or nil.
func FirstError(results []Result) error {
	for _, r := range results {
		if r.Err != nil {
			return fmt.Errorf("checking %s: %w", r.Asked, r.Err)
		}
	}
	return nil
}

// Unreadable names the repositories that were not found, are not covered,
// or that none of the user's accounts can read. These are one case, so that
// a refusal does not tell whether a private repository exists.
func Unreadable(results []Result) []string {
	var out []string
	for _, r := range results {
		if !r.Readable {
			out = append(out, r.Asked.String())
		}
	}
	return out
}

// Covered leaves out the repositories that no installation covers any more.
func Covered(results []Result) []Result {
	var out []Result
	for _, r := range results {
		if !r.Uncovered {
			out = append(out, r)
		}
	}
	return out
}
