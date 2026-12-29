// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// remembered is what was done on the setup page before PullCue last started,
// for each half that this run has done nothing for. It decides a half's card
// only while none of the half's variables is set. It is never shown as
// working, because PullCue has no credentials to check it with.
type remembered struct {
	github *records.SetupGitHubApp
	// slack is the Slack App created, and check the check by hand that came
	// after it.
	slack *records.SetupSlackApp
	check *records.SetupSlackCheck
}

func (w *Wizard) remembered() remembered {
	w.mu.Lock()
	defer w.mu.Unlock()
	var r remembered
	if w.created == nil {
		r.github = w.progress.GitHubApp
	}
	if w.slackRun == nil && w.checked == nil {
		r.slack, r.check = w.progress.SlackApp, w.progress.SlackCheck
	}
	return r
}

// day is the day of a time, in UTC, such as "18 December 2026".
func day(t time.Time) string { return t.UTC().Format("2 January 2006") }

// savedOn says when secrets were marked as saved.
func savedOn(t time.Time) string { return "Its secrets were marked as saved on " + day(t) + "." }

// The lines that say why PullCue cannot say more of a half that is
// remembered.
const (
	restartedGitHub = "PullCue has restarted since, and cannot check the GitHub App until it has its secrets."
	restartedSlack  = "PullCue has restarted since, and cannot check the Slack App until it has its secrets."
)

// rememberedGitHubCard is the GitHub half's card for an app created before
// PullCue last started. unchecked says that later an app was installed, or
// one was registered by hand, that PullCue cannot check.
func rememberedGitHubCard(web string, app *records.SetupGitHubApp, unchecked bool) card {
	page := appPage(web, app.Slug)
	name := appName(app.Name, app.Slug)
	k := card{Title: "GitHub App", Look: "unchecked", Label: "Created here on " + day(app.CreatedAt),
		App: &link{URL: page, Text: name, Away: true}, LeftLink: &howToStore, StartAgain: GitHubPath}
	switch {
	case app.SavedAt.IsZero():
		k.Look, k.Label = "progress", "Created, secrets not saved"
		k.Kept = []string{name + " was created here on " + day(app.CreatedAt) +
			". PullCue restarted before its secrets were marked as saved, and no longer has them."}
		k.Left, k.LeftLink = "if you have the block, add it to PullCue and restart it. If you do not,", &link{URL: HelpPath + "#not-saved", Text: "see what to do"}
	case len(app.Installs) > 0:
		k.Installs = rememberedInstalls(web, app)
		k.Kept = []string{savedOn(app.SavedAt), restartedGitHub}
		k.Left = "get the block from whoever saved it, add it to PullCue, then restart it."
	default:
		k.Note = "PullCue did not see it installed before it restarted."
		k.NoteLink = &link{URL: page + "/installations/new", Text: "Install it on GitHub", Away: true}
		k.Kept = []string{savedOn(app.SavedAt), restartedGitHub}
		k.Left = "install it on GitHub if you have not, then get the block from whoever saved it, add it to PullCue and restart PullCue."
	}
	if unchecked {
		k.Kept = append(k.Kept, "Later, a GitHub App was installed, or one was registered by hand. PullCue cannot check that one until it has its secrets.")
	}
	return k
}

// appPage is an app's own page on GitHub.
func appPage(web, slug string) string {
	return strings.TrimRight(web, "/") + "/apps/" + url.PathEscape(slug)
}

// rememberedInstalls says what each installation covered when PullCue last
// checked, such as "Installed on https://github.com/example-org with 3
// repositories available, when PullCue last checked on 18 December 2026."
func rememberedInstalls(web string, app *records.SetupGitHubApp) []installLine {
	lines := make([]installLine, 0, len(app.Installs))
	for _, in := range app.Installs {
		rest := ""
		switch {
		case in.Suspended:
			rest = ", suspended"
		case in.Repositories != nil:
			rest = " with " + repositoriesAvailable(*in.Repositories)
		}
		lines = append(lines, installLine{Account: accountLink(web, in.Login), Rest: rest + ", when PullCue last checked on " + day(app.CheckedAt) + "."})
	}
	return lines
}

// pageByHand leads to the page that the two cards below name.
var pageByHand = link{URL: SlackManualPath, Text: "Open that page"}

// rememberedSlackCard is the Slack half's card for a Slack App created before
// PullCue last started, whose name is pill.
func rememberedSlackCard(app *records.SetupSlackApp, pill *link) card {
	k := card{Title: "Slack App", App: pill, StartAgain: SlackPath}
	if app.InstalledAt.IsZero() {
		k.Look, k.Label = "progress", "In progress"
		k.Kept = []string{"Created here on " + day(app.CreatedAt) +
			". PullCue restarted before it was installed, and no longer has what it needs to install it."}
		k.Left, k.LeftLink = "install it from its settings on Slack, under Install App (for an Enterprise Grid organisation, with Install to organization), then paste its two tokens into the page for a Slack App made by hand.", &pageByHand
		return k
	}
	if app.Connection != nil {
		k.Connected = rememberedConnection(*app.Connection)
	}
	if app.SavedAt.IsZero() {
		k.Look, k.Label = "progress", "Installed, secrets not saved"
		k.Kept = []string{"Installed on " + day(app.InstalledAt) +
			". PullCue restarted before its secrets were marked as saved, and no longer has them."}
		k.Left, k.LeftLink = "copy both tokens from the Slack App's settings, check them on the page for a Slack App made by hand, then add them to PullCue and restart it.", &pageByHand
		return k
	}
	k.Look = "unchecked"
	k.Kept = []string{savedOn(app.SavedAt)}
	k.Left, k.LeftLink = "delete the configuration token on Slack if you have not, then get the block from whoever saved it, add it to PullCue and restart it.", &howToStore
	switch app.TokenCheck {
	case records.SetupTokensPassed:
		k.Label = "Created and installed on " + day(app.InstalledAt)
		k.Kept = append(k.Kept, restartedSlack)
	case records.SetupTokensProblem:
		k.Label = "Installed, check not passed"
		k.Note, k.NoteLink = "The check of its tokens did not pass before PullCue restarted.", &checkByHand
	default:
		k.Label = "Installed, not checked"
		k.Note, k.NoteLink = "Its tokens were not checked before PullCue restarted.", &checkByHand
	}
	return k
}

// rememberedCheckCard is the Slack half's card for a check of two tokens typed
// in by hand that passed before PullCue last started.
func rememberedCheckCard(c *records.SetupSlackCheck) card {
	k := card{Title: "Slack App", Look: "unchecked", Label: "Checked on " + day(c.PassedAt),
		Connected: rememberedConnection(c.Connection), LeftLink: &howToStore, StartAgain: SlackPath}
	if c.SavedAt.IsZero() {
		k.Kept = []string{"Its secrets were not marked as saved. If they are lost, copy both tokens from the Slack App's settings again.", restartedSlack}
		k.Left = "add the Slack App's secrets to PullCue, then restart it."
		return k
	}
	k.Kept = []string{savedOn(c.SavedAt), restartedSlack}
	k.Left = "get the block from whoever saved it, add it to PullCue, then restart it."
	return k
}

// rememberedConnection is where a bot connected, as a card shows it.
func rememberedConnection(c records.SetupConnection) *connection {
	conn := &connection{Workspace: c.Name, Kind: kindWorkspace}
	if c.Organization {
		conn.Kind = kindOrganization
	}
	if c.Bot != "" {
		conn.Bot = &link{Text: c.Bot}
	}
	return conn
}

// otherApp is an app created on the setup page before PullCue last started,
// when the variables are those of another one. Kind is what it is, On the day
// it was created, and Service where it can be deleted.
type otherApp struct {
	Kind    string
	On      string
	App     link
	Service string
}

// otherGitHubApp is the app remembered, if the check c of the variables was
// of another one and GitHub answered it. GitHub may have accepted the
// credentials, refused them, or said that it knows no such app.
func otherGitHubApp(web string, c *githubapp.AppCheck, app *records.SetupGitHubApp) *otherApp {
	if c == nil || !c.Accepted() && !c.Refused() || app == nil || app.Deleted || c.AppID == app.ID {
		return nil
	}
	return &otherApp{Kind: "GitHub App", On: day(app.CreatedAt), Service: "GitHub",
		App: link{URL: appPage(web, app.Slug), Text: appName(app.Name, app.Slug), Away: true}}
}

// otherSlackApp is the Slack App remembered, whose name is pill, if the check
// c of the variables found which Slack App they belong to and it is another
// one.
func otherSlackApp(c *slackapp.Check, app *records.SetupSlackApp, pill *link) *otherApp {
	if c == nil || c.AppID == "" || app == nil || c.AppID == app.ID {
		return nil
	}
	return &otherApp{Kind: "Slack App", On: day(app.CreatedAt), Service: "Slack", App: *pill}
}

// rememberedSettings is the settings page on GitHub of an app created before
// PullCue last started, or "" if PullCue cannot tell where it is. The address
// depends on whether its owner is an organisation, which PullCue asks GitHub
// of the account that PULLCUE_GITHUB_OWNER names, if ask is set and GitHub has
// not said yet. The caller bounds ctx.
func (w *Wizard) rememberedSettings(ctx context.Context, app *records.SetupGitHubApp, ask bool) string {
	if !strings.EqualFold(app.Owner, w.d.Owner) {
		return ""
	}
	if ask {
		w.ownerAccount(ctx)
	}
	owner := w.knownOwner()
	if owner == nil {
		return ""
	}
	return owner.AppSettingsURL(w.d.GitHubWeb, app.Slug)
}
