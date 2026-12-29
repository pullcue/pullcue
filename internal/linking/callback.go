// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package linking

import (
	"context"
	"embed"
	"errors"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/signed"
)

//go:embed pages/*.html
var pageFS embed.FS

var pageTemplates = template.Must(template.ParseFS(pageFS, "pages/*.html"))

// page is what one page shows. Confirm, if set, is the signed value the
// confirmation form posts. Warning, if set, stands out and comes before the
// form.
type page struct {
	Title   string
	Lines   []string
	Warning string
	Confirm string
}

// startPage is what the page before GitHub's shows: what GitHub says that
// authorising allows, and the address of GitHub's page.
type startPage struct {
	Title    string
	Allows   []allowed
	NotFound string
	Warning  string
	GitHub   string
}

// allowed is one line of GitHub's page, in GitHub's words, and what it means for
// PullCue.
type allowed struct{ Says, Means string }

// forwardedWarning is for someone who was sent a link that another person asked
// for: using it would tie their GitHub account to that person's chat account.
const forwardedWarning = "Close this page unless you ran /pullcue connect or pressed the Connect GitHub button."

// maxFormBody bounds the confirmation form's body.
const maxFormBody = 16 << 10

// confirmTimeout bounds the work after a confirmation is posted: the claim,
// the link, the wrong-account check and the DM.
const confirmTimeout = time.Minute

// The pages for each way linking can fail.
var (
	pageInvalid = page{
		Title: "This link is not valid",
		Lines: []string{"Nothing was linked. Run /pullcue connect again to get a new link."},
	}
	pageExpired = page{
		Title: "This link has expired or was already used",
		Lines: []string{"Nothing was changed. Run /pullcue connect again to get a new link."},
	}
	pageDenied = page{
		Title: "GitHub did not authorise PullCue",
		Lines: []string{"Nothing was linked. To try again, run /pullcue connect and approve PullCue on GitHub."},
	}
	pageBot = page{
		Title: "Bot accounts cannot be linked",
		Lines: []string{"Nothing was linked. Sign in to GitHub as a person, then run /pullcue connect again."},
	}
	pageGitHubFailed = page{
		Title: "PullCue could not confirm your GitHub account",
		Lines: []string{"Nothing was linked. Run /pullcue connect again to get a new link."},
	}
	pageFailed = page{
		Title: "Something went wrong",
		Lines: []string{"PullCue could not finish linking. Run /pullcue connect again to get a new link."},
	}
)

// Connect serves both visits a browser makes while linking. The link from the
// chat platform carries only the state, and gets the page before GitHub's. GitHub
// comes back with a code or an error as well.
func (l *Linker) Connect(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	switch {
	case q.Get("error") != "":
		l.notLinked(w, "authorize", "PullCue was not authorised on GitHub", http.StatusBadRequest, pageDenied)
	case q.Get("code") == "":
		l.start(w, r)
	default:
		l.authorized(w, r)
	}
}

// start shows what GitHub is about to ask, with the link to GitHub's page. It
// writes nothing, so opening the page does not use up the link.
func (l *Linker) start(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	st, ok := l.unused(w, r, "start", state)
	if !ok {
		return
	}
	l.log.Debug("page before GitHub's shown for linking", "chat_user", st.User.ID)
	behalf := "PullCue does not use this."
	if l.ReadOnly {
		behalf = "PullCue only has read access, and so cannot perform any actions on your behalf."
	}
	l.render(w, http.StatusOK, "start.html", startPage{
		Title: "Connect your GitHub account to PullCue",
		Allows: []allowed{
			{"Verify your GitHub identity", "PullCue reads your account's name and ID, so that it knows which pull requests are yours."},
			{"Know which resources you can access", "PullCue looks up what repositories both you and PullCue can open."},
			{"Act on your behalf", behalf},
		},
		NotFound: NotFoundHint,
		Warning:  forwardedWarning,
		GitHub:   l.oauth.AuthorizeURL(state),
	})
}

// unused checks a state and that no link has been made with it. If it will not
// do, unused shows the page that says so and returns false.
func (l *Linker) unused(w http.ResponseWriter, r *http.Request, step, state string) (stateValue, bool) {
	var st stateValue
	if p, reason := l.verify(KindState, state, &st); p != nil {
		l.notLinked(w, step, reason, http.StatusBadRequest, *p)
		return st, false
	}
	used, err := l.db.LinkStateClaimed(r.Context(), st.ID)
	if err != nil {
		l.failed(w, step, "could not read whether the link was used", http.StatusInternalServerError, pageFailed, err, "chat_user", st.User.ID)
		return st, false
	}
	if used {
		l.notLinked(w, step, reasonUsed, http.StatusBadRequest, pageExpired, "chat_user", st.User.ID)
		return st, false
	}
	return st, true
}

// authorized serves GitHub's redirect after the user authorises: it checks the
// state, exchanges the code for the GitHub account, and shows the
// confirmation page. It writes nothing.
func (l *Linker) authorized(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	st, ok := l.unused(w, r, "authorize", q.Get("state"))
	if !ok {
		return
	}
	acct, err := l.oauth.Exchange(ctx, q.Get("code"))
	if errors.Is(err, githubapp.ErrCodeRefused) {
		l.notLinked(w, "authorize", "GitHub's answer is old or was used already", http.StatusBadGateway, pageGitHubFailed, "chat_user", st.User.ID)
		return
	}
	if err != nil {
		l.failed(w, "authorize", "could not ask GitHub who it is", http.StatusBadGateway, pageGitHubFailed, err, "chat_user", st.User.ID)
		return
	}
	if acct.Type == "Bot" {
		l.notLinked(w, "authorize", "the GitHub account is a bot", http.StatusBadRequest, pageBot, "chat_user", st.User.ID, "github_login", acct.Login)
		return
	}
	// If the platform cannot be asked, the page could not say what is being
	// linked, so it is not shown.
	handle, err := l.dir.Handle(ctx, st.User)
	if err != nil {
		l.failed(w, "authorize", "could not read the chat user's handle", http.StatusBadGateway, pageFailed, err, "chat_user", st.User.ID)
		return
	}
	v := confirmValue{User: st.User, GitHub: records.GitHubUserID(acct.ID), Login: acct.Login, StateID: st.ID, Expires: st.Expires}
	token, err := l.signer.Sign(KindConfirm, v, time.Unix(st.Expires, 0))
	if err != nil {
		l.failed(w, "authorize", "could not sign the confirmation", http.StatusInternalServerError, pageFailed, err, "chat_user", st.User.ID)
		return
	}
	l.log.Debug("confirmation page shown for linking", "chat_user", st.User.ID, "github_login", acct.Login)
	p := l.confirmPage(handle, acct.Login)
	p.Confirm = token
	l.render(w, http.StatusOK, "page.html", p)
}

// confirmPage is the confirmation page without its form. Whoever opens a link
// another person made sees it too, so it names the chat user by their handle
// and not by the name they show, which they could set to the reader's.
func (l *Linker) confirmPage(handle, login string) page {
	_, host, _ := strings.Cut(l.githubWeb, "://")
	from, to := "your "+l.platform+" account ("+handle+")", "GitHub account "+host+"/"+login
	return page{
		Title:   "Link " + from + " to the " + to + "?",
		Lines:   []string{"This links " + from + " to " + to + " so PullCue can send you notifications about pull requests and review requests."},
		Warning: forwardedWarning,
	}
}

// Confirm serves the confirmation form: it checks the posted value, claims
// the state so it cannot be used again, writes the link and DMs the user.
func (l *Linker) Confirm(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBody)
	if err := r.ParseForm(); err != nil {
		l.notLinked(w, "confirm", reasonInvalid, http.StatusBadRequest, pageInvalid)
		return
	}
	var v confirmValue
	if p, reason := l.verify(KindConfirm, r.PostForm.Get("confirm"), &v); p != nil {
		l.notLinked(w, "confirm", reason, http.StatusBadRequest, *p)
		return
	}
	// Once the state is claimed it cannot be used again, so the rest runs to
	// the end even if the browser goes away: otherwise the check and the DM
	// would be cut short and the user left with no word of the link.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), confirmTimeout)
	defer cancel()
	claimed, err := l.db.ClaimLinkState(ctx, v.StateID, time.Unix(v.Expires, 0))
	if err != nil {
		l.failed(w, "confirm", "could not record that the link is used", http.StatusInternalServerError, pageFailed, err, "chat_user", v.User.ID, "github_login", v.Login)
		return
	}
	if !claimed {
		l.notLinked(w, "confirm", reasonUsed, http.StatusBadRequest, pageExpired, "chat_user", v.User.ID, "github_login", v.Login)
		return
	}
	if err := l.confirm(ctx, v); err != nil {
		l.failed(w, "confirm", "could not finish linking", http.StatusInternalServerError, pageFailed, err, "chat_user", v.User.ID, "github_login", v.Login)
		return
	}
	l.log.Info("GitHub account linked", "chat_user", v.User.ID, "github_login", v.Login)
	l.render(w, http.StatusOK, "page.html", page{
		Title: "GitHub @" + v.Login + " is linked",
		Lines: []string{"PullCue has sent you a message to confirm. You can close this page."},
	})
}

// verify checks a signed value of the given kind and decodes it into v. On
// failure it returns the page to show and the reason to log.
func (l *Linker) verify(kind signed.Kind, token string, v any) (p *page, reason string) {
	if token == "" {
		return &pageInvalid, "the address is incomplete"
	}
	err := l.signer.Verify(kind, token, l.now(), v)
	switch {
	case err == nil:
		return nil, ""
	case errors.Is(err, signed.ErrExpired):
		return &pageExpired, "the link has expired"
	default:
		return &pageInvalid, reasonInvalid
	}
}

// The reasons that more than one step logs for not linking an account.
const (
	reasonInvalid = "the link is not valid"
	reasonUsed    = "the link was used already"
)

// notLinked logs a request that ended without linking, because of what the person
// or their browser did, and shows its page. Anyone can send such a request, so it
// is no warning. about are fields that name the person.
func (l *Linker) notLinked(w http.ResponseWriter, step, reason string, status int, p page, about ...any) {
	l.log.Info(notLinkedLine, append([]any{"step", step, "reason", reason, "status", status}, about...)...)
	l.render(w, status, "page.html", p)
}

// failed is notLinked for a request that ended because something failed. What the
// browser cuts short, as when the person closes the page, is no failure.
func (l *Linker) failed(w http.ResponseWriter, step, reason string, status int, p page, err error, about ...any) {
	if errors.Is(err, context.Canceled) {
		l.notLinked(w, step, "the browser went away before PullCue had finished", status, p, about...)
		return
	}
	l.log.Error(notLinkedLine, append(append([]any{"step", step, "reason", reason, "status", status}, about...), "err", err)...)
	l.render(w, status, "page.html", p)
}

const notLinkedLine = "GitHub account not linked"

// render writes a page from the template called name, with headers that keep it
// out of caches and referrers, and allow nothing but its own style and a form
// posting to the same origin.
func (l *Linker) render(w http.ResponseWriter, status int, name string, p any) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(status)
	if err := pageTemplates.ExecuteTemplate(w, name, p); err != nil {
		l.log.Warn("could not write a linking page", "err", err)
	}
}
