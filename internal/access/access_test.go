// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package access

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/githubapp/githubtest"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

var ctx = context.Background()

// fakeGitHub answers from maps keyed by lower-case names.
type fakeGitHub struct {
	*githubtest.Accounts
	// installs gives the installation that covers a repository.
	installs map[string]int64
	repos    map[string]githubapp.Repository
	// perms is by "owner/name login". A pair not in it is not found.
	perms map[string]string
	// err fails every call.
	err error
	// permErr fails the permission checks of these logins.
	permErr map[string]error
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{
		Accounts: githubtest.NewAccounts(map[string]int64{"octocat": 1, "hubot": 2}),
		installs: map[string]int64{"acme/api": 7, "acme/secret": 7, "acme/gone": 7},
		repos: map[string]githubapp.Repository{
			"acme/api":    {ID: 100, FullName: "acme/api"},
			"acme/secret": {ID: 102, FullName: "acme/secret", Private: true},
			"acme/moved":  {ID: 103, FullName: "acme/moved"},
		},
		perms: map[string]string{
			"acme/api octocat":    githubapp.PermissionRead,
			"acme/api hubot":      githubapp.PermissionWrite,
			"acme/secret octocat": githubapp.PermissionNone,
		},
	}
}

func (f *fakeGitHub) byID(id int64) (string, bool) {
	for key, r := range f.repos {
		if r.ID == id {
			return key, true
		}
	}
	return "", false
}

func (f *fakeGitHub) RepositoryInstallation(_ context.Context, owner, name string) (githubapp.Installation, bool, error) {
	if f.err != nil {
		return githubapp.Installation{}, false, f.err
	}
	id, ok := f.installs[strings.ToLower(owner+"/"+name)]
	return githubapp.Installation{ID: id}, ok, nil
}

func (f *fakeGitHub) RepositoryInstallationByID(ctx context.Context, id int64) (githubapp.Installation, bool, error) {
	key, ok := f.byID(id)
	if !ok {
		return githubapp.Installation{}, false, f.err
	}
	owner, name, _ := strings.Cut(key, "/")
	return f.RepositoryInstallation(ctx, owner, name)
}

func (f *fakeGitHub) Repository(_ context.Context, inst int64, owner, name string) (githubapp.Repository, bool, error) {
	if f.err != nil {
		return githubapp.Repository{}, false, f.err
	}
	key := strings.ToLower(owner + "/" + name)
	if f.installs[key] != inst {
		return githubapp.Repository{}, false, nil
	}
	r, ok := f.repos[key]
	return r, ok, nil
}

func (f *fakeGitHub) RepositoryByID(ctx context.Context, inst, id int64) (githubapp.Repository, bool, error) {
	key, ok := f.byID(id)
	if !ok {
		return githubapp.Repository{}, false, f.err
	}
	owner, name, _ := strings.Cut(key, "/")
	return f.Repository(ctx, inst, owner, name)
}

func (f *fakeGitHub) Permission(_ context.Context, inst int64, owner, name, login string) (string, int64, error) {
	if f.err != nil {
		return "", 0, f.err
	}
	if err := f.permErr[login]; err != nil {
		return "", 0, err
	}
	p, ok := f.perms[strings.ToLower(owner+"/"+name)+" "+login]
	if !ok {
		return "", 0, githubtest.NotFound()
	}
	id, err := f.ID(login)
	return p, id, err
}

func (f *fakeGitHub) Membership(context.Context, int64, string, string) (bool, int64, error) {
	return false, 0, errors.New("the check asked for a membership")
}

func (f *fakeGitHub) TeamMember(context.Context, int64, string, string, string) (bool, error) {
	return false, errors.New("the check asked for a team")
}

// people returns what asks f about people, for one operation.
func (f *fakeGitHub) people() *githubapp.People {
	return githubapp.NewPeople(f, slog.New(slog.DiscardHandler), nil)
}

// accounts are the accounts of the tests, by login.
func accounts(logins ...string) []githubapp.Account {
	var out []githubapp.Account
	for _, l := range logins {
		out = append(out, githubapp.Account{ID: map[string]int64{"octocat": 1, "hubot": 2, "nobody": 3}[l], Login: l})
	}
	return out
}

func TestCheck(t *testing.T) {
	tests := []struct {
		name         string
		repo         Repo
		logins       []string
		readable     bool
		uncovered    bool
		installation int64
		repositoryID int64
	}{
		{name: "readable by name", repo: Repo{Owner: "acme", Name: "api"}, logins: []string{"octocat"},
			readable: true, installation: 7, repositoryID: 100},
		{name: "case of the name", repo: Repo{Owner: "ACME", Name: "Api"}, logins: []string{"octocat"},
			readable: true, installation: 7, repositoryID: 100},
		{name: "readable by ID", repo: Repo{Owner: "acme", Name: "old-name", ID: 100}, logins: []string{"octocat"},
			readable: true, installation: 7, repositoryID: 100},
		{name: "second account reads it", repo: Repo{Owner: "acme", Name: "api"}, logins: []string{"nobody", "hubot"},
			readable: true, installation: 7, repositoryID: 100},
		{name: "permission none", repo: Repo{Owner: "acme", Name: "secret"}, logins: []string{"octocat"},
			installation: 7, repositoryID: 102},
		{name: "no account given", repo: Repo{Owner: "acme", Name: "api"},
			installation: 7, repositoryID: 100},
		{name: "not covered", repo: Repo{Owner: "acme", Name: "nothing"}, logins: []string{"octocat"},
			uncovered: true},
		{name: "unknown ID", repo: Repo{Owner: "acme", Name: "api", ID: 999}, logins: []string{"octocat"},
			uncovered: true},
		{name: "covered but no longer found", repo: Repo{Owner: "acme", Name: "gone"}, logins: []string{"octocat"},
			uncovered: true, installation: 7},
		{name: "left the installation", repo: Repo{Owner: "acme", Name: "moved", ID: 103}, logins: []string{"octocat"},
			uncovered: true},
	}
	gh := newFakeGitHub()
	c := NewChecker(gh)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := c.Check(ctx, gh.people(), tt.repo, accounts(tt.logins...))
			if got.Err != nil {
				t.Fatal(got.Err)
			}
			if got.Readable != tt.readable || got.Uncovered != tt.uncovered || got.Installation != tt.installation ||
				got.Repository.ID != tt.repositoryID || got.Asked != tt.repo {
				t.Errorf("Check = %+v", got)
			}
		})
	}
}

func TestCheckFails(t *testing.T) {
	gh := newFakeGitHub()
	gh.err = errors.New("GitHub is down")
	c := NewChecker(gh)
	got := c.CheckAll(ctx, gh.people(), []Repo{{Owner: "acme", Name: "api"}, {Owner: "acme", Name: "nothing"}}, accounts("octocat"))
	for _, r := range got {
		if r.Readable || r.Uncovered || r.Err == nil {
			t.Errorf("result %+v, want only an error", r)
		}
	}
	if err := FirstError(got); err == nil || !strings.Contains(err.Error(), "checking acme/api") {
		t.Errorf("FirstError = %v", err)
	}
}

// An account that could not be asked about is an error, though another cannot read
// the repository.
func TestCheckFailsForOneAccount(t *testing.T) {
	gh := newFakeGitHub()
	gh.permErr = map[string]error{"octocat": errors.New("GitHub is down")}
	r := NewChecker(gh).Check(ctx, gh.people(), Repo{Owner: "acme", Name: "secret"}, accounts("octocat", "hubot"))
	if r.Readable || r.Uncovered || r.Err == nil {
		t.Errorf("result %+v, want only an error", r)
	}
}

func TestCheckAllAndHelpers(t *testing.T) {
	gh := newFakeGitHub()
	c := NewChecker(gh)
	repos := []Repo{
		{Owner: "acme", Name: "api"},
		{Owner: "acme", Name: "secret"},
		{Owner: "acme", Name: "nothing"},
		{Owner: "acme", Name: "moved", ID: records.RepositoryID(103)},
	}
	got := c.CheckAll(ctx, gh.people(), repos, accounts("octocat"))
	if len(got) != len(repos) {
		t.Fatalf("%d results", len(got))
	}
	for i, r := range got {
		if r.Asked != repos[i] {
			t.Errorf("result %d is for %v, want %v", i, r.Asked, repos[i])
		}
	}
	if err := FirstError(got); err != nil {
		t.Fatal(err)
	}
	if bad := Unreadable(got); !reflect.DeepEqual(bad, []string{"acme/secret", "acme/nothing", "acme/moved"}) {
		t.Errorf("Unreadable = %v", bad)
	}
	if bad := Unreadable(Covered(got)); !reflect.DeepEqual(bad, []string{"acme/secret"}) {
		t.Errorf("Unreadable(Covered) = %v", bad)
	}
}

// Someone who can read the repository has taken the account's old login, and the
// account cannot, or the other way round. The answer is the account's, and its link
// has the new login afterwards.
func TestCheckARenamedAccount(t *testing.T) {
	for _, tt := range []struct {
		name         string
		taker, owner string
		want         bool
	}{
		{"only the taker reads it", githubapp.PermissionRead, githubapp.PermissionNone, false},
		{"only the account reads it", githubapp.PermissionNone, githubapp.PermissionRead, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gh := newFakeGitHub()
			gh.Set("octo-new", 1)
			gh.Set("octocat", 99)
			for repo := range gh.repos {
				gh.perms[repo+" octocat"], gh.perms[repo+" octo-new"] = tt.taker, tt.owner
			}
			db := records.New(store.NewMemory())
			user := chat.User{Tenant: "T1", ID: "U1"}
			if _, _, err := db.PutLink(ctx, records.Link{GitHubUserID: 1, GitHubLogin: "octocat", Chat: user, Source: records.SourceSelf}); err != nil {
				t.Fatal(err)
			}
			links, err := db.LinksFor(ctx, user)
			if err != nil {
				t.Fatal(err)
			}
			repos := []Repo{{Owner: "acme", Name: "api"}, {Owner: "acme", Name: "secret"}}
			for _, r := range NewChecker(gh).CheckAll(ctx, NewPeople(gh, db, slog.New(slog.DiscardHandler)), repos, Accounts(links)) {
				if r.Err != nil || r.Readable != tt.want {
					t.Errorf("%s: readable %v, err %v", r.Asked, r.Readable, r.Err)
				}
			}
			if n := gh.Reads(); n != 1 {
				t.Errorf("%d reads by ID, want 1", n)
			}
			if l, _, _ := db.Link(ctx, 1); l.GitHubLogin != "octo-new" {
				t.Errorf("the link holds %q", l.GitHubLogin)
			}
		})
	}
}
