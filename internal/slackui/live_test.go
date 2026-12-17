//go:build live

package slackui

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/subscriptions"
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

// TestLiveHomeFifty publishes the tab of a user with two accounts and the
// most subscriptions, with the longest names, half of them not available.
func TestLiveHomeFifty(t *testing.T) {
	c, user := liveHome(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	v := HomeView(Home{Logins: []string{"octocat", "octocat-work"}, Subscriptions: fifty()})
	t.Logf("%d blocks", len(v.Blocks.BlockSet))
	if err := c.PublishHome(ctx, user, v); err != nil {
		t.Fatalf("views.publish: %v", err)
	}
}

// TestLiveSubscriptionViews publishes the blocks of the subscription form,
// new and edited with a notice, and of the view that confirms an
// unsubscribe, each once as the tab.
func TestLiveSubscriptionViews(t *testing.T) {
	c, user := liveHome(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for name, v := range map[string]slack.ModalViewRequest{
		"new": SubscriptionFormView(SubscriptionForm{Edit: subscriptions.EditOf(0, subscriptions.Defaults())}),
		"edit": SubscriptionFormView(SubscriptionForm{Edit: subscriptions.EditOf(apiRepo, customSettings()), Name: "acme/api",
			Subscribed: true, Notice: "You are subscribed to acme/api already. These are its settings."}),
		"unsubscribe": UnsubscribeView(records.Subscription{Repository: apiRepo, RepositoryName: "acme/api"}),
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
	ref, err := c.DM(ctx, user, signed(subscriptions.OfferMessage(records.PullRequest{Repository: name,
		Ref: records.PRRef{Repository: apiRepo, Number: 1}}, web), "the offer"))
	if err != nil {
		t.Fatalf("the offer: %v", err)
	}
	for _, step := range []struct {
		what string
		msg  chat.Message
	}{
		{"ignored", subscriptions.OfferAnswered(records.Subscription{Repository: apiRepo, RepositoryName: name,
			State: records.SubscriptionDeclined}, web)},
		{"subscribed", subscriptions.OfferAnswered(records.Subscription{Repository: apiRepo, RepositoryName: name,
			State: records.SubscriptionSubscribed}, web)},
		{"refused", subscriptions.OfferRefused(name, apiRepo, subscriptions.MsgLimit, web)},
	} {
		if err := c.Edit(ctx, ref, signed(step.msg, "edited to "+step.what)); err != nil {
			t.Fatalf("editing to %s: %v", step.what, err)
		}
		t.Logf("edited to %s", step.what)
	}
}
