// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/setup"
)

// Anyone can open the page at /github/installed with any number, so what it reads
// is limited. Past a limit it is the usual page.
const (
	// installedReads is how many times a minute it reads the store, which may
	// cost money.
	installedReads = 60
	// installedChecks is how many times a minute it asks GitHub about an
	// installation. GitHub limits the calls PullCue can make.
	installedChecks = 10
)

// perMinute allows something a number of times a minute.
type perMinute struct {
	mu    sync.Mutex
	since time.Time
	used  int
}

// allow reports whether it may be done once more, at now.
func (p *perMinute) allow(now time.Time, limit int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if now.Sub(p.since) >= time.Minute {
		p.since, p.used = now, 0
	}
	if p.used >= limit {
		return false
	}
	p.used++
	return true
}

// installed serves the address GitHub sends people to once they have installed the
// app, in normal mode. If the app was installed on an account that does not own
// it, the page says that PullCue uninstalls itself, and PullCue does so if the
// webhook has not led to it already. Otherwise it is the usual page.
//
// Anyone can open the page with any installation_id. It leads to nothing that
// PullCue would not do by itself within minutes, and the page never shows it.
func (a *App) installed(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.URL.Query().Get("installation_id"), 10, 64)
	if err != nil || id <= 0 {
		setup.InstalledPage(w, r)
		return
	}
	account := a.uninstalledFrom(r, id)
	if account == "" {
		setup.InstalledPage(w, r)
		return
	}
	// If nothing has read who owns the app, the page does not say.
	owner, _ := a.GitHub.Owner()
	setup.UninstalledPage(w, account, owner.Login)
}

// uninstalledFrom is the name of the account an installation is or was on, if
// that account does not own the app, and otherwise "".
func (a *App) uninstalledFrom(r *http.Request, id int64) string {
	ctx := r.Context()
	if !a.installedReads.allow(a.now(), installedReads) {
		return ""
	}
	recorded := func() string {
		u, _, err := a.Records.Uninstalled(ctx, records.InstallationID(id))
		if err != nil {
			a.uninstall.log.Warn("could not read whether the GitHub App was uninstalled", "installation", id, "err", err)
		}
		return u.Login
	}
	if account := recorded(); account != "" {
		return account
	}
	if !a.installedAsks.allow(a.now(), installedChecks) {
		return ""
	}
	inst, o, err := a.uninstall.remove(ctx, id)
	if err != nil {
		a.uninstall.log.Warn("could not check or remove an installation for the page after installing", "installation", id, "err", err)
	}
	switch o {
	case foreign:
		return inst.Account.Name()
	case nothing:
		// The webhook may have led to its removal since the record was looked for.
		return recorded()
	}
	return ""
}
