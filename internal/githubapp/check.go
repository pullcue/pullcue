// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// AppCheck is what GitHub says about the app's credentials and registration,
// as Check found it. Its errors never hold a credential.
type AppCheck struct {
	// AppID is the ID of the app that was checked, whatever GitHub said.
	AppID int64
	// Err is why the registration could not be read: GitHub refused the
	// credentials (see Refused), or could not be asked. It is nil when GitHub
	// accepted them.
	Err error
	// Registration is the app as GitHub has it registered. It is set only
	// when GitHub accepted the credentials.
	Registration Registration
	// Differences are the ways the registration falls short of the spec, in
	// a stable order.
	Differences []string
	// Excess are the permissions the app has beyond the spec, as Spec.Excess
	// gives them.
	Excess []string
	// Public is whether anyone on GitHub can install the app, which is
	// never right (see Registration.PublicWarning). PublicErr is why that
	// could not be found out.
	Public    bool
	PublicErr error
	// Installations are the app's installations that PullCue serves. Ignored
	// are those it does not, since they are on other accounts than the app's
	// owner (see Registration.Serves): nothing is read from them.
	// InstallationsErr is why they could not be listed.
	Installations    []InstallationCheck
	Ignored          []Installation
	InstallationsErr error
}

// InstallationCheck is one installation of the app, as Check found it.
type InstallationCheck struct {
	Installation
	// Repositories is how many repositories the installation covers. It is
	// not counted by CheckForAlerts, nor for a suspended installation, for
	// which GitHub gives no token. RepositoriesErr is why it could not be
	// counted.
	Repositories    int
	RepositoriesErr error
}

// Accepted reports whether GitHub accepted the app's ID and private key.
func (c AppCheck) Accepted() bool { return c.Err == nil }

// Refused reports whether GitHub refused the app's ID and private key, as
// opposed to not being reached or failing. GitHub answers 401 when the key
// is not the app's, and 404 when the app ID names no app (see NoSuchApp).
func (c AppCheck) Refused() bool { return IsUnauthorized(c.Err) || c.NoSuchApp() }

// NoSuchApp reports whether GitHub knows no app with this app ID: it was
// mistyped, or the app has been deleted.
func (c AppCheck) NoSuchApp() bool { return IsNotFound(c.Err) }

// countsAtOnce is how many installations Check counts at the same time. An
// app installed on dozens of organisations, as an enterprise's app may be,
// is then counted within a few seconds, and GitHub is never sent more than
// a handful of requests at once.
const countsAtOnce = 8

// Check reads the app's registration and compares it with spec. Then it
// finds out whether the app is public and, at the same time, lists the
// installations and counts the repositories of each one PullCue serves,
// several at a time. It stops after the registration if GitHub does not
// accept the app's credentials. Any other failure is kept in the value, and
// the rest is still checked.
func (a *App) Check(ctx context.Context, spec Spec) AppCheck { return a.check(ctx, spec, true, false) }

// CheckForPage is Check for the status page. If fresh is set, it asks
// GitHub whether the app is public without the answer that it is private
// from the last privateFor. That is for while the alert that the app is
// public is open: another copy of PullCue may have raised it since.
func (a *App) CheckForPage(ctx context.Context, spec Spec, fresh bool) AppCheck {
	return a.check(ctx, spec, true, fresh)
}

// CheckForAlerts is Check for the check for alerts. It does not count, so it
// makes no call for each installation, and only one more for every 100
// there are, to list them. It asks GitHub whether the app is public each
// time, so that a public app is told of at the next check, and an old answer
// that it is private never clears an alert another copy of PullCue raised.
func (a *App) CheckForAlerts(ctx context.Context, spec Spec) AppCheck {
	return a.check(ctx, spec, false, true)
}

// check is Check, which counts if count is set, and asks whether the app is
// public without a kept answer if fresh is set.
func (a *App) check(ctx context.Context, spec Spec, count, fresh bool) AppCheck {
	c := a.compareRegistration(ctx, spec)
	if c.Err != nil {
		return c
	}
	var wg sync.WaitGroup
	var public bool
	var publicErr error
	wg.Go(func() { public, publicErr = a.public(ctx, c.Registration, fresh) })
	a.checkInstallations(ctx, &c, count)
	wg.Wait()
	c.Public, c.PublicErr = public, publicErr
	return c
}

// checkInstallations is the part of Check about the installations. It counts
// their repositories if count is set. It sets nothing else of c.
func (a *App) checkInstallations(ctx context.Context, c *AppCheck, count bool) {
	all, err := a.Installations(ctx)
	if err != nil {
		c.InstallationsErr = err
		return
	}
	var insts []Installation
	for _, inst := range all {
		if c.Registration.Serves(inst.Account.ID) {
			insts = append(insts, inst)
		} else {
			c.Ignored = append(c.Ignored, inst)
		}
	}
	c.Installations = make([]InstallationCheck, len(insts))
	for n, inst := range insts {
		c.Installations[n].Installation = inst
	}
	if !count {
		return
	}
	eachActive(insts, func(n int, inst Installation) {
		ic := &c.Installations[n]
		ic.Repositories, ic.RepositoriesErr = a.Client(inst.ID).RepositoryCount(ctx)
	})
}

// eachActive calls do with each installation that is not suspended, and its
// place in insts, countsAtOnce at a time, and returns once every call has.
// GitHub gives a suspended installation no token, so nothing can be read as
// it.
func eachActive(insts []Installation, do func(n int, inst Installation)) {
	slots := make(chan struct{}, countsAtOnce)
	var wg sync.WaitGroup
	for n, inst := range insts {
		if inst.Suspended() {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			do(n, inst)
		})
	}
	wg.Wait()
}

// InstallationRepositories is one installation of the app with the start of
// its list of repositories, as InstalledRepositories found it.
type InstallationRepositories struct {
	Installation
	// Names are the full names of the first repositories the installation
	// covers, at most 100, in GitHub's order, and Total how many it covers
	// in all. They are not read for a suspended installation. Err is why
	// they could not be read.
	Names []string
	Total int
	Err   error
}

// InstalledRepositories lists the app's installations that PullCue serves and
// reads the start of each one's list of repositories, several at a time. A
// failure to read one installation's list is kept in its value, and the rest
// are still read. ignored are the installations PullCue does not serve.
func (a *App) InstalledRepositories(ctx context.Context) (found []InstallationRepositories, ignored []Installation, err error) {
	all, err := a.Installations(ctx)
	if err != nil {
		return nil, nil, err
	}
	var insts []Installation
	for _, inst := range all {
		ok, err := a.Serves(ctx, inst.Account.ID)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			insts = append(insts, inst)
		} else {
			ignored = append(ignored, inst)
		}
	}
	found = make([]InstallationRepositories, len(insts))
	for n, inst := range insts {
		found[n].Installation = inst
	}
	eachActive(insts, func(n int, inst Installation) {
		ir := &found[n]
		ir.Names, ir.Total, ir.Err = a.Client(inst.ID).FirstRepositories(ctx)
	})
	return found, ignored, nil
}

// CheckRegistration is the first part of Check: it reads the app's
// registration, compares it with spec, and finds out whether the app is
// public, with two calls. It leaves the installations out.
func (a *App) CheckRegistration(ctx context.Context, spec Spec) AppCheck {
	c := a.compareRegistration(ctx, spec)
	if c.Err == nil {
		c.Public, c.PublicErr = a.public(ctx, c.Registration, false)
	}
	return c
}

// compareRegistration reads the app's registration and compares it with
// spec.
func (a *App) compareRegistration(ctx context.Context, spec Spec) AppCheck {
	c := AppCheck{AppID: a.id}
	c.Registration, c.Err = a.Registration(ctx)
	if c.Err != nil {
		c.Registration = Registration{}
		return c
	}
	c.Differences = spec.Diff(c.Registration)
	c.Excess = spec.Excess(c.Registration)
	return c
}

// RepositoryCount returns how many repositories the installation covers,
// from one short page of the list.
func (c *Client) RepositoryCount(ctx context.Context) (int, error) {
	var page struct {
		TotalCount int `json:"total_count"`
	}
	if _, err := c.call(ctx, "list_repositories", http.MethodGet, "/installation/repositories?per_page=1", nil, &page); err != nil {
		return 0, err
	}
	return page.TotalCount, nil
}

// FirstRepositories returns the full names of the first repositories the
// installation covers, as many as one page holds, which is 100, and how
// many it covers in all, from one call.
func (c *Client) FirstRepositories(ctx context.Context) (names []string, total int, err error) {
	var page struct {
		TotalCount   int          `json:"total_count"`
		Repositories []Repository `json:"repositories"`
	}
	path := "/installation/repositories?per_page=" + strconv.Itoa(perPage)
	if _, err := c.call(ctx, "list_repositories", http.MethodGet, path, nil, &page); err != nil {
		return nil, 0, err
	}
	names = make([]string, 0, len(page.Repositories))
	for _, r := range page.Repositories {
		names = append(names, r.FullName)
	}
	return names, page.TotalCount, nil
}

// SettingsURL is the installation's own page on GitHub, under web, where
// the account's owner changes which repositories it covers, or "" when the
// account is of no kind that has one.
func (i Installation) SettingsURL(web string) string {
	web = strings.TrimRight(web, "/")
	page := "/settings/installations/" + strconv.FormatInt(i.ID, 10)
	switch i.Account.Type {
	case "Organization":
		if i.Account.Login == "" {
			return ""
		}
		return web + "/organizations/" + url.PathEscape(i.Account.Login) + page
	case "User":
		return web + page
	}
	return ""
}
