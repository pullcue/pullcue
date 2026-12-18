package setup

import (
	"fmt"
	"strings"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// halfView is what the page shows of one half: its state, the reasons it is
// wrong, and what its check found.
type halfView struct {
	Name string
	HalfState
	Found []string
	// GitHub is the GitHub half's steps, shown while it is not working.
	GitHub *githubSteps
	// SlackForm shows the form that checks the two Slack tokens, while the
	// Slack half is not working.
	SlackForm bool
}

// Label is the state as the page writes it.
func (v halfView) Label() string {
	switch v.State {
	case Working:
		return "Working"
	case Wrong:
		return "Wrong"
	default:
		return "Not set up"
	}
}

// configured gives the state of a half from its variables alone: not set
// up, wrong because some are missing or unusable, or ok to be checked.
func configured(name string, h Half) (halfView, bool) {
	v := halfView{Name: name}
	if h.notSetUp() {
		v.State = NotSetUp
		return v, false
	}
	if len(h.Missing) > 0 {
		v.Reasons = append(v.Reasons, "These variables are not set: "+strings.Join(h.Missing, ", ")+". Store the whole block, then restart PullCue.")
	}
	v.Reasons = append(v.Reasons, h.Invalid...)
	if len(v.Reasons) > 0 {
		v.State = Wrong
		return v, false
	}
	return v, true
}

// githubUnreached reports whether a GitHub check could not reach GitHub, or
// stopped before listing the installations, so that it is worth making
// again.
func githubUnreached(c githubapp.AppCheck) bool {
	return (c.Err != nil && !c.Refused()) || c.InstallationsErr != nil
}

// slackUnreached reports whether a Slack check could not reach Slack for
// either token.
func slackUnreached(c slackapp.Check) bool {
	return (c.Bot.Err != nil && !c.Bot.Refused) || (c.App.Err != nil && !c.App.Refused)
}

// githubView gives the GitHub half's state from its variables and its last
// check.
func githubView(h Half, c *githubapp.AppCheck) halfView {
	v, ok := configured("GitHub", h)
	if !ok {
		return v
	}
	v.State = Wrong
	switch {
	case c == nil:
		v.Reasons = []string{"The GitHub App has not been checked yet."}
		return v
	case c.NoSuchApp():
		v.Reasons = []string{"GitHub knows no app with this app ID. The ID is mistyped, or the app has been deleted in GitHub. Store the App ID shown on the app's settings page in GitHub, then restart PullCue."}
		return v
	case c.Refused():
		v.Reasons = []string{"GitHub refused the app's credentials. The app ID and the private key do not belong to the same app, or the key has been deleted in GitHub. Store the right pair, or generate a new key, then restart PullCue."}
		return v
	case c.Err != nil:
		v.Reasons = []string{fmt.Sprintf("GitHub could not be asked about the app: %v. This page asks again when it is reloaded.", c.Err)}
		return v
	}
	for _, d := range c.Differences {
		v.Reasons = append(v.Reasons, "The app's registration lacks what this release needs: "+d+".")
	}
	if c.InstallationsErr != nil {
		v.Reasons = append(v.Reasons, fmt.Sprintf("GitHub could not list the app's installations: %v. This page asks again when it is reloaded.", c.InstallationsErr))
	}
	v.Found = append(v.Found, fmt.Sprintf("GitHub accepted the credentials of the app %s, owned by %s.", appName(c.Registration), c.Registration.Owner.Login))
	if len(v.Reasons) > 0 {
		return v
	}
	v.State = Working
	if len(c.Installations) == 0 {
		v.Found = append(v.Found, "The app is not installed anywhere yet.")
	}
	for _, inst := range c.Installations {
		v.Found = append(v.Found, installationLine(inst))
	}
	v.Found = append(v.Found, "The client secret and the webhook secret are proven later, by the first account link and the first webhook.")
	return v
}

// appName names a registration by its name, or its slug if it has none.
func appName(r githubapp.Registration) string {
	if r.Name != "" {
		return r.Name
	}
	return r.Slug
}

// installationLine says what one installation covers, such as "Installed
// on example-org, 12 repositories".
func installationLine(inst githubapp.InstallationCheck) string {
	on := "Installed on " + inst.Account.Login
	switch {
	case inst.Suspended():
		return on + ", suspended. Unsuspend it in GitHub, in the organization's settings under GitHub Apps."
	case inst.RepositoriesErr != nil:
		return fmt.Sprintf("%s. Its repositories could not be counted: %v.", on, inst.RepositoriesErr)
	case inst.Repositories == 1:
		return on + ", 1 repository"
	default:
		return fmt.Sprintf("%s, %d repositories", on, inst.Repositories)
	}
}

// slackView gives the Slack half's state from its variables and its last
// check.
func slackView(h Half, c *slackapp.Check) halfView {
	v, ok := configured("Slack", h)
	if !ok {
		return v
	}
	v.State = Wrong
	if c == nil {
		v.Reasons = []string{"The Slack tokens have not been checked yet."}
		return v
	}
	v.Reasons = append(v.Reasons, tokenReasons("bot token", c.Bot)...)
	v.Reasons = append(v.Reasons, tokenReasons("app-level token", c.App)...)
	if c.Bot.Accepted() {
		v.Found = append(v.Found, connectedLine(*c))
	}
	if len(v.Reasons) > 0 {
		return v
	}
	v.Reasons = c.Problems()
	if len(v.Reasons) > 0 {
		return v
	}
	v.State = Working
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

// connectedLine says where the bot token connects, such as "Connected to
// the Example workspace as PullCue".
func connectedLine(c slackapp.Check) string {
	where := "Slack"
	if c.Workspace != "" {
		kind := "workspace"
		if c.Install.OrgLevel {
			kind = "organization"
		}
		where = "the " + c.Workspace + " " + kind
	}
	if c.BotName == "" {
		return "Connected to " + where + "."
	}
	return "Connected to " + where + " as " + c.BotName + "."
}
