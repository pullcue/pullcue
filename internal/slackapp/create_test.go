package slackapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	configToken  = "xoxe.xoxp-1-the-configuration-token"
	clientSecret = "0123456789abcdef-the-client-secret"
	createdToken = "xapp-1-A1-the-app-level-token"
	botToken     = "xoxb-1-2-the-bot-token"
	oauthCode    = "111.222.the-code"
	testRedirect = "https://pullcue.example/setup/slack/installed"

	createAnswer = `{"ok":true,"app_id":"A1","app_token":"` + createdToken + `","team_id":"T1","team_domain":"example",
		"credentials":{"client_id":"1.2","client_secret":"` + clientSecret + `","verification_token":"the-verification-token","signing_secret":"the-signing-secret"},
		"oauth_authorize_url":"https://slack.com/oauth/v2/authorize?client_id=1.2&scope=commands,chat:write"}`
	exchangeAnswer = `{"ok":true,"access_token":"` + botToken + `","token_type":"bot","team":{"id":"T1","name":"Example"}}`
)

// noSecretIn fails if s holds anything that must not be shown.
func noSecretIn(t *testing.T, what, s string) {
	t.Helper()
	for _, secret := range []string{configToken, clientSecret, createdToken, botToken, oauthCode, "the-signing-secret", "the-verification-token"} {
		if strings.Contains(s, secret) {
			t.Errorf("%s holds %q: %s", what, secret, s)
		}
	}
}

// answering is a stand-in for Slack that gives every call one answer, and
// the number of calls it has had.
func answering(t *testing.T, status int, body string) (apiURL string, calls *int) {
	t.Helper()
	calls = new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		*calls++
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/api/", calls
}

func create(apiURL, token string) (CreatedApp, error) {
	return CreateApp(context.Background(), apiURL, token, CurrentSpec(), false, testRedirect)
}

// A Slack App is created, its install link is made, and the code is
// exchanged, each with the same redirect address. The configuration token
// is in one header of one request.
func TestCreateInstallExchange(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, err := url.ParseQuery(string(body))
		if err != nil {
			t.Error(err)
		}
		if r.Method != http.MethodPost || r.URL.RawQuery != "" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Errorf("%s %s, %s", r.Method, r.URL, r.Header.Get("Content-Type"))
		}
		if !r.Close {
			t.Error("the connection is kept, and net/http would log what the server sends on it")
		}
		calls = append(calls, r.URL.Path)
		auth := r.Header.Get("Authorization")
		r.Header.Del("Authorization")
		noSecretIn(t, "a header", fmt.Sprint(r.Header))
		var want url.Values
		switch r.URL.Path {
		case "/api/apps.manifest.create":
			if auth != "Bearer "+configToken {
				t.Errorf("Authorization %q", auth)
			}
			want = url.Values{"manifest": {CurrentSpec().redirectManifest(false, testRedirect)}, "generate_app_token": {"true"}}
			_, _ = io.WriteString(w, createAnswer)
		case "/api/oauth.v2.access":
			if auth != "" {
				t.Errorf("Authorization %q", auth)
			}
			want = url.Values{"client_id": {"1.2"}, "client_secret": {clientSecret}, "code": {oauthCode}, "redirect_uri": {testRedirect}}
			_, _ = io.WriteString(w, exchangeAnswer)
		}
		if !reflect.DeepEqual(form, want) {
			t.Errorf("%s was sent %v, want %v", r.URL.Path, form, want)
		}
	}))
	defer srv.Close()

	app, err := create(srv.URL+"/api/", configToken)
	if err != nil {
		t.Fatal(err)
	}
	if app.ID != "A1" || app.Workspace != "example" || app.AppToken() != createdToken {
		t.Errorf("app %v, and its token is right: %v", app, app.AppToken() == createdToken)
	}

	install, err := url.Parse(app.InstallURL("a state&more"))
	if err != nil {
		t.Fatal(err)
	}
	if install.Scheme+"://"+install.Host+install.Path != "https://slack.com/oauth/v2/authorize" {
		t.Errorf("install address %s", install)
	}
	want := url.Values{"client_id": {"1.2"}, "scope": {"commands,chat:write"}, "redirect_uri": {testRedirect}, "state": {"a state&more"}}
	if q := install.Query(); !reflect.DeepEqual(q, want) {
		t.Errorf("install parameters %v, want %v", q, want)
	}
	if q, _ := url.Parse(app.InstallURL("another")); q.Query().Get("state") != "another" {
		t.Errorf("a second install address keeps the first state: %s", q)
	}

	bot, orgLevel, err := app.Exchange(context.Background(), srv.URL+"/api/", oauthCode)
	if err != nil || bot != botToken || orgLevel {
		t.Errorf("the bot token is right: %v, error %v", bot == botToken, err)
	}
	if want := []string{"/api/apps.manifest.create", "/api/oauth.v2.access"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
}

// The icon goes to Slack as a file, with the configuration token in one
// header, and no error repeats the token.
func TestSetIcon(t *testing.T) {
	const icon = "\x89PNG, an image"
	answer := `{"ok":true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/apps.icon.set" || r.Header.Get("Authorization") != "Bearer "+configToken {
			t.Errorf("%s %s, and the right token: %v", r.Method, r.URL, r.Header.Get("Authorization") == "Bearer "+configToken)
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		got, _ := io.ReadAll(file)
		if string(got) != icon || header.Filename != "icon.png" || header.Header.Get("Content-Type") != "image/png" {
			t.Errorf("the file is %q, %v", got, header.Header)
		}
		if want := (url.Values{"app_id": {"A1"}}); !reflect.DeepEqual(r.PostForm, want) {
			t.Errorf("sent %v, want %v", r.PostForm, want)
		}
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	set := func() error { return SetIcon(context.Background(), srv.URL+"/api/", configToken, "A1", []byte(icon)) }
	if err := set(); err != nil {
		t.Error(err)
	}
	answer = `{"ok":false,"error":"invalid_icon_size","errors":[{"message":"not with ` + configToken + `"}]}`
	err := set()
	if err == nil || !strings.HasPrefix(err.Error(), "slack apps.icon.set: invalid_icon_size") {
		t.Fatalf("error %v", err)
	}
	noSecretIn(t, "the error", err.Error())
}

// For a whole organisation, the manifest allows its install, the address of
// the install page names no workspace, and Slack's answer has no team.
func TestCreateForOrg(t *testing.T) {
	var manifest string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/apps.manifest.create" {
			manifest = r.PostFormValue("manifest")
			_, _ = io.WriteString(w, strings.Replace(createAnswer, "chat:write", "chat:write&team=T1", 1))
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"access_token":"`+botToken+`","token_type":"bot","team":null,"enterprise":{"id":"E1","name":"Acme"},"is_enterprise_install":true}`)
	}))
	defer srv.Close()
	app, err := CreateApp(context.Background(), srv.URL+"/api/", configToken, CurrentSpec(), true, testRedirect)
	if err != nil {
		t.Fatal(err)
	}
	if want := CurrentSpec().redirectManifest(true, testRedirect); manifest != want || !strings.Contains(manifest, `"org_deploy_enabled":true`) {
		t.Errorf("the manifest is %s, want %s", manifest, want)
	}
	u, err := url.Parse(app.InstallURL("s"))
	if err != nil {
		t.Fatal(err)
	}
	if q := u.Query(); !app.OrgLevel || q.Has("team") || q.Get("state") != "s" {
		t.Errorf("for the organisation: %v, and its install address is %s", app.OrgLevel, u)
	}
	if bot, orgLevel, err := app.Exchange(context.Background(), srv.URL+"/api/", oauthCode); err != nil || bot != botToken || !orgLevel {
		t.Errorf("the bot token is right: %v, for the organisation: %v, error %v", bot == botToken, orgLevel, err)
	}
}

// Setting the parameters replaces any the address already has.
func TestInstallURLReplacesParameters(t *testing.T) {
	const had = "chat:write&state=old&redirect_uri=https%3A%2F%2Fold.example"
	api, _ := answering(t, http.StatusOK, strings.Replace(createAnswer, "chat:write", had, 1))
	app, err := create(api, configToken)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(app.InstallURL("new"))
	if err != nil {
		t.Fatal(err)
	}
	if q := u.Query(); !reflect.DeepEqual(q["state"], []string{"new"}) || !reflect.DeepEqual(q["redirect_uri"], []string{testRedirect}) {
		t.Errorf("install parameters %v", q)
	}
}

// However a created Slack App is held, printing, logging or encoding its
// holder shows nothing secret.
func TestCreatedAppHidesItsSecrets(t *testing.T) {
	api, _ := answering(t, http.StatusOK, createAnswer)
	app, err := create(api, configToken)
	if err != nil {
		t.Fatal(err)
	}
	type holder struct {
		app     CreatedApp
		pointer *CreatedApp
		list    []CreatedApp
		byName  map[string]CreatedApp
		App     CreatedApp
	}
	h := holder{app, &app, []CreatedApp{app}, map[string]CreatedApp{"a": app}, app}
	for name, v := range map[string]any{"app": app, "pointer": &app, "holder": h, "holder's pointer": &h, "list": h.list, "map": h.byName} {
		t.Run(name, func(t *testing.T) {
			var shown bytes.Buffer
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
				_, _ = fmt.Fprintf(&shown, verb+"\n", v)
			}
			slog.New(slog.NewTextHandler(&shown, nil)).Info("created", "v", v)
			slog.New(slog.NewJSONHandler(&shown, nil)).Info("created", "v", v)
			data, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			shown.Write(data)
			if !strings.Contains(shown.String(), "A1") {
				t.Errorf("the Slack App is not named: %s", shown.String())
			}
			noSecretIn(t, "what is shown", shown.String())
			for _, secret := range []string{clientSecret, createdToken} {
				if strings.Contains(shown.String(), fmt.Sprintf("%x", secret)) {
					t.Errorf("%q is shown in hex", secret)
				}
			}
		})
	}
}

// A token that is certain to be of the wrong kind is not sent anywhere.
func TestCreateAppRefusesATokenItself(t *testing.T) {
	const appsOwn = "This token belongs to a Slack App that already exists. It is not a configuration token. Generate one as step 1 says, and copy its access token."
	for token, want := range map[string]string{
		"":                       "No token was entered. Paste the access token.",
		"xoxe-1-refresh":         "This is the refresh token. Copy the access token instead, which starts with xoxe.xoxp-.",
		"xoxb-1":                 appsOwn,
		"xapp-1":                 appsOwn,
		"xoxp-1":                 appsOwn,
		"xoxe.xoxp-1\nxoxe-1-ab": "Slack does not recognise this token. It may be cut short, or have quotes or spaces around it. Copy the access token again.",
	} {
		t.Run(token, func(t *testing.T) {
			api, calls := answering(t, http.StatusOK, createAnswer)
			app, err := create(api, token)
			if err == nil || !reflect.DeepEqual(app, CreatedApp{}) {
				t.Fatalf("app %v, error %v", app, err)
			}
			if *calls != 0 {
				t.Errorf("%d calls", *calls)
			}
			if got := CreateReason(err); got != want {
				t.Errorf("reason %q, want %q", got, want)
			}
			if token != "" && strings.Contains(err.Error(), token) {
				t.Errorf("the error holds the token: %v", err)
			}
		})
	}
}

func TestCreateAppFailures(t *testing.T) {
	const (
		unknown  = "Slack does not recognise this token. It may be cut short, or have quotes or spaces around it. Copy the access token again."
		revoked  = "This configuration token no longer works: it was deleted. Generate a new one and paste its access token."
		kind     = "Slack does not accept this kind of token for creating a Slack App. Copy the access token under Your App Configuration Tokens, which starts with xoxe.xoxp-."
		tooSoon  = "Slack lets a configuration token create a Slack App about once a minute. Wait a minute, then paste the token again. If api.slack.com/apps already lists a new Slack App named PullCue, an earlier click created it: delete it first."
		byHand   = " Nothing was created. Create the Slack App by hand instead."
		mayExist = " A Slack App may have been created all the same. If api.slack.com/apps lists a new one named PullCue, delete it, then try again."
		unread   = "Slack reported a fault of its own: an answer that could not be read." + mayExist
	)
	refused := func(code string) string { return `{"ok":false,"error":"` + code + `"}` }
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"invalid_auth", 200, refused("invalid_auth"), unknown},
		{"not_authed", 200, refused("not_authed"), unknown},
		{"token_expired", 200, refused("token_expired"), "This configuration token has expired. One lasts 12 hours. Generate a new one and paste its access token."},
		{"token_revoked", 200, refused("token_revoked"), revoked},
		{"account_inactive", 200, refused("account_inactive"), revoked},
		{"not_allowed_token_type", 200, refused("not_allowed_token_type"), kind},
		{"missing_scope", 200, refused("missing_scope"), kind},
		{"enterprise_is_restricted", 200, refused("enterprise_is_restricted"), "This token is for a whole Enterprise Grid organisation, and Slack does not accept one here. Generate a token for one of its workspaces instead."},
		{"ratelimited", 200, refused("ratelimited"), tooSoon},
		{"HTTP 429", 429, "", tooSoon},
		{"HTTP 429 with a code", 429, refused("ratelimited"), tooSoon},
		{"invalid_manifest", 200, `{"ok":false,"error":"invalid_manifest","errors":[{"message":"Interactivity requires a Request URL.","pointer":"/settings/interactivity"},{"message":"Something else"}]}`,
			"Slack refused PullCue's settings for the Slack App: Interactivity requires a Request URL (/settings/interactivity); Something else." + byHand},
		{"invalid_manifest without a list", 200, refused("invalid_manifest"), "Slack refused PullCue's settings for the Slack App: invalid_manifest." + byHand},
		{"invalid_manifest with another list", 200, `{"ok":false,"error":"invalid_manifest","errors":["no"]}`, "Slack refused PullCue's settings for the Slack App: invalid_manifest." + byHand},
		{"internal_error", 200, refused("internal_error"), "Slack reported a fault of its own: internal_error." + mayExist},
		{"internal_error with HTTP 500", 500, refused("internal_error"), "Slack reported a fault of its own: internal_error." + mayExist},
		{"fatal_error", 200, refused("fatal_error"), "Slack reported a fault of its own: fatal_error." + mayExist},
		{"service_unavailable", 200, refused("service_unavailable"), "Slack reported a fault of its own: service_unavailable." + mayExist},
		{"failed_generating_app_token", 200, refused("failed_generating_app_token"), "Slack reported a fault of its own: failed_generating_app_token." + mayExist},
		{"another code with HTTP 500", 500, refused("no_permission"), "Slack reported a fault of its own: no_permission." + mayExist},
		{"HTTP 503", 503, "<html>", "Slack reported a fault of its own: HTTP 503." + mayExist},
		{"another code", 200, refused("no_permission"), "Slack did not create the Slack App. Its answer was no_permission. Try again, or create the Slack App by hand instead."},
		{"HTTP 404", 404, "", "Slack did not create the Slack App. Its answer was HTTP 404. Try again, or create the Slack App by hand instead."},
		{"not JSON", 200, "<html>", unread},
		{"the longest code", 200, refused(strings.Repeat("a", 64)), "Slack did not create the Slack App. Its answer was " + strings.Repeat("a", 64) + ". Try again, or create the Slack App by hand instead."},
		{"a longer code", 200, refused(strings.Repeat("a", 65)), unread},
		{"a code that is not one", 200, refused(configToken), unread},
		{"another shape", 200, `{"ok":true,"credentials":[]}`, unread},
		{"too long", 200, `{"pad":"` + strings.Repeat("x", maxAnswer) + `",` + createAnswer[1:], unread},
	} {
		t.Run(tt.name, func(t *testing.T) {
			api, calls := answering(t, tt.status, tt.body)
			app, err := create(api, configToken)
			if err == nil || !reflect.DeepEqual(app, CreatedApp{}) {
				t.Fatalf("app %v, error %v", app, err)
			}
			if *calls != 1 {
				t.Errorf("%d calls", *calls)
			}
			if got := CreateReason(err); got != tt.want {
				t.Errorf("reason\n%q\nwant\n%q", got, tt.want)
			}
			noSecretIn(t, "the error", err.Error())
		})
	}
}

// When Slack's answer lacks something, or its install address is not
// Slack's, the Slack App is named and nothing secret comes with it.
func TestCreateAppIncomplete(t *testing.T) {
	const authorize = "https://slack.com/oauth/v2/authorize?client_id=1.2&scope=commands,chat:write"
	for name, change := range map[string][2]string{
		"no app-level token": {createdToken, ""},
		"no client ID":       {`"client_id":"1.2"`, `"client_id":""`},
		"no client secret":   {clientSecret, ""},
		"no address":         {authorize, ""},
		"not HTTPS":          {authorize, "http://slack.com/oauth/v2/authorize"},
		"another host":       {authorize, "https://slack.com.example/oauth/v2/authorize"},
		"a subdomain":        {authorize, "https://example.slack.com/oauth/v2/authorize"},
		"another port":       {authorize, "https://slack.com:8443/oauth/v2/authorize"},
		"a user name":        {authorize, "https://slack.com@slack.com/oauth/v2/authorize"},
		"a script":           {authorize, "javascript:alert(1)"},
		"no host":            {authorize, "https:slack.com/oauth"},
		"not an address":     {authorize, "https://slack.com/%zz"},
	} {
		t.Run(name, func(t *testing.T) {
			api, _ := answering(t, http.StatusOK, strings.Replace(createAnswer, change[0], change[1], 1))
			app, err := create(api, configToken)
			if err == nil {
				t.Fatal("no error")
			}
			if !reflect.DeepEqual(app, CreatedApp{ID: "A1", Workspace: "example"}) {
				t.Errorf("app %v has more than its ID and workspace", app)
			}
			want := "Slack created a Slack App, but its answer lacked what PullCue needs to finish. Delete the Slack App, then try again or create it by hand."
			if got := CreateReason(err); got != want {
				t.Errorf("reason %q", got)
			}
			noSecretIn(t, "the error", err.Error())
		})
	}
}

func TestExchangeFailures(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"a used code", 200, `{"ok":false,"error":"invalid_code"}`, "invalid_code"},
		{"HTTP 500", 500, "", "HTTP 500"},
		{"too many calls", 429, "", "ratelimited"},
		{"not JSON", 200, "<html>", "an answer that could not be read"},
		{"no bot token", 200, `{"ok":true,"authed_user":{"access_token":"xoxp-1"}}`, "its answer held none"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			createAPI, _ := answering(t, http.StatusOK, createAnswer)
			app, err := create(createAPI, configToken)
			if err != nil {
				t.Fatal(err)
			}
			api, _ := answering(t, tt.status, tt.body)
			bot, _, err := app.Exchange(context.Background(), api, oauthCode)
			if err == nil || bot != "" {
				t.Fatalf("error %v, and a bot token: %v", err, bot != "")
			}
			want := "Slack did not hand over the bot token: " + tt.want + ". Click Install again. Slack gives a new code each time."
			if got := ExchangeReason(err); got != want {
				t.Errorf("reason %q, want %q", got, want)
			}
			noSecretIn(t, "the error", err.Error())
		})
	}
}

// createdApp is what an exchange needs of a created Slack App.
func createdApp() CreatedApp {
	return CreatedApp{install: func() install {
		return install{clientID: "1.2", clientSecret: clientSecret, redirect: testRedirect}
	}}
}

// checkUnreached checks the errors of both calls when no complete answer
// came, each call given timeout. The reason for the first names cause, then
// says advice.
func checkUnreached(t *testing.T, timeout time.Duration, apiURL, cause, advice string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, err := CreateApp(ctx, apiURL, configToken, CurrentSpec(), false, testRedirect)
	if err == nil {
		t.Fatal("no error")
	}
	reason := CreateReason(err)
	if !strings.HasPrefix(reason, "Slack could not be reached: ") || !strings.HasSuffix(reason, cause+". "+advice) {
		t.Errorf("reason %q", reason)
	}
	noSecretIn(t, "the error", err.Error()+reason)

	ctx, cancel = context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, _, err = createdApp().Exchange(ctx, apiURL, oauthCode)
	if err == nil {
		t.Fatal("no error from the exchange")
	}
	if reason := ExchangeReason(err); !strings.Contains(reason, cause) {
		t.Errorf("reason %q", reason)
	}
	noSecretIn(t, "the exchange's error", err.Error()+ExchangeReason(err))
}

// The advice when Slack cannot have had the request, and when it may have.
const (
	notSent      = "Try again in a moment."
	mayBeCreated = "A Slack App may have been created all the same. If api.slack.com/apps lists a new one named PullCue, delete it, then try again."
)

// Without a connection nothing was sent, so nothing was created.
func TestCreateNotConnected(t *testing.T) {
	quiet := log.New(io.Discard, "", 0)
	t.Run("refused", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		checkUnreached(t, time.Minute, srv.URL+"/api/", "connection refused", notSent)
	})
	t.Run("untrusted certificate", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(http.NotFoundHandler())
		srv.Config.ErrorLog = quiet
		srv.StartTLS()
		defer srv.Close()
		checkUnreached(t, time.Minute, srv.URL+"/api/", "certificate signed by unknown authority", notSent)
	})
	t.Run("out of time before the call", func(t *testing.T) {
		api, calls := answering(t, http.StatusOK, createAnswer)
		checkUnreached(t, 0, api, "context deadline exceeded", notSent)
		if *calls != 0 {
			t.Errorf("%d calls", *calls)
		}
	})
	t.Run("out of time while connecting", func(t *testing.T) {
		// It accepts connections and never answers the TLS handshake.
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = l.Close() }()
		checkUnreached(t, 50*time.Millisecond, "https://"+l.Addr().String()+"/api/", "context deadline exceeded", notSent)
	})
}

// Once connected, a call without a complete answer may have created one.
func TestCreateLosesTheAnswer(t *testing.T) {
	const lost = "no complete answer came back"
	drop := func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		panic(http.ErrAbortHandler)
	}
	for name, h := range map[string]http.HandlerFunc{
		"no answer": drop,
		"cut off partway": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			_, _ = io.WriteString(w, createAnswer[:50])
		},
		// net/http would quote this one.
		"malformed": func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = io.WriteString(conn, r.Header.Get("Authorization")+r.PostForm.Get("client_secret")+r.PostForm.Get("code")+"\r\n\r\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(h)
			defer srv.Close()
			checkUnreached(t, time.Minute, srv.URL+"/api/", lost, mayBeCreated)
		})
	}
	t.Run("HTTP/2", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ProtoMajor != 2 {
				t.Errorf("the call used %s", r.Proto)
			}
			drop(w, r)
		}))
		srv.EnableHTTP2 = true
		srv.StartTLS()
		defer srv.Close()
		// The same client, trusting the server's certificate.
		transport := createClient.Transport
		defer func() { createClient.Transport = transport }()
		trusting := transport.(*http.Transport).Clone()
		trusting.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
		createClient.Transport = trusting
		checkUnreached(t, time.Minute, srv.URL+"/api/", lost, mayBeCreated)
	})
	t.Run("out of time", func(t *testing.T) {
		done := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-done }))
		defer srv.Close()
		defer close(done)
		checkUnreached(t, 200*time.Millisecond, srv.URL+"/api/", lost+" in time", mayBeCreated)
	})
}

// A refused manifest's messages cannot repeat what was sent, whether the
// secret was pasted alone or in quotes.
func TestErrorsRepeatNoSecret(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		sent := fmt.Sprintf("%q %s %s", r.Header.Get("Authorization"), r.PostForm.Get("client_secret"), r.PostForm.Get("code"))
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_manifest",
			"errors": []map[string]string{{"message": sent, "pointer": sent}}})
	}))
	defer srv.Close()
	for _, token := range []string{configToken, `"` + configToken + `"`} {
		_, err := create(srv.URL+"/api/", token)
		if err == nil || strings.Count(err.Error(), "[secret]") != 2 {
			t.Fatalf("error %v", err)
		}
		noSecretIn(t, "the error", err.Error()+CreateReason(err))
	}
	_, _, err := createdApp().Exchange(context.Background(), srv.URL+"/api/", oauthCode)
	if err == nil || strings.Count(err.Error(), "[secret]") != 4 {
		t.Fatalf("error %v", err)
	}
	noSecretIn(t, "the exchange's error", err.Error()+ExchangeReason(err))
}

// No redirect is followed, whichever kind, so nothing reaches the address
// it names.
func TestCreateFollowsNoRedirect(t *testing.T) {
	other, calls := answering(t, http.StatusOK, createAnswer)
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		srv := httptest.NewServer(http.RedirectHandler(other, status))
		_, err := create(srv.URL+"/api/", configToken)
		_, _, err2 := createdApp().Exchange(context.Background(), srv.URL+"/api/", oauthCode)
		srv.Close()
		if err == nil || err2 == nil {
			t.Fatalf("HTTP %d: errors %v and %v", status, err, err2)
		}
		want := fmt.Sprintf("Slack did not create the Slack App. Its answer was HTTP %d. Try again, or create the Slack App by hand instead.", status)
		if got := CreateReason(err); got != want {
			t.Errorf("reason %q", got)
		}
	}
	if *calls != 0 {
		t.Errorf("%d calls reached the other address", *calls)
	}
}

func TestCreateReasonOfAnotherError(t *testing.T) {
	want := "Slack did not create the Slack App. Its answer was odd. Try again, or create the Slack App by hand instead."
	if got := CreateReason(errors.New("odd")); got != want {
		t.Errorf("reason %q", got)
	}
}
