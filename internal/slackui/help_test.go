// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/rules"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
)

// helpPart is one of the popup's parts, between two dividers.
type helpPart struct {
	text, small string
	buttons     []*slack.ButtonBlockElement
}

// names are the part's buttons, with a star on a green one.
func (p helpPart) names() string {
	var out []string
	for _, b := range p.buttons {
		s := b.Text.Text
		if b.Style == slack.StylePrimary {
			s += "*"
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

// helpParts returns the popup's two parts, the account's and the channel's. The
// account's comes first if it has a button to connect.
func helpParts(t *testing.T, v slack.ModalViewRequest) (account, channel helpPart) {
	t.Helper()
	var parts []helpPart
	for _, b := range v.Blocks.BlockSet {
		if _, ok := b.(*slack.DividerBlock); ok {
			parts = append(parts, helpPart{})
		}
		if len(parts) == 0 {
			continue
		}
		p := &parts[len(parts)-1]
		switch b := b.(type) {
		case *slack.SectionBlock:
			p.text += b.Text.Text
		case *slack.ActionBlock:
			for _, e := range b.Elements.ElementSet {
				p.buttons = append(p.buttons, e.(*slack.ButtonBlockElement))
			}
		case *slack.ContextBlock:
			p.small += b.ContextElements.Elements[0].(*slack.TextBlockObject).Text
		}
	}
	if len(parts) != 3 {
		t.Fatalf("%d parts in %q, want the account, the channel and the commands", len(parts), v.Title.Text)
	}
	account, channel = parts[1], parts[0]
	if strings.HasPrefix(channel.names(), "Connect") {
		account, channel = channel, account
	}
	if !strings.HasPrefix(account.text, "*Your GitHub account*\n") {
		t.Errorf("the account's part says %q", account.text)
	}
	return account, channel
}

// ruleFor is a rule of devChannel for repositories.
func ruleFor(names ...string) records.Rule {
	r := records.Rule{Channel: devChannel}
	for i, n := range names {
		r.Repositories = append(r.Repositories, records.RuleRepository{ID: records.RepositoryID(i + 1), Name: n})
	}
	return r
}

func TestHelpView(t *testing.T) {
	linked := []records.Link{{GitHubUserID: 583231, GitHubLogin: "octocat"}}
	golden(t, "help.unlinked.json", HelpView(Help{ConnectURL: "https://pullcue.example/github/connect", Channel: devChannel}, "/pullcue"))
	golden(t, "help.linked.json", HelpView(Help{Links: linked, Channel: devChannel,
		Rules: []records.Rule{ruleFor("acme/api", "acme/web"), ruleFor("acme/docs")}, Notice: "Something went wrong."}, "/pullcue"))

	many := make([]records.Rule, rules.Limit)
	for i := range many {
		many[i] = ruleFor(fmt.Sprintf("acme/r%d", i), "acme/api")
	}
	const octocat = "*Your GitHub account*\nLinked to @octocat."
	for name, tt := range map[string]struct {
		h                       Help
		account, accountButtons string
		channel, buttons, small string
	}{
		"no link": {
			h:       Help{ConnectURL: "https://pullcue.example/github/connect"},
			account: "*Your GitHub account*\nNot linked yet. Link it to get direct messages about your pull requests and to add channel notifications.", accountButtons: "Connect GitHub*",
			channel: "*This channel*\nNo notifications yet. Add one to have PullCue post pull requests here.", buttons: "List notifications, Add a notification",
		},
		"one rule": {
			h:       Help{Links: linked, Rules: []records.Rule{ruleFor("acme/api")}},
			account: octocat, accountButtons: "Disconnect",
			channel: "*This channel*\n1 notification is set up here, for pull requests in acme/api.", buttons: "List notifications, Add a notification*",
		},
		"full": {
			h:       Help{Links: append(slices.Clone(linked), records.Link{GitHubUserID: 2, GitHubLogin: "octocat-work"}), Rules: many},
			account: "*Your GitHub account*\nLinked to @octocat and @octocat-work.", accountButtons: "Disconnect",
			channel: "*This channel*\n5 notifications are set up here, for pull requests in acme/r0, acme/api, acme/r1 and 3 more repositories.", buttons: "List notifications",
			small: rules.LimitMessage(5),
		},
		"direct message": {
			h:       Help{Links: linked, Direct: true},
			account: octocat, accountButtons: "Disconnect",
			channel: "*Channels*\nRun /pullcue in a channel to see its notifications or to add one.",
		},
		"not in the channel": {
			h:       Help{Links: linked, Absent: true, Rules: many},
			account: octocat, accountButtons: "Disconnect",
			channel: "*This channel*\nPullCue is not in this channel. Run /invite @PullCue so that it can post here, then run /pullcue again.",
		},
	} {
		t.Run(name, func(t *testing.T) {
			tt.h.Channel = devChannel
			account, channel := helpParts(t, HelpView(tt.h, "/pullcue"))
			for _, c := range [][3]string{
				{"account", account.text, tt.account},
				{"account buttons", account.names(), tt.accountButtons},
				{"channel", channel.text, tt.channel},
				{"buttons", channel.names(), tt.buttons},
				{"small text", channel.small, tt.small},
			} {
				if c[1] != c[2] {
					t.Errorf("%s = %q, want %q", c[0], c[1], c[2])
				}
			}
		})
	}
}

// helpOpened checks that the popup opened as it loads, and was then drawn, and
// returns what was drawn.
func (f fixture) helpOpened(t *testing.T) slack.ModalViewRequest {
	t.Helper()
	c := f.slack.expect(t, "views.open", "views.update")
	if v := c[0].view(t); v.Title.Text != "Loading PullCue…" || v.CallbackID != callbackWaiting ||
		!slices.Equal(sections(v), []string{"PullCue is looking up your GitHub account and this channel's notifications."}) ||
		under(v)[""] != "This usually takes a few seconds. If nothing changes after a minute, close this and run /pullcue again." {
		t.Errorf("opened as %s", c[0].View)
	}
	if c[1].ViewID != "VNEW" {
		t.Errorf("updated %q, want the view that was opened", c[1].ViewID)
	}
	return c[1].view(t)
}

func TestHelp(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	for _, text := range []string{"", "   ", "help", "conect", "list-rules", "rules", "connectx", "?"} {
		if got := f.command(command(alice, text)).PlainText(); got != "" {
			t.Errorf("%q gave %q", text, got)
		}
		account, channel := helpParts(t, f.helpOpened(t))
		if a, c := account.names(), channel.names(); a != "Connect GitHub*" || c != "List notifications, Add a notification" {
			t.Errorf("%q gave the buttons %q and %q", text, a, c)
		}
		if b := account.buttons[0]; !strings.HasPrefix(b.URL, connectPage) {
			t.Errorf("Connect GitHub opens %q", b.URL)
		}
	}

	f.link(t, alice, 101, "octocat")
	f.seed(t, ruleFor("acme/api"))
	f.command(command(alice, ""))
	account, channel := helpParts(t, f.helpOpened(t))
	if !strings.HasSuffix(account.text, "Linked to @octocat.") || !strings.Contains(channel.text, "1 notification is set up") {
		t.Errorf("drew %q and %q", account.text, channel.text)
	}

	direct := inChannel(alice, "", true)
	f.command(direct)
	v := f.helpOpened(t)
	if _, channel := helpParts(t, v); !strings.HasPrefix(channel.text, "*Channels*") || channel.names() != "" {
		t.Errorf("in a direct message: %q with %q", channel.text, channel.names())
	}

	f.dir.NoPost = map[chat.Channel]bool{devChannel: true}
	f.command(command(alice, ""))
	if _, channel := helpParts(t, f.helpOpened(t)); !strings.Contains(channel.text, "PullCue is not in this channel.") {
		t.Errorf("where PullCue is not: %q", channel.text)
	}
}

// A popup that does not open leaves the user with the help as text, and one that
// cannot be filled in says so.
func TestHelpFailures(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.slack.failWith("views.open", "expired_trigger_id")
	if got := f.command(command(alice, "")).PlainText(); got != helpMessage {
		t.Errorf("got %q", got)
	}
	f.slack.expect(t, "views.open")

	f = newFixture(t, failingStore{store.NewMemory()})
	if got := f.command(command(alice, "")).PlainText(); got != "" {
		t.Errorf("got %q", got)
	}
	v := f.slack.expect(t, "views.open", "views.update")[1].view(t)
	if v.CallbackID != callbackResult || !slices.Equal(alerts(v), []string{msgHelpFailed}) {
		t.Errorf("drew %+v", v)
	}

	// Closing the popup while it loads is no error.
	f = newFixture(t, store.NewMemory())
	f.slack.failWith("views.update", "not_found")
	f.command(command(alice, ""))
	f.slack.expect(t, "views.open", "views.update")
	if strings.Contains(f.log.String(), "level=ERROR") {
		t.Errorf("logged an error: %s", f.log)
	}
}

// noDeletes fails every Delete.
type noDeletes struct{ store.Store }

func (noDeletes) Delete(context.Context, string) error { return errors.New("the store is down") }

// alerts are the texts of a view's alert blocks.
func alerts(v slack.ModalViewRequest) []string {
	var out []string
	for _, b := range v.Blocks.BlockSet {
		if a, ok := b.(*slack.AlertBlock); ok {
			out = append(out, a.Text.Text)
		}
	}
	return out
}

// press presses one of the popup's buttons.
func (f fixture) press(actionID string, m metadata) {
	f.ui.Action(ctx, slackapp.Action{User: alice, ViewID: "VHELP", ActionID: actionID, PrivateMetadata: m.encode(), Trigger: "T-BTN"})
}

func TestHelpButtons(t *testing.T) {
	here := metadata{Channel: devChannel.ID}

	t.Run("list", func(t *testing.T) {
		f := newFixture(t, store.NewMemory())
		f.press(actionHelpList, here)
		c := f.slack.expect(t, "views.update")[0]
		if c.ViewID != "VHELP" || c.view(t).CallbackID != callbackList {
			t.Errorf("updated %s with %s", c.ViewID, c.View)
		}
	})
	t.Run("add", func(t *testing.T) {
		f := newFixture(t, store.NewMemory())
		f.link(t, alice, 101, "octocat")
		f.press(actionHelpAdd, here)
		c := f.slack.expect(t, "views.update", "views.update")
		if v := c[0].view(t); c[0].ViewID != "VHELP" || v.CallbackID != callbackWaiting {
			t.Errorf("first drew %s in %s", c[0].View, c[0].ViewID)
		}
		v := c[1].view(t)
		m, err := readMetadata(v.PrivateMetadata)
		if c[1].ViewID != "VHELP" || v.CallbackID != callbackForm || err != nil || m != here {
			t.Errorf("then drew %s in %s", c[1].View, c[1].ViewID)
		}
	})
	t.Run("add with no link", func(t *testing.T) {
		f := newFixture(t, store.NewMemory())
		f.press(actionHelpAdd, here)
		c := f.slack.expect(t, "views.push", "views.update")
		if v := c[0].view(t); c[0].Trigger != "T-BTN" || v.CallbackID != callbackConnect ||
			sections(v)[1] != "Close this and press Connect GitHub, then add the notification." {
			t.Errorf("pushed %s", c[0].View)
		}
		// The popup beneath gets a fresh link.
		if account, _ := helpParts(t, c[1].view(t)); c[1].ViewID != "VHELP" || account.names() != "Connect GitHub*" {
			t.Errorf("drew %s in %s", c[1].View, c[1].ViewID)
		}
	})
	t.Run("add in a full channel", func(t *testing.T) {
		f := newFixture(t, store.NewMemory())
		f.link(t, alice, 101, "octocat")
		for range rules.Limit {
			f.seed(t, ruleFor("acme/api"))
		}
		f.press(actionHelpAdd, here)
		if _, channel := helpParts(t, f.slack.expect(t, "views.update")[0].view(t)); channel.small != rules.LimitMessage(rules.Limit) {
			t.Errorf("drew %q", channel.small)
		}
	})
	t.Run("disconnect", func(t *testing.T) {
		f := newFixture(t, store.NewMemory())
		f.link(t, alice, 101, "octocat")
		// In a direct message, the popup stays the one for a direct message.
		f.press(actionHelpDisconnect, metadata{Channel: "D1", Direct: true})
		if got := f.logins(t, alice); len(got) != 0 {
			t.Errorf("alice still has %v", got)
		}
		v := f.slack.expect(t, "views.update")[0].view(t)
		account, channel := helpParts(t, v)
		if account.names() != "Connect GitHub*" || !strings.HasPrefix(channel.text, "*Channels*") || len(alerts(v)) != 0 {
			t.Errorf("drew %q, %q and %v", account.names(), channel.text, alerts(v))
		}
	})
	t.Run("disconnect fails", func(t *testing.T) {
		f := newFixture(t, noDeletes{store.NewMemory()})
		f.link(t, alice, 101, "octocat")
		f.press(actionHelpDisconnect, here)
		v := f.slack.expect(t, "views.update")[0].view(t)
		account, _ := helpParts(t, v)
		if want := []string{"Something went wrong, and PullCue may not have removed your links to GitHub. Try again in a minute."}; !slices.Equal(alerts(v), want) ||
			account.names() != "Disconnect" {
			t.Errorf("drew %v and %q", alerts(v), account.names())
		}
	})
	t.Run("the store is down", func(t *testing.T) {
		f := newFixture(t, failingStore{store.NewMemory()})
		for _, id := range []string{actionHelpList, actionHelpAdd, actionHelpDisconnect} {
			f.press(id, here)
			v := f.slack.expect(t, "views.update")[0].view(t)
			if !slices.Equal(alerts(v), []string{msgHelpFailed}) {
				t.Errorf("%s drew %v", id, alerts(v))
			}
		}
	})
	t.Run("not ours", func(t *testing.T) {
		f := newFixture(t, store.NewMemory())
		f.ui.Action(ctx, slackapp.Action{User: alice, ViewID: "VHELP", ActionID: actionHelpAdd, PrivateMetadata: "{}"})
		// Connect GitHub is a link, and Slack tells of the press as well.
		f.press(actionHelpConnect, here)
		f.slack.expect(t)
	})
}
