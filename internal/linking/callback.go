package linking

import (
	"context"
	"embed"
	"errors"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/signed"
)

//go:embed pages/page.html
var pageFS embed.FS

var pageTemplate = template.Must(template.ParseFS(pageFS, "pages/page.html"))

// page is what one page shows. Confirm, if set, is the signed value the
// confirmation form posts. Warning, if set, stands out and comes before the
// form.
type page struct {
	Title   string
	Lines   []string
	Warning string
	Confirm string
}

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

// Callback serves GitHub's redirect after the user authorises: it checks the
// state, exchanges the code for the GitHub account, and shows the
// confirmation page. It writes nothing.
func (l *Linker) Callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	if q.Get("error") != "" {
		l.result(w, "authorize", "denied", http.StatusBadRequest, pageDenied)
		return
	}
	var st stateValue
	if p, status, outcome := l.verify(KindState, q.Get("state"), &st); p != nil {
		l.result(w, "authorize", outcome, status, *p)
		return
	}
	used, err := l.db.LinkStateClaimed(ctx, st.ID)
	if err != nil {
		l.log.Warn("could not read the linking state", "err", err)
		l.result(w, "authorize", "failed", http.StatusInternalServerError, pageFailed)
		return
	}
	if used {
		l.result(w, "authorize", "used", http.StatusBadRequest, pageExpired)
		return
	}
	acct, err := l.oauth.Exchange(ctx, q.Get("code"))
	if err != nil {
		l.log.Warn("could not exchange GitHub's code for the user", "chat_user", st.User.ID, "err", err)
		l.result(w, "authorize", "exchange failed", http.StatusBadGateway, pageGitHubFailed)
		return
	}
	if acct.Type == "Bot" {
		l.result(w, "authorize", "bot", http.StatusBadRequest, pageBot)
		return
	}
	// If the platform cannot be asked, the page could not say what is being
	// linked, so it is not shown.
	handle, err := l.dir.Handle(ctx, st.User)
	if err != nil {
		l.log.Warn("could not read the chat user's handle", "chat_user", st.User.ID, "err", err)
		l.result(w, "authorize", "failed", http.StatusBadGateway, pageFailed)
		return
	}
	v := confirmValue{User: st.User, GitHub: records.GitHubUserID(acct.ID), Login: acct.Login, StateID: st.ID, Expires: st.Expires}
	token, err := l.signer.Sign(KindConfirm, v, time.Unix(st.Expires, 0))
	if err != nil {
		l.log.Warn("could not sign the confirmation", "err", err)
		l.result(w, "authorize", "failed", http.StatusInternalServerError, pageFailed)
		return
	}
	l.log.Info("linking callback", "step", "authorize", "outcome", "confirm", "chat_user", st.User.ID, "github_login", acct.Login)
	p := l.confirmPage(handle, acct.Login)
	p.Confirm = token
	l.render(w, http.StatusOK, p)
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
		Warning: "Close this page unless you asked for this link yourself in " + l.platform + ", with /pullcue connect or the Connect GitHub button.",
	}
}

// Confirm serves the confirmation form: it checks the posted value, claims
// the state so it cannot be used again, writes the link and DMs the user.
func (l *Linker) Confirm(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBody)
	if err := r.ParseForm(); err != nil {
		l.result(w, "confirm", "invalid", http.StatusBadRequest, pageInvalid)
		return
	}
	var v confirmValue
	if p, status, outcome := l.verify(KindConfirm, r.PostForm.Get("confirm"), &v); p != nil {
		l.result(w, "confirm", outcome, status, *p)
		return
	}
	// Once the state is claimed it cannot be used again, so the rest runs to
	// the end even if the browser goes away: otherwise the check and the DM
	// would be cut short and the user left with no word of the link.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), confirmTimeout)
	defer cancel()
	claimed, err := l.db.ClaimLinkState(ctx, v.StateID, time.Unix(v.Expires, 0))
	if err != nil {
		l.log.Warn("could not claim the linking state", "err", err)
		l.result(w, "confirm", "failed", http.StatusInternalServerError, pageFailed)
		return
	}
	if !claimed {
		l.result(w, "confirm", "used", http.StatusBadRequest, pageExpired)
		return
	}
	if err := l.confirm(ctx, v); err != nil {
		l.log.Warn("could not finish linking", "chat_user", v.User.ID, "github_login", v.Login, "err", err)
		l.result(w, "confirm", "failed", http.StatusInternalServerError, pageFailed)
		return
	}
	l.log.Info("linking callback", "step", "confirm", "outcome", "linked", "chat_user", v.User.ID, "github_login", v.Login)
	l.render(w, http.StatusOK, page{
		Title: "GitHub @" + v.Login + " is linked",
		Lines: []string{"PullCue has sent you a message to confirm. You can close this page."},
	})
}

// verify checks a signed value of the given kind and decodes it into v. On
// failure it returns the page to show, with its status and the outcome to
// log.
func (l *Linker) verify(kind signed.Kind, token string, v any) (p *page, status int, outcome string) {
	if token == "" {
		return &pageInvalid, http.StatusBadRequest, "missing"
	}
	err := l.signer.Verify(kind, token, l.now(), v)
	switch {
	case err == nil:
		return nil, 0, ""
	case errors.Is(err, signed.ErrExpired):
		return &pageExpired, http.StatusBadRequest, "expired"
	default:
		return &pageInvalid, http.StatusBadRequest, "invalid"
	}
}

// result logs a callback that ended without linking and shows its page.
func (l *Linker) result(w http.ResponseWriter, step, outcome string, status int, p page) {
	l.log.Info("linking callback", "step", step, "outcome", outcome, "status", status)
	l.render(w, status, p)
}

// render writes a page with headers that keep it out of caches and
// referrers, and allow nothing but its own style and a form posting to the
// same origin.
func (l *Linker) render(w http.ResponseWriter, status int, p page) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(status)
	if err := pageTemplate.Execute(w, p); err != nil {
		l.log.Warn("could not write a linking page", "err", err)
	}
}
