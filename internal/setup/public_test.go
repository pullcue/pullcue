// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
)

// The warning that a GitHub App is public, as the setup home draws it.
const (
	alarm       = `<div class="notice danger" role="alert">`
	publicAlarm = alarm + `
<p><strong>The GitHub App PullCue acme is public, so anyone on github.example can install it. It has no need to be public, and should be private.</strong></p>`
	alarmSettings = `<a class="button" href="` + testWeb + `/organizations/acme/settings/apps/pullcue-acme" target="_blank" rel="noopener">Open the GitHub App's settings</a>`
	alarmHelp     = `<a href="https://pullcue.dev/docs/installation/troubleshooting/" target="_blank" rel="noopener">Troubleshooting</a>`
)

// GitHub's answer that an app is private is used for this long.
const privateFor = 15 * time.Minute

// The home warns, above everything else, while the app created in this run
// is public. GitHub's answer that it is private is used for privateFor, and
// one that it is public is asked again each time. An answer that does not
// say leaves the warning, and it goes with the key, when nothing could clear
// it any more.
func TestCreatedAppPublic(t *testing.T) {
	f, w, clk, c, _ := madeHere(t)
	home := func() string { return get(w, c).Body.String() }
	if body := home(); strings.Contains(body, alarm) {
		t.Fatalf("a private app is warned about:\n%s", body)
	}
	f.set(func() { f.publicStatus = http.StatusOK })
	if body := home(); strings.Contains(body, alarm) {
		t.Fatalf("GitHub was asked again within %v of saying the app is private:\n%s", privateFor, body)
	}
	f.set(func() { f.ahead = privateFor })
	body := home()
	for _, want := range []string{publicAlarm, alarmSettings, alarmHelp, "PullCue works only for the account that owns the GitHub App", "click Make private"} {
		if !strings.Contains(body, want) {
			t.Errorf("the home lacks %q:\n%s", want, body)
		}
	}
	if strings.Index(body, alarm) > strings.Index(body, "PullCue needs a GitHub App") {
		t.Error("the warning is not first")
	}
	f.set(func() { f.publicStatus = http.StatusForbidden })
	if !strings.Contains(home(), alarm) {
		t.Error("the warning went though GitHub did not say the app is private")
	}
	f.set(func() { f.appStatus = http.StatusBadGateway })
	if !strings.Contains(home(), alarm) {
		t.Error("the warning went though GitHub could not be reached")
	}
	f.set(func() { f.appStatus, f.publicStatus = 0, 0 })
	if strings.Contains(home(), alarm) {
		t.Error("the warning stays though the app is private")
	}
	f.set(func() { f.publicStatus, f.ahead = http.StatusOK, 2*privateFor })
	if !strings.Contains(home(), alarm) {
		t.Fatal("no warning")
	}
	f.set(func() { f.appStatus = http.StatusNotFound })
	if strings.Contains(home(), alarm) {
		t.Error("an app deleted on GitHub is warned about")
	}
	f.set(func() { f.appStatus = 0 })
	if !strings.Contains(home(), alarm) {
		t.Fatal("no warning")
	}
	clk.t = clk.t.Add(heldFor)
	if strings.Contains(home(), alarm) {
		t.Error("the warning stays with no key left to clear it")
	}
}

// The home warns about the app the stored variables name, in each state of
// its half, and asks again each time it is drawn until the app is private.
func TestStoredAppPublic(t *testing.T) {
	public := func() githubapp.AppCheck {
		c := *accepted(inst("acme", 2))
		c.Public = true
		return c
	}
	differs := public()
	differs.Differences = []string{"this version of PullCue needs the event status, and the GitHub App is not subscribed to it"}
	for name, first := range map[string]githubapp.AppCheck{"working": public(), "wrong": differs} {
		t.Run(name, func(t *testing.T) {
			// GitHub cannot be reached, so the warning is the startup check's.
			down, _, _ := newWizard(t, Deps{GitHubWeb: testWeb, GitHub: allGitHub, GitHubCheck: &first,
				RecheckGitHub: func(context.Context) githubapp.AppCheck {
					return githubapp.AppCheck{Err: githubError(http.StatusBadGateway)}
				}})
			if !strings.Contains(get(down, signIn(t, down)).Body.String(), publicAlarm) {
				t.Error("no warning from the startup check")
			}

			next, asked := first, 0
			w, _, _ := newWizard(t, Deps{GitHubWeb: testWeb, GitHub: allGitHub, GitHubCheck: &first,
				RecheckGitHub: func(context.Context) githubapp.AppCheck { asked++; return next }})
			c := signIn(t, w)
			if body := get(w, c).Body.String(); !strings.Contains(body, publicAlarm) || !strings.Contains(body, alarmSettings) {
				t.Errorf("no warning:\n%s", body)
			}
			// GitHub does not say, so what it said stands.
			next.Public, next.PublicErr = false, githubError(http.StatusForbidden)
			if !strings.Contains(get(w, c).Body.String(), alarm) {
				t.Error("the warning went though GitHub did not say the app is private")
			}
			// Nor when it cannot be reached, and not once it is back and
			// still does not say.
			said := next
			next = githubapp.AppCheck{Err: githubError(http.StatusBadGateway)}
			if !strings.Contains(get(w, c).Body.String(), publicAlarm) {
				t.Error("the warning went though GitHub could not be reached")
			}
			next = said
			if !strings.Contains(get(w, c).Body.String(), publicAlarm) {
				t.Error("the warning went once GitHub was back")
			}
			next.PublicErr = nil
			if strings.Contains(get(w, c).Body.String(), alarm) || asked != 5 {
				t.Errorf("the warning stays, or GitHub was asked %d times, want 5", asked)
			}
			get(w, c)
			if asked != 5 {
				t.Errorf("a private app was checked again")
			}
		})
	}
}

// Nothing asks again about an app whose credentials GitHub refuses, so it is
// not warned about.
func TestStoredAppPublicThenRefused(t *testing.T) {
	first := accepted(inst("acme", 2))
	first.Public = true
	w, _, _ := newWizard(t, Deps{GitHubWeb: testWeb, GitHub: allGitHub, GitHubCheck: first,
		RecheckGitHub: func(context.Context) githubapp.AppCheck {
			return githubapp.AppCheck{Err: githubError(http.StatusNotFound)}
		}})
	if strings.Contains(get(w, signIn(t, w)).Body.String(), alarm) {
		t.Error("an app GitHub does not know is warned about")
	}
}

// A check that began within the hour and ends after it leaves no warning,
// which nothing would clear.
func TestCreatedAppPublicAtTheHour(t *testing.T) {
	f, w, clk, c, _ := madeHere(t)
	f.set(func() { f.publicStatus, f.publicDelay = http.StatusOK, 200*time.Millisecond })
	late := make(chan struct{})
	go func() { defer close(late); w.installCheck(context.Background()) }()
	for f.count(&f.publicCalls) == 0 {
		time.Sleep(time.Millisecond)
	}
	w.made(clk.t.Add(heldFor))
	<-late
	if strings.Contains(get(w, c).Body.String(), alarm) {
		t.Error("the warning came back with no key left to clear it")
	}
}

// A check that could not say whether the app is public is made again, and
// shows nothing until it can.
func TestStoredAppPublicUnknown(t *testing.T) {
	first := accepted(inst("acme", 2))
	first.PublicErr = githubError(http.StatusForbidden)
	next := *first
	w, _, _ := newWizard(t, Deps{GitHubWeb: testWeb, GitHub: allGitHub, GitHubCheck: first,
		RecheckGitHub: func(context.Context) githubapp.AppCheck { return next }})
	c := signIn(t, w)
	if strings.Contains(get(w, c).Body.String(), alarm) {
		t.Error("an unknown answer is warned about")
	}
	next.Public, next.PublicErr = true, nil
	if !strings.Contains(get(w, c).Body.String(), publicAlarm) {
		t.Error("no warning once GitHub said the app is public")
	}
}

// Nobody who is not signed in is told that the app is public.
func TestPublicWarningNeedsSignIn(t *testing.T) {
	check := accepted()
	check.Public = true
	w, _, _ := newWizard(t, Deps{GitHubWeb: testWeb, GitHub: allGitHub, GitHubCheck: check})
	if body := get(w, nil).Body.String(); strings.Contains(body, "is public") || strings.Contains(body, "PullCue acme") {
		t.Errorf("the sign-in page:\n%s", body)
	}
}

// Installations on other accounts than the owner's are not taken for the
// owner's. The installed screen and the home name both accounts and the two
// ways out, and do not show them as installations.
func TestOutsideInstallationsNotShown(t *testing.T) {
	f, w, _, c, _ := madeHere(t)
	f.set(func() { f.installations, f.ids = map[string]int{"stranger": 3}, map[string]int{"stranger": 66} })
	for name, body := range map[string]string{"the home": get(w, c).Body.String(), "the installed screen": installedGet(w, c).Body.String()} {
		if strings.Contains(body, "Created and installed") {
			t.Errorf("%s:\n%s", name, body)
		}
	}
	// The home names the account in the block about other accounts, and not as
	// an installation.
	if body := get(w, c).Body.String(); strings.Contains(body, "Installed on "+testWeb+"/stranger") || !strings.Contains(body, "but it is installed on stranger") {
		t.Errorf("the home:\n%s", body)
	}
	body := installedGet(w, c).Body.String()
	for _, want := range []string{"The GitHub App is not installed yet", "belongs to ", ", but it is installed on stranger. This PullCue serves only the account that owns the GitHub App.",
		"PULLCUE_GITHUB_OWNER", "make sure the GitHub App is installed on it, then make the GitHub App private", "the owner of that account uninstalls it first", "which uninstalls itself from the other accounts once it is out of setup mode", "in its settings on GitHub", "the installation on stranger", alarmHelp} {
		if !strings.Contains(body, want) {
			t.Errorf("the installed screen lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "PullCue ignores that") {
		t.Errorf("the installed screen has the old wording:\n%s", body)
	}

	check := accepted()
	check.Ignored = []githubapp.Installation{{Account: githubapp.Account{Login: "stranger"}}}
	w, _, _ = newWizard(t, Deps{GitHubWeb: testWeb, GitHub: allGitHub, GitHubCheck: check})
	if body := get(w, signIn(t, w)).Body.String(); !strings.Contains(body, "<p>The GitHub App is not installed on the account that owns it yet.</p>") {
		t.Errorf("the stored app's card:\n%s", body)
	}
}

// The card of the stored app says so when the app is installed on its owner
// and on another account, with the ways out, and when the owner is not the
// one the variable names.
func TestGitHubCardNamesBothAccounts(t *testing.T) {
	check := accepted(githubapp.InstallationCheck{Installation: githubapp.Installation{Account: githubapp.Account{Login: "acme"}}, Repositories: 3})
	check.Ignored = []githubapp.Installation{{ID: 8, Account: githubapp.Account{Login: "stranger", Type: "Organization"}}, {ID: 9, Account: githubapp.Account{Login: "other", Type: "Organization"}}}
	k := githubCard(testWeb, "pullcue", githubView(allGitHub, check), check, nil, nil, false)
	if e := k.Elsewhere; e == nil || e.Owner != "acme" || len(e.Accounts) != 2 || e.Accounts[0].Login != "stranger" || e.Settings == "" || e.Accounts[1].Page == "" {
		t.Errorf("the card's elsewhere: %+v", e)
	}
	joined := strings.Join(k.Found, "\n")
	if !strings.Contains(joined, "PULLCUE_GITHUB_OWNER names pullcue, but the GitHub App belongs to acme. PullCue serves acme.") {
		t.Errorf("the card lacks the owner line:\n%s", joined)
	}
	if strings.Contains(joined, "not installed on the account that owns it") {
		t.Errorf("the card says the app is not installed on its owner, which it is:\n%s", joined)
	}

	// An owner that matches, and no other account: nothing is said.
	check.Ignored = nil
	k = githubCard(testWeb, "ACME", githubView(allGitHub, check), check, nil, nil, false)
	if k.Elsewhere != nil || strings.Contains(strings.Join(k.Found, "\n"), "PULLCUE_GITHUB_OWNER") {
		t.Errorf("the card: %v, %+v", k.Found, k.Elsewhere)
	}
}

// The card of the app created in this run says so too, and the installed
// screen does when the app is installed on its owner as well.
func TestElsewhereOnTheHomeAndWhenInstalledOnBoth(t *testing.T) {
	f, w, _, c, _ := madeHere(t)
	f.set(func() {
		f.installations = map[string]int{"acme": 12, "stranger": 3}
		f.ids = map[string]int{"stranger": 66}
	})
	for name, body := range map[string]string{"the home": get(w, c).Body.String(), "the installed screen": installedGet(w, c).Body.String()} {
		for _, want := range []string{"but it is installed on stranger. This PullCue serves only the account", "create another for the enterprise</a>", "PULLCUE_GITHUB_OWNER", "the installation on stranger"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q:\n%s", name, want, body)
			}
		}
	}
	if body := installedGet(w, c).Body.String(); !strings.Contains(body, "12 repositories") || !strings.Contains(body, "Troubleshooting") {
		t.Errorf("the installed screen:\n%s", body)
	}
}
