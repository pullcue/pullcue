// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
)

const (
	goodBot = "xoxb-1111-2222-goodbottoken"
	goodApp = "xapp-1-A1-3333-goodapptoken"

	slackClientSecret = "5f0e1d2c3b4a59687766"
	slackVerification = "7a6b5c4d3e2f10928374"
	slackSigning      = "9e8d7c6b5a4f3e2d1c0b"
)

// fakeSlack stands in for Slack's Web API. It answers each method by the
// token it was called with, and a token it does not know as Slack does.
type fakeSlack struct {
	srv *httptest.Server
	// auth answers auth.test, and open apps.connections.open, by token.
	auth   map[string]string
	open   map[string]string
	scopes string

	// create answers apps.manifest.create, and exchange oauth.v2.access, the
	// first for any token that starts as a configuration token does. status is
	// the HTTP status of both.
	create, exchange string
	// icon answers apps.icon.set, and iconFile is the image it was sent.
	icon     string
	iconFile []byte
	status   int
	// down holds the methods Slack drops the connection of, unanswered.
	down map[string]bool
	// wait, if it is set, is called before any of these three is answered.
	wait func(method string)

	mu    sync.Mutex
	calls int
	seen  []string
	// methods counts the calls by method, and forms holds the last form each
	// was sent.
	methods map[string]int
	forms   map[string]url.Values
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
		scopes:   strings.Join(slackapp.CurrentSpec().Scopes, ","),
		create:   createAnswer("A1", goodApp),
		exchange: `{"ok":true,"access_token":"` + goodBot + `","token_type":"bot"}`,
		icon:     `{"ok":true}`,
		status:   http.StatusOK,
		methods:  map[string]int{},
		forms:    map[string]url.Values{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/api/")
		// It reads a form of either kind.
		_ = r.ParseMultipartForm(1 << 20)
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" {
			token = r.PostForm.Get("token")
		}
		f.mu.Lock()
		f.calls++
		f.seen = append(f.seen, token)
		f.methods[method]++
		f.forms[method] = r.PostForm
		down, scopes, create := f.down[method], f.scopes, f.create
		auth, known := f.auth[token]
		f.mu.Unlock()
		if down {
			panic(http.ErrAbortHandler)
		}
		status, body := http.StatusOK, `{"ok":false,"error":"invalid_auth"}`
		switch method {
		case "apps.manifest.create", "oauth.v2.access":
			if f.wait != nil {
				f.wait(method)
			}
			status, body = f.status, f.exchange
			if method == "apps.manifest.create" {
				body = create
			}
		case "apps.icon.set":
			if f.wait != nil {
				f.wait(method)
			}
			body = f.icon
			if file, _, err := r.FormFile("file"); err == nil {
				f.iconFile, _ = io.ReadAll(file)
			}
		case "auth.test":
			if known {
				body = auth
				if token == goodBot {
					w.Header().Set("X-OAuth-Scopes", scopes)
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
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// createAnswer is Slack's answer to creating a Slack App.
func createAnswer(id, appToken string) string {
	return `{"ok":true,"app_id":"` + id + `","app_token":"` + appToken + `","team_id":"T1","team_domain":"example",
		"credentials":{"client_id":"client-of-` + id + `","client_secret":"` + slackClientSecret + `","verification_token":"` + slackVerification + `","signing_secret":"` + slackSigning + `"},
		"oauth_authorize_url":"https://slack.com/oauth/v2/authorize?client_id=client-of-` + id + `&scope=commands,chat:write"}`
}

// set changes how the stand-in answers once it has answered something.
func (f *fakeSlack) set(do func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	do()
}

func (f *fakeSlack) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// called is how often a method was called, and sent the last form it was
// sent.
func (f *fakeSlack) called(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.methods[method]
}

func (f *fakeSlack) sent(method string) url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.forms[method]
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

// A check that passed is answered with the last screen of the way by hand:
// where the bot connects, the notice, the block with Copy and Download, what
// is left, and "I have saved it" with its tick box, in that order. It is the
// one answer that holds the tokens, and the log holds neither.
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
	rest := body
	for _, want := range []string{
		"<title>Slack accepted both tokens - PullCue</title>",
		`<div class="mark done face" aria-hidden="true">&#9786;&#xFE0E;</div>`,
		"<h1>Slack accepted both tokens</h1>",
		`<p class="trail"><a href="/setup">Setup home</a> / <a href="/setup/slack">Slack App</a> / By hand</p>`,
		`<p>Connected to the <strong>Example</strong> workspace as <span class="pill">PullCue</span>.</p>`,
		"<p>The app-level token works too, so PullCue can open its connection to Slack.</p>",
		`<div class="notice warning">` + "\n<h2>Save this block now. PullCue has not kept the tokens.</h2>\n" +
			"<p>This page is the only place the block is shown. If you leave without saving it, paste the two tokens again to get it back.</p>\n</div>",
		`<textarea id="pullcue-slack-secrets" readonly rows="3" aria-label="The block of secrets">` + block + "</textarea>",
		`<button type="button" class="secondary copy" data-copy="pullcue-slack-secrets" data-needs-script hidden>Copy</button>`,
		`download="pullcue-slack-secrets.env" class="button secondary">Download</a> Saves it as <code>pullcue-slack-secrets.env</code>. Or copy it into your password manager.</p>`,
		"<hr>\n<p><strong>What is left</strong></p>\n<ol>\n" +
			`<li>Add the secrets to PullCue, or pass them to the person who will, over a secure channel and not by email or chat. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to add them</a></li>` +
			"\n<li>Restart PullCue.</li>\n" + iconByHand + "\n</ol>\n" + noAnswerYet,
		`<form method="post" action="/setup/slack/manual/saved" data-reload>` + "\n" + `<input type="hidden" name="app" value="A1">` + "\n" +
			`<p><label><input type="checkbox" required> I have downloaded the block or copied it somewhere safe.</label></p>` + "\n" +
			`<p><button type="submit">I have saved it</button> <span class="note">Back to setup home</span></p>` + "\n</form>",
	} {
		_, after, ok := strings.Cut(rest, want)
		if !ok {
			t.Errorf("the result lacks %q, or has it out of order:\n%s", want, body)
			continue
		}
		rest = after
	}
	m := downloadLink.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no Download link:\n%s", body)
	}
	if got, err := base64.StdEncoding.DecodeString(m[1]); err != nil || string(got) != block {
		t.Errorf("the download is %q, %v", got, err)
	}
	for _, notWant := range []string{`class="wrong"`, `class="notice danger"`, "Finish", orgLeft, `<img src="/setup/assets/icon.svg"`} {
		if strings.Contains(body, notWant) {
			t.Errorf("the result has %q:\n%s", notWant, body)
		}
	}
	log := logs.String()
	if !strings.Contains(log, `msg="Slack tokens checked, both work" bot_token=accepted app_token=accepted`) {
		t.Errorf("the log lacks the outcome:\n%s", log)
	}
	if s := holdsPart(log, []string{goodBot, goodApp}); s != "" {
		t.Errorf("the log holds %q:\n%s", s, log)
	}
}

// orgLeft is what is left only after an org-level install.
const orgLeft = "<li>If it is not done yet, an Org Admin adds the Slack App to each workspace that should have it, in the organisation's admin dashboard. Nobody can use PullCue until then.</li>"

// For an org-level install, the last screen and the card name the
// organisation, and the screen says that it has to be added to workspaces.
func TestSlackCheckOrgLevel(t *testing.T) {
	f := newFakeSlack(t)
	f.auth[goodBot] = `{"ok":true,"team":"Acme Grid","user":"pull_cue","team_id":"E1","enterprise_id":"E1","user_id":"U0BOT","bot_id":"B1","is_enterprise_install":true}`
	w, _ := slackWizard(t, f)
	c := signIn(t, w)
	body := checkTokens(w, c, testOrigin, goodBot, goodApp).Body.String()
	if !strings.Contains(body, `<p>Connected to the <strong>Acme Grid</strong> organisation as <span class="pill">PullCue</span>.</p>`) {
		t.Errorf("the result does not name the organisation:\n%s", body)
	}
	if !strings.Contains(body, orgLeft) {
		t.Errorf("what is left does not say to add the Slack App to workspaces:\n%s", body)
	}
	if !strings.Contains(body, noAnswerYet) {
		t.Errorf("the screen does not say that /pullcue does not answer yet:\n%s", body)
	}
	if card := slackSection(t, get(w, c).Body.String()); !strings.Contains(card, `<p>Connected to the Acme Grid organisation as <span class="pill">PullCue</span>.</p>`) {
		t.Errorf("the card does not name the organisation:\n%s", card)
	}
}

// After a check that passed, the setup home's Slack card shows the half
// finished here: the tick, "Checked", the workspace and the bot, what is
// left and Start again. It keeps that until PullCue restarts, through a
// later check that does not pass, and a later check that passes replaces
// it. No answer after the check, nor the log, holds any part of either
// token.
func TestSlackCheckedCard(t *testing.T) {
	f := newFakeSlack(t)
	w, logs := slackWizard(t, f)
	c := signIn(t, w)
	if rec := checkTokens(w, c, testOrigin, goodBot, goodApp); !strings.Contains(rec.Body.String(), "Slack accepted both tokens") {
		t.Fatalf("the check failed:\n%s", rec.Body)
	}
	checked := []string{
		`<div class="mark done" aria-hidden="true">&#10003;</div>`,
		"<h2>Slack App</h2>",
		`<p class="state done">Checked</p>`,
		`<p>Connected to the Example workspace as <span class="pill">PullCue</span>.</p>`,
		`<p><strong>What is left:</strong> add the Slack App&#39;s secrets to PullCue, then restart it. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to add them</a></p>`,
		startAgainLink("/setup/slack"),
	}
	checkCard := func(name string, want []string) {
		t.Helper()
		body := get(w, c).Body.String()
		card := slackSection(t, body)
		rest := card
		for _, s := range want {
			_, after, ok := strings.Cut(rest, s)
			if !ok {
				t.Errorf("%s: the card lacks %q, or has it out of order:\n%s", name, s, card)
				continue
			}
			rest = after
		}
		for _, s := range []string{"Not set up", `class="button"`, "What PullCue has now is wrong"} {
			if strings.Contains(card, s) {
				t.Errorf("%s: the card has %q:\n%s", name, s, card)
			}
		}
		if !strings.Contains(gitHubSection(t, body), "Not set up") {
			t.Errorf("%s: the GitHub card changed:\n%s", name, body)
		}
	}
	checkCard("after the check", checked)

	tokens := []string{goodBot, goodApp}
	answers := map[string]*httptest.ResponseRecorder{
		"the setup home":    get(w, c),
		"the Slack screen":  slackGet(w, c),
		"the Slack tokens":  slackManualGet(w, c),
		"a failed check":    checkTokens(w, c, testOrigin, "xoxb-cut-short", goodApp),
		"an empty check":    checkTokens(w, c, testOrigin, "", ""),
		"create the app":    githubGet(w, c),
		"the GitHub block":  secretsGet(w, c),
		"not signed in":     get(w, nil),
		"the home, at last": get(w, c),
	}
	for name, rec := range answers {
		if s := holdsPart(allOf(rec), tokens); s != "" {
			t.Errorf("%s holds %q", name, s)
		}
	}
	if s := holdsPart(logs.String(), tokens); s != "" {
		t.Errorf("the log holds %q:\n%s", s, logs)
	}
	if kept := fmt.Sprintf("%+v %+v", *w.checked, *w.checked.Bot); holdsPart(kept, tokens) != "" {
		t.Errorf("the wizard keeps %s", kept)
	}
	checkCard("after a failed check", checked)
	if _, s := w.States(); s.State != NotSetUp {
		t.Errorf("the stored Slack half is %q after a check", s.State)
	}

	const otherBot, otherApp = "xoxb-9999-8888-otherbottoken", "xapp-1-A1-7777-otherapptoken"
	f.auth[otherBot] = `{"ok":true,"team":"Other","user":"pull_cue","team_id":"T2","user_id":"U0BOT","bot_id":"B1"}`
	f.auth[otherApp] = f.auth[goodApp]
	f.open[otherApp] = f.open[goodApp]
	if rec := checkTokens(w, c, testOrigin, otherBot, otherApp); !strings.Contains(rec.Body.String(), "Slack accepted both tokens") {
		t.Fatalf("the second check failed:\n%s", rec.Body)
	}
	checkCard("after a second check", []string{`<p class="state done">Checked</p>`, `<p>Connected to the Other workspace as <span class="pill">PullCue</span>.</p>`})
}

// manualSaved presses "I have saved it" under the block of two tokens typed in
// by hand, on a page that shows the Slack App id.
func manualSaved(w *Wizard, c *http.Cookie, origin, id string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, ManualSavedPath, strings.NewReader(url.Values{"app": {id}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if c != nil {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	w.ManualSaved(rec, r)
	return rec
}

// "I have saved it" on the way by hand marks the last check that passed as
// saved, the one of this run or else the remembered one, and leads to the
// setup home, whose card says so. It needs the page's origin and the sign-in.
// With no check, or one of another Slack App, it changes nothing.
func TestManualSaved(t *testing.T) {
	const said = "<p>Its secrets were marked as saved.</p>"
	home := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("saved: %d, %v", rec.Code, rec.Header())
		}
	}
	t.Run("in this run", func(t *testing.T) {
		p := holding(t, records.SetupProgress{})
		w, clk, logs, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), p.store())
		home(t, manualSaved(w, c, testOrigin, "A1"))
		if w.progress.SlackCheck != nil || strings.Contains(logs.String(), "saved") {
			t.Errorf("with no check, %+v:\n%s", w.progress.SlackCheck, logs)
		}
		checkTokens(w, c, testOrigin, goodBot, goodApp)
		for _, origin := range []string{"", "null", "https://elsewhere.example.com"} {
			if rec := manualSaved(w, c, origin, "A1"); rec.Code != http.StatusForbidden {
				t.Errorf("Origin %q: %d", origin, rec.Code)
			}
		}
		if rec := manualSaved(w, nil, testOrigin, "A1"); rec.Code != http.StatusUnauthorized || !isSignInForm(rec) {
			t.Errorf("not signed in: %d", rec.Code)
		}
		home(t, manualSaved(w, c, testOrigin, "A0"))
		home(t, manualSaved(w, c, testOrigin, ""))
		if card := slackSection(t, get(w, c).Body.String()); strings.Contains(card, "saved") {
			t.Errorf("after presses that count for nothing, the card:\n%s", card)
		}

		before := w.progress.SlackCheck
		home(t, manualSaved(w, c, testOrigin, "A1"))
		if !before.SavedAt.IsZero() {
			t.Error("the record was changed in place, where a save may be reading it")
		}
		card := slackSection(t, get(w, c).Body.String())
		inOrder(t, "saved", card, []string{`<p class="state done">Checked</p>`, "<p>Connected to the Example workspace as", said, "<strong>What is left:</strong> add the Slack App&#39;s secrets"})
		if got := p.kept(t).SlackCheck; got == nil || !got.SavedAt.Equal(clk.t) || got.AppID != "A1" || got.Connection.Name != "Example" {
			t.Errorf("the store has %+v", got)
		}
		if s := holdsPart(logs.String()+card, []string{goodBot, goodApp}); s != "" || !strings.Contains(logs.String(), `msg="the person installing has saved the Slack credentials"`) {
			t.Errorf("the log or the card holds %q, or the log does not say it was saved:\n%s", s, logs)
		}

		// A later check has a block of its own.
		checkTokens(w, c, testOrigin, goodBot, goodApp)
		if card := slackSection(t, get(w, c).Body.String()); strings.Contains(card, said) {
			t.Errorf("after another check, the card:\n%s", card)
		}
	})
	t.Run("before PullCue last started", func(t *testing.T) {
		p := holding(t, records.SetupProgress{SlackCheck: slackByHand(time.Time{})})
		w, clk, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), p.store())
		home(t, manualSaved(w, c, testOrigin, "A5"))
		if got := p.kept(t).SlackCheck; got == nil || !got.SavedAt.Equal(clk.t) || !got.PassedAt.Equal(eighteenth) {
			t.Errorf("the store has %+v", got)
		}
		if card := slackSection(t, get(w, c).Body.String()); !strings.Contains(card, "Checked on 18 December 2026") || !strings.Contains(card, savedOn(clk.t)) {
			t.Errorf("the card:\n%s", card)
		}
	})
	// The page was open while PullCue started again, and nothing has opened
	// the store since.
	t.Run("before PullCue last started, and the store not open yet", func(t *testing.T) {
		p := holding(t, records.SetupProgress{SlackCheck: slackByHand(time.Time{})})
		store := p.store()
		store.Err = errors.New("another process has the file open")
		w, _, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), store)
		home(t, manualSaved(w, c, testOrigin, "A5"))
		if got := p.kept(t).SlackCheck; got == nil || got.SavedAt.IsZero() {
			t.Errorf("the store has %+v", got)
		}
	})
	t.Run("beside a Slack App created in this run", func(t *testing.T) {
		w, _, _, c := installedWizard(t, newFakeSlack(t))
		checkTokens(w, c, testOrigin, goodBot, goodApp)
		home(t, manualSaved(w, c, testOrigin, "A1"))
		inOrder(t, "the card", slackSection(t, get(w, c).Body.String()), []string{"Checked</p>", said, "delete the configuration token on Slack"})
	})
	t.Run("at once", func(t *testing.T) {
		w, _, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), holding(t, records.SetupProgress{}).store())
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() { checkTokens(w, c, testOrigin, goodBot, goodApp) })
			wg.Go(func() { manualSaved(w, c, testOrigin, "A1") })
			wg.Go(func() { get(w, c) })
		}
		wg.Wait()
	})
	t.Run("a Slack App Slack did not name, and no store", func(t *testing.T) {
		w, _ := slackWizard(t, newFakeSlack(t))
		c := signIn(t, w)
		w.checked = &connection{Workspace: "Example", Kind: kindWorkspace}
		w.progress.SlackCheck = &records.SetupSlackCheck{PassedAt: eighteenth}
		home(t, manualSaved(w, c, testOrigin, ""))
		if card := slackSection(t, get(w, c).Body.String()); !strings.Contains(card, said) {
			t.Errorf("the card:\n%s", card)
		}
	})
}

// A check that passed decides the Slack card whatever the stored variables'
// state, and when they are wrong, their reasons follow.
func TestSlackCheckedOverStored(t *testing.T) {
	refused := slackAccepted()
	refused.Bot = slackapp.TokenCheck{Given: true, Err: errors.New("invalid_auth"), Refused: true, Reason: "Slack does not recognise this bot token."}
	for _, tt := range []struct {
		name  string
		check *slackapp.Check
		want  []string
	}{
		{"stored wrong", refused, []string{`<p class="state done">Checked</p>`, "What is left:",
			"<p>What PullCue has now is wrong:</p>\n" + `<p class="wrong">Slack does not recognise this bot token.</p>`, startAgainLink("/setup/slack")}},
		{"stored working", slackAccepted(), []string{`<p class="state done">Checked</p>`, "What is left:", startAgainLink("/setup/slack")}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			w, _, _ := newWizard(t, Deps{SlackAPI: f.srv.URL + "/api/", SlackSpec: slackapp.CurrentSpec(), Slack: allSlack, SlackCheck: tt.check})
			c := signIn(t, w)
			if rec := checkTokens(w, c, testOrigin, goodBot, goodApp); !strings.Contains(rec.Body.String(), "Slack accepted both tokens") {
				t.Fatalf("the check failed:\n%s", rec.Body)
			}
			card := slackSection(t, get(w, c).Body.String())
			rest := card
			for _, s := range tt.want {
				_, after, ok := strings.Cut(rest, s)
				if !ok {
					t.Errorf("the card lacks %q, or has it out of order:\n%s", s, card)
					continue
				}
				rest = after
			}
			if strings.Contains(card, "Working") || strings.Contains(card, `class="state wrong"`) {
				t.Errorf("the card shows the stored state:\n%s", card)
			}
		})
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
			[]string{"This is not an app-level token. The two tokens may be swapped",
				"This is the app-level token, not the bot token. The two tokens look swapped"}, 0},
		{"a user token as the bot token", "xoxp-user", goodApp, func(f *fakeSlack) {
			f.auth["xoxp-user"] = `{"ok":true,"team":"Example","user":"someone","team_id":"T1","user_id":"U1"}`
		}, []string{"Slack does not accept this kind of token as the bot token"}, -1},
		{"app-level token empty", goodBot, "", nil,
			[]string{"No app-level token was entered."}, -1},
		{"bot token empty", "", goodApp, nil,
			[]string{"No bot token was entered."}, -1},
		{"both empty", "", "", nil,
			[]string{"No app-level token was entered.", "No bot token was entered."}, 0},
		{"a scope missing", goodBot, goodApp, func(f *fakeSlack) {
			f.scopes = "commands,chat:write"
		}, []string{"The bot token lacks the scopes reactions:write"}, -1},
		{"tokens of two apps", goodBot, goodApp, func(f *fakeSlack) {
			f.auth[goodApp] = `{"ok":true,"app_id":"A2"}`
		}, []string{"The two tokens belong to different Slack Apps"}, -1},
		{"Slack unreachable", goodBot, goodApp, func(f *fakeSlack) { f.srv.Close() },
			[]string{"Slack could not be asked about the app-level token", "Slack could not be asked about the bot token", "Try again in a moment."}, -1},
		{"no prefix", "1111-2222-goodbottoken", "1-A1-3333-goodapptoken", nil,
			[]string{"Slack does not recognise this app-level token", "Slack does not recognise this bot token"}, -1},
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
			rest := notice
			for _, want := range tt.want {
				_, after, ok := strings.Cut(rest, want)
				if !ok {
					t.Errorf("the notice lacks %q, or has it out of order:\n%s", want, notice)
					continue
				}
				rest = after
			}
			for _, notWant := range []string{"Slack accepted both tokens", "Save this block now", "PULLCUE_SLACK_", slackBlockFile, "data:", "Connected to", "Slack accepted", " value="} {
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
			if !strings.Contains(logs.String(), `msg="Slack tokens checked, something is wrong with them"`) {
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

// The screen for the way by hand has the form that takes the two tokens, in
// every state of the half. It needs the sign-in.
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
			w, _, _ := newWizard(t, Deps{SlackSpec: slackapp.CurrentSpec(), Slack: tt.half, SlackCheck: tt.check})
			if rec := slackManualGet(w, nil); !isSignInForm(rec) {
				t.Errorf("not signed in:\n%s", rec.Body)
			}
			rec := slackManualGet(w, signIn(t, w))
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

// checkTokensScreen checks what the screen for the way by hand always holds,
// in its order: the button that creates the Slack App for one workspace, the
// one that creates it for an Enterprise Grid organisation, the steps to the
// two tokens, the app-level token's first, with two empty boxes, each with its
// Show button and its warning, then the button that checks them. The pictures,
// and what only some people need, are in disclosures that start closed. The
// form is novalidate, so that a box's warning never stops it.
func checkTokensScreen(t *testing.T, body string) {
	t.Helper()
	createURL, forOrgURL := slackapp.CurrentSpec().CreateURL(false), slackapp.CurrentSpec().CreateURL(true)
	rest := body
	for _, want := range []string{
		"<title>Connect the Slack App - PullCue</title>",
		`<p class="trail"><a href="/setup">Setup home</a> / <a href="/setup/slack">Slack App</a> / By hand</p>`,
		"<p>PullCue talks to Slack through a Slack App in your workspace. Create it, then paste its two tokens below and PullCue checks them with Slack. <strong>It does not store them.</strong> It forgets them as soon as it has answered.</p>",
		`<h2 class="step">1. Create the Slack App</h2>`,
		"<p>For one workspace, on any Slack plan:</p>",
		`<a class="button" href="` + html.EscapeString(createURL) + `" target="_blank" rel="noopener">Create the Slack App for one workspace</a>`,
		`<p>For several workspaces of a Slack Enterprise Grid organisation, use this button instead. An Org Admin has to install the Slack App. <a href="https://pullcue.dev/docs/installation/slack-app/#enterprise-grid" target="_blank" rel="noopener">How that works</a></p>`,
		`<a class="button secondary" href="` + html.EscapeString(forOrgURL) + `" target="_blank" rel="noopener">Create the Slack App for an organisation</a>`,
		"<p>On Slack, pick your workspace, review the summary and click <strong>Create</strong>. For an organisation, pick any of its workspaces.</p>",
		`<details class="how">` + "\n<summary><span>Already have one?</span></summary>\n" + `<p>Open <a href="https://api.slack.com/apps" target="_blank" rel="noopener">api.slack.com/apps</a> and click <strong>PullCue</strong> in the list.</p>`,
		`<div class="notice warning">` + "\n" + `<p>That page also has "Your App Configuration Tokens" with a <strong>Generate Token</strong> button. This way does not need one. Leave it alone.</p>` + "\n</div>\n</details>",
		`<form method="post" action="/setup/slack/check" novalidate>`,
		`<h2 class="step">2. Create the app-level token</h2>`,
		"<ol>\n<li>On the <strong>Basic information</strong> page, under <strong>App-Level Tokens</strong>, click <strong>Generate Token and Scopes</strong>.</li>\n" +
			"<li>Name it pullcue, add the scope connections:write, and click <strong>Generate</strong>.</li>\n" +
			"<li>Copy the token and paste it here.</li>\n</ol>",
		`<label for="app">App-level token</label>`,
		`<input id="app" name="app" type="password" autocomplete="one-time-code" spellcheck="false" placeholder="xapp-..." pattern="\s*xapp-.*" data-clear>`,
		`<button type="button" class="secondary small" data-show="app" data-needs-script hidden>Show</button>`,
		`<span class="prefix">An app-level token starts with xapp-. This one does not.</span>`,
		`<details class="how">` + "\n<summary><span>Show me where</span></summary>\n" + `<img class="shot" src="/setup/assets/slack-app-token.png" width="1200" height="761" loading="lazy" alt="`,
		"<p>Leave <strong>Token rotation</strong> off. PullCue needs a token that does not expire, and Slack cannot turn rotation off again.</p>",
		"<p>Already have a token listed there? Click its name, then <strong>Copy</strong>.</p>\n</details>",
		`<h2 class="step">3. Install the Slack App and copy the bot token</h2>`,
		"<ol>\n<li>In the left sidebar, click <strong>Install App</strong> and install it to your workspace. For an organisation, an Org Admin clicks <strong>Install to organization</strong> instead.</li>\n" +
			"<li>Click <strong>Copy</strong> next to <strong>Bot User OAuth Token</strong> and paste it here.</li>\n</ol>",
		`<label for="bot">Bot User OAuth Token</label>`,
		`<input id="bot" name="bot" type="password" autocomplete="one-time-code" spellcheck="false" placeholder="xoxb-..." pattern="\s*(xoxb-|xoxe\.).*" data-clear>`,
		`<button type="button" class="secondary small" data-show="bot" data-needs-script hidden>Show</button>`,
		`<span class="prefix">A bot token starts with xoxb-. This one does not.</span>`,
		`<details class="how">` + "\n<summary><span>Show me where</span></summary>\n" + `<img class="shot" src="/setup/assets/slack-bot-token.png" width="1200" height="332" loading="lazy" alt="`,
		"<p>If your workspace requires approval, the button asks for approval instead: install once an admin has approved the request.</p>\n</details>",
		`<details class="how">` + "\n<summary><span>Installing it for an organisation?</span></summary>\n<p>If you created the Slack App for one workspace, first click <strong>Opt-In</strong> under <strong>Org Level Apps</strong> in its settings.</p>\n",
		"under <strong>Integrations</strong> and then <strong>Installed apps</strong>, the Org Admin adds it to each workspace that should have it, with <strong>Add to more workspaces</strong> in its menu. Nobody can use PullCue until then.</p>\n</details>",
		"<hr>\n" + `<p><button type="submit">Check the tokens</button> <span class="note">PullCue asks Slack about each and says what it found.</span></p>` + "\n</form>",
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
	if strings.Contains(body, " open") || strings.Count(body, "<details") != 4 {
		t.Errorf("a disclosure is open, or there are not four:\n%s", body)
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
	for _, m := range tokenPatternRE.FindAllStringSubmatch(slackManualGet(w, c).Body.String(), -1) {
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
		!strings.Contains(body, `<a href="/setup/slack/manual">Back to the setup page</a>`) || f.callCount() != 0 {
		t.Errorf("%d, %d calls:\n%s", rec.Code, f.callCount(), body)
	}
}

// When both stored tokens are wrong, the half's reasons come in the order
// the screen for the way by hand asks for the tokens.
func TestSlackReasonsOrder(t *testing.T) {
	refused := func(reason string) slackapp.TokenCheck {
		return slackapp.TokenCheck{Given: true, Err: errors.New("invalid_auth"), Refused: true, Reason: reason}
	}
	c := &slackapp.Check{Bot: refused("The bot token."), App: refused("The app-level token.")}
	if got := slackView(allSlack, c).Reasons; !slices.Equal(got, []string{"The app-level token.", "The bot token."}) {
		t.Errorf("the reasons are %q", got)
	}
}
