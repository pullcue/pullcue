// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"strings"
	"sync/atomic"
	"unicode"

	"github.com/slack-go/slack"
)

// CreatedApp is a Slack App that CreateApp has just created. Only its
// methods give what is secret, and only for one returned without an error.
type CreatedApp struct {
	// ID is the Slack App's ID.
	ID string
	// Workspace is the domain of the workspace it belongs to, such as
	// "example" for example.slack.com.
	Workspace string
	// OrgLevel is true if it was created to be installed for the whole
	// Enterprise Grid organisation that workspace is in.
	OrgLevel bool

	// install gives what is secret. It is a function because fmt and slog
	// read the unexported fields of whatever holds a CreatedApp, and show
	// only the address of a function. They follow a pointer for some verbs.
	install func() install
}

// install is what it takes to install a Slack App and connect to it.
type install struct {
	appToken     string
	clientID     string
	clientSecret string
	// authorize is Slack's page for installing it, and redirect is where
	// Slack sends the browser afterwards.
	authorize url.URL
	redirect  string
}

// LogValue logs the Slack App's ID and workspace.
func (a CreatedApp) LogValue() slog.Value {
	return slog.GroupValue(slog.String("slack_app", a.ID), slog.String("workspace", a.Workspace))
}

// AppToken is the Slack App's app-level token.
func (a CreatedApp) AppToken() string { return a.install().appToken }

// CreateApp creates a Slack App from spec, with an app-level token, in the
// workspace of the app configuration token configToken. orgLevel is as for
// Spec.Manifest: the token is then of any workspace of the organisation.
// redirect is the address Slack sends the browser to after an install. apiURL
// is as for CheckTokens, and ctx bounds the time the call takes.
//
// The configuration token is sent in a header, and not kept. One that
// is certain to be of another kind is refused without a call. CreateReason
// turns an error into a sentence, and no error holds a token or a secret. With
// ErrIncomplete the Slack App exists: it is returned with the error, with its
// ID, its workspace and OrgLevel alone.
func CreateApp(ctx context.Context, apiURL, configToken string, spec Spec, orgLevel bool, redirect string) (CreatedApp, error) {
	switch {
	case configToken == "":
		return CreatedApp{}, errNoConfigToken
	case strings.HasPrefix(configToken, "xoxe-"):
		return CreatedApp{}, errRefreshToken
	case strings.HasPrefix(configToken, botTokenPrefix), strings.HasPrefix(configToken, appTokenPrefix), strings.HasPrefix(configToken, "xoxp-"):
		return CreatedApp{}, errAppsOwnToken
	case strings.ContainsFunc(configToken, unicode.IsControl):
		// No header can carry it.
		return CreatedApp{}, errMalformedToken
	}
	var answer struct {
		AppID       string `json:"app_id"`
		AppToken    string `json:"app_token"`
		TeamDomain  string `json:"team_domain"`
		Credentials struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
		} `json:"credentials"`
		AuthorizeURL string `json:"oauth_authorize_url"`
	}
	form := url.Values{"manifest": {spec.redirectManifest(orgLevel, redirect)}, "generate_app_token": {"true"}}
	if err := post(ctx, apiURL, "apps.manifest.create", configToken, form, &answer); err != nil {
		return CreatedApp{}, err
	}
	app := CreatedApp{ID: answer.AppID, Workspace: answer.TeamDomain, OrgLevel: orgLevel}
	authorize, err := url.Parse(answer.AuthorizeURL)
	if err != nil || authorize.Scheme != "https" || authorize.Host != "slack.com" || authorize.User != nil ||
		answer.AppID == "" || answer.AppToken == "" || answer.Credentials.ClientID == "" || answer.Credentials.ClientSecret == "" {
		return app, ErrIncomplete
	}
	in := install{
		appToken: answer.AppToken,
		clientID: answer.Credentials.ClientID, clientSecret: answer.Credentials.ClientSecret,
		authorize: *authorize, redirect: redirect,
	}
	app.install = func() install { return in }
	return app, nil
}

// SetIcon gives a Slack App its icon, a square PNG image of 512 to 2000
// pixels. configToken is the app configuration token that created the Slack
// App, and apiURL and ctx are as for CreateApp. The Slack App works without an
// icon. No error holds the token.
func SetIcon(ctx context.Context, apiURL, configToken, appID string, png []byte) error {
	// Writing to a bytes.Buffer never fails.
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	_ = w.WriteField("app_id", appID)
	part, _ := w.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="icon.png"`},
		"Content-Type":        {"image/png"},
	})
	_, _ = part.Write(png)
	_ = w.Close()
	return send(ctx, apiURL, "apps.icon.set", configToken, w.FormDataContentType(), &body, []string{configToken}, &struct{}{})
}

// InstallURL is Slack's page for installing the Slack App, in its workspace
// or, if it is org-level, for the organisation that the person picks there.
// Slack sends the browser from there to the redirect address, with state
// unchanged and a code for Exchange.
func (a CreatedApp) InstallURL(state string) string {
	in := a.install()
	u := in.authorize
	q := u.Query()
	q.Set("redirect_uri", in.redirect)
	q.Set("state", state)
	u.RawQuery = q.Encode()
	return u.String()
}

// Exchange trades the code Slack sent back after the install for the bot
// token. orgLevel says that the install was for a whole organisation, which
// the person picks on Slack's page, and not for one workspace. apiURL and ctx
// are as for CreateApp. ExchangeReason turns an error into a sentence, and no
// error holds the code, the client secret or a token.
func (a CreatedApp) Exchange(ctx context.Context, apiURL, code string) (botToken string, orgLevel bool, err error) {
	var answer struct {
		AccessToken string `json:"access_token"`
		OrgLevel    bool   `json:"is_enterprise_install"`
	}
	in := a.install()
	form := url.Values{"client_id": {in.clientID}, "client_secret": {in.clientSecret}, "code": {code}, "redirect_uri": {in.redirect}}
	if err := post(ctx, apiURL, "oauth.v2.access", "", form, &answer); err != nil {
		return "", false, err
	}
	if answer.AccessToken == "" {
		return "", false, errNoBotToken
	}
	return answer.AccessToken, answer.OrgLevel, nil
}

// maxAnswer is as much of an answer from Slack as send reads.
const maxAnswer = 1 << 20

// createClient makes the calls that carry a configuration token or a client
// secret. It follows no redirect, since one could take them to another
// address. It uses a connection once, since net/http logs what a server
// sends on one that is kept.
var createClient = func() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableKeepAlives = true
	return &http.Client{
		Transport:     t,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}()

// post calls a method of Slack's Web API with form, as send does.
func post(ctx context.Context, apiURL, method, token string, form url.Values, out any) error {
	secrets := []string{token, form.Get("client_secret"), form.Get("code")}
	return send(ctx, apiURL, method, token, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), secrets, out)
}

// send calls a method of Slack's Web API with body, and with token in the
// Authorization header unless it is empty, and decodes the answer into out.
// Its error is a *callError, which holds none of secrets.
func send(ctx context.Context, apiURL, method, token, contentType string, body io.Reader, secrets []string, out any) error {
	if apiURL == "" {
		apiURL = slack.APIURL
	}
	// connected is whether there was a connection to send the request on.
	// Until then Slack cannot have it. After that it may.
	var connected atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
	unreached := func(err error) error {
		e := &callError{method: method, unreached: true, fault: connected.Load()}
		switch {
		case !e.fault:
			// A *url.Error adds only the address to the cause.
			if ue, ok := errors.AsType[*url.Error](err); ok {
				err = ue.Err
			}
			e.problem = err.Error()
		// From here net/http's error may quote the server, and a server may
		// repeat what it was sent.
		case ctx.Err() != nil:
			e.problem = "no complete answer came back in time"
		default:
			e.problem = "no complete answer came back"
		}
		return e
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodPost, apiURL+method, body)
	if err != nil {
		return unreached(err)
	}
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := createClient.Do(req)
	if err != nil {
		return unreached(err)
	}
	defer func() { _ = resp.Body.Close() }()

	var status struct {
		OK     bool            `json:"ok"`
		Error  string          `json:"error"`
		Errors json.RawMessage `json:"errors"`
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	readable := readErr == nil && json.Unmarshal(data, &status) == nil
	fault := resp.StatusCode >= 500
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return &callError{method: method, problem: "ratelimited"}
	case readable && !status.OK && IsCode(status.Error):
		e := &callError{method: method, problem: status.Error, fault: fault}
		// Only a refused manifest has a list of this shape.
		if json.Unmarshal(status.Errors, &e.details) != nil {
			e.details = nil
		}
		for i := range e.details {
			d := &e.details[i]
			for _, secret := range secrets {
				d.Message, d.Pointer = redact(d.Message, secret), redact(d.Pointer, secret)
			}
		}
		return e
	case resp.StatusCode != http.StatusOK:
		return &callError{method: method, problem: fmt.Sprintf("HTTP %d", resp.StatusCode), fault: fault}
	case readErr != nil:
		return unreached(readErr)
	case readable && status.OK && json.Unmarshal(data, out) == nil:
		return nil
	}
	return &callError{method: method, problem: "an answer that could not be read", fault: true}
}

// redact takes secret out of s, where Slack may have repeated it. Quotes and
// spaces pasted around a secret do not count, since s may have them escaped.
func redact(s, secret string) string {
	if secret = strings.Trim(secret, "\"' "); secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "[secret]")
}

// IsCode reports whether s looks like one of Slack's error codes, which are
// short and made of lower-case letters and underscores.
func IsCode(s string) bool {
	return s != "" && len(s) <= 64 && strings.Trim(s, "abcdefghijklmnopqrstuvwxyz_") == ""
}

// callError is a call to Slack that failed. It holds nothing that was sent
// in confidence.
type callError struct {
	method string
	// problem is Slack's error code, or else what went wrong in a few words.
	problem string
	// unreached is true if no complete answer came. fault is true if the call
	// may have been carried out all the same.
	unreached bool
	fault     bool
	// details say what is wrong with a refused manifest.
	details []manifestError
}

type manifestError struct {
	Message string `json:"message"`
	Pointer string `json:"pointer"`
}

func (e *callError) Error() string {
	s := "slack " + e.method + ": " + e.problem
	if len(e.details) > 0 {
		s += ": " + e.detail()
	}
	return s
}

// detail is the details on one line.
func (e *callError) detail() string {
	var all []string
	for _, d := range e.details {
		all = append(all, d.String())
	}
	return strings.Join(all, "; ")
}

func (d manifestError) String() string {
	s := strings.TrimSuffix(d.Message, ".")
	if d.Pointer != "" {
		s += " (" + d.Pointer + ")"
	}
	return s
}

// ErrIncomplete is CreateApp's error when Slack created the Slack App, but its
// answer lacked something the install needs. The Slack App has to be deleted.
var ErrIncomplete = errors.New("slack apps.manifest.create: the answer lacks something the install needs")

// What goes wrong other than in a call itself.
var (
	errNoConfigToken  = errors.New("no configuration token was given")
	errRefreshToken   = errors.New("the configuration token is a refresh token")
	errAppsOwnToken   = errors.New("the configuration token is a Slack App's own token")
	errMalformedToken = errors.New("the configuration token holds a control character")
	errNoBotToken     = errors.New("slack oauth.v2.access: the answer holds no bot token")
)

// The sentences for a Slack App that was not created. Each says what is
// likely wrong and what to do. Those with a verb take Slack's words.
const (
	noConfigToken      = "No token was entered. Paste the access token."
	refreshToken       = "This is the refresh token. Copy the access token instead, which starts with xoxe.xoxp-."
	appsOwnToken       = "This token belongs to a Slack App that already exists. It is not a configuration token. Generate one as step 1 says, and copy its access token."
	unknownConfigToken = "Slack does not recognise this token. It may be cut short, or have quotes or spaces around it. Copy the access token again."
	expiredConfigToken = "This configuration token has expired. One lasts 12 hours. Generate a new one and paste its access token."
	revokedConfigToken = "This configuration token no longer works: it was deleted. Generate a new one and paste its access token."
	notConfigToken     = "Slack does not accept this kind of token for creating a Slack App. Copy the access token under Your App Configuration Tokens, which starts with xoxe.xoxp-."
	gridConfigToken    = "This token is for a whole Enterprise Grid organisation, and Slack does not accept one here. Generate a token for one of its workspaces instead."
	createdTooSoon     = "Slack lets a configuration token create a Slack App about once a minute. Wait a minute, then paste the token again. If api.slack.com/apps already lists a new Slack App named PullCue, an earlier click created it: delete it first."
	manifestRefused    = "Slack refused PullCue's settings for the Slack App: %s. Nothing was created. Create the Slack App by hand instead."
	slackFault         = "Slack reported a fault of its own: %s. A Slack App may have been created all the same. If api.slack.com/apps lists a new one named PullCue, delete it, then try again."
	notCreated         = "Slack did not create the Slack App. Its answer was %s. Try again, or create the Slack App by hand instead."
	slackUnreached     = "Slack could not be reached: %s. Try again in a moment."
	slackLost          = "Slack could not be reached: %s. A Slack App may have been created all the same. If api.slack.com/apps lists a new one named PullCue, delete it, then try again."
	answerIncomplete   = "Slack created a Slack App, but its answer lacked what PullCue needs to finish. Delete the Slack App, then try again or create it by hand."
)

// noBotToken is the sentence for an install whose code gave no bot token.
const noBotToken = "Slack did not hand over the bot token: %s. Click Install again. Slack gives a new code each time."

// CreateReason says why CreateApp failed with err, and what to do.
func CreateReason(err error) string {
	switch {
	case errors.Is(err, errNoConfigToken):
		return noConfigToken
	case errors.Is(err, errRefreshToken):
		return refreshToken
	case errors.Is(err, errAppsOwnToken):
		return appsOwnToken
	case errors.Is(err, errMalformedToken):
		return unknownConfigToken
	case errors.Is(err, ErrIncomplete):
		return answerIncomplete
	}
	e, ok := errors.AsType[*callError](err)
	if !ok {
		return fmt.Sprintf(notCreated, err)
	}
	if e.unreached && e.fault {
		return fmt.Sprintf(slackLost, e.problem)
	}
	if e.unreached {
		return fmt.Sprintf(slackUnreached, e.problem)
	}
	switch e.problem {
	case "invalid_auth", "not_authed":
		return unknownConfigToken
	case "token_expired":
		return expiredConfigToken
	case "token_revoked", "account_inactive":
		return revokedConfigToken
	case "not_allowed_token_type", "missing_scope":
		return notConfigToken
	case "enterprise_is_restricted":
		return gridConfigToken
	case "ratelimited":
		return createdTooSoon
	case "invalid_manifest":
		if len(e.details) == 0 {
			return fmt.Sprintf(manifestRefused, e.problem)
		}
		return fmt.Sprintf(manifestRefused, e.detail())
	}
	if e.slacksFault() {
		return fmt.Sprintf(slackFault, e.problem)
	}
	return fmt.Sprintf(notCreated, e.problem)
}

// slacksFault reports whether something went wrong at Slack, which may have
// carried out the call all the same.
func (e *callError) slacksFault() bool {
	return e.fault || !e.unreached && (strings.HasPrefix(e.problem, "failed_") ||
		e.problem == "internal_error" || e.problem == "fatal_error" || e.problem == "service_unavailable")
}

// MayExist reports whether Slack may have created the Slack App although CreateApp
// failed with err.
func MayExist(err error) bool {
	e, ok := errors.AsType[*callError](err)
	return ok && e.slacksFault()
}

// PersonsDoing reports whether CreateApp failed with err because of the token that
// the person gave, or because they asked too soon, and not because anything is
// broken.
func PersonsDoing(err error) bool {
	for _, wrong := range []error{errNoConfigToken, errRefreshToken, errAppsOwnToken, errMalformedToken} {
		if errors.Is(err, wrong) {
			return true
		}
	}
	e, ok := errors.AsType[*callError](err)
	if !ok || e.unreached {
		return false
	}
	switch e.problem {
	case "invalid_auth", "not_authed", "token_expired", "token_revoked", "account_inactive",
		"not_allowed_token_type", "missing_scope", "enterprise_is_restricted", "ratelimited":
		return true
	}
	return false
}

// ExchangeReason says why Exchange failed with err, and what to do.
func ExchangeReason(err error) string {
	problem := "its answer held none"
	if e, ok := errors.AsType[*callError](err); ok {
		problem = e.problem
	}
	return fmt.Sprintf(noBotToken, problem)
}
