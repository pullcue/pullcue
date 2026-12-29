// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/slackapp"
)

// timers are the functions a wizard has been told to call later, and when.
type timers struct {
	calls []func()
	waits []time.Duration
}

// hold replaces the wizard's timer with one that the test fires.
func hold(w *Wizard) *timers {
	ts := &timers{}
	w.after = func(d time.Duration, f func()) { ts.waits, ts.calls = append(ts.waits, d), append(ts.calls, f) }
	return ts
}

// The credentials of an app created here go an hour after its creation, though
// no page is drawn and whatever the clock says by then.
func TestGitHubCredentialsForgottenByTimer(t *testing.T) {
	f := newFakeGitHub(t)
	w, clk, _ := flowWizard(t, f)
	ts := hold(w)
	c := signIn(t, w)
	if rec := created(w, "code-1", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	if len(ts.calls) != 1 || ts.waits[0] != heldFor {
		t.Fatalf("timers %v, want one of %v", ts.waits, heldFor)
	}
	if w.created.app.PEM == "" || w.created.client == nil {
		t.Fatal("the credentials are not held")
	}
	clk.t = clk.t.Add(-time.Minute)
	ts.calls[0]()
	if a := w.created; a.app != names(a.app) || a.client != nil || !a.expired {
		t.Errorf("after the hour the wizard still holds credentials: %+v", a)
	}
}

// A timer leaves alone the app that has replaced the one it was for.
func TestTimerOfAReplacedGitHubApp(t *testing.T) {
	_, w, clk, c, _ := madeHere(t)
	ts := hold(w)
	first := w.created.at
	w.forgetLater(first)
	clk.t = clk.t.Add(time.Minute)
	if rec := created(w, "code-2", stateOf(t, w, c), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("created: %d", rec.Code)
	}
	ts.calls[0]()
	if w.created.expired || w.created.client == nil {
		t.Error("the timer of the first app took the second one's credentials")
	}
	if len(w.earlierRuns) != 0 {
		t.Error("the first app's client is held after its hour")
	}
	ts.calls[1]()
	if !w.created.expired {
		t.Error("the second app's credentials are held after its hour")
	}
}

// timedSlackApp is a wizard, signed in, that has created a Slack App, and the
// timer that set.
func timedSlackApp(t *testing.T, f *fakeSlack) (*Wizard, *clock, *http.Cookie, *timers) {
	t.Helper()
	w, clk, _ := newWizard(t, Deps{SlackAPI: f.srv.URL + "/api/", SlackSpec: slackapp.CurrentSpec()})
	ts := hold(w)
	c := signIn(t, w)
	if rec := postConfig(w, c, testOrigin, goodConfig); rec.Code != http.StatusSeeOther {
		t.Fatalf("create: %d\n%s", rec.Code, rec.Body)
	}
	if len(ts.calls) != 1 || ts.waits[0] != heldFor {
		t.Fatalf("timers %v, want one of %v", ts.waits, heldFor)
	}
	return w, clk, c, ts
}

// The client secret and the app-level token of a Slack App created here go an
// hour after its creation, and the two tokens an hour after its install.
func TestSlackSecretsForgottenByTimer(t *testing.T) {
	f := newFakeSlack(t)
	w, clk, c, ts := timedSlackApp(t, f)
	clk.t = clk.t.Add(time.Minute)
	if rec := slackBack(w, c, url.Values{"code": {slackCode}, "state": {slackState(t, w, c)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("install: %d", rec.Code)
	}
	if len(ts.calls) != 2 || ts.waits[1] != heldFor {
		t.Fatalf("timers %v, want a second one of %v", ts.waits, heldFor)
	}
	ts.calls[0]()
	if w.slackRun.expired || w.slackRun.tokens == nil {
		t.Fatal("the hour from the creation took the tokens of the install")
	}
	ts.calls[1]()
	if !w.slackRun.expired || w.slackRun.tokens != nil {
		t.Error("the tokens are held after the hour")
	}
}

func TestSlackAppNeverInstalledForgottenByTimer(t *testing.T) {
	f := newFakeSlack(t)
	w, _, _, ts := timedSlackApp(t, f)
	ts.calls[0]()
	if !w.slackRun.expired || w.slackRun.installable() {
		t.Error("what installs the Slack App is held after the hour")
	}
}

// The wizard's own timer calls the function.
func TestAfter(t *testing.T) {
	w, _, _ := newWizard(t, Deps{})
	done := make(chan struct{})
	w.after(time.Millisecond, func() { close(done) })
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the timer did not fire")
	}
}

// The GitHub card names the permissions the stored app has beyond what PullCue
// needs, working or wrong, and the check is made again until they are gone.
func TestStoredAppExcess(t *testing.T) {
	const extra = "Contents: Read-only, which PullCue does not need"
	for _, differs := range []bool{false, true} {
		check := *accepted(inst("acme", 2))
		check.Excess = []string{extra}
		if differs {
			check.Differences = []string{"this version of PullCue needs the event status, and the GitHub App is not subscribed to it"}
		}
		if !githubAgain(check) {
			t.Error("the check is not made again")
		}
		k := githubCard(testWeb, "acme", githubView(allGitHub, &check), &check, nil, nil, false)
		found := strings.Join(k.Found, " ")
		if !strings.Contains(found, extra+".") || !strings.Contains(found, "/organizations/acme/settings/apps/pullcue-acme") {
			t.Errorf("with differences %v, the card says %q", differs, k.Found)
		}
	}
	check := *accepted(inst("acme", 2))
	if k := githubCard(testWeb, "acme", githubView(allGitHub, &check), &check, nil, nil, false); strings.Contains(strings.Join(k.Found, " "), "more permissions") {
		t.Errorf("an app with the right permissions: %q", k.Found)
	}
}
