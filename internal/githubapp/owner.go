// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// publicTimeout bounds the call that finds out whether the app is public.
// It is short, because the answer is worth less than what waits for it: the
// startup check, the status page and the setup pages.
const publicTimeout = 3 * time.Second

// privateFor is how long GitHub's answer that the app is private is used
// before it is asked again. GitHub allows 60 calls an hour without
// credentials from one IP address, shared with every other program behind
// it, and the question is asked at each view of the status page. The check
// for alerts asks every time, whatever the last answer. A public app is
// asked about every time, so that its warning goes as soon as it is made
// private, and an answer that it is public stands while GitHub refuses for
// its rate limit.
const privateFor = 15 * time.Minute

// publicAnswer is what GitHub last said about whether the app with this ID
// and slug is public, and when.
type publicAnswer struct {
	id     int64
	slug   string
	public bool
	at     time.Time
}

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

// OneOwner returns the account that owns the app, and one is true, if the app is
// for that account alone. For an enterprise's app one is false. Installations are
// removed because of this answer, so an account that GitHub does not name fully is
// an error.
func (r Registration) OneOwner() (owner Account, one bool, err error) {
	o := r.Owner
	switch {
	case !r.ownedByAccount():
		return o, false, nil
	case o.ID != 0 && o.Login != "" && o.Slug == "":
		return o, true, nil
	}
	return Account{}, false, fmt.Errorf("GitHub does not say clearly who owns the GitHub App: type %q, login %q, slug %q, ID %d", o.Type, o.Login, o.Slug, o.ID)
}

// Owner returns the owner of the app as it was last read, or false if it has not
// been read.
func (a *App) Owner() (Account, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.registration == nil {
		return Account{}, false
	}
	return a.registration.Owner, true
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
// private one. An answer that the app is private is used for privateFor,
// unless fresh is set. When GitHub refuses for its rate limit, its last
// answer that the app is public stands, and one that it is private does
// not: another copy of PullCue may have seen the app public since. An
// enterprise's app is not asked about, since it cannot be installed outside
// the enterprise.
func (a *App) public(ctx context.Context, reg Registration, fresh bool) (bool, error) {
	if !reg.ownedByAccount() || reg.Slug == "" {
		return false, nil
	}
	a.mu.Lock()
	last := a.publicSeen
	a.mu.Unlock()
	if last != nil && (last.id != reg.ID || last.slug != reg.Slug) {
		last = nil
	}
	if !fresh && last != nil && !last.public && a.now().Sub(last.at) < privateFor {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, publicTimeout)
	defer cancel()
	var seen Registration
	_, err := a.do(ctx, "get_public_app", http.MethodGet, a.api+"/apps/"+url.PathEscape(reg.Slug), credentials{}, nil, &seen)
	switch {
	case IsNotFound(err):
	case IsRateLimited(err) && last != nil && last.public:
		return true, nil
	case err != nil:
		return false, err
	}
	public := err == nil && seen.ID == reg.ID
	a.mu.Lock()
	a.publicSeen = &publicAnswer{id: reg.ID, slug: reg.Slug, public: public, at: a.now()}
	a.mu.Unlock()
	return public, nil
}

// PublicWarning is what to tell whoever runs PullCue when the app is public,
// in parts, each a sentence or more.
type PublicWarning struct {
	// Danger says what is wrong, and Why what it leads to.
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
		Danger: "The GitHub App " + name + " is public, so anyone on " + place + " can install it. It has no need to be public, and should be private.",
		Why: "PullCue works only for the account that owns the GitHub App. " +
			"If another account installs it, PullCue uninstalls itself from there, except while it is in setup mode.",
		Fix: "To make it private, open the GitHub App's settings on GitHub, choose Advanced, and under \"Danger zone\" click Make private. " +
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
