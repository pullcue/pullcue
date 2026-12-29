// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"

	"github.com/pullcue/pullcue/internal/chat"
)

// The types below are what arrives on the socket, decoded. Each names its
// user as a chat.User with the tenant already worked out, so nothing else
// handles an enterprise ID or a team ID.
//
// Triggers, values and private metadata are never logged. Each type's
// LogValue leaves them out.

// Command is a slash command.
type Command struct {
	User chat.User
	// Workspace is the ID of the workspace the user is in, as Slack names it. So
	// it is in the types below.
	Workspace string
	Channel   chat.Channel
	// Direct is true when the command was run in a direct message, with the
	// bot or between people, and not in a channel.
	Direct bool
	// Name is the command as registered, such as /pullcue.
	Name string
	// Text is what the user typed after the command.
	Text string
	// Trigger lets the handler open a view, once and within 3 seconds.
	Trigger string
}

// Action is a press of a button, or another block action, in a view or a
// message.
type Action struct {
	User      chat.User
	Workspace string
	// Channel is the channel of the message the action is in. It is empty
	// for an action in a view.
	Channel chat.Channel
	// Message is the message the action is in, as chat.Sender's Edit takes
	// it. It is empty for an action in a view.
	Message chat.MessageRef
	// ViewID is the view the action is in, if it is in one.
	ViewID string
	// PrivateMetadata is the view's private metadata.
	PrivateMetadata string
	// ActionID names the element that was used.
	ActionID string
	// Value is a button's value, or the value of the option chosen in a
	// select or a set of radio buttons.
	Value string
	// Selected holds the values of every option now chosen in a set of
	// checkboxes or a multi-select. It is empty when none is chosen, and for
	// any other element.
	Selected []string
	// Values and Chosen are the inputs of the view the action is in as they
	// are now, as a Submission's Values and Selected give them. Both are nil
	// for an action in a message, or in a view whose state holds nothing.
	Values map[string]string
	Chosen map[string][]string
	// Trigger lets the handler open or push a view, once and within 3
	// seconds.
	Trigger string
}

// Submission is a submitted form.
type Submission struct {
	User      chat.User
	Workspace string
	// ViewID and CallbackID name the view that was submitted.
	ViewID     string
	CallbackID string
	// PrivateMetadata is the view's private metadata.
	PrivateMetadata string
	// Values holds each input's value by its block ID: a text input's text, or
	// the value of the option chosen in a select or a set of radio buttons. An
	// empty input gives an empty string.
	Values map[string]string
	// Selected holds, by block ID, the values of every option chosen in a
	// set of checkboxes or a multi-select, or the IDs of the users chosen in a
	// multi-select of users. It is empty for a block with none chosen, and has
	// no entry for any other input.
	Selected map[string][]string
	// Options holds, by block ID, the value of every option that each static
	// select in an input block of the view offers, chosen or not, so that the
	// form can be drawn again with the same ones. It has no entry for any other
	// input, or for a select in a section.
	Options map[string][]string
	// Trigger lets the handler open or push a view, once and within 3
	// seconds.
	Trigger string
}

// Suggestion is a menu asking for its options, which it does when it is opened and
// at each character that is typed in it.
type Suggestion struct {
	User      chat.User
	Workspace string
	// ViewID is the view the menu is in.
	ViewID string
	// ActionID names the menu.
	ActionID string
	// Query is what has been typed in the menu. It is empty when the menu is
	// opened.
	Query string
}

// HomeOpened is a user opening the app's App Home.
type HomeOpened struct {
	User chat.User
	// Tab is the tab opened: TabHome or TabMessages.
	Tab string
}

// The App Home's tabs.
const (
	TabHome     = "home"
	TabMessages = "messages"
)

// UserChange is a change to a user's account.
type UserChange struct {
	User chat.User
	// Handle is what Client.Handle gives for the user.
	Handle string
	// Deactivated is true when the account has been deactivated.
	Deactivated bool
}

// LogValue names the command, the user and the channel, and not the text or
// the trigger.
func (c Command) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("kind", "command"),
		slog.String("command", c.Name),
		slog.String("tenant", c.User.Tenant),
		slog.String("chat_user", c.User.ID),
		slog.String("channel", c.Channel.ID),
		slog.Bool("direct", c.Direct),
	)
}

// LogValue names the action and the user, and not the values, the metadata
// or the trigger.
func (a Action) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("kind", "action"),
		slog.String("action_id", a.ActionID),
		slog.String("tenant", a.User.Tenant),
		slog.String("chat_user", a.User.ID),
		slog.String("channel", a.Channel.ID),
		slog.String("view", a.ViewID),
	)
}

// LogValue names the form and the user, and not the values, the metadata or
// the trigger.
func (s Submission) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("kind", "submission"),
		slog.String("callback", s.CallbackID),
		slog.String("tenant", s.User.Tenant),
		slog.String("chat_user", s.User.ID),
		slog.String("view", s.ViewID),
	)
}

// LogValue names the menu and the user, and not what was typed.
func (s Suggestion) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("kind", "suggestion"),
		slog.String("action_id", s.ActionID),
		slog.String("tenant", s.User.Tenant),
		slog.String("chat_user", s.User.ID),
		slog.String("view", s.ViewID),
	)
}

// LogValue names the user and the tab.
func (h HomeOpened) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("kind", "home_opened"),
		slog.String("tab", h.Tab),
		slog.String("tenant", h.User.Tenant),
		slog.String("chat_user", h.User.ID),
	)
}

// LogValue names the user and whether they were deactivated.
func (u UserChange) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("kind", "user_change"),
		slog.String("tenant", u.User.Tenant),
		slog.String("chat_user", u.User.ID),
		slog.Bool("deactivated", u.Deactivated),
	)
}

// tenant is the tenant rule: the enterprise ID when the workspace belongs to
// a Grid organisation, and the team ID otherwise. It is the only place the
// rule is written.
func tenant(enterpriseID, teamID string) string {
	if enterpriseID != "" {
		return enterpriseID
	}
	return teamID
}

// user builds a chat.User, or fails if Slack named no user or no tenant.
func user(enterpriseID, teamID, userID string) (chat.User, error) {
	u := chat.User{Tenant: tenant(enterpriseID, teamID), ID: userID}
	if u.Tenant == "" || u.ID == "" {
		return chat.User{}, errors.New("the payload names no user or no team")
	}
	return u, nil
}

// decode turns a request from the socket into a Command, Action, Submission,
// Suggestion, HomeOpened or UserChange. It returns nil and no error for a request
// PullCue does not use.
func decode(req socketmode.Request) (any, error) {
	switch req.Type {
	case socketmode.RequestTypeSlashCommands:
		return decodeCommand(req.Payload)
	case socketmode.RequestTypeInteractive:
		return decodeInteraction(req.Payload)
	case socketmode.RequestTypeEventsAPI:
		return decodeEvent(req.Payload)
	}
	return nil, nil
}

func decodeCommand(payload []byte) (any, error) {
	var c slack.SlashCommand
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, fmt.Errorf("decoding a slash command: %w", err)
	}
	u, err := user(c.EnterpriseID, c.TeamID, c.UserID)
	if err != nil {
		return nil, fmt.Errorf("decoding a slash command: %w", err)
	}
	return Command{
		User:      u,
		Workspace: c.TeamID,
		Channel:   chat.Channel{ID: c.ChannelID},
		Direct:    isDirect(c.ChannelID, c.ChannelName),
		Name:      c.Command,
		Text:      c.Text,
		Trigger:   c.TriggerID,
	}, nil
}

// isDirect tells a direct message from a channel. Slack names a direct
// message "directmessage" and gives it an ID starting with D, and names a
// group direct message "mpdm-" followed by its members.
func isDirect(id, name string) bool {
	return strings.HasPrefix(id, "D") || name == "directmessage" || strings.HasPrefix(name, "mpdm-")
}

func decodeInteraction(payload []byte) (any, error) {
	var ic slack.InteractionCallback
	if err := json.Unmarshal(payload, &ic); err != nil {
		return nil, fmt.Errorf("decoding an interaction: %w", err)
	}
	switch ic.Type {
	case slack.InteractionTypeBlockActions, slack.InteractionTypeViewSubmission, slack.InteractionTypeBlockSuggestion:
	default:
		return nil, nil
	}
	enterprise := ic.Enterprise.ID
	if enterprise == "" {
		enterprise = ic.Team.EnterpriseID
	}
	team := ic.Team.ID
	if team == "" {
		team = ic.User.TeamID
	}
	u, err := user(enterprise, team, ic.User.ID)
	if err != nil {
		return nil, fmt.Errorf("decoding %s: %w", ic.Type, err)
	}

	switch ic.Type {
	case slack.InteractionTypeBlockSuggestion:
		return Suggestion{User: u, Workspace: team, ViewID: ic.View.ID, ActionID: ic.ActionID, Query: ic.Value}, nil
	case slack.InteractionTypeViewSubmission:
		return Submission{
			User:            u,
			Workspace:       team,
			ViewID:          ic.View.ID,
			CallbackID:      ic.View.CallbackID,
			PrivateMetadata: ic.View.PrivateMetadata,
			Values:          values(ic.View.State),
			Selected:        selectedValues(ic.View.State),
			Options:         options(ic.View.Blocks),
			Trigger:         ic.TriggerID,
		}, nil
	}

	actions := ic.ActionCallback.BlockActions
	if len(actions) == 0 {
		return nil, fmt.Errorf("decoding %s: no action", ic.Type)
	}
	act := actions[0]
	channel := ic.Channel.ID
	if channel == "" {
		channel = ic.Container.ChannelID
	}
	viewID := ic.View.ID
	if viewID == "" {
		viewID = ic.Container.ViewID
	}
	var message chat.MessageRef
	if ic.Container.Type == "message" && ic.Container.ChannelID != "" && ic.Container.MessageTs != "" {
		message = makeRef(ic.Container.ChannelID, ic.Container.MessageTs)
	}
	var vals map[string]string
	var chosen map[string][]string
	if ic.View.State != nil && len(ic.View.State.Values) > 0 {
		vals, chosen = values(ic.View.State), selectedValues(ic.View.State)
	}
	return Action{
		User:            u,
		Workspace:       team,
		Channel:         chat.Channel{ID: channel},
		Message:         message,
		ViewID:          viewID,
		PrivateMetadata: ic.View.PrivateMetadata,
		ActionID:        act.ActionID,
		Value:           actionValue(*act),
		Selected:        selected(*act),
		Values:          vals,
		Chosen:          chosen,
		Trigger:         ic.TriggerID,
	}, nil
}

// selected is the values of the options chosen in a checkbox group or a
// multi-select, or nil.
func selected(a slack.BlockAction) []string {
	var out []string
	for _, o := range a.SelectedOptions {
		out = append(out, o.Value)
	}
	return out
}

// values flattens a view's state to one value per block. Each input block
// holds one element.
func values(state *slack.ViewState) map[string]string {
	out := map[string]string{}
	if state == nil {
		return out
	}
	for blockID, elements := range state.Values {
		for _, a := range elements {
			out[blockID] = actionValue(a)
		}
	}
	return out
}

// selectedValues gives, by block ID, the values of the options chosen in
// each set of checkboxes or multi-select of options in a view's state, and the
// IDs of the users chosen in each multi-select of users.
func selectedValues(state *slack.ViewState) map[string][]string {
	out := map[string][]string{}
	if state == nil {
		return out
	}
	for blockID, elements := range state.Values {
		for _, a := range elements {
			switch string(a.Type) {
			case string(slack.METCheckboxGroups), slack.MultiOptTypeStatic, slack.MultiOptTypeExternal:
				out[blockID] = append([]string{}, selected(a)...)
			case slack.MultiOptTypeUser:
				out[blockID] = append([]string{}, a.SelectedUsers...)
			}
		}
	}
	return out
}

// options gives, by block ID, the values of the options in each static select
// of a view's input blocks.
func options(blocks slack.Blocks) map[string][]string {
	out := map[string][]string{}
	for _, b := range blocks.BlockSet {
		in, ok := b.(*slack.InputBlock)
		if !ok {
			continue
		}
		sel, ok := in.Element.(*slack.SelectBlockElement)
		if !ok || sel.Type != slack.OptTypeStatic {
			continue
		}
		vals := make([]string, len(sel.Options))
		for i, o := range sel.Options {
			vals[i] = o.Value
		}
		out[in.BlockID] = vals
	}
	return out
}

// actionValue is an element's value: its own, or the option chosen.
func actionValue(a slack.BlockAction) string {
	if a.Value != "" {
		return a.Value
	}
	return a.SelectedOption.Value
}

func decodeEvent(payload []byte) (any, error) {
	ev, err := slackevents.ParseEvent(payload, slackevents.OptionNoVerifyToken())
	if err != nil {
		return nil, fmt.Errorf("decoding an event: %w", err)
	}
	switch inner := ev.InnerEvent.Data.(type) {
	case *slackevents.AppHomeOpenedEvent:
		u, err := user(ev.EnterpriseID, ev.TeamID, inner.User)
		if err != nil {
			return nil, fmt.Errorf("decoding app_home_opened: %w", err)
		}
		return HomeOpened{User: u, Tab: inner.Tab}, nil
	case *slackevents.UserChangeEvent:
		team := ev.TeamID
		if team == "" {
			team = inner.User.TeamID
		}
		u, err := user(ev.EnterpriseID, team, inner.User.ID)
		if err != nil {
			return nil, fmt.Errorf("decoding user_change: %w", err)
		}
		return UserChange{User: u, Handle: handle(u.ID, inner.User.Name), Deactivated: inner.User.Deleted}, nil
	}
	return nil, nil
}
