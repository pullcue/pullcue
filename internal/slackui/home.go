package slackui

import (
	"context"
	"fmt"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// Views is what the UI asks of Slack besides the socket. slackapp.Client is
// one.
type Views interface {
	// PublishHome publishes view as the user's App Home tab.
	PublishHome(ctx context.Context, u chat.User, view slack.HomeTabViewRequest) error
	// OpenView opens a modal with a trigger.
	OpenView(ctx context.Context, trigger string, view slack.ModalViewRequest) error
	// PushView puts a modal on top of the one whose button gave the trigger.
	PushView(ctx context.Context, trigger string, view slack.ModalViewRequest) error
	// UpdateView replaces an open modal.
	UpdateView(ctx context.Context, viewID string, view slack.ModalViewRequest) error
}

// The action IDs of the App Home tab's elements.
const (
	actionConnect    = "home_connect"
	actionDisconnect = "home_disconnect"
)

// Home is what the App Home tab shows a user.
type Home struct {
	// Logins are the user's linked GitHub accounts. With none, the tab
	// offers to connect one.
	Logins []string
	// ConnectURL is a fresh link from linking.Linker.Begin, shown when the
	// user is not linked.
	ConnectURL string
}

// HomeView builds the App Home tab. A user with no link sees what Pull Cue
// does and a button that opens ConnectURL. A linked user sees their GitHub
// accounts with a Disconnect button.
func HomeView(h Home) slack.HomeTabViewRequest {
	blocks := []slack.Block{slack.NewHeaderBlock(plain("Pull Cue"))}
	if len(h.Logins) == 0 {
		connect := slack.NewButtonBlockElement(actionConnect, "", plain("Connect GitHub")).
			WithURL(h.ConnectURL).WithStyle(slack.StylePrimary)
		blocks = append(blocks,
			section("", "Pull Cue sends you a direct message when one of your pull requests needs your attention: "+
				"when it has every approval it needs, when its checks fail, and when a workflow fails after it merges."),
			section("", "Link your GitHub account to start."),
			slack.NewActionBlock("connect", connect),
			slack.NewContextBlock("", plain(fmt.Sprintf(
				"The button works once and expires in %d minutes. Open this tab again for a new one.",
				int(linking.Expiry.Minutes())))),
		)
		return slack.HomeTabViewRequest{Type: slack.VTHomeTab, Blocks: slack.Blocks{BlockSet: blocks}}
	}

	command := slackapp.CurrentSpec().Command
	disconnect := slack.NewButtonBlockElement(actionDisconnect, "", plain("Disconnect")).
		WithStyle(slack.StyleDanger).
		WithConfirm(slack.NewConfirmationBlockObject(
			plain("Disconnect GitHub?"),
			plain("Pull Cue will remove your links to GitHub and stop sending you direct messages. "+
				"You can link again with "+command+" connect."),
			plain("Disconnect"),
			plain("Cancel"),
		).WithStyle(slack.StyleDanger))
	account := section("account", "Your Slack account is linked to GitHub "+named(h.Logins)+".")
	account.Accessory = slack.NewAccessory(disconnect)

	blocks = append(blocks, account)
	return slack.HomeTabViewRequest{Type: slack.VTHomeTab, Blocks: slack.Blocks{BlockSet: blocks}}
}

// plain is plain text, with emoji names left as they are.
func plain(s string) *slack.TextBlockObject {
	return slack.NewTextBlockObject(slack.PlainTextType, s, false, false)
}

// section is a section block of plain text.
func section(blockID, text string) *slack.SectionBlock {
	return slack.NewSectionBlock(plain(text), nil, nil, slack.SectionBlockOptionBlockID(blockID))
}

// PublishHome draws a user's App Home tab from their links, with a fresh
// link to connect if they have none.
func (u *UI) PublishHome(ctx context.Context, user chat.User) error {
	links, err := u.db.LinksFor(ctx, user)
	if err != nil {
		return fmt.Errorf("reading the chat user's links: %w", err)
	}
	var h Home
	if len(links) == 0 {
		if h.ConnectURL, err = u.linker.Begin(user); err != nil {
			return fmt.Errorf("starting linking: %w", err)
		}
	} else {
		for _, l := range links {
			h.Logins = append(h.Logins, l.GitHubLogin)
		}
	}
	return u.views.PublishHome(ctx, user, HomeView(h))
}

// HomeOpened draws the App Home tab when the user opens it. Opening the
// Messages tab needs nothing.
func (u *UI) HomeOpened(ctx context.Context, h slackapp.HomeOpened) {
	if h.Tab != slackapp.TabHome {
		return
	}
	if err := u.PublishHome(ctx, h.User); err != nil {
		u.log.Error("could not publish the App Home tab", "chat_user", h.User.ID, "err", err)
	}
}

// Action handles the rule list's button and menus, and the App Home tab's
// Disconnect button, which removes the user's links and draws the tab
// again. Pressing Connect GitHub opens its link in the browser and needs
// nothing here, and nor, for now, does a button in a subscription offer.
func (u *UI) Action(ctx context.Context, a slackapp.Action) {
	switch a.ActionID {
	case actionAdd, actionRule:
		u.ruleAction(ctx, a)
	case actionDisconnect:
		logins, err := u.linker.Disconnect(ctx, a.User)
		if len(logins) > 0 {
			u.log.Info("links removed by the chat user", "chat_user", a.User.ID, "github_logins", logins)
		}
		if err != nil {
			u.log.Error("could not remove a chat user's links", "chat_user", a.User.ID, "err", err)
			return
		}
		if err := u.PublishHome(ctx, a.User); err != nil {
			u.log.Error("could not publish the App Home tab", "chat_user", a.User.ID, "err", err)
		}
	}
}
