package slackui

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/rules"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// The ping of the rule form is a select of people, which Slack fills, and one of
// the workspace's user groups, which PullCue fills because Slack has none.

// groupsLimit is how long listing the user groups may take. A menu waits 3 seconds
// for its options.
const groupsLimit = 2 * time.Second

// maxGroupOptions is how many options Slack takes for a menu, and maxOption how
// many characters the text of one may have.
const (
	maxGroupOptions = 100
	maxOption       = 75
)

// groupBefore is what the menu shows for the group a rule pings when Slack does not
// say what it is called.
const groupBefore = "The user group chosen before"

// GroupMenu is how the rule form shows the menu of user groups.
type GroupMenu struct {
	// Shown is false in a workspace that has no user groups. The form then has one
	// field for the ping, the select of people.
	Shown bool
	// Chosen is the text of the group chosen, if there is one.
	Chosen string
}

// pingInputs are the form's selects for who the posts mention, with whoever p names
// chosen.
func pingInputs(p records.Ping, g GroupMenu) []slack.Block {
	person := slack.NewOptionsSelectBlockElement(slack.OptTypeUser, plain("Choose a person"), string(rules.FieldPing))
	person.InitialUser = p.User.ID
	if !g.Shown {
		return []slack.Block{slack.NewInputBlock(string(rules.FieldPing), plain("Ping"),
			plain("One person to mention when a review is needed. Leave it empty to ping nobody."), person).WithOptional(true)}
	}
	group := slack.NewOptionsSelectBlockElement(slack.OptTypeExternal, plain("Choose a user group"), string(rules.FieldPingGroup))
	// Slack asks for the options as soon as the menu is opened.
	group.MinQueryLength = new(0)
	if id := p.Group.ID; id != "" {
		group.InitialOption = slack.NewOptionBlockObject(id, plain(cmp.Or(g.Chosen, groupBefore)), nil)
	}
	return []slack.Block{
		slack.NewInputBlock(string(rules.FieldPing), plain("Ping a person"), nil, person).WithOptional(true),
		slack.NewInputBlock(string(rules.FieldPingGroup), plain("Or ping a user group"),
			plain("PullCue mentions the person or the user group when a review is needed. Leave both empty to ping nobody."),
			group).WithOptional(true),
	}
}

// readPing reads who the form's selects have chosen, which can be both a person and
// a group. tenant is the one the form's user is in.
func readPing(values map[string]string, tenant string) records.Ping {
	var p records.Ping
	if id := values[string(rules.FieldPing)]; id != "" {
		p.User = chat.User{Tenant: tenant, ID: id}
	}
	p.Group.ID = values[string(rules.FieldPingGroup)]
	return p
}

// groupMenu asks Slack how to show the menu of user groups in a form with the given
// group chosen, or none. It is shown if the workspace has any that can be mentioned,
// if one is chosen, and if Slack does not say. If the Slack App lacks the scope, the
// menu could never list anything.
func (u *UI) groupMenu(ctx context.Context, workspace string, chosen chat.Group) GroupMenu {
	groups, err := u.userGroups(ctx, workspace)
	usable := slices.ContainsFunc(groups, func(g chat.UserGroup) bool { return !g.Disabled })
	m := GroupMenu{Shown: usable || chosen.ID != "" || err != nil && !chat.LacksAccess(err)}
	if i := slices.IndexFunc(groups, func(g chat.UserGroup) bool { return g.Group == chosen }); i >= 0 {
		m.Chosen = groupText(groups[i])
	}
	return m
}

// userGroups lists the workspace's user groups within groupsLimit, and logs a
// failure. A scope that is missing is named at startup and on the status page, so
// here it is a debug line.
func (u *UI) userGroups(ctx context.Context, workspace string) ([]chat.UserGroup, error) {
	ctx, cancel := context.WithTimeout(ctx, groupsLimit)
	defer cancel()
	groups, err := u.views.UserGroups(ctx, workspace)
	if err != nil {
		level := slog.LevelWarn
		if chat.LacksAccess(err) {
			level = slog.LevelDebug
		}
		u.log.Log(ctx, level, "could not list the user groups of a Slack workspace", "workspace", workspace, "err", err)
	}
	return groups, err
}

// Suggest gives the options of the rule form's menu of user groups. When Slack does
// not list them, there are none.
func (u *UI) Suggest(ctx context.Context, s slackapp.Suggestion) []*slack.OptionBlockObject {
	if s.ActionID != string(rules.FieldPingGroup) {
		return nil
	}
	groups, err := u.userGroups(ctx, s.Workspace)
	if err != nil {
		return nil
	}
	return groupOptions(groups, s.Query)
}

// groupOptions are the enabled groups whose handle or name contains query, whatever
// the case: those whose handle starts with it first, and then by handle.
func groupOptions(groups []chat.UserGroup, query string) []*slack.OptionBlockObject {
	query = strings.ToLower(strings.TrimSpace(query))
	type match struct {
		group  chat.UserGroup
		handle string
		starts bool
	}
	var found []match
	for _, g := range groups {
		handle := strings.ToLower(g.Handle)
		if !g.Disabled && (strings.Contains(handle, query) || strings.Contains(strings.ToLower(g.Name), query)) {
			found = append(found, match{g, handle, strings.HasPrefix(handle, query) || strings.HasPrefix(handle, "@"+query)})
		}
	}
	slices.SortFunc(found, func(a, b match) int {
		if a.starts != b.starts {
			if a.starts {
				return -1
			}
			return 1
		}
		return strings.Compare(a.handle, b.handle)
	})
	var out []*slack.OptionBlockObject
	for _, m := range found[:min(len(found), maxGroupOptions)] {
		out = append(out, slack.NewOptionBlockObject(m.group.Group.ID, plain(groupText(m.group)), nil))
	}
	return out
}

// groupText is how the menu shows a group: its handle and its name.
func groupText(g chat.UserGroup) string {
	switch {
	case g.Disabled:
		return limit(g.Handle, maxOption-len(disabled)) + disabled
	case g.Name == "":
		return limit(g.Handle, maxOption)
	}
	return limit(g.Handle+" · "+g.Name, maxOption)
}

// disabled ends the text of a group that a rule pings and that Slack has disabled.
const disabled = " (disabled in Slack)"
