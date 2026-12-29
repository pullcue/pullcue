// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/legal"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// Views is what the UI asks of Slack besides the socket. slackapp.Client is
// one.
type Views interface {
	// PublishHome publishes view as the user's App Home tab.
	PublishHome(ctx context.Context, u chat.User, view slack.HomeTabViewRequest) error
	// OpenView opens a modal with a trigger, and returns its view ID.
	OpenView(ctx context.Context, trigger string, view slack.ModalViewRequest) (string, error)
	// PushView puts a modal on top of the one whose button gave the trigger,
	// and returns its view ID.
	PushView(ctx context.Context, trigger string, view slack.ModalViewRequest) (string, error)
	// UpdateView replaces an open modal.
	UpdateView(ctx context.Context, viewID string, view slack.ModalViewRequest) error
	// UpdateExternalView replaces an open modal, named by its external ID.
	UpdateExternalView(ctx context.Context, externalID string, view slack.ModalViewRequest) error
	// UserGroups lists the user groups of a workspace, the disabled ones too. An
	// error that chat.LacksAccess reports means that the Slack App lacks the scope.
	UserGroups(ctx context.Context, workspace string) ([]chat.UserGroup, error)
}

// The action IDs of the App Home tab's elements: Connect GitHub,
// Disconnect, each account's "Edit my defaults" and "Subscribe to a
// repository", and each repository's Edit, "Use my defaults" and Unsubscribe.
const (
	actionConnect     = "home_connect"
	actionDisconnect  = "home_disconnect"
	actionSubscribe   = "home_subscribe"
	actionDefaults    = "home_defaults"
	actionEdit        = "home_edit"
	actionFollow      = "home_follow"
	actionUnsubscribe = "home_unsubscribe"
	subscriptionBlock = "subscription_"
)

// maxHomeBlocks is the most blocks Slack takes in a view. It counts only those
// at the top: a layout and the blocks inside it are one.
const maxHomeBlocks = 100

// Home is what the App Home tab shows a user.
type Home struct {
	// Accounts are the user's linked GitHub accounts. With none, the tab
	// offers to connect one.
	Accounts []HomeAccount
	// ConnectURL is a fresh link from linking.Linker.Begin, shown when the
	// user is not linked.
	ConnectURL string
	// Delivery is Slack, as the settings name it. The tab shows its boxes.
	Delivery records.DeliveryName
	// GitHubWeb is the GitHub site the repositories' names link to, with no
	// trailing slash. Empty, the names are not links.
	GitHubWeb string
}

// HomeAccount is one linked GitHub account on the App Home tab.
type HomeAccount struct {
	settings.Account
	// Repositories are those the account has on, in the order shown.
	Repositories []settings.Repository
}

// HomeView builds the App Home tab. A user with no link sees what PullCue
// does and a button that opens ConnectURL. A linked user sees their GitHub
// accounts with a Disconnect button, then a section for each: a heading, a
// button to change the account's defaults, its subscribed repositories, each in
// a box of its own with its buttons, or a line that says there are none, and a
// button to subscribe to a repository. With more than one account, the heading
// names the account.
//
// Each repository is one block, so one account's most subscriptions fit. Two
// accounts' may not: the tab then draws as many as maxHomeBlocks leaves room
// for, which with two accounts is 89, and says how many it left out. Only
// someone who has linked more than 32 accounts has too many for the tab with no
// repository drawn, and nothing is done about that.
func HomeView(h Home) slack.HomeTabViewRequest {
	blocks := []slack.Block{slack.NewHeaderBlock(plain("PullCue"))}
	if len(h.Accounts) == 0 {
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
			slack.NewContextBlock("", plain(linking.NotFoundHint)),
			legalBlock(),
		)
		return slack.HomeTabViewRequest{Type: slack.VTHomeTab, Blocks: slack.Blocks{BlockSet: blocks}}
	}

	disconnect := disconnectButton(actionDisconnect, slackapp.CurrentSpec().Command).WithStyle(slack.StyleDanger)
	logins := make([]string, len(h.Accounts))
	for i, a := range h.Accounts {
		logins[i] = a.Login
	}
	account := section("account", "Your Slack account is linked to GitHub "+named(logins)+".")
	account.Accessory = slack.NewAccessory(disconnect)

	blocks = append(blocks, account)
	// The last block is the legal line.
	room := max(0, maxHomeBlocks-1-len(blocks)-accountFrame*len(h.Accounts))
	for _, a := range h.Accounts {
		drawn := min(room, len(a.Repositories))
		room -= drawn
		blocks = append(blocks, accountBlocks(a, drawn, len(h.Accounts) > 1, h.Delivery, h.GitHubWeb)...)
	}
	blocks = append(blocks, legalBlock())
	return slack.HomeTabViewRequest{Type: slack.VTHomeTab, Blocks: slack.Blocks{BlockSet: blocks}}
}

// legalBlock is the line about copyright, warranty and licence that the tab ends
// with.
func legalBlock() *slack.ContextBlock {
	return slack.NewContextBlock("legal", slack.NewTextBlockObject(slack.MarkdownType,
		"<"+legal.Site+"|"+legal.Name+">"+legal.Copyright+legal.Terms+"<"+legal.LicenceURL+"|"+legal.Licence+">"+legal.Warranty, false, false))
}

// disconnectButton is a button that removes the user's links, after they confirm
// it in Slack's own dialog.
func disconnectButton(actionID, command string) *slack.ButtonBlockElement {
	return slack.NewButtonBlockElement(actionID, "", plain("Disconnect")).
		WithConfirm(slack.NewConfirmationBlockObject(
			plain("Disconnect GitHub?"),
			plain("PullCue will remove your links to GitHub and stop sending you direct messages. "+
				"You can link again with "+command+" connect."),
			plain("Disconnect"),
			plain("Cancel"),
		).WithStyle(slack.StyleDanger))
}

// accountFrame is how many blocks accountBlocks takes beside its repositories,
// at most: the divider, the heading, the line about those left out and the
// button to subscribe.
const accountFrame = 4

// notShown ends the line about the repositories left out of a full tab.
const notShown = " not shown, because this tab is full. To see or change the settings of one, " +
	"press Subscribe to a repository and type its name."

// accountBlocks is the section of one linked GitHub account, with the first
// drawn of its repositories. With several accounts, it says which one it is.
func accountBlocks(a HomeAccount, drawn int, several bool, d records.DeliveryName, web string) []slack.Block {
	id := a.ID.String()
	title, about, whose := "Subscribed repositories", "", "your"
	if several {
		title += " of @" + a.Login
		whose = "@" + a.Login + "'s"
		about = " about " + whose + " pull requests"
	}
	intro := "You will receive notifications from these repositories."
	if len(a.Repositories) == 0 {
		intro = "PullCue sends you no direct messages" + about + " until you subscribe to a repository. " +
			"The first time it sees one of your pull requests in a repository you haven't decided on, it offers you a subscription."
	}
	leftOut := ""
	switch left := len(a.Repositories) - drawn; {
	case left > 0 && drawn == 0:
		intro = counted(left, "repository is", "repositories are")[0] + notShown
	case left > 0:
		leftOut = counted(left, "more repository is", "more repositories are")[0] + notShown
	}
	head := section("", intro)
	head.Accessory = slack.NewAccessory(slack.NewButtonBlockElement(actionDefaults, id, plain("Edit my defaults")))
	blocks := []slack.Block{slack.NewDividerBlock(), slack.NewLayoutBlock(title,
		slack.NewLayoutRow(slack.NewLayoutItem(head))).
		WithBlockID("subscriptions_" + id).WithLabelVisible(true)}
	for _, r := range a.Repositories[:drawn] {
		blocks = append(blocks, subscriptionLayout(r, whose, d, web))
	}
	if leftOut != "" {
		blocks = append(blocks, section("left_out_"+id, leftOut))
	}
	return append(blocks, slack.NewActionBlock("subscribe_"+id,
		slack.NewButtonBlockElement(actionSubscribe, id, plain("Subscribe to a repository")).WithStyle(slack.StylePrimary)))
}

// parseAccount reads the value of "Edit my defaults" and of "Subscribe to a
// repository", which is the GitHub account the section is for.
func parseAccount(s string) (records.GitHubUserID, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return records.GitHubUserID(n), err == nil && n > 0
}

// subscriptionLayout is a subscribed repository in a box of its own, one
// layout block: its name, linked to its page on web, beside what it notifies
// about, and below them its Edit and Unsubscribe buttons, with "Use my
// defaults" between them if a box is set for it. A repository that no
// installation covers now says so in place of its settings, and has only
// Unsubscribe, since saving its form would be refused. Each button's value
// names the GitHub account and the repository. Unsubscribe asks to confirm in
// Slack's own dialog, which says whose pull requests it is about.
func subscriptionLayout(r settings.Repository, whose string, d records.DeliveryName, web string) *slack.LayoutBlock {
	value := settings.ButtonValue(r.Person, r.Repository)
	name := repositoryName(r.RepositoryName, r.Repository)
	shown := mrkdwnEscaper.Replace(name)
	if r.RepositoryName != "" {
		shown = link(web, name, name)
	}
	details := settingsText(r.Results[d], r.Filters)
	if !r.Available {
		details = "*Not available*\nPullCue is no longer installed on this repository, or it was deleted. " +
			"Nothing is sent about it until it comes back."
	}
	unsubscribe := slack.NewButtonBlockElement(actionUnsubscribe, value, plain("Unsubscribe")).
		WithStyle(slack.StyleDanger).
		WithConfirm(slack.NewConfirmationBlockObject(
			plain("Unsubscribe from this repository?"),
			plain(limit("PullCue will stop sending you direct messages about "+whose+" pull requests in "+name+
				" and won't offer it again. You can still subscribe with \"Subscribe to a repository\".", 300)),
			plain("Unsubscribe"),
			plain("Cancel"),
		).WithStyle(slack.StyleDanger))
	var buttons []slack.BlockElement
	if r.Available {
		buttons = append(buttons, slack.NewButtonBlockElement(actionEdit, value, plain("Edit")).WithStyle(slack.StylePrimary))
		if slices.ContainsFunc(r.Results[d], func(b settings.Box) bool { return b.Set }) {
			buttons = append(buttons, slack.NewButtonBlockElement(actionFollow, value, plain("Use my defaults")))
		}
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
	).WithBlockID(subscriptionBlock + value).WithGridLines(slack.LayoutGridLinesOuter)
}

// repositoryName is a repository by its stored name, or by its ID if it has
// none.
func repositoryName(name string, id records.RepositoryID) string {
	if name != "" {
		return name
	}
	return "Repository " + id.String()
}

// maxLabelsShown is the most characters a line of labels takes in a
// repository's settings on the tab.
const maxLabelsShown = 200

// settingsText is what a subscription notifies about, in Slack's markup: a
// heading, then a line for each box that is ticked, or one that says none
// is, then one that names the boxes set for this repository, if any, and then a
// line for each filter that is not the default: all checks rather than required
// ones, the labels, and how many checks and workflows are ignored.
func settingsText(boxes []settings.Box, s records.RepoFilters) string {
	on := map[records.Kind]bool{}
	set := map[records.Kind]bool{}
	for _, b := range boxes {
		on[b.Kind], set[b.Kind] = b.On, b.Set
	}
	lines := []string{"*Notify PRs when*"}
	var own []string
	for _, k := range kindLabels {
		if on[k.kind] {
			lines = append(lines, k.tab)
		}
		switch {
		case set[k.kind] && on[k.kind]:
			own = append(own, k.tab)
		case set[k.kind]:
			own = append(own, k.tab+" (off)")
		}
	}
	if len(lines) == 1 {
		lines = append(lines, "Never: every notification is switched off")
	}
	if len(own) > 0 {
		lines = append(lines, "Set for this repository: "+strings.Join(own, ", "))
	}
	if on[settings.ChecksFailed] && !s.RequiredChecksOnly {
		lines = append(lines, "All checks, not only required ones")
	}
	if len(s.RequireLabels) > 0 {
		lines = append(lines, limit("Must have labels: "+strings.Join(escapeAll(s.RequireLabels), ", "), maxLabelsShown))
	}
	if len(s.ExcludeLabels) > 0 {
		lines = append(lines, limit("Skip if labelled: "+strings.Join(escapeAll(s.ExcludeLabels), ", "), maxLabelsShown))
	}
	lines = append(lines, counted(len(s.IgnoreChecks), "ignored check", "ignored checks")...)
	lines = append(lines, counted(len(s.IgnoreWorkflows), "ignored workflow", "ignored workflows")...)
	return strings.Join(lines, "\n")
}

// counted is "1 thing" or "n things" for n of a thing, or nothing for none.
func counted(n int, thing, things string) []string {
	switch n {
	case 0:
		return nil
	case 1:
		return []string{"1 " + thing}
	}
	return []string{strconv.Itoa(n) + " " + things}
}

// plain is plain text, with emoji names left as they are.
func plain(s string) *slack.TextBlockObject {
	return slack.NewTextBlockObject(slack.PlainTextType, s, false, false)
}

// section is a section block of plain text.
func section(blockID, text string) *slack.SectionBlock {
	return slack.NewSectionBlock(plain(text), nil, nil, slack.SectionBlockOptionBlockID(blockID))
}

// PublishHome draws a user's App Home tab from their links and what each
// linked account has chosen, with a fresh link to connect if they have no
// link. The accounts are read at the same time.
func (u *UI) PublishHome(ctx context.Context, user chat.User) error {
	accounts, err := u.settings.Accounts(ctx, user)
	if err != nil {
		return fmt.Errorf("reading the chat user's links: %w", err)
	}
	h := Home{Delivery: u.delivery, GitHubWeb: u.githubWeb, Accounts: make([]HomeAccount, len(accounts))}
	if len(accounts) == 0 {
		if h.ConnectURL, err = u.linker.Begin(user); err != nil {
			return fmt.Errorf("starting linking: %w", err)
		}
	}
	errs := make([]error, len(accounts))
	var wg sync.WaitGroup
	for i, a := range accounts {
		wg.Go(func() {
			s, err := u.settings.Read(ctx, a)
			errs[i] = err
			h.Accounts[i] = HomeAccount{Account: a, Repositories: subscribed(s)}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("reading the chat user's subscriptions: %w", err)
	}
	return u.views.PublishHome(ctx, user, HomeView(h))
}

// subscribed are the repositories that are on.
func subscribed(s settings.Settings) []settings.Repository {
	var out []settings.Repository
	for _, r := range s.Repositories {
		if r.State == records.RepoOn {
			out = append(out, r)
		}
	}
	return out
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
// buttons, those of the help, a subscription offer's buttons and the subscription form's
// boxes. Disconnect removes the user's links and draws the tab again.
// Pressing Connect GitHub opens its link in the browser and needs nothing
// here.
func (u *UI) Action(ctx context.Context, a slackapp.Action) {
	switch a.ActionID {
	case actionAdd, actionRule:
		u.ruleAction(ctx, a)
	case actionSubscribe, actionDefaults, actionEdit, actionFollow, actionUnsubscribe:
		u.homeSubscriptionAction(ctx, a)
	case actionHelpDisconnect, actionHelpList, actionHelpAdd:
		u.helpAction(ctx, a)
	case settings.ButtonSubscribe, settings.ButtonDecline:
		u.offerAction(ctx, a)
	case inputEvents:
		u.subscriptionEventsChanged(ctx, a)
	case actionDisconnect:
		if _, err := u.removeLinks(ctx, a.User); err != nil {
			return
		}
		u.publishHome(ctx, a.User)
	}
}
