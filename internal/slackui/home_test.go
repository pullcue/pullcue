package slackui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"slices"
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
		{"home.linked.json", Home{Logins: []string{"octocat"}, Subscriptions: records.DefaultSubscriptions}},
		{"home.linked.changed.json", Home{Logins: []string{"octocat", "octocat-work"}, Subscriptions: records.Subscriptions{ChecksFailed: true}}},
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

func TestHomeViewNothingChosen(t *testing.T) {
	v := HomeView(Home{Logins: []string{"octocat"}})
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "initial_options") {
		t.Errorf("no event is on, yet the view has initial options: %s", b)
	}
	if got := chosen(t, v); !slices.Equal(got, []string{optionAllChecks}) {
		t.Errorf("chosen = %v, want only all checks", got)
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
		{Logins: logins, Subscriptions: records.DefaultSubscriptions},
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
		options := func(what string, opts []*slack.OptionBlockObject) {
			for _, o := range opts {
				check(what+" option", o.Text.Text, 75)
				check(what+" value", o.Value, 150)
				if o.Description != nil {
					check(what+" description", o.Description.Text, 75)
				}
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
					case *slack.CheckboxGroupsBlockElement:
						if len(e.Options) > 10 {
							t.Errorf("%d checkboxes, Slack allows 10", len(e.Options))
						}
						options("checkbox", e.Options)
					case *slack.RadioButtonsBlockElement:
						if len(e.Options) > 10 {
							t.Errorf("%d radio buttons, Slack allows 10", len(e.Options))
						}
						options("radio", e.Options)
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

// chosen returns the values of the options the view shows as chosen: the
// events that are on, then the choice of checks.
func chosen(t *testing.T, v slack.HomeTabViewRequest) []string {
	t.Helper()
	var out []string
	for _, b := range v.Blocks.BlockSet {
		a, ok := b.(*slack.ActionBlock)
		if !ok {
			continue
		}
		for _, e := range a.Elements.ElementSet {
			switch e := e.(type) {
			case *slack.CheckboxGroupsBlockElement:
				for _, o := range e.InitialOptions {
					out = append(out, o.Value)
				}
			case *slack.RadioButtonsBlockElement:
				out = append(out, e.InitialOption.Value)
			}
		}
	}
	return out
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

func (f fixture) subscriptions(t *testing.T, user chat.User) records.Subscriptions {
	t.Helper()
	s, err := f.db.Subscriptions(ctx, user)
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
	if accountText(v) != "" || len(chosen(t, v)) != 0 {
		t.Error("an unlinked user's tab shows accounts or settings")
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
	want := []string{optionReviewsComplete, optionChecksFailed, optionWorkflowFailed, optionRequiredChecks}
	if got := chosen(t, v); !slices.Equal(got, want) {
		t.Errorf("chosen = %v, want the defaults %v", got, want)
	}
	if k, _ := f.db.Subscriptions(ctx, alice); k != records.DefaultSubscriptions {
		t.Errorf("subscriptions = %+v", k)
	}
}

func TestMessagesTabOpened(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.ui.HomeOpened(ctx, slackapp.HomeOpened{User: alice, Tab: slackapp.TabMessages})
	f.nonePublished(t)
}

func TestHomeActions(t *testing.T) {
	defaults := records.DefaultSubscriptions
	tests := []struct {
		name    string
		action  slackapp.Action
		want    records.Subscriptions
		publish bool
	}{
		{"all events off", slackapp.Action{ActionID: actionEvents},
			records.Subscriptions{RequiredChecksOnly: true}, true},
		{"reviews complete only", slackapp.Action{ActionID: actionEvents, Selected: []string{optionReviewsComplete}},
			records.Subscriptions{ReviewsComplete: true, RequiredChecksOnly: true}, true},
		{"checks and workflow", slackapp.Action{ActionID: actionEvents, Selected: []string{optionWorkflowFailed, optionChecksFailed, "unknown"}},
			records.Subscriptions{ChecksFailed: true, WorkflowFailed: true, RequiredChecksOnly: true}, true},
		{"all events on", slackapp.Action{ActionID: actionEvents, Selected: []string{optionReviewsComplete, optionChecksFailed, optionWorkflowFailed}},
			defaults, true},
		{"all checks", slackapp.Action{ActionID: actionChecks, Value: optionAllChecks},
			records.Subscriptions{ReviewsComplete: true, ChecksFailed: true, WorkflowFailed: true}, true},
		{"required checks", slackapp.Action{ActionID: actionChecks, Value: optionRequiredChecks}, defaults, true},
		{"an unknown choice of checks", slackapp.Action{ActionID: actionChecks, Value: "some"}, defaults, false},
		{"connect pressed", slackapp.Action{ActionID: actionConnect}, defaults, false},
		{"an unknown action", slackapp.Action{ActionID: "edit", Value: optionAllChecks}, defaults, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, store.NewMemory())
			f.link(t, alice, 101, "octocat")
			tt.action.User = alice
			f.ui.Action(ctx, tt.action)
			if got := f.subscriptions(t, alice); got != tt.want {
				t.Errorf("subscriptions = %+v, want %+v", got, tt.want)
			}
			if got := f.subscriptions(t, bob); got != defaults {
				t.Errorf("bob's subscriptions changed to %+v", got)
			}
			if !tt.publish {
				f.nonePublished(t)
				return
			}
			v := f.onePublished(t, alice)
			if got, want := chosen(t, v), chosenFor(tt.want); !slices.Equal(got, want) {
				t.Errorf("the tab shows %v, want %v", got, want)
			}
		})
	}
}

// chosenFor is what the tab should show as chosen for s.
func chosenFor(s records.Subscriptions) []string {
	var out []string
	if s.ReviewsComplete {
		out = append(out, optionReviewsComplete)
	}
	if s.ChecksFailed {
		out = append(out, optionChecksFailed)
	}
	if s.WorkflowFailed {
		out = append(out, optionWorkflowFailed)
	}
	if s.RequiredChecksOnly {
		return append(out, optionRequiredChecks)
	}
	return append(out, optionAllChecks)
}

func TestHomeActionsKeepOtherSettings(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionChecks, Value: optionAllChecks})
	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionEvents, Selected: []string{optionChecksFailed}})
	want := records.Subscriptions{ChecksFailed: true}
	if got := f.subscriptions(t, alice); got != want {
		t.Errorf("after both: %+v, want %+v", got, want)
	}
	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionChecks, Value: optionRequiredChecks})
	want.RequiredChecksOnly = true
	if got := f.subscriptions(t, alice); got != want {
		t.Errorf("after required: %+v, want %+v", got, want)
	}
	if n := len(f.views.take()); n != 3 {
		t.Errorf("%d views published, want 3", n)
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
		f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionChecks, Value: optionAllChecks})
		if n := strings.Count(f.log.String(), "slack is down"); n != 2 {
			t.Errorf("%d failures logged, want 2: %s", n, f.log)
		}
		if f.subscriptions(t, alice).RequiredChecksOnly {
			t.Error("the change was not stored when the tab could not be drawn")
		}
		if strings.Contains(f.log.String(), "github.example") {
			t.Errorf("the log holds the link: %s", f.log)
		}
	})
}
