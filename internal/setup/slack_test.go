package setup

import (
	"encoding/base64"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/pullcue/pullcue/internal/slackapp"
)

const (
	goodBot = "xoxb-1111-2222-goodbottoken"
	goodApp = "xapp-1-A1-3333-goodapptoken"
)

// fakeSlack stands in for Slack's Web API. It answers each method by the
// token it was called with, and a token it does not know as Slack does.
type fakeSlack struct {
	srv *httptest.Server
	// auth answers auth.test, and open apps.connections.open, by token.
	auth   map[string]string
	open   map[string]string
	scopes string

	mu    sync.Mutex
	calls int
	seen  []string
}

func newFakeSlack(t *testing.T) *fakeSlack {
	t.Helper()
	f := &fakeSlack{
		auth: map[string]string{
			goodBot: `{"ok":true,"team":"Example","user":"pull_cue","team_id":"T1","user_id":"U0BOT","bot_id":"B1"}`,
			goodApp: `{"ok":true,"app_id":"A1","app_name":"PullCue"}`,
		},
		open: map[string]string{
			goodApp: `{"ok":true,"url":"wss://wss.example/link/?ticket=t"}`,
			goodBot: `{"ok":false,"error":"not_allowed_token_type"}`,
		},
		scopes: strings.Join(slackapp.CurrentSpec().Scopes, ","),
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" {
			_ = r.ParseForm()
			token = r.PostForm.Get("token")
		}
		f.mu.Lock()
		f.calls++
		f.seen = append(f.seen, token)
		f.mu.Unlock()
		body := `{"ok":false,"error":"invalid_auth"}`
		switch strings.TrimPrefix(r.URL.Path, "/api/") {
		case "auth.test":
			if b, ok := f.auth[token]; ok {
				body = b
				if token == goodBot {
					w.Header().Set("X-OAuth-Scopes", f.scopes)
				}
			}
		case "apps.connections.open":
			if b, ok := f.open[token]; ok {
				body = b
			}
		case "bots.info":
			body = `{"ok":true,"bot":{"id":"B1","app_id":"A1","user_id":"U0BOT","name":"PullCue"}}`
		default:
			t.Errorf("unexpected call to %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSlack) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// slackWizard is a wizard whose Slack half is not set up, talking to f.
func slackWizard(t *testing.T, f *fakeSlack) (*Wizard, *syncBuffer) {
	t.Helper()
	w, _, logs := newWizard(t, Deps{SlackAPI: f.srv.URL + "/api/", SlackSpec: slackapp.CurrentSpec()})
	return w, logs
}

// checkTokens posts the two tokens to the Slack check.
func checkTokens(w *Wizard, c *http.Cookie, origin, bot, app string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, CheckPath, strings.NewReader(url.Values{"bot": {bot}, "app": {app}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if c != nil {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	w.CheckSlack(rec, r)
	return rec
}

var downloadLink = regexp.MustCompile(`<a href="data:text/plain;charset=utf-8;base64,([A-Za-z0-9+/=]+)" download="pullcue-slack-secrets.env" class="button secondary">Download</a>`)

func TestSlackCheckAccepted(t *testing.T) {
	f := newFakeSlack(t)
	w, logs := slackWizard(t, f)
	rec := checkTokens(w, signIn(t, w), testOrigin, " "+goodBot+"\n", goodApp)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	checkHeaders(t, rec)
	body := rec.Body.String()
	block := "PULLCUE_SLACK_BOT_TOKEN=" + goodBot + "\nPULLCUE_SLACK_APP_TOKEN=" + goodApp + "\n"
	for _, want := range []string{
		"Connected to the Example workspace as PullCue.",
		"Slack accepted the app-level token",
		"Checked. Not saved: store this block now.",
		block,
		"restart PullCue",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the result lacks %q:\n%s", want, body)
		}
	}
	m := downloadLink.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no Download link:\n%s", body)
	}
	if got, err := base64.StdEncoding.DecodeString(m[1]); err != nil || string(got) != block {
		t.Errorf("the download is %q, %v", got, err)
	}
	if strings.Contains(body, `class="wrong"`) {
		t.Errorf("the result says something is wrong:\n%s", body)
	}
	if !strings.Contains(body, `<a href="/setup">Back to the setup page</a>`) {
		t.Errorf("the result does not lead to the setup home:\n%s", body)
	}
	log := logs.String()
	if !strings.Contains(log, `msg="Slack token check" outcome=working bot_token=accepted app_token=accepted`) {
		t.Errorf("the log lacks the outcome:\n%s", log)
	}
	if s := holdsAny(log, []string{goodBot, goodApp, "goodbottoken", "goodapptoken"}); s != "" {
		t.Errorf("the log holds %q:\n%s", s, log)
	}
}

func TestSlackCheckNotWorking(t *testing.T) {
	tests := []struct {
		name     string
		bot, app string
		change   func(*fakeSlack)
		want     []string
		calls    int
	}{
		{"bot token refused", "xoxb-cut-short", goodApp, nil,
			[]string{"Slack does not recognise this bot token"}, -1},
		{"app-level token refused", goodBot, "xapp-cut-short", nil,
			[]string{"Slack does not recognise this app-level token"}, -1},
		{"app-level token without connections:write", goodBot, goodApp, func(f *fakeSlack) {
			f.open[goodApp] = `{"ok":false,"error":"missing_scope","needed":"connections:write"}`
		}, []string{"lacks the connections:write scope"}, -1},
		{"bot token revoked", goodBot, goodApp, func(f *fakeSlack) {
			f.auth[goodBot] = `{"ok":false,"error":"token_revoked"}`
		}, []string{"This bot token no longer works"}, -1},
		{"swapped", goodApp, goodBot, nil,
			[]string{"This is the app-level token, not the bot token. The two tokens look swapped",
				"This is not an app-level token. The two tokens may be swapped"}, 0},
		{"a user token as the bot token", "xoxp-user", goodApp, func(f *fakeSlack) {
			f.auth["xoxp-user"] = `{"ok":true,"team":"Example","user":"someone","team_id":"T1","user_id":"U1"}`
		}, []string{"Slack does not accept this kind of token as the bot token"}, -1},
		{"app-level token empty", goodBot, "", nil,
			[]string{"No app-level token was entered."}, -1},
		{"bot token empty", "", goodApp, nil,
			[]string{"No bot token was entered."}, -1},
		{"both empty", "", "", nil,
			[]string{"No bot token was entered.", "No app-level token was entered."}, 0},
		{"a scope missing", goodBot, goodApp, func(f *fakeSlack) {
			f.scopes = "commands,chat:write"
		}, []string{"The bot token lacks the scopes reactions:write"}, -1},
		{"tokens of two apps", goodBot, goodApp, func(f *fakeSlack) {
			f.auth[goodApp] = `{"ok":true,"app_id":"A2"}`
		}, []string{"The two tokens belong to different Slack Apps"}, -1},
		{"Slack unreachable", goodBot, goodApp, func(f *fakeSlack) { f.srv.Close() },
			[]string{"Slack could not be asked about the bot token", "Slack could not be asked about the app-level token", "Try again in a moment."}, -1},
		{"no prefix", "1111-2222-goodbottoken", "1-A1-3333-goodapptoken", nil,
			[]string{"Slack does not recognise this bot token", "Slack does not recognise this app-level token"}, -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			if tt.change != nil {
				tt.change(f)
			}
			w, logs := slackWizard(t, f)
			rec := checkTokens(w, signIn(t, w), testOrigin, tt.bot, tt.app)
			if rec.Code != http.StatusOK {
				t.Errorf("status %d", rec.Code)
			}
			checkHeaders(t, rec)
			body := rec.Body.String()
			checkTokensScreen(t, body)
			notice, _, ok := strings.Cut(body, "<p>PullCue talks to Slack")
			if !ok || !strings.Contains(notice, `<div class="notice danger">`+"\n<h2>The tokens did not pass</h2>\n") ||
				!strings.Contains(notice, `<p class="note">PullCue kept neither token. Correct what is wrong, then paste both again.</p>`) {
				t.Errorf("the screen does not start with the notice:\n%s", body)
			}
			for _, want := range tt.want {
				if !strings.Contains(notice, want) {
					t.Errorf("the notice lacks %q:\n%s", want, notice)
				}
			}
			for _, notWant := range []string{"Checked. Not saved", "PULLCUE_SLACK_", slackBlockFile, "data:", "Connected to", "Slack accepted", " value="} {
				if strings.Contains(body, notWant) {
					t.Errorf("the result has %q:\n%s", notWant, body)
				}
			}
			tokens := []string{goodBot, goodApp, "xoxb-cut-short", "xapp-cut-short", "xoxp-user", tt.bot, tt.app}
			if s := holdsPart(allOf(rec), tokens); s != "" {
				t.Errorf("the result holds %q", s)
			}
			if s := holdsPart(logs.String(), tokens); s != "" {
				t.Errorf("the log holds %q:\n%s", s, logs)
			}
			if !strings.Contains(logs.String(), `msg="Slack token check" outcome="not working"`) {
				t.Errorf("the log lacks the outcome:\n%s", logs)
			}
			if tt.calls >= 0 && f.callCount() != tt.calls {
				t.Errorf("%d calls to Slack, want %d", f.callCount(), tt.calls)
			}
		})
	}
}

// The check needs the setup page's origin and a sign-in, and calls Slack
// for neither request without them.
func TestSlackCheckRefused(t *testing.T) {
	f := newFakeSlack(t)
	w, _ := slackWizard(t, f)
	c := signIn(t, w)
	if rec := checkTokens(w, c, "", goodBot, goodApp); rec.Code != http.StatusForbidden {
		t.Errorf("no Origin: %d", rec.Code)
	}
	if rec := checkTokens(w, c, "https://elsewhere.example.com", goodBot, goodApp); rec.Code != http.StatusForbidden {
		t.Errorf("foreign Origin: %d", rec.Code)
	}
	if rec := checkTokens(w, c, "null", goodBot, goodApp); rec.Code != http.StatusForbidden {
		t.Errorf("null Origin: %d", rec.Code)
	}
	if rec := checkTokens(w, nil, testOrigin, goodBot, goodApp); rec.Code != http.StatusUnauthorized || !isSignInForm(rec) {
		t.Errorf("no cookie: %d", rec.Code)
	}
	if f.callCount() != 0 {
		t.Errorf("%d calls to Slack", f.callCount())
	}
}

// Nothing of one check is kept: a later check and the setup page show
// none of its tokens.
func TestSlackCheckKeepsNothing(t *testing.T) {
	f := newFakeSlack(t)
	w, _ := slackWizard(t, f)
	c := signIn(t, w)
	if rec := checkTokens(w, c, testOrigin, goodBot, goodApp); !strings.Contains(rec.Body.String(), "Checked. Not saved") {
		t.Fatalf("the first check failed:\n%s", rec.Body)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"second check": checkTokens(w, c, testOrigin, "xoxb-other", "xapp-other"),
		"empty check":  checkTokens(w, c, testOrigin, "", ""),
		"setup page":   get(w, c),
	} {
		if s := holdsAny(allOf(rec), []string{goodBot, goodApp}); s != "" {
			t.Errorf("%s holds the first check's %q", name, s)
		}
	}
	if _, s := w.States(); s.State != NotSetUp {
		t.Errorf("the Slack half is %q after a check", s.State)
	}
}

// The Slack half's first screen has the form that takes the two tokens, in
// every state of the half, since Start again leads there too. It needs the
// sign-in.
func TestSlackForm(t *testing.T) {
	refused := slackAccepted()
	refused.Bot = slackapp.TokenCheck{Given: true, Err: errors.New("invalid_auth"), Refused: true, Reason: "Slack does not recognise this bot token."}
	tests := []struct {
		name  string
		half  Half
		check *slackapp.Check
	}{
		{"not set up", noSlack, nil},
		{"wrong", allSlack, refused},
		{"working", allSlack, slackAccepted()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, _, _ := newWizard(t, Deps{Slack: tt.half, SlackCheck: tt.check})
			if rec := slackGet(w, nil); !isSignInForm(rec) {
				t.Errorf("not signed in:\n%s", rec.Body)
			}
			rec := slackGet(w, signIn(t, w))
			checkHeaders(t, rec)
			body := rec.Body.String()
			checkTokensScreen(t, body)
			if !strings.HasPrefix(strings.SplitN(body, "<main>\n", 2)[1], "<p>PullCue talks to Slack") {
				t.Errorf("the screen does not start with its introduction:\n%s", body)
			}
			if rec.Code != http.StatusOK || strings.Contains(body, "Connected to") || strings.Contains(body, "did not pass") {
				t.Errorf("%d:\n%s", rec.Code, body)
			}
		})
	}
}

// checkTokensScreen checks what the Slack half's first screen always holds,
// in its order: the four steps, with their links, the screenshot and the
// two empty boxes, each with its Show button and its warning, then the
// button and the link for Enterprise Grid. The form is novalidate, so that
// a box's warning never stops it.
func checkTokensScreen(t *testing.T, body string) {
	t.Helper()
	rest := body
	for _, want := range []string{
		"<title>Connect the Slack App - PullCue</title>",
		`<p class="trail"><a href="/setup">Setup home</a> / Slack App · Step 1 of 2</p>`,
		"<p>PullCue talks to Slack through a Slack App in your workspace. Paste the app's two tokens below and PullCue checks them with Slack. <strong>It does not store them.</strong> It forgets them as soon as it has answered.</p>",
		`<h2 class="step">1. Create the Slack App, if you have not yet</h2>`,
		`<p>Follow <a href="https://pullcue.dev/docs/installation/slack-app/" target="_blank" rel="noopener">Create the Slack App</a>. Come back here once the app is installed to your workspace.</p>`,
		`<h2 class="step">2. Open the app's settings on Slack</h2>`,
		`<p><a class="button secondary" href="https://api.slack.com/apps" target="_blank" rel="noopener">Open api.slack.com/apps</a> then click <strong>PullCue</strong> in the list of apps.</p>`,
		`<div class="notice warning">` + "\n" + `<p>That page also has "Your App Configuration Tokens" with a <strong>Generate Token</strong> button. Leave it alone. PullCue does not use those tokens.</p>`,
		`<form method="post" action="/setup/slack/check" novalidate>`,
		`<h2 class="step">3. Copy the bot token</h2>`,
		"<p>In the left sidebar, under Settings, click <strong>Install App</strong>. Click <strong>Copy</strong> next to <strong>Bot User OAuth Token</strong> and paste it here.</p>",
		`<img class="shot" src="/setup/assets/slack-bot-token.png"`,
		`<label for="bot">Bot User OAuth Token</label>`,
		`<input id="bot" name="bot" type="password" autocomplete="off" spellcheck="false" placeholder="xoxb-..." pattern="\s*(xoxb-|xoxe\.).*">`,
		`<button type="button" class="secondary small" data-show="bot" data-needs-script hidden>Show</button>`,
		`<span class="prefix">A bot token starts with xoxb-. This one does not.</span>`,
		`<h2 class="step">4. Copy the app-level token</h2>`,
		"<p>In the left sidebar click <strong>Basic Information</strong> and scroll down to <strong>App-Level Tokens</strong>. Click the token's name, then <strong>Copy</strong>, and paste it here.</p>",
		"<summary>No token listed there yet? <span>How to make one</span></summary>",
		"<p>Click <strong>Generate Token and Scopes</strong>, name it pullcue, add the scope connections:write, then click <strong>Generate</strong>.</p>",
		`<label for="app">App-level token</label>`,
		`<input id="app" name="app" type="password" autocomplete="off" spellcheck="false" placeholder="xapp-..." pattern="\s*xapp-.*">`,
		`<button type="button" class="secondary small" data-show="app" data-needs-script hidden>Show</button>`,
		`<span class="prefix">An app-level token starts with xapp-. This one does not.</span>`,
		"<hr>\n" + `<p><button type="submit">Check the tokens</button> <span class="note">PullCue asks Slack about each and says what it found.</span></p>` + "\n</form>",
		`<p class="note">Setting up for a Slack Enterprise Grid organization? <a href="https://pullcue.dev/docs/installation/slack-app/#enterprise-grid" target="_blank" rel="noopener">Read this first</a></p>`,
	} {
		_, after, ok := strings.Cut(rest, want)
		if !ok {
			t.Errorf("the screen lacks %q, or has it out of order:\n%s", want, body)
			continue
		}
		rest = after
	}
	if strings.Contains(body, " value=") || strings.Contains(body, " required") {
		t.Errorf("a box is filled in or required:\n%s", body)
	}
}

// holdsPart returns the first run of 8 characters of one of the tokens
// that s holds, if there is one.
func holdsPart(s string, tokens []string) string {
	for _, token := range tokens {
		for i := 0; i+8 <= len(token); i++ {
			if part := token[i : i+8]; strings.Contains(s, part) {
				return part
			}
		}
	}
	return ""
}

// tokenPatternRE finds a token box's pattern, by the box's ID.
var tokenPatternRE = regexp.MustCompile(`<input id="(bot|app)" [^>]*pattern="([^"]*)"`)

// Each box's pattern lets through the tokens of its kind, a rotated bot
// token and spaces before it included, since the server trims them, and
// nothing else, so that its warning shows when it
// should. A browser sends the form anyway, and the server's own check
// answers.
func TestTokenBoxes(t *testing.T) {
	f := newFakeSlack(t)
	w, _ := slackWizard(t, f)
	c := signIn(t, w)
	patterns := map[string]*regexp.Regexp{}
	for _, m := range tokenPatternRE.FindAllStringSubmatch(slackGet(w, c).Body.String(), -1) {
		// A browser matches a pattern against the whole value.
		patterns[m[1]] = regexp.MustCompile("^(?:" + html.UnescapeString(m[2]) + ")$")
	}
	if len(patterns) != 2 {
		t.Fatalf("the boxes' patterns: %v", patterns)
	}
	for box, values := range map[string]map[string]bool{
		"bot": {goodBot: true, "xoxe.xoxb-1-rotated": true, goodApp: false, "oxb-1111": false, " xoxb-1": true, "xoxp-user": false},
		"app": {goodApp: true, " xapp-1": true, goodBot: false, "app-1-A1": false, "xoxe.xapp-1": false},
	} {
		for value, ok := range values {
			if patterns[box].MatchString(value) != ok {
				t.Errorf("the %s box's pattern %s lets %q through: %v, want %v", box, patterns[box], value, !ok, ok)
			}
		}
	}
	rec := checkTokens(w, c, testOrigin, "oxb-1111-2222-goodbottoken", "app-1-A1-3333-goodapptoken")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "Slack does not recognise this bot token") ||
		!strings.Contains(body, "Slack does not recognise this app-level token") || f.callCount() == 0 {
		t.Errorf("%d, %d calls to Slack:\n%s", rec.Code, f.callCount(), body)
	}
}

// A form too large to read is not checked, and leads back to the form.
func TestSlackCheckUnreadable(t *testing.T) {
	f := newFakeSlack(t)
	w, _ := slackWizard(t, f)
	rec := checkTokens(w, signIn(t, w), testOrigin, strings.Repeat("x", maxFormBody), goodApp)
	body := rec.Body.String()
	if rec.Code != http.StatusBadRequest || !strings.Contains(body, "The form could not be read.") ||
		!strings.Contains(body, `<a href="/setup/slack">Back to the setup page</a>`) || f.callCount() != 0 {
		t.Errorf("%d, %d calls:\n%s", rec.Code, f.callCount(), body)
	}
}
