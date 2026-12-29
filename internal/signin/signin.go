// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package signin puts Sign in with GitHub in front of PullCue's status page.
// It stores nothing: what it must remember of a sign-in is in two cookies and in
// the state GitHub sends back, so any copy of PullCue can serve any step.
package signin

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/pullcue/pullcue/internal/signed"
)

// StartPath is the path that Start serves.
const StartPath = pagePath + "/signin"

// The other paths the sign-in knows: the page it protects, and where GitHub
// sends the browser back. Each cookie is sent to one of them alone.
const (
	pagePath     = "/status"
	callbackPath = "/github/connect"
)

const (
	// sessionLength is how long signing in lasts.
	sessionLength = 12 * time.Hour
	// stateLength is how long someone has to sign in on GitHub.
	stateLength = 10 * time.Minute
)

// The cookies' names.
const (
	sessionCookie = "pullcue_status"
	stateCookie   = "pullcue_status_state"
)

// signerLabel separates the key the sign-in signs with from any other key
// derived from the same secret.
const signerLabel = "pullcue status sign-in v1"

// The kinds of value the sign-in signs. They differ so that a state, which
// anyone can get, cannot be used as a session.
const (
	kindState   signed.Kind = "status-state"
	kindSession signed.Kind = "status-session"
)

// NewSigner returns the signer a Gate is given. Its key is derived from the
// GitHub App's client secret, so a new secret signs everyone out.
func NewSigner(clientSecret string) (*signed.Signer, error) {
	return signed.NewSigner(clientSecret, signerLabel)
}

// Account is the GitHub account that signed in.
type Account struct {
	ID    int64
	Login string
	// Type is GitHub's word for the kind of account, such as "User" or
	// "Bot".
	Type string
}

// OAuth is what the sign-in needs of GitHub's OAuth flow.
type OAuth interface {
	// AuthorizeURL is GitHub's page where the user authorises the app. GitHub
	// sends state back unchanged.
	AuthorizeURL(state string) string
	// Exchange turns a code into the GitHub account that authorised. Its
	// error is logged, so it must not hold the code or a token.
	Exchange(ctx context.Context, code string) (Account, error)
}

// Gate lets people see the status page once they have signed in with GitHub.
// It is safe for concurrent use.
type Gate struct {
	oauth  OAuth
	signer *signed.Signer
	may    func(context.Context, Account) (bool, error)
	allow  func() bool
	secure bool
	now    func() time.Time
	log    *slog.Logger
}

// Deps is what a Gate is built from.
type Deps struct {
	OAuth  OAuth
	Signer *signed.Signer
	// May says whether an account may see the page. An error means that it
	// could not be found out, and why. The reason is logged and not shown.
	May func(context.Context, Account) (bool, error)
	// Allow says whether one more sign-in may go on to ask GitHub, and counts
	// it if so. Anyone can call the callback over and over with a state from
	// Start and a made-up code, and PullCue asks GitHub about each code.
	Allow func() bool
	// Secure is whether the cookies are sent over HTTPS only.
	Secure bool
	Now    func() time.Time
	Log    *slog.Logger
}

// NewGate returns a Gate.
func NewGate(d Deps) *Gate {
	return &Gate{
		oauth:  d.OAuth,
		signer: d.Signer,
		may:    d.May,
		allow:  d.Allow,
		secure: d.Secure,
		now:    d.Now,
		log:    d.Log,
	}
}

// stateValue is what the state carried through GitHub's authorisation page holds:
// the value that the state cookie holds too.
type stateValue struct {
	Value string `json:"value"`
}

// sessionValue is what the session cookie holds.
type sessionValue struct {
	GitHubID int64  `json:"github_id"`
	Login    string `json:"github_login"`
}

// Protect returns a handler that serves next to a browser with a session, and
// the sign-in page to any other.
func (g *Gate) Protect(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !g.signedIn(r) {
			render(w, http.StatusUnauthorized, pageSignIn)
			return
		}
		next(w, r)
	}
}

// signedIn reports whether the request carries a session that this sign-in
// signed and that has not expired.
func (g *Gate) signedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	var v sessionValue
	return g.signer.Verify(kindSession, c.Value, g.now(), &v) == nil
}

// Start serves StartPath: it sends the browser to GitHub with a signed state,
// and ties the state to the browser with a cookie that holds the same value.
func (g *Gate) Start(w http.ResponseWriter, _ *http.Request) {
	value := rand.Text()
	expires := g.expiry(stateLength)
	state, err := g.signer.Sign(kindState, stateValue{Value: value}, expires)
	if err != nil {
		g.log.Warn("could not sign the state for the status sign-in", "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	g.setCookie(w, stateCookie, value, callbackPath, stateLength, expires)
	redirect(w, g.oauth.AuthorizeURL(state))
}

// Owns reports whether a state GitHub sent back is one that Start signed,
// expired or not, rather than another feature's. Callback is for those alone.
func (g *Gate) Owns(state string) bool {
	var v stateValue
	err := g.signer.Verify(kindState, state, g.now(), &v)
	return err == nil || errors.Is(err, signed.ErrExpired)
}

// Callback serves GitHub's redirect after someone signs in there: it checks
// that this browser started the sign-in, asks GitHub who it is, and gives it a
// session if that account may see the page.
func (g *Gate) Callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	if q.Get("error") != "" {
		g.log.Info(logLine, "outcome", "denied")
		render(w, http.StatusBadRequest, pageDenied)
		return
	}
	var st stateValue
	if err := g.signer.Verify(kindState, q.Get("state"), g.now(), &st); err != nil {
		outcome := "invalid"
		if errors.Is(err, signed.ErrExpired) {
			outcome = "expired"
		}
		g.log.Info(logLine, "outcome", outcome)
		render(w, http.StatusBadRequest, pageExpired)
		return
	}
	if !startedHere(r, st) {
		g.log.Info(logLine, "outcome", "another browser")
		render(w, http.StatusBadRequest, pageExpired)
		return
	}
	if !g.allow() {
		g.log.Warn(logLine, "outcome", "rate limited")
		render(w, http.StatusTooManyRequests, pageTooMany)
		return
	}
	acct, err := g.oauth.Exchange(ctx, q.Get("code"))
	if err != nil {
		g.log.Warn(logLine, "outcome", "exchange failed", "err", err)
		render(w, http.StatusBadGateway, pageNotConfirmed)
		return
	}
	log := g.log.With("github_login", acct.Login)
	if acct.Type == "Bot" {
		log.Info(logLine, "outcome", "bot")
		render(w, http.StatusBadRequest, pageBot)
		return
	}
	may, err := g.may(ctx, acct)
	if err != nil {
		log.Warn(logLine, "outcome", "check failed", "err", err)
		render(w, http.StatusBadGateway, pageNotChecked(acct.Login))
		return
	}
	if !may {
		log.Info(logLine, "outcome", "refused")
		render(w, http.StatusForbidden, pageMayNot(acct.Login))
		return
	}
	expires := g.expiry(sessionLength)
	session, err := g.signer.Sign(kindSession, sessionValue{GitHubID: acct.ID, Login: acct.Login}, expires)
	if err != nil {
		log.Warn(logLine, "outcome", "failed", "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	g.setCookie(w, sessionCookie, session, pagePath, sessionLength, expires)
	g.clearCookie(w, stateCookie, callbackPath)
	log.Info(logLine, "outcome", "signed in")
	redirect(w, pagePath)
}

// logLine is the message of the one line logged for each callback.
const logLine = "status sign-in"

// startedHere reports whether the browser holds the cookie that Start set
// with this state. Without that check, a link could sign someone in as another
// person.
func startedHere(r *http.Request, st stateValue) bool {
	c, err := r.Cookie(stateCookie)
	return err == nil && subtle.ConstantTimeCompare([]byte(c.Value), []byte(st.Value)) == 1
}

// expiry is the time d from now, to the second, as a signed value keeps it.
func (g *Gate) expiry(d time.Duration) time.Time {
	return g.now().Add(d).Truncate(time.Second)
}

// setCookie sets a cookie that lasts as long as what it belongs to.
func (g *Gate) setCookie(w http.ResponseWriter, name, value, path string, length time.Duration, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		MaxAge:   int(length / time.Second),
		Expires:  expires,
		HttpOnly: true,
		Secure:   g.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// clearCookie makes the browser drop a cookie.
func (g *Gate) clearCookie(w http.ResponseWriter, name, path string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Path:     path,
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   g.secure,
		SameSite: http.SameSiteLaxMode,
	})
}
