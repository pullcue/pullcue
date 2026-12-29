// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	testCode         = "the-one-time-code"
	testPEM          = "-----BEGIN RSA PRIVATE KEY-----\nMIIthekey\n-----END RSA PRIVATE KEY-----\n"
	testClientSecret = "the-client-secret"
	testHook         = "the-webhook-secret"
)

// conversionAnswer is GitHub's answer to a conversion, with the webhook
// secret as given, which may be null.
func conversionAnswer(webhookSecret string) string {
	return fmt.Sprintf(`{"id":42,"slug":"pullcue-example-org","node_id":"x","name":"PullCue example-org",
		"owner":{"login":"example-org","id":9,"type":"Organization"},
		"html_url":"https://github.com/apps/pullcue-example-org",
		"permissions":{"metadata":"read"},"events":["pull_request"],
		"client_id":"Iv1.abc","client_secret":%q,"webhook_secret":%s,"pem":%q}`,
		testClientSecret, webhookSecret, testPEM)
}

// registrarFake serves the conversion with the given status and body, and
// checks the request.
func registrarFake(t *testing.T, status int, body string) *Registrar {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/app-manifests/"+testCode+"/conversions" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		if a := r.Header.Get("Authorization"); a != "" {
			t.Errorf("Authorization %q sent", a)
		}
		if r.Header.Get("User-Agent") == "" || r.Header.Get("X-GitHub-Api-Version") == "" {
			t.Errorf("headers %v", r.Header)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return NewRegistrar(srv.URL + "/")
}

// noSecretIn fails if s holds the code or any credential.
func noSecretIn(t *testing.T, what, s string) {
	t.Helper()
	for _, secret := range []string{testCode, testClientSecret, testHook, "MIIthekey", "Iv1.abc"} {
		if strings.Contains(s, secret) {
			t.Errorf("%s holds %q: %s", what, secret, s)
		}
	}
}

func TestConvertCreated(t *testing.T) {
	r := registrarFake(t, http.StatusCreated, conversionAnswer(fmt.Sprintf("%q", testHook)))
	app, err := r.Convert(context.Background(), testCode)
	if err != nil {
		t.Fatal(err)
	}
	want := CreatedApp{
		ID: 42, Slug: "pullcue-example-org", Name: "PullCue example-org",
		Owner:    Account{ID: 9, Login: "example-org", Type: "Organization"},
		HTMLURL:  "https://github.com/apps/pullcue-example-org",
		ClientID: "Iv1.abc", ClientSecret: testClientSecret, WebhookSecret: testHook, PEM: testPEM,
	}
	if app != want {
		t.Errorf("app = %#v", app) // GoString hides the credentials
		if app.ClientID != want.ClientID || app.ClientSecret != want.ClientSecret ||
			app.WebhookSecret != want.WebhookSecret || app.PEM != want.PEM {
			t.Error("the credentials differ")
		}
	}

	// Neither fmt nor the log shows a credential.
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("created", "app", app)
	for _, s := range []string{fmt.Sprint(app), fmt.Sprintf("%v %+v %#v %s", app, app, app, app), buf.String()} {
		noSecretIn(t, "the formatted app", s)
		if !strings.Contains(s, "pullcue-example-org") {
			t.Errorf("the app is not named: %s", s)
		}
	}
}

func TestConvertRefused(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"unknown or used code", http.StatusNotFound, `{"message":"Not Found"}`},
		{"validation failed", http.StatusUnprocessableEntity, `{"message":"Validation Failed"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := registrarFake(t, tt.status, tt.body)
			app, err := r.Convert(context.Background(), testCode)
			if err == nil {
				t.Fatalf("no error, app %v", app)
			}
			e, ok := errors.AsType[*Error](err)
			if !ok || e.Status != tt.status || e.Path != "/app-manifests/{code}/conversions" {
				t.Errorf("error %#v", err)
			}
			if app != (CreatedApp{}) {
				t.Errorf("app %v", app)
			}
			noSecretIn(t, "the error", err.Error())
		})
	}
}

func TestConvertWithoutWebhookSecret(t *testing.T) {
	for _, secret := range []string{"null", `""`} {
		t.Run(secret, func(t *testing.T) {
			r := registrarFake(t, http.StatusCreated, conversionAnswer(secret))
			app, err := r.Convert(context.Background(), testCode)
			if !errors.Is(err, ErrNoWebhookSecret) {
				t.Fatalf("err = %v", err)
			}
			if app.ID != 42 || app.Slug != "pullcue-example-org" || app.HTMLURL == "" {
				t.Errorf("the app is not named: %v", app)
			}
			if app.ClientID != "" || app.ClientSecret != "" || app.WebhookSecret != "" || app.PEM != "" {
				t.Error("credentials were returned with the error")
			}
		})
	}
}

func TestConvertIncompleteOrUnreadable(t *testing.T) {
	incomplete := strings.Replace(conversionAnswer(fmt.Sprintf("%q", testHook)), `"pem":`, `"pem_gone":`, 1)
	noOwner := strings.Replace(conversionAnswer(fmt.Sprintf("%q", testHook)), `"owner":`, `"owner_gone":`, 1)
	for name, body := range map[string]string{"no key": incomplete, "no owner": noOwner, "not JSON": `{"id":42,`} {
		t.Run(name, func(t *testing.T) {
			r := registrarFake(t, http.StatusCreated, body)
			app, err := r.Convert(context.Background(), testCode)
			if err == nil {
				t.Fatal("no error")
			}
			if app.ClientSecret != "" || app.PEM != "" {
				t.Error("credentials were returned with the error")
			}
			noSecretIn(t, "the error", err.Error())
		})
	}
}

func TestConvertUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	_, err := NewRegistrar(srv.URL).Convert(context.Background(), testCode)
	if err == nil {
		t.Fatal("no error")
	}
	noSecretIn(t, "the error", err.Error())
	if !strings.Contains(err.Error(), "/app-manifests/{code}/conversions") {
		t.Errorf("the error does not name the call: %v", err)
	}
}

func TestConvertNoCode(t *testing.T) {
	if _, err := NewRegistrar("http://127.0.0.1:1").Convert(context.Background(), ""); err == nil {
		t.Error("an empty code was sent")
	}
}

func TestRegistrarAccount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get("Authorization"); a != "" {
			t.Errorf("Authorization %q sent", a)
		}
		switch r.URL.Path {
		case "/users/pullcue":
			_, _ = io.WriteString(w, `{"login":"pullcue","id":5,"type":"Organization"}`)
		case "/users/jane":
			_, _ = io.WriteString(w, `{"login":"jane","id":6,"type":"User"}`)
		case "/users/broken":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"API rate limit exceeded"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	r := NewRegistrar(srv.URL)
	ctx := context.Background()

	for login, typ := range map[string]string{"pullcue": "Organization", "jane": "User"} {
		acct, ok, err := r.Account(ctx, login)
		if err != nil || !ok || acct.Login != login || acct.Type != typ {
			t.Errorf("%s: %+v, %v, %v", login, acct, ok, err)
		}
	}
	if acct, ok, err := r.Account(ctx, "nobody"); err != nil || ok {
		t.Errorf("nobody: %+v, %v, %v", acct, ok, err)
	}
	if _, _, err := r.Account(ctx, "broken"); err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Errorf("broken: %v", err)
	}
}

// GitHub answers 404 at an enterprise's registration form only if there is no
// such enterprise. The page is asked for as anyone would open it, without the
// form's query, and no redirect is followed.
func TestNoSuchForm(t *testing.T) {
	var asked []string
	status := http.StatusNotFound
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.String())
		if r.Header.Get("Authorization") != "" || r.Header.Get("User-Agent") == "" {
			t.Errorf("headers %v", r.Header)
		}
		if status == http.StatusFound {
			w.Header().Set("Location", "/login")
		}
		w.WriteHeader(status)
	}))
	form := srv.URL + "/enterprises/acme/settings/apps/new?name=PullCue+acme"
	r := NewRegistrar(srv.URL)
	for _, tt := range []struct {
		status int
		want   bool
	}{{404, true}, {302, false}, {200, false}, {429, false}, {500, false}} {
		asked, status = nil, tt.status
		got, err := r.NoSuchForm(t.Context(), form)
		if got != tt.want || err != nil || len(asked) != 1 || asked[0] != "GET /enterprises/acme/settings/apps/new" {
			t.Errorf("%d: %v, %v, asked %q", tt.status, got, err, asked)
		}
	}
	srv.Close()
	if got, err := r.NoSuchForm(t.Context(), form); got || err == nil {
		t.Errorf("not reached: %v, %v", got, err)
	}
}
