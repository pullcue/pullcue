package slackui

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/subscriptions"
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

// The action IDs of the App Home tab's elements: Connect GitHub,
// Disconnect, "Subscribe to a repository" and each repository's menu.
const (
	actionConnect     = "home_connect"
	actionDisconnect  = "home_disconnect"
	actionSubscribe   = "home_subscribe"
	actionSubMenu     = "home_subscription"
	menuUnsubscribe   = "unsubscribe"
	subscriptionBlock = "subscription_"
)

// Home is what the App Home tab shows a user.
type Home struct {
	// Logins are the user's linked GitHub accounts. With none, the tab
	// offers to connect one.
	Logins []string
	// ConnectURL is a fresh link from linking.Linker.Begin, shown when the
	// user is not linked.
	ConnectURL string
	// Subscriptions are the repositories a linked user is subscribed to, in
	// the order shown.
	Subscriptions []subscriptions.Listed
}

// HomeView builds the App Home tab. A user with no link sees what Pull Cue
// does and a button that opens ConnectURL. A linked user sees their GitHub
// accounts with a Disconnect button, then one section for each repository
// they are subscribed to, with a menu to edit or unsubscribe, or a line that
// says they have none, and a button to subscribe to a repository.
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

	blocks = append(blocks, account, slack.NewDividerBlock())
	if len(h.Subscriptions) == 0 {
		blocks = append(blocks, section("subscriptions", "Pull Cue sends you no direct messages until you subscribe to a repository. "+
			"The first time it sees one of your pull requests in a repository you haven't decided on, it offers you a subscription."))
	} else {
		blocks = append(blocks, mrkdwnSection("*Your repositories*\nPull Cue sends you direct messages about your pull requests in these repositories."))
		for _, l := range h.Subscriptions {
			blocks = append(blocks, subscriptionSection(l))
		}
	}
	blocks = append(blocks, slack.NewActionBlock("subscribe",
		slack.NewButtonBlockElement(actionSubscribe, "", plain("Subscribe to a repository")).WithStyle(slack.StylePrimary)))
	return slack.HomeTabViewRequest{Type: slack.VTHomeTab, Blocks: slack.Blocks{BlockSet: blocks}}
}

// subscriptionSection is one block: a subscribed repository's name and the
// summary of its settings, or for one no installation covers now a line
// that says so, with a menu of Edit and Unsubscribe. A repository that is
// not available has no Edit, since saving it would be refused. The options'
// values are edit:<repository ID> and unsubscribe:<repository ID>.
func subscriptionSection(l subscriptions.Listed) *slack.SectionBlock {
	id := l.Repository.String()
	name := "*" + mrkdwnEscaper.Replace(subscriptionName(l.Subscription)) + "*"
	var text string
	var options []*slack.OptionBlockObject
	if l.Available {
		text = name + "\n" + Summary(l.Settings)
		options = append(options, slack.NewOptionBlockObject(menuEdit+":"+id, plain("Edit"), nil))
	} else {
		text = name + " (not available)\nPull Cue is no longer installed on this repository, or it was deleted. " +
			"Nothing is sent about it until it comes back."
	}
	options = append(options, slack.NewOptionBlockObject(menuUnsubscribe+":"+id, plain("Unsubscribe"), nil))
	return slack.NewSectionBlock(slack.NewTextBlockObject(slack.MarkdownType, text, false, false), nil,
		slack.NewAccessory(slack.NewOverflowBlockElement(actionSubMenu, options...)),
		slack.SectionBlockOptionBlockID(subscriptionBlock+id))
}

// subscriptionName is a subscription's repository by its stored name, or by
// its ID if it has none.
func subscriptionName(s records.Subscription) string {
	if s.RepositoryName != "" {
		return s.RepositoryName
	}
	return "Repository " + s.Repository.String()
}

// Summary sums up a subscription's settings in a line, for example
// "Reviews · Required checks · Post-merge · 2 ignored checks".
func Summary(s records.SubscriptionSettings) string {
	var parts []string
	if s.ReviewsComplete {
		parts = append(parts, "Reviews")
	}
	if s.ChecksFailed {
		if s.RequiredChecksOnly {
			parts = append(parts, "Required checks")
		} else {
			parts = append(parts, "All checks")
		}
	}
	if s.WorkflowFailed {
		parts = append(parts, "Post-merge")
	}
	if len(parts) == 0 {
		parts = append(parts, "Nothing switched on")
	}
	for _, c := range []struct {
		n    int
		what string
	}{
		{len(s.RequireLabels), "required label"},
		{len(s.ExcludeLabels), "skip label"},
		{len(s.IgnoreChecks), "ignored check"},
		{len(s.IgnoreWorkflows), "ignored workflow"},
	} {
		switch c.n {
		case 0:
		case 1:
			parts = append(parts, "1 "+c.what)
		default:
			parts = append(parts, strconv.Itoa(c.n)+" "+c.what+"s")
		}
	}
	return strings.Join(parts, " · ")
}

// plain is plain text, with emoji names left as they are.
func plain(s string) *slack.TextBlockObject {
	return slack.NewTextBlockObject(slack.PlainTextType, s, false, false)
}

// section is a section block of plain text.
func section(blockID, text string) *slack.SectionBlock {
	return slack.NewSectionBlock(plain(text), nil, nil, slack.SectionBlockOptionBlockID(blockID))
}

// PublishHome draws a user's App Home tab from their links and
// subscriptions, with a fresh link to connect if they have no link.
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
		if h.Subscriptions, err = u.subs.List(ctx, user); err != nil {
			return fmt.Errorf("reading the chat user's subscriptions: %w", err)
		}
	}
	return u.views.PublishHome(ctx, user, HomeView(h))
}

// publishHome draws the tab again after a change, and logs a failure.
func (u *UI) publishHome(ctx context.Context, user chat.User) {
	if err := u.PublishHome(ctx, user); err != nil {
		u.log.Error("could not publish the App Home tab", "chat_user", user.ID, "err", err)
	}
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

// Action handles the rule list's button and menus, the App Home tab's
// buttons and menus, and a subscription offer's buttons. Disconnect removes
// the user's links and draws the tab again. Pressing Connect GitHub opens
// its link in the browser and needs nothing here.
func (u *UI) Action(ctx context.Context, a slackapp.Action) {
	switch a.ActionID {
	case actionAdd, actionRule:
		u.ruleAction(ctx, a)
	case actionSubscribe, actionSubMenu:
		u.homeSubscriptionAction(ctx, a)
	case subscriptions.ButtonSubscribe, subscriptions.ButtonCustomize, subscriptions.ButtonDecline:
		u.offerAction(ctx, a)
	case actionDisconnect:
		logins, err := u.linker.Disconnect(ctx, a.User)
		if len(logins) > 0 {
			u.log.Info("links removed by the chat user", "chat_user", a.User.ID, "github_logins", logins)
		}
		if err != nil {
			u.log.Error("could not remove a chat user's links", "chat_user", a.User.ID, "err", err)
			return
		}
		u.publishHome(ctx, a.User)
	}
}
