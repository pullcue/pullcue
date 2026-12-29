// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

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
	"sync"
	"time"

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

// Anyone can call the sign-in's callback over and over, without a GitHub account.
// These keep that, and people who sign in over and over, from using up the calls
// GitHub allows PullCue, which notifications need too.
const (
	// signInsPerMinute is how many sign-ins a minute may ask GitHub.
	signInsPerMinute = 30
	// viewersKept is how long what GitHub said of who may see the status page is
	// used.
	viewersKept = 5 * time.Minute
)

// viewers answers who may see the status page, and remembers what GitHub said
// for viewersKept. It is safe for concurrent use.
type viewers struct {
	gh   installations
	team config.StatusTeam
	now  func() time.Time
	log  *slog.Logger

	mu sync.Mutex
	// insts are the installations, as read at readAt.
	insts  []githubapp.Installation
	readAt time.Time
	// answers are whether an account may see the page, by its ID. They were
	// worked out from insts, and go when it is read again. signInsPerMinute keeps
	// them few.
	answers map[int64]bool
}

// maySee reports whether a GitHub account is among those who can sign in to see
// the status page. An error means that GitHub could not be asked, so that it is
// not known. That is not remembered.
func (v *viewers) maySee(ctx context.Context, acct signin.Account) (bool, error) {
	insts, readAt, err := v.installations(ctx)
	if err != nil {
		return false, err
	}
	v.mu.Lock()
	may, ok := v.answers[acct.ID]
	v.mu.Unlock()
	if ok {
		return may, nil
	}
	may, err = v.gh.maySeeStatus(ctx, v.log, v.team, insts, acct)
	if err != nil {
		return false, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	// Another sign-in may have read the installations again meanwhile.
	if v.readAt.Equal(readAt) {
		v.answers[acct.ID] = may
	}
	return may, nil
}

// installations are the installations PullCue serves, and when they were read.
// Once they are viewersKept old they are read again, and the answers that came
// from them are dropped.
func (v *viewers) installations(ctx context.Context) ([]githubapp.Installation, time.Time, error) {
	now := v.now()
	v.mu.Lock()
	insts, readAt := v.insts, v.readAt
	v.mu.Unlock()
	if now.Sub(readAt) < viewersKept {
		return insts, readAt, nil
	}
	insts, err := v.gh.Installations(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.insts, v.readAt, v.answers = insts, now, make(map[int64]bool)
	return insts, now, nil
}

// maySeeStatus asks GitHub what viewers.maySee answers, given the
// installations.
func (g installations) maySeeStatus(ctx context.Context, log *slog.Logger, team config.StatusTeam, insts []githubapp.Installation, acct signin.Account) (bool, error) {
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
			var err error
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
	if errors.Is(err, githubapp.ErrCodeRefused) {
		err = fmt.Errorf("%w: %w", signin.ErrCodeRefused, err)
	}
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
