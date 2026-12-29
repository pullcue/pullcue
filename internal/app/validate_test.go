// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/slackapp"
)

const fullRegistration = `{"slug":"pullcue","owner":{"login":"pullcue"},
	"permissions":{"metadata":"read","pull_requests":"read","checks":"read","statuses":"read","actions":"read","members":"read"},
	"events":["check_run","organization","pull_request","pull_request_review","status","workflow_run"]}`

func TestValidateGitHub(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		status   int
		body     string
		wantErr  bool
		wantLogs []string
		notLogs  []string
	}{
		{"matching", 200, fullRegistration, false, []string{"GitHub App checked, it has every permission that PullCue needs"}, []string{"WARN"}},
		{"missing an event", 200, strings.Replace(fullRegistration, `"status",`, "", 1), false,
			[]string{"WARN", "event status"}, []string{"registration checked"}},
		{"credentials refused", 401, `{"message":"A JSON web token could not be decoded"}`, true, nil, nil},
		{"GitHub failing", 502, ``, false, []string{"WARN", "could not read"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
					t.Errorf("%s %s: not called as the app", r.Method, r.URL.Path)
				}
				// The installations are listed only when the setup page
				// may show them.
				if r.URL.Path != "/app" {
					t.Errorf("%s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer srv.Close()
			var buf bytes.Buffer
			log := slog.New(slog.NewTextHandler(&buf, nil))
			err := validateGitHub(context.Background(), log, githubapp.NewApp(1, key, srv.URL, srv.URL+"/graphql", time.Now))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v", err)
			}
			if err != nil && !strings.Contains(err.Error(), "PULLCUE_GITHUB_PRIVATE_KEY") {
				t.Errorf("the error does not say what to check: %v", err)
			}
			for _, s := range tt.wantLogs {
				if !strings.Contains(buf.String(), s) {
					t.Errorf("log lacks %q:\n%s", s, buf.String())
				}
			}
			for _, s := range tt.notLogs {
				if strings.Contains(buf.String(), s) {
					t.Errorf("log has %q:\n%s", s, buf.String())
				}
			}
		})
	}
}

func TestValidateSlack(t *testing.T) {
	const (
		workspace = `{"ok":true,"team":"Example","user":"pull_cue","team_id":"T1","user_id":"U0BOT","bot_id":"B1","is_enterprise_install":false}`
		appAuth   = `{"ok":true,"app_id":"A1","app_name":"PullCue"}`
		scopes    = "commands,chat:write,reactions:write,users:read,channels:read,groups:read,channels:join,usergroups:read"
		noAccess  = `{"ok":false,"error":"team_access_not_granted"}`
	)
	type answer struct {
		status int
		body   string
	}
	ok := answer{200, `{"ok":true}`}
	tests := []struct {
		name     string
		appToken string
		auth     answer
		appAuth  answer
		open     answer
		scopes   string
		botInfo  string // the answer to bots.info, if not the usual one
		wantErr  string
		wantLogs []string
		notLogs  []string
	}{
		{"workspace", "", answer{200, workspace}, ok, ok, scopes, "", "",
			[]string{"Slack App checked, bot token accepted", "workspace install", "workspace_id=T1", "slack_app=A1"}, []string{"WARN"}},
		{"org-level", "", answer{200, `{"ok":true,"user_id":"U0BOT","bot_id":"B1","enterprise_id":"E1","is_enterprise_install":true}`}, ok, ok, scopes, "", "",
			[]string{"Slack App checked, bot token accepted", "org-level install", "enterprise=E1", "slack_app=A1"}, []string{"WARN"}},
		{"no bot ID", "", answer{200, `{"ok":true,"team_id":"T1","user_id":"U0BOT"}`}, ok, ok, scopes, "", "",
			[]string{"WARN", "could not read the Slack App's ID", "Slack App checked, bot token accepted", "workspace_id=T1"}, nil},
		{"app's ID refused", "", answer{200, workspace}, ok, ok, scopes, noAccess, "",
			[]string{"WARN", "could not read the Slack App's ID", "will not link to its Home tab", "from the same Slack App", "team_access_not_granted", "Slack App checked, bot token accepted"}, nil},
		{"app's ID refused to an org-level install", "", answer{200, `{"ok":true,"user_id":"U0BOT","bot_id":"B1","enterprise_id":"E1","is_enterprise_install":true}`}, ok, ok, scopes, noAccess, "",
			[]string{"WARN", "could not read the Slack App's ID", "from the same Slack App", "team_access_not_granted", "org-level install"}, []string{"Home tab"}},
		{"bot token refused", "", answer{200, `{"ok":false,"error":"invalid_auth"}`}, ok, ok, "", "", "PULLCUE_SLACK_BOT_TOKEN", nil, nil},
		{"Slack failing", "", answer{503, ``}, ok, ok, "", "", "", []string{"WARN", "could not check the Slack install model"}, []string{"Slack App checked, bot token accepted"}},
		{"both tokens accepted", "xapp-test", answer{200, workspace}, answer{200, appAuth}, ok, scopes, "", "",
			[]string{"Slack App checked, bot token accepted", "slack_app=A1"}, []string{"WARN"}},
		{"app-level token refused", "xapp-test", answer{200, workspace}, answer{200, appAuth}, answer{200, `{"ok":false,"error":"invalid_auth"}`}, scopes,
			"", "PULLCUE_SLACK_APP_TOKEN", nil, nil},
		{"app-level token without connections:write", "xapp-test", answer{200, workspace}, answer{200, appAuth},
			answer{200, `{"ok":false,"error":"missing_scope","needed":"connections:write"}`}, scopes, "", "connections:write", nil, nil},
		{"tokens swapped", "xapp-test", answer{200, workspace}, answer{200, appAuth}, answer{200, `{"ok":false,"error":"not_allowed_token_type"}`}, scopes,
			"", "swapped", nil, nil},
		{"app-level token not checked", "xapp-test", answer{200, workspace}, answer{200, appAuth}, answer{503, ``}, scopes, "", "",
			[]string{"WARN", "could not check the Slack app-level token", "Slack App checked, bot token accepted"}, nil},
		{"tokens of two apps", "xapp-test", answer{200, workspace}, answer{200, `{"ok":true,"app_id":"A2"}`}, ok, scopes, "", "",
			[]string{"WARN", "different Slack Apps", "Slack App checked, bot token accepted", "slack_app=A1"}, nil},
		{"a scope missing", "xapp-test", answer{200, workspace}, answer{200, appAuth}, ok, "commands,chat:write,users:read", "", "",
			[]string{"WARN", "reactions:write", "Slack App checked, bot token accepted"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				auth := r.Header.Get("Authorization")
				var a answer
				switch {
				case r.URL.Path == "/api/bots.info":
					a = answer{200, cmp.Or(tt.botInfo, `{"ok":true,"bot":{"id":"B1","app_id":"A1","name":"PullCue"}}`)}
				case r.URL.Path == "/api/auth.test" && auth == "Bearer xoxb-test":
					w.Header().Set("X-OAuth-Scopes", tt.scopes)
					a = tt.auth
				case r.URL.Path == "/api/auth.test" && auth == "Bearer xapp-test":
					a = tt.appAuth
				case r.URL.Path == "/api/apps.connections.open" && auth == "Bearer xapp-test":
					a = tt.open
				default:
					t.Errorf("%s %s with %q", r.Method, r.URL.Path, auth)
				}
				w.WriteHeader(a.status)
				_, _ = io.WriteString(w, a.body)
			}))
			defer srv.Close()
			var buf bytes.Buffer
			log := slog.New(slog.NewTextHandler(&buf, nil))
			c := slackapp.NewClient("xoxb-test", srv.URL+"/api/")
			err := validateSlack(context.Background(), log, c, tt.appToken)
			if (err != nil) != (tt.wantErr != "") {
				t.Fatalf("err = %v", err)
			}
			if err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("the error does not say %q: %v", tt.wantErr, err)
			}
			for _, s := range tt.wantLogs {
				if !strings.Contains(buf.String(), s) {
					t.Errorf("log lacks %q:\n%s", s, buf.String())
				}
			}
			for _, s := range tt.notLogs {
				if strings.Contains(buf.String(), s) {
					t.Errorf("log has %q:\n%s", s, buf.String())
				}
			}
			for _, secret := range []string{"xoxb-test", "xapp-test"} {
				if strings.Contains(buf.String(), secret) || (err != nil && strings.Contains(err.Error(), secret)) {
					t.Errorf("the log or the error shows %s", secret)
				}
			}
		})
	}
}

// With the setup token set, the check also lists the installations and
// counts their repositories, for the setup page.
func TestCheckGitHubInstallations(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var listed int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app":
			_, _ = io.WriteString(w, fullRegistration)
		case "/app/installations":
			listed++
			_, _ = io.WriteString(w, `[]`)
		default:
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	gh := githubapp.NewApp(1, key, srv.URL, srv.URL+"/graphql", time.Now)
	if c := checkGitHub(context.Background(), gh, false); !c.Accepted() || c.Installations != nil || listed != 0 {
		t.Errorf("without installations: %+v, listed %d times", c, listed)
	}
	if c := checkGitHub(context.Background(), gh, true); !c.Accepted() || c.Installations == nil || listed != 1 {
		t.Errorf("with installations: %+v, listed %d times", c, listed)
	}
}
