package slackui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
)

// fakeViews records the views published, and fails with err if it is set.
type fakeViews struct {
	mu        sync.Mutex
	published []publishedView
	err       error
	// modals receives the modal calls.
	modals *slackapp.Client
}

type publishedView struct {
	user chat.User
	view slack.HomeTabViewRequest
}

func (f *fakeViews) PublishHome(_ context.Context, u chat.User, view slack.HomeTabViewRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.published = append(f.published, publishedView{u, view})
	return nil
}

// Modals go to a real slackapp.Client talking to the fake Slack server in
// rules_test.go, so the rule flows are tested down to the calls Slack gets.
func (f *fakeViews) OpenView(ctx context.Context, trigger string, view slack.ModalViewRequest) error {
	return f.modals.OpenView(ctx, trigger, view)
}

func (f *fakeViews) PushView(ctx context.Context, trigger string, view slack.ModalViewRequest) error {
	return f.modals.PushView(ctx, trigger, view)
}

func (f *fakeViews) UpdateView(ctx context.Context, viewID string, view slack.ModalViewRequest) error {
	return f.modals.UpdateView(ctx, viewID, view)
}

// take returns the views published since the last take.
func (f *fakeViews) take() []publishedView {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.published
	f.published = nil
	return p
}

const testConnectURL = "https://github.example/login/oauth/authorize?client_id=client-id&state=STATE"

func TestHomeView(t *testing.T) {
	tests := []struct {
		file string
		home Home
	}{
		{"home.unlinked.json", Home{ConnectURL: testConnectURL}},
		{"home.linked.json", Home{Logins: []string{"octocat"}}},
		{"home.linked.two.json", Home{Logins: []string{"octocat", "octocat-work"}}},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			got, err := json.MarshalIndent(HomeView(tt.home), "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile("testdata/" + tt.file)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(append(got, '\n'), want) {
				t.Errorf("got\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// TestHomeViewLimits checks the view against Slack's documented limits for
// a Home tab and its blocks, with long logins and a real-length link.
func TestHomeViewLimits(t *testing.T) {
	// GitHub's logins are at most 39 characters.
	logins := []string{strings.Repeat("a", 39), strings.Repeat("b", 39)}
	f := newFixture(t, store.NewMemory())
	link, err := f.ui.linker.Begin(alice)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []Home{
		{ConnectURL: link},
		{Logins: logins},
	} {
		v := HomeView(h)
		if n := len(v.Blocks.BlockSet); n > 100 {
			t.Errorf("%d blocks, Slack allows 100", n)
		}
		check := func(what string, s string, max int) {
			t.Helper()
			if s == "" || len([]rune(s)) > max {
				t.Errorf("%s is %d characters, Slack allows 1 to %d: %q", what, len([]rune(s)), max, s)
			}
		}
		for _, b := range v.Blocks.BlockSet {
			switch b := b.(type) {
			case *slack.HeaderBlock:
				check("header", b.Text.Text, 150)
			case *slack.SectionBlock:
				check("section", b.Text.Text, 3000)
				if b.Accessory != nil && b.Accessory.ButtonElement != nil {
					btn := b.Accessory.ButtonElement
					check("button", btn.Text.Text, 75)
					check("confirm title", btn.Confirm.Title.Text, 100)
					check("confirm text", btn.Confirm.Text.Text, 300)
					check("confirm button", btn.Confirm.Confirm.Text, 30)
					check("deny button", btn.Confirm.Deny.Text, 30)
				}
			case *slack.ContextBlock:
				for _, e := range b.ContextElements.Elements {
					check("context", e.(*slack.TextBlockObject).Text, 3000)
				}
			case *slack.ActionBlock:
				if n := len(b.Elements.ElementSet); n > 25 {
					t.Errorf("%d elements in an actions block, Slack allows 25", n)
				}
				for _, e := range b.Elements.ElementSet {
					switch e := e.(type) {
					case *slack.ButtonBlockElement:
						check("button", e.Text.Text, 75)
						check("button link", e.URL, 3000)
					default:
						t.Errorf("unexpected element %T", e)
					}
				}
			case *slack.DividerBlock:
			default:
				t.Errorf("unexpected block %T", b)
			}
		}
	}
}

// connectURL returns the link of the view's Connect GitHub button, or "".
func connectURL(v slack.HomeTabViewRequest) string {
	for _, b := range v.Blocks.BlockSet {
		if a, ok := b.(*slack.ActionBlock); ok {
			for _, e := range a.Elements.ElementSet {
				if btn, ok := e.(*slack.ButtonBlockElement); ok && btn.ActionID == actionConnect {
					return btn.URL
				}
			}
		}
	}
	return ""
}

// accountText returns the text that names the linked accounts, or "".
func accountText(v slack.HomeTabViewRequest) string {
	for _, b := range v.Blocks.BlockSet {
		if s, ok := b.(*slack.SectionBlock); ok && s.BlockID == "account" {
			return s.Text.Text
		}
	}
	return ""
}

// onePublished checks that exactly one view was published since the last
// check, for user, and returns it.
func (f fixture) onePublished(t *testing.T, user chat.User) slack.HomeTabViewRequest {
	t.Helper()
	p := f.views.take()
	if len(p) != 1 {
		t.Fatalf("%d views published, want 1", len(p))
	}
	if p[0].user != user {
		t.Errorf("published for %v, want %v", p[0].user, user)
	}
	return p[0].view
}

func (f fixture) nonePublished(t *testing.T) {
	t.Helper()
	if p := f.views.take(); len(p) != 0 {
		t.Errorf("%d views published, want none", len(p))
	}
}

// subs returns a user's subscription records.
func (f fixture) subs(t *testing.T, user chat.User) []records.Subscription {
	t.Helper()
	s, err := f.db.UserSubscriptions(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestHomeOpenedUnlinked(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.ui.HomeOpened(ctx, slackapp.HomeOpened{User: alice, Tab: slackapp.TabHome})
	v := f.onePublished(t, alice)
	link := connectURL(v)
	if !strings.HasPrefix(link, authorize) {
		t.Fatalf("connect link = %q", link)
	}
	q, err := url.ParseQuery(strings.TrimPrefix(link, authorize))
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		User chat.User `json:"user"`
		ID   string    `json:"id"`
	}
	if err := f.signer.Verify(linking.KindState, q.Get("state"), now, &state); err != nil {
		t.Fatalf("state: %v", err)
	}
	if state.User != alice || state.ID == "" {
		t.Errorf("state = %+v, want alice and an ID", state)
	}
	if accountText(v) != "" {
		t.Error("an unlinked user's tab shows accounts")
	}

	// Each opening gets a fresh link.
	f.ui.HomeOpened(ctx, slackapp.HomeOpened{User: alice, Tab: slackapp.TabHome})
	if again := connectURL(f.onePublished(t, alice)); again == link {
		t.Error("opening the tab again gave the same link")
	}
	if strings.Contains(f.log.String(), "state=") || strings.Contains(f.log.String(), "github.example") {
		t.Errorf("the log holds the link: %s", f.log)
	}
}

func TestHomeOpenedLinked(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.link(t, alice, 102, "octocat-work")
	f.ui.HomeOpened(ctx, slackapp.HomeOpened{User: alice, Tab: slackapp.TabHome})
	v := f.onePublished(t, alice)
	if got := accountText(v); got != "Your Slack account is linked to GitHub @octocat and @octocat-work." {
		t.Errorf("accounts: %q", got)
	}
	if connectURL(v) != "" {
		t.Error("a linked user's tab offers to connect")
	}
	for _, b := range v.Blocks.BlockSet {
		if _, ok := b.(*slack.ActionBlock); ok {
			t.Errorf("a linked user's tab has an actions block: %+v", b)
		}
	}
	if got := f.subs(t, alice); len(got) != 0 {
		t.Errorf("opening the tab wrote %+v", got)
	}
}

func TestMessagesTabOpened(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.ui.HomeOpened(ctx, slackapp.HomeOpened{User: alice, Tab: slackapp.TabMessages})
	f.nonePublished(t)
}

// Only Disconnect does anything on the tab. Connect GitHub opens its link,
// and a subscription offer's buttons are acknowledged and logged by the
// socket, and handled nowhere yet.
func TestHomeActionsThatDoNothing(t *testing.T) {
	for _, id := range []string{actionConnect, "home_events", "home_checks", "offer_subscribe", "offer_customize", "offer_decline", "edit"} {
		t.Run(id, func(t *testing.T) {
			f := newFixture(t, store.NewMemory())
			f.link(t, alice, 101, "octocat")
			f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: id, Value: "100", Message: "D1/1.1"})
			f.nonePublished(t)
			if got := f.subs(t, alice); len(got) != 0 {
				t.Errorf("the press wrote %+v", got)
			}
			if got := f.logins(t, alice); len(got) != 1 {
				t.Errorf("alice has %v, want her link kept", got)
			}
		})
	}
}

func TestHomeDisconnect(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.link(t, alice, 102, "octocat-work")
	f.link(t, bob, 103, "hubber")
	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionDisconnect})
	if got := f.logins(t, alice); len(got) != 0 {
		t.Errorf("alice still has %v", got)
	}
	if got := f.logins(t, bob); len(got) != 1 {
		t.Errorf("bob has %v, want his one link kept", got)
	}
	v := f.onePublished(t, alice)
	if !strings.HasPrefix(connectURL(v), authorize) || accountText(v) != "" {
		t.Error("after disconnecting, the tab does not offer to connect")
	}
	if !strings.Contains(f.log.String(), "octocat-work") {
		t.Errorf("the removed links were not logged: %s", f.log)
	}

	// Pressed again from a tab that had not been redrawn.
	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionDisconnect})
	if v := f.onePublished(t, alice); connectURL(v) == "" {
		t.Error("the tab does not offer to connect")
	}
}

func TestHomeFailures(t *testing.T) {
	t.Run("store", func(t *testing.T) {
		f := newFixture(t, failingStore{store.NewMemory()})
		f.ui.HomeOpened(ctx, slackapp.HomeOpened{User: alice, Tab: slackapp.TabHome})
		f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionDisconnect})
		f.nonePublished(t)
		if n := strings.Count(f.log.String(), "the store is down"); n != 2 {
			t.Errorf("%d failures logged, want 2: %s", n, f.log)
		}
	})
	t.Run("publish", func(t *testing.T) {
		f := newFixture(t, store.NewMemory())
		f.views.err = errors.New("slack is down")
		f.ui.HomeOpened(ctx, slackapp.HomeOpened{User: alice, Tab: slackapp.TabHome})
		f.link(t, alice, 101, "octocat")
		f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionDisconnect})
		if n := strings.Count(f.log.String(), "slack is down"); n != 2 {
			t.Errorf("%d failures logged, want 2: %s", n, f.log)
		}
		if got := f.logins(t, alice); len(got) != 0 {
			t.Error("the links were not removed when the tab could not be drawn")
		}
		if strings.Contains(f.log.String(), "github.example") {
			t.Errorf("the log holds the link: %s", f.log)
		}
	})
}
