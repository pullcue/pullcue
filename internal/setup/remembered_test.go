// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
)

var (
	markRE    = regexp.MustCompile(`<div class="mark (\w+)"[^>]*>[^<]*</div>`)
	hrefRE    = regexp.MustCompile(`<a [^>]*?href="([^"]*)"[^>]*>([^<]*)</a>`)
	cardTagRE = regexp.MustCompile(`<[^>]*>`)
	blankRE   = regexp.MustCompile(`\n\s*\n+`)
)

// asRead is a card as a person reads it, one line for each of its own: the
// mark in brackets first, and each link as its text and its address in
// brackets.
func asRead(section string) string {
	section, _, _ = strings.Cut(section, "</section>")
	s := markRE.ReplaceAllString(section, "[$1]")
	s = hrefRE.ReplaceAllString(s, "$2 [$1]")
	s = blankRE.ReplaceAllString(cardTagRE.ReplaceAllString(s, ""), "\n")
	return strings.TrimSpace(html.UnescapeString(s))
}

// The days of the records below.
var (
	eighteenth = time.Date(2026, 12, 18, 23, 30, 0, 0, time.UTC)
	nineteenth = eighteenth.Add(time.Hour)
	twentieth  = eighteenth.Add(25 * time.Hour)
)

const (
	onGitHub    = testWeb + "/apps/pullcue-example-org"
	onSlack     = "https://api.slack.com/apps/A1"
	howToAdd    = "How to add them [https://pullcue.dev/docs/installation/secrets/]"
	againGitHub = "Start again [/setup/github]"
	againSlack  = "Start again [/setup/slack]"
)

// gitHubApp is an app created before a restart, with changes.
func gitHubApp(changes ...func(*records.SetupGitHubApp)) *records.SetupGitHubApp {
	a := &records.SetupGitHubApp{ID: 12, Name: "PullCue example-org", Slug: "pullcue-example-org", Owner: "acme", CreatedAt: eighteenth}
	for _, change := range changes {
		change(a)
	}
	return a
}

func appSaved(a *records.SetupGitHubApp) { a.SavedAt = nineteenth }

func appInstalled(a *records.SetupGitHubApp) {
	one, three := 1, 1003
	a.CheckedAt = twentieth
	a.Installs = []records.SetupInstall{{Login: "example-org", Repositories: &three}, {Login: "one-org", Repositories: &one},
		{Login: "some-org"}, {Login: "other-org", Suspended: true}}
}

// slackApp is a Slack App created before a restart, with changes.
func slackApp(changes ...func(*records.SetupSlackApp)) *records.SetupSlackApp {
	a := &records.SetupSlackApp{ID: "A1", Workspace: "example", CreatedAt: eighteenth}
	for _, change := range changes {
		change(a)
	}
	return a
}

// slackInstalled is a Slack App installed, with what the check of its tokens
// came to.
func slackInstalled(check records.SetupTokenCheck) func(*records.SetupSlackApp) {
	return func(a *records.SetupSlackApp) {
		a.InstalledAt, a.TokenCheck = nineteenth, check
		if check == records.SetupTokensPassed {
			a.Connection = &records.SetupConnection{Name: "Example", Bot: "PullCue"}
		}
	}
}

func slackSavedLater(a *records.SetupSlackApp) { a.SavedAt = twentieth }

// slackByHand is a check by hand made before a restart, marked as saved at
// the time saved, or never.
func slackByHand(saved time.Time) *records.SetupSlackCheck {
	return &records.SetupSlackCheck{PassedAt: eighteenth, Connection: records.SetupConnection{Name: "Acme Grid", Organization: true, Bot: "PullCue"},
		AppID: "A5", SavedAt: saved}
}

// What each card says of a half set up before PullCue last started, word for
// word. The days are those in UTC. None of them says that the half works.
func TestRememberedCards(t *testing.T) {
	const (
		gitHubSaved     = "Its secrets were marked as saved on 19 December 2026."
		gitHubRestarted = "PullCue has restarted since, and cannot check the GitHub App until it has its secrets."
		slackSaved      = "Its secrets were marked as saved on 20 December 2026."
		slackRestarted  = "PullCue has restarted since, and cannot check the Slack App until it has its secrets."
		byHandLink      = "Check them on the page for a Slack App made by hand [/setup/slack/manual]"
		slackLeft       = "What is left: delete the configuration token on Slack if you have not, then get the block from whoever saved it, add it to PullCue and restart it. " + howToAdd
		sinceRestart    = "Later, a GitHub App was installed, or one was registered by hand. PullCue cannot check that one until it has its secrets."
	)
	gitHub := []struct {
		name string
		kept records.SetupProgress
		want []string
	}{
		{"nothing", records.SetupProgress{}, []string{"[empty]", "GitHub App", "Not set up",
			"Create the GitHub App here, then install it.", "Set up the GitHub App [/setup/github]"}},
		{"saved and installed", records.SetupProgress{GitHubApp: gitHubApp(appSaved, appInstalled)}, []string{
			"[unchecked]", "GitHub App", "Created here on 18 December 2026", "PullCue example-org [" + onGitHub + "]",
			"Installed on https://github.example/example-org [https://github.example/example-org] with 1,003 repositories available, when PullCue last checked on 20 December 2026.",
			"Installed on https://github.example/one-org [https://github.example/one-org] with 1 repository available, when PullCue last checked on 20 December 2026.",
			"Installed on https://github.example/some-org [https://github.example/some-org], when PullCue last checked on 20 December 2026.",
			"Installed on https://github.example/other-org [https://github.example/other-org], suspended, when PullCue last checked on 20 December 2026.",
			gitHubSaved, gitHubRestarted,
			"What is left: get the block from whoever saved it, add it to PullCue, then restart it. " + howToAdd, againGitHub}},
		{"saved, not seen installed", records.SetupProgress{GitHubApp: gitHubApp(appSaved)}, []string{
			"[unchecked]", "GitHub App", "Created here on 18 December 2026", "PullCue example-org [" + onGitHub + "]",
			"PullCue did not see it installed before it restarted. Install it on GitHub [" + onGitHub + "/installations/new]",
			gitHubSaved, gitHubRestarted,
			"What is left: install it on GitHub if you have not, then get the block from whoever saved it, add it to PullCue and restart PullCue. " + howToAdd, againGitHub}},
		{"saved, and installed after the restart", records.SetupProgress{GitHubApp: gitHubApp(appSaved), UncheckedInstallAt: twentieth}, []string{
			"[unchecked]", "GitHub App", "Created here on 18 December 2026", "PullCue example-org [" + onGitHub + "]",
			"PullCue did not see it installed before it restarted. Install it on GitHub [" + onGitHub + "/installations/new]",
			gitHubSaved, gitHubRestarted, sinceRestart,
			"What is left: install it on GitHub if you have not, then get the block from whoever saved it, add it to PullCue and restart PullCue. " + howToAdd, againGitHub}},
		{"never saved", records.SetupProgress{GitHubApp: gitHubApp(appInstalled)}, []string{
			"[progress]", "GitHub App", "Created, secrets not saved", "PullCue example-org [" + onGitHub + "]",
			"PullCue example-org was created here on 18 December 2026. PullCue restarted before its secrets were marked as saved, and no longer has them.",
			"What is left: if you have the block, add it to PullCue and restart it. If you do not, see what to do [/setup/github/help#not-saved]", againGitHub}},
		{"deleted, then one registered by hand", records.SetupProgress{GitHubApp: gitHubApp(appSaved, func(a *records.SetupGitHubApp) { a.Deleted = true }), UncheckedInstallAt: twentieth}, []string{
			"[unchecked]", "GitHub App", "Created, not checked",
			"PullCue cannot check the GitHub App until it has its secrets and has restarted.",
			"What is left: install the GitHub App on GitHub and save its secrets, if you have not. Then add the secrets to PullCue and restart it. " + howToAdd, againGitHub}},
		{"deleted", records.SetupProgress{GitHubApp: gitHubApp(appSaved, func(a *records.SetupGitHubApp) { a.Deleted = true })}, []string{
			"[empty]", "GitHub App", "Not set up", "PullCue example-org was deleted on GitHub. Create a new GitHub App here.",
			"If you have since registered another GitHub App by hand, add its secrets to PullCue, then restart it.", "Set up the GitHub App [/setup/github]"}},
		{"only an installation", records.SetupProgress{UncheckedInstallAt: twentieth}, []string{
			"[unchecked]", "GitHub App", "Created, not checked",
			"PullCue cannot check the GitHub App until it has its secrets and has restarted.",
			"What is left: install the GitHub App on GitHub and save its secrets, if you have not. Then add the secrets to PullCue and restart it. " + howToAdd, againGitHub}},
	}
	for _, tt := range gitHub {
		t.Run("GitHub, "+tt.name, func(t *testing.T) {
			w, _, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), holding(t, tt.kept).store())
			page := get(w, c)
			checkHeaders(t, page)
			if got := asRead(gitHubSection(t, page.Body.String())); got != strings.Join(tt.want, "\n") {
				t.Errorf("the card reads\n%s\nwant\n%s", got, strings.Join(tt.want, "\n"))
			}
		})
	}

	pill := "PullCue [" + onSlack + "]"
	connected := "Connected to the Example workspace as PullCue."
	slack := []struct {
		name string
		kept records.SetupProgress
		want []string
	}{
		{"nothing", records.SetupProgress{}, []string{"[empty]", "Slack App", "Not set up",
			"Create the Slack App here, then install it.", "Set up the Slack App [/setup/slack]"}},
		{"installed and saved", records.SetupProgress{SlackApp: slackApp(slackInstalled(records.SetupTokensPassed), slackSavedLater)}, []string{
			"[unchecked]", "Slack App", "Created and installed on 19 December 2026", pill, connected, slackSaved, slackRestarted, slackLeft, againSlack}},
		{"the check found a problem", records.SetupProgress{SlackApp: slackApp(slackInstalled(records.SetupTokensProblem), slackSavedLater)}, []string{
			"[unchecked]", "Slack App", "Installed, check not passed", pill,
			"The check of its tokens did not pass before PullCue restarted. " + byHandLink, slackSaved, slackLeft, againSlack}},
		{"the check was not made", records.SetupProgress{SlackApp: slackApp(slackInstalled(records.SetupTokensNotChecked), slackSavedLater)}, []string{
			"[unchecked]", "Slack App", "Installed, not checked", pill,
			"Its tokens were not checked before PullCue restarted. " + byHandLink, slackSaved, slackLeft, againSlack}},
		{"installed, never saved", records.SetupProgress{SlackApp: slackApp(slackInstalled(records.SetupTokensPassed))}, []string{
			"[progress]", "Slack App", "Installed, secrets not saved", pill, connected,
			"Installed on 19 December 2026. PullCue restarted before its secrets were marked as saved, and no longer has them.",
			"What is left: copy both tokens from the Slack App's settings, check them on the page for a Slack App made by hand, then add them to PullCue and restart it. Open that page [/setup/slack/manual]", againSlack}},
		{"never installed", records.SetupProgress{SlackApp: slackApp()}, []string{
			"[progress]", "Slack App", "In progress", pill,
			"Created here on 18 December 2026. PullCue restarted before it was installed, and no longer has what it needs to install it.",
			"What is left: install it from its settings on Slack, under Install App (for an Enterprise Grid organisation, with Install to organization), then paste its two tokens into the page for a Slack App made by hand. Open that page [/setup/slack/manual]", againSlack}},
		{"checked by hand and saved", records.SetupProgress{SlackApp: slackApp(), SlackCheck: slackByHand(twentieth)}, []string{
			"[unchecked]", "Slack App", "Checked on 18 December 2026", "Connected to the Acme Grid organisation as PullCue.", slackSaved, slackRestarted,
			"What is left: get the block from whoever saved it, add it to PullCue, then restart it. " + howToAdd, againSlack}},
		{"checked by hand, never saved", records.SetupProgress{SlackCheck: slackByHand(time.Time{})}, []string{
			"[unchecked]", "Slack App", "Checked on 18 December 2026", "Connected to the Acme Grid organisation as PullCue.",
			"Its secrets were not marked as saved. If they are lost, copy both tokens from the Slack App's settings again.", slackRestarted,
			"What is left: add the Slack App's secrets to PullCue, then restart it. " + howToAdd, againSlack}},
	}
	for _, tt := range slack {
		t.Run("Slack, "+tt.name, func(t *testing.T) {
			w, _, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), holding(t, tt.kept).store())
			page := get(w, c)
			checkHeaders(t, page)
			if got := asRead(slackSection(t, page.Body.String())); got != strings.Join(tt.want, "\n") {
				t.Errorf("the card reads\n%s\nwant\n%s", got, strings.Join(tt.want, "\n"))
			}
		})
	}
}

// What this run did decides a card, then the variables, and only then what
// is remembered.
func TestRememberedGivesWay(t *testing.T) {
	kept := records.SetupProgress{GitHubApp: gitHubApp(appSaved, appInstalled), SlackApp: slackApp(slackInstalled(records.SetupTokensPassed), slackSavedLater)}
	byHand := records.SetupProgress{UncheckedInstallAt: twentieth, SlackCheck: slackByHand(twentieth)}
	labels := func(t *testing.T, w *Wizard, c *http.Cookie) (gitHub, slack string) {
		t.Helper()
		body := get(w, c).Body.String()
		return strings.Split(asRead(gitHubSection(t, body)), "\n")[2], strings.Split(asRead(slackSection(t, body)), "\n")[2]
	}
	for name, kept := range map[string]records.SetupProgress{"apps created here": kept, "done by hand": byHand} {
		t.Run(name, func(t *testing.T) {
			for _, tt := range []struct {
				name          string
				deps          func(d *Deps)
				gitHub, slack string
			}{
				{"working", func(d *Deps) {
					d.GitHub, d.Slack, d.GitHubCheck, d.SlackCheck = allGitHub, allSlack, accepted(inst("acme", 1)), slackAccepted()
				}, "Working", "Working"},
				{"a variable missing", func(d *Deps) {
					d.GitHub, d.Slack = Half{Names: githubNames, Missing: githubNames[1:]}, Half{Names: slackNames, Missing: slackNames[1:]}
				}, "Wrong", "Wrong"},
			} {
				gh, sl := newFakeGitHub(t), newFakeSlack(t)
				d := flowDeps(gh)
				d.SlackAPI, d.SlackSpec, d.Store = sl.srv.URL+"/api/", slackapp.CurrentSpec(), holding(t, kept).store()
				tt.deps(&d)
				w, _, _ := newWizard(t, d)
				c := signIn(t, w)
				if gitHub, slack := labels(t, w, c); gitHub != tt.gitHub || slack != tt.slack {
					t.Errorf("%s: the cards say %q and %q", tt.name, gitHub, slack)
				}
				created(w, "code-1", stateOf(t, w, c), nil)
				postConfig(w, c, testOrigin, goodConfig)
				if gitHub, slack := labels(t, w, c); gitHub != "In progress" || slack != "In progress" {
					t.Errorf("%s, then both created: the cards say %q and %q", tt.name, gitHub, slack)
				}
			}

			w, _, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), holding(t, kept).store())
			created(w, "code-1", stateOf(t, w, c), nil)
			checkTokens(w, c, testOrigin, goodBot, goodApp)
			if gitHub, slack := labels(t, w, c); gitHub != "In progress" || slack != "Checked" {
				t.Errorf("done again, the cards say %q and %q", gitHub, slack)
			}
		})
	}
}

// When the variables are those of another app than the one created here, the
// card says so. It says nothing when they are the same, when the service did
// not say which app they are of, or when the one created here is gone.
func TestRememberedAnotherApp(t *testing.T) {
	registered := func(id int64) *githubapp.AppCheck {
		c := accepted(inst("acme", 1))
		c.AppID, c.Registration.ID = id, id
		return c
	}
	lacking := registered(99)
	lacking.Differences = []string{"the permission Checks"}
	belongs := func(id string) *slackapp.Check {
		c := slackAccepted()
		c.AppID = id
		return c
	}
	short := belongs("A9")
	short.MissingScopes = []string{"chat:write"}
	const (
		gitHubLine = "PullCue has the secrets of another GitHub App than the one created here on 18 December 2026, PullCue example-org [" + onGitHub +
			"]. If you meant to use that one, replace the secrets with its block. If you did not, delete it on GitHub."
		slackLine = "PullCue has the secrets of another Slack App than the one created here on 18 December 2026, PullCue [" + onSlack +
			"]. If you meant to use that one, replace the secrets with its block. If you did not, delete it on Slack."
	)
	deleted := func(a *records.SetupGitHubApp) { a.Deleted = true }
	for _, tt := range []struct {
		name          string
		check         *githubapp.AppCheck
		slackCheck    *slackapp.Check
		kept          records.SetupProgress
		gitHub, slack bool
	}{
		{"others", registered(99), belongs("A9"), records.SetupProgress{GitHubApp: gitHubApp(), SlackApp: slackApp()}, true, true},
		{"others, and wrong", lacking, short, records.SetupProgress{GitHubApp: gitHubApp(), SlackApp: slackApp()}, true, true},
		{"the same", registered(12), belongs("A1"), records.SetupProgress{GitHubApp: gitHubApp(), SlackApp: slackApp()}, false, false},
		{"not known", &githubapp.AppCheck{AppID: 99, Err: githubError(502)}, belongs(""), records.SetupProgress{GitHubApp: gitHubApp(), SlackApp: slackApp()}, false, false},
		{"refused, and not known", &githubapp.AppCheck{AppID: 99, Err: githubError(401)}, belongs(""), records.SetupProgress{GitHubApp: gitHubApp(), SlackApp: slackApp()}, true, false},
		{"no such app", &githubapp.AppCheck{AppID: 99, Err: githubError(404)}, belongs("A1"), records.SetupProgress{GitHubApp: gitHubApp()}, true, false},
		{"refused, the same", &githubapp.AppCheck{AppID: 12, Err: githubError(401)}, belongs("A1"), records.SetupProgress{GitHubApp: gitHubApp()}, false, false},
		{"deleted, and none", registered(99), belongs("A9"), records.SetupProgress{GitHubApp: gitHubApp(deleted)}, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w, _, _ := newWizard(t, Deps{GitHubWeb: testWeb, SlackSpec: slackapp.CurrentSpec(), GitHub: allGitHub, Slack: allSlack,
				GitHubCheck: tt.check, SlackCheck: tt.slackCheck, Store: holding(t, tt.kept).store()})
			body := get(w, signIn(t, w)).Body.String()
			gitHub, slack := asRead(gitHubSection(t, body)), asRead(slackSection(t, body))
			if strings.Contains(gitHub, gitHubLine) != tt.gitHub || strings.Contains(gitHub, "another") != tt.gitHub {
				t.Errorf("the GitHub card, want the line %v:\n%s", tt.gitHub, gitHub)
			}
			if strings.Contains(slack, slackLine) != tt.slack || strings.Contains(slack, "another") != tt.slack {
				t.Errorf("the Slack card, want the line %v:\n%s", tt.slack, slack)
			}
		})
	}
}

// The notices that an app already exists name and link the one remembered,
// unless this run has one or a variable is set. So does the help screen.
func TestRememberedNotices(t *testing.T) {
	const (
		heading  = "<h2>A GitHub App already exists: PullCue example-org</h2>"
		settings = `<a href="` + testWeb + `/organizations/acme/settings/apps/pullcue-example-org" target="_blank" rel="noopener">Open the GitHub App's settings</a>`
	)
	t.Run("GitHub", func(t *testing.T) {
		f := newFakeGitHub(t)
		w, _, _, c := keptWizard(t, f, newFakeSlack(t), holding(t, records.SetupProgress{GitHubApp: gitHubApp()}).store())
		// The help screen finds out what kind of account the owner is.
		if body := helpGet(w, c).Body.String(); !strings.Contains(body, settings) {
			t.Errorf("the help screen does not link to the settings:\n%s", body)
		}
		if body := githubGet(w, c).Body.String(); !strings.Contains(body, heading) || !strings.Contains(body, settings) {
			t.Errorf("the notice does not name and link the app:\n%s", body)
		}
		created(w, "code-1", stateOf(t, w, c), nil)
		if body := githubGet(w, c).Body.String(); !strings.Contains(body, "already exists: PullCue acme") || strings.Contains(body, "example-org") {
			t.Errorf("with one created in this run, the notice:\n%s", body)
		}
	})
	t.Run("GitHub, the owner in another case", func(t *testing.T) {
		other := gitHubApp(func(a *records.SetupGitHubApp) { a.Owner = "Acme" })
		w, _, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), holding(t, records.SetupProgress{GitHubApp: other}).store())
		if body := githubGet(w, c).Body.String(); !strings.Contains(body, settings) {
			t.Errorf("the notice does not link to the settings:\n%s", body)
		}
	})
	// GitHub allows few of these calls, so a page makes one at the most.
	t.Run("GitHub, the owner not read", func(t *testing.T) {
		f := newFakeGitHub(t)
		f.set(func() { f.accountStatus = http.StatusForbidden })
		w, _, _, c := keptWizard(t, f, newFakeSlack(t), holding(t, records.SetupProgress{GitHubApp: gitHubApp()}).store())
		if body := githubGet(w, c).Body.String(); !strings.Contains(body, heading) || strings.Contains(body, "Open the GitHub App's settings</a>") {
			t.Errorf("the notice:\n%s", body)
		}
		if n := f.count(&f.accountCalls); n != 1 {
			t.Errorf("the first screen read the account %d times", n)
		}
		helpGet(w, c)
		if n := f.count(&f.accountCalls); n != 2 {
			t.Errorf("with the help screen, the account was read %d times", n)
		}
	})
	t.Run("GitHub, another owner now", func(t *testing.T) {
		other := gitHubApp(func(a *records.SetupGitHubApp) { a.Owner = "before" })
		w, _, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), holding(t, records.SetupProgress{GitHubApp: other}).store())
		if body := githubGet(w, c).Body.String(); !strings.Contains(body, heading) || strings.Contains(body, "Open the GitHub App's settings</a>") {
			t.Errorf("the notice:\n%s", body)
		}
	})
	t.Run("GitHub, deleted", func(t *testing.T) {
		gone := gitHubApp(func(a *records.SetupGitHubApp) { a.Deleted = true })
		w, _, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), holding(t, records.SetupProgress{GitHubApp: gone}).store())
		if body := githubGet(w, c).Body.String(); strings.Contains(body, "already exists") {
			t.Errorf("a notice:\n%s", body)
		}
	})
	// The variables are of an app since deleted, and another was created here.
	t.Run("GitHub, and the one in use is gone", func(t *testing.T) {
		for _, tt := range []struct {
			id   int64
			kept *records.SetupGitHubApp
			want bool
		}{
			{99, gitHubApp(), true},
			{12, gitHubApp(), false},
			{99, gitHubApp(func(a *records.SetupGitHubApp) { a.Deleted = true }), false},
			{99, nil, false},
		} {
			d := flowDeps(newFakeGitHub(t))
			d.GitHub, d.GitHubCheck = allGitHub, &githubapp.AppCheck{AppID: tt.id, Err: githubError(404)}
			d.Store = holding(t, records.SetupProgress{GitHubApp: tt.kept}).store()
			w, _, _ := newWizard(t, d)
			body := githubGet(w, signIn(t, w)).Body.String()
			if got := strings.Contains(body, heading) && strings.Contains(body, settings); got != tt.want || strings.Contains(body, "already exists") != tt.want {
				t.Errorf("with the ID %d and %+v kept, want the notice %v:\n%s", tt.id, tt.kept, tt.want, body)
			}
		}
	})
	t.Run("GitHub, only an installation", func(t *testing.T) {
		w, _, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), holding(t, records.SetupProgress{UncheckedInstallAt: twentieth}).store())
		if body := githubGet(w, c).Body.String(); !strings.Contains(body, unnamedNotice) {
			t.Errorf("the first screen lacks\n%s\n%s", unnamedNotice, body)
		}
	})

	linkTo := func(id string) string {
		return `<a href="https://api.slack.com/apps/` + id + `" target="_blank" rel="noopener">Open the Slack App's settings</a>`
	}
	t.Run("a Slack App, then a check by hand in this run", func(t *testing.T) {
		before := slackApp(func(a *records.SetupSlackApp) { a.ID = "A9" })
		w, _, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), holding(t, records.SetupProgress{SlackApp: before}).store())
		for _, want := range []string{"A9", "A1"} {
			if body := slackGet(w, c).Body.String(); !strings.Contains(body, linkTo(want)) {
				t.Errorf("the notice does not link to %s:\n%s", want, body)
			}
			checkTokens(w, c, testOrigin, goodBot, goodApp)
		}
	})
	const unnamed = `Open <a href="https://api.slack.com/apps" target="_blank" rel="noopener">api.slack.com/apps</a> and click`
	noID := slackByHand(twentieth)
	noID.AppID = ""
	for _, tt := range []struct {
		name string
		kept records.SetupProgress
		half Half
		want string
	}{
		{"a Slack App", records.SetupProgress{SlackApp: slackApp()}, noSlack, linkTo("A1")},
		{"a later check by hand", records.SetupProgress{SlackApp: slackApp(), SlackCheck: slackByHand(twentieth)}, noSlack, linkTo("A5")},
		{"a check by hand of an app Slack did not name", records.SetupProgress{SlackCheck: noID}, noSlack, unnamed},
		{"a variable set", records.SetupProgress{SlackApp: slackApp()}, Half{Names: slackNames, Missing: slackNames[1:]}, unnamed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w, _, _ := newWizard(t, Deps{SlackSpec: slackapp.CurrentSpec(), Slack: tt.half, Store: holding(t, tt.kept).store()})
			if body := slackGet(w, signIn(t, w)).Body.String(); !strings.Contains(body, "A Slack App already exists") || !strings.Contains(body, tt.want) {
				t.Errorf("the notice lacks %q:\n%s", tt.want, body)
			}
		})
	}
}

// A block's page can be open while PullCue starts again. "I have saved it"
// then marks the app remembered, also when nothing has opened the store since,
// and leads to the setup home. For any other app it changes nothing.
func TestSavedAfterARestart(t *testing.T) {
	start := func(t *testing.T, kept records.SetupProgress) (*Wizard, *clock, *fakeProgress, *http.Cookie) {
		p := holding(t, kept)
		store := p.store()
		store.Err = errors.New("another process has the file open")
		w, clk, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), store)
		return w, clk, p, c
	}
	leadsTo := func(t *testing.T, rec *httptest.ResponseRecorder, want string) {
		t.Helper()
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want {
			t.Errorf("%d, to %q, want %q", rec.Code, rec.Header().Get("Location"), want)
		}
	}
	t.Run("GitHub", func(t *testing.T) {
		w, clk, p, c := start(t, records.SetupProgress{GitHubApp: gitHubApp()})
		leadsTo(t, savedFor(w, c, testOrigin, "13"), SecretsPath)
		if got := p.kept(t).GitHubApp; !got.SavedAt.IsZero() {
			t.Errorf("a press for another app marked %+v", got)
		}
		leadsTo(t, savedFor(w, c, testOrigin, "12"), Path)
		if got := p.kept(t).GitHubApp; !got.SavedAt.Equal(clk.t) {
			t.Errorf("the store has %+v", got)
		}
		if card := gitHubSection(t, get(w, c).Body.String()); !strings.Contains(card, "Created here on 18 December 2026</p>") || !strings.Contains(card, savedOn(clk.t)) {
			t.Errorf("the card:\n%s", card)
		}
	})
	t.Run("GitHub, the store not open yet", func(t *testing.T) {
		w, clk, p, c := start(t, records.SetupProgress{GitHubApp: gitHubApp()})
		leadsTo(t, savedFor(w, c, testOrigin, "12"), Path)
		if got := p.kept(t).GitHubApp; !got.SavedAt.Equal(clk.t) {
			t.Errorf("the store has %+v", got)
		}
	})
	t.Run("Slack", func(t *testing.T) {
		w, clk, p, c := start(t, records.SetupProgress{SlackApp: slackApp(slackInstalled(records.SetupTokensPassed))})
		leadsTo(t, slackSavedFor(w, c, testOrigin, "A1"), Path)
		if got := p.kept(t).SlackApp; !got.SavedAt.Equal(clk.t) {
			t.Errorf("the store has %+v", got)
		}
		if card := slackSection(t, get(w, c).Body.String()); !strings.Contains(card, savedOn(clk.t)) {
			t.Errorf("the card:\n%s", card)
		}
	})
	t.Run("Slack, another one or not installed", func(t *testing.T) {
		w, _, p, c := start(t, records.SetupProgress{SlackApp: slackApp()})
		leadsTo(t, slackSavedFor(w, c, testOrigin, "A9"), SlackSecretsPath)
		leadsTo(t, slackSavedFor(w, c, testOrigin, "A1"), SlackSecretsPath)
		if got := p.kept(t).SlackApp; !got.SavedAt.IsZero() {
			t.Errorf("the store has %+v", got)
		}
	})
}
