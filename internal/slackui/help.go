// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/rules"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// The popup that /pullcue opens on its own, one column: a line on what PullCue
// does, then the channel's rules and the user's GitHub account, with buttons that
// do what the command's words do.

// callbackHelp is the callback ID of the popup, which cannot be submitted.
const callbackHelp = "help"

// The action IDs of the popup's buttons.
const (
	actionHelpConnect    = "help_connect"
	actionHelpDisconnect = "help_disconnect"
	actionHelpList       = "help_list"
	actionHelpAdd        = "help_add"
)

// usageGuide is the guide for people who use PullCue in Slack.
const usageGuide = "https://pullcue.dev/docs/usage/slack/"

// helpIntro says what PullCue does.
const helpIntro = "Get notified in Slack when a pull request needs your attention."

// maxNamed is how many repositories the popup names.
const maxNamed = 3

// Help is what the popup shows.
type Help struct {
	// Links are the user's linked GitHub accounts. With none, the popup offers
	// to connect one with ConnectURL, a fresh link from linking.Linker.Begin.
	Links      []records.Link
	ConnectURL string
	// Channel is where the command was run. Direct is true in a direct message,
	// which has no rules, and Absent in a channel that PullCue is not in.
	Channel chat.Channel
	Direct  bool
	Absent  bool
	// Rules are the channel's rules.
	Rules []records.Rule
	// Notice is shown at the top, such as why a button did nothing.
	Notice string
}

// HelpView builds the popup. One button at most is green: Connect GitHub for a
// user with no link, whose account comes first, and otherwise Add a notification.
func HelpView(h Help, command string) slack.ModalViewRequest {
	var blocks []slack.Block
	if h.Notice != "" {
		blocks = append(blocks, errorAlert("notice", h.Notice)...)
	}
	blocks = append(blocks, section("", helpIntro))
	parts := [][]slack.Block{helpChannel(h, command), helpAccount(h, command)}
	if len(h.Links) == 0 {
		slices.Reverse(parts)
	}
	for _, part := range parts {
		blocks = append(append(blocks, slack.NewDividerBlock()), part...)
	}
	return slack.ModalViewRequest{
		Type:            slack.VTModal,
		Title:           plain("PullCue"),
		Close:           plain("Close"),
		CallbackID:      callbackHelp,
		PrivateMetadata: metadata{Channel: h.Channel.ID, Direct: h.Direct}.encode(),
		Blocks:          slack.Blocks{BlockSet: append(blocks, slack.NewDividerBlock(), helpCommands(command))},
	}
}

// loadingHelp is what the popup opens as, until what it shows has been read.
func loadingHelp(command string) slack.ModalViewRequest {
	return WaitingView("Loading PullCue…", "PullCue is looking up your GitHub account and this channel's notifications.", "run "+command+" again.")
}

// helpCommands names the command's words, for those who would rather type.
func helpCommands(command string) slack.Block {
	return slack.NewContextBlock("", slack.NewTextBlockObject(slack.MarkdownType, fmt.Sprintf(
		"You can also type %[1]s connect, %[1]s disconnect, %[1]s list or %[1]s add. <%[2]s|Read the guide>", command, usageGuide), false, false))
}

// helpAccount is the user's GitHub account, with a button to connect one or to
// disconnect.
func helpAccount(h Help, command string) []slack.Block {
	const title = "Your GitHub account"
	if len(h.Links) == 0 {
		connect := slack.NewButtonBlockElement(actionHelpConnect, "", plain("Connect GitHub")).
			WithURL(h.ConnectURL).WithStyle(slack.StylePrimary)
		return []slack.Block{
			headed(title, "Not linked yet. Link it to get direct messages about your pull requests and to add channel notifications."),
			slack.NewActionBlock("", connect),
			slack.NewContextBlock("", plain(fmt.Sprintf("The button works once and expires in %d minutes. Run %s again for a new one. %s",
				int(linking.Expiry.Minutes()), command, linking.NotFoundHint))),
		}
	}
	logins := make([]string, len(h.Links))
	for i, l := range h.Links {
		logins[i] = l.GitHubLogin
	}
	return []slack.Block{
		headed(title, "Linked to "+named(logins)+"."),
		slack.NewActionBlock("", disconnectButton(actionHelpDisconnect, command)),
	}
}

// helpChannel is the channel's rules, with buttons to list them and to add one.
// Where rules cannot post, it says so and has no buttons. Add a notification is there for
// a user with no link too, who may have linked since the popup was drawn.
func helpChannel(h Help, command string) []slack.Block {
	const title = "This channel"
	switch {
	case h.Direct:
		return []slack.Block{headed("Channels", "Run "+command+" in a channel to see its notifications or to add one.")}
	case h.Absent:
		return []slack.Block{headed(title, "PullCue is not in this channel. Run /invite @"+slackapp.CurrentSpec().BotName+
			" so that it can post here, then run "+command+" again.")}
	}
	text := "No notifications yet. Add one to have PullCue post pull requests here."
	if n := len(h.Rules); n > 0 {
		text = counted(n, "notification is", "notifications are")[0] + " set up here, for pull requests in " + repositoriesPosted(h.Rules) + "."
	}
	list := slack.NewButtonBlockElement(actionHelpList, "", plain("List notifications"))
	if n := len(h.Rules); n >= rules.Limit {
		return []slack.Block{headed(title, text), slack.NewActionBlock("", list), slack.NewContextBlock("", plain(rules.LimitMessage(n)))}
	}
	add := slack.NewButtonBlockElement(actionHelpAdd, "", plain("Add a notification"))
	if len(h.Links) > 0 {
		add.WithStyle(slack.StylePrimary)
	}
	return []slack.Block{headed(title, text), slack.NewActionBlock("", list, add)}
}

// repositoriesPosted names the repositories that rules post from: the first few,
// and how many more there are.
func repositoriesPosted(rs []records.Rule) string {
	var names []string
	for _, r := range rs {
		for _, repo := range r.Repositories {
			if !slices.Contains(names, repo.Name) {
				names = append(names, repo.Name)
			}
		}
	}
	n := min(len(names), maxNamed)
	return joined(append(slices.Clone(names[:n]), counted(len(names)-n, "more repository", "more repositories")...))
}

// headed is a section with a title in bold above its text. The text can hold names
// that are not PullCue's own, so Slack is told to link nothing in it.
func headed(title, text string) *slack.SectionBlock {
	s := mrkdwnSection(bold(title) + "\n" + mrkdwnEscaper.Replace(text))
	s.Text.Verbatim = true
	return s
}

// openHelp opens the popup and answers the command, and then reads what the popup
// shows and draws it. If the popup cannot be opened, the command is answered with
// the help as text.
func (u *UI) openHelp(ctx context.Context, c slackapp.Command, answer func(chat.Message)) {
	toOpen, cancel := opening(ctx)
	defer cancel()
	viewID, err := u.views.OpenView(toOpen, c.Trigger, loadingHelp(u.command))
	if err != nil {
		u.log.Error("could not open the help", "chat_user", c.User.ID, "err", err)
		answer(u.help())
		return
	}
	answer(chat.Message{})
	u.drawHelp(ctx, c.User, viewID, metadata{Channel: c.Channel.ID, Direct: c.Direct}, "")
}

// msgHelpFailed says that the popup could not be filled in.
const msgHelpFailed = "Something went wrong. Close this and try again in a minute."

// drawHelp reads what the popup shows and draws it in a view, with a notice at the
// top if there is one.
func (u *UI) drawHelp(ctx context.Context, user chat.User, viewID string, m metadata, notice string) {
	view := ResultView("PullCue", "Close", errorAlert("", msgHelpFailed)...)
	h, err := u.readHelp(ctx, user, m)
	if err != nil {
		u.log.Error("could not read what the help shows", "chat_user", user.ID, "channel", m.Channel, "err", err)
	} else {
		h.Notice = notice
		view = HelpView(h, u.command)
	}
	u.replaceHelp(ctx, user, viewID, view)
}

// replaceHelp draws a view in the popup's place.
func (u *UI) replaceHelp(ctx context.Context, user chat.User, viewID string, view slack.ModalViewRequest) {
	ctx, cancel := drawing(ctx)
	defer cancel()
	err := u.updateView(ctx, viewID, view)
	switch {
	case slackapp.IsViewGone(err):
		u.log.Debug("the help was closed before it could be drawn", "chat_user", user.ID)
	case err != nil:
		u.log.Error("could not draw the help", "chat_user", user.ID, "callback", view.CallbackID, "err", err)
	}
}

// readHelp reads the user's links, the channel's rules and whether PullCue is in
// the channel, at the same time.
func (u *UI) readHelp(ctx context.Context, user chat.User, m metadata) (Help, error) {
	ctx, cancel := context.WithTimeout(ctx, drawLimit)
	defer cancel()
	h := Help{Channel: chat.Channel{ID: m.Channel}, Direct: m.Direct}
	var linksErr, rulesErr error
	var wg sync.WaitGroup
	wg.Go(func() { h.Links, linksErr = u.db.LinksFor(ctx, user) })
	if !m.Direct {
		wg.Go(func() { h.Rules, rulesErr = u.rules.List(ctx, h.Channel) })
		wg.Go(func() { h.Absent = !u.rules.CanPost(ctx, h.Channel) })
	}
	wg.Wait()
	if err := errors.Join(linksErr, rulesErr); err != nil {
		return Help{}, err
	}
	if len(h.Links) == 0 {
		var err error
		if h.ConnectURL, err = u.linker.Begin(user); err != nil {
			return Help{}, fmt.Errorf("starting linking: %w", err)
		}
	}
	return h, nil
}

// helpAction handles the popup's buttons. The list and the form take the popup's
// place, so that they are then as the command opens them. Disconnect draws the
// popup again. Connect GitHub opens its link in the browser and needs nothing here.
func (u *UI) helpAction(ctx context.Context, a slackapp.Action) {
	m, err := readMetadata(a.PrivateMetadata)
	if err != nil {
		u.log.Warn("could not read the help's state", "chat_user", a.User.ID, "err", err)
		return
	}
	channel := chat.Channel{ID: m.Channel}
	switch a.ActionID {
	case actionHelpDisconnect:
		notice := ""
		if _, err := u.removeLinks(ctx, a.User); err != nil {
			notice = "Something went wrong, and PullCue may not have removed your links to GitHub. Try again in a minute."
		}
		u.drawHelp(ctx, a.User, a.ViewID, m, notice)
	case actionHelpList:
		view, err := u.listOf(ctx, channel, "")
		if err != nil {
			view = ResultView("Channel notifications", "Close", errorAlert("", msgHelpFailed)...)
		}
		u.replaceHelp(ctx, a.User, a.ViewID, view)
	case actionHelpAdd:
		u.helpAddRule(ctx, a, m)
	}
}

// helpAddRule replaces the popup with the form for a new rule, as a loading view
// first. A user with no link gets the view that says to link first, on top of the
// popup, which is drawn again with a fresh link: the one it had may have been used
// or have expired.
func (u *UI) helpAddRule(ctx context.Context, a slackapp.Action, m metadata) {
	toOpen, cancel := opening(ctx)
	defer cancel()
	channel := chat.Channel{ID: m.Channel}
	links, linksErr := u.db.LinksFor(toOpen, a.User)
	list, listErr := u.rules.List(toOpen, channel)
	if err := errors.Join(linksErr, listErr); err != nil {
		u.log.Error("could not read whether a rule can be added", "chat_user", a.User.ID, "channel", channel.ID, "err", err)
		u.replaceHelp(ctx, a.User, a.ViewID, ResultView("Add a notification", "Close", errorAlert("", msgHelpFailed)...))
		return
	}
	switch {
	case len(links) == 0:
		if _, err := u.views.PushView(toOpen, a.Trigger, ConnectView("Close this and press Connect GitHub, then add the notification.")); err != nil {
			u.log.Error("could not push the view that says to link first", "chat_user", a.User.ID, "err", err)
		}
		u.drawHelp(ctx, a.User, a.ViewID, m, "")
	case len(list) >= rules.Limit:
		// Others have added rules since the popup was drawn. It says so in place
		// of the button.
		u.drawHelp(ctx, a.User, a.ViewID, m, "")
	default:
		u.replaceHelp(ctx, a.User, a.ViewID, loadingView())
		u.loadForm(ctx, a.User, a.Workspace, a.ViewID, RuleForm{Edit: rules.Edit{Channel: channel}})
	}
}
