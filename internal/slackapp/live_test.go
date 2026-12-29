// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

//go:build live

package slackapp

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/config"
)

// liveClient returns a client built from the configuration in the
// repository root, so that no token passes through whoever runs the test.
func liveClient(t *testing.T) *Client {
	t.Helper()
	cfg, _, err := config.Load("../..", os.Environ())
	if err != nil {
		t.Fatalf("loading the configuration: %v", err)
	}
	if !cfg.Slack.BotToken.IsSet() {
		t.Skip("the Slack bot token is not set")
	}
	return NewClient(cfg.Slack.BotToken.Reveal(), "")
}

// liveEnv returns a variable the test needs, and skips the test without it.
func liveEnv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Skipf("%s is not set", name)
	}
	return v
}

// TestLiveSender posts in PULLCUE_LIVE_CHANNEL and DMs PULLCUE_LIVE_USER.
// Every message names this test. Read the results in Slack.
func TestLiveSender(t *testing.T) {
	channel := chat.Channel{ID: liveEnv(t, "PULLCUE_LIVE_CHANNEL")}
	userID := liveEnv(t, "PULLCUE_LIVE_USER")
	c := liveClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	inst, err := c.CheckInstall(ctx)
	if err != nil {
		t.Fatalf("auth.test: %v", err)
	}
	t.Logf("install: %s, team %s, enterprise %q, bot user %s", inst.Model(), inst.TeamID, inst.EnterpriseID, inst.BotUserID)
	tenant := inst.TeamID
	if inst.EnterpriseID != "" {
		tenant = inst.EnterpriseID
	}
	user := chat.User{Tenant: tenant, ID: userID}

	name, err := c.DisplayName(ctx, user)
	if err != nil || name == "" {
		t.Errorf("display name: %q, %v", name, err)
	}
	t.Logf("display name of %s: %q", userID, name)
	handle, err := c.Handle(ctx, user)
	if err != nil || handle == "" {
		t.Errorf("handle: %q, %v", handle, err)
	}
	t.Logf("handle of %s: %q", userID, handle)
	if ok, err := c.CanPost(ctx, channel); !ok || err != nil {
		t.Errorf("CanPost: %v, %v", ok, err)
	}

	run := time.Now().UTC().Format(time.RFC3339)
	head := func(what string) chat.Line {
		return chat.Line{chat.Text("TestLiveSender (slackapp live test, " + run + "): " + what)}
	}

	post, err := c.Post(ctx, channel, chat.NewMessage(
		head("a post with a link and a mention"),
		chat.Line{
			chat.Text("Link: "), chat.Link("https://github.com/pullcue/sandbox", "pullcue/sandbox"),
			chat.Text(", mention: "), chat.MentionUser(user),
			chat.Text(", escaped: a < b & c > d"),
		},
	))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	t.Logf("post: %s", post)

	reply, err := c.Reply(ctx, post, chat.NewMessage(head("a reply in the thread")), false)
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	t.Logf("reply: %s", reply)

	broadcast, err := c.Reply(ctx, post, chat.NewMessage(head("a reply in the thread, also sent to the channel")), true)
	if err != nil {
		t.Fatalf("reply also in the channel: %v", err)
	}
	t.Logf("reply also in the channel: %s", broadcast)

	if err := c.Edit(ctx, post, chat.NewMessage(
		head("a post with a link and a mention, edited"),
		chat.Line{
			chat.Text("Link: "), chat.Link("https://github.com/pullcue/sandbox", "pullcue/sandbox"),
			chat.Text(", mention: "), chat.MentionUser(user),
			chat.Text(", escaped: a < b & c > d"),
		},
	)); err != nil {
		t.Fatalf("edit: %v", err)
	}

	for i := range 2 {
		if err := c.React(ctx, post, "white_check_mark"); err != nil {
			t.Fatalf("reaction %d: %v", i+1, err)
		}
	}

	dm, err := c.DM(ctx, user, chat.NewMessage(head("a DM")))
	if err != nil {
		t.Fatalf("DM: %v", err)
	}
	t.Logf("DM: %s", dm)
	if dm[0] != 'D' {
		t.Errorf("the DM's reference %s does not name a DM conversation", dm)
	}
	if err := c.Edit(ctx, dm, chat.NewMessage(head("a DM, edited"))); err != nil {
		t.Fatalf("editing the DM: %v", err)
	}

	// A message that does not exist is a permanent failure.
	err = c.React(ctx, chat.MessageRef(channel.ID+"/1000000000.000001"), "white_check_mark")
	if !chat.IsPermanent(err) {
		t.Errorf("a reaction to a missing message: %v, want a permanent error", err)
	}
}

// TestLiveMembership only reads. It asks whether the bot is a member of
// PULLCUE_LIVE_CHANNEL, where it must be, and of PULLCUE_LIVE_OTHER_CHANNEL,
// where it must not be.
func TestLiveMembership(t *testing.T) {
	member := chat.Channel{ID: liveEnv(t, "PULLCUE_LIVE_CHANNEL")}
	other := chat.Channel{ID: liveEnv(t, "PULLCUE_LIVE_OTHER_CHANNEL")}
	c := liveClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	for _, tt := range []struct {
		channel chat.Channel
		want    bool
	}{{member, true}, {other, false}} {
		start := time.Now()
		ok, err := c.CanPost(ctx, tt.channel)
		t.Logf("CanPost(%s) = %v, %v in %s", tt.channel.ID, ok, err, time.Since(start).Round(time.Millisecond))
		if err != nil {
			t.Errorf("CanPost(%s): %v", tt.channel.ID, err)
		} else if ok != tt.want {
			t.Errorf("CanPost(%s) = %v, want %v", tt.channel.ID, ok, tt.want)
		}
	}
}

// TestLiveCheck checks the development app's two tokens, then the same
// tokens swapped and cut short. It only reads, and logs no token.
func TestLiveCheck(t *testing.T) {
	cfg, _, err := config.Load("../..", os.Environ())
	if err != nil {
		t.Fatalf("loading the configuration: %v", err)
	}
	if !cfg.Slack.BotToken.IsSet() || !cfg.Slack.AppToken.IsSet() {
		t.Skip("the Slack tokens are not set")
	}
	bot, app := cfg.Slack.BotToken.Reveal(), cfg.Slack.AppToken.Reveal()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	c := CheckTokens(ctx, "", bot, app, CurrentSpec())
	t.Logf("bot: accepted %v, err %v; app-level: accepted %v, err %v", c.Bot.Accepted(), c.Bot.Err, c.App.Accepted(), c.App.Err)
	t.Logf("%s, workspace %q (%s), bot %q (%s), app %s, the app-level token's app %s, scopes %q, missing %q, problems %q",
		c.Install.Model(), c.Workspace, c.Install.TeamID, c.BotName, c.Install.BotUserID, c.AppID, c.TokenAppID,
		c.Scopes, c.MissingScopes, c.Problems())
	if !c.Working() || c.Install.Model() != "workspace install" || c.Workspace == "" || c.BotName == "" {
		t.Errorf("the development tokens: %+v", c)
	}
	if c.Scopes == nil {
		t.Error("Slack reported no scopes")
	}
	if c.AppID == "" || c.TokenAppID != c.AppID {
		t.Errorf("the bot's app %q, the app-level token's app %q", c.AppID, c.TokenAppID)
	}

	swapped := CheckTokens(ctx, "", app, bot, CurrentSpec())
	t.Logf("swapped: bot %v (%q), app-level %v (%q)", swapped.Bot.Err, swapped.Bot.Reason, swapped.App.Err, swapped.App.Reason)
	if swapped.Bot.Reason != swappedBot || swapped.App.Reason != swappedApp {
		t.Errorf("swapped: %+v", swapped)
	}

	short := CheckTokens(ctx, "", bot[:len(bot)-4], app[:len(app)-4], CurrentSpec())
	t.Logf("cut short: bot %v, app-level %v", short.Bot.Err, short.App.Err)
	if short.Bot.Reason != unknownBot || short.App.Reason != unknownApp {
		t.Errorf("cut short: %+v", short)
	}
}
