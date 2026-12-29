// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

//go:build live

package slackui

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// These tests publish made-up views to PULLCUE_LIVE_USER's App Home tab, so
// that Slack validates their blocks. Afterwards, restore the user's real tab
// with the development tool's home command.

// liveHome returns a client built from the configuration in the repository
// root, so that no token passes through whoever runs the test, and the user
// whose tab it publishes.
func liveHome(t *testing.T) (*slackapp.Client, chat.User) {
	t.Helper()
	userID := os.Getenv("PULLCUE_LIVE_USER")
	if userID == "" {
		t.Skip("PULLCUE_LIVE_USER is not set")
	}
	cfg, _, err := config.Load("../..", os.Environ())
	if err != nil {
		t.Fatalf("loading the configuration: %v", err)
	}
	if !cfg.Slack.BotToken.IsSet() {
		t.Skip("the Slack bot token is not set")
	}
	return slackapp.NewClient(cfg.Slack.BotToken.Reveal(), ""), chat.User{ID: userID}
}

// TestLiveHomeFifty publishes the tab of a user with two accounts, each with
// the most subscriptions, with the longest names, half of them not available.
// The tab draws the 89 that fit. Each is a layout of four blocks, which Slack
// does not count against its 100 blocks: only those at the top count. The test
// checks that too, since the tab relies on it: 100 layouts of 15 blocks each
// are accepted, and 101 blocks are not.
func TestLiveHomeFifty(t *testing.T) {
	c, user := liveHome(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	v := HomeView(home(fifty(), ofWork(fifty())))
	t.Logf("%d blocks", len(v.Blocks.BlockSet))
	if err := c.PublishHome(ctx, user, v); err != nil {
		t.Fatalf("views.publish: %v", err)
	}

	layouts := func(n int) slack.HomeTabViewRequest {
		var blocks []slack.Block
		for i := range n {
			l := slack.NewLayoutBlock(fmt.Sprint("Layout ", i))
			for r := range 5 {
				row := slack.NewLayoutRow()
				for j := range 3 {
					row.AddItem(slack.NewLayoutItem(section(fmt.Sprintf("b%d_%d_%d", i, r, j), "TestLiveHomeFifty")))
				}
				l.AddRow(row)
			}
			blocks = append(blocks, l)
		}
		return slack.HomeTabViewRequest{Type: slack.VTHomeTab, Blocks: slack.Blocks{BlockSet: blocks}}
	}
	if err := c.PublishHome(ctx, user, layouts(100)); err != nil {
		t.Errorf("100 layouts of 15 blocks: %v", err)
	}
	if err := c.PublishHome(ctx, user, layouts(101)); err == nil {
		t.Error("101 blocks were accepted")
	}
}

// TestLiveHomeSeveral publishes the tab of a user with a few subscriptions
// with different settings, one not available.
func TestLiveHomeSeveral(t *testing.T) {
	c, user := liveHome(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	v := HomeView(home(several()))
	if err := c.PublishHome(ctx, user, v); err != nil {
		t.Fatalf("views.publish: %v", err)
	}
}

// TestLiveSubscriptionViews publishes the blocks of the subscription form,
// each once as the tab: new with every field, edited with a notice and every
// field, edited with the workflow field hidden and its boxes marked as set for
// the repository, and new with both the checks and workflow fields hidden.
// Then the form of an account's defaults.
func TestLiveSubscriptionViews(t *testing.T) {
	c, user := liveHome(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	already := editForm(chosen(apiRepo, "acme/api", nil, customFilters()))
	already.Already = true
	neither := newForm()
	neither.Ticks = ticks(true, true, false, false)
	for name, v := range map[string]slack.ModalViewRequest{
		"new":                             SubscriptionFormView(newForm()),
		"edit":                            SubscriptionFormView(already),
		"edit, workflow hidden":           SubscriptionFormView(editForm(customRepo())),
		"new, checks and workflow hidden": SubscriptionFormView(neither),
		"defaults":                        DefaultsFormView(newForm()),
	} {
		t.Run(name, func(t *testing.T) {
			if err := c.PublishHome(ctx, user, slack.HomeTabViewRequest{Blocks: v.Blocks}); err != nil {
				t.Fatalf("views.publish: %v", err)
			}
		})
	}
}

// TestLiveOfferCards DMs PULLCUE_LIVE_USER a subscription offer and edits
// it to each of its answers in turn, ending on a refusal, so that Slack
// validates each card, the subscribe icon and the link to the App Home tab.
// Each names this test. The repository is acme/api's made-up ID with a real
// name, so a press of the last card's buttons changes nothing that matters.
func TestLiveOfferCards(t *testing.T) {
	c, user := liveHome(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := c.CheckInstall(ctx); err != nil {
		t.Fatalf("auth.test: %v", err)
	}
	if _, err := c.CheckApp(ctx); err != nil {
		t.Fatalf("bots.info: %v", err)
	}
	const name, web = "pullcue/sandbox", "https://github.com"
	signed := func(m chat.Message, what string) chat.Message {
		m.Lines = append(m.Lines, chat.Line{chat.Text("Sent by TestLiveOfferCards: " + what)})
		return m
	}
	ref, err := c.DM(ctx, user, signed(settings.OfferMessage(octocat.ID, records.PullRequest{Repository: name,
		Ref: records.PRRef{Repository: apiRepo, Number: 1}}, web), "the offer"))
	if err != nil {
		t.Fatalf("the offer: %v", err)
	}
	for _, step := range []struct {
		what string
		msg  chat.Message
	}{
		{"ignored", settings.OfferAnswered(records.PersonRepo{Repository: apiRepo, RepositoryName: name,
			State: records.RepoIgnored}, web)},
		{"subscribed", settings.OfferAnswered(records.PersonRepo{Repository: apiRepo, RepositoryName: name,
			State: records.RepoOn}, web)},
		{"refused", settings.OfferRefused(name, octocat.ID, apiRepo,
			&settings.Refusal{Reason: settings.ReasonLimit, Message: settings.MsgLimit}, web)},
	} {
		if err := c.Edit(ctx, ref, signed(step.msg, "edited to "+step.what)); err != nil {
			t.Fatalf("editing to %s: %v", step.what, err)
		}
		t.Logf("edited to %s", step.what)
	}
}

// TestLiveHelpViews publishes the blocks of the popup that /pullcue opens, each
// once as the tab: as it loads, for a user with no link and for one with a link.
func TestLiveHelpViews(t *testing.T) {
	c, user := liveHome(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	linked := Help{Links: []records.Link{{GitHubUserID: 583231, GitHubLogin: "octocat"}},
		Channel: devChannel, Rules: []records.Rule{ruleFor("acme/api", "acme/web"), ruleFor("acme/docs")}}
	for _, v := range []struct {
		name string
		view slack.ModalViewRequest
	}{
		{"loading", loadingHelp("/pullcue")},
		{"no link", HelpView(Help{ConnectURL: "https://github.com/login/oauth/authorize", Channel: devChannel}, "/pullcue")},
		{"linked", HelpView(linked, "/pullcue")},
	} {
		t.Run(v.name, func(t *testing.T) {
			if err := c.PublishHome(ctx, user, slack.HomeTabViewRequest{Blocks: v.view.Blocks}); err != nil {
				t.Fatalf("views.publish: %v", err)
			}
		})
	}
}
