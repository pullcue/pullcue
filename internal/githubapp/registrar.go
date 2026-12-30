// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/httpclient"
)

// Registrar makes the calls that creating an app from a manifest needs,
// before there is an app to call as. They need no credentials.
type Registrar struct {
	// app makes the calls, without credentials.
	app *App
	// web reads pages of GitHub's site, and follows no redirect.
	web *http.Client
}

// formTimeout bounds one read of a page of GitHub's site, which someone waits
// for.
const formTimeout = 5 * time.Second

// NewRegistrar returns a Registrar for the REST API rooted at apiURL.
func NewRegistrar(apiURL string) *Registrar {
	web := httpclient.New(formTimeout)
	web.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Registrar{app: &App{api: strings.TrimRight(apiURL, "/"), http: httpclient.New(callTimeout), now: time.Now}, web: web}
}

// NoSuchForm reports whether GitHub says there is no page at the address of an
// enterprise's registration form, which RegistrationURL gives. That means that
// no enterprise has the name. To someone who is not signed in, GitHub answers
// 404 then, and leads to a sign-in if there is one, as was found by trying it on
// github.com on 2026-12-28. It is not documented, so any other answer says
// nothing, and a true one is a reason to warn and not to stop anyone.
func (r *Registrar) NoSuchForm(ctx context.Context, form string) (bool, error) {
	page, _, _ := strings.Cut(form, "?")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, page, nil)
	if err != nil {
		return false, fmt.Errorf("the address of GitHub's form could not be read: %w", err)
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := r.web.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode == http.StatusNotFound, nil
}

// Account reads a GitHub account by its login, to tell an organisation from
// a personal account. ok is false if there is none.
func (r *Registrar) Account(ctx context.Context, login string) (acct Account, ok bool, err error) {
	_, err = r.app.do(ctx, "get_user", http.MethodGet, r.app.api+"/users/"+url.PathEscape(login), credentials{}, nil, &acct)
	return found(acct, err)
}

// CreatedApp is an app GitHub has just created from a manifest, with its
// credentials. Logging it, or formatting it with fmt, shows only its ID and
// slug.
type CreatedApp struct {
	ID    int64
	Slug  string
	Name  string
	Owner Account
	// HTMLURL is the app's page on GitHub.
	HTMLURL string

	ClientID      string
	ClientSecret  string
	WebhookSecret string
	// PEM is the private key, as GitHub gives it.
	PEM string
}

// String names the app without its credentials.
func (c CreatedApp) String() string { return fmt.Sprintf("GitHub App %s (%d)", c.Slug, c.ID) }

// GoString names the app without its credentials.
func (c CreatedApp) GoString() string { return c.String() }

// LogValue logs the app without its credentials.
func (c CreatedApp) LogValue() slog.Value {
	return slog.GroupValue(slog.Int64("github_app_id", c.ID), slog.String("github_app", c.Slug))
}

// ErrNoWebhookSecret is the conversion's error when GitHub created the app
// without a webhook secret. PullCue cannot check webhooks without one.
var ErrNoWebhookSecret = errors.New("GitHub created the app without a webhook secret, so PullCue cannot check its webhooks: delete the app and create it again")

// conversionPath names the conversion call in errors. The code itself is
// left out, since it can be exchanged for the app's credentials.
const conversionPath = "/app-manifests/{code}/conversions"

// Convert exchanges the code GitHub sent back after creating an app from a
// manifest for the app and its credentials. A code works once, and for one
// hour. GitHub's refusal is an *Error. If GitHub gave no webhook secret, the
// app is returned without its credentials, so that it can be named, with
// ErrNoWebhookSecret. No error carries the code or a credential.
func (r *Registrar) Convert(ctx context.Context, code string) (CreatedApp, error) {
	if code == "" {
		return CreatedApp{}, errors.New("GitHub sent no code")
	}
	target := r.app.api + "/app-manifests/" + url.PathEscape(code) + "/conversions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, nil)
	if err != nil {
		return CreatedApp{}, fmt.Errorf("GitHub POST %s: the request could not be made", conversionPath)
	}
	setHeaders(req, "")
	resp, err := r.app.http.Do(req)
	if err != nil {
		// A *url.Error holds the address, and so the code.
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return CreatedApp{}, fmt.Errorf("GitHub POST %s: %w", conversionPath, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		return CreatedApp{}, newError(http.MethodPost, conversionPath, resp, r.app.now())
	}
	var body struct {
		ID            int64   `json:"id"`
		Slug          string  `json:"slug"`
		Name          string  `json:"name"`
		Owner         Account `json:"owner"`
		HTMLURL       string  `json:"html_url"`
		ClientID      string  `json:"client_id"`
		ClientSecret  string  `json:"client_secret"`
		WebhookSecret *string `json:"webhook_secret"`
		PEM           string  `json:"pem"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return CreatedApp{}, fmt.Errorf("GitHub POST %s: the answer could not be read", conversionPath)
	}
	created := CreatedApp{ID: body.ID, Slug: body.Slug, Name: body.Name, Owner: body.Owner, HTMLURL: body.HTMLURL}
	if body.WebhookSecret == nil || *body.WebhookSecret == "" {
		return created, ErrNoWebhookSecret
	}
	if body.ID == 0 || body.Owner.ID == 0 || body.ClientID == "" || body.ClientSecret == "" || body.PEM == "" {
		return created, fmt.Errorf("GitHub POST %s: the answer lacks the GitHub App's owner or some of its credentials", conversionPath)
	}
	created.ClientID = body.ClientID
	created.ClientSecret = body.ClientSecret
	created.WebhookSecret = *body.WebhookSecret
	created.PEM = body.PEM
	return created, nil
}
