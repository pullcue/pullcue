// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package signin

import (
	"embed"
	"html/template"
	"net/http"
)

//go:embed page.html
var pageFS embed.FS

var pageTemplate = template.Must(template.ParseFS(pageFS, "page.html"))

// page is what one page shows. Link is nil on a page that leads nowhere.
type page struct {
	Title string
	Lines []string
	Link  *link
}

// link is a page's one link.
type link struct {
	Text string
	Path string
}

var tryAgain = &link{Text: "Try again", Path: pagePath}

// tryLater is what the pages say when GitHub could not be asked.
var tryLater = []string{"Try again in a moment. " + localPort}

// localPort is the way in that needs no sign-in.
const localPort = "If it keeps failing, whoever runs PullCue can open the status page on its local port, which needs no sign-in."

// The pages that are the same for everyone.
var (
	pageSignIn = page{
		Title: "PullCue status",
		Lines: []string{"Sign in with GitHub to see this page."},
		Link:  &link{Text: "Sign in with GitHub", Path: StartPath},
	}
	pageDenied = page{
		Title: "GitHub did not sign you in",
		Lines: []string{"Nothing was changed."},
		Link:  tryAgain,
	}
	pageExpired = page{
		Title: "This sign-in has expired, or was started in another browser",
		Lines: []string{"Nothing was changed."},
		Link:  tryAgain,
	}
	pageTooMany = page{
		Title: "Too many sign-ins in the last minute",
		Lines: []string{"Try again in a minute. " + localPort},
		Link:  tryAgain,
	}
	pageNotConfirmed = page{
		Title: "PullCue could not confirm your GitHub account",
		Lines: tryLater,
		Link:  tryAgain,
	}
	pageBot = page{
		Title: "Bot accounts cannot sign in",
		Lines: []string{"Sign in to GitHub as a person."},
		Link:  tryAgain,
	}
)

// pageMayNot tells login that it may not see the page. It has no link,
// because trying again gives the same answer.
func pageMayNot(login string) page {
	return page{
		Title: "@" + login + " may not see this page",
		Lines: []string{"It is for the people who look after this PullCue. If that is you, ask whoever runs it."},
	}
}

// pageNotChecked tells login that GitHub could not be asked about it.
func pageNotChecked(login string) page {
	return page{
		Title: "PullCue could not check whether @" + login + " may see this page",
		Lines: tryLater,
		Link:  tryAgain,
	}
}

// render writes a page with headers that keep it out of caches and
// referrers, and allow nothing but its own style.
func render(w http.ResponseWriter, status int, p page) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(status)
	_ = pageTemplate.Execute(w, p)
}

// redirect sends the browser to a URL. It has no body, unlike
// http.Redirect's, which would repeat the URL and with it the state.
func redirect(w http.ResponseWriter, url string) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Location", url)
	w.WriteHeader(http.StatusSeeOther)
}
