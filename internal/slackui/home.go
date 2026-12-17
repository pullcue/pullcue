package slackui

import (
	"context"
	"fmt"
	"slices"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/records"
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
	actionEvents     = "home_events"
	actionChecks     = "home_checks"
)

// The values of the App Home tab's options.
const (
	optionReviewsComplete = "reviews_complete"
	optionChecksFailed    = "checks_failed"
	optionWorkflowFailed  = "workflow_failed"
	optionRequiredChecks  = "required"
	optionAllChecks       = "all"
)

// Home is what the App Home tab shows a user.
type Home struct {
	// Logins are the user's linked GitHub accounts. With none, the tab
	// offers to connect one.
	Logins []string
	// Subscriptions are shown when the user is linked.
	Subscriptions records.Subscriptions
	// ConnectURL is a fresh link from linking.Linker.Begin, shown when the
	// user is not linked.
	ConnectURL string
}

// HomeView builds the App Home tab. A user with no link sees what Pull Cue
// does and a button that opens ConnectURL. A linked user sees their GitHub
// accounts with a Disconnect button, a checkbox for each event, and the
// choice between required checks and all checks.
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

	events := []*slack.OptionBlockObject{
		option(optionReviewsComplete, "Reviews complete", "Your pull request has every approval it needs"),
		option(optionChecksFailed, "Checks failed", "A check fails on your pull request's latest commit"),
		option(optionWorkflowFailed, "Post-merge workflow failed", "A workflow fails on the merge commit after your pull request merges"),
	}
	checkboxes := slack.NewCheckboxGroupsBlockElement(actionEvents, events...)
	for i, on := range []bool{h.Subscriptions.ReviewsComplete, h.Subscriptions.ChecksFailed, h.Subscriptions.WorkflowFailed} {
		if on {
			checkboxes.InitialOptions = append(checkboxes.InitialOptions, events[i])
		}
	}

	checks := []*slack.OptionBlockObject{
		option(optionRequiredChecks, "Required checks only", "The checks the base branch requires before merging"),
		option(optionAllChecks, "All checks", ""),
	}
	radio := slack.NewRadioButtonsBlockElement(actionChecks, checks...)
	radio.InitialOption = checks[1]
	if h.Subscriptions.RequiredChecksOnly {
		radio.InitialOption = checks[0]
	}

	blocks = append(blocks,
		account,
		slack.NewDividerBlock(),
		slack.NewHeaderBlock(plain("Direct messages")),
		section("", "Pull Cue sends you a direct message about your own pull requests, in every repository it can see. Choose when:"),
		slack.NewActionBlock("events", checkboxes),
		section("", "Which checks count for checks failed:"),
		slack.NewActionBlock("checks", radio),
	)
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

// option is a checkbox or radio button, with a description if one is given.
func option(value, text, description string) *slack.OptionBlockObject {
	var desc *slack.TextBlockObject
	if description != "" {
		desc = plain(description)
	}
	return slack.NewOptionBlockObject(value, plain(text), desc)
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
		if h.Subscriptions, err = u.db.Subscriptions(ctx, user); err != nil {
			return fmt.Errorf("reading the chat user's subscriptions: %w", err)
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

// Action handles the buttons of the rule list, and the App Home tab's
// elements. On the tab, a checkbox or the choice of checks changes the
// user's subscriptions, and Disconnect removes their links. Each then draws
// the tab again. Pressing Connect GitHub opens its link in the browser and
// needs nothing here.
func (u *UI) Action(ctx context.Context, a slackapp.Action) {
	switch a.ActionID {
	case actionAdd, actionEdit, actionDelete:
		u.ruleAction(ctx, a)
		return
	case actionEvents:
		u.changeSubscriptions(ctx, a.User, func(s *records.Subscriptions) {
			s.ReviewsComplete = slices.Contains(a.Selected, optionReviewsComplete)
			s.ChecksFailed = slices.Contains(a.Selected, optionChecksFailed)
			s.WorkflowFailed = slices.Contains(a.Selected, optionWorkflowFailed)
		})
	case actionChecks:
		switch a.Value {
		case optionRequiredChecks:
			u.changeSubscriptions(ctx, a.User, func(s *records.Subscriptions) { s.RequiredChecksOnly = true })
		case optionAllChecks:
			u.changeSubscriptions(ctx, a.User, func(s *records.Subscriptions) { s.RequiredChecksOnly = false })
		default:
			return
		}
	case actionDisconnect:
		logins, err := u.linker.Disconnect(ctx, a.User)
		if len(logins) > 0 {
			u.log.Info("links removed by the chat user", "chat_user", a.User.ID, "github_logins", logins)
		}
		if err != nil {
			u.log.Error("could not remove a chat user's links", "chat_user", a.User.ID, "err", err)
			return
		}
	default:
		return
	}
	if err := u.PublishHome(ctx, a.User); err != nil {
		u.log.Error("could not publish the App Home tab", "chat_user", a.User.ID, "err", err)
	}
}

// changeSubscriptions reads a user's subscriptions, applies change and
// writes them back.
func (u *UI) changeSubscriptions(ctx context.Context, user chat.User, change func(*records.Subscriptions)) {
	s, err := u.db.Subscriptions(ctx, user)
	if err == nil {
		change(&s)
		err = u.db.PutSubscriptions(ctx, user, s)
	}
	if err != nil {
		u.log.Error("could not change a chat user's subscriptions", "chat_user", user.ID, "err", err)
		return
	}
	u.log.Info("subscriptions changed by the chat user", "chat_user", user.ID,
		"reviews_complete", s.ReviewsComplete, "checks_failed", s.ChecksFailed,
		"required_checks_only", s.RequiredChecksOnly, "workflow_failed", s.WorkflowFailed)
}
