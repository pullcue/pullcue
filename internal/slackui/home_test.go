// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/pullcue/pullcue/internal/settings"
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
	// groups lists a workspace's user groups. Nil is a workspace with none.
	groups func(ctx context.Context, workspace string) ([]chat.UserGroup, error)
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
func (f *fakeViews) OpenView(ctx context.Context, trigger string, view slack.ModalViewRequest) (string, error) {
	return f.modals.OpenView(ctx, trigger, view)
}

func (f *fakeViews) PushView(ctx context.Context, trigger string, view slack.ModalViewRequest) (string, error) {
	return f.modals.PushView(ctx, trigger, view)
}

func (f *fakeViews) UpdateView(ctx context.Context, viewID string, view slack.ModalViewRequest) error {
	return f.modals.UpdateView(ctx, viewID, view)
}

func (f *fakeViews) UpdateExternalView(ctx context.Context, externalID string, view slack.ModalViewRequest) error {
	return f.modals.UpdateExternalView(ctx, externalID, view)
}

func (f *fakeViews) UserGroups(ctx context.Context, workspace string) ([]chat.UserGroup, error) {
	if f.groups == nil {
		return nil, nil
	}
	return f.groups(ctx, workspace)
}

// take returns the views published since the last take.
func (f *fakeViews) take() []publishedView {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.published
	f.published = nil
	return p
}

const testConnectURL = "https://pullcue.example/github/connect?state=STATE"

// home is the tab of a user whose accounts have the repositories given, the
// first octocat's and the second octocat-work's.
func home(repos ...[]settings.Repository) Home {
	h := Home{Delivery: slackDelivery, GitHubWeb: web}
	for i, r := range repos {
		h.Accounts = append(h.Accounts, HomeAccount{Account: []settings.Account{octocat, work}[i], Repositories: r})
	}
	return h
}

// ofWork are repositories as octocat-work's.
func ofWork(repos []settings.Repository) []settings.Repository {
	out := slices.Clone(repos)
	for i := range out {
		out[i].Person = work.ID
	}
	return out
}

func TestHomeView(t *testing.T) {
	one, gone := []settings.Repository{sandbox()}, []settings.Repository{unavailable()}
	tests := []struct {
		file string
		home Home
	}{
		{"home.unlinked.json", Home{ConnectURL: testConnectURL}},
		{"home.linked.json", home(nil)},
		{"home.linked.two.json", home(nil, nil)},
		{"home.one.json", home(one)},
		{"home.one.two.json", home(one, nil)},
		{"home.several.json", home(several())},
		{"home.several.two.json", home(several(), ofWork(one))},
		{"home.unavailable.json", home(gone)},
		{"home.unavailable.two.json", home(nil, ofWork(gone))},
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

// sandbox is a repository with the default settings, as listed.
func sandbox() settings.Repository {
	return shownAs(chosen(1499947447, "pullcue/sandbox", nil, settings.DefaultFilters()), true)
}

// unavailable is a repository no installation covers.
func unavailable() settings.Repository {
	return shownAs(chosen(103, "acme/<gone>", ticks(false, false, true, false), records.RepoFilters{IgnoreChecks: []string{"lint"}}), false)
}

// several are repositories as listed, each with different settings, and one
// not available.
func several() []settings.Repository {
	return []settings.Repository{
		shownAs(customRepo(), true),
		unavailable(),
		shownAs(chosen(104, "acme/quiet", ticks(false, false, false, false), settings.DefaultFilters()), true),
		sandbox(),
	}
}

// fifty are settings.Limit repositories with the longest names GitHub
// allows, every other one not available.
func fifty() []settings.Repository {
	var out []settings.Repository
	for i := range settings.Limit {
		name := fmt.Sprintf("%s/%s%02d", strings.Repeat("o", 39), strings.Repeat("r", 98), i)
		out = append(out, shownAs(chosen(records.RepositoryID(1000+i), name, nil, records.RepoFilters{
			RequireLabels: []string{"a", "b"}, ExcludeLabels: []string{"c", "d"},
			IgnoreChecks: []string{"e", "f"}, IgnoreWorkflows: []string{"g", "h"}}), i%2 == 0))
	}
	return out
}

func TestHomeViewFifty(t *testing.T) {
	v := HomeView(home(fifty()))
	blocks := v.Blocks.BlockSet
	// The header, the account, a divider, the heading, one block for each
	// repository, the button to subscribe and the legal line.
	if n := len(blocks); n != settings.Limit+6 {
		t.Errorf("%d blocks, want %d", n, settings.Limit+6)
	}
	for i, r := range fifty() {
		got, want := mustJSON(t, blocks[4+i]), mustJSON(t, subscriptionLayout(r, "your", slackDelivery, web))
		if got != want {
			t.Errorf("block %d is %s, want %s", 4+i, got, want)
		}
	}
}

// The tab draws as many repositories as Slack has room for, 89 with two
// accounts, and says how many each account has that it left out.
func TestHomeViewLeavesOutWhatDoesNotFit(t *testing.T) {
	const rest = " not shown, because this tab is full. To see or change the settings of one, press Subscribe to a repository and type its name."
	for _, tt := range []struct {
		name  string
		repos [][]settings.Repository
		drawn []int
		lines []string
	}{
		{"two full accounts", [][]settings.Repository{fifty(), ofWork(fifty())}, []int{50, 39}, []string{"", "11 more repositories are" + rest}},
		{"one too many", [][]settings.Repository{fifty(), ofWork(fifty()[:40])}, []int{50, 39}, []string{"", "1 more repository is" + rest}},
		{"just fits", [][]settings.Repository{fifty(), ofWork(fifty()[:39])}, []int{50, 39}, []string{"", ""}},
		// Two subscriptions saved at once can make 51, which is nothing here.
		{"one account", [][]settings.Repository{append(fifty(), sandbox())}, []int{51}, []string{""}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := HomeView(home(tt.repos...))
			if n := len(v.Blocks.BlockSet); n > maxHomeBlocks {
				t.Errorf("%d blocks, Slack allows %d", n, maxHomeBlocks)
			}
			drawn, lines, buttons := map[string]int{}, map[string]string{}, 0
			for _, b := range v.Blocks.BlockSet {
				id := b.ID()
				switch b := b.(type) {
				case *slack.LayoutBlock:
					if account, _, ok := strings.Cut(strings.TrimPrefix(id, subscriptionBlock), "/"); ok {
						drawn[account]++
					}
				case *slack.SectionBlock:
					if account, ok := strings.CutPrefix(id, "left_out_"); ok {
						lines[account] = b.Text.Text
					}
				case *slack.ActionBlock:
					buttons++
				}
			}
			for i := range tt.repos {
				id := []settings.Account{octocat, work}[i].ID.String()
				if drawn[id] != tt.drawn[i] {
					t.Errorf("%d repositories of %s drawn, want %d", drawn[id], id, tt.drawn[i])
				}
				if got := lines[id]; got != tt.lines[i] {
					t.Errorf("the line of %s is %q, want %q", id, got, tt.lines[i])
				}
			}
			if buttons != len(tt.repos) {
				t.Errorf("%d rows of buttons, want one for each account", buttons)
			}
		})
	}
	// Three accounts have less room for repositories.
	three := home(fifty(), ofWork(fifty()))
	three.Accounts = append(three.Accounts, HomeAccount{Account: settings.Account{ID: 104, Login: "third"}, Repositories: fifty()})
	v := HomeView(three)
	if n := len(v.Blocks.BlockSet); n > maxHomeBlocks {
		t.Errorf("%d blocks with three accounts, Slack allows %d", n, maxHomeBlocks)
	}
	// The third has none drawn, so its heading does not say there is a list.
	if s := mustJSON(t, v); !strings.Contains(s, `"50 repositories are`+rest) || strings.Count(s, "from these repositories.") != 2 {
		t.Errorf("the tab of three accounts is %s", s)
	}
	for _, a := range three.Accounts {
		if s := mustJSON(t, v); strings.Count(s, `"action_id":"home_defaults","value":"`+a.ID.String()+`"`) != 1 {
			t.Errorf("no one button for the defaults of %d in %s", a.ID, s)
		}
	}
	// With more accounts than there is room for, it still draws.
	many := Home{Delivery: slackDelivery, GitHubWeb: web}
	for i := range 30 {
		many.Accounts = append(many.Accounts, HomeAccount{Account: settings.Account{ID: records.GitHubUserID(200 + i), Login: "many"}, Repositories: fifty()})
	}
	v = HomeView(many)
	if n := len(v.Blocks.BlockSet); n > maxHomeBlocks {
		t.Errorf("%d blocks with 30 accounts, Slack allows %d", n, maxHomeBlocks)
	}
	if s := mustJSON(t, v); strings.Contains(s, `"block_id":"`+subscriptionBlock+"2") {
		t.Error("a repository was drawn in a tab with no room")
	}
}

// Every block ID in a view must differ, also when two accounts have the same
// repository.
func TestHomeViewBlockIDs(t *testing.T) {
	seen := map[string]bool{}
	for _, b := range HomeView(home(several(), ofWork(several()))).Blocks.BlockSet {
		if id := b.ID(); id != "" {
			if seen[id] {
				t.Errorf("two blocks have the ID %s", id)
			}
			seen[id] = true
		}
	}
	if !seen["subscription_101/100"] || !seen["subscription_102/100"] {
		t.Errorf("the block IDs are %v", seen)
	}
}

func TestSettingsText(t *testing.T) {
	const allOff = "Set for this repository: Reviews complete (off), Changes requested (off), Failed checks (off), Failed workflow (off)"
	tests := []struct {
		boxes   records.Boxes
		filters records.RepoFilters
		want    string
	}{
		{nil, settings.DefaultFilters(), "*Notify PRs when*\nReviews complete\nChanges requested\nFailed checks\nFailed workflow"},
		// A box that is set is named, also when it is as the default is.
		{records.Boxes{settings.ChangesRequested: true}, settings.DefaultFilters(),
			"*Notify PRs when*\nReviews complete\nChanges requested\nFailed checks\nFailed workflow\nSet for this repository: Changes requested"},
		{records.Boxes{settings.ReviewsComplete: false, settings.WorkflowFailed: true}, settings.DefaultFilters(),
			"*Notify PRs when*\nChanges requested\nFailed checks\nFailed workflow\nSet for this repository: Reviews complete (off), Failed workflow"},
		{ticks(false, false, true, false), records.RepoFilters{}, "*Notify PRs when*\nFailed checks\n" +
			"Set for this repository: Reviews complete (off), Changes requested (off), Failed checks, Failed workflow (off)\nAll checks, not only required ones"},
		{ticks(false, false, false, false), settings.DefaultFilters(), "*Notify PRs when*\nNever: every notification is switched off\n" + allOff},
		// All checks says nothing when Checks failed is off.
		{ticks(true, false, false, true), records.RepoFilters{
			RequireLabels: []string{"a<b"}, ExcludeLabels: []string{"b", "c"}, IgnoreChecks: []string{"d", "e"}, IgnoreWorkflows: []string{"f"}},
			"*Notify PRs when*\nReviews complete\nFailed workflow\nSet for this repository: Reviews complete, Changes requested (off), Failed checks (off), Failed workflow\nMust have labels: a&lt;b\nSkip if labelled: b, c\n2 ignored checks\n1 ignored workflow"},
		{ticks(false, false, false, false), records.RepoFilters{IgnoreChecks: []string{"d"}, IgnoreWorkflows: []string{"e", "f"}},
			"*Notify PRs when*\nNever: every notification is switched off\n" + allOff + "\n1 ignored check\n2 ignored workflows"},
	}
	for _, tt := range tests {
		r := shownAs(chosen(apiRepo, "acme/api", tt.boxes, tt.filters), true)
		if got := settingsText(r.Results[slackDelivery], r.Filters); got != tt.want {
			t.Errorf("settingsText(%v, %+v) = %q, want %q", tt.boxes, tt.filters, got, tt.want)
		}
	}
	var many []string
	for range 100 {
		many = append(many, "label")
	}
	for _, line := range strings.Split(settingsText(nil, records.RepoFilters{RequireLabels: many, ExcludeLabels: many}), "\n") {
		if n := len([]rune(line)); n > maxLabelsShown {
			t.Errorf("a line of %d characters", n)
		}
	}
}

// TestHomeViewLimits checks the view against Slack's documented limits for
// a Home tab and its blocks, with long logins, a real-length link and the
// most subscriptions with the longest names and many labels. Slack counts
// only the blocks at the top against its 100: publishing showed it accepts
// 100 layouts of 15 blocks each, and refuses 101 blocks.
func TestHomeViewLimits(t *testing.T) {
	// GitHub's logins are at most 39 characters.
	long := func(h Home) Home {
		for i := range h.Accounts {
			h.Accounts[i].Login = strings.Repeat(string(rune('a'+i)), 39)
		}
		return h
	}
	f := newFixture(t, store.NewMemory())
	link, err := f.ui.linker.Begin(alice)
	if err != nil {
		t.Fatal(err)
	}
	subs := fifty()
	for i := range subs {
		for range 50 {
			subs[i].Filters.RequireLabels = append(subs[i].Filters.RequireLabels, strings.Repeat("l", 50))
		}
	}
	for _, h := range []Home{
		{ConnectURL: link},
		long(home(nil, nil)),
		long(home(subs, nil)),
		long(home(subs, ofWork(subs))),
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
		button := func(b *slack.ButtonBlockElement) {
			check("button", b.Text.Text, 75)
			if b.URL != "" || b.ActionID == actionConnect {
				check("button link", b.URL, 3000)
			}
			if b.Value != "" {
				check("button value", b.Value, 2000)
			}
			if c := b.Confirm; c != nil {
				check("confirm title", c.Title.Text, 100)
				check("confirm text", c.Text.Text, 300)
				check("confirm button", c.Confirm.Text, 30)
				check("deny button", c.Deny.Text, 30)
			}
		}
		var block func(b slack.Block, nested bool)
		block = func(b slack.Block, nested bool) {
			if len(b.ID()) > 255 {
				t.Errorf("block ID of %d characters", len(b.ID()))
			}
			switch b := b.(type) {
			case *slack.HeaderBlock:
				check("header", b.Text.Text, 150)
			case *slack.SectionBlock:
				check("section", b.Text.Text, 3000)
				if b.Accessory != nil {
					if b.Accessory.ButtonElement == nil {
						t.Errorf("unexpected accessory %+v", b.Accessory)
					} else {
						button(b.Accessory.ButtonElement)
					}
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
					if btn, ok := e.(*slack.ButtonBlockElement); ok {
						button(btn)
					} else {
						t.Errorf("unexpected element %T", e)
					}
				}
			case *slack.LayoutBlock:
				if nested {
					t.Error("a layout inside a layout")
				}
				if err := b.Validate(); err != nil {
					t.Errorf("layout %s: %v", b.BlockID, err)
				}
				for _, r := range b.Rows {
					for _, it := range r.Items {
						block(it.Block, true)
					}
				}
			case *slack.DividerBlock:
			default:
				t.Errorf("unexpected block %T", b)
			}
		}
		for _, b := range v.Blocks.BlockSet {
			block(b, false)
		}
		if n := len(mustJSON(t, v)); n > 250_000 {
			t.Errorf("the view is %d bytes, Slack allows 250kB", n)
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

func TestHomeOpenedUnlinked(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.ui.HomeOpened(ctx, slackapp.HomeOpened{User: alice, Tab: slackapp.TabHome})
	v := f.onePublished(t, alice)
	link := connectURL(v)
	if !strings.HasPrefix(link, connectPage) {
		t.Fatalf("connect link = %q", link)
	}
	q, err := url.ParseQuery(strings.TrimPrefix(link, connectPage))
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
	// Each account has its own section and button.
	got := mustJSON(t, v)
	for _, want := range []string{"PullCue sends you no direct messages about @octocat's pull requests until you subscribe",
		"PullCue sends you no direct messages about @octocat-work's pull requests until you subscribe",
		`"block_id":"subscribe_101"`, `"block_id":"subscribe_102"`} {
		if !strings.Contains(got, want) {
			t.Errorf("the tab has no %s: %s", want, got)
		}
	}
	if got := append(f.repos(t, 101), f.repos(t, 102)...); len(got) != 0 {
		t.Errorf("opening the tab wrote %+v", got)
	}
}

func TestHomeOpenedWithSubscriptions(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	offered, ignored := customRepo(), chosen(secretRepo, "acme/secret", nil, settings.DefaultFilters())
	offered.State, ignored.State = records.RepoOffered, records.RepoIgnored
	f.choose(t, chosen(webRepo, "acme/web", nil, settings.DefaultFilters()),
		chosen(999, "acme/deleted", nil, settings.DefaultFilters()), offered, ignored)
	f.ui.HomeOpened(ctx, slackapp.HomeOpened{User: alice, Tab: slackapp.TabHome})
	v := f.onePublished(t, alice)
	want := []string{
		"*<https://github.com/acme/deleted|acme/deleted>* | *Not available*\nPullCue is no longer installed on this repository, or it was deleted. Nothing is sent about it until it comes back.",
		"*<https://github.com/acme/web|acme/web>* | *Notify PRs when*\nReviews complete\nChanges requested\nFailed checks\nFailed workflow",
	}
	if listed := repoTexts(v); !slices.Equal(listed, want) {
		t.Errorf("listed %q, want %q", listed, want)
	}
}

// repoTexts returns, for each repository a tab lists, the text beside its
// name and the text of its settings, joined by " | ".
func repoTexts(v slack.HomeTabViewRequest) []string {
	var out []string
	for _, b := range v.Blocks.BlockSet {
		if l, ok := b.(*slack.LayoutBlock); ok && strings.HasPrefix(l.BlockID, subscriptionBlock) {
			var texts []string
			for _, it := range l.Rows[0].Items {
				texts = append(texts, it.Block.(*slack.SectionBlock).Text.Text)
			}
			out = append(out, strings.Join(texts, " | "))
		}
	}
	return out
}

func TestMessagesTabOpened(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.ui.HomeOpened(ctx, slackapp.HomeOpened{User: alice, Tab: slackapp.TabMessages})
	f.nonePublished(t)
}

// Connect GitHub opens its link and needs nothing more. An element PullCue
// does not know, such as one of an older tab, does nothing: the menu
// each repository had before it had buttons, for one.
func TestHomeActionsThatDoNothing(t *testing.T) {
	for _, id := range []string{actionConnect, "home_events", "home_checks", "home_subscription", "edit"} {
		t.Run(id, func(t *testing.T) {
			f := newFixture(t, store.NewMemory())
			f.link(t, alice, 101, "octocat")
			f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: id, Value: "100", Message: "D1/1.1"})
			f.nonePublished(t)
			if got := f.repos(t, octocat.ID); len(got) != 0 {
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
	if !strings.HasPrefix(connectURL(v), connectPage) || accountText(v) != "" {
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

// noSettings fails every List of a person's repositories.
type noSettings struct{ store.Store }

func (s noSettings) List(ctx context.Context, prefix string) ([]store.Record, error) {
	if strings.HasPrefix(prefix, "people_repos/") {
		return nil, errors.New("the store is down")
	}
	return s.Store.List(ctx, prefix)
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
	t.Run("the settings", func(t *testing.T) {
		f := newFixture(t, noSettings{store.NewMemory()})
		f.link(t, alice, 101, "octocat")
		f.ui.HomeOpened(ctx, slackapp.HomeOpened{User: alice, Tab: slackapp.TabHome})
		f.nonePublished(t)
		if !strings.Contains(f.log.String(), "the store is down") {
			t.Errorf("the failure was not logged: %s", f.log)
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
