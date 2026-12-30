// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/httpclient"
)

// OAuth sends a user to GitHub to authorise the app, and turns the code
// GitHub sends back into the GitHub account that authorised. The user's
// token is used once, inside Exchange, and never leaves it.
type OAuth struct {
	clientID     string
	clientSecret string
	web          string
	api          string
	callback     string
	http         *http.Client

	// Observe, if set, is told of each call to GitHub. Set it before the first
	// call.
	Observe Observer
}

// NewOAuth returns an OAuth for the app's client ID and secret. webURL is the
// site users visit, such as https://github.com, apiURL the REST API's root,
// and callbackURL where GitHub sends the user back.
func NewOAuth(clientID, clientSecret, webURL, apiURL, callbackURL string) *OAuth {
	return &OAuth{
		clientID:     clientID,
		clientSecret: clientSecret,
		web:          strings.TrimRight(webURL, "/"),
		api:          strings.TrimRight(apiURL, "/"),
		callback:     callbackURL,
		http:         httpclient.New(callTimeout),
	}
}

// AuthorizeURL is GitHub's page where the user authorises the app. GitHub
// sends state back unchanged.
func (o *OAuth) AuthorizeURL(state string) string {
	q := url.Values{
		"client_id":    {o.clientID},
		"redirect_uri": {o.callback},
		"state":        {state},
	}
	return o.web + "/login/oauth/authorize?" + q.Encode()
}

// Exchange turns the code from GitHub's redirect into a user token, reads the
// authenticated user with it, and returns that user's ID, login and type. The
// token is then dropped. No error carries the code or the token.
func (o *OAuth) Exchange(ctx context.Context, code string) (Account, error) {
	if code == "" {
		return Account{}, fmt.Errorf("%w: there was none", ErrCodeRefused)
	}
	start := time.Now()
	token, err := o.token(ctx, code)
	o.Observe.call("create_user_token", start, err)
	if err != nil {
		return Account{}, err
	}
	start = time.Now()
	acct, err := o.user(ctx, token)
	o.Observe.call("get_authenticated_user", start, err)
	return acct, err
}

const tokenPath = "/login/oauth/access_token"

// ErrCodeRefused means that GitHub does not take a code, or that none came. That is
// the browser's doing and no failure: a code is good once and for 10 minutes, so
// loading GitHub's return again is enough.
var ErrCodeRefused = errors.New("GitHub did not accept the code of the sign-in")

// token posts the code to GitHub's token endpoint and returns the user token.
func (o *OAuth) token(ctx context.Context, code string) (string, error) {
	form := url.Values{
		"client_id":     {o.clientID},
		"client_secret": {o.clientSecret},
		"code":          {code},
		"redirect_uri":  {o.callback},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.web+tokenPath, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := o.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("GitHub POST %s: %w", tokenPath, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", newError(http.MethodPost, tokenPath, resp, time.Now())
	}
	// GitHub answers a refused code with 200 and an error field.
	var body struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", fmt.Errorf("GitHub POST %s: decoding the answer: %w", tokenPath, err)
	}
	if body.Error == "bad_verification_code" {
		return "", fmt.Errorf("GitHub POST %s: %w: %s", tokenPath, ErrCodeRefused, body.Error)
	}
	if body.Error != "" {
		return "", fmt.Errorf("GitHub POST %s: %s", tokenPath, body.Error)
	}
	if body.AccessToken == "" {
		return "", fmt.Errorf("GitHub POST %s: no token in the answer", tokenPath)
	}
	return body.AccessToken, nil
}

// user reads the account that token belongs to.
func (o *OAuth) user(ctx context.Context, token string) (Account, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.api+"/user", nil)
	if err != nil {
		return Account{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := o.http.Do(req)
	if err != nil {
		return Account{}, fmt.Errorf("GitHub GET /user: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Account{}, newError(http.MethodGet, "/user", resp, time.Now())
	}
	var acct Account
	if err := json.NewDecoder(resp.Body).Decode(&acct); err != nil {
		return Account{}, fmt.Errorf("GitHub GET /user: decoding the answer: %w", err)
	}
	if acct.ID <= 0 || acct.Login == "" {
		return Account{}, errors.New("GitHub GET /user: no user in the answer")
	}
	return acct, nil
}
