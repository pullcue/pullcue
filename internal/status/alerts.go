// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package status

import (
	"fmt"
	"slices"
	"time"
)

// Level is how bad a problem is: an error stops PullCue working for
// everyone, or makes it unsafe, and a warning stops part of it, or soon
// will. It is written as it is shown.
type Level string

// The levels.
const (
	LevelError   Level = "Error"
	LevelWarning Level = "Warning"
)

// The keys of the problems, each naming one kind.
const (
	KeyGitHubPublic        = "github-public"
	KeyGitHubCredentials   = "github-credentials"
	KeyGitHubRegistration  = "github-registration"
	KeyGitHubInstallations = "github-installations"
	KeyGitHubSuspended     = "github-suspended"
	KeyGitHubIgnored       = "github-ignored"
	KeyWebhooks            = "webhooks"
	KeySlackInstall        = "slack-install"
	KeySlackWorkspaces     = "slack-workspaces"
	KeyCatchUp             = "catchup"
	KeySocket              = "socket"
)

const (
	// RoundEvery is how often PullCue asks GitHub what changed.
	RoundEvery = 5 * time.Minute
	// RoundsStale is how long it may fail to finish that for an account, and how long it
	// may fail at a pull request, before that is a problem. GitHub limits the calls of
	// each hour. An account that uses them all up waits for the rest of the hour and then
	// for its next round. With an hour here, that would raise an alert and end it again
	// every hour.
	RoundsStale = 75 * time.Minute
	// SocketDownFor is how long a copy's socket must have been without a
	// connection before that is a problem.
	SocketDownFor = 10 * time.Minute

	// UsualWait is how long most problems must last, so that one that comes
	// and goes is not told of.
	UsualWait = 7*time.Minute + 30*time.Second
	// WebhooksWait is how long webhooks must be failing. It is longer than the
	// 15 minutes between two requests to GitHub to send the newest webhook again, so
	// that one that failed for another reason has been sent once more by then.
	WebhooksWait = 17*time.Minute + 30*time.Second
)

// seeGuide is the last line of an alert that does not name the page itself.
const seeGuide = "See https://pullcue.dev/docs/installation/troubleshooting/."

// linesShown is how many installations or accounts an alert has a line for.
const linesShown = 10

// Alert is a problem that whoever runs PullCue should be told of.
type Alert struct {
	Key   string
	Level Level
	Title string
	// Lines say what is wrong and what to do. Text between backticks is to
	// be shown as code, and a web address as a link.
	Lines []string
	// Wait is how long the problem must last before it is worth telling.
	// It is zero for one that is urgent, or that has been timed already,
	// from the times in the facts.
	Wait time.Duration
}

// moment is what the deployment's problems are judged from: the facts, when
// this copy started, and the time now.
type moment struct {
	Facts
	started, now time.Time
}

// kind is one kind of problem.
type kind struct {
	key   string
	level Level
	title string
	wait  time.Duration
	// judge returns the alert's lines for a problem that is present, and none
	// if it is absent. known is false when the facts do not say which.
	judge func(m moment) (lines []string, known bool)
}

// kinds are the deployment's problems, in the order the documents list them.
// socketKind, which is each copy's own, comes after them.
var kinds = []kind{
	{KeyGitHubPublic, LevelError, "The GitHub App is public", 0, judgePublic},
	{KeyGitHubCredentials, LevelError, "GitHub refuses the GitHub App's credentials", UsualWait, judgeCredentials},
	{KeyGitHubRegistration, LevelWarning, "The GitHub App lacks something this release needs", UsualWait, judgeRegistration},
	{KeyGitHubInstallations, LevelError, "The GitHub App is not installed", UsualWait, judgeInstallations},
	{KeyGitHubSuspended, LevelWarning, "An installation of the GitHub App is suspended", UsualWait, judgeSuspended},
	{KeyGitHubIgnored, LevelWarning, "PullCue could not uninstall itself from another account", UsualWait, judgeIgnored},
	{KeyWebhooks, LevelError, "Webhooks are failing", WebhooksWait, judgeWebhooks},
	{KeySlackInstall, LevelWarning, "The Slack App is not set up as this release needs", UsualWait, judgeSlackInstall},
	{KeySlackWorkspaces, LevelError, "The Slack App has been added to no workspace", UsualWait, judgeSlackWorkspaces},
	{KeyCatchUp, LevelWarning, "PullCue cannot ask GitHub what changed", 0, judgeRounds},
}

// socketKind is the problem SocketAlert judges.
var socketKind = kind{key: KeySocket, level: LevelError, title: "A copy of PullCue is not connected to Slack"}

// alert is the alert for a problem of this kind with the lines.
func (k kind) alert(lines []string) Alert {
	if k.key != KeyGitHubPublic {
		// Clipped, so that a slice of the facts is copied, not written to.
		lines = append(slices.Clip(lines), seeGuide)
	}
	return Alert{Key: k.key, Level: k.level, Title: k.title, Lines: lines, Wait: k.wait}
}

// AlertKeys lists the key of every problem there is.
func AlertKeys() []string {
	keys := make([]string, 0, len(kinds)+1)
	for _, k := range kinds {
		keys = append(keys, k.key)
	}
	return append(keys, socketKind.key)
}

// Alerts judges the facts about the deployment. present are the problems
// there are now, and unknown the keys of those the facts do not settle, such
// as when they could not be read. Every other key is absent, except the
// socket's, which is SocketAlert's. started is when this copy started.
func Alerts(f Facts, started, now time.Time) (present []Alert, unknown []string) {
	m := moment{Facts: f, started: started, now: now}
	for _, k := range kinds {
		lines, known := k.judge(m)
		switch {
		case !known:
			unknown = append(unknown, k.key)
		case len(lines) > 0:
			present = append(present, k.alert(lines))
		}
	}
	return present, unknown
}

// SocketAlert judges this copy's socket. ok is false when there is no
// problem: the socket is connected, or has been without a connection for
// less than SocketDownFor, counted from the copy's start if it has never
// reported.
func SocketAlert(c Copy, now time.Time) (alert Alert, ok bool) {
	since := c.Since
	if since.IsZero() {
		since = c.Started
	}
	if c.Connected || now.Sub(since) < SocketDownFor {
		return Alert{}, false
	}
	return socketKind.alert([]string{fmt.Sprintf("The copy of PullCue on %s has not been connected to Slack since %s, %s",
		c.Name, at(since), notAnswering)}), true
}

func judgePublic(m moment) ([]string, bool) {
	return m.App.Public, m.App.Err == nil && m.App.PublicErr == nil
}

func judgeCredentials(m moment) ([]string, bool) {
	if !m.App.Refused {
		return nil, m.App.Err == nil
	}
	why := "The private key PullCue has is not the GitHub App's."
	if m.App.NoSuchApp {
		why = "GitHub knows no GitHub App with the app ID PullCue has. It was deleted, or the ID is wrong."
	}
	return []string{why, "PullCue can read nothing from GitHub until this is put right, so it sends no notifications."}, true
}

func judgeRegistration(m moment) ([]string, bool) {
	if m.App.Err != nil || len(m.App.Differences) == 0 {
		return nil, m.App.Err == nil
	}
	var s []string
	for _, d := range m.App.Differences {
		s = append(s, sentence(d))
	}
	return append(s, "An owner of the account approves a new permission in the GitHub App's settings."), true
}

func judgeInstallations(m moment) ([]string, bool) {
	return some(notInstalled(m.Installations)), m.Installations.Err == nil
}

func judgeSuspended(m moment) ([]string, bool) {
	var s []string
	for _, i := range m.Installations.List {
		if i.Suspended {
			s = append(s, suspended(m.Installations.place(i)))
		}
	}
	return shortened(s), m.Installations.Err == nil
}

func judgeIgnored(m moment) ([]string, bool) {
	return some(ignored(m.Installations)), m.Installations.Err == nil
}

// judgeWebhooks finds a problem when webhooks are failing and the failures
// are lasting (see Webhooks.Lasting). Those of webhooks that GitHub has not sent
// again yet, such as those made while PullCue was stopped, settle nothing: they neither
// raise an alert nor end one. Nor do those from before PullCue's first start, which setup
// mode refused. Nor does a log with no failure and nothing accepted either. GitHub drops
// each attempt after 3 days, so on a quiet deployment that is how a lasting failure comes
// to look.
func judgeWebhooks(m moment) ([]string, bool) {
	w := m.Webhooks
	if w.Err != nil {
		return nil, false
	}
	if w.Failing == 0 {
		return nil, w.Proven
	}
	if !w.Lasting {
		return nil, false
	}
	d := w.FailingNewest
	if w.refusedInSetup(d, m.FirstStart) {
		return nil, false
	}
	first := fmt.Sprintf("PullCue has not accepted GitHub's last %d webhooks, the first of them at %s. %s", w.Failing, at(w.FailingSince), latestFailed(d))
	if w.Failing == 1 {
		first = fmt.Sprintf("PullCue did not accept GitHub's last webhook, %s at %s. %s", code(event(d)), at(d.At), gotAnswer(d))
	}
	return append([]string{first}, some(webhookAdvice(d.Code))...), true
}

// webhookAdvice says what is likely wrong when GitHub got the status code
// for a webhook, or "" if the code does not tell.
func webhookAdvice(code int) string {
	switch code {
	case 401:
		return "The webhook secret that PullCue has differs from the one set in the GitHub App."
	case 404:
		return "Something in front of PullCue does not route `/github/webhook` to it."
	case 500:
		return "PullCue itself failed. The log says why."
	case 504:
		return "PullCue did not answer in time. Check the firewall, proxy or load balancer in front of PullCue, and PullCue's log."
	case 503:
		return "GitHub reached PullCue's address, but PullCue did not take the webhook. Check the proxy or load balancer in front of PullCue, and PullCue's log."
	case 0, 502:
		// GitHub also gives 502 when it could not connect at all.
		return "GitHub cannot reach PullCue. Check DNS, the certificate and the route to `/github/webhook`."
	}
	return ""
}

func judgeSlackInstall(m moment) ([]string, bool) {
	return m.Slack.Problems, m.Slack.Err == nil
}

func judgeSlackWorkspaces(m moment) ([]string, bool) {
	return some(noWorkspace(m.Slack)), m.Slack.Err == nil && m.Slack.WorkspacesErr == nil
}

// judgeRounds finds a problem when PullCue has not finished asking GitHub about an account
// for too long, or has failed for too long at a pull request there. A problem at one
// account stands whether or not the others are known, but there is no problem only if none
// has one. A copy that has just started may not know, and an alert is not over because
// PullCue was restarted: see stale.
func judgeRounds(m moment) ([]string, bool) {
	if m.Rounds.Err != nil {
		return nil, false
	}
	var lines []string
	known := true
	add := func(problem string, sure bool) {
		lines, known = append(lines, some(problem)...), known && sure
	}
	add(unlisted(m.Rounds, m.started, m.now))
	for _, a := range m.Rounds.Accounts {
		add(unasked(a, m.started, m.now))
		add(stuck(a, m.started, m.now))
	}
	if len(lines) == 0 {
		return nil, known
	}
	return append(shortened(lines), "Until this works again, people may not be told of a change whose webhook PullCue missed. PullCue keeps trying, and the log says what fails."), true
}

// shortened gives the first of an alert's lines, and says how many more there are.
func shortened(lines []string) []string {
	if more := len(lines) - linesShown; more > 0 {
		return append(lines[:linesShown], fmt.Sprintf("And %d more.", more))
	}
	return lines
}

// some is a list of the sentence, or of nothing if it is empty.
func some(sentence string) []string {
	if sentence == "" {
		return nil
	}
	return []string{sentence}
}
