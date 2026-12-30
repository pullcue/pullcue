// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/httpclient"
)

const (
	// apiVersion is the REST API version PullCue is written against.
	apiVersion = "2022-11-28"
	// userAgent identifies PullCue's calls. GitHub requires one.
	userAgent = "pullcue"
	// callTimeout bounds one call to GitHub.
	callTimeout = 30 * time.Second
	// perPage is the page size asked for on every paged list.
	perPage = 100
	// tokenRenewal is how close to its expiry an installation token is
	// replaced rather than used.
	tokenRenewal = 5 * time.Minute
)

// Account is a GitHub user, bot or organisation, or the enterprise that
// owns an app.
type Account struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	// Type is "User", "Bot" or "Organization".
	Type string `json:"type"`
	// Slug names an enterprise. GitHub gives an app that an enterprise owns
	// an owner with a slug, and no login or type.
	Slug string `json:"slug"`
}

// Name is the account's login or, for an enterprise, which has none, its slug.
func (a Account) Name() string {
	if a.Login == "" {
		return a.Slug
	}
	return a.Login
}

// Registration is the app as GitHub has it registered.
type Registration struct {
	ID    int64   `json:"id"`
	Slug  string  `json:"slug"`
	Name  string  `json:"name"`
	Owner Account `json:"owner"`
	// Permissions maps each permission, such as "pull_requests", to its
	// level: "read", "write" or "admin".
	Permissions map[string]string `json:"permissions"`
	// Events are the webhook events the app is subscribed to.
	Events []string `json:"events"`
}

// Installation is the app installed on one organisation or personal account.
type Installation struct {
	ID      int64   `json:"id"`
	Account Account `json:"account"`
	// RepositorySelection is "all" or "selected".
	RepositorySelection string `json:"repository_selection"`
	// SuspendedAt is when the installation was suspended, and zero if it is
	// not.
	SuspendedAt time.Time `json:"suspended_at"`
}

// SameInstallations reports whether two lists hold the same installations, on
// accounts with the same names, with the same ones suspended.
func SameInstallations(a, b []Installation) bool {
	type key struct {
		id        int64
		account   Account
		suspended bool
	}
	keys := func(insts []Installation) map[key]bool {
		m := make(map[key]bool, len(insts))
		for _, inst := range insts {
			m[key{inst.ID, inst.Account, inst.Suspended()}] = true
		}
		return m
	}
	return maps.Equal(keys(a), keys(b))
}

// Suspended reports whether the installation is suspended. GitHub sends a
// suspended installation no webhooks and gives it no token.
func (i Installation) Suspended() bool { return !i.SuspendedAt.IsZero() }

// Attempt is one entry in the app's webhook delivery log. A redelivery is a
// new attempt, with its own ID and the original's GUID.
type Attempt struct {
	ID          int64     `json:"id"`
	GUID        string    `json:"guid"`
	DeliveredAt time.Time `json:"delivered_at"`
	Redelivery  bool      `json:"redelivery"`
	// Status is GitHub's summary of the outcome. Only exactly "OK" is a
	// success.
	Status     string `json:"status"`
	StatusCode int    `json:"status_code"`
	Event      string `json:"event"`
	// Action, InstallationID and RepositoryID are empty or zero for events
	// that have none.
	Action         string `json:"action"`
	InstallationID int64  `json:"installation_id"`
	RepositoryID   int64  `json:"repository_id"`
}

// OK reports whether the attempt succeeded.
func (a Attempt) OK() bool { return a.Status == "OK" }

// AttemptDetail is one attempt with the request GitHub sent. GitHub's record
// of PullCue's response is left out.
type AttemptDetail struct {
	Attempt
	// Headers are the request's headers, as GitHub recorded them: names in
	// canonical form, such as X-Github-Event, and the signatures included.
	Headers map[string]string
	// Payload is the webhook's body.
	Payload json.RawMessage
}

// App makes calls to GitHub as the app, and hands out clients that call as
// one of its installations. It keeps, in memory, one installation token per
// installation and the app's registration. It is safe for concurrent use.
type App struct {
	id      int64
	key     *rsa.PrivateKey
	api     string
	graphQL string
	http    *http.Client
	now     func() time.Time

	// Observe, if set, is told of each call to GitHub, and ObserveLimit of how many
	// calls GitHub says an installation has left, and how many it has in all. Set them
	// while no call is being made.
	Observe      Observer
	ObserveLimit func(Limit)

	mu     sync.Mutex
	tokens map[int64]*cachedToken
	// registration is the app's registration as last read, or nil.
	registration *Registration
	// publicSeen is GitHub's last answer to whether the app is public, or
	// nil.
	publicSeen *publicAnswer
}

// NewApp returns an App for the app with the given ID and private key, on
// the REST API rooted at apiURL and the GraphQL endpoint graphQLURL. now is
// the clock.
func NewApp(appID int64, key *rsa.PrivateKey, apiURL, graphQLURL string, now func() time.Time) *App {
	return &App{
		id:      appID,
		key:     key,
		api:     strings.TrimRight(apiURL, "/"),
		graphQL: graphQLURL,
		http:    httpclient.New(callTimeout),
		now:     now,
		tokens:  make(map[int64]*cachedToken),
	}
}

// Registration reads the app's registration, and keeps it for Serves.
func (a *App) Registration(ctx context.Context) (Registration, error) {
	var reg Registration
	if _, err := a.asApp(ctx, "get_app", http.MethodGet, "/app", nil, &reg); err != nil {
		return Registration{}, err
	}
	a.mu.Lock()
	a.registration = &reg
	a.mu.Unlock()
	return reg, nil
}

// Installations lists every installation of the app.
func (a *App) Installations(ctx context.Context) ([]Installation, error) {
	var all []Installation
	path := "/app/installations?per_page=" + strconv.Itoa(perPage)
	for path != "" {
		var page []Installation
		h, err := a.asApp(ctx, "list_installations", http.MethodGet, path, nil, &page)
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		if path, err = a.nextPage(h); err != nil {
			return nil, err
		}
	}
	return all, nil
}

// Installation reads the installation with the given ID, as the app. ok is
// false if there is none, which GitHub answers with 404.
func (a *App) Installation(ctx context.Context, id int64) (inst Installation, ok bool, err error) {
	_, err = a.asApp(ctx, "get_installation", http.MethodGet, "/app/installations/"+strconv.FormatInt(id, 10), nil, &inst)
	return foundInstallation(inst, err)
}

// Uninstall removes the app from the installation with the given ID, as the
// app, and drops the installation's cached token, whatever the answer.
// removed is true when GitHub accepted the call. An installation that is
// already gone, which GitHub answers with 404, is no error and gives false,
// so that of several callers that remove the same installation only one
// reports it.
func (a *App) Uninstall(ctx context.Context, installation int64) (removed bool, err error) {
	path := "/app/installations/" + strconv.FormatInt(installation, 10)
	_, err = a.asApp(ctx, "delete_installation", http.MethodDelete, path, nil, nil)
	if IsNotFound(err) {
		err = nil
	} else if err == nil {
		removed = true
	}
	a.mu.Lock()
	delete(a.tokens, installation)
	a.mu.Unlock()
	return removed, err
}

// RepositoryInstallation returns the installation that covers a repository.
// ok is false if the app is not installed on it.
func (a *App) RepositoryInstallation(ctx context.Context, owner, name string) (inst Installation, ok bool, err error) {
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/installation"
	_, err = a.asApp(ctx, "get_repository_installation", http.MethodGet, path, nil, &inst)
	return foundInstallation(inst, err)
}

// RepositoryInstallationByID returns the installation that covers a
// repository, found by its ID, so that a rename or a name taken by another
// repository changes nothing. ok is false if the app is not installed on it,
// or there is no such repository.
func (a *App) RepositoryInstallationByID(ctx context.Context, id int64) (inst Installation, ok bool, err error) {
	path := "/repositories/" + strconv.FormatInt(id, 10) + "/installation"
	_, err = a.asApp(ctx, "get_repository_installation", http.MethodGet, path, nil, &inst)
	return foundInstallation(inst, err)
}

// foundInstallation is what came of a call for one installation. ok is false only if GitHub
// answered with 404. An answer that names no installation is an error, because what PullCue
// stores is deleted when there is none, or another one covers a repository.
func foundInstallation(inst Installation, err error) (_ Installation, ok bool, _ error) {
	if IsNotFound(err) {
		return Installation{}, false, nil
	}
	if err == nil && inst.ID == 0 {
		err = errors.New("GitHub's answer about an installation names none")
	}
	if err != nil {
		return Installation{}, false, err
	}
	return inst, true, nil
}

// Deliveries returns one page of the app's webhook delivery log, newest
// first. An empty cursor asks for the first page. next is the cursor for the
// following page, and is empty after the last.
func (a *App) Deliveries(ctx context.Context, cursor string) (attempts []Attempt, next string, err error) {
	q := url.Values{"per_page": {strconv.Itoa(perPage)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	h, err := a.asApp(ctx, "list_webhook_deliveries", http.MethodGet, "/app/hook/deliveries?"+q.Encode(), nil, &attempts)
	if err != nil {
		return nil, "", err
	}
	nextPath, err := a.nextPage(h)
	if err != nil || nextPath == "" {
		return attempts, "", err
	}
	u, err := url.Parse(nextPath)
	if err != nil {
		return nil, "", fmt.Errorf("GitHub's next page of deliveries: %w", err)
	}
	next = u.Query().Get("cursor")
	if next == "" {
		return nil, "", errors.New("GitHub's next page of deliveries has no cursor")
	}
	return attempts, next, nil
}

// DeliveryAttempt reads one attempt from the delivery log, with its request.
func (a *App) DeliveryAttempt(ctx context.Context, id int64) (AttemptDetail, error) {
	var body struct {
		Attempt
		Request struct {
			Headers map[string]string `json:"headers"`
			Payload json.RawMessage   `json:"payload"`
		} `json:"request"`
	}
	path := "/app/hook/deliveries/" + strconv.FormatInt(id, 10)
	if _, err := a.asApp(ctx, "get_webhook_delivery", http.MethodGet, path, nil, &body); err != nil {
		return AttemptDetail{}, err
	}
	return AttemptDetail{Attempt: body.Attempt, Headers: body.Request.Headers, Payload: body.Request.Payload}, nil
}

// Redeliver asks GitHub to send the delivery of an attempt again. GitHub
// sends it later, as a new attempt.
func (a *App) Redeliver(ctx context.Context, id int64) error {
	path := "/app/hook/deliveries/" + strconv.FormatInt(id, 10) + "/attempts"
	_, err := a.asApp(ctx, "redeliver_webhook", http.MethodPost, path, nil, nil)
	return err
}

// Client returns a client that calls GitHub as the given installation.
func (a *App) Client(installation int64) *Client {
	return &Client{app: a, installation: installation}
}

// Client makes calls to GitHub as one installation of the app.
type Client struct {
	app          *App
	installation int64
}

// call makes a REST call as the installation, with its token.
func (c *Client) call(ctx context.Context, operation, method, path string, in, out any) (http.Header, error) {
	creds, err := c.credentials(ctx)
	if err != nil {
		return nil, err
	}
	return c.app.do(ctx, operation, method, c.app.api+path, creds, in, out)
}

// getIfChanged makes a REST GET as the installation, with the ETag of an earlier answer
// or none. changed is false if GitHub answers that this one would be the same, and out
// is then left alone. GitHub does not count such a call against the installation's limit.
func (c *Client) getIfChanged(ctx context.Context, operation, path, etag string, out any) (h http.Header, changed bool, err error) {
	creds, err := c.credentials(ctx)
	if err != nil {
		return nil, false, err
	}
	start := time.Now()
	h, changed, err = c.app.sendIfChanged(ctx, http.MethodGet, c.app.api+path, creds, etag, nil, out)
	c.app.Observe.call(operation, start, err)
	return h, changed, err
}

// credentials are the installation's, with a token that is good for a while.
func (c *Client) credentials(ctx context.Context) (credentials, error) {
	token, err := c.app.installationToken(ctx, c.installation)
	return credentials{header: "token " + token, installation: c.installation}, err
}

// cachedToken is one installation's token. sem is held by the one caller
// that checks or renews it, so that two callers do not both renew.
type cachedToken struct {
	sem     chan struct{}
	value   string
	expires time.Time
}

// installationToken returns a token for the installation, from the cache
// unless it has less than tokenRenewal left. GitHub answers 404 for an
// installation that is gone. The error matches ErrInstallationGone and not
// IsNotFound, because the call that the token was for would then seem to have found
// nothing.
func (a *App) installationToken(ctx context.Context, installation int64) (string, error) {
	a.mu.Lock()
	t := a.tokens[installation]
	if t == nil {
		t = &cachedToken{sem: make(chan struct{}, 1)}
		a.tokens[installation] = t
	}
	a.mu.Unlock()

	select {
	case t.sem <- struct{}{}:
	case <-ctx.Done():
		return "", fmt.Errorf("waiting for a token for installation %d: %w", installation, ctx.Err())
	}
	defer func() { <-t.sem }()

	if t.value != "" && t.expires.Sub(a.now()) >= tokenRenewal {
		return t.value, nil
	}
	var resp struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	path := "/app/installations/" + strconv.FormatInt(installation, 10) + "/access_tokens"
	if _, err := a.asApp(ctx, "create_installation_token", http.MethodPost, path, nil, &resp); IsNotFound(err) {
		return "", fmt.Errorf("GitHub gives no token for installation %d: %s: %w", installation, err.Error(), ErrInstallationGone)
	} else if err != nil {
		return "", err
	}
	if resp.Token == "" {
		return "", fmt.Errorf("GitHub gave no token for installation %d", installation)
	}
	t.value, t.expires = resp.Token, resp.ExpiresAt
	return t.value, nil
}

// asApp makes a call authenticated as the app.
func (a *App) asApp(ctx context.Context, operation, method, path string, in, out any) (http.Header, error) {
	token, err := appToken(a.id, a.key, a.now())
	if err != nil {
		return nil, err
	}
	return a.do(ctx, operation, method, a.api+path, credentials{header: "Bearer " + token}, in, out)
}

// credentials are what a call is made with. The zero value is none.
type credentials struct {
	// header is the Authorization header.
	header string
	// installation is the one that the call is made as, or 0.
	installation int64
}

// do makes one call as send does, and reports it to Observe under the
// operation's name.
func (a *App) do(ctx context.Context, operation, method, target string, creds credentials, in, out any) (http.Header, error) {
	start := time.Now()
	h, err := a.send(ctx, method, target, creds, in, out)
	a.Observe.call(operation, start, err)
	return h, err
}

// send makes one call to GitHub's API at target, which may carry a query. in,
// if not nil, is sent as JSON, and a successful answer is decoded into out if
// out is not nil. It returns the answer's headers.
func (a *App) send(ctx context.Context, method, target string, creds credentials, in, out any) (http.Header, error) {
	h, _, err := a.sendIfChanged(ctx, method, target, creds, "", in, out)
	return h, err
}

// sendIfChanged is send with the ETag of an earlier answer to the same call, if etag is
// not empty. changed is false if GitHub answers that nothing has changed since, or if
// the call fails. out is then left alone.
func (a *App) sendIfChanged(ctx context.Context, method, target string, creds credentials, etag string, in, out any) (h http.Header, changed bool, err error) {
	// Errors name a REST call by its path, without the query.
	path := trimQuery(strings.TrimPrefix(target, a.api))
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return nil, false, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, false, err
	}
	setHeaders(req, creds.header)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("GitHub %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if creds.installation != 0 {
		a.observeLimit(creds.installation, resp.Header)
	}
	// Go follows some redirects of a POST or a DELETE with a GET, whose answer
	// says nothing of the call.
	if resp.Request.Method != method {
		return nil, false, fmt.Errorf("GitHub %s %s: it was redirected and not made", method, path)
	}
	if etag != "" && resp.StatusCode == http.StatusNotModified {
		return resp.Header, false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, false, newError(method, path, resp, a.now())
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return nil, false, fmt.Errorf("GitHub %s %s: decoding the answer: %w", method, path, err)
		}
	}
	return resp.Header, true, nil
}

// setHeaders sets the headers every REST call carries. An empty auth sends
// no Authorization header, for the calls that need no credentials.
func setHeaders(req *http.Request, auth string) {
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	req.Header.Set("User-Agent", userAgent)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
}

// nextPage returns the path of the next page that a Link header names, or
// "" if there is none. A link outside the API is refused, so that a token is
// never sent elsewhere.
func (a *App) nextPage(h http.Header) (string, error) {
	next := nextLink(h)
	if next == "" {
		return "", nil
	}
	path, ok := strings.CutPrefix(next, a.api+"/")
	if !ok {
		return "", errors.New("GitHub's next page is outside its API")
	}
	return "/" + path, nil
}

// nextLink returns the URL marked rel="next" in a Link header.
func nextLink(h http.Header) string {
	for _, v := range h.Values("Link") {
		for part := range strings.SplitSeq(v, ",") {
			target, params, ok := strings.Cut(part, ";")
			if !ok {
				continue
			}
			for p := range strings.SplitSeq(params, ";") {
				if strings.TrimSpace(p) == `rel="next"` {
					return strings.Trim(strings.TrimSpace(target), "<>")
				}
			}
		}
	}
	return ""
}

func trimQuery(path string) string {
	p, _, _ := strings.Cut(path, "?")
	return p
}
