// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/pullcue/pullcue/internal/httpclient"
)

// credentialTypes are the kinds of Google credentials file PullCue accepts:
// a service account key, a user's credentials from gcloud, workload
// identity federation, and service account impersonation.
var credentialTypes = []google.CredentialsType{
	google.ServiceAccount,
	google.AuthorizedUser,
	google.ExternalAccount,
	google.ImpersonatedServiceAccount,
}

// googleCredentialsFile is a Google credentials file that has been read.
type googleCredentialsFile struct {
	path string
	// variable is PullCue's variable that names the file.
	variable string
	kind     google.CredentialsType
	data     []byte
}

// readGoogleCredentials reads a Google credentials file. Its errors name the
// file and show none of its contents.
func readGoogleCredentials(path, variable string) (*googleCredentialsFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the Google credentials file named by %s: %w", variable, err)
	}
	var head struct {
		Type string `json:"type"`
	}
	if !json.Valid(data) || json.Unmarshal(data, &head) != nil {
		return nil, fmt.Errorf("the Google credentials file %s, named by %s, is not JSON", path, variable)
	}
	kind := google.CredentialsType(head.Type)
	if !slices.Contains(credentialTypes, kind) {
		return nil, fmt.Errorf("the Google credentials file %s, named by %s, is not of a type PullCue accepts: %v", path, variable, credentialTypes)
	}
	return &googleCredentialsFile{path: path, variable: variable, kind: kind, data: data}, nil
}

// credentials gives the file's credentials for one scope. Their token requests
// use ctx.
func (f *googleCredentialsFile) credentials(ctx context.Context, scope string) (*google.Credentials, error) {
	creds, err := google.CredentialsFromJSONWithType(ctx, f.data, f.kind, scope)
	if err != nil {
		return nil, fmt.Errorf("the Google credentials file %s, named by %s, cannot be used: %w", f.path, f.variable, err)
	}
	return creds, nil
}

// googleTokenLeft is the least time that a token from googleTokens has left,
// unless Google gives out one with less.
const googleTokenLeft = time.Minute

// tokenFunc is a function as a token source.
type tokenFunc func() (*oauth2.Token, error)

func (f tokenFunc) Token() (*oauth2.Token, error) { return f() }

// googleTokens gives Google access tokens, and keeps the last one.
//
// The sources of the google package keep a token until it has 10 seconds left,
// and most cannot be told another time. So fetch makes a new source for each
// token, and the token is kept here.
type googleTokens struct {
	source oauth2.TokenSource
	// turn has an element while somebody uses source.
	turn chan struct{}
}

func newGoogleTokens(fetch tokenFunc) *googleTokens {
	return &googleTokens{source: oauth2.ReuseTokenSourceWithExpiry(nil, fetch, googleTokenLeft), turn: make(chan struct{}, 1)}
}

// token gives a token. It waits no longer than ctx. A request that is under way
// then goes on, because it cannot be interrupted, and its token is kept for the
// next call.
func (g *googleTokens) token(ctx context.Context) (string, error) {
	select {
	case g.turn <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	type result struct {
		token *oauth2.Token
		err   error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-g.turn }()
		t, err := g.source.Token()
		done <- result{t, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return "", r.err
		}
		return r.token.AccessToken, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// googleTokenFetcher gives a function that asks Google for a new token of one
// scope: with the credentials file at path, which variable names, or, if path is
// empty, with what Google's standard discovery finds. Each request made with a
// credentials file may take timeout.
//
// No error of the function shows a part of a credential, a token or an answer.
func googleTokenFetcher(path, variable, scope string, timeout time.Duration) (tokenFunc, error) {
	var file *googleCredentialsFile
	if path != "" {
		var err error
		if file, err = readGoogleCredentials(path, variable); err != nil {
			return nil, err
		}
		// A file that cannot be used is reported before it is needed.
		if _, err := file.credentials(context.Background(), scope); err != nil {
			return nil, err
		}
	}
	return func() (*oauth2.Token, error) {
		hc := httpclient.New(timeout)
		last := &lastRequest{next: hc.Transport}
		hc.Transport = last
		ctx := context.WithValue(context.Background(), oauth2.HTTPClient, hc)
		var creds *google.Credentials
		var err error
		if file != nil {
			creds, err = file.credentials(ctx, scope)
		} else {
			creds, err = google.FindDefaultCredentials(ctx, scope)
		}
		if err != nil {
			return nil, tokenProblem(err, last, path, variable, false)
		}
		// The google package takes the file of an OAuth client, and panics when it is
		// asked for a token with it.
		if _, err := google.ConfigFromJSON(creds.JSON); err == nil {
			return nil, tokenProblem(errors.New("the file of an OAuth client"), last, path, variable, false)
		}
		t, err := creds.TokenSource.Token()
		if err != nil {
			return nil, tokenProblem(err, last, path, variable, creds.JSON == nil)
		}
		if t.AccessToken == "" {
			return nil, errors.New("the answer to the request has no token in it")
		}
		return t, nil
	}, nil
}

// lastRequest is a transport that remembers how its last request ended. The
// errors of the oauth2 package have that only in their text, among answers that
// must not be shown.
type lastRequest struct {
	next http.RoundTripper

	host   string
	status int
	err    error
	// proxied is set if the request failed and was to go through a proxy.
	proxied bool
}

func (l *lastRequest) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := l.next.RoundTrip(r)
	l.host, l.status, l.err, l.proxied = r.URL.Host, 0, err, false
	if err == nil {
		l.status = resp.StatusCode
		return resp, nil
	}
	proxy, _ := http.ProxyFromEnvironment(r)
	l.proxied = proxy != nil
	if deadline, ok := r.Context().Deadline(); ok && !time.Now().Before(deadline) {
		// The client ends a request in two ways at once when its time is up, and the
		// error of one of them does not say why.
		l.err = context.DeadlineExceeded
	}
	return resp, err
}

// The texts of the metadata package's errors, whose types PullCue does not
// import.
var (
	metadataStatus  = regexp.MustCompile(`^compute: Received (\d{3}) `)
	metadataMissing = "metadata: GCE metadata "
)

// tokenProblem says why there is no token. The texts of Google's packages can
// hold the body of an answer, so it passes none of them on, and says only what it
// knows to be safe. path is the credentials file that variable names, or empty.
// machine is set if the metadata server of the machine was asked.
func tokenProblem(err error, last *lastRequest, path, variable string, machine bool) error {
	switch {
	case last.host == "":
		// No request was made with a credentials file, or the file has an address
		// without a host.
	case last.err != nil:
		return fmt.Errorf("the token service %s %s", last.host, networkProblem(last.err, last.proxied))
	case last.status == http.StatusForbidden:
		return fmt.Errorf("the token service %s answered 403%s: if the credentials impersonate a service account, check that they have the role roles/iam.serviceAccountTokenCreator on it, or roles/iam.workloadIdentityUser with workload identity federation", last.host, tokenErrorCode(err))
	case last.status/100 != 2:
		return fmt.Errorf("the token service %s answered %d%s: check that the credentials are still valid, and the clock of the machine that PullCue runs on", last.host, last.status, tokenErrorCode(err))
	default:
		return fmt.Errorf("the answer of the token service %s cannot be read", last.host)
	}
	text := err.Error()
	if machine {
		if m := metadataStatus.FindStringSubmatch(text); m != nil {
			advice := ""
			if m[1] == "403" {
				advice = ": on GKE, check that the Kubernetes service account of PullCue has the role roles/iam.workloadIdentityUser on the Google service account"
			}
			return fmt.Errorf("the metadata server of the machine answered %s%s", m[1], advice)
		}
		if strings.HasPrefix(text, metadataMissing) {
			return errors.New("the metadata server of the machine has no service account for PullCue")
		}
		if request, ok := errors.AsType[*url.Error](err); ok {
			return fmt.Errorf("the metadata server of the machine %s", networkProblem(request.Err, false))
		}
		return errors.New("the answer of the metadata server of the machine cannot be read")
	}
	const standard = "GOOGLE_APPLICATION_CREDENTIALS"
	named := variable
	if path == "" {
		path, named = os.Getenv(standard), standard
	}
	if path != "" {
		return fmt.Errorf("the Google credentials file %s, named by %s, cannot be used: check that the file exists and is complete, with its private key or refresh token, and that any file it names exists", path, named)
	}
	if strings.HasPrefix(text, "google: could not find default credentials") {
		return fmt.Errorf("PullCue looked for %s, then %s and the well-known file of gcloud, then the identity of the machine on Google Cloud, and found none", variable, standard)
	}
	return errors.New("the well-known credentials file of gcloud, application_default_credentials.json, cannot be used: make it again with gcloud auth application-default login, or remove it")
}

// networkProblem says how a request failed that got no answer. proxied is set if
// it was to go through a proxy, whose address is not shown.
func networkProblem(err error, proxied bool) string {
	through := ""
	if proxied {
		through = " through the proxy that HTTPS_PROXY names"
	}
	op, isOp := errors.AsType[*net.OpError](err)
	// The certificate can be the one of the proxy itself.
	ofProxy := isOp && op.Op == "proxyconnect"
	if cause := certificateError(err); cause != nil && !ofProxy {
		return "has a certificate that was refused: " + cause.Error()
	}
	if t, ok := errors.AsType[net.Error](err); ok && t.Timeout() {
		return "did not answer in time" + through
	}
	if proxied {
		return "cannot be reached" + through + ": check that the proxy works and lets PullCue through"
	}
	if isOp && op.Op == "dial" {
		return "cannot be reached: " + op.Error()
	}
	return "ended the connection without an answer"
}

// tokenErrorCodes are the codes with which a token service says why it refuses.
var tokenErrorCodes = []string{"invalid_request", "invalid_client", "invalid_grant", "unauthorized_client", "unsupported_grant_type", "invalid_scope", "invalid_target", "access_denied"}

// tokenErrorCode gives the code that a token service refused with, after a
// comma, or "" if it gave none that is known.
func tokenErrorCode(err error) string {
	refused, ok := errors.AsType[*oauth2.RetrieveError](err)
	if !ok {
		return ""
	}
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(refused.Body, &body) != nil || !slices.Contains(tokenErrorCodes, body.Error) {
		return ""
	}
	return ", " + body.Error
}
