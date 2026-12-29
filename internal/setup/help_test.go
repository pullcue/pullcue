// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/pullcue/pullcue/internal/githubapp"
)

// helpGet draws the GitHub half's help screen.
func helpGet(w *Wizard, c *http.Cookie) *httptest.ResponseRecorder {
	return getPage(w.Help, HelpPath, c)
}

// helpLinkTo is the link to the help screen, or to one of its questions.
func helpLinkTo(fragment string) string {
	return `<p><a href="/setup/github/help` + fragment + `">Help, something went wrong</a></p>`
}

// helpQuestions are the help screen's questions, in order, with the ID of
// each one's answer.
var helpQuestions = []struct{ id, summary string }{
	{"wrong-values", "I got some values wrong on the GitHub App"},
	{"start-over", "I want to delete the GitHub App and start over"},
	{"not-saved", "I closed the page, or PullCue restarted, before I saved the secrets"},
	{"name-taken", "GitHub says the name is taken"},
	{"not-sent-back", "GitHub did not send me back to PullCue"},
	{"not-offered", "GitHub does not offer to create the GitHub App for my organisation"},
}

// The help screen: six questions that open in place, the values the app
// must have with this install's addresses, and the way to the
// troubleshooting page. It needs the sign-in, and holds no form.
func TestHelp(t *testing.T) {
	w, _, _ := newWizard(t, Deps{GitHubWeb: testWeb, GitHubSpec: githubapp.CurrentSpec()})
	if rec := helpGet(w, nil); rec.Code != http.StatusOK || !isSignInForm(rec) {
		t.Errorf("not signed in: %d\n%s", rec.Code, rec.Body)
	}
	rec := helpGet(w, signIn(t, w))
	checkHeaders(t, rec)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("%d\n%s", rec.Code, body)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); csp != contentPolicy("", "", true) {
		t.Errorf("Content-Security-Policy %q", csp)
	}
	last := 0
	for _, q := range helpQuestions {
		want := `<details class="card question">` + "\n<summary>" + q.summary + "</summary>\n" + `<div id="` + q.id + `">`
		i := strings.Index(body, want)
		if i < last {
			t.Errorf("the question %s is missing or out of order:\n%s", q.id, body)
		}
		last = i
	}
	for _, want := range []string{
		"<title>Help, something went wrong - PullCue</title>",
		`<p class="trail"><a href="/setup">Setup home</a> / <a href="/setup/github">GitHub App</a> / Help</p>`,
		"<p>Nothing here is beyond repair. Pick what happened.</p>",
		"<p><strong>You do not need to delete it.</strong> Open the GitHub App's settings and make sure these are set:</p>",
		`<tr><th scope="row">Homepage URL</th><td><code>https://pullcue.dev/</code></td></tr>`,
		`<tr><th scope="row">Callback URL</th><td><code>https://pullcue.example.com/github/connect</code></td></tr>`,
		`<tr><th scope="row">Setup URL</th><td><code>https://pullcue.example.com/github/installed</code></td></tr>`,
		`<tr><th scope="row">Webhook</th><td>Active, URL <code>https://pullcue.example.com/github/webhook</code></td></tr>`,
		`<tr><th scope="row">Repository permissions</th><td>Read-only: Actions, Checks, Commit statuses, Metadata, Pull requests</td></tr>`,
		`<tr><th scope="row">Organization permissions</th><td>Read-only: Members</td></tr>`,
		`<tr><th scope="row">Events</th><td>Check run, Organization, Pull request, Pull request review, Status, Workflow run</td></tr>`,
		"<p><strong>A secret you lost or mistyped</strong> can be replaced in the GitHub App's settings: generate a new client secret or private key under <strong>Credentials</strong>, or type a new webhook secret. Put the new value in the secrets you saved, and in PullCue if it has them. The App ID and Client ID are near the top of the first settings page.</p>",
		`<p class="note">After a restart, PullCue compares the GitHub App with this list and names any difference on the setup home page.</p>`,
		"<li>Open the GitHub App's settings.<br><span class=\"note\">By hand: the organisation's Settings, Developer settings, GitHub Apps, then its name. For an enterprise: the enterprise's Settings, GitHub Apps, then its name.</span></li>",
		"<li>In the left sidebar, click <strong>Advanced</strong>.</li>",
		"<li>Click <strong>Delete GitHub App</strong>, type its name, and confirm. This also uninstalls it everywhere.</li>",
		`<li>Come back and <a href="/setup/github">create the GitHub App</a> again.</li>`,
		"<li>If you had added the old secrets to PullCue, replace them with the new ones, then restart PullCue.</li>",
		"<p>The quickest fix is to delete the GitHub App and create it again, as above. Or keep it and generate each secret anew in its settings: a client secret and a private key. For the webhook secret, open the page below, enter the owner's name if it asks for one, make the secret in step 1 and paste it into the settings. The App ID and Client ID are shown there.</p>",
		`<a href="/setup/github/manual#make-the-block">Make the block of secrets</a>`,
		"<p>Choose another name on GitHub's page. The name is only a label.</p>",
		"<p>Your browser must be able to open PullCue's address, which is <code>https://pullcue.example.com</code>. It comes from <code>PULLCUE_BASE_URL</code>. Check it with whoever deployed PullCue.</p>",
		"<p>Only an owner of the organisation can create its GitHub App. Ask an owner to do this half. For an enterprise's GitHub App, it takes an owner of the enterprise.</p>",
		`<p class="note">More in the install guide: <a href="https://pullcue.dev/docs/installation/troubleshooting/" target="_blank" rel="noopener">Troubleshooting</a></p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the help screen lacks %q:\n%s", want, body)
		}
	}
	for _, notWant := range []string{"<form", "<input", "Open the GitHub App's settings</a>", " open>", " open="} {
		if strings.Contains(body, notWant) {
			t.Errorf("the help screen has %q:\n%s", notWant, body)
		}
	}
}

var valuesTableRE = regexp.MustCompile(`(?s)<table class="values">.*?</table>`)

// The table of values on the help screen is built from the spec and the
// base URL: another of each gives another table. The base URL keeps the
// origin the sign-in is sent from.
func TestHelpValues(t *testing.T) {
	spec := githubapp.Spec{
		Permissions:  map[string]string{"contents": "write", "issues": "read", "pull_requests": "write", "metadata": "read"},
		Events:       []string{"push", "pull_request"},
		WebhookPath:  "/hooks/github",
		CallbackPath: "/auth/github",
	}
	w, _, _ := newWizard(t, Deps{BaseURL: "https://pullcue.example.com/review", GitHubWeb: testWeb, GitHubSpec: spec})
	table := valuesTableRE.FindString(helpGet(w, signIn(t, w)).Body.String())
	want := `<table class="values">
<tr><th scope="row">Homepage URL</th><td><code>https://pullcue.dev/</code></td></tr>
<tr><th scope="row">Callback URL</th><td><code>https://pullcue.example.com/review/auth/github</code></td></tr>
<tr><th scope="row">Setup URL</th><td><code>https://pullcue.example.com/review/github/installed</code></td></tr>
<tr><th scope="row">Webhook</th><td>Active, URL <code>https://pullcue.example.com/review/hooks/github</code></td></tr>
<tr><th scope="row">Repository permissions</th><td>Read-only: Issues, Metadata<br>Read and write: Pull requests, contents</td></tr>
<tr><th scope="row">Events</th><td>Push, Pull request</td></tr>
</table>`
	if table != want {
		t.Errorf("the table is\n%s\nwant\n%s", table, want)
	}
}

// The help screen links to the app's settings on GitHub when PullCue knows
// the app: the one created in this run, or the one the stored variables
// name. Otherwise the way there is in words.
func TestHelpSettings(t *testing.T) {
	settings := func(path string) []string {
		link := `<a href="` + testWeb + path + `" target="_blank" rel="noopener">Open the GitHub App's settings</a>`
		return []string{
			"<p><strong>You do not need to delete it.</strong> " + link + " and make sure these are set:</p>",
			"<li>" + link + ".<br><span class=\"note\">By hand: the organisation's Settings, Developer settings, GitHub Apps, then its name. For an enterprise: the enterprise's Settings, GitHub Apps, then its name.</span></li>",
		}
	}
	for _, tt := range []struct {
		name string
		half Half
		chk  *githubapp.AppCheck
		want []string
	}{
		{"stored, an organisation's app", allGitHub, accepted(inst("acme", 1)), settings("/organizations/acme/settings/apps/pullcue-acme")},
		{"stored, GitHub unreachable", allGitHub, &githubapp.AppCheck{Err: githubError(502)}, nil},
		{"stored, no app with the ID", allGitHub, &githubapp.AppCheck{Err: githubError(404)}, nil},
		{"not set up", noGitHub, nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w, _, _ := newWizard(t, Deps{GitHubWeb: testWeb, GitHubSpec: githubapp.CurrentSpec(), GitHub: tt.half, GitHubCheck: tt.chk})
			body := helpGet(w, signIn(t, w)).Body.String()
			if tt.want == nil && strings.Contains(body, "Open the GitHub App's settings</a>") {
				t.Errorf("a link to the app's settings:\n%s", body)
			}
			for _, want := range tt.want {
				if !strings.Contains(body, want) {
					t.Errorf("the help screen lacks %q:\n%s", want, body)
				}
			}
		})
	}

	t.Run("made here", func(t *testing.T) {
		_, w, _, c, _ := madeHere(t)
		body := helpGet(w, c).Body.String()
		for _, want := range settings("/organizations/acme/settings/apps/pullcue-acme") {
			if !strings.Contains(body, want) {
				t.Errorf("the help screen lacks %q:\n%s", want, body)
			}
		}
	})
}

var (
	ownLinkRE     = regexp.MustCompile(`\shref="(/setup/github/[a-z]+)(#[a-z-]+)?"`)
	detailsDivRE  = regexp.MustCompile(`<details class="card question">\n<summary>[^<]*</summary>\n<div id="([a-z-]+)">`)
	stepHeadingRE = regexp.MustCompile(`<h2 class="step" id="([a-z-]+)">`)
)

// The GitHub half's screens link to the help screen once, the return from
// GitHub that failed included but not the one with an app under the wrong
// account, and the block's screen once its hour has
// passed links instead to the question on that. Each question a link names
// opens with it: its answer, inside the question's details element, has the
// ID. The help screen's own link to the last step of registering by hand
// names that step.
func TestHelpLinks(t *testing.T) {
	f, w, _, c, _ := madeHere(t)
	pages := map[string]*httptest.ResponseRecorder{
		"the GitHub screen":  githubGet(w, c),
		"the block's screen": secretsGet(w, c),
	}
	if rec := saved(w, c, testOrigin); rec.Code != http.StatusSeeOther {
		t.Fatalf("saved: %d", rec.Code)
	}
	pages["the block's screen, saved"] = secretsGet(w, c)
	pages["the install screen"] = installGet(w, c)
	pages["register by hand"] = manualGet(w, "", c)
	pages["a return that cannot be used"] = created(w, "code-1", "made-up", nil)
	pages["a code GitHub refuses"] = created(w, "made-up-code", stateOf(t, w, c), nil)
	none, _, _ := flowWizard(t, f)
	noneCookie := signIn(t, none)
	pages["the block's screen, no app"] = secretsGet(none, noneCookie)
	pages["the install screen, no app"] = installGet(none, noneCookie)
	for name, rec := range pages {
		if body := rec.Body.String(); strings.Count(body, helpLinkTo("")) != 1 || strings.Contains(body, helpLinkTo("#")) {
			t.Errorf("%s does not link to the help screen once:\n%s", name, body)
		}
	}

	_, expired, clk, ec, _ := madeHere(t)
	clk.t = clk.t.Add(heldFor)
	if body := secretsGet(expired, ec).Body.String(); !strings.Contains(body, helpLinkTo("#not-saved")) || strings.Contains(body, helpLinkTo("")) {
		t.Errorf("an hour on, the block's screen does not link to the question:\n%s", body)
	}

	help := helpGet(w, c).Body.String()
	answers := map[string]bool{}
	for _, m := range detailsDivRE.FindAllStringSubmatch(help, -1) {
		answers[m[1]] = true
	}
	if len(answers) != len(helpQuestions) || !answers["not-saved"] {
		t.Errorf("the help screen has the answers %v", answers)
	}
	steps := map[string]bool{}
	for _, m := range stepHeadingRE.FindAllStringSubmatch(manualGet(w, "", c).Body.String(), -1) {
		steps[m[1]] = true
	}
	links := ownLinkRE.FindAllStringSubmatch(help, -1)
	for _, m := range links {
		if m[2] != "" && (m[1] != ManualPath || !steps[m[2][1:]]) {
			t.Errorf("the help screen links to %s%s, which names no step", m[1], m[2])
		}
	}
	if !strings.Contains(help, `href="/setup/github/manual#make-the-block"`) || !steps["make-the-block"] {
		t.Error("the help screen does not link to the last step of registering by hand")
	}
}
