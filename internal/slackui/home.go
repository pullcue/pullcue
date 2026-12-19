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
// Disconnect, "Subscribe to a repository", and each repository's Edit and
// Unsubscribe.
const (
	actionConnect     = "home_connect"
	actionDisconnect  = "home_disconnect"
	actionSubscribe   = "home_subscribe"
	actionEdit        = "home_edit"
	actionUnsubscribe = "home_unsubscribe"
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
	// GitHubWeb is the GitHub site the repositories' names link to, with no
	// trailing slash. Empty, the names are not links.
	GitHubWeb string
}

// HomeView builds the App Home tab. A user with no link sees what PullCue
// does and a button that opens ConnectURL. A linked user sees their GitHub
// accounts with a Disconnect button, then the subscribed repositories under
// their heading, each in a box of its own with Edit and Unsubscribe, or a
// line that says they have none, and a button to subscribe to a repository.
//
// Slack allows 100 blocks in a view, and counts only those at the top: a
// layout and the blocks inside it are one. So each repository is one block,
// and the most subscriptions take subscriptions.Limit blocks beside the five
// of the rest of the tab.
func HomeView(h Home) slack.HomeTabViewRequest {
	blocks := []slack.Block{slack.NewHeaderBlock(plain("PullCue"))}
	if len(h.Logins) == 0 {
		connect := slack.NewButtonBlockElement(actionConnect, "", plain("Connect GitHub")).
			WithURL(h.ConnectURL).WithStyle(slack.StylePrimary)
		blocks = append(blocks,
			section("", "PullCue sends you a direct message when one of your pull requests needs your attention: "+
				"when it has every approval it needs, when a reviewer requests changes, when its checks fail, and when a workflow fails after it merges."),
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
			plain("PullCue will remove your links to GitHub and stop sending you direct messages. "+
				"You can link again with "+command+" connect."),
			plain("Disconnect"),
			plain("Cancel"),
		).WithStyle(slack.StyleDanger))
	account := section("account", "Your Slack account is linked to GitHub "+named(h.Logins)+".")
	account.Accessory = slack.NewAccessory(disconnect)

	intro := "You will receive notifications from these repositories."
	if len(h.Subscriptions) == 0 {
		intro = "PullCue sends you no direct messages until you subscribe to a repository. " +
			"The first time it sees one of your pull requests in a repository you haven't decided on, it offers you a subscription."
	}
	heading := slack.NewLayoutBlock("Subscribed repositories",
		slack.NewLayoutRow(slack.NewLayoutItem(section("", intro)))).
		WithBlockID("subscriptions").WithLabelVisible(true)
	blocks = append(blocks, account, slack.NewDividerBlock(), heading)
	for _, l := range h.Subscriptions {
		blocks = append(blocks, subscriptionLayout(l, h.GitHubWeb))
	}
	blocks = append(blocks, slack.NewActionBlock("subscribe",
		slack.NewButtonBlockElement(actionSubscribe, "", plain("Subscribe to a repository")).WithStyle(slack.StylePrimary)))
	return slack.HomeTabViewRequest{Type: slack.VTHomeTab, Blocks: slack.Blocks{BlockSet: blocks}}
}

// subscriptionLayout is a subscribed repository in a box of its own, one
// layout block: its name, linked to its page on web, beside what it notifies
// about, and below them its Edit and Unsubscribe buttons. A repository that
// no installation covers now says so in place of its settings, and has only
// Unsubscribe, since saving its form would be refused. Each button's value
// is the repository's ID. Unsubscribe asks to confirm in Slack's own dialog.
func subscriptionLayout(l subscriptions.Listed, web string) *slack.LayoutBlock {
	id := l.Repository.String()
	name := subscriptionName(l.Subscription)
	shown := mrkdwnEscaper.Replace(name)
	if l.RepositoryName != "" {
		shown = link(web, name, name)
	}
	details := settingsText(l.Settings)
	if !l.Available {
		details = "*Not available*\nPullCue is no longer installed on this repository, or it was deleted. " +
			"Nothing is sent about it until it comes back."
	}
	unsubscribe := slack.NewButtonBlockElement(actionUnsubscribe, id, plain("Unsubscribe")).
		WithStyle(slack.StyleDanger).
		WithConfirm(slack.NewConfirmationBlockObject(
			plain("Unsubscribe from this repository?"),
			plain(limit("PullCue will stop sending you direct messages about your pull requests in "+name+
				" and won't offer it again. You can still subscribe with \"Subscribe to a repository\".", 300)),
			plain("Unsubscribe"),
			plain("Cancel"),
		).WithStyle(slack.StyleDanger))
	var buttons []slack.BlockElement
	if l.Available {
		buttons = append(buttons, slack.NewButtonBlockElement(actionEdit, id, plain("Edit")).WithStyle(slack.StylePrimary))
	}
	buttons = append(buttons, unsubscribe)
	return slack.NewLayoutBlock(limit(name, 150),
		slack.NewLayoutRow(
			slack.NewLayoutItem(mrkdwnSection("*"+shown+"*")).WithWidth(slack.LayoutWidthNarrow),
			slack.NewLayoutItem(mrkdwnSection(details)).WithWidth(slack.LayoutWidthWide),
		),
		slack.NewLayoutRow(
			slack.NewLayoutItem(slack.NewActionBlock("", buttons...)).
				WithWidth(slack.LayoutWidthNarrow).WithHorizontalAlignment(slack.LayoutHorizontalAlignmentEnd),
		),
	).WithBlockID(subscriptionBlock + id).WithGridLines(slack.LayoutGridLinesOuter)
}

// subscriptionName is a subscription's repository by its stored name, or by
// its ID if it has none.
func subscriptionName(s records.Subscription) string {
	if s.RepositoryName != "" {
		return s.RepositoryName
	}
	return "Repository " + s.Repository.String()
}

// maxLabelsShown is the most characters a line of labels takes in a
// repository's settings on the tab.
const maxLabelsShown = 200

// settingsText is what a subscription notifies about, in Slack's markup: a
// heading, then a line for each event switched on, or one that says none
// is, and then a line for each setting that is not the default: all checks
// rather than required ones, the labels, and how many checks and workflows
// are ignored.
func settingsText(s records.SubscriptionSettings) string {
	lines := []string{"*Notify PRs when*"}
	if s.ReviewsComplete {
		lines = append(lines, "Ready to merge")
	}
	if s.ChangesRequested {
		lines = append(lines, "Changes requested")
	}
	if s.ChecksFailed {
		lines = append(lines, "Failed checks")
	}
	if s.WorkflowFailed {
		lines = append(lines, "Failed workflow")
	}
	if len(lines) == 1 {
		lines = append(lines, "Never: every notification is switched off")
	}
	if s.ChecksFailed && !s.RequiredChecksOnly {
		lines = append(lines, "All checks, not only required ones")
	}
	if len(s.RequireLabels) > 0 {
		lines = append(lines, limit("Must have labels: "+strings.Join(escapeAll(s.RequireLabels), ", "), maxLabelsShown))
	}
	if len(s.ExcludeLabels) > 0 {
		lines = append(lines, limit("Skip if labelled: "+strings.Join(escapeAll(s.ExcludeLabels), ", "), maxLabelsShown))
	}
	lines = append(lines, counted(len(s.IgnoreChecks), "ignored check")...)
	lines = append(lines, counted(len(s.IgnoreWorkflows), "ignored workflow")...)
	return strings.Join(lines, "\n")
}

// counted is "1 thing" or "n things" for n of a thing, or nothing for none.
func counted(n int, thing string) []string {
	switch n {
	case 0:
		return nil
	case 1:
		return []string{"1 " + thing}
	}
	return []string{strconv.Itoa(n) + " " + thing + "s"}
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
		h.GitHubWeb = u.githubWeb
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
// buttons, a subscription offer's buttons and the subscription form's
// boxes. Disconnect removes
// the user's links and draws the tab again. Pressing Connect GitHub opens
// its link in the browser and needs nothing here.
func (u *UI) Action(ctx context.Context, a slackapp.Action) {
	switch a.ActionID {
	case actionAdd, actionRule:
		u.ruleAction(ctx, a)
	case actionSubscribe, actionEdit, actionUnsubscribe:
		u.homeSubscriptionAction(ctx, a)
	case subscriptions.ButtonSubscribe, subscriptions.ButtonDecline:
		u.offerAction(ctx, a)
	case inputEvents:
		u.subscriptionEventsChanged(ctx, a)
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
