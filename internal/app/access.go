package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strings"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/signin"
	"github.com/pullcue/pullcue/internal/status"
)

// access is who can read the status page, for the page itself. check is the
// page's own reading of the GitHub App, which has the installations.
func (a *App) access(ctx context.Context, check githubapp.AppCheck) status.Access {
	return status.Access{
		LocalAddr:   a.Config.StatusListenAddr,
		Loopback:    isLoopback(a.statusAddr),
		URL:         a.Config.BaseURL + status.Path,
		BehindProxy: a.Config.StatusBehindProxy,
		SignIn:      a.signInFacts(ctx, check),
	}
}

// signInFacts is who can sign in to see the status page, or nil if the main
// port does not ask for that. It calls GitHub only to look for a team.
func (a *App) signInFacts(ctx context.Context, check githubapp.AppCheck) *status.SignIn {
	team := a.Config.StatusTeam
	if !team.IsSet() {
		return nil
	}
	f := &status.SignIn{Org: team.Org, Team: team.Slug}
	if f.Err = cmp.Or(check.Err, check.InstallationsErr); f.Err != nil {
		return f
	}
	insts := make([]githubapp.Installation, 0, len(check.Installations))
	for _, inst := range check.Installations {
		insts = append(insts, inst.Installation)
	}
	if team.Everyone {
		for _, inst := range insts {
			f.Accounts = append(f.Accounts, inst.Account.Login)
		}
		f.Personal = len(insts) == 1 && !isOrganization(insts[0])
		return f
	}
	var inst githubapp.Installation
	if inst, f.Installed = installationOn(insts, team.Org); f.Installed {
		ctx, cancel := context.WithTimeout(ctx, statusLimit)
		defer cancel()
		_, f.Found, f.Err = installations{a.GitHub}.Team(ctx, inst.ID, inst.Account.Login, team.Slug)
	}
	return f
}

// maySeeStatus reports whether a GitHub account is among those who can sign in
// to see the status page. An error means that GitHub could not be asked, so
// that it is not known.
func (g installations) maySeeStatus(ctx context.Context, log *slog.Logger, team config.StatusTeam, acct signin.Account) (bool, error) {
	insts, err := g.Installations(ctx)
	if err != nil {
		return false, err
	}
	// Whoever signs in may have no link, so a new login is not written anywhere.
	people := githubapp.NewPeople(g, log, nil)
	who := githubapp.Account{ID: acct.ID, Login: acct.Login}
	if !team.Everyone {
		inst, ok := installationOn(insts, team.Org)
		if !ok {
			return false, fmt.Errorf("the GitHub App is not installed on %s, so check %s", team.Org, config.VarStatusGitHubTeam)
		}
		return people.IsTeamMember(ctx, inst.ID, inst.Account.Login, team.Slug, who)
	}
	// One installation that cannot be asked does not keep out someone whom
	// another one lets in.
	var errs []error
	for _, inst := range insts {
		may := inst.Account.ID == acct.ID
		if isOrganization(inst) {
			may, err = people.IsMember(ctx, inst.ID, inst.Account.Login, who)
			errs = append(errs, err)
		}
		if may {
			return true, nil
		}
	}
	return false, errors.Join(errs...)
}

// installationOn finds the installation on the account called login.
func installationOn(insts []githubapp.Installation, login string) (githubapp.Installation, bool) {
	for _, inst := range insts {
		if strings.EqualFold(inst.Account.Login, login) {
			return inst, true
		}
	}
	return githubapp.Installation{}, false
}

// isOrganization reports whether an installation is on an organisation, rather
// than on a personal account.
func isOrganization(inst githubapp.Installation) bool { return inst.Account.Type == "Organization" }

// signInOAuth is GitHub's OAuth flow as the sign-in takes it.
type signInOAuth struct{ *githubapp.OAuth }

func (o signInOAuth) Exchange(ctx context.Context, code string) (signin.Account, error) {
	acct, err := o.OAuth.Exchange(ctx, code)
	return signin.Account{ID: acct.ID, Login: acct.Login, Type: acct.Type}, err
}

// isHTTPS reports whether PullCue is served at an HTTPS address, so that its
// cookies need never go over plain HTTP.
func isHTTPS(baseURL string) bool {
	u, err := url.Parse(baseURL)
	return err == nil && u.Scheme == "https"
}

// isLoopback reports whether only the same machine or pod can reach addr.
func isLoopback(addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	return ok && tcp.IP.IsLoopback()
}
