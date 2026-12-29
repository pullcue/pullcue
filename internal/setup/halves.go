// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// halfView is what the configuration and its check say of one half: its
// state, the reasons it is wrong, and what the check found.
type halfView struct {
	HalfState
	Found []string
}

// configured gives the state of a half from its variables alone: not set
// up, wrong because some are missing or unusable, or ok to be checked.
func configured(h Half) (halfView, bool) {
	var v halfView
	if h.notSetUp() {
		v.State = NotSetUp
		return v, false
	}
	if len(h.Missing) > 0 {
		v.Reasons = append(v.Reasons, "These variables are not set: "+strings.Join(h.Missing, ", ")+". Add them to PullCue, then restart it.")
	}
	v.Reasons = append(v.Reasons, h.Invalid...)
	if len(v.Reasons) > 0 {
		v.State = Wrong
		return v, false
	}
	return v, true
}

// githubAgain reports whether a GitHub check is worth making again: GitHub
// could not be reached, or did not answer a part of it, or the app is
// public or has more permissions than PullCue needs, which its owner is told to
// change.
func githubAgain(c githubapp.AppCheck) bool {
	return (c.Err != nil && !c.Refused()) || c.InstallationsErr != nil || c.PublicErr != nil || c.Public || len(c.Excess) > 0
}

// slackUnreached reports whether a Slack check could not reach Slack for
// either token.
func slackUnreached(c slackapp.Check) bool {
	return (c.Bot.Err != nil && !c.Bot.Refused) || (c.App.Err != nil && !c.App.Refused)
}

// githubView gives the GitHub half's state from its variables and its last
// check. What a working half's check found is drawn from the check itself.
func githubView(h Half, c *githubapp.AppCheck) halfView {
	v, ok := configured(h)
	if !ok {
		return v
	}
	v.State = Wrong
	switch {
	case c == nil:
		v.Reasons = []string{"The GitHub App has not been checked yet."}
		return v
	case c.NoSuchApp():
		v.Reasons = []string{"No GitHub App has this App ID. The ID is mistyped, or the GitHub App has been deleted. Replace the ID in PullCue's secrets with the App ID shown on the GitHub App's settings page, then restart PullCue."}
		return v
	case c.Refused():
		v.Reasons = []string{"GitHub refused the App ID and private key. They do not belong to the same GitHub App, or the key has been deleted in GitHub. Add the right pair to PullCue, or generate a new key and add that, then restart PullCue."}
		return v
	case c.Err != nil:
		v.Reasons = []string{fmt.Sprintf("PullCue could not check the GitHub App with GitHub: %v. This page asks again when it is reloaded.", c.Err)}
		return v
	}
	for _, d := range c.Differences {
		v.Reasons = append(v.Reasons, sentence(d))
	}
	if c.InstallationsErr != nil {
		v.Reasons = append(v.Reasons, fmt.Sprintf("GitHub could not list the GitHub App's installations: %v. This page asks again when it is reloaded.", c.InstallationsErr))
	}
	if len(v.Reasons) > 0 {
		v.Found = []string{fmt.Sprintf("GitHub accepted the credentials of the GitHub App %s, owned by %s.", appName(c.Registration.Name, c.Registration.Slug), c.Registration.Owner.Login)}
		return v
	}
	v.State = Working
	return v
}

// appName names an app by its name, or its slug if it has none.
func appName(name, slug string) string {
	if name != "" {
		return name
	}
	return slug
}

// accountLink links to an account's page on GitHub, with the address written
// out, such as "https://github.com/example-org".
func accountLink(web, login string) link {
	u := strings.TrimRight(web, "/") + "/" + url.PathEscape(login)
	return link{URL: u, Text: u, Away: true}
}

// installLine is what one installation covers: "Installed on", the
// account's page on GitHub, and the rest of the sentence.
type installLine struct {
	Account link
	Rest    string
}

// installLines says what each installation covers, such as "Installed on
// https://github.com/example-org with 12 repositories available."
func installLines(web string, insts []githubapp.InstallationCheck) []installLine {
	lines := make([]installLine, 0, len(insts))
	for _, inst := range insts {
		l := installLine{Account: accountLink(web, inst.Account.Login)}
		switch {
		case inst.Suspended():
			l.Rest = ", suspended. Unsuspend it in GitHub, in the organisation's settings under GitHub Apps."
		case inst.RepositoriesErr != nil:
			l.Rest = fmt.Sprintf(". Its repositories could not be counted: %v.", inst.RepositoriesErr)
		default:
			l.Rest = " with " + repositoriesAvailable(inst.Repositories) + "."
		}
		lines = append(lines, l)
	}
	return lines
}

// repositoriesAvailable counts repositories, such as "12 repositories
// available".
func repositoriesAvailable(n int) string {
	if n == 1 {
		return "1 repository available"
	}
	return thousands(n) + " repositories available"
}

// policyHostRE matches a host, with or without a port, that a content
// security policy can name. It lets through nothing that could end the
// source or the directive it is written in, such as a space or a semicolon.
var policyHostRE = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]+)?$`)

// generatedIcon is the address of the icon GitHub generates for an app,
// which it serves whether or not the app has a logo, and the origin it is
// loaded from, for the page's content security policy. Both are "" when the
// app's slug is not known, or when the policy could not name GitHub's host.
func generatedIcon(web, slug string) (icon, origin string) {
	u, err := url.Parse(web)
	if err != nil || slug == "" || (u.Scheme != "https" && u.Scheme != "http") || !policyHostRE.MatchString(u.Host) {
		return "", ""
	}
	origin = u.Scheme + "://" + u.Host
	return strings.TrimRight(web, "/") + "/identicons/app/app/" + url.PathEscape(slug), origin
}

// slackView gives the Slack half's state from its variables and its last
// check. What a working half's check found is drawn from the check itself.
func slackView(h Half, c *slackapp.Check) halfView {
	v, ok := configured(h)
	if !ok {
		return v
	}
	v.State = Wrong
	if c == nil {
		v.Reasons = []string{"The Slack tokens have not been checked yet."}
		return v
	}
	v.Reasons = append(v.Reasons, tokenReasons("app-level token", c.App)...)
	v.Reasons = append(v.Reasons, tokenReasons("bot token", c.Bot)...)
	if len(v.Reasons) == 0 {
		v.Reasons = c.Problems()
	}
	if len(v.Reasons) == 0 {
		v.State = Working
		return v
	}
	if c.Bot.Accepted() {
		v.Found = []string{connectedLine(*c)}
	}
	return v
}

// tokenReasons says why Slack did not accept a token, if it did not.
func tokenReasons(name string, t slackapp.TokenCheck) []string {
	switch {
	case t.Accepted():
		return nil
	case t.Refused:
		return []string{t.Reason}
	case t.Err != nil:
		return []string{fmt.Sprintf("Slack could not be asked about the %s: %v. This page asks again when it is reloaded.", name, t.Err)}
	default:
		return []string{fmt.Sprintf("The %s was not checked.", name)}
	}
}

// connection is where the bot token connects and as which bot: the
// workspace or organisation Slack named, and the bot's name, which a page
// shows as a pill. It holds nothing of either token, so it is what the
// wizard keeps of a check that passed.
type connection struct {
	// Workspace is the workspace's or organisation's name, or "" when Slack
	// did not give one, and Kind says which of the two it is, in the words
	// below.
	Workspace string
	Kind      string
	Bot       *link
}

// IsOrganization reports whether the bot connects to a whole Enterprise Grid
// organisation.
func (c connection) IsOrganization() bool { return c.Kind == kindOrganization }

// The two kinds a connection can be of.
const (
	kindWorkspace    = "workspace"
	kindOrganization = "organisation"
)

// connectedTo says where the bot token connects.
func connectedTo(c slackapp.Check) connection {
	conn := connection{Workspace: c.Workspace, Kind: kindWorkspace}
	if c.Install.OrgLevel {
		conn.Kind = kindOrganization
	}
	if c.BotName != "" {
		conn.Bot = &link{Text: c.BotName}
	}
	return conn
}

// Where says where the bot token connects, such as "Connected to the
// Example workspace".
func (c connection) Where() string {
	if c.Workspace == "" {
		return "Connected to Slack"
	}
	return "Connected to the " + c.Workspace + " " + c.Kind
}

// connectedLine says where the bot token connects, as one sentence, such
// as "Connected to the Example workspace as PullCue."
func connectedLine(c slackapp.Check) string {
	conn := connectedTo(c)
	if conn.Bot == nil {
		return conn.Where() + "."
	}
	return conn.Where() + " as " + conn.Bot.Text + "."
}

// card is a half as the setup home shows it, in the order the card draws
// it.
type card struct {
	Title string
	// Look is how the card marks its state: "empty", "progress",
	// "unchecked", "done" or "wrong". Label names the state.
	Look  string
	Label string
	// Line says what the half is, while none of its variables is set.
	// Deleted takes its place when the app created here was deleted on
	// GitHub: it is that app's name.
	Line    string
	Deleted string
	// App is the app's name. Connected says where the Slack bot connects.
	App       *link
	Connected *connection
	Installs  []installLine
	Reasons   []string
	Found     []string
	// Other is an app created here, when the variables are of another one.
	Other *otherApp
	// Elsewhere says that the app is installed on accounts other than its
	// owner's.
	Elsewhere *elsewhere
	// Earlier are the GitHub Apps created here before the current one that may
	// still exist.
	Earlier []earlierApp
	// Note says in a line what a check lacks, and NoteLink is a link after
	// it.
	Note     string
	NoteLink *link
	// Kept is what else was done, mostly of a half set up before PullCue last
	// started.
	Kept []string
	// Left is what is left of the half's steps, and LeftLink a link after
	// it.
	Left     string
	LeftLink *link
	// Stored are the reasons the stored variables are wrong, for a half
	// that was also set up in this run.
	Stored []string
	// Button leads on: to set the half up, continue it, or start again.
	// StartAgain is the small link that starts a finished half again.
	Button     *link
	StartAgain string
}

// publicWarning is the warning that the app a check was about is public, or
// nil. last is the one before the check, which stands when GitHub could not
// be reached or did not say whether the app is public. It does not stand
// when GitHub refused the credentials: nothing would ask again.
func publicWarning(web string, c githubapp.AppCheck, last *githubapp.PublicWarning) *githubapp.PublicWarning {
	switch {
	case c.Refused():
		return nil
	case c.Err != nil || c.PublicErr != nil:
		return last
	case !c.Public:
		return nil
	}
	p := c.Registration.PublicWarning(web)
	return &p
}

// publicWarnings are the warnings that an app PullCue knows is public: run,
// the one created in this run, and the one the stored variables name.
func (w *Wizard) publicWarnings(run *createdApp) []githubapp.PublicWarning {
	var ws []githubapp.PublicWarning
	if run != nil && !run.deleted && run.public != nil {
		ws = append(ws, *run.public)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.public != nil {
		ws = append(ws, *w.public)
	}
	return ws
}

// githubCard is the GitHub half's card: the app created in this run, if
// there is one that has not been deleted on GitHub, or else what the stored
// variables' check found, or else what is remembered: app, the one created
// before PullCue last started, and unchecked, that there is one that PullCue
// cannot check. That one is a line on the card of an app PullCue knows of.
func githubCard(web, owner string, v halfView, c *githubapp.AppCheck, run *createdApp, app *records.SetupGitHubApp, unchecked bool) card {
	k := card{Title: "GitHub App"}
	if run != nil && !run.deleted {
		k.App = runApp(run)
		k.Installs = installLines(web, run.found)
		k.Elsewhere = elsewhereFor(web, run.app.Owner, run.app.Slug, run.ignored)
		if v.State == Wrong {
			k.Stored = v.Reasons
		}
		if unchecked {
			k.Kept = []string{"A GitHub App was registered by hand after this one was created. PullCue cannot check that one until it has its secrets."}
		}
		switch {
		case run.saved && run.installed:
			k.Look, k.Label = "done", "Created and installed"
			k.Left, k.LeftLink = "add the GitHub App's secrets to PullCue, then restart it.", &howToStore
			k.StartAgain = GitHubPath
			return k
		case run.saved && run.expired:
			// The install check went with the key, so an installation made
			// since cannot be seen.
			k.Look, k.Label = "done", "Created"
			k.Left, k.LeftLink = "install it on GitHub if you have not, then add its secrets to PullCue and restart PullCue.", &howToStore
			k.StartAgain = GitHubPath
			return k
		}
		k.Look, k.Label = "progress", "In progress"
		switch {
		case !run.saved && run.expired:
			k.Left = "the hour to save its secrets has passed."
		case !run.saved && !run.installed:
			k.Left = "save its secrets, then install it."
		case !run.saved:
			k.Left = "save its secrets."
		default:
			k.Left = "install it."
		}
		k.Button = &link{URL: continuePath(run), Text: "Continue"}
		return k
	}
	switch v.State {
	case NotSetUp:
		if app != nil && !app.Deleted {
			return rememberedGitHubCard(web, app, unchecked)
		}
		if unchecked {
			k.Look, k.Label = "unchecked", "Created, not checked"
			k.Line = "PullCue cannot check the GitHub App until it has its secrets and has restarted."
			k.Left, k.LeftLink = "install the GitHub App on GitHub and save its secrets, if you have not. Then add the secrets to PullCue and restart it.", &howToStore
			k.StartAgain = GitHubPath
			return k
		}
		k.Look, k.Label = "empty", "Not set up"
		switch {
		case run != nil:
			k.Deleted = appName(run.app.Name, run.app.Slug)
		case app != nil:
			k.Deleted = appName(app.Name, app.Slug)
		default:
			k.Line = "Create the GitHub App here, then install it."
		}
		k.Button = &link{URL: GitHubPath, Text: "Set up the GitHub App"}
	case Working:
		k.Look, k.Label = "done", "Working"
		r := c.Registration
		k.App = &link{Text: appName(r.Name, r.Slug), Away: true}
		if r.Slug != "" {
			k.App.URL = appPage(web, r.Slug)
		}
		k.Installs = installLines(web, c.Installations)
		switch {
		case len(c.Installations) > 0:
		case len(c.Ignored) > 0:
			k.Found = append(k.Found, "The GitHub App is not installed on the account that owns it yet.")
		default:
			k.Found = append(k.Found, "The GitHub App is not installed anywhere yet.")
		}
		if r.Owner.Login != "" && owner != "" && !strings.EqualFold(r.Owner.Login, owner) {
			k.Found = append(k.Found, fmt.Sprintf("PULLCUE_GITHUB_OWNER names %s, but the GitHub App belongs to %s. PullCue serves %s.", owner, r.Owner.Login, r.Owner.Login))
		}
		k.Elsewhere = elsewhereFor(web, r.Owner, r.Slug, c.Ignored)
		k.Found = append(k.Found, "The client secret and the webhook secret are proven later, by the first account link and the first webhook.")
		k.Other = otherGitHubApp(web, c, app)
		k.StartAgain = GitHubPath
	default:
		k.Look, k.Label = "wrong", "Wrong"
		k.Reasons, k.Found = v.Reasons, v.Found
		k.Other = otherGitHubApp(web, c, app)
		k.Button = &link{URL: GitHubPath, Text: "Start again"}
	}
	if c != nil {
		k.Found = append(k.Found, c.Registration.ExcessWarning(web, c.Excess)...)
	}
	return k
}

// Two lines of the Slack card: what is left once a Slack App was created from
// a configuration token, and why its tokens were not checked.
const (
	leftWithToken   = "delete the configuration token on Slack if you have not, then add the Slack App's secrets to PullCue and restart it."
	slackNotReached = "Slack could not be reached to check its tokens."
)

// checkByHand leads to where the tokens of a Slack App can be checked.
var checkByHand = link{URL: SlackManualPath, Text: "Check them on the page for a Slack App made by hand"}

// slackCard is the Slack half's card: a check of two tokens that passed in
// this run, or else the Slack App created in it, or else what the stored
// variables' check found, or else what is remembered from before PullCue last
// started, in the same order. A check gives way to a Slack App created or
// installed after it, so the later of the two decides. checkSaved says the
// block of the check in this run was marked as saved. pill is the name of the
// Slack App that run holds, or that is remembered. One whose tokens did not
// pass their check, or were not checked, is never shown as done.
func slackCard(v halfView, c *slackapp.Check, checked *connection, checkSaved bool, run *slackRun, before remembered, pill *link) card {
	k := card{Title: "Slack App"}
	if v.State == Wrong && (checked != nil || run != nil) {
		k.Stored = v.Reasons
	}
	switch {
	case checked != nil:
		k.Look, k.Label = "done", "Checked"
		k.Connected = checked
		if checkSaved {
			k.Kept = []string{"Its secrets were marked as saved."}
		}
		k.Left, k.LeftLink = "add the Slack App's secrets to PullCue, then restart it.", &howToStore
		if run != nil {
			k.Left = leftWithToken
		}
		k.StartAgain = SlackPath
		return k
	case run != nil && run.saved:
		k.Look, k.Label = "done", "Created and installed"
		k.App, k.Connected = pill, run.connected
		switch {
		case run.trouble == nil:
		case run.trouble.Found:
			k.Look, k.Label = "unchecked", "Installed, check not passed"
			k.Reasons = run.trouble.Reasons
		default:
			k.Look, k.Label = "unchecked", "Installed, not checked"
			k.Note = slackNotReached
			k.NoteLink = &checkByHand
		}
		k.Left, k.LeftLink = leftWithToken, &howToStore
		k.StartAgain = SlackPath
		return k
	case run != nil:
		k.Look, k.Label = "progress", "In progress"
		k.App, k.Connected = pill, run.connected
		if run.trouble != nil {
			k.Note = slackNotReached
			if run.trouble.Found {
				k.Note = "The check of its tokens did not pass."
			}
		}
		switch {
		case run.installed && run.expired:
			k.Left = "the hour to save its secrets has passed."
		case run.installed:
			k.Left = "save its secrets."
		case run.expired:
			k.Left = "the hour to install it has passed."
		default:
			k.Left = "install it."
		}
		k.Button = &link{URL: slackContinuePath(run), Text: "Continue"}
		return k
	}
	switch v.State {
	case NotSetUp:
		switch {
		case before.check != nil:
			return rememberedCheckCard(before.check)
		case before.slack != nil:
			return rememberedSlackCard(before.slack, pill)
		}
		k.Look, k.Label = "empty", "Not set up"
		k.Line = "Create the Slack App here, then install it."
		k.Button = &link{URL: SlackPath, Text: "Set up the Slack App"}
	case Working:
		k.Look, k.Label = "done", "Working"
		conn := connectedTo(*c)
		k.Connected = &conn
		k.Other = otherSlackApp(c, before.slack, pill)
		k.StartAgain = SlackPath
	default:
		k.Look, k.Label = "wrong", "Wrong"
		k.Reasons, k.Found = v.Reasons, v.Found
		k.Other = otherSlackApp(c, before.slack, pill)
		k.Button = &link{URL: SlackPath, Text: "Start again"}
	}
	return k
}
