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
// startup check, the status page and the setup pages.
const publicTimeout = 3 * time.Second

// ownedByAccount reports whether an organisation or a personal account owns
// the app. Otherwise an enterprise does, whose owner GitHub gives no type.
func (r Registration) ownedByAccount() bool {
	return r.Owner.Type == "Organization" || r.Owner.Type == "User"
}

// Serves reports whether PullCue serves an installation of the app on the
// account with the given ID. An app owned by an organisation or a personal
// account is for that account alone. GitHub enforces that while the app is
// private, but a public app can be installed by anyone, and what comes from
// anyone else's installation is ignored. An enterprise's app can be
// installed only on that enterprise's organisations, so GitHub's limit is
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
// in parts, each a sentence or more.
type PublicWarning struct {
	// Danger says what is wrong and what to do, and Why what it leads to.
	Danger string
	Why    string
	// Fix says how to make the app private, from its settings on GitHub,
	// which are at SettingsURL.
	Fix         string
	SettingsURL string
}

// troubleshooting is the install guide's page that says what to do when
// GitHub refuses to make the app private.
const troubleshooting = "https://pullcue.dev/docs/installation/troubleshooting/"

// Lines is the whole warning for the log and the status page, which have no
// links: the addresses are written out.
func (p PublicWarning) Lines() []string {
	return []string{p.Danger, p.Why, p.Fix + " The settings are at " + p.SettingsURL + " and what to do if GitHub refuses is at " + troubleshooting + "."}
}

// PublicWarning returns the warning that the app is public. web is GitHub's
// web address.
func (r Registration) PublicWarning(web string) PublicWarning {
	// On GitHub Enterprise Server, a public app is open to that server.
	place := "GitHub"
	if u, err := url.Parse(web); err == nil && u.Host != "" && u.Host != "github.com" {
		place = u.Host
	}
	name := r.Name
	if name == "" {
		name = r.Slug
	}
	return PublicWarning{
		Danger: "DANGER: the GitHub App " + name + " is public, so anyone on " + place + " can install it. This is a very bad idea. Make it private now.",
		Why: "Everyone who installs it sends their webhooks to this PullCue, and the GitHub App's private key gives whoever holds it access to their " +
			"pull requests, checks and members. PullCue ignores their installations, but it cannot stop them from installing the GitHub App.",
		Fix: "To fix it, open the GitHub App's settings on GitHub, choose Advanced, and under \"Danger zone\" click Make private. " +
			"GitHub refuses while another account has the GitHub App installed.",
		SettingsURL: r.Owner.AppSettingsURL(web, r.Slug),
	}
}

// AppSettingsURL is the settings page, under web, of the app named by slug
// that the account owns, or "" when the two do not say where it is.
func (a Account) AppSettingsURL(web, slug string) string {
	if slug == "" {
		return ""
	}
	web = strings.TrimRight(web, "/")
	page := "/settings/apps/" + url.PathEscape(slug)
	switch {
	case a.Type == "Organization" && a.Login != "":
		return web + "/organizations/" + url.PathEscape(a.Login) + page
	case a.Type == "User":
		return web + page
	case a.Type == "" && a.Login == "" && a.Slug != "":
		return web + "/enterprises/" + url.PathEscape(a.Slug) + page
	}
	return ""
}
