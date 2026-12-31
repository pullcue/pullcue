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

// googleTokens gives Google access tokens, and keeps the last one.
//
// The sources of the oauth2 package keep a token until it has 10 seconds left,
// and most cannot be told another time. So fetch makes a new source for each
// token, and the token is kept here.
type googleTokens struct {
	fetch func() (*oauth2.Token, error)
	// turn has an element while somebody uses kept or fetches a token.
	turn chan struct{}
	kept *oauth2.Token
}

func newGoogleTokens(fetch func() (*oauth2.Token, error)) *googleTokens {
	return &googleTokens{fetch: fetch, turn: make(chan struct{}, 1)}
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
	if g.kept != nil && time.Until(g.kept.Expiry) > googleTokenLeft {
		defer func() { <-g.turn }()
		return g.kept.AccessToken, nil
	}
	type result struct {
		token string
		err   error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-g.turn }()
		t, err := g.fetch()
		if err != nil {
			done <- result{err: err}
			return
		}
		g.kept = t
		done <- result{token: t.AccessToken}
	}()
	select {
	case r := <-done:
		return r.token, r.err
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
func googleTokenFetcher(path, variable, scope string, timeout time.Duration) (func() (*oauth2.Token, error), error) {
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
			return nil, tokenProblem(err, last, variable)
		}
		t, err := creds.TokenSource.Token()
		if err != nil {
			return nil, tokenProblem(err, last, variable)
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
}

func (l *lastRequest) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := l.next.RoundTrip(r)
	l.host, l.status, l.err = r.URL.Host, 0, err
	if err == nil {
		l.status = resp.StatusCode
	} else if deadline, ok := r.Context().Deadline(); ok && !time.Now().Before(deadline) {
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
// knows to be safe.
func tokenProblem(err error, last *lastRequest, variable string) error {
	const check = "check that the credentials are still valid, and the clock of the machine that PullCue runs on"
	switch {
	case last.err != nil:
		return fmt.Errorf("the token service %s %s", last.host, networkProblem(last.err))
	case last.status != 0 && last.status/100 != 2:
		return fmt.Errorf("the token service %s answered %d%s: %s", last.host, last.status, tokenErrorCode(err), check)
	case last.status != 0:
		return fmt.Errorf("the answer of the token service %s cannot be read", last.host)
	}
	text := err.Error()
	if m := metadataStatus.FindStringSubmatch(text); m != nil {
		return fmt.Errorf("the metadata server of the machine answered %s", m[1])
	}
	if strings.HasPrefix(text, metadataMissing) {
		return errors.New("the metadata server of the machine has no service account for PullCue")
	}
	if request, ok := errors.AsType[*url.Error](err); ok {
		return fmt.Errorf("the metadata server of the machine %s", networkProblem(request.Err))
	}
	if strings.HasPrefix(text, "google: could not find default credentials") {
		return fmt.Errorf("PullCue looked for %s, then GOOGLE_APPLICATION_CREDENTIALS and the well-known file of gcloud, then the identity of the machine on Google Cloud, and found none", variable)
	}
	if strings.HasPrefix(text, "google: error getting credentials using GOOGLE_APPLICATION_CREDENTIALS") {
		return errors.New("the file that GOOGLE_APPLICATION_CREDENTIALS names cannot be read, or is not a Google credentials file")
	}
	return errors.New("the Google credentials cannot be used, for a reason that PullCue does not show because it can hold a part of a secret")
}

// networkProblem says how a request failed that got no answer.
func networkProblem(err error) string {
	if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "dial" {
		return "cannot be reached: " + op.Error()
	}
	if cause := certificateError(err); cause != nil {
		return "has a certificate that was refused: " + cause.Error()
	}
	if t, ok := errors.AsType[net.Error](err); ok && t.Timeout() {
		return "did not answer in time"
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
