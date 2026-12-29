// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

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
// many characters the text or the description of one may have.
const (
	maxGroupOptions = 100
	maxOption       = 75
)

// groupBefore is what the menu shows for the group a rule pings when Slack does not
// say what it is called.
const groupBefore = "The current user group"

// GroupMenu is how the rule form shows the menu of user groups.
type GroupMenu struct {
	// Shown is false in a workspace that has no user groups. The form then has one
	// row for the ping, the select of people.
	Shown bool
	// Chosen is the option of the group chosen, or nil if there is none or Slack does
	// not say what it is called.
	Chosen *slack.OptionBlockObject
}

// pingRows are the form's selects for who the posts mention, with whoever p names
// chosen. Each takes one choice, but is a multi-select, because Slack lets a user
// clear one of those in a row, and not a plain select.
func pingRows(p records.Ping, g GroupMenu) []slack.Block {
	person := slack.NewOptionsMultiSelectBlockElement(slack.MultiOptTypeUser, plain("Choose a person"), string(rules.FieldPing))
	person.MaxSelectedItems = new(1)
	if p.User.ID != "" {
		person.InitialUsers = []string{p.User.ID}
	}
	rows := []slack.Block{formRow(rules.FieldPing, "Person", "PullCue mentions this person when a review is needed.", person)}
	if !g.Shown {
		return rows
	}
	group := slack.NewOptionsMultiSelectBlockElement(slack.MultiOptTypeExternal, plain("Choose a user group"), string(rules.FieldPingGroup))
	group.MaxSelectedItems = new(1)
	// Slack asks for the options as soon as the menu is opened.
	group.MinQueryLength = new(0)
	if id := p.Group.ID; id != "" {
		group.InitialOptions = []*slack.OptionBlockObject{cmp.Or(g.Chosen, slack.NewOptionBlockObject(id, plain(groupBefore), nil))}
	}
	return append(rows, formRow(rules.FieldPingGroup, "User group", "Or choose a user group, and PullCue mentions everyone in it.", group))
}

// readPing reads who the form's selects have chosen, by block ID, which can be both
// a person and a group. tenant is the one the form's user is in.
func readPing(selected map[string][]string, tenant string) records.Ping {
	var p records.Ping
	if ids := selected[string(rules.FieldPing)]; len(ids) > 0 {
		p.User = chat.User{Tenant: tenant, ID: ids[0]}
	}
	if ids := selected[string(rules.FieldPingGroup)]; len(ids) > 0 {
		p.Group.ID = ids[0]
	}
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
		m.Chosen = groupOption(groups[i])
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
		out = append(out, groupOption(m.group))
	}
	return out
}

// groupOption is a group in the menu: its handle, with its name as the description,
// because the menu is narrow and shows the text alone once the group is chosen. The
// option that a menu starts on has to be the same as the one it lists.
func groupOption(g chat.UserGroup) *slack.OptionBlockObject {
	text := limit(g.Handle, maxOption)
	if g.Disabled {
		text = limit(g.Handle, maxOption-len(disabled)) + disabled
	}
	var name *slack.TextBlockObject
	if g.Name != "" {
		name = plain(limit(g.Name, maxOption))
	}
	return slack.NewOptionBlockObject(g.Group.ID, plain(text), name)
}

// disabled ends the text of a group that a rule pings and that Slack has disabled.
const disabled = " (disabled)"
