// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// cookieName is the sign-in cookie's name.
const cookieName = "pullcue_setup"

// sessionLength is how long signing in lasts.
const sessionLength = 12 * time.Hour

// maxFormBody bounds a form's body.
const maxFormBody = 16 << 10

// signInForm is what the sign-in form shows.
type signInForm struct {
	// Refused adds the line saying the last token was refused.
	Refused bool
	// Installed adds a line for someone GitHub sent here after they
	// installed the app, who may not be the one setting PullCue up.
	Installed bool
}

// signInPage is the sign-in form, with a line saying the last token was
// refused if refused is set.
func signInPage(refused bool) screen {
	return screen{file: "signin", data: signInForm{Refused: refused}}
}

// installedSignInPage is the sign-in form at the address GitHub sends people to
// once they have installed the app. An enterprise's app is installed by an
// owner of each organisation, who may have no setup token and needs none.
func installedSignInPage() screen {
	return screen{file: "signin", data: signInForm{Installed: true}}
}

// SignIn serves POST /setup/signin. The right token gets a cookie that
// lasts sessionLength and a redirect to the setup page. The cookie is the
// expiry and a MAC of it under the setup token, so nothing is kept here and
// a restart signs nobody out.
func (w *Wizard) SignIn(rw http.ResponseWriter, r *http.Request) {
	if !w.sameOrigin(r) {
		w.refuseOrigin(rw, r)
		return
	}
	r.Body = http.MaxBytesReader(rw, r.Body, maxFormBody)
	if err := r.ParseForm(); err != nil {
		w.d.Log.Info("sign-in to the setup page not completed", "reason", "the form could not be read", "status", http.StatusBadRequest)
		w.render(rw, http.StatusBadRequest, signInPage(false))
		return
	}
	if !w.tokenMatches(r.PostForm.Get("token")) {
		w.d.Log.Info("sign-in to the setup page not completed", "reason", "the setup token is wrong", "status", http.StatusUnauthorized)
		w.render(rw, http.StatusUnauthorized, signInPage(true))
		return
	}
	expires := w.d.Now().Add(sessionLength)
	http.SetCookie(rw, &http.Cookie{
		Name:     cookieName,
		Value:    w.session(expires),
		Path:     Path,
		MaxAge:   int(sessionLength / time.Second),
		Expires:  expires,
		HttpOnly: true,
		Secure:   w.secure,
		SameSite: http.SameSiteLaxMode,
	})
	w.d.Log.Info("signed in to the setup page")
	rw.Header().Set("Cache-Control", "no-store")
	http.Redirect(rw, r, Path, http.StatusSeeOther)
}

// tokenMatches compares a token typed in with the setup token, in constant
// time. Both are hashed first, so that not even the length is compared.
func (w *Wizard) tokenMatches(given string) bool {
	a := sha256.Sum256([]byte(given))
	b := sha256.Sum256([]byte(w.d.Token))
	return given != "" && subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// session returns the cookie's value for a sign-in that lasts until
// expires.
func (w *Wizard) session(expires time.Time) string {
	exp := strconv.FormatInt(expires.Unix(), 10)
	return exp + "." + base64.RawURLEncoding.EncodeToString(w.mac(exp))
}

// mac signs a session's expiry with the setup token.
func (w *Wizard) mac(exp string) []byte {
	m := hmac.New(sha256.New, []byte(w.d.Token))
	m.Write([]byte("pullcue setup session\n" + exp))
	return m.Sum(nil)
}

// signedIn reports whether the request carries a sign-in cookie, signed
// with this setup token, that has not expired.
func (w *Wizard) signedIn(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	exp, sig, ok := strings.Cut(c.Value, ".")
	if !ok {
		return false
	}
	unix, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || !w.d.Now().Before(time.Unix(unix, 0)) {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	return err == nil && hmac.Equal(got, w.mac(exp))
}

// sameOrigin reports whether a POST came from a page of PullCue's own
// address: its Origin header must be the base URL's origin.
func (w *Wizard) sameOrigin(r *http.Request) bool {
	return w.origin != "" && r.Header.Get("Origin") == w.origin
}

// refuseOrigin answers a POST from anywhere but PullCue's own pages. The log
// line names the Origin received, which is not a secret, so that a refusal
// can be told apart from a page opened at another address.
func (w *Wizard) refuseOrigin(rw http.ResponseWriter, r *http.Request) {
	w.d.Log.Info("a form of the setup page was refused", "reason", "it was not sent from the setup page", "origin", r.Header.Get("Origin"), "status", http.StatusForbidden)
	w.render(rw, http.StatusForbidden, screen{file: "message", data: message{
		Title: "This form was not sent from the setup page",
		Lines: []string{"Nothing was done. Open the setup page at PullCue's own address and try again."},
	}})
}
