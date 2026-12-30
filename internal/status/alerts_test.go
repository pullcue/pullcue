// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package status

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// judged is what Alerts found, by key.
type judged struct {
	present map[string]Alert
	unknown []string
}

func judgeAt(f Facts, now time.Time) judged {
	present, unknown := Alerts(f, started, now)
	j := judged{present: map[string]Alert{}, unknown: unknown}
	for _, a := range present {
		j.present[a.Key] = a
	}
	return j
}

// state is "present", "unknown" or "absent" for a key.
func (j judged) state(key string) string {
	if _, ok := j.present[key]; ok {
		return "present"
	}
	if slices.Contains(j.unknown, key) {
		return "unknown"
	}
	return "absent"
}

var errRead = errors.New("context deadline exceeded")

// failing are facts in which two webhooks are failing, and sending one of them again has
// not helped. The newest attempt of all is a ping, which is not among them.
func failing(f *Facts) {
	f.Webhooks = Webhooks{Sent: 6, Accepted: 3, Proven: true,
		Newest:  Delivery{At: drawn.Add(-time.Minute), Event: "ping", Outcome: "failed to connect to host", Code: 502},
		Failing: 2, FailingSince: drawn.Add(-30 * time.Minute),
		FailingNewest: Delivery{At: drawn.Add(-5 * time.Minute), Event: "pull_request", Action: "opened", Outcome: "Service Unavailable", Code: 503},
		Lasting:       true}
}

// untilThen is what an alert about the rounds says of what follows.
const untilThen = "Until this works again, people may not be told of a change whose webhook PullCue missed. PullCue keeps trying, and the log says what fails."

func TestNothingWrong(t *testing.T) {
	if present, unknown := Alerts(healthy(), started, drawn); len(present) > 0 || len(unknown) > 0 {
		t.Errorf("present %+v, unknown %v", present, unknown)
	}
}

// presentCases has, for each of the deployment's problems, facts in which it
// is the only one, and what the alert says.
var presentCases = []struct {
	name  string
	key   string
	spoil func(*Facts)
	level Level
	title string
	wait  time.Duration
	lines []string
}{
	{"public", KeyGitHubPublic, func(f *Facts) { f.App.Public = []string{"The GitHub App is public.", "Make it private."} },
		LevelError, "The GitHub App is public", 0,
		[]string{"The GitHub App is public.", "Make it private."}},
	{"wrong key", KeyGitHubCredentials, func(f *Facts) { f.App = App{Err: errRead, Refused: true} },
		LevelError, "GitHub refuses the GitHub App's credentials", UsualWait,
		[]string{"The private key PullCue has is not the GitHub App's.",
			"PullCue can read nothing from GitHub until this is put right, so it sends no notifications.", seeGuide}},
	{"no such app", KeyGitHubCredentials, func(f *Facts) { f.App = App{Err: errRead, Refused: true, NoSuchApp: true} },
		LevelError, "GitHub refuses the GitHub App's credentials", UsualWait,
		[]string{"GitHub knows no GitHub App with the app ID PullCue has. It was deleted, or the ID is wrong.",
			"PullCue can read nothing from GitHub until this is put right, so it sends no notifications.", seeGuide}},
	{"differences", KeyGitHubRegistration, func(f *Facts) {
		f.App.Differences = []string{"permission checks: this release needs read", "event status: this release needs it"}
	},
		LevelWarning, "The GitHub App lacks something this release needs", UsualWait,
		[]string{"Permission checks: this release needs read.", "Event status: this release needs it.",
			"An owner of the account approves a new permission in the GitHub App's settings.", seeGuide}},
	{"installed nowhere", KeyGitHubInstallations, func(f *Facts) { f.Installations.List = nil },
		LevelError, "The GitHub App is not installed", UsualWait,
		[]string{"The GitHub App is not installed anywhere. Open it on GitHub and choose Install App.", seeGuide}},
	{"suspended", KeyGitHubSuspended, func(f *Facts) { f.Installations.List[1].Suspended = true },
		LevelWarning, "An installation of the GitHub App is suspended", UsualWait,
		[]string{"The installation on github.com/octocat is suspended, so GitHub sends PullCue nothing from it.", seeGuide}},
	{"ignored", KeyGitHubIgnored, func(f *Facts) { f.Installations.Ignored = []string{"stranger", "someone"} },
		LevelWarning, "PullCue could not uninstall itself from another account", UsualWait,
		[]string{"The GitHub App is installed on these accounts, which do not own it: stranger, someone. PullCue tries every 5 minutes to uninstall itself from them. If it fails, the log says why.", seeGuide}},
	{"webhooks", KeyWebhooks, failing,
		LevelError, "Webhooks are failing", WebhooksWait,
		[]string{"PullCue has not accepted GitHub's last 2 webhooks, the first of them at 2026-12-17 09:30:00 UTC. " +
			"The latest attempt, `pull_request.opened` at 2026-12-17 09:55:00 UTC, failed. GitHub got the answer `503 Service Unavailable`.",
			"GitHub reached PullCue's address, but PullCue did not take the webhook. Check the proxy or load balancer in front of PullCue, and PullCue's log.", seeGuide}},
	{"one webhook", KeyWebhooks, func(f *Facts) { failing(f); f.Webhooks.Failing = 1 },
		LevelError, "Webhooks are failing", WebhooksWait,
		[]string{"PullCue did not accept GitHub's last webhook, `pull_request.opened` at 2026-12-17 09:55:00 UTC. GitHub got the answer `503 Service Unavailable`.",
			"GitHub reached PullCue's address, but PullCue did not take the webhook. Check the proxy or load balancer in front of PullCue, and PullCue's log.", seeGuide}},
	{"Slack install", KeySlackInstall, func(f *Facts) { f.Slack.Problems = []string{"The bot token lacks the scopes users:read."} },
		LevelWarning, "The Slack App is not set up as this release needs", UsualWait,
		[]string{"The bot token lacks the scopes users:read.", seeGuide}},
	{"no workspace", KeySlackWorkspaces, func(f *Facts) { f.Slack = Slack{OrgLevel: true, Grid: true, Bot: "PullCue"} },
		LevelError, "The Slack App has been added to no workspace", UsualWait,
		[]string{"Nobody can use PullCue yet, because the Slack App has not been added to a workspace. An Org Admin adds it to each workspace that should have it.", seeGuide}},
	{"an account's rounds", KeyCatchUp, func(f *Facts) { f.Rounds.Accounts[0].Since = started.Add(-time.Hour) },
		LevelWarning, "PullCue cannot ask GitHub what changed", 0,
		[]string{"PullCue has not finished asking GitHub what changed in acme since 2026-12-17 08:00:00 UTC.", untilThen, seeGuide}},
	{"an account at GitHub's limit", KeyCatchUp, func(f *Facts) {
		f.Rounds.Accounts[1].Since, f.Rounds.Accounts[1].HeldUntil = started, drawn.Add(20*time.Minute)
	},
		LevelWarning, "PullCue cannot ask GitHub what changed", 0,
		[]string{"PullCue has not finished asking GitHub what changed in octocat since 2026-12-17 09:00:00 UTC. " +
			"GitHub limits how many calls PullCue can make for octocat, so PullCue waits until 2026-12-17 10:20:00 UTC before it asks again.", untilThen, seeGuide}},
	{"a pull request that fails", KeyCatchUp, func(f *Facts) { f.Rounds.Accounts[0].Failing, f.Rounds.Accounts[0].FailingSince = 1, started },
		LevelWarning, "PullCue cannot ask GitHub what changed", 0,
		[]string{"PullCue has not been able to check 1 pull request in acme since 2026-12-17 09:00:00 UTC.", untilThen, seeGuide}},
	{"both reasons, and another account", KeyCatchUp, func(f *Facts) {
		f.Rounds.Accounts = []Account{{Login: "acme", Since: started, Failing: 3, FailingSince: started}, {Login: "octocat", Since: started}, {Login: "beta", Since: drawn}}
	},
		LevelWarning, "PullCue cannot ask GitHub what changed", 0,
		[]string{"PullCue has not finished asking GitHub what changed in acme since 2026-12-17 09:00:00 UTC.",
			"PullCue has not been able to check 3 pull requests in acme, the first of them since 2026-12-17 09:00:00 UTC.",
			"PullCue has not finished asking GitHub what changed in octocat since 2026-12-17 09:00:00 UTC.", untilThen, seeGuide}},
	{"the accounts not known", KeyCatchUp, func(f *Facts) { f.Rounds = Rounds{} },
		LevelWarning, "PullCue cannot ask GitHub what changed", 0,
		[]string{"PullCue started at 2026-12-17 09:00:00 UTC and has not been able to read since then which accounts the GitHub App is installed on.", untilThen, seeGuide}},
}

func TestAlertsPresent(t *testing.T) {
	covered := map[string]bool{KeySocket: true} // see TestSocketAlert
	for _, tt := range presentCases {
		covered[tt.key] = true
		t.Run(tt.name, func(t *testing.T) {
			now := drawn
			if tt.key == KeyCatchUp {
				now = started.Add(RoundsStale + time.Second)
			}
			f := healthy()
			tt.spoil(&f)
			j := judgeAt(f, now)
			want := Alert{Key: tt.key, Level: tt.level, Title: tt.title, Wait: tt.wait, Lines: tt.lines}
			if got := j.present[tt.key]; fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", want) {
				t.Errorf("got  %+v\nwant %+v", got, want)
			}
			if len(j.present) != 1 {
				t.Errorf("also present: %+v", j.present)
			}
		})
	}
	for _, key := range AlertKeys() {
		if !covered[key] {
			t.Errorf("no case makes %s present", key)
		}
	}
}

// The page and the alerts agree: what raises an alert is a problem on the
// page too. The rounds have a clock of their own, and TestMissedWebhooks draws them.
func TestAlertsShowOnThePage(t *testing.T) {
	for _, tt := range presentCases {
		if tt.key == KeyCatchUp {
			continue
		}
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			tt.spoil(&f)
			body := draw(t, f, true).Body.String()
			// The warning that the app is public has a place of its own.
			if len(problems(body)) == 0 && !strings.Contains(body, `class="danger"`) {
				t.Errorf("the page shows no problem:\n%s", body)
			}
		})
	}
}

// A fact that could not be read leaves its problems unknown, and no others.
func TestAlertsUnknown(t *testing.T) {
	tests := []struct {
		name    string
		spoil   func(*Facts)
		unknown []string
	}{
		{"registration", func(f *Facts) { f.App = App{Err: errRead} },
			[]string{KeyGitHubPublic, KeyGitHubCredentials, KeyGitHubRegistration}},
		{"credentials refused", func(f *Facts) {
			f.App = App{Err: errRead, Refused: true}
			f.Installations = Installations{Err: errRead}
		}, []string{KeyGitHubPublic, KeyGitHubRegistration, KeyGitHubInstallations, KeyGitHubSuspended, KeyGitHubIgnored}},
		{"whether it is public", func(f *Facts) { f.App.PublicErr = errRead }, []string{KeyGitHubPublic}},
		{"installations", func(f *Facts) { f.Installations = Installations{Err: errRead} },
			[]string{KeyGitHubInstallations, KeyGitHubSuspended, KeyGitHubIgnored}},
		{"delivery log", func(f *Facts) { f.Webhooks = Webhooks{Err: errRead} }, []string{KeyWebhooks}},
		{"rounds", func(f *Facts) { f.Rounds = Rounds{Err: errRead} }, []string{KeyCatchUp}},
		{"Slack", func(f *Facts) { f.Slack = Slack{Err: errRead} }, []string{KeySlackInstall, KeySlackWorkspaces}},
		{"workspaces", func(f *Facts) { f.Slack.OrgLevel, f.Slack.WorkspacesErr = true, errRead }, []string{KeySlackWorkspaces}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			tt.spoil(&f)
			// Late enough that rounds read as none would be a problem.
			j := judgeAt(f, started.Add(RoundsStale+time.Minute))
			if !slices.Equal(j.unknown, tt.unknown) {
				t.Errorf("unknown %v, want %v", j.unknown, tt.unknown)
			}
			for key := range j.present {
				if key != KeyGitHubCredentials || !f.App.Refused {
					t.Errorf("%s is present", key)
				}
			}
		})
	}
}

// The rounds of each account and each pull request that fails count by themselves. The
// alert is over only once none is a problem, and a copy that has run for less than
// RoundsStale cannot tell of a problem that began before it.
func TestAlertsRounds(t *testing.T) {
	now := started.Add(RoundsStale)
	fresh, late := now.Add(-RoundsStale), now.Add(-RoundsStale-time.Second)
	young, old := started, started.Add(-time.Second)
	fine := Account{Login: "acme", Since: now}
	overdue := Account{Login: "beta", Since: late}
	failing := Account{Login: "beta", Since: now, Failing: 1, FailingSince: late}
	with := func(accounts ...Account) Rounds { return Rounds{Listed: true, Accounts: accounts} }
	tests := []struct {
		name    string
		rounds  Rounds
		started time.Time
		want    string
	}{
		{"all is well", with(fine), old, "absent"},
		{"all is well, for a copy that has just started", with(fine), now, "absent"},
		{"installed nowhere", with(), old, "absent"},
		{"75 minutes since a round", with(fine, Account{Login: "beta", Since: fresh}), old, "absent"},
		{"more than 75 minutes", with(fine, overdue), old, "present"},
		{"more than 75 minutes, for a copy that has run for 75", with(fine, overdue), young, "unknown"},
		{"more than 75 minutes, for a copy that has just started", with(fine, overdue), now, "unknown"},
		{"the first round after setup, for 75 minutes", with(Account{Login: "beta", Since: fresh, NotYet: true}), old, "absent"},
		{"the first round after setup, for more", with(Account{Login: "beta", Since: late, NotYet: true}), old, "present"},
		{"at GitHub's limit for 75 minutes", with(Account{Login: "beta", Since: fresh, HeldUntil: now.Add(time.Hour)}), old, "absent"},
		{"at GitHub's limit for more", with(Account{Login: "beta", Since: late, HeldUntil: now.Add(time.Hour)}), old, "present"},
		{"suspended for days", with(fine, Account{Login: "beta", Since: late.AddDate(0, 0, -3), Suspended: true, Failing: 1, FailingSince: late}), old, "absent"},
		{"a suspension that ended 75 minutes ago", with(Account{Login: "beta", Since: late, Resumed: fresh, Failing: 1, FailingSince: late}), old, "absent"},
		{"a suspension that ended before", with(Account{Login: "beta", Since: late.Add(-time.Hour), Resumed: late}), old, "present"},
		{"a pull request that fails since a suspension ended before", with(Account{Login: "beta", Since: now, Resumed: late, Failing: 1, FailingSince: late.Add(-time.Hour)}), old, "present"},
		{"a pull request that fails for 75 minutes", with(Account{Login: "beta", Since: now, Failing: 1, FailingSince: fresh}), old, "absent"},
		{"a pull request that fails for more", with(fine, failing), old, "present"},
		{"a pull request that fails for more, for a copy that has run for 75 minutes", with(fine, failing), young, "unknown"},
		{"the accounts not known for 75 minutes", Rounds{}, young, "unknown"},
		{"the accounts not known for more", Rounds{}, old, "present"},
		{"the records unread", Rounds{Err: errRead}, old, "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			f.Rounds = tt.rounds
			present, unknown := Alerts(f, tt.started, now)
			j := judged{present: map[string]Alert{}, unknown: unknown}
			for _, a := range present {
				j.present[a.Key] = a
			}
			if got := j.state(KeyCatchUp); got != tt.want {
				t.Errorf("the alert is %s, want %s", got, tt.want)
			}
		})
	}
}

// An alert's own last line is not written into the facts.
func TestAlertsLeaveTheFacts(t *testing.T) {
	backing := []string{"The bot token lacks the scopes users:read.", "spare"}
	f := healthy()
	f.Slack.Problems = backing[:1]
	if s := judgeAt(f, drawn).present[KeySlackInstall].Lines; len(s) != 2 || s[1] != seeGuide {
		t.Errorf("lines %q", s)
	}
	if backing[1] != "spare" {
		t.Errorf("the facts' slice was written to: %q", backing)
	}
}

// What the page shows as worth a look, but nobody need be told of.
func TestAlertsAbsent(t *testing.T) {
	tests := []struct {
		name  string
		spoil func(*Facts)
	}{
		{"an installation with no repositories", func(f *Facts) { f.Installations.List[0].Repositories = 0 }},
		{"repositories not counted", func(f *Facts) { f.Installations.List[0].RepositoriesErr = errRead }},
		{"an org-level install in a workspace", func(f *Facts) { f.Slack.OrgLevel, f.Slack.Workspaces = true, []string{"Alpha"} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			tt.spoil(&f)
			if present, unknown := Alerts(f, started, drawn); len(present) > 0 || len(unknown) > 0 {
				t.Errorf("present %+v, unknown %v", present, unknown)
			}
		})
	}
}

// An app installed only on other accounts is both not installed and ignored.
func TestAlertsOnlyIgnored(t *testing.T) {
	f := healthy()
	f.Installations = Installations{Ignored: []string{"stranger"}}
	j := judgeAt(f, drawn)
	if a := j.present[KeyGitHubInstallations]; len(a.Lines) == 0 || !strings.Contains(a.Lines[0], "not installed on the account that owns it") {
		t.Errorf("%+v", a)
	}
	if j.state(KeyGitHubIgnored) != "present" {
		t.Error("the ignored installations are not a problem")
	}
}

// An alert about many accounts names the first of them.
func TestAlertsManyAccounts(t *testing.T) {
	for _, tt := range []struct {
		key, last string
		rest      []string
	}{
		{KeyGitHubSuspended, "The installation on github.com/org-9 ", []string{seeGuide}},
		{KeyCatchUp, "PullCue has not finished asking GitHub what changed in org-9 ", []string{untilThen, seeGuide}},
	} {
		for _, n := range []int{linesShown, linesShown + 2} {
			f := healthy()
			f.Installations.List, f.Rounds.Accounts = nil, nil
			for i := range n {
				f.Installations.List = append(f.Installations.List, Installation{Account: fmt.Sprintf("org-%d", i), Suspended: true})
				f.Rounds.Accounts = append(f.Rounds.Accounts, Account{Login: fmt.Sprintf("org-%d", i), Since: started})
			}
			want := tt.rest
			if n > linesShown {
				want = append([]string{"And 2 more."}, want...)
			}
			s := judgeAt(f, started.Add(RoundsStale+time.Second)).present[tt.key].Lines
			if len(s) != linesShown+len(want) || !strings.HasPrefix(s[linesShown-1], tt.last) || !slices.Equal(s[linesShown:], want) {
				t.Errorf("%s for %d: %q", tt.key, n, s)
			}
		}
	}
}

// Failing webhooks are a problem once the failures are lasting, however
// lately they began. Until then they settle nothing, and nor does a log with
// no failure in it, unless a webhook that counts was accepted.
func TestAlertsWebhooks(t *testing.T) {
	tests := []struct {
		name  string
		spoil func(*Facts)
		want  string
	}{
		{"failing and lasting", failing, "present"},
		{"lasting since a moment ago", func(f *Facts) { failing(f); f.Webhooks.FailingSince = drawn }, "present"},
		{"with the first start unknown", func(f *Facts) { failing(f); f.Webhooks.Accepted, f.FirstStart = 0, FirstStart{} }, "present"},
		{"failing, not lasting", func(f *Facts) { failing(f); f.Webhooks.Lasting = false }, "unknown"},
		{"failing for a day, not lasting", func(f *Facts) {
			failing(f)
			f.Webhooks.Lasting, f.Webhooks.FailingSince = false, drawn.Add(-24*time.Hour)
		}, "unknown"},
		{"failing and lasting, with nothing accepted", func(f *Facts) { failing(f); f.Webhooks.Proven = false }, "present"},
		{"refused in setup", func(f *Facts) { failing(f); f.Webhooks.Accepted, f.FirstStart.At = 0, drawn }, "unknown"},
		{"failing before a new store's first start", func(f *Facts) { failing(f); f.FirstStart.At = drawn }, "present"},
		{"failing since setup", func(f *Facts) { failing(f); f.Webhooks.Accepted, f.FirstStart.At = 0, drawn.Add(-20*time.Minute) }, "present"},
		{"none failing", func(*Facts) {}, "absent"},
		{"an empty log", func(f *Facts) { f.Webhooks = Webhooks{} }, "unknown"},
		{"only a ping, accepted", func(f *Facts) { f.Webhooks = Webhooks{Sent: 1, Accepted: 1} }, "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := healthy()
			tt.spoil(&f)
			if got := judgeAt(f, drawn).state(KeyWebhooks); got != tt.want {
				t.Errorf("%s, want %s", got, tt.want)
			}
		})
	}
}

func TestWebhookAdvice(t *testing.T) {
	const unreachable = "GitHub cannot reach PullCue. Check DNS, the certificate and the route to `/github/webhook`."
	const late = "PullCue did not answer in time. Check the firewall, proxy or load balancer in front of PullCue, and PullCue's log."
	const refused = "GitHub reached PullCue's address, but PullCue did not take the webhook. Check the proxy or load balancer in front of PullCue, and PullCue's log."
	for code, want := range map[int]string{
		401: "The webhook secret that PullCue has differs from the one set in the GitHub App.",
		404: "Something in front of PullCue does not route `/github/webhook` to it.",
		500: "PullCue itself failed. The log says why.",
		0:   unreachable, 502: unreachable, 503: refused, 504: late,
		403: "", 301: "",
	} {
		f := healthy()
		failing(&f)
		f.Webhooks.FailingNewest.Code = code
		s := judgeAt(f, drawn).present[KeyWebhooks].Lines
		if want == "" {
			if len(s) != 2 || s[1] != seeGuide {
				t.Errorf("%d: %q", code, s)
			}
			continue
		}
		if len(s) != 3 || s[1] != want {
			t.Errorf("%d: %q, want %q second", code, s, want)
		}
	}
}

// A backtick in GitHub's answer does not end the code it is shown as.
func TestWebhookAnswerIsOnePieceOfCode(t *testing.T) {
	f := healthy()
	failing(&f)
	f.Webhooks.FailingNewest.Outcome = "Bad `quoted` answer"
	if s, want := judgeAt(f, drawn).present[KeyWebhooks].Lines, "GitHub got the answer `503 Bad 'quoted' answer`."; len(s) != 3 || !strings.HasSuffix(s[0], want) {
		t.Errorf("%q, want %q at the end of the first", s, want)
	}
}

func TestSocketAlert(t *testing.T) {
	lost := started.Add(time.Hour)
	tests := []struct {
		name      string
		connected bool
		since     time.Time
		now       time.Time
		want      string
	}{
		{"connected", true, lost, lost.Add(time.Hour), ""},
		{"lost for just under 10 minutes", false, lost, lost.Add(SocketDownFor - time.Second), ""},
		{"lost for 10 minutes", false, lost, lost.Add(SocketDownFor), "2026-12-17 10:00:00 UTC"},
		{"never reported, just under 10 minutes", false, time.Time{}, started.Add(SocketDownFor - time.Second), ""},
		{"never reported, 10 minutes", false, time.Time{}, started.Add(SocketDownFor), "2026-12-17 09:00:00 UTC"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, ok := SocketAlert(Copy{Name: "pullcue-0", Started: started, Connected: tt.connected, Since: tt.since}, tt.now)
			if ok != (tt.want != "") {
				t.Fatalf("ok = %v: %+v", ok, a)
			}
			if !ok {
				return
			}
			want := Alert{Key: KeySocket, Level: LevelError, Title: "A copy of PullCue is not connected to Slack", Lines: []string{
				"The copy of PullCue on pullcue-0 has not been connected to Slack since " + tt.want +
					", so `/pullcue` and the Home tab may not answer. Notifications are still sent. The log says why.", seeGuide}}
			if fmt.Sprintf("%#v", a) != fmt.Sprintf("%#v", want) {
				t.Errorf("got  %+v\nwant %+v", a, want)
			}
		})
	}
}

func TestAlertKeys(t *testing.T) {
	want := []string{"github-public", "github-credentials", "github-registration", "github-installations", "github-suspended",
		"github-ignored", "webhooks", "slack-install", "slack-workspaces", "catchup", "socket"}
	if got := AlertKeys(); !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}
