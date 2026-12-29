// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/slackapp"
)

const (
	configTail = "1-Mi0yLTEyMzQ1Njc4-9c8b7a"
	goodConfig = "xoxe.xoxp-" + configTail
	slackCode  = "4444.5555.slackcode66"
)

// neverShown is what no answer, no log line and nothing the wizard keeps may
// hold any part of, whatever happens.
var neverShown = []string{configTail, slackClientSecret, slackVerification, slackSigning, slackCode}

// postConfig posts a configuration token to the Slack half's first form.
func postConfig(w *Wizard, c *http.Cookie, origin, token string) *httptest.ResponseRecorder {
	return postConfigCtx(context.Background(), w, c, origin, token)
}

func postConfigCtx(ctx context.Context, w *Wizard, c *http.Cookie, origin, token string) *httptest.ResponseRecorder {
	return postConfigForm(ctx, w, c, origin, url.Values{"config": {token}, "for": {"workspace"}})
}

// postConfigOrg posts a configuration token for a whole organisation.
func postConfigOrg(w *Wizard, c *http.Cookie, token string) *httptest.ResponseRecorder {
	return postConfigForm(context.Background(), w, c, testOrigin, url.Values{"config": {token}, "for": {"organization"}})
}

func postConfigForm(ctx context.Context, w *Wizard, c *http.Cookie, origin string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, SlackCreatePath, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if c != nil {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	w.CreateSlack(rec, r)
	return rec
}

func slackInstallGet(w *Wizard, c *http.Cookie) *httptest.ResponseRecorder {
	return getPage(w.SlackInstallPage, SlackInstallPath, c)
}

func slackSecretsGet(w *Wizard, c *http.Cookie) *httptest.ResponseRecorder {
	return getPage(w.SlackSecretsPage, SlackSecretsPath, c)
}

// slackSaved presses "I have saved it" under the block of the Slack App the
// stand-in creates.
func slackSaved(w *Wizard, c *http.Cookie, origin string) *httptest.ResponseRecorder {
	return slackSavedFor(w, c, origin, "A1")
}

// slackSavedFor presses "I have saved it" on the page that shows the Slack
// App id.
func slackSavedFor(w *Wizard, c *http.Cookie, origin, id string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, SlackSavedPath, strings.NewReader(url.Values{"app": {id}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if c != nil {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	w.SlackSaved(rec, r)
	return rec
}

// slackBack is the browser coming back from Slack with q.
func slackBack(w *Wizard, c *http.Cookie, q url.Values) *httptest.ResponseRecorder {
	return getPage(w.SlackInstalled, SlackInstalledPath+"?"+q.Encode(), c)
}

var installLinkRE = regexp.MustCompile(`<a class="button" href="(https://slack\.com/[^"]*)">Install the Slack App on Slack</a>`)

// installLink is where the install screen's button leads.
func installLink(t *testing.T, rec *httptest.ResponseRecorder) *url.URL {
	t.Helper()
	m := installLinkRE.FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("no link to install the Slack App: %d\n%s", rec.Code, rec.Body)
	}
	u, err := url.Parse(html.UnescapeString(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// slackState draws the install screen and gives its link's state.
func slackState(t *testing.T, w *Wizard, c *http.Cookie) string {
	t.Helper()
	return installLink(t, slackInstallGet(w, c)).Query().Get("state")
}

// createdWizard is a wizard, signed in, that has just created a Slack App.
func createdWizard(t *testing.T, f *fakeSlack) (*Wizard, *clock, *syncBuffer, *http.Cookie) {
	t.Helper()
	w, clk, logs := newWizard(t, Deps{SlackAPI: f.srv.URL + "/api/", SlackSpec: slackapp.CurrentSpec()})
	c := signIn(t, w)
	if rec := postConfig(w, c, testOrigin, goodConfig); rec.Code != http.StatusSeeOther {
		t.Fatalf("create: %d\n%s", rec.Code, rec.Body)
	}
	return w, clk, logs, c
}

// installedWizard is a wizard, signed in, whose new Slack App is installed
// and whose block is not saved.
func installedWizard(t *testing.T, f *fakeSlack) (*Wizard, *clock, *syncBuffer, *http.Cookie) {
	t.Helper()
	w, clk, logs, c := createdWizard(t, f)
	if rec := slackBack(w, c, url.Values{"code": {slackCode}, "state": {slackState(t, w, c)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("install: %d\n%s", rec.Code, rec.Body)
	}
	return w, clk, logs, c
}

// noAnswerYet is what both last screens say below that list.
const noAnswerYet = "<p>PullCue does not answer <code>/pullcue</code> in Slack while it is in setup mode. It answers once the GitHub App is set up too, the setup token is removed and PullCue is restarted.</p>\n"

// leftOnSlack is what is left once the Slack App is installed.
const leftOnSlack = `<p><strong>What is left</strong></p>
<ol>
<li>Delete the configuration token. On <a href="https://api.slack.com/apps" target="_blank" rel="noopener">api.slack.com/apps</a>, under <strong>Your App Configuration Tokens</strong>, click the bin beside it. PullCue kept no copy, but until the token is deleted or 12 hours pass, whoever holds it can change or delete your Slack Apps.</li>
<li>Add the secrets to PullCue, or pass them to the person who will, over a secure channel and not by email or chat. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to add them</a></li>
<li>Restart PullCue.</li>
</ol>
` + noAnswerYet

// inOrder checks that body holds each of wants, in their order.
func inOrder(t *testing.T, name, body string, wants []string) {
	t.Helper()
	rest := body
	for _, want := range wants {
		_, after, ok := strings.Cut(rest, want)
		if !ok {
			t.Errorf("%s lacks %q, or has it out of order:\n%s", name, want, body)
			continue
		}
		rest = after
	}
}

// printed is everything that printing or logging the wizard, or what it
// holds of a Slack App, could show.
func printed(t *testing.T, w *Wizard) string {
	t.Helper()
	var b strings.Builder
	log := slog.New(slog.NewTextHandler(&b, nil))
	values := []any{w, w.slackRun, w.slackCreating}
	if w.slackRun != nil {
		values = append(values, *w.slackRun)
	}
	for _, v := range values {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
			fmt.Fprintf(&b, verb+"\n", v)
		}
		log.Info("printed", "value", v)
	}
	if w.slackRun != nil {
		data, err := json.Marshal(w.slackRun.app)
		if err != nil {
			// A function has no JSON.
			data = []byte(err.Error())
		}
		b.Write(data)
	}
	return b.String()
}

// The whole way, from a pasted configuration token to both tokens held. The
// only answer that holds a token is the last screen, and nothing holds the
// configuration token, the client secret, the code or what PullCue does not
// use of Slack's answer.
func TestSlackCreateInstall(t *testing.T) {
	f := newFakeSlack(t)
	w, _, logs := newWizard(t, Deps{SlackAPI: f.srv.URL + "/api/", SlackSpec: slackapp.CurrentSpec()})
	c := signIn(t, w)
	answers := map[string]*httptest.ResponseRecorder{"the first screen": slackGet(w, c)}
	checkHeaders(t, answers["the first screen"])

	rec := postConfig(w, c, testOrigin, " "+goodConfig+"\n")
	answers["creating"] = rec
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup/slack/install" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("create: %d, %v\n%s", rec.Code, rec.Header(), rec.Body)
	}
	if f.seen[0] != goodConfig {
		t.Error("Slack was not sent the configuration token without the spaces around it")
	}
	sent := f.sent("apps.manifest.create")
	if sent.Get("generate_app_token") != "true" || !strings.Contains(sent.Get("manifest"), testBase+"/setup/slack/installed") || strings.Contains(sent.Encode(), configTail) {
		t.Errorf("Slack was sent %v", sent)
	}
	held := append([]string{goodBot, goodApp}, neverShown...)
	if s := holdsPart(printed(t, w), held); s != "" {
		t.Errorf("printing the wizard after creating shows %q", s)
	}

	rec = slackInstallGet(w, c)
	answers["the install screen"] = rec
	checkHeaders(t, rec)
	if rec.Code != http.StatusOK {
		t.Errorf("the install screen: %d", rec.Code)
	}
	link := installLink(t, rec)
	q := link.Query()
	if link.Host != "slack.com" || q.Get("client_id") != "client-of-A1" || q.Get("redirect_uri") != testBase+"/setup/slack/installed" || len(q.Get("state")) < 20 {
		t.Errorf("the install link is %s", link)
	}
	if other := slackState(t, w, c); other == q.Get("state") {
		t.Error("two drawings give the same state")
	}
	answers["the secrets screen, not installed"] = slackSecretsGet(w, c)

	rec = slackBack(w, c, url.Values{"code": {slackCode}, "state": {q.Get("state")}})
	answers["the return"] = rec
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup/slack/secrets" ||
		rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("the return: %d, %v\n%s", rec.Code, rec.Header(), rec.Body)
	}
	if sent := f.sent("oauth.v2.access"); sent.Get("code") != slackCode || sent.Get("redirect_uri") != q.Get("redirect_uri") || sent.Get("client_secret") != slackClientSecret {
		t.Errorf("the exchange was sent %v", sent)
	}
	if s := holdsPart(printed(t, w), held); s != "" {
		t.Errorf("printing the wizard after the install shows %q", s)
	}
	if app := w.slackRun.app; app.ID != "A1" || !strings.Contains(fmt.Sprintf("%+v", app), "<nil>") {
		t.Errorf("the client secret is kept after the install: %+v", app)
	}
	answers["the install screen, installed"] = slackInstallGet(w, c)
	answers["the first screen, at the end"] = slackGet(w, c)
	answers["the way by hand"] = slackManualGet(w, c)
	answers["the setup home"] = get(w, c)
	for name, rec := range answers {
		if s := holdsPart(allOf(rec), held); s != "" {
			t.Errorf("%s holds %q", name, s)
		}
	}

	rec = slackSecretsGet(w, c)
	checkHeaders(t, rec)
	body := rec.Body.String()
	block := "PULLCUE_SLACK_BOT_TOKEN=" + goodBot + "\nPULLCUE_SLACK_APP_TOKEN=" + goodApp + "\n"
	inOrder(t, "the secrets screen", body, []string{
		"<title>Save the Slack App's secrets - PullCue</title>",
		`<div class="mark done face" aria-hidden="true">`,
		`<p class="trail"><a href="/setup">Setup home</a> / Slack App · Step 3 of 3</p>`,
		`<p>Slack installed <a class="pill" href="https://api.slack.com/apps/A1" target="_blank" rel="noopener">PullCue</a>. Connected to the <strong>Example</strong> workspace as <span class="pill">PullCue</span>. The app-level token works too, so PullCue can open its connection to Slack.</p>`,
		`<div class="notice warning">` + "\n<h2>Save these now. PullCue keeps no copy.</h2>\n<p>PullCue shows this block until you click <strong>I have saved it</strong>, for an hour at most. If you lose it, both tokens can still be copied from " +
			`<a href="https://api.slack.com/apps/A1" target="_blank" rel="noopener">the Slack App's settings</a> and checked on <a href="/setup/slack/manual">the page for a Slack App made by hand</a>.</p>` + "\n</div>",
		`<textarea id="pullcue-slack-secrets" readonly rows="3" aria-label="The block of secrets">` + block + "</textarea>",
		`data-copy="pullcue-slack-secrets"`,
		`download="pullcue-slack-secrets.env"`,
		leftOnSlack,
		`<form method="post" action="/setup/slack/saved" data-reload>` + "\n" + `<input type="hidden" name="app" value="A1">` + "\n" + `<p><label><input type="checkbox" required> I have downloaded the block or copied it somewhere safe.</label></p>` + "\n" + `<p><button type="submit">I have saved it</button></p>`,
	})
	if m := downloadLink.FindStringSubmatch(body); m == nil {
		t.Errorf("no Download link:\n%s", body)
	} else if got, err := base64.StdEncoding.DecodeString(m[1]); err != nil || string(got) != block {
		t.Errorf("the download is %q, %v", got, err)
	}
	if s := holdsPart(allOf(rec), neverShown); s != "" {
		t.Errorf("the secrets screen holds %q", s)
	}
	if rec := slackSecretsGet(w, nil); !isSignInForm(rec) || holdsPart(allOf(rec), held) != "" {
		t.Errorf("the secrets, signed out:\n%s", rec.Body)
	}

	log := logs.String()
	for _, want := range []string{`msg="Slack App created" slack_app=A1 workspace=example org_level=false`,
		`msg="Slack App installed" slack_app=A1 workspace=example bot_token=accepted app_token=accepted problems=0`} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %s:\n%s", want, log)
		}
	}
	if s := holdsPart(log, append(held, q.Get("state"))); s != "" {
		t.Errorf("the log holds %q:\n%s", s, log)
	}
}

// The two choices of the first screen, up to where "checked" stands.
const (
	chooseWorkspace = `<label><input type="radio" name="for" value="workspace"`
	chooseOrg       = `<label><input type="radio" name="for" value="organization"`
)

var configBoxRE = regexp.MustCompile(`<input id="config"[^>]*>`)

// configFilledIn reports whether the page has no box for the configuration
// token, or one with something in it.
func configFilledIn(body string) bool {
	box := configBoxRE.FindString(body)
	return box == "" || strings.Contains(box, "value=")
}

// orgWizard is a wizard, signed in, that has just created a Slack App for a
// whole organisation. Slack answers as after an install for the organisation.
func orgWizard(t *testing.T, f *fakeSlack) (*Wizard, *syncBuffer, *http.Cookie) {
	t.Helper()
	f.exchange = `{"ok":true,"access_token":"` + goodBot + `","token_type":"bot","team":null,"enterprise":{"id":"E1","name":"Acme Grid"},"is_enterprise_install":true}`
	f.auth[goodBot] = `{"ok":true,"team":"Acme Grid","user":"pull_cue","team_id":"E1","user_id":"U0BOT","bot_id":"B1","enterprise_id":"E1","is_enterprise_install":true}`
	w, logs := slackWizard(t, f)
	c := signIn(t, w)
	if rec := postConfigOrg(w, c, goodConfig); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != SlackInstallPath {
		t.Fatalf("create: %d\n%s", rec.Code, rec.Body)
	}
	return w, logs, c
}

// The whole way for an Enterprise Grid organisation: the manifest allows its
// install, the install screen says what to choose on Slack, and the last one
// says what an Org Admin still has to do.
func TestSlackCreateForOrg(t *testing.T) {
	f := newFakeSlack(t)
	w, logs, c := orgWizard(t, f)
	if m := f.sent("apps.manifest.create").Get("manifest"); !strings.Contains(m, `"org_deploy_enabled":true`) {
		t.Errorf("the manifest does not allow an install for the organisation: %s", m)
	}
	rec := slackInstallGet(w, c)
	inOrder(t, "the install screen", rec.Body.String(), []string{
		"in the <strong>example</strong> workspace, for your whole organisation. PullCue has used the configuration token and forgotten it.</p>",
		"<li>Slack asks where you want to use the Slack App. Keep <strong>An organization</strong> selected, with the right organisation below it. Do not choose <strong>A workspace</strong>.</li>\n" +
			"<li>Under <strong>Add to specific workspaces now</strong>, choose the workspaces that should have PullCue, up to 5. Nobody can use PullCue in a workspace until the Slack App is added to it. An Org Admin can add more later.</li>\n" +
			"<li>Click <strong>Allow</strong>.</li>\n<li>Slack sends you back here, to save the Slack App's secrets.</li>\n</ol>",
		`<p class="note">Only an Org Admin or Org Owner can install it for the organisation. If you are not one, give one the address of this setup page and the setup token. They sign in, click <strong>Continue</strong> beside the Slack App, install it and save its secrets. Then delete the configuration token yourself, on <a href="https://api.slack.com/apps" target="_blank" rel="noopener">api.slack.com/apps</a>. PullCue holds what it needs for an hour`,
	})
	if strings.Contains(rec.Body.String(), "requires approval") {
		t.Errorf("the install screen is the one for a workspace:\n%s", rec.Body)
	}

	rec = slackBack(w, c, url.Values{"code": {slackCode}, "state": {installLink(t, rec).Query().Get("state")}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != SlackSecretsPath {
		t.Fatalf("the return: %d\n%s", rec.Code, rec.Body)
	}
	left := `<li>Restart PullCue.</li>
<li>If it is not done yet, an Org Admin adds the Slack App to each workspace that should have it, in the organisation's admin dashboard. Nobody can use PullCue until then.</li>
</ol>
` + noAnswerYet
	inOrder(t, "the secrets screen", slackSecretsGet(w, c).Body.String(), []string{
		`Connected to the <strong>Acme Grid</strong> organisation as <span class="pill">PullCue</span>.`, "PULLCUE_SLACK_BOT_TOKEN=" + goodBot, left})
	if rec := slackSaved(w, c, testOrigin); rec.Code != http.StatusSeeOther {
		t.Fatalf("saved: %d", rec.Code)
	}
	inOrder(t, "the secrets screen, saved", slackSecretsGet(w, c).Body.String(), []string{"Its secrets have been saved", left})
	for _, want := range []string{`msg="Slack App created" slack_app=A1 workspace=example org_level=true`, `msg="Slack App installed"`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log lacks %s:\n%s", want, logs)
		}
	}
}

// A Slack App made for an organisation, but installed on one workspace, is
// not taken. It can be installed again at once, or finished by hand after the
// hour.
func TestSlackOrgOnOneWorkspace(t *testing.T) {
	f := newFakeSlack(t)
	w, clk, logs := newWizard(t, Deps{SlackAPI: f.srv.URL + "/api/", SlackSpec: slackapp.CurrentSpec()})
	c := signIn(t, w)
	if rec := postConfigOrg(w, c, goodConfig); rec.Code != http.StatusSeeOther {
		t.Fatalf("create: %d", rec.Code)
	}
	for _, answer := range []string{f.exchange, `{"ok":true,"access_token":"` + goodBot + `","team":{"id":"T1","name":"Example"},"enterprise":{"id":"E1","name":"Acme Grid"},"is_enterprise_install":false}`} {
		f.exchange = answer
		rec := slackBack(w, c, url.Values{"code": {slackCode}, "state": {slackState(t, w, c)}})
		checkHeaders(t, rec)
		if rec.Code != http.StatusOK {
			t.Errorf("the return: %d", rec.Code)
		}
		inOrder(t, "the return", rec.Body.String(), []string{
			"<title>The Slack App was installed on one workspace - PullCue</title>",
			"<p>You chose a whole organisation, but on Slack&#39;s page the Slack App was allowed for one workspace. PullCue would work in that workspace alone.</p>",
			"<p>Install it again, and on Slack&#39;s page keep &#34;An organization&#34; selected. Only an Org Admin or Org Owner can install it for the organisation.</p>",
			"<p>If one workspace is all you need, create another Slack App, for one workspace. That page says how to delete this one first.</p>",
			`<a href="/setup/slack/install">Install the Slack App again</a>`,
			`<a href="/setup/slack">Create one for one workspace</a>`,
		})
		if s := holdsPart(allOf(rec)+logs.String()+printed(t, w), append([]string{goodBot, goodApp}, neverShown...)); s != "" {
			t.Errorf("the answer, the log or the wizard holds %q", s)
		}
		if n := f.called("auth.test"); n != 0 || !w.slackRun.installable() {
			t.Errorf("%d checks of the bot token, and it can be installed again: %v", n, w.slackRun.installable())
		}
	}
	if want := `msg="Slack App installed on one workspace and not the organisation, so it is not used" slack_app=A1`; !strings.Contains(logs.String(), want) {
		t.Errorf("the log lacks %s:\n%s", want, logs)
	}
	clk.t = clk.t.Add(time.Hour)
	if body := slackInstallGet(w, c).Body.String(); !strings.Contains(body, "install it under <strong>Install App</strong> with <strong>Install to organization</strong>, which takes an Org Admin, and paste") {
		t.Errorf("after the hour:\n%s", body)
	}
}

// A creation that failed leaves the choice as it was, and anything but the
// organisation's own value is one workspace.
func TestSlackCreateKeepsChoice(t *testing.T) {
	f := newFakeSlack(t)
	f.create = `{"ok":false,"error":"token_expired"}`
	w, _ := slackWizard(t, f)
	c := signIn(t, w)
	for value, org := range map[string]bool{"organization": true, "workspace": false, "": false, "both": false} {
		body := postConfigForm(context.Background(), w, c, testOrigin, url.Values{"config": {goodConfig}, "for": {value}}).Body.String()
		if strings.Contains(body, chooseOrg+" checked>") != org || strings.Contains(body, chooseWorkspace+" checked>") == org {
			t.Errorf("%q: the choice is not kept:\n%s", value, body)
		}
		if sent := f.sent("apps.manifest.create").Get("manifest"); strings.Contains(sent, `"org_deploy_enabled":true`) != org {
			t.Errorf("%q: Slack was sent %s", value, sent)
		}
	}
}

// The first screen, in its order, with the box hidden as it is typed in and
// the pattern that lets a configuration access token through.
func TestSlackCreateScreen(t *testing.T) {
	w, _ := slackWizard(t, newFakeSlack(t))
	if rec := slackGet(w, nil); !isSignInForm(rec) {
		t.Errorf("signed out:\n%s", rec.Body)
	}
	rec := slackGet(w, signIn(t, w))
	checkHeaders(t, rec)
	body := rec.Body.String()
	inOrder(t, "the first screen", body, []string{
		"<title>Create the Slack App - PullCue</title>",
		`<p class="trail"><a href="/setup">Setup home</a> / Slack App · Step 1 of 3</p>`,
		"<main>\n<p>PullCue talks to Slack through a Slack App in your workspace. PullCue can create it for you: you paste one token from Slack, click <strong>Allow</strong> once, and come back here for the Slack App's secrets.</p>",
		`<h2 class="step">1. Generate a configuration token</h2>`,
		`<a href="https://api.slack.com/apps" target="_blank" rel="noopener">api.slack.com/apps</a>`,
		"under <strong>Your App Configuration Tokens</strong>, click <strong>Generate Token</strong> and pick your workspace. For an Enterprise Grid organisation, any of its workspaces will do.</p>\n<p>Copy the <strong>access token</strong>, not the refresh token.</p>",
		`<p class="note">Whoever holds this token can create, change and delete your Slack Apps in that workspace, for 12 hours. PullCue uses it only to create the Slack App and give it its icon, and keeps no copy. The last screen says how to delete it.</p>`,
		`<h2 class="step">2. Paste it here</h2>`,
		`<form method="post" action="/setup/slack/create" novalidate>`,
		`<label for="config">Configuration access token</label>`,
		`<input id="config" name="config" type="password" autocomplete="one-time-code" spellcheck="false" placeholder="xoxe.xoxp-..." pattern="\s*xoxe\.xoxp-.*" data-clear>`,
		`<button type="button" class="secondary small" data-show="config" data-needs-script hidden>Show</button>`,
		`<span class="prefix">A configuration access token starts with xoxe.xoxp-. This one does not.</span>`,
		"<p>Where will people use PullCue?</p>\n",
		chooseWorkspace + " checked> In one workspace</label>",
		chooseOrg + "> In several workspaces of an Enterprise Grid organisation</label>",
		`<p class="note">For an organisation, an Org Admin or Org Owner has to do the next step, which installs the Slack App, within an hour.</p>`,
		`<button type="submit">Create the Slack App</button> <span class="note">Next: install it on Slack</span>`,
		"<hr>\n" + `<p><a href="/setup/slack/manual">Create the Slack App by hand instead</a>. That page also checks the tokens of a Slack App you already have.</p>`,
	})
	if strings.Contains(body, "was not created") || configFilledIn(body) {
		t.Errorf("the first screen says a creation failed, or fills in the box:\n%s", body)
	}
	pattern := regexp.MustCompile(`^(?:\s*xoxe\.xoxp-.*)$`)
	for value, ok := range map[string]bool{goodConfig: true, " " + goodConfig: true, "xoxe-1-refresh": false, goodBot: false, goodApp: false, "xoxe.xoxb-1": false} {
		if pattern.MatchString(value) != ok {
			t.Errorf("the pattern lets %q through: %v", value, !ok)
		}
	}
}

// Slack sends the browser back only to an HTTPS address, so without one the
// first screen leads to the way by hand, and its form is not taken.
func TestSlackCreateWithoutHTTPS(t *testing.T) {
	f := newFakeSlack(t)
	w, _, _ := newWizard(t, Deps{BaseURL: "http://localhost:8080", SlackAPI: f.srv.URL + "/api/", SlackSpec: slackapp.CurrentSpec()})
	rec := httptest.NewRecorder()
	w.SignIn(rec, signInRequest(testToken, "http://localhost:8080"))
	c := rec.Result().Cookies()[0]
	for name, rec := range map[string]*httptest.ResponseRecorder{"drawn": slackGet(w, c), "posted": postConfig(w, c, "http://localhost:8080", goodConfig)} {
		checkHeaders(t, rec)
		body := rec.Body.String()
		inOrder(t, name, body, []string{
			"<p>PullCue talks to Slack",
			`<p class="wrong">PullCue's address, http://localhost:8080, is not HTTPS, and Slack sends people back only to an HTTPS address. Create the Slack App by hand instead.</p>`,
			`<a href="/setup/slack/manual">Create the Slack App by hand instead</a>`,
		})
		if rec.Code != http.StatusOK || strings.Contains(body, "<form") || strings.Contains(body, `<h2 class="step">`) || holdsPart(allOf(rec), neverShown) != "" {
			t.Errorf("%s: %d:\n%s", name, rec.Code, body)
		}
	}
	if f.callCount() != 0 {
		t.Errorf("%d calls to Slack", f.callCount())
	}
}

// A creation that fails is answered with the first screen, its box empty,
// under the reason. The token is in no answer, no log line and nothing the
// wizard keeps, and a token that is certain to be of another kind goes
// nowhere.
func TestSlackCreateFails(t *testing.T) {
	for _, tt := range []struct {
		name, token string
		change      func(*fakeSlack)
		want        string
		calls       int
	}{
		{"nothing pasted", "  ", nil, "No token was entered. Paste the access token.", 0},
		{"the refresh token", "xoxe-" + configTail, nil, "This is the refresh token.", 0},
		{"a bot token", "xoxb-" + configTail, nil, "This token belongs to a Slack App that already exists.", 0},
		{"an app-level token", "xapp-" + configTail, nil, "This token belongs to a Slack App that already exists.", 0},
		{"a user token", "xoxp-" + configTail, nil, "This token belongs to a Slack App that already exists.", 0},
		{"not recognised", goodConfig, func(f *fakeSlack) { f.create = `{"ok":false,"error":"invalid_auth"}` }, "Slack does not recognise this token.", 1},
		{"no known prefix", configTail, func(f *fakeSlack) { f.create = `{"ok":false,"error":"invalid_auth"}` }, "Slack does not recognise this token.", 1},
		{"too soon", goodConfig, func(f *fakeSlack) { f.status = http.StatusTooManyRequests }, "Slack lets a configuration token create a Slack App about once a minute.", 1},
		{"settings refused, repeating the token", goodConfig, func(f *fakeSlack) {
			f.create = `{"ok":false,"error":"invalid_manifest","errors":[{"message":"<b>Bad</b> ` + goodConfig + `","pointer":"/x"}]}`
		}, "Slack refused PullCue&#39;s settings for the Slack App: &lt;b&gt;Bad&lt;/b&gt; [secret] (/x).", 1},
		{"an unknown code", goodConfig, func(f *fakeSlack) { f.create = `{"ok":false,"error":"odd_code"}` }, "Slack did not create the Slack App. Its answer was odd_code.", 1},
		{"a fault repeating the token", goodConfig, func(f *fakeSlack) { f.status, f.create = http.StatusBadGateway, goodConfig }, "Slack reported a fault of its own: HTTP 502.", 1},
		{"unreachable", goodConfig, func(f *fakeSlack) { f.srv.Close() }, "Slack could not be reached: ", 0},
		{"an answer that lacks something", goodConfig, func(f *fakeSlack) { f.create = createAnswer("A7", "") },
			"Slack created a Slack App, but its answer lacked what PullCue needs to finish.", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			if tt.change != nil {
				tt.change(f)
			}
			w, logs := slackWizard(t, f)
			c := signIn(t, w)
			rec := postConfig(w, c, testOrigin, tt.token)
			if rec.Code != http.StatusOK {
				t.Errorf("status %d", rec.Code)
			}
			checkHeaders(t, rec)
			body := rec.Body.String()
			incomplete := strings.Contains(tt.want, "its answer lacked")
			heading := "The Slack App was not created"
			if incomplete {
				heading = "PullCue could not finish creating the Slack App"
			}
			inOrder(t, "the answer", body, []string{
				"<title>Create the Slack App - PullCue</title>",
				`<div class="notice danger">` + "\n<h2>" + heading + "</h2>\n<p>" + tt.want,
				`<p class="note">PullCue did not keep the token.</p>` + "\n</div>\n<p>PullCue talks to Slack",
				`<input id="config" name="config" type="password"`,
			})
			settings := `<p><a href="https://api.slack.com/apps/A7" target="_blank" rel="noopener">Open the Slack App's settings</a></p>`
			if got := strings.Contains(body, settings); got != incomplete || configFilledIn(body) {
				t.Errorf("the settings are linked: %v, want %v, or the box is filled in:\n%s", got, incomplete, body)
			}
			secrets := append([]string{goodApp}, neverShown...)
			for name, s := range map[string]string{"the answer": allOf(rec), "the log": logs.String(), "the wizard": printed(t, w),
				"the screen drawn again": allOf(slackGet(w, c)), "the install screen": allOf(slackInstallGet(w, c))} {
				if part := holdsPart(s, secrets); part != "" {
					t.Errorf("%s holds %q:\n%s", name, part, s)
				}
			}
			if w.slackRun != nil || f.callCount() != tt.calls {
				t.Errorf("a Slack App is held: %v; %d calls to Slack, want %d", w.slackRun != nil, f.callCount(), tt.calls)
			}
			line := `level=ERROR msg="Slack App not created"`
			switch {
			case incomplete:
				line = `level=ERROR msg="Slack App created, but Slack's answer lacks what PullCue needs to install it"`
			case strings.Contains(tt.want, "a fault of its own"):
				line = `level=ERROR msg="Slack App not set up, but it may exist on Slack"`
			case strings.Contains(tt.want, "oken"): // the token is wrong, or was used a moment ago
				line = `level=INFO msg="Slack App not created"`
			}
			if !strings.Contains(logs.String(), line) {
				t.Errorf("the log lacks the outcome:\n%s", logs)
			}
		})
	}
}

// Creating needs the setup page's origin and a sign-in, and a form that can
// be read. Without them Slack is not called.
func TestSlackCreateRefused(t *testing.T) {
	f := newFakeSlack(t)
	w, logs := slackWizard(t, f)
	c := signIn(t, w)
	for _, origin := range []string{"", "null", "https://elsewhere.example.com"} {
		if rec := postConfig(w, c, origin, goodConfig); rec.Code != http.StatusForbidden || holdsPart(allOf(rec), neverShown) != "" {
			t.Errorf("Origin %q: %d", origin, rec.Code)
		}
	}
	if rec := postConfig(w, nil, testOrigin, goodConfig); rec.Code != http.StatusUnauthorized || !isSignInForm(rec) || holdsPart(allOf(rec), neverShown) != "" {
		t.Errorf("no cookie: %d", rec.Code)
	}
	rec := postConfig(w, c, testOrigin, goodConfig+strings.Repeat("x", maxFormBody))
	checkHeaders(t, rec)
	if body := rec.Body.String(); rec.Code != http.StatusBadRequest || holdsPart(body, neverShown) != "" ||
		!strings.Contains(body, "The form could not be read. Go back to the setup page and paste the token again.") ||
		!strings.Contains(body, `<a href="/setup/slack">Back to the setup page</a>`) {
		t.Errorf("unreadable: %d\n%s", rec.Code, body)
	}
	if f.callCount() != 0 || holdsPart(logs.String(), neverShown) != "" {
		t.Errorf("%d calls to Slack, and the log:\n%s", f.callCount(), logs)
	}
}

// A token in the address, where logs and the browser's history would keep it,
// is not read by either form.
func TestSlackTokensInAddress(t *testing.T) {
	f := newFakeSlack(t)
	w, _ := slackWizard(t, f)
	c := signIn(t, w)
	for target, h := range map[string]http.HandlerFunc{
		SlackCreatePath + "?" + url.Values{"config": {goodConfig}}.Encode():       w.CreateSlack,
		CheckPath + "?" + url.Values{"bot": {goodBot}, "app": {goodApp}}.Encode(): w.CheckSlack,
	} {
		r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(""))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", testOrigin)
		r.AddCookie(c)
		rec := httptest.NewRecorder()
		h(rec, r)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "token was entered.") {
			t.Errorf("%s: %d\n%s", r.URL.Path, rec.Code, rec.Body)
		}
	}
	if f.callCount() != 0 {
		t.Errorf("%d calls to Slack", f.callCount())
	}
}

// Slack is not waited for longer than the limit, when it creates a Slack App
// or exchanges a code, though neither ends with the browser's request.
func TestSlackCallsAreBounded(t *testing.T) {
	if recheckTimeout != 15*time.Second {
		t.Errorf("the limit is %v", recheckTimeout)
	}
	f := newFakeSlack(t)
	w, _, _, c := createdWizard(t, f)
	state := slackState(t, w, c)
	limit := recheckTimeout
	defer func() { recheckTimeout = limit }()
	recheckTimeout = 50 * time.Millisecond
	ended := make(chan struct{})
	defer close(ended)
	f.wait = func(string) {
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
		}
	}
	for name, call := range map[string]func() *httptest.ResponseRecorder{
		"creating": func() *httptest.ResponseRecorder { return postConfig(w, c, testOrigin, goodConfig) },
		"exchanging": func() *httptest.ResponseRecorder {
			return slackBack(w, c, url.Values{"code": {slackCode}, "state": {state}})
		},
	} {
		if rec := call(); !strings.Contains(rec.Body.String(), "no complete answer came back in time") {
			t.Errorf("%s: %d\n%s", name, rec.Code, rec.Body)
		}
	}
}

// A creation that panics does not keep later ones waiting.
func TestSlackCreatePanics(t *testing.T) {
	w, _ := slackWizard(t, newFakeSlack(t))
	c := signIn(t, w)
	now := w.d.Now
	w.d.Now = func() time.Time { panic("no time") }
	func() {
		defer func() {
			if recover() == nil {
				t.Error("no panic")
			}
		}()
		w.createSlack(context.Background(), goodConfig, false)
	}()
	w.d.Now = now
	if w.slackCreating != nil {
		t.Fatal("the creation that panicked is still under way")
	}
	if rec := postConfig(w, c, testOrigin, goodConfig); rec.Code != http.StatusSeeOther {
		t.Errorf("a later click: %d\n%s", rec.Code, rec.Body)
	}
}

// iconByHand is how a last screen says to add the icon of the Slack App A1.
const iconByHand = `<li>Optional: give the Slack App its icon, if it does not have PullCue's yet. <a href="/setup/assets/slack-icon.png" download="slack-icon.png">Download slack-icon.png</a>, then add it in <a href="https://api.slack.com/apps/A1" target="_blank" rel="noopener">the Slack App's settings</a>, under <strong>Display information</strong> on the <strong>Basic information</strong> page.</li>`

// Slack gets PullCue's icon for the new Slack App, with the same configuration
// token. If it does not take it, setup goes on, and the last screen says how
// to add the icon by hand.
func TestSlackIcon(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*fakeSlack)
		log    string
	}{
		{"set", func(*fakeSlack) {}, `level=INFO msg="icon of the new Slack App set" slack_app=A1`},
		{"refused, repeating the token", func(f *fakeSlack) {
			f.icon = `{"ok":false,"error":"error_bad_format","errors":[{"message":"` + goodConfig + `"}]}`
		}, `level=WARN msg="could not set the icon of the new Slack App" slack_app=A1 workspace=example err="slack apps.icon.set: error_bad_format`},
		{"unreachable", func(f *fakeSlack) { f.down = map[string]bool{"apps.icon.set": true} }, `level=WARN msg="could not set the icon of the new Slack App"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			tt.change(f)
			w, _, logs, c := installedWizard(t, f)
			set := tt.name == "set"
			if set {
				if sent := f.sent("apps.icon.set"); sent.Get("app_id") != "A1" || !bytes.Equal(f.iconFile, assetFiles[slackIcon].body) || f.seen[1] != goodConfig {
					t.Errorf("Slack was sent %v and %d bytes, and the right token: %v", sent, len(f.iconFile), f.seen[1] == goodConfig)
				}
			}
			for range 2 {
				rec := slackSecretsGet(w, c)
				if strings.Contains(rec.Body.String(), iconByHand) == set {
					t.Errorf("the icon was set: %v, and the screen is\n%s", set, rec.Body)
				}
				checkLinks(t, "the secrets screen", rec.Body.String())
				slackSaved(w, c, testOrigin)
			}
			if !strings.Contains(logs.String(), tt.log) || holdsPart(logs.String()+printed(t, w), neverShown) != "" {
				t.Errorf("the log lacks %s, or it or the wizard holds a secret:\n%s", tt.log, logs)
			}
			if n := f.called("apps.icon.set"); n != 1 {
				t.Errorf("the icon was sent %d times", n)
			}
		})
	}
}

// The icon has its own time, not what creating the Slack App left over.
func TestSlackIconHasItsOwnTime(t *testing.T) {
	limit := recheckTimeout
	defer func() { recheckTimeout = limit }()
	recheckTimeout = 500 * time.Millisecond
	f := newFakeSlack(t)
	f.wait = func(method string) {
		if method == "apps.icon.set" {
			time.Sleep(recheckTimeout + 100*time.Millisecond)
		}
	}
	w, logs := slackWizard(t, f)
	if rec := postConfig(w, signIn(t, w), testOrigin, goodConfig); rec.Code != http.StatusSeeOther || w.slackRun.noIcon {
		t.Errorf("create: %d, and the icon is missing: %v\n%s", rec.Code, w.slackRun.noIcon, logs)
	}
}

// An icon that fails while the Slack App is being installed in another tab is
// still told on the last screen.
func TestSlackIconFailsDuringInstall(t *testing.T) {
	f := newFakeSlack(t)
	f.icon = `{"ok":false,"error":"internal_error"}`
	w, _ := slackWizard(t, f)
	c := signIn(t, w)
	created := make(chan struct{})
	installing, iconFailed := make(chan struct{}), make(chan struct{})
	f.wait = func(method string) {
		switch method {
		case "apps.icon.set":
			close(created)
			<-installing
		case "oauth.v2.access":
			close(installing)
			<-iconFailed
		}
	}
	go func() {
		defer close(iconFailed)
		postConfig(w, c, testOrigin, goodConfig)
	}()
	select {
	case <-created:
	case <-time.After(10 * time.Second):
		t.Fatal("no icon is sent")
	}
	if rec := slackBack(w, c, url.Values{"code": {slackCode}, "state": {slackState(t, w, c)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("install: %d\n%s", rec.Code, rec.Body)
	}
	if body := slackSecretsGet(w, c).Body.String(); !strings.Contains(body, iconByHand) {
		t.Errorf("the last screen does not say the icon is missing:\n%s", body)
	}
}

// Slack is not waited for longer than the icon's limit, and no icon is sent
// for a Slack App that has to be deleted.
func TestSlackIconIsBounded(t *testing.T) {
	limit := iconTimeout
	defer func() { iconTimeout = limit }()
	iconTimeout = 50 * time.Millisecond
	f := newFakeSlack(t)
	ended := make(chan struct{})
	defer close(ended)
	f.wait = func(method string) {
		if method == "apps.icon.set" {
			select {
			case <-ended:
			case <-time.After(5 * time.Second):
			}
		}
	}
	w, logs := slackWizard(t, f)
	c := signIn(t, w)
	if rec := postConfig(w, c, testOrigin, goodConfig); rec.Code != http.StatusSeeOther || !w.slackRun.noIcon {
		t.Errorf("create: %d, and the icon is missing: %v\n%s", rec.Code, w.slackRun.noIcon, logs)
	}
	f.set(func() { f.create = createAnswer("A7", "") })
	postConfig(w, c, testOrigin, goodConfig)
	if n := f.called("apps.icon.set"); n != 1 {
		t.Errorf("the icon was sent %d times", n)
	}
}

// waitForClick waits until a request waits for the creation under way.
func waitForClick(t *testing.T) {
	t.Helper()
	buf := make([]byte, 1<<20)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		for g := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			head, calls, _ := strings.Cut(g, "\n")
			if strings.Contains(head, "chan receive") && strings.HasPrefix(calls, "github.com/pullcue/pullcue/internal/setup.(*Wizard).createSlack(") {
				return
			}
		}
	}
	t.Error("no request waits for the creation under way")
}

// Two clicks on the button at once make one Slack App, and both have its
// outcome, whether it was created or not.
func TestSlackCreateTwoClicks(t *testing.T) {
	for _, tt := range []struct {
		name, create string
		status       int
	}{
		{"created", createAnswer("A1", goodApp), http.StatusSeeOther},
		{"not created", `{"ok":false,"error":"token_expired"}`, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			f.create = tt.create
			w, _ := slackWizard(t, f)
			c := signIn(t, w)
			recs := make([]*httptest.ResponseRecorder, 2)
			var wg sync.WaitGroup
			var once sync.Once
			f.wait = func(string) {
				once.Do(func() {
					wg.Go(func() { recs[1] = postConfig(w, c, testOrigin, goodConfig) })
					waitForClick(t)
				})
			}
			recs[0] = postConfig(w, c, testOrigin, goodConfig)
			wg.Wait()
			for i, rec := range recs {
				if rec.Code != tt.status || (tt.status == http.StatusOK) != strings.Contains(rec.Body.String(), "This configuration token has expired.") {
					t.Errorf("click %d: %d\n%s", i+1, rec.Code, rec.Body)
				}
			}
			if n := f.called("apps.manifest.create"); n != 1 {
				t.Errorf("%d Slack Apps asked for", n)
			}
			// Once it has ended, a click is a new one.
			f.wait = nil
			postConfig(w, c, testOrigin, goodConfig)
			if n := f.called("apps.manifest.create"); n != 2 {
				t.Errorf("%d Slack Apps asked for after a later click", n)
			}
		})
	}
}

// A browser that stops waiting, as it does on a second click, does not lose
// the Slack App Slack is creating, nor the install it is finishing.
func TestSlackBrowserStopsWaiting(t *testing.T) {
	f := newFakeSlack(t)
	w, _ := slackWizard(t, f)
	c := signIn(t, w)
	creating, stopCreating := context.WithCancel(context.Background())
	defer stopCreating()
	f.wait = func(string) { stopCreating() }
	postConfigCtx(creating, w, c, testOrigin, goodConfig)
	state := slackState(t, w, c)

	installing, stopInstalling := context.WithCancel(context.Background())
	defer stopInstalling()
	f.wait = func(string) { stopInstalling() }
	r := httptest.NewRequestWithContext(installing, http.MethodGet, SlackInstalledPath+"?"+url.Values{"code": {slackCode}, "state": {state}}.Encode(), nil)
	r.AddCookie(c)
	w.SlackInstalled(httptest.NewRecorder(), r)
	if rec := slackSecretsGet(w, c); !strings.Contains(rec.Body.String(), "PULLCUE_SLACK_BOT_TOKEN="+goodBot) {
		t.Errorf("the install was lost: %d\n%s", rec.Code, rec.Body)
	}
}

// The install screen in each of its states.
func TestSlackInstallScreen(t *testing.T) {
	f := newFakeSlack(t)
	w, clk, _ := newWizard(t, Deps{SlackAPI: f.srv.URL + "/api/", SlackSpec: slackapp.CurrentSpec()})
	c := signIn(t, w)
	if rec := slackInstallGet(w, nil); !isSignInForm(rec) {
		t.Errorf("signed out:\n%s", rec.Body)
	}
	const pill = `<a class="pill" href="https://api.slack.com/apps/A1" target="_blank" rel="noopener">PullCue</a>`
	trail := []string{"<title>Install the Slack App - PullCue</title>", `<p class="trail"><a href="/setup">Setup home</a> / Slack App · Step 2 of 3</p>` + "\n"}
	check := func(name string, want, notWant []string) {
		t.Helper()
		rec := slackInstallGet(w, c)
		checkHeaders(t, rec)
		body := rec.Body.String()
		if rec.Code != http.StatusOK {
			t.Errorf("%s: %d", name, rec.Code)
		}
		inOrder(t, name, body, append(trail, want...))
		for _, s := range notWant {
			if strings.Contains(body, s) {
				t.Errorf("%s has %q:\n%s", name, s, body)
			}
		}
	}
	check("none created", []string{"<p>PullCue holds no new Slack App. None has been created here since PullCue last started.</p>",
		`<p><a href="/setup/slack">Create the Slack App</a></p>`}, []string{"slack.com/oauth", `class="button"`})
	if rec := postConfig(w, c, testOrigin, goodConfig); rec.Code != http.StatusSeeOther {
		t.Fatalf("create: %d", rec.Code)
	}
	created := []string{
		"<p>Slack created " + pill + " in the <strong>example</strong> workspace. PullCue has used the configuration token and forgotten it.</p>",
		"<p><strong>What happens when you click</strong></p>\n<ol>\n<li>Slack lists what the Slack App may do and asks you to allow it. Click <strong>Allow</strong>.</li>\n<li>Slack sends you back here, to save the Slack App's secrets.</li>\n</ol>",
		`<a class="button" href="https://slack.com/oauth/v2/authorize?`,
		`<p class="note">If your workspace requires approval, Slack asks you to request it instead. Once an admin has approved the request, come back and click the button again. PullCue holds what it needs for an hour after creating the Slack App. After that, <a href="/setup/slack/manual">finish by hand</a>.</p>`,
	}
	check("created", created, []string{"None has been created", "more than an hour ago"})
	start := clk.t
	clk.t = start.Add(time.Hour - time.Second)
	check("within the hour", created, nil)
	state := slackState(t, w, c)

	clk.t = start.Add(time.Hour)
	for range 2 {
		check("the hour passed", []string{
			"<p>Slack created " + pill + " more than an hour ago, and PullCue no longer holds what it needs to install it.</p>",
			`<p>Finish by hand: open <a href="https://api.slack.com/apps/A1" target="_blank" rel="noopener">the Slack App's settings</a>, install it under <strong>Install App</strong>, and paste its two tokens into <a href="/setup/slack/manual">the page for a Slack App made by hand</a>. The app-level token is already listed under <strong>App-Level Tokens</strong>: click its name, then <strong>Copy</strong>.</p>`,
			`<p>Or delete the Slack App and <a href="/setup/slack">start again</a>.</p>`,
		}, []string{"slack.com/oauth", "What happens when you click"})
	}
	if w.slackRun.app.ID != "A1" || !w.slackRun.expired || !strings.Contains(fmt.Sprintf("%+v", w.slackRun.app), "<nil>") {
		t.Errorf("the hour passed, and the wizard holds %+v", w.slackRun)
	}
	// The state is still good, and what it was for is gone.
	checkNotInstalled(t, slackBack(w, c, url.Values{"code": {slackCode}, "state": {state}}), http.StatusBadRequest,
		"PullCue no longer holds what it needs to finish the install.")
	if rec := slackSecretsGet(w, c); !strings.Contains(rec.Body.String(), "The Slack App is created but not installed.") {
		t.Errorf("the secrets after the hour: %d\n%s", rec.Code, rec.Body)
	}

	// A new one takes its place.
	f.create = createAnswer("A2", goodApp)
	if rec := postConfig(w, c, testOrigin, goodConfig); rec.Code != http.StatusSeeOther {
		t.Fatalf("create again: %d", rec.Code)
	}
	if rec := slackBack(w, c, url.Values{"code": {slackCode}, "state": {slackState(t, w, c)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("install: %d\n%s", rec.Code, rec.Body)
	}
	check("installed", []string{"<p>The Slack App is installed.</p>\n" + `<p><a class="button" href="/setup/slack/secrets">Save its secrets</a></p>`},
		[]string{"slack.com/oauth", "PullCue holds no new"})
	slackSavedFor(w, c, testOrigin, "A2")
	check("saved", []string{"<p>The Slack App is installed and its secrets have been saved.</p>\n" + `<p><a class="button" href="/setup">Finish</a>`},
		[]string{"slack.com/oauth", "Save its secrets"})
}

// checkNotInstalled checks the short page for a return that installed
// nothing.
func checkNotInstalled(t *testing.T, rec *httptest.ResponseRecorder, status int, line string) {
	t.Helper()
	checkHeaders(t, rec)
	body := rec.Body.String()
	if rec.Code != status {
		t.Errorf("status %d, want %d", rec.Code, status)
	}
	inOrder(t, "the page", body, []string{"<title>The Slack App was not installed - PullCue</title>", "<p>" + line + "</p>",
		`<a href="/setup/slack/install">Install the Slack App</a>`})
	if s := holdsPart(allOf(rec), append([]string{goodBot, goodApp}, neverShown...)); s != "" {
		t.Errorf("the page holds %q", s)
	}
}

// Every return from Slack that installs nothing has its page. All but a
// state that is not good leave the Slack App held, so that a new click on
// the button finishes.
func TestSlackReturnFails(t *testing.T) {
	for _, tt := range []struct {
		name   string
		query  url.Values
		change func(*fakeSlack)
		status int
		line   string
		calls  int
	}{
		{"cancelled", url.Values{"error": {"access_denied"}}, nil, http.StatusOK,
			"You clicked Cancel on Slack, so nothing was installed. The Slack App still exists, and PullCue still holds what it needs to install it.", 0},
		{"another reason", url.Values{"error": {"invalid_scope"}}, nil, http.StatusOK,
			"Slack sent you back without installing the Slack App. Its reason was invalid_scope.", 0},
		{"a reason that is no code", url.Values{"error": {"Call +1 555 0100"}}, nil, http.StatusOK,
			"Slack sent you back without installing the Slack App.", 0},
		{"a reason that is too long", url.Values{"error": {strings.Repeat("a", 65)}, "code": {slackCode}}, nil, http.StatusOK,
			"Slack sent you back without installing the Slack App.", 0},
		{"the code refused", url.Values{"code": {slackCode}}, func(f *fakeSlack) { f.exchange = `{"ok":false,"error":"code_already_used"}` }, http.StatusBadGateway,
			"Slack did not hand over the bot token: code_already_used. Click Install again. Slack gives a new code each time.", 1},
		{"no bot token", url.Values{"code": {slackCode}}, func(f *fakeSlack) { f.exchange = `{"ok":true}` }, http.StatusBadGateway,
			"Slack did not hand over the bot token: its answer held none. Click Install again. Slack gives a new code each time.", 1},
		{"no code", url.Values{}, func(f *fakeSlack) { f.exchange = `{"ok":false,"error":"invalid_code"}` }, http.StatusBadGateway,
			"Slack did not hand over the bot token: invalid_code. Click Install again. Slack gives a new code each time.", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			w, _, logs, c := createdWizard(t, f)
			good := f.exchange
			if tt.change != nil {
				tt.change(f)
			}
			state := slackState(t, w, c)
			tt.query.Set("state", state)
			rec := slackBack(w, c, tt.query)
			checkNotInstalled(t, rec, tt.status, tt.line)
			if reason := tt.query.Get("error"); !slackapp.IsCode(reason) && reason != "" && strings.Contains(allOf(rec)+logs.String(), reason) {
				t.Errorf("the answer or the log repeats the reason %q", reason)
			}
			if n := f.called("oauth.v2.access"); n != tt.calls {
				t.Errorf("%d exchanges, want %d", n, tt.calls)
			}
			if s := holdsPart(logs.String(), append([]string{goodBot, goodApp, state}, neverShown...)); s != "" {
				t.Errorf("the log holds %q:\n%s", s, logs)
			}
			f.exchange = good
			if rec := slackBack(w, c, url.Values{"code": {slackCode}, "state": {slackState(t, w, c)}}); rec.Code != http.StatusSeeOther {
				t.Errorf("a new click does not finish: %d\n%s", rec.Code, rec.Body)
			}
		})
	}
}

// A return needs the sign-in and a state the install screen gave out, which
// works once and for an hour, and only for the Slack App it was made for.
func TestSlackReturnState(t *testing.T) {
	gh, f := newFakeGitHub(t), newFakeSlack(t)
	w, clk, _ := flowWizard(t, gh)
	w.d.SlackAPI, w.d.SlackSpec = f.srv.URL+"/api/", slackapp.CurrentSpec()
	c := signIn(t, w)
	back := func(c *http.Cookie, state string) *httptest.ResponseRecorder {
		return slackBack(w, c, url.Values{"code": {slackCode}, "state": {state}})
	}
	refused := func(name string, rec *httptest.ResponseRecorder) {
		t.Helper()
		checkHeaders(t, rec)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, rec.Code)
		}
		inOrder(t, name, rec.Body.String(), []string{"<title>This return from Slack cannot be used - PullCue</title>",
			"<p>It was used already, it is more than an hour old, or PullCue restarted after the button was clicked.</p>",
			"<p>If the Slack App&#39;s secrets are not saved yet, go back to the setup home, which says what is left.</p>",
			`<a href="/setup">Setup home</a>`})
	}
	refused("nothing created", back(c, "a-state"))
	create := func() {
		t.Helper()
		if rec := postConfig(w, c, testOrigin, goodConfig); rec.Code != http.StatusSeeOther {
			t.Fatalf("create: %d", rec.Code)
		}
	}
	create()
	refused("no state", back(c, ""))
	refused("an unknown state", back(c, "a-state"))
	refused("a GitHub state", back(c, stateOf(t, w, c)))
	if rec := created(w, "code-1", slackState(t, w, c), nil); rec.Code != http.StatusBadRequest {
		t.Errorf("GitHub's return with a Slack state: %d", rec.Code)
	}

	// Expired, though a later creation holds a Slack App.
	old := slackState(t, w, c)
	clk.t = clk.t.Add(time.Hour)
	refused("an old state", back(c, old))

	create()
	replaced := slackState(t, w, c)
	create()
	refused("the state of a Slack App that was replaced", back(c, replaced))

	if f.called("oauth.v2.access") != 0 {
		t.Error("a return that cannot be used was exchanged")
	}

	// Signed out, the state is left for later, and works once.
	state, second := slackState(t, w, c), slackState(t, w, c)
	if rec := back(nil, state); rec.Code != http.StatusOK || !isSignInForm(rec) {
		t.Errorf("signed out: %d\n%s", rec.Code, rec.Body)
	}
	if rec := back(c, state); rec.Code != http.StatusSeeOther {
		t.Errorf("signed in: %d\n%s", rec.Code, rec.Body)
	}
	refused("a used state", back(c, state))

	// A second click on the button comes back to an installed Slack App.
	if rec := back(c, second); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != SlackSecretsPath || f.called("oauth.v2.access") != 1 {
		t.Errorf("a second return: %d, %d exchanges", rec.Code, f.called("oauth.v2.access"))
	}
}

// Of two returns at once, both lead to the secrets, and the first to end is
// the one kept. One whose Slack App was replaced meanwhile keeps nothing.
func TestSlackReturnOvertaken(t *testing.T) {
	const otherBot = "xoxb-9999-8888-otherbottoken"
	back := func(w *Wizard, c *http.Cookie, state string) *httptest.ResponseRecorder {
		return slackBack(w, c, url.Values{"code": {slackCode}, "state": {state}})
	}
	t.Run("by another return", func(t *testing.T) {
		f := newFakeSlack(t)
		w, _, _, c := createdWizard(t, f)
		first, second := slackState(t, w, c), slackState(t, w, c)
		f.wait = func(string) {
			f.wait = nil
			if rec := back(w, c, second); rec.Code != http.StatusSeeOther {
				t.Errorf("the second return: %d", rec.Code)
			}
			f.exchange = `{"ok":true,"access_token":"` + otherBot + `"}`
		}
		if rec := back(w, c, first); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != SlackSecretsPath {
			t.Errorf("the first return: %d", rec.Code)
		}
		if body := slackSecretsGet(w, c).Body.String(); !strings.Contains(body, goodBot) || strings.Contains(body, otherBot) {
			t.Errorf("the block is not the first to end:\n%s", body)
		}
	})
	t.Run("by another Slack App", func(t *testing.T) {
		f := newFakeSlack(t)
		w, _, _, c := createdWizard(t, f)
		state := slackState(t, w, c)
		f.wait = func(string) {
			f.wait, f.create = nil, createAnswer("A2", goodApp)
			if rec := postConfig(w, c, testOrigin, goodConfig); rec.Code != http.StatusSeeOther {
				t.Errorf("create: %d", rec.Code)
			}
		}
		checkNotInstalled(t, back(w, c, state), http.StatusBadRequest, "PullCue no longer holds what it needs to finish the install.")
		if w.slackRun.app.ID != "A2" || !w.slackRun.installable() {
			t.Errorf("the wizard holds %+v", w.slackRun)
		}
	})
}

// A Slack App created after another takes its place, also once the other is
// installed. One that was not created leaves the other.
func TestSlackCreateReplaces(t *testing.T) {
	f := newFakeSlack(t)
	w, _, _, c := createdWizard(t, f)
	if rec := slackBack(w, c, url.Values{"code": {slackCode}, "state": {slackState(t, w, c)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("install: %d", rec.Code)
	}
	f.create = `{"ok":false,"error":"ratelimited"}`
	if rec := postConfig(w, c, testOrigin, goodConfig); rec.Code != http.StatusOK {
		t.Errorf("a refused creation: %d", rec.Code)
	}
	if body := slackSecretsGet(w, c).Body.String(); !strings.Contains(body, goodBot) {
		t.Errorf("a refused creation lost the Slack App held:\n%s", body)
	}
	f.create = createAnswer("A2", goodApp)
	if rec := postConfig(w, c, testOrigin, goodConfig); rec.Code != http.StatusSeeOther {
		t.Errorf("a second creation: %d", rec.Code)
	}
	if rec := slackSecretsGet(w, c); !strings.Contains(rec.Body.String(), "The Slack App is created but not installed.") || holdsPart(allOf(rec), []string{goodBot, goodApp}) != "" {
		t.Errorf("the first one's secrets: %d\n%s", rec.Code, rec.Body)
	}
	if got := installLink(t, slackInstallGet(w, c)).Query().Get("client_id"); got != "client-of-A2" {
		t.Errorf("the install link is for %s", got)
	}
}

// The secrets are held for an hour from the install, however long after the
// creation that was, and then only their screen's way out remains.
func TestSlackSecretsHeld(t *testing.T) {
	f := newFakeSlack(t)
	w, clk, _, c := createdWizard(t, f)
	clk.t = clk.t.Add(50 * time.Minute)
	if rec := slackBack(w, c, url.Values{"code": {slackCode}, "state": {slackState(t, w, c)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("install: %d", rec.Code)
	}
	clk.t = clk.t.Add(time.Hour - time.Second)
	for range 2 {
		if body := slackSecretsGet(w, c).Body.String(); !strings.Contains(body, goodBot) || !strings.Contains(body, goodApp) {
			t.Errorf("within the hour:\n%s", body)
		}
	}
	clk.t = clk.t.Add(time.Second)
	rec := slackSecretsGet(w, c)
	checkHeaders(t, rec)
	body := rec.Body.String()
	inOrder(t, "the hour passed", body, []string{
		`<p>Slack installed <a class="pill" href="https://api.slack.com/apps/A1" target="_blank" rel="noopener">PullCue</a>.</p>`,
		`<p>The hour to save its secrets has passed, and they are gone. Both tokens can still be copied from <a href="https://api.slack.com/apps/A1" target="_blank" rel="noopener">the Slack App's settings</a>: paste them into <a href="/setup/slack/manual">the page for a Slack App made by hand</a>.</p>`,
	})
	if rec.Code != http.StatusOK || strings.Contains(body, "<textarea") || holdsPart(allOf(rec), []string{goodBot, goodApp}) != "" || w.slackRun.tokens != nil {
		t.Errorf("the hour passed: %d\n%s", rec.Code, body)
	}
	if body := slackInstallGet(w, c).Body.String(); !strings.Contains(body, "The Slack App is installed.") {
		t.Errorf("the install screen after the hour:\n%s", body)
	}
}

// When the check of the two tokens finds a problem, the reasons come above
// the block, which is still shown.
func TestSlackInstalledWithProblems(t *testing.T) {
	f := newFakeSlack(t)
	w, _, logs, c := createdWizard(t, f)
	f.scopes = "commands,chat:write"
	if rec := slackBack(w, c, url.Values{"code": {slackCode}, "state": {slackState(t, w, c)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("install: %d\n%s", rec.Code, rec.Body)
	}
	rec := slackSecretsGet(w, c)
	checkHeaders(t, rec)
	body := rec.Body.String()
	inOrder(t, "the secrets screen", body, []string{
		"<p>Slack installed ", `<div class="notice danger">` + "\n<p>Slack installed the Slack App, but PullCue's check of its tokens found a problem.</p>\n<p>The bot token lacks the scopes ",
		"</div>", "PULLCUE_SLACK_BOT_TOKEN=" + goodBot,
	})
	if strings.Contains(body, "Connected to") || !strings.Contains(logs.String(), "problems=1") {
		t.Errorf("the screen says it is connected, or the log lacks the problem:\n%s\n%s", body, logs)
	}
}

// With no ID to link to, a Slack App's settings are in Slack's list.
func TestSlackSettingsURL(t *testing.T) {
	for id, want := range map[string]string{"A1": "https://api.slack.com/apps/A1", "": "https://api.slack.com/apps", "a/b?c": "https://api.slack.com/apps/a%2Fb%3Fc"} {
		if got := slackSettingsURL(id); got != want {
			t.Errorf("%q: %s, want %s", id, got, want)
		}
	}
}

// The last screen with nothing to show: no Slack App created, or one that is
// not installed.
func TestSlackSecretsNotYet(t *testing.T) {
	f := newFakeSlack(t)
	w, _ := slackWizard(t, f)
	c := signIn(t, w)
	check := func(name string, want string) {
		t.Helper()
		rec := slackSecretsGet(w, c)
		checkHeaders(t, rec)
		body := rec.Body.String()
		inOrder(t, name, body, []string{"<title>Save the Slack App's secrets - PullCue</title>", "Step 3 of 3", "<main>\n" + want + "</main>"})
		if rec.Code != http.StatusOK || strings.Contains(body, "mark done face") {
			t.Errorf("%s: %d, or it has a face:\n%s", name, rec.Code, body)
		}
	}
	check("none created", "<p>PullCue holds no new Slack App. None has been created here since PullCue last started.</p>\n"+`<p><a href="/setup/slack">Create the Slack App</a></p>`+"\n")
	if rec := postConfig(w, c, testOrigin, goodConfig); rec.Code != http.StatusSeeOther {
		t.Fatalf("create: %d", rec.Code)
	}
	check("not installed", "<p>The Slack App is created but not installed.</p>\n"+`<p><a class="button" href="/setup/slack/install">Install the Slack App</a></p>`+"\n")
}

// "I have saved it" drops both tokens. The screen then says so and what is
// left, also once the hour has passed, and pressing it again changes
// nothing. No answer after it, nor the log, holds a token.
func TestSlackSaved(t *testing.T) {
	f := newFakeSlack(t)
	w, clk, logs, c := installedWizard(t, f)
	rec := slackSaved(w, c, testOrigin)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup/slack/secrets" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("saved: %d, %v", rec.Code, rec.Header())
	}
	if w.slackRun.tokens != nil {
		t.Error("the tokens are kept after they were saved")
	}
	held := append([]string{goodBot, goodApp}, neverShown...)
	check := func(name string) {
		t.Helper()
		rec := slackSecretsGet(w, c)
		checkHeaders(t, rec)
		body := rec.Body.String()
		inOrder(t, name, body, []string{
			`<div class="mark done face" aria-hidden="true">`,
			`<p>Slack installed <a class="pill" href="https://api.slack.com/apps/A1" target="_blank" rel="noopener">PullCue</a>. Its secrets have been saved, and are not shown again.</p>` + "\n" + leftOnSlack,
			`<p><a class="button" href="/setup">Finish</a> <span class="note">Back to setup home</span></p>`,
		})
		if strings.Contains(body, "<textarea") || strings.Contains(body, "<form") || strings.Contains(body, "has passed") {
			t.Errorf("%s: the block is shown:\n%s", name, body)
		}
		for what, rec := range map[string]*httptest.ResponseRecorder{"the screen": rec, "the home": get(w, c), "the install screen": slackInstallGet(w, c),
			"the first screen": slackGet(w, c), "the way by hand": slackManualGet(w, c), "saved again": slackSaved(w, c, testOrigin)} {
			if s := holdsPart(allOf(rec), held); s != "" {
				t.Errorf("%s: %s holds %q", name, what, s)
			}
		}
	}
	check("saved")
	check("saved again")
	clk.t = clk.t.Add(heldFor)
	check("the hour passed")
	if s := holdsPart(logs.String()+printed(t, w), held); s != "" || !strings.Contains(logs.String(), `msg="the person installing has saved the Slack credentials"`) {
		t.Errorf("the log or the wizard holds %q, or the log does not say it was saved:\n%s", s, logs)
	}
}

// "I have saved it" needs the page's origin and the sign-in, and does
// nothing when there is no block to save.
func TestSlackSavedRefused(t *testing.T) {
	f := newFakeSlack(t)
	w, _, _, c := installedWizard(t, f)
	for _, origin := range []string{"", "null", "https://elsewhere.example.com"} {
		if rec := slackSaved(w, c, origin); rec.Code != http.StatusForbidden {
			t.Errorf("Origin %q: %d", origin, rec.Code)
		}
	}
	if rec := slackSaved(w, nil, testOrigin); rec.Code != http.StatusUnauthorized || !isSignInForm(rec) {
		t.Errorf("not signed in: %d", rec.Code)
	}
	// A tab left open on a Slack App since replaced names that one.
	for _, id := range []string{"A0", ""} {
		if rec := slackSavedFor(w, c, testOrigin, id); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != SlackSecretsPath {
			t.Errorf("for the Slack App %q: %d, %v", id, rec.Code, rec.Header())
		}
	}
	if body := slackSecretsGet(w, c).Body.String(); !strings.Contains(body, goodBot) {
		t.Errorf("a refused press hid the block:\n%s", body)
	}

	none, logs := slackWizard(t, f)
	c = signIn(t, none)
	if rec := slackSaved(none, c, testOrigin); rec.Code != http.StatusSeeOther || none.slackRun != nil || strings.Contains(logs.String(), "saved") {
		t.Errorf("none created: %d, held %+v", rec.Code, none.slackRun)
	}
	w, _, _, c = createdWizard(t, f)
	state := slackState(t, w, c)
	if rec := slackSaved(w, c, testOrigin); rec.Code != http.StatusSeeOther || w.slackRun.saved {
		t.Errorf("not installed: %d, saved %v", rec.Code, w.slackRun.saved)
	}
	if rec := slackBack(w, c, url.Values{"code": {slackCode}, "state": {state}}); rec.Code != http.StatusSeeOther || !strings.Contains(slackSecretsGet(w, c).Body.String(), goodBot) {
		t.Errorf("a press before the install lost the block: %d", rec.Code)
	}
}

// Saving, drawing and returning at once do not race.
func TestSlackSavedConcurrently(t *testing.T) {
	f := newFakeSlack(t)
	w, _, _, c := createdWizard(t, f)
	state := slackState(t, w, c)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { slackSecretsGet(w, c) })
		wg.Go(func() { get(w, c) })
		wg.Go(func() { slackGet(w, c) })
		wg.Go(func() { slackSaved(w, c, testOrigin) })
	}
	wg.Go(func() { slackBack(w, c, url.Values{"code": {slackCode}, "state": {state}}) })
	wg.Wait()
	slackSaved(w, c, testOrigin)
	if !w.slackRun.saved || w.slackRun.tokens != nil {
		t.Errorf("the wizard holds %+v", w.slackRun)
	}
}

// When the exchange worked and Slack could not be reached for the check, the
// screen says the tokens were not checked and where they can be. There is
// nothing on it to try again.
func TestSlackInstalledUnchecked(t *testing.T) {
	const (
		appUnasked = "<p>Slack could not be asked about the app-level token: "
		botUnasked = "<p>Slack could not be asked about the bot token: "
		byHand     = `<p>Save the block all the same. <a href="/setup/slack/manual">The page for a Slack App made by hand</a> can check both tokens.</p>` + "\n</div>"
		unchecked  = `<div class="notice danger">` + "\n<p>Slack installed the Slack App, but its tokens were not checked.</p>\n"
		found      = `<div class="notice danger">` + "\n<p>Slack installed the Slack App, but PullCue's check of its tokens found a problem.</p>\n"
	)
	for _, tt := range []struct {
		name   string
		change func(*fakeSlack)
		want   []string
	}{
		{"a scope missing", func(f *fakeSlack) { f.scopes = "commands,chat:write" }, []string{found + "<p>The bot token lacks the scopes ", "</p>\n</div>"}},
		{"neither reached", func(f *fakeSlack) { f.down = map[string]bool{"auth.test": true, "apps.connections.open": true} },
			[]string{unchecked + appUnasked, botUnasked, byHand}},
		{"the app-level token not reached", func(f *fakeSlack) { f.down = map[string]bool{"apps.connections.open": true} },
			[]string{unchecked + appUnasked, byHand}},
		{"one not reached and one refused", func(f *fakeSlack) {
			f.down = map[string]bool{"apps.connections.open": true}
			f.auth[goodBot] = `{"ok":false,"error":"invalid_auth"}`
		}, []string{found + "<p>Slack does not recognise this bot token.", appUnasked, byHand}},
		{"one not reached and a scope missing", func(f *fakeSlack) {
			f.down = map[string]bool{"apps.connections.open": true}
			f.scopes = "commands,chat:write"
		}, []string{found + "<p>The bot token lacks the scopes ", appUnasked, byHand}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			tt.change(f)
			w, _, logs, c := installedWizard(t, f)
			rec := slackSecretsGet(w, c)
			checkHeaders(t, rec)
			body := rec.Body.String()
			inOrder(t, "the screen", body, append(tt.want, "Save these now.", "PULLCUE_SLACK_BOT_TOKEN="+goodBot, "I have saved it</button>"))
			for _, s := range []string{"Try again", "Connected to", "works too", "mark done face"} {
				if strings.Contains(body, s) {
					t.Errorf("the screen has %q:\n%s", s, body)
				}
			}
			if s := holdsPart(logs.String(), append([]string{goodBot, goodApp}, neverShown...)); s != "" {
				t.Errorf("the log holds %q:\n%s", s, logs)
			}

			// The card never shows it as done: in progress, and then grey.
			unasked := strings.HasPrefix(tt.want[0], unchecked)
			note, label := "<p>The check of its tokens did not pass.</p>", "Installed, check not passed"
			if unasked {
				note, label = "<p>Slack could not be reached to check its tokens.</p>", "Installed, not checked"
			}
			card := slackSection(t, get(w, c).Body.String())
			inOrder(t, "the card", card, []string{`<p class="state progress">In progress</p>`, "PullCue</a></p>\n" + note + "\n<p><strong>What is left:</strong> save its secrets.</p>",
				cardButton("/setup/slack/secrets", "Continue")})
			slackSaved(w, c, testOrigin)
			saved := []string{`<div class="mark unchecked" aria-hidden="true">&#10003;</div>`, `<p class="state unchecked">` + label + "</p>", "PullCue</a></p>\n"}
			if unasked {
				saved = append(saved, `<p>Slack could not be reached to check its tokens. <a href="/setup/slack/manual">Check them on the page for a Slack App made by hand</a></p>`)
			} else {
				for _, reason := range w.slackRun.trouble.Reasons {
					saved = append(saved, `<p class="wrong">`+html.EscapeString(reason)+"</p>")
				}
			}
			saved = append(saved, "<p><strong>What is left:</strong> delete the configuration token on Slack if you have not, then add ", "How to add them</a>", startAgainLink("/setup/slack"))
			card2 := slackSection(t, get(w, c).Body.String())
			inOrder(t, "the saved card", card2, saved)
			if strings.Contains(card+card2, "Connected to") || strings.Contains(card2, "Continue") || strings.Contains(card2, "mark done") {
				t.Errorf("the cards:\n%s\n%s", card, card2)
			}

			// The saved screen keeps the reasons, and has no face.
			body = slackSecretsGet(w, c).Body.String()
			want := []string{"Its secrets have been saved, and are not shown again.</p>\n"}
			for _, s := range tt.want {
				want = append(want, strings.Replace(s, "Save the block all the same. ", "", 1))
			}
			inOrder(t, "the saved screen", body, append(want, leftOnSlack, "Finish</a>"))
			if strings.Contains(body, "mark done face") || strings.Contains(body, "Save the block") {
				t.Errorf("the saved screen:\n%s", body)
			}
		})
	}
}

// The Slack half's card for a Slack App created in this run, in each of its
// states.
func TestSlackRunCard(t *testing.T) {
	const (
		pill      = `<p><a class="pill" href="https://api.slack.com/apps/A1" target="_blank" rel="noopener">PullCue</a></p>`
		connected = `<p>Connected to the Example workspace as <span class="pill">PullCue</span>.</p>`
		amber     = `<div class="mark progress" aria-hidden="true"></div>` + "\n<div>\n<h2>Slack App</h2>\n" + `<p class="state progress">In progress</p>` + "\n"
	)
	left := func(s string) string { return "<p><strong>What is left:</strong> " + s + "</p>\n" }
	f := newFakeSlack(t)
	w, clk, _, c := createdWizard(t, f)
	check := func(name, want string) {
		t.Helper()
		rec := get(w, c)
		checkHeaders(t, rec)
		if card := slackSection(t, rec.Body.String()); !strings.Contains(card, want+"</div>\n</section>") {
			t.Errorf("%s: the card is not\n%s\nbut\n%s", name, want, card)
		}
		if s := holdsPart(allOf(rec), append([]string{goodBot, goodApp}, neverShown...)); s != "" {
			t.Errorf("%s: the home holds %q", name, s)
		}
	}
	install := cardButton("/setup/slack/install", "Continue")
	save := cardButton("/setup/slack/secrets", "Continue")
	check("created", amber+pill+"\n"+left("install it.")+"<p>"+install+"</p>\n")
	start := clk.t
	clk.t = start.Add(heldFor)
	check("the hour to install passed", amber+pill+"\n"+left("the hour to install it has passed.")+"<p>"+install+"</p>\n")

	w, clk, _, c = installedWizard(t, f)
	check("installed", amber+pill+"\n"+connected+"\n"+left("save its secrets.")+"<p>"+save+"</p>\n")
	unsaved := *w.slackRun
	clk.t = clk.t.Add(heldFor)
	check("the hour to save passed", amber+pill+"\n"+connected+"\n"+left("the hour to save its secrets has passed.")+"<p>"+save+"</p>\n")

	finished := `<div class="mark done" aria-hidden="true">&#10003;</div>` + "\n<div>\n<h2>Slack App</h2>\n" + `<p class="state done">Created and installed</p>` + "\n" + pill + "\n" + connected + "\n" +
		left(`delete the configuration token on Slack if you have not, then add the Slack App&#39;s secrets to PullCue and restart it. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to add them</a>`)
	unsaved.at = clk.t
	w.slackRun = &unsaved
	slackSaved(w, c, testOrigin)
	check("saved", finished+startAgainLink("/setup/slack")+"\n")
	clk.t = clk.t.Add(heldFor)
	check("saved, and the hour passed", finished+startAgainLink("/setup/slack")+"\n")

	// One whose tokens were not checked, or did not pass, is never done.
	grey := func(label string) string {
		return `<div class="mark unchecked" aria-hidden="true">&#10003;</div>` + "\n<div>\n<h2>Slack App</h2>\n" + `<p class="state unchecked">` + label + "</p>\n" + pill + "\n"
	}
	next := left(`delete the configuration token on Slack if you have not, then add the Slack App&#39;s secrets to PullCue and restart it. <a href="https://pullcue.dev/docs/installation/secrets/" target="_blank" rel="noopener">How to add them</a>`) +
		startAgainLink("/setup/slack") + "\n"
	stored := w
	f.down = map[string]bool{"auth.test": true, "apps.connections.open": true}
	w, _, _, c = installedWizard(t, f)
	check("not checked", amber+pill+"\n<p>Slack could not be reached to check its tokens.</p>\n"+left("save its secrets.")+"<p>"+save+"</p>\n")
	slackSaved(w, c, testOrigin)
	check("not checked, saved", grey("Installed, not checked")+
		`<p>Slack could not be reached to check its tokens. <a href="/setup/slack/manual">Check them on the page for a Slack App made by hand</a></p>`+"\n"+next)
	// A new stand-in, because nothing orders a change to the last one after
	// what it read for the requests it dropped.
	f = newFakeSlack(t)
	f.scopes = "commands,chat:write"
	w, _, _, c = installedWizard(t, f)
	check("not passed", amber+pill+"\n<p>The check of its tokens did not pass.</p>\n"+left("save its secrets.")+"<p>"+save+"</p>\n")
	slackSaved(w, c, testOrigin)
	check("not passed, saved", grey("Installed, check not passed")+
		`<p class="wrong">The bot token lacks the scopes reactions:write, users:read, channels:read, groups:read, channels:join, usergroups:read. Add them under OAuth &amp; permissions, reinstall the Slack App and copy the bot token again.</p>`+"\n"+next)

	// Over stored variables that are wrong, their reasons follow.
	w, c = stored, signIn(t, stored)
	w.d.Slack = Half{Names: slackNames, Missing: slackNames[1:]}
	reasons := "<p>What PullCue has now is wrong:</p>\n" + `<p class="wrong">These variables are not set: PULLCUE_SLACK_APP_TOKEN. Add them to PullCue, then restart it.</p>` + "\n"
	check("saved, over wrong variables", finished+reasons+startAgainLink("/setup/slack")+"\n")
}

// Of a check by hand and a Slack App created here, the later one decides the
// card.
func TestSlackLaterDecides(t *testing.T) {
	f := newFakeSlack(t)
	w, _ := slackWizard(t, f)
	c := signIn(t, w)
	label := func(name, want string) {
		t.Helper()
		if card := slackSection(t, get(w, c).Body.String()); !strings.Contains(card, ">"+want+"</p>") {
			t.Errorf("%s: the card is not %q:\n%s", name, want, card)
		}
	}
	byHand := func() {
		t.Helper()
		if rec := checkTokens(w, c, testOrigin, goodBot, goodApp); !strings.Contains(rec.Body.String(), "Slack accepted both tokens") {
			t.Fatalf("the check: %d\n%s", rec.Code, rec.Body)
		}
	}
	byHand()
	label("checked", "Checked")
	if card := slackSection(t, get(w, c).Body.String()); !strings.Contains(card, "<strong>What is left:</strong> add the Slack App&#39;s secrets to PullCue, then restart it.") {
		t.Errorf("checked: the card:\n%s", card)
	}
	good := f.create
	f.create = `{"ok":false,"error":"ratelimited"}`
	postConfig(w, c, testOrigin, goodConfig)
	label("checked, then not created", "Checked")
	f.create = good
	postConfig(w, c, testOrigin, goodConfig)
	label("checked, then created", "In progress")
	checkTokens(w, c, testOrigin, "xoxb-cut-short", goodApp)
	label("created, then a check that failed", "In progress")
	byHand()
	label("created, then checked", "Checked")
	if card := slackSection(t, get(w, c).Body.String()); !strings.Contains(card, "<strong>What is left:</strong> delete the configuration token on Slack if you have not, then add ") {
		t.Errorf("created, then checked: the card lacks the configuration token:\n%s", card)
	}
	state := slackState(t, w, c)
	slackBack(w, c, url.Values{"code": {slackCode}, "state": {state}})
	label("checked, then installed", "In progress")
	slackSaved(w, c, testOrigin)
	label("saved", "Created and installed")
	byHand()
	label("saved, then checked", "Checked")
}

// The first screen says to delete the Slack App that already exists, when
// one was created or checked in this run or a Slack variable is set, with
// the way to its settings as far as PullCue knows it.
func TestSlackExistsNotice(t *testing.T) {
	notice := func(first string) string {
		return "for the Slack App's secrets.</p>\n" + `<div class="notice warning">
<h2>A Slack App already exists</h2>
<p>Delete it first, or your workspace will have two with the same /pullcue command.</p>
<ol>
<li>` + first + ` to the bottom of <strong>Basic information</strong> and click <strong>Delete App</strong>.</li>
<li>Come back and create a new one here.</li>
<li>If you had added the old secrets to PullCue, replace them with the new ones, then restart PullCue.</li>
</ol>
</div>
`
	}
	known := notice(`<a href="https://api.slack.com/apps/A1" target="_blank" rel="noopener">Open the Slack App's settings</a>, scroll`)
	unknown := notice(`Open <a href="https://api.slack.com/apps" target="_blank" rel="noopener">api.slack.com/apps</a> and click <strong>PullCue</strong>, then scroll`)
	check := func(name string, rec *httptest.ResponseRecorder, want string) {
		t.Helper()
		checkHeaders(t, rec)
		body := rec.Body.String()
		if want == "" && strings.Contains(body, "already exists") || !strings.Contains(body, want) {
			t.Errorf("%s: the notice is not\n%s\nin\n%s", name, want, body)
		}
		if !strings.Contains(body, `action="/setup/slack/create"`) {
			t.Errorf("%s: the form is gone", name)
		}
	}
	f := newFakeSlack(t)
	w, _ := slackWizard(t, f)
	c := signIn(t, w)
	check("nothing done", slackGet(w, c), "")
	checkTokens(w, c, testOrigin, "xoxb-cut-short", goodApp)
	check("a check that failed", slackGet(w, c), "")
	checkTokens(w, c, testOrigin, goodBot, goodApp)
	check("checked by hand", slackGet(w, c), known)
	check("checked by hand, and a creation that failed", postConfig(w, c, testOrigin, ""), known)

	// One that Slack created and PullCue could not finish is named by the
	// answer, and by the notice from then on, until one is created.
	good := f.create
	f.create = createAnswer("A7", "")
	if rec := postConfig(w, c, testOrigin, goodConfig); strings.Count(rec.Body.String(), "/apps/A7\"") != 1 {
		t.Errorf("not finished: the Slack App is not named once:\n%s", rec.Body)
	}
	unfinished := strings.ReplaceAll(known, "/apps/A1", "/apps/A7")
	check("not finished", slackGet(w, c), unfinished)
	f.create = `{"ok":false,"error":"ratelimited"}`
	check("not finished, and a creation that failed", postConfig(w, c, testOrigin, goodConfig), unfinished)
	f.create = createAnswer("", "")
	postConfig(w, c, testOrigin, goodConfig)
	check("not finished, and Slack gave no ID", slackGet(w, c), unknown)
	f.create = good
	postConfig(w, c, testOrigin, goodConfig)
	check("not finished, then created", slackGet(w, c), known)

	w, clk, _, c := createdWizard(t, f)
	check("created", slackGet(w, c), known)
	clk.t = clk.t.Add(heldFor)
	check("created, and the hour passed", slackGet(w, c), known)
	w, _, _, c = installedWizard(t, f)
	slackSaved(w, c, testOrigin)
	check("saved", slackGet(w, c), known)

	// Without HTTPS there is no form here to create a new one with.
	w, _, _ = newWizard(t, Deps{BaseURL: "http://localhost:8080", Slack: Half{Names: slackNames, Missing: slackNames[1:]}, SlackSpec: slackapp.CurrentSpec()})
	rec := httptest.NewRecorder()
	w.SignIn(rec, signInRequest(testToken, "http://localhost:8080"))
	if body := slackGet(w, rec.Result().Cookies()[0]).Body.String(); !strings.Contains(body, strings.Replace(unknown, "a new one here.", "a new one by hand.", 1)) {
		t.Errorf("without HTTPS, the notice:\n%s", body)
	}

	for name, d := range map[string]Deps{
		"working":            {Slack: allSlack, SlackCheck: slackAccepted()},
		"a variable missing": {Slack: Half{Names: slackNames, Missing: slackNames[1:]}},
		"a variable invalid": {Slack: Half{Names: slackNames, Missing: slackNames, Invalid: []string{"PULLCUE_SLACK_BOT_TOKEN_FILE cannot be read"}}},
	} {
		d.SlackSpec = slackapp.CurrentSpec()
		w, _, _ := newWizard(t, d)
		check(name, slackGet(w, signIn(t, w)), unknown)
	}
}
