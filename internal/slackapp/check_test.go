// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	checkBot = "xoxb-check-bot"
	checkApp = "xapp-check-app"

	checkWorkspace = `{"ok":true,"url":"https://example.slack.com/","team":"Example","user":"pull_cue","team_id":"T1","user_id":"U0BOT","bot_id":"B1","is_enterprise_install":false}`
	checkAppAuth   = `{"ok":true,"app_id":"A1","app_name":"PullCue"}`
	checkScopes    = "commands,chat:write,reactions:write,users:read,channels:read,groups:read,channels:join,usergroups:read"
)

// checkSlack stands in for Slack for the token checks. Each answer is
// chosen by the method and the token it was called with. A token that is
// neither of the two is answered as Slack answers a token it does not know.
type checkSlack struct {
	srv *httptest.Server
	// auth answers auth.test, keyed by token, with the scopes header in
	// scopes if it is not nil.
	auth   map[string]string
	scopes *string
	// open answers apps.connections.open, keyed by token.
	open map[string]string
	bot  string
	// status, if not zero, is the HTTP status of every answer.
	status int

	mu    sync.Mutex
	calls []string
}

func newCheckSlack(t *testing.T) *checkSlack {
	scopes := checkScopes
	s := &checkSlack{
		auth: map[string]string{
			checkBot: checkWorkspace,
			checkApp: checkAppAuth,
		},
		scopes: &scopes,
		open: map[string]string{
			checkApp: `{"ok":true,"url":"wss://wss.example/link/?ticket=t&app_id=x"}`,
			checkBot: `{"ok":false,"error":"not_allowed_token_type"}`,
		},
		bot: `{"ok":true,"bot":{"id":"B1","app_id":"A1","user_id":"U0BOT","name":"PullCue"}}`,
	}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/api/")
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" {
			_ = r.ParseForm()
			token = r.PostForm.Get("token")
		}
		s.mu.Lock()
		s.calls = append(s.calls, method+" "+token)
		s.mu.Unlock()
		if s.status != 0 {
			w.WriteHeader(s.status)
			return
		}
		body := `{"ok":false,"error":"invalid_auth"}`
		switch method {
		case "auth.test":
			if b, ok := s.auth[token]; ok {
				body = b
				if token == checkBot && s.scopes != nil {
					w.Header().Set("X-OAuth-Scopes", *s.scopes)
				}
			}
		case "apps.connections.open":
			if b, ok := s.open[token]; ok {
				body = b
			}
		case "bots.info":
			body = s.bot
		default:
			t.Errorf("unexpected call to %s", method)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *checkSlack) check(bot, app string) Check {
	return CheckTokens(context.Background(), s.srv.URL+"/api/", bot, app, CurrentSpec())
}

func (s *checkSlack) took() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func TestCheckBothAccepted(t *testing.T) {
	s := newCheckSlack(t)
	c := s.check(checkBot, checkApp)
	if !c.Bot.Accepted() || !c.App.Accepted() || c.Bot.Refused || c.App.Refused || !c.Working() {
		t.Fatalf("check %+v", c)
	}
	want := Install{TeamID: "T1", BotUserID: "U0BOT", BotID: "B1"}
	if c.Install != want || c.Install.Model() != "workspace install" {
		t.Errorf("install %+v", c.Install)
	}
	if c.Workspace != "Example" || c.BotName != "PullCue" || c.AppID != "A1" || c.TokenAppID != "A1" || c.OtherApps() {
		t.Errorf("workspace %q, bot %q, app %q, token's app %q", c.Workspace, c.BotName, c.AppID, c.TokenAppID)
	}
	if !reflect.DeepEqual(c.Scopes, strings.Split(checkScopes, ",")) || len(c.MissingScopes) != 0 || len(c.Problems()) != 0 {
		t.Errorf("scopes %q, missing %q, problems %q", c.Scopes, c.MissingScopes, c.Problems())
	}
	wantCalls := []string{"auth.test " + checkBot, "bots.info " + checkBot, "apps.connections.open " + checkApp, "auth.test " + checkApp}
	if got := s.took(); !reflect.DeepEqual(got, wantCalls) {
		t.Errorf("calls %q, want %q", got, wantCalls)
	}
}

func TestCheckKeepsTheInstallInTheClient(t *testing.T) {
	s := newCheckSlack(t)
	cl := NewClient(checkBot, s.srv.URL+"/api/")
	c := cl.Check(context.Background(), "", CurrentSpec())
	if cl.Install() != c.Install || cl.homeURL() == "" {
		t.Errorf("kept install %+v, home %q", cl.Install(), cl.homeURL())
	}
	if c.App.Given || c.App.Accepted() {
		t.Errorf("an app-level token that was not given: %+v", c.App)
	}
}

func TestCheckRefusals(t *testing.T) {
	tests := []struct {
		name      string
		bot, app  string
		change    func(*checkSlack)
		botReason string
		appReason string
	}{
		{"swapped", checkApp, checkBot, nil, swappedBot, swappedApp},
		{"bot token cut short", "xoxb-check", checkApp, nil, unknownBot, ""},
		{"app-level token cut short", checkBot, "xapp-check", nil, "", unknownApp},
		{"bot token revoked", checkBot, checkApp, func(s *checkSlack) {
			s.auth[checkBot] = `{"ok":false,"error":"token_revoked"}`
		}, revokedBot, ""},
		{"app-level token revoked", checkBot, checkApp, func(s *checkSlack) {
			s.open[checkApp] = `{"ok":false,"error":"token_revoked"}`
		}, "", revokedApp},
		{"app-level token without connections:write", checkBot, checkApp, func(s *checkSlack) {
			s.open[checkApp] = `{"ok":false,"error":"missing_scope","needed":"connections:write","provided":"authorizations:read"}`
		}, "", noScopeApp},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newCheckSlack(t)
			if tt.change != nil {
				tt.change(s)
			}
			c := s.check(tt.bot, tt.app)
			for _, part := range []struct {
				name   string
				got    TokenCheck
				reason string
			}{{"bot", c.Bot, tt.botReason}, {"app", c.App, tt.appReason}} {
				if !part.got.Given {
					t.Errorf("%s: not checked", part.name)
				}
				if part.reason == "" {
					if !part.got.Accepted() || part.got.Refused || part.got.Reason != "" {
						t.Errorf("%s: %+v, want accepted", part.name, part.got)
					}
					continue
				}
				if part.got.Accepted() || !part.got.Refused || part.got.Reason != part.reason || part.got.Err == nil {
					t.Errorf("%s: %+v, want refused with %q", part.name, part.got, part.reason)
				}
				for _, token := range []string{tt.bot, tt.app} {
					if strings.Contains(part.got.Err.Error(), token) || strings.Contains(part.got.Reason, token) {
						t.Errorf("%s: the error or reason shows a token: %v", part.name, part.got.Err)
					}
				}
			}
			if c.Working() {
				t.Error("working")
			}
		})
	}
}

// A token with the other kind's prefix is refused as swapped without being
// sent to Slack, and the other token is still checked.
func TestCheckTokensCatchesSwappedPrefixes(t *testing.T) {
	tests := []struct {
		name               string
		bot, app           string
		botSwapped         bool
		appSwapped         bool
		calls              []string
		botAccepted, appOK bool
	}{
		{"both swapped", checkApp, checkBot, true, true, nil, false, false},
		{"two app-level tokens", checkApp, checkApp, true, false,
			[]string{"apps.connections.open " + checkApp, "auth.test " + checkApp}, false, true},
		{"two bot tokens", checkBot, checkBot, false, true,
			[]string{"auth.test " + checkBot, "bots.info " + checkBot}, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newCheckSlack(t)
			c := s.check(tt.bot, tt.app)
			if got := s.took(); !reflect.DeepEqual(got, tt.calls) {
				t.Errorf("calls %q, want %q", got, tt.calls)
			}
			if tt.botSwapped && (!c.Bot.Given || !c.Bot.Refused || c.Bot.Reason != swappedBot || c.Bot.Err == nil) {
				t.Errorf("bot: %+v", c.Bot)
			}
			if tt.appSwapped && (!c.App.Given || !c.App.Refused || c.App.Reason != swappedApp || c.App.Err == nil) {
				t.Errorf("app: %+v", c.App)
			}
			if c.Bot.Accepted() != tt.botAccepted || c.App.Accepted() != tt.appOK || c.Working() {
				t.Errorf("accepted: bot %v, app %v", c.Bot.Accepted(), c.App.Accepted())
			}
			for _, part := range []TokenCheck{c.Bot, c.App} {
				if part.Err != nil && (strings.Contains(part.Err.Error(), checkBot) || strings.Contains(part.Err.Error(), checkApp)) {
					t.Errorf("the error shows a token: %v", part.Err)
				}
			}
		})
	}
}

// Only the swap is caught by prefix: a rotated token, which starts
// xoxe.xoxb-, is sent to Slack in either place, and Slack's answer decides.
func TestCheckTokensSendsRotatedTokens(t *testing.T) {
	const rotated = "xoxe.xoxb-1-rotated"
	s := newCheckSlack(t)
	s.auth[rotated] = checkWorkspace
	s.open[rotated] = `{"ok":false,"error":"not_allowed_token_type"}`

	c := s.check(rotated, checkApp)
	if !c.Bot.Accepted() || !c.App.Accepted() {
		t.Errorf("a rotated bot token: bot %+v, app %+v", c.Bot, c.App)
	}
	c = s.check(checkBot, rotated)
	if !c.Bot.Accepted() || !c.App.Refused || c.App.Reason != swappedApp {
		t.Errorf("a rotated bot token as the app-level token: bot %+v, app %+v", c.Bot, c.App)
	}
	calls := s.took()
	for _, want := range []string{"auth.test " + rotated, "apps.connections.open " + rotated} {
		if !slices.Contains(calls, want) {
			t.Errorf("calls %q lack %q", calls, want)
		}
	}
}

// A token that auth.test accepts but names no bot for, such as a user
// token, is not taken as the bot token by the setup page's check.
func TestCheckTokensRefusesATokenWithNoBot(t *testing.T) {
	const user = "xoxp-check-user"
	s := newCheckSlack(t)
	s.auth[user] = `{"ok":true,"team":"Example","user":"someone","team_id":"T1","user_id":"U1"}`
	c := s.check(user, checkApp)
	if c.Bot.Accepted() || !c.Bot.Refused || c.Bot.Reason != notBot || c.Bot.Err == nil || strings.Contains(c.Bot.Err.Error(), user) {
		t.Errorf("bot %+v", c.Bot)
	}
	if !c.App.Accepted() || c.Working() {
		t.Errorf("app %+v, working %v", c.App, c.Working())
	}
}

// Swapped tokens that reach Slack, as at startup, are recognised by what
// Slack answers.
func TestCheckSwappedBySlack(t *testing.T) {
	s := newCheckSlack(t)
	c := NewClient(checkApp, s.srv.URL+"/api/").Check(context.Background(), checkBot, CurrentSpec())
	if !c.Bot.Refused || c.Bot.Reason != swappedBot || !c.App.Refused || c.App.Reason != swappedApp {
		t.Errorf("check %+v", c)
	}
}

func TestCheckSwappedBotTokenStopsAtAuthTest(t *testing.T) {
	s := newCheckSlack(t)
	c := NewClient(checkApp, s.srv.URL+"/api/").Check(context.Background(), "", CurrentSpec())
	if c.Install != (Install{}) || c.Workspace != "" || c.AppID != "" || c.Scopes != nil {
		t.Errorf("an app-level token as the bot token gave %+v", c)
	}
	if got := s.took(); !reflect.DeepEqual(got, []string{"auth.test " + checkApp}) {
		t.Errorf("calls %q", got)
	}
}

func TestCheckUnreachable(t *testing.T) {
	s := newCheckSlack(t)
	s.status = http.StatusServiceUnavailable
	c := s.check(checkBot, checkApp)
	for name, part := range map[string]TokenCheck{"bot": c.Bot, "app": c.App} {
		if !part.Given || part.Accepted() || part.Refused || part.Reason != "" || part.Err == nil {
			t.Errorf("%s: %+v", name, part)
		}
	}

	s.srv.Close()
	c = s.check(checkBot, checkApp)
	if c.Bot.Err == nil || c.Bot.Refused || c.App.Err == nil || c.App.Refused {
		t.Errorf("Slack closed: %+v", c)
	}
}

func TestCheckEmptyTokens(t *testing.T) {
	s := newCheckSlack(t)
	c := s.check("", "")
	if c.Bot.Given || c.App.Given || c.Bot.Accepted() || c.App.Accepted() || c.Working() {
		t.Errorf("check %+v", c)
	}
	if calls := s.took(); len(calls) != 0 {
		t.Errorf("calls %q", calls)
	}

	c = s.check("", checkApp)
	if c.Bot.Given || !c.App.Accepted() || c.TokenAppID != "A1" || c.OtherApps() {
		t.Errorf("only the app-level token: %+v", c)
	}
}

func TestCheckScopes(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		s := newCheckSlack(t)
		short := "commands,chat:write"
		s.scopes = &short
		c := s.check(checkBot, checkApp)
		want := []string{"reactions:write", "users:read", "channels:read", "groups:read", "channels:join", "usergroups:read"}
		if !reflect.DeepEqual(c.MissingScopes, want) || c.Working() {
			t.Errorf("missing %q, want %q", c.MissingScopes, want)
		}
		if p := c.Problems(); len(p) != 1 || !strings.Contains(p[0], "reactions:write, users:read, channels:read, groups:read, channels:join, usergroups:read") {
			t.Errorf("problems %q", p)
		}
	})
	t.Run("not reported", func(t *testing.T) {
		s := newCheckSlack(t)
		s.scopes = nil
		c := s.check(checkBot, checkApp)
		if c.Scopes != nil || c.MissingScopes != nil || !c.Working() {
			t.Errorf("scopes %q, missing %q", c.Scopes, c.MissingScopes)
		}
	})
}

func TestCheckOtherApps(t *testing.T) {
	s := newCheckSlack(t)
	s.auth[checkApp] = `{"ok":true,"app_id":"A2","app_name":"Another"}`
	c := s.check(checkBot, checkApp)
	if !c.OtherApps() || c.Working() || !c.Bot.Accepted() || !c.App.Accepted() {
		t.Errorf("check %+v", c)
	}
	if p := c.Problems(); len(p) != 1 || !strings.Contains(p[0], "different Slack Apps") {
		t.Errorf("problems %q", p)
	}

	// Without the bot's app, the two are not compared.
	s = newCheckSlack(t)
	s.auth[checkApp] = `{"ok":true,"app_id":"A2"}`
	s.bot = `{"ok":false,"error":"missing_scope"}`
	c = s.check(checkBot, checkApp)
	if c.OtherApps() || c.AppIDErr == nil || !c.Working() {
		t.Errorf("no bot app: %+v", c)
	}
}

func TestCheckOrgLevel(t *testing.T) {
	s := newCheckSlack(t)
	s.auth[checkBot] = `{"ok":true,"team":"Acme","user":"pull_cue","team_id":"","user_id":"U0BOT","bot_id":"B1","enterprise_id":"E1","is_enterprise_install":true}`
	c := s.check(checkBot, checkApp)
	if !c.Install.OrgLevel || c.Install.EnterpriseID != "E1" || c.Install.Model() != "org-level install" || !c.Working() {
		t.Errorf("check %+v", c)
	}
}
