package githubapp

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// publicTimeout bounds the call that finds out whether the app is public.
// It is short, because the answer is worth less than what waits for it: the
// startup check and the status page.
const publicTimeout = 3 * time.Second

// ownedByAccount reports whether an organization or a personal account owns
// the app. Otherwise an enterprise does, whose owner GitHub gives no type.
func (r Registration) ownedByAccount() bool {
	return r.Owner.Type == "Organization" || r.Owner.Type == "User"
}

// Serves reports whether PullCue serves an installation of the app on the
// account with the given ID. An app owned by an organization or a personal
// account is for that account alone. GitHub enforces that while the app is
// private, but a public app can be installed by anyone, and what comes from
// anyone else's installation is ignored. An enterprise's app can be
// installed only on that enterprise's organizations, so GitHub's limit is
// enough.
func (r Registration) Serves(account int64) bool {
	return !r.ownedByAccount() || account == r.Owner.ID
}

// Serves is Registration.Serves for the app as it was last read. The
// registration is read at startup. If that failed, it is read here, and an
// error means that GitHub could not say who owns the app.
func (a *App) Serves(ctx context.Context, account int64) (bool, error) {
	a.mu.Lock()
	reg := a.registration
	a.mu.Unlock()
	if reg == nil {
		r, err := a.Registration(ctx)
		if err != nil {
			return false, err
		}
		reg = &r
	}
	return reg.Serves(account), nil
}

// public reports whether the app is public, so that anyone can install it.
// The registration does not say, so it is found out by asking for the app
// without credentials: GitHub then shows a public app, and answers 404 for a
// private one. An enterprise's app is not asked about, since it cannot be
// installed outside the enterprise.
func (a *App) public(ctx context.Context, reg Registration) (bool, error) {
	if !reg.ownedByAccount() || reg.Slug == "" {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, publicTimeout)
	defer cancel()
	var seen Registration
	_, err := a.do(ctx, http.MethodGet, a.api+"/apps/"+url.PathEscape(reg.Slug), "", nil, &seen)
	if IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return seen.ID == reg.ID, nil
}

// PublicWarning is what to tell whoever runs PullCue when the app is public,
// as sentences for the log and the pages. web is GitHub's web address.
func (r Registration) PublicWarning(web string) []string {
	// On GitHub Enterprise Server, a public app is open to that server.
	place := "GitHub"
	if u, err := url.Parse(web); err == nil && u.Host != "" && u.Host != "github.com" {
		place = u.Host
	}
	return []string{
		"DANGER: this GitHub App is public, so anyone on " + place + " can install it. This is a very bad idea. Make it private now.",
		"Everyone who installs it sends their webhooks to this PullCue, and the app's private key gives whoever holds it access to their " +
			"pull requests, checks and members. PullCue ignores their installations, but it cannot stop them from installing the app.",
		"To fix it, open the app's settings on GitHub, " + r.settingsURL(web) + ", choose Advanced, and under \"Danger zone\" click Make private. " +
			"GitHub refuses while another account has the app installed. What to do then is in https://pullcue.dev/docs/installation/troubleshooting/.",
	}
}

// settingsURL is the settings page, under web, of an app that an
// organization or a personal account owns.
func (r Registration) settingsURL(web string) string {
	web = strings.TrimRight(web, "/")
	if r.Owner.Type == "Organization" {
		web += "/organizations/" + url.PathEscape(r.Owner.Login)
	}
	return web + "/settings/apps/" + url.PathEscape(r.Slug)
}
