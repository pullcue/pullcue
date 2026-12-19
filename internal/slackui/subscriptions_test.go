package slackui

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
	"github.com/pullcue/pullcue/internal/subscriptions"
)

// The fake GitHub's repositories, by ID.
const (
	apiRepo    records.RepositoryID = 100
	webRepo    records.RepositoryID = 101
	secretRepo records.RepositoryID = 102
)

// customSettings are settings other than the defaults, with names that hold
// commas.
func customSettings() records.SubscriptionSettings {
	return records.SubscriptionSettings{
		ChecksFailed:    true,
		RequireLabels:   []string{"frontend", "needs review"},
		ExcludeLabels:   []string{"wip"},
		IgnoreChecks:    []string{"test (ubuntu-latest, 1.27)", "lint"},
		IgnoreWorkflows: []string{"deploy"},
	}
}

// allOn is customSettings with every event switched on and all checks.
func allOn() records.SubscriptionSettings {
	s := customSettings()
	s.ReviewsComplete, s.ChangesRequested, s.ChecksFailed, s.WorkflowFailed = true, true, true, true
	return s
}

// The form's golden files: new and edit, each with every box ticked, with
// "Checks fail" cleared, with "A workflow fails after merge" cleared, and
// with both cleared.
func TestSubscriptionFormView(t *testing.T) {
	for _, form := range []struct {
		name string
		repo records.RepositoryID
		s    records.SubscriptionSettings
	}{{"new", 0, subscriptions.Defaults()}, {"edit", apiRepo, allOn()}} {
		for _, c := range []struct {
			suffix           string
			checks, workflow bool
		}{{"", true, true}, {".nochecks", false, true}, {".noworkflow", true, false}, {".neither", false, false}} {
			s := form.s
			s.ChecksFailed, s.WorkflowFailed = c.checks, c.workflow
			f := SubscriptionForm{Edit: subscriptions.EditOf(form.repo, s)}
			if form.repo != 0 {
				f.Name, f.Subscribed = "acme/api", true
			}
			golden(t, "subscription."+form.name+c.suffix+".json", SubscriptionFormView(f))
		}
	}
}

// inputIDs lists a view's input blocks by block ID, in order.
func inputIDs(v slack.ModalViewRequest) []string {
	var out []string
	for _, b := range v.Blocks.BlockSet {
		if in, ok := b.(*slack.InputBlock); ok {
			out = append(out, in.BlockID)
		}
	}
	return out
}

func TestSubscriptionFormFields(t *testing.T) {
	all := []string{inputEvents, inputRequireLabels, inputExcludeLabels, inputChecks, inputIgnoreChecks, inputIgnoreWorkflows}
	for _, tt := range []struct {
		checks, workflow bool
		want             []string
	}{
		{true, true, all},
		{false, true, []string{inputEvents, inputRequireLabels, inputExcludeLabels, inputIgnoreWorkflows}},
		{true, false, all[:5]},
		{false, false, all[:3]},
	} {
		s := allOn()
		s.ChecksFailed, s.WorkflowFailed = tt.checks, tt.workflow
		for _, repo := range []records.RepositoryID{0, apiRepo} {
			v := SubscriptionFormView(SubscriptionForm{Edit: subscriptions.EditOf(repo, s), Subscribed: repo != 0})
			want := tt.want
			if repo == 0 {
				want = append([]string{inputRepository}, want...)
			}
			if got := inputIDs(v); !reflect.DeepEqual(got, want) {
				t.Errorf("checks %v, workflow %v, repository %d: inputs %v, want %v", tt.checks, tt.workflow, repo, got, want)
			}
		}
	}
	// Only the boxes send an action.
	v := SubscriptionFormView(SubscriptionForm{Edit: subscriptions.EditOf(0, subscriptions.Defaults())})
	for _, b := range v.Blocks.BlockSet {
		if in, ok := b.(*slack.InputBlock); ok && in.DispatchAction != (in.BlockID == inputEvents) {
			t.Errorf("input %s dispatches %v", in.BlockID, in.DispatchAction)
		}
	}
}

// TestSubscriptionViewLimits checks the form against Slack's limits for a modal.
func TestSubscriptionViewLimits(t *testing.T) {
	long := records.SubscriptionSettings{}
	for range 30 {
		long.IgnoreChecks = append(long.IgnoreChecks, strings.Repeat("c", 90))
	}
	name := strings.Repeat("o", 39) + "/" + strings.Repeat("r", 100)
	e := subscriptions.EditOf(apiRepo, long)
	for _, v := range []slack.ModalViewRequest{
		SubscriptionFormView(SubscriptionForm{Edit: subscriptions.EditOf(0, subscriptions.Defaults())}),
		SubscriptionFormView(SubscriptionForm{Edit: e, Name: name, Subscribed: true, Already: true}),
	} {
		if n := len(v.Blocks.BlockSet); n > 100 {
			t.Errorf("%d blocks", n)
		}
		for what, s := range map[string]string{"title": v.Title.Text, "submit": v.Submit.Text, "close": v.Close.Text} {
			if s == "" || len([]rune(s)) > 24 {
				t.Errorf("%s %q is not 1 to 24 characters", what, s)
			}
		}
		if len(v.PrivateMetadata) > 3000 {
			t.Errorf("metadata is %d characters", len(v.PrivateMetadata))
		}
		for _, b := range v.Blocks.BlockSet {
			switch b := b.(type) {
			case *slack.SectionBlock:
				if len([]rune(b.Text.Text)) > 3000 {
					t.Errorf("section of %d characters", len([]rune(b.Text.Text)))
				}
			case *slack.InputBlock:
				if len([]rune(b.Label.Text)) > 2000 || (b.Hint != nil && len([]rune(b.Hint.Text)) > 2000) {
					t.Errorf("input %s's label or hint is too long", b.BlockID)
				}
				if el, ok := b.Element.(*slack.PlainTextInputBlockElement); ok && len([]rune(el.InitialValue)) > 3000 {
					t.Errorf("input %s starts with %d characters", b.BlockID, len([]rune(el.InitialValue)))
				}
			}
		}
	}
}

func TestReadSubscriptionForm(t *testing.T) {
	// saved has values other than the defaults in every field the form can
	// hide.
	saved := customSettings()
	saved.WorkflowFailed = true
	tests := []struct {
		name     string
		values   map[string]string
		selected map[string][]string
		base     subscriptions.Edit
		want     records.SubscriptionSettings
		repo     string
	}{
		{
			name: "untidy",
			values: map[string]string{
				inputRepository:      "  acme/api \n",
				inputChecks:          checksAll,
				inputRequireLabels:   " frontend ,, needs review,Frontend",
				inputExcludeLabels:   "",
				inputIgnoreChecks:    "test (ubuntu-latest, 1.27)\n\n   lint  \r\ntest (macos-latest, 1.27)\n",
				inputIgnoreWorkflows: "  deploy  ",
			},
			selected: map[string][]string{inputEvents: {"changes_requested", "checks_failed", "workflow_failed", "unknown"}},
			base:     subscriptions.EditOf(0, subscriptions.Defaults()),
			repo:     "acme/api",
			want: records.SubscriptionSettings{
				ChangesRequested: true, ChecksFailed: true, WorkflowFailed: true,
				RequireLabels:   []string{"frontend", "needs review"},
				ExcludeLabels:   []string{},
				IgnoreChecks:    []string{"test (ubuntu-latest, 1.27)", "lint", "test (macos-latest, 1.27)"},
				IgnoreWorkflows: []string{"deploy"},
			},
		},
		{
			name:     "every field shown, emptied",
			values:   map[string]string{inputChecks: checksRequired, inputRequireLabels: "", inputExcludeLabels: "", inputIgnoreChecks: "", inputIgnoreWorkflows: ""},
			selected: map[string][]string{inputEvents: {}},
			base:     subscriptions.EditOf(apiRepo, saved),
			want: records.SubscriptionSettings{RequiredChecksOnly: true,
				RequireLabels: []string{}, ExcludeLabels: []string{}, IgnoreChecks: []string{}, IgnoreWorkflows: []string{}},
		},
		{
			name:     "checks and workflow fields hidden",
			values:   map[string]string{inputRequireLabels: "backend", inputExcludeLabels: ""},
			selected: map[string][]string{inputEvents: {"reviews_complete"}},
			base:     subscriptions.EditOf(apiRepo, saved),
			want: records.SubscriptionSettings{ReviewsComplete: true,
				RequireLabels: []string{"backend"}, ExcludeLabels: []string{},
				IgnoreChecks: saved.IgnoreChecks, IgnoreWorkflows: saved.IgnoreWorkflows},
		},
		{
			name:     "checks fields hidden in a new form",
			values:   map[string]string{inputRepository: "acme/api", inputIgnoreWorkflows: "deploy"},
			selected: map[string][]string{inputEvents: {"workflow_failed"}},
			base:     subscriptions.EditOf(0, subscriptions.Defaults()),
			repo:     "acme/api",
			want: records.SubscriptionSettings{WorkflowFailed: true, RequiredChecksOnly: true,
				RequireLabels: []string{}, ExcludeLabels: []string{}, IgnoreChecks: []string{}, IgnoreWorkflows: []string{"deploy"}},
		},
		{
			name: "nothing at all",
			base: subscriptions.EditOf(0, subscriptions.Defaults()),
			want: stored(subscriptions.Defaults()),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := ReadSubscriptionForm(tt.values, tt.selected, tt.base)
			if e.Repository != tt.repo || e.RepositoryID != tt.base.RepositoryID {
				t.Errorf("read %+v", e)
			}
			if got := e.Settings(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("settings %+v, want %+v", got, tt.want)
			}
		})
	}
}

// formValues are a submission's values for settings, as Slack sends them.
func formValues(s records.SubscriptionSettings) (map[string]string, map[string][]string) {
	e := subscriptions.EditOf(0, s)
	checks := checksAll
	if s.RequiredChecksOnly {
		checks = checksRequired
	}
	var events []string
	for _, ev := range []struct {
		on    bool
		value subscriptions.Event
	}{{s.ReviewsComplete, subscriptions.ReviewsComplete}, {s.ChangesRequested, subscriptions.ChangesRequested}, {s.ChecksFailed, subscriptions.ChecksFailed}, {s.WorkflowFailed, subscriptions.WorkflowFailed}} {
		if ev.on {
			events = append(events, string(ev.value))
		}
	}
	return map[string]string{
			inputChecks: checks, inputRequireLabels: e.RequireLabels, inputExcludeLabels: e.ExcludeLabels,
			inputIgnoreChecks: e.IgnoreChecks, inputIgnoreWorkflows: e.IgnoreWorkflows,
		},
		map[string][]string{inputEvents: events}
}

// subscriptionSubmission is a submitted subscription form: typed is the
// repository typed, for a form with metadata m that has none.
func subscriptionSubmission(user chat.User, m subMetadata, typed string, s records.SubscriptionSettings) slackapp.Submission {
	values, selected := formValues(s)
	if m.Repository == 0 {
		values[inputRepository] = typed
	}
	return slackapp.Submission{User: user, ViewID: "VFORM", CallbackID: callbackSubscription,
		PrivateMetadata: m.encode(), Values: values, Selected: selected, Trigger: "trigger"}
}

func (f fixture) sub(t *testing.T, user chat.User, repo records.RepositoryID) records.Subscription {
	t.Helper()
	s, found, err := f.db.Subscription(ctx, user, repo)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("%v has no record for %d", user, repo)
	}
	return s
}

// listedOn returns the repositories a published tab lists, by their block
// IDs.
func listedOn(v slack.HomeTabViewRequest) []string {
	var out []string
	for _, b := range v.Blocks.BlockSet {
		if l, ok := b.(*slack.LayoutBlock); ok && strings.HasPrefix(l.BlockID, subscriptionBlock) {
			out = append(out, strings.TrimPrefix(l.BlockID, subscriptionBlock))
		}
	}
	return out
}

func TestSubscribeFromHome(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionSubscribe, ViewID: "VHOME", Trigger: "trigger"})
	calls := f.slack.expect(t, "views.open")
	if calls[0].Trigger != "trigger" {
		t.Errorf("opened with %q", calls[0].Trigger)
	}
	if got, want := mustJSON(t, calls[0].view(t)), mustJSON(t, SubscriptionFormView(SubscriptionForm{
		Edit: subscriptions.EditOf(0, subscriptions.Defaults())})); got != want {
		t.Errorf("opened %s, want the empty form", got)
	}

	s := customSettings()
	reply := f.ui.Submission(ctx, subscriptionSubmission(alice, subMetadata{}, " acme/api ", s))
	if !reflect.DeepEqual(reply, slackapp.SubmissionReply{}) {
		t.Errorf("reply %+v, want the form closed", reply)
	}
	got := f.sub(t, alice, apiRepo)
	if got.State != records.SubscriptionSubscribed || got.RepositoryName != "acme/api" || !reflect.DeepEqual(got.Settings, s) {
		t.Errorf("stored %+v", got)
	}
	if listed := listedOn(f.onePublished(t, alice)); !reflect.DeepEqual(listed, []string{"100"}) {
		t.Errorf("the tab lists %v", listed)
	}
	f.slack.expect(t)
}

func TestSubscriptionFormRefused(t *testing.T) {
	tests := []struct {
		name  string
		user  chat.User
		m     subMetadata
		typed string
		field string
		msg   string
	}{
		{name: "no such repository", user: alice, typed: "acme/nothing", field: inputRepository,
			msg: "PullCue can't find acme/nothing, or your GitHub account can't read it."},
		{name: "cannot read", user: alice, typed: "acme/secret", field: inputRepository,
			msg: "PullCue can't find acme/secret, or your GitHub account can't read it."},
		{name: "not owner/name", user: alice, typed: "api", field: inputRepository,
			msg: "Write the repository as owner/name, such as acme/api."},
		{name: "not linked", user: bob, typed: "acme/api", field: inputRepository,
			msg: "Link your GitHub account first: run /pullcue connect, then try again. PullCue needs it to check that you can read the repository."},
		{name: "fixed repository no longer available", user: alice, m: subMetadata{Repository: 999}, field: inputEvents,
			msg: "PullCue can't find acme/deleted, or your GitHub account can't read it."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, store.NewMemory())
			f.link(t, alice, 101, "octocat")
			f.seedSubs(t, records.Subscription{User: alice, Repository: 999, RepositoryName: "acme/deleted",
				State: records.SubscriptionSubscribed, Settings: subscriptions.Defaults()})
			reply := f.ui.Submission(ctx, subscriptionSubmission(tt.user, tt.m, tt.typed, subscriptions.Defaults()))
			if !reflect.DeepEqual(reply.Errors, map[string]string{tt.field: tt.msg}) || reply.View != nil {
				t.Errorf("reply %+v", reply)
			}
			if subs := f.subs(t, tt.user); len(subs) > 0 && tt.user != alice {
				t.Errorf("stored %+v", subs)
			}
			if got := f.subs(t, alice); len(got) != 1 {
				t.Errorf("alice has %+v", got)
			}
			f.nonePublished(t)
			f.slack.expect(t)
		})
	}
}

func TestSubscriptionFormAlreadySubscribed(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.seedSubs(t, records.Subscription{User: alice, Repository: apiRepo, RepositoryName: "acme/api",
		State: records.SubscriptionSubscribed, Settings: customSettings()})
	before := f.sub(t, alice, apiRepo)
	reply := f.ui.Submission(ctx, subscriptionSubmission(alice, subMetadata{}, "ACME/api", subscriptions.Defaults()))
	if reply.Errors != nil || reply.View == nil {
		t.Fatalf("reply %+v, want the form replaced", reply)
	}
	want := SubscriptionFormView(SubscriptionForm{Edit: subscriptions.EditOf(apiRepo, customSettings()), Name: "acme/api",
		Subscribed: true, Already: true})
	if got := mustJSON(t, reply.View); got != mustJSON(t, want) {
		t.Errorf("replaced with %s", got)
	}
	if after := f.sub(t, alice, apiRepo); !reflect.DeepEqual(after, before) {
		t.Errorf("stored %+v, want %+v", after, before)
	}
	f.nonePublished(t)
}

func TestEditFromHome(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.seedSubs(t, records.Subscription{User: alice, Repository: apiRepo, RepositoryName: "acme/api",
		State: records.SubscriptionSubscribed, Settings: customSettings()})
	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionEdit, Value: "100", Trigger: "trigger"})
	calls := f.slack.expect(t, "views.open")
	v := calls[0].view(t)
	if got, want := mustJSON(t, v), mustJSON(t, SubscriptionFormView(SubscriptionForm{
		Edit: subscriptions.EditOf(apiRepo, customSettings()), Name: "acme/api", Subscribed: true})); got != want {
		t.Errorf("opened %s", got)
	}

	s := subscriptions.Defaults()
	s.IgnoreWorkflows = []string{"deploy"}
	m, err := readSubMetadata(v.PrivateMetadata)
	if err != nil {
		t.Fatal(err)
	}
	if reply := f.ui.Submission(ctx, subscriptionSubmission(alice, m, "", s)); !reflect.DeepEqual(reply, slackapp.SubmissionReply{}) {
		t.Errorf("reply %+v", reply)
	}
	s.RequireLabels, s.ExcludeLabels, s.IgnoreChecks = []string{}, []string{}, []string{}
	if got := f.sub(t, alice, apiRepo); !reflect.DeepEqual(got.Settings, s) {
		t.Errorf("stored %+v", got.Settings)
	}
	f.onePublished(t, alice)

	// Edit of a repository unsubscribed since the tab was drawn draws it again.
	if _, err := f.ui.subs.Decline(ctx, alice, apiRepo); err != nil {
		t.Fatal(err)
	}
	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionEdit, Value: "100", Trigger: "trigger"})
	f.slack.expect(t)
	if listed := listedOn(f.onePublished(t, alice)); len(listed) != 0 {
		t.Errorf("the tab lists %v", listed)
	}
}

// Unsubscribe has been confirmed in Slack's dialog before the press
// arrives, so it unsubscribes at once, on a repository that is available
// and on one that is not, and draws the tab again.
func TestUnsubscribeFromHome(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.seedSubs(t,
		records.Subscription{User: alice, Repository: apiRepo, RepositoryName: "acme/api",
			State: records.SubscriptionSubscribed, Settings: subscriptions.Defaults()},
		records.Subscription{User: alice, Repository: 999, RepositoryName: "acme/deleted",
			State: records.SubscriptionSubscribed, Settings: customSettings()})
	if listed := listedOn(f.homeNow(t)); !reflect.DeepEqual(listed, []string{"100", "999"}) {
		t.Fatalf("the tab lists %v", listed)
	}
	unavailable := repoTexts(f.homeNow(t))[1]
	if !strings.Contains(unavailable, "Not available") {
		t.Fatalf("acme/deleted is listed as %q", unavailable)
	}

	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionUnsubscribe, Value: "999", Trigger: "trigger"})
	if got := f.sub(t, alice, 999); got.State != records.SubscriptionDeclined || !reflect.DeepEqual(got.Settings, customSettings()) {
		t.Errorf("stored %+v", got)
	}
	if listed := listedOn(f.onePublished(t, alice)); !reflect.DeepEqual(listed, []string{"100"}) {
		t.Errorf("the tab lists %v", listed)
	}

	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionUnsubscribe, Value: "100", Trigger: "trigger"})
	if got := f.sub(t, alice, apiRepo); got.State != records.SubscriptionDeclined {
		t.Errorf("stored %+v", got)
	}
	if v := f.onePublished(t, alice); !strings.Contains(mustJSON(t, v), "PullCue sends you no direct messages until you subscribe") {
		t.Errorf("the tab is not the empty one: %s", mustJSON(t, v))
	}

	// Pressed again from a tab drawn before: the tab is drawn again, and
	// nothing changes.
	before := f.sub(t, alice, apiRepo)
	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionUnsubscribe, Value: "100", Trigger: "trigger"})
	f.onePublished(t, alice)
	if after := f.sub(t, alice, apiRepo); !reflect.DeepEqual(after, before) {
		t.Errorf("stored %+v, want %+v", after, before)
	}
	// No view is opened to confirm: Slack's dialog did that.
	f.slack.expect(t)
	if strings.Contains(f.log.String(), "level=ERROR") || strings.Contains(f.log.String(), "level=WARN") {
		t.Errorf("log %s", f.log)
	}
}

// Edit on a repository that is not available, from a tab drawn while it
// was, opens its form, whose save is refused as the form test shows.
func TestEditUnavailableFromHome(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.seedSubs(t, records.Subscription{User: alice, Repository: 999, RepositoryName: "acme/deleted",
		State: records.SubscriptionSubscribed, Settings: customSettings()})
	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionEdit, Value: "999", Trigger: "trigger"})
	calls := f.slack.expect(t, "views.open")
	if got, want := mustJSON(t, calls[0].view(t)), mustJSON(t, SubscriptionFormView(SubscriptionForm{
		Edit: subscriptions.EditOf(999, customSettings()), Name: "acme/deleted", Subscribed: true})); got != want {
		t.Errorf("opened %s", got)
	}
	f.nonePublished(t)
}

// homeNow draws alice's tab and returns it.
func (f fixture) homeNow(t *testing.T) slack.HomeTabViewRequest {
	t.Helper()
	f.ui.HomeOpened(ctx, slackapp.HomeOpened{User: alice, Tab: slackapp.TabHome})
	return f.onePublished(t, alice)
}

func TestHomeButtonsIgnoreBadValues(t *testing.T) {
	for _, id := range []string{actionEdit, actionUnsubscribe} {
		for _, value := range []string{"", "x", "edit:100", "unsubscribe:100", "-1", "0"} {
			f := newFixture(t, store.NewMemory())
			f.link(t, alice, 101, "octocat")
			f.seedSubs(t, records.Subscription{User: alice, Repository: apiRepo, RepositoryName: "acme/api",
				State: records.SubscriptionSubscribed, Settings: subscriptions.Defaults()})
			f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: id, Value: value, Trigger: "trigger"})
			f.slack.expect(t)
			f.nonePublished(t)
			if got := f.sub(t, alice, apiRepo); got.State != records.SubscriptionSubscribed {
				t.Errorf("%s %q stored %+v", id, value, got)
			}
		}
	}
}

// offerFixture is a fixture where alice, linked as octocat, has been offered
// acme/api in a DM.
func offerFixture(t *testing.T) (fixture, chat.MessageRef) {
	t.Helper()
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	ref, err := f.sender.DM(ctx, alice, subscriptions.OfferMessage(records.PullRequest{Repository: "acme/api",
		Ref: records.PRRef{Repository: apiRepo, Number: 1}}, "https://github.com"))
	if err != nil {
		t.Fatal(err)
	}
	f.seedSubs(t, records.Subscription{User: alice, Repository: apiRepo, RepositoryName: "acme/api",
		State: records.SubscriptionOffered, Offer: ref})
	return f, ref
}

func offerPress(user chat.User, ref chat.MessageRef, button string) slackapp.Action {
	return slackapp.Action{User: user, Channel: chat.Channel{ID: "D1"}, Message: ref, ActionID: button, Value: "100", Trigger: "trigger"}
}

// The texts of the cards an offer for acme/api is edited to.
const (
	subscribedText = "Subscribed to acme/api\nYou will receive notifications for your PRs in this repository. You can adjust your settings in App Home"
	ignoredText    = "Repository acme/api ignored\nYou will receive no notifications for your PRs in this repository. You can subscribe in the App Home tab"
	offerText      = "Subscribe to repository acme/api?\n" +
		"You recently created a PR in acme/api. Would you like to receive notifications when your PRs in this repository need attention?"
)

// edited returns the text and buttons of the one edit of the offer since
// the fixture was made. An answered offer is a card with no icon, and a
// refused one keeps the offer's icon.
func (f fixture) edited(t *testing.T, ref chat.MessageRef) (string, []chat.Button) {
	t.Helper()
	edits := f.sender.CallsOf(chattest.OpEdit)
	if len(edits) != 1 || edits[0].Ref != ref {
		t.Fatalf("edits %+v, want one of the offer", edits)
	}
	m := edits[0].Message
	if m.Card == nil {
		t.Fatalf("the offer was edited to %+v, with no card", m)
	}
	if wantIcon := len(m.Buttons) > 0; (m.Card.Icon == chat.IconSubscribe) != wantIcon {
		t.Errorf("the edited offer has the icon %q and %d buttons", m.Card.Icon, len(m.Buttons))
	}
	return m.PlainText(), m.Buttons
}

func TestOfferSubscribe(t *testing.T) {
	f, ref := offerFixture(t)
	f.ui.Action(ctx, offerPress(alice, ref, subscriptions.ButtonSubscribe))
	if got := f.sub(t, alice, apiRepo); got.State != records.SubscriptionSubscribed ||
		!reflect.DeepEqual(got.Settings, stored(subscriptions.Defaults())) {
		t.Errorf("stored %+v", got)
	}
	if text, buttons := f.edited(t, ref); text != subscribedText || len(buttons) != 0 {
		t.Errorf("offer edited to %q with %v", text, buttons)
	}
	// Answering an offer does not draw the tab.
	f.nonePublished(t)
	f.slack.expect(t)
}

func TestOfferDecline(t *testing.T) {
	f, ref := offerFixture(t)
	f.ui.Action(ctx, offerPress(alice, ref, subscriptions.ButtonDecline))
	if got := f.sub(t, alice, apiRepo); got.State != records.SubscriptionDeclined {
		t.Errorf("stored %+v", got)
	}
	if text, buttons := f.edited(t, ref); text != ignoredText || len(buttons) != 0 {
		t.Errorf("offer edited to %q with %v", text, buttons)
	}
	f.nonePublished(t)
}

// An offer sent before it lost its Customize… button may still be in a DM.
// A press of that button is acknowledged like any unknown action, and does
// nothing.
func TestOldCustomizeButtonDoesNothing(t *testing.T) {
	f, ref := offerFixture(t)
	f.ui.Action(ctx, offerPress(alice, ref, "offer_customize"))
	f.slack.expect(t)
	f.nonePublished(t)
	if edits := f.sender.CallsOf(chattest.OpEdit); len(edits) != 0 {
		t.Errorf("edits %+v", edits)
	}
	if got := f.sub(t, alice, apiRepo); got.State != records.SubscriptionOffered {
		t.Errorf("stored %+v", got)
	}
	if strings.Contains(f.log.String(), "level=ERROR") || strings.Contains(f.log.String(), "level=WARN") {
		t.Errorf("log %s", f.log)
	}
}

// A press on an offer already answered on the App Home tab is applied: the
// last decision wins.
func TestOfferAnsweredFromHomeFirst(t *testing.T) {
	f, ref := offerFixture(t)
	reply := f.ui.Submission(ctx, subscriptionSubmission(alice, subMetadata{}, "acme/api", customSettings()))
	if !reflect.DeepEqual(reply, slackapp.SubmissionReply{}) {
		t.Fatalf("reply %+v", reply)
	}
	f.onePublished(t, alice)
	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionUnsubscribe, Value: "100", Trigger: "trigger"})
	f.onePublished(t, alice)
	if got := f.sub(t, alice, apiRepo); got.State != records.SubscriptionDeclined {
		t.Fatalf("stored %+v", got)
	}

	f.ui.Action(ctx, offerPress(alice, ref, subscriptions.ButtonSubscribe))
	got := f.sub(t, alice, apiRepo)
	if got.State != records.SubscriptionSubscribed || !reflect.DeepEqual(got.Settings, stored(subscriptions.Defaults())) {
		t.Errorf("stored %+v, want subscribed with the defaults", got)
	}
	if text, _ := f.edited(t, ref); text != subscribedText {
		t.Errorf("offer edited to %q", text)
	}
}

// The limit refuses a 51st subscription from the offer and from the form.
func TestSubscriptionLimitFromEachPlace(t *testing.T) {
	full := func(t *testing.T) (fixture, chat.MessageRef) {
		f, ref := offerFixture(t)
		for i := range subscriptions.Limit {
			f.seedSubs(t, records.Subscription{User: alice, Repository: records.RepositoryID(1000 + i), RepositoryName: "acme/r",
				State: records.SubscriptionSubscribed})
		}
		return f, ref
	}
	t.Run("the offer's Subscribe", func(t *testing.T) {
		f, ref := full(t)
		f.ui.Action(ctx, offerPress(alice, ref, subscriptions.ButtonSubscribe))
		text, buttons := f.edited(t, ref)
		wantText := offerText + "\n\nHowever, you have 50 subscriptions, the most PullCue allows. " +
			"You will need to remove one in App Home before you can subscribe to this one."
		if text != wantText || len(buttons) != 2 {
			t.Errorf("offer edited to %q with %v", text, buttons)
		}
		if got := f.sub(t, alice, apiRepo); got.State != records.SubscriptionOffered {
			t.Errorf("stored %+v", got)
		}
	})
	t.Run("Subscribe to a repository", func(t *testing.T) {
		f, _ := full(t)
		reply := f.ui.Submission(ctx, subscriptionSubmission(alice, subMetadata{}, "acme/web", subscriptions.Defaults()))
		if !reflect.DeepEqual(reply.Errors, map[string]string{inputRepository: subscriptions.MsgLimit}) {
			t.Errorf("reply %+v", reply)
		}
		f.nonePublished(t)
	})
}

func TestOfferButtonsIgnoreBadValues(t *testing.T) {
	f, ref := offerFixture(t)
	for _, value := range []string{"", "x", "-5"} {
		a := offerPress(alice, ref, subscriptions.ButtonSubscribe)
		a.Value = value
		f.ui.Action(ctx, a)
	}
	if edits := f.sender.CallsOf(chattest.OpEdit); len(edits) != 0 {
		t.Errorf("edits %+v", edits)
	}
	if got := f.sub(t, alice, apiRepo); got.State != records.SubscriptionOffered {
		t.Errorf("stored %+v", got)
	}
}

func TestSubscriptionFlowsLogNoValues(t *testing.T) {
	f, _ := offerFixture(t)
	f.ui.Submission(ctx, subscriptionSubmission(alice, subMetadata{}, "acme/VALUEMARKER", records.SubscriptionSettings{
		RequireLabels: []string{"LABELMARKER"}, IgnoreChecks: []string{"NAMEMARKER"}}))
	f.ui.Submission(ctx, subscriptionSubmission(alice, subMetadata{}, "acme/web", records.SubscriptionSettings{
		RequireLabels: []string{"LABELMARKER"}, IgnoreChecks: []string{"NAMEMARKER"}}))
	for _, marker := range []string{"VALUEMARKER", "LABELMARKER", "NAMEMARKER", "trigger"} {
		if strings.Contains(f.log.String(), marker) {
			t.Errorf("the log holds %s: %s", marker, f.log)
		}
	}
}

// stored is settings as a record reads them back, with no nil lists.
func stored(s records.SubscriptionSettings) records.SubscriptionSettings {
	for _, l := range []*[]string{&s.RequireLabels, &s.ExcludeLabels, &s.IgnoreChecks, &s.IgnoreWorkflows} {
		if *l == nil {
			*l = []string{}
		}
	}
	return s
}

func TestSubMetadata(t *testing.T) {
	for _, m := range []subMetadata{{}, {Repository: 100}} {
		got, err := readSubMetadata(m.encode())
		if err != nil || got != m {
			t.Errorf("round trip of %+v gave %+v, %v", m, got, err)
		}
	}
	if _, err := readSubMetadata("{not json"); err == nil {
		t.Error("bad metadata read")
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(subMetadata{Repository: 100}.encode()), &raw); err != nil ||
		raw["repository"] != float64(100) || len(raw) != 1 {
		t.Errorf("encoded %v", raw)
	}
}

// formState is the state Slack reports for view v as it was drawn, with
// typed laid over it: each input's value by block ID, as slackapp decodes
// them, and the boxes ticked. Inputs the view does not hold are not in it.
func formState(v slack.ModalViewRequest, typed map[string]string) (map[string]string, map[string][]string) {
	values, selected := map[string]string{}, map[string][]string{}
	for _, b := range v.Blocks.BlockSet {
		in, ok := b.(*slack.InputBlock)
		if !ok {
			continue
		}
		switch el := in.Element.(type) {
		case *slack.PlainTextInputBlockElement:
			values[in.BlockID] = el.InitialValue
		case *slack.RadioButtonsBlockElement:
			values[in.BlockID] = ""
			if el.InitialOption != nil {
				values[in.BlockID] = el.InitialOption.Value
			}
		case *slack.CheckboxGroupsBlockElement:
			values[in.BlockID] = ""
			selected[in.BlockID] = []string{}
			for _, o := range el.InitialOptions {
				selected[in.BlockID] = append(selected[in.BlockID], o.Value)
			}
		}
	}
	for id, s := range typed {
		values[id] = s
	}
	return values, selected
}

// tick is the action Slack sends when the boxes under "Notify me when" in
// view v, open as VFORM, are changed to events, after typed was entered.
func tick(user chat.User, v slack.ModalViewRequest, typed map[string]string, events ...subscriptions.Event) slackapp.Action {
	values, chosen := formState(v, typed)
	ticked := []string{}
	for _, e := range events {
		ticked = append(ticked, string(e))
	}
	chosen[inputEvents] = ticked
	return slackapp.Action{User: user, ViewID: "VFORM", PrivateMetadata: v.PrivateMetadata, ActionID: inputEvents,
		Selected: ticked, Values: values, Chosen: chosen, Trigger: "trigger"}
}

// submitted is view v submitted as it was drawn, with typed laid over it.
func submitted(user chat.User, v slack.ModalViewRequest, typed map[string]string) slackapp.Submission {
	values, selected := formState(v, typed)
	return slackapp.Submission{User: user, ViewID: "VFORM", CallbackID: callbackSubscription,
		PrivateMetadata: v.PrivateMetadata, Values: values, Selected: selected, Trigger: "trigger"}
}

// redrawn checks that the action's redraw sent views.update for VFORM and
// returns the view.
func (f fixture) redrawn(t *testing.T, a slackapp.Action) slack.ModalViewRequest {
	t.Helper()
	f.ui.Action(ctx, a)
	calls := f.slack.expect(t, "views.update")
	if calls[0].ViewID != "VFORM" {
		t.Fatalf("updated view %q", calls[0].ViewID)
	}
	return calls[0].view(t)
}

// sameFrame checks that a redraw kept what it must not change: a fixed
// repository, the notice, the title, the buttons and the metadata, and that
// every input
// in both views has the same block and action IDs, which is what Slack keeps
// entered values by.
func sameFrame(t *testing.T, before, after slack.ModalViewRequest) {
	t.Helper()
	frame := func(v slack.ModalViewRequest) string {
		v.Blocks = slack.Blocks{}
		return mustJSON(t, v)
	}
	if frame(before) != frame(after) {
		t.Errorf("the redraw changed the view from %s to %s", frame(before), frame(after))
	}
	// The blocks that are not inputs: the notice and a fixed repository.
	shown := func(v slack.ModalViewRequest) string {
		var out []slack.Block
		for _, b := range v.Blocks.BlockSet {
			if _, ok := b.(*slack.InputBlock); !ok {
				out = append(out, b)
			}
		}
		return mustJSON(t, out)
	}
	if shown(before) != shown(after) {
		t.Errorf("the blocks that are not inputs changed from %s to %s", shown(before), shown(after))
	}
	ids := func(v slack.ModalViewRequest) map[string]string {
		out := map[string]string{}
		for _, b := range v.Blocks.BlockSet {
			if in, ok := b.(*slack.InputBlock); ok {
				var el struct {
					ActionID string `json:"action_id"`
				}
				if err := json.Unmarshal([]byte(mustJSON(t, in.Element)), &el); err != nil {
					t.Fatal(err)
				}
				out[in.BlockID] = el.ActionID
			}
		}
		return out
	}
	a := ids(after)
	for block, action := range ids(before) {
		if got, ok := a[block]; ok && got != action {
			t.Errorf("input %s's action ID changed from %s to %s", block, action, got)
		}
	}
}

// initial is what the input with the block ID starts with in a view: a
// text input's text or the option chosen.
func initial(t *testing.T, v slack.ModalViewRequest, id string) string {
	t.Helper()
	values, _ := formState(v, nil)
	s, ok := values[id]
	if !ok {
		t.Fatalf("the view has no input %s", id)
	}
	return s
}

// The edit form opens without the fields of an event that is off, and
// ticking and clearing the boxes adds and removes them, keeping what was
// typed in the others. Saving with fields hidden keeps their stored values.
func TestSubscriptionFormRedraw(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	s := customSettings()
	s.ReviewsComplete, s.ChecksFailed, s.WorkflowFailed, s.RequiredChecksOnly = true, false, true, false
	f.seedSubs(t, records.Subscription{User: alice, Repository: apiRepo, RepositoryName: "acme/api",
		State: records.SubscriptionSubscribed, Settings: s})
	all := []string{inputEvents, inputRequireLabels, inputExcludeLabels, inputChecks, inputIgnoreChecks, inputIgnoreWorkflows}
	rc, cf, wf := subscriptions.ReviewsComplete, subscriptions.ChecksFailed, subscriptions.WorkflowFailed

	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionEdit, Value: "100", Trigger: "trigger"})
	v0 := f.slack.expect(t, "views.open")[0].view(t)
	if got := inputIDs(v0); !reflect.DeepEqual(got, []string{inputEvents, inputRequireLabels, inputExcludeLabels, inputIgnoreWorkflows}) {
		t.Fatalf("opened with %v", got)
	}

	// Ticking Checks fail shows its fields with the stored values, and keeps
	// what was typed in the labels.
	v1 := f.redrawn(t, tick(alice, v0, map[string]string{inputRequireLabels: "typed label"}, rc, cf, wf))
	sameFrame(t, v0, v1)
	if got := inputIDs(v1); !reflect.DeepEqual(got, all) {
		t.Fatalf("redrawn with %v", got)
	}
	for id, want := range map[string]string{inputRequireLabels: "typed label", inputExcludeLabels: "wip",
		inputChecks: checksAll, inputIgnoreChecks: "test (ubuntu-latest, 1.27)\nlint", inputIgnoreWorkflows: "deploy"} {
		if got := initial(t, v1, id); got != want {
			t.Errorf("%s starts with %q, want %q", id, got, want)
		}
	}
	if _, sel := formState(v1, nil); !reflect.DeepEqual(sel[inputEvents], []string{"reviews_complete", "checks_failed", "workflow_failed"}) {
		t.Errorf("boxes ticked %v", sel[inputEvents])
	}

	// A field hidden and shown again starts from the stored value, not from
	// what was typed in it before.
	v1b := f.redrawn(t, tick(alice, v1, map[string]string{inputIgnoreChecks: "typed check", inputChecks: checksRequired}, rc, wf))
	if got := inputIDs(v1b); !reflect.DeepEqual(got, []string{inputEvents, inputRequireLabels, inputExcludeLabels, inputIgnoreWorkflows}) {
		t.Fatalf("redrawn with %v", got)
	}
	v1c := f.redrawn(t, tick(alice, v1b, nil, rc, cf, wf))
	if got := initial(t, v1c, inputIgnoreChecks); got != "test (ubuntu-latest, 1.27)\nlint" {
		t.Errorf("ignore checks shown again with %q", got)
	}
	if got := initial(t, v1c, inputChecks); got != checksAll {
		t.Errorf("checks shown again with %q", got)
	}

	// Clearing the workflow box hides Ignore workflows and keeps the checks
	// fields as they were.
	v2 := f.redrawn(t, tick(alice, v1c, map[string]string{inputIgnoreChecks: "only this"}, rc, cf))
	sameFrame(t, v1c, v2)
	if got := inputIDs(v2); !reflect.DeepEqual(got, all[:5]) {
		t.Fatalf("redrawn with %v", got)
	}
	if got := initial(t, v2, inputIgnoreChecks); got != "only this" {
		t.Errorf("ignore checks starts with %q", got)
	}

	// Clearing Checks fail too leaves the labels.
	v3 := f.redrawn(t, tick(alice, v2, map[string]string{inputExcludeLabels: "skip me"}, rc))
	sameFrame(t, v2, v3)
	if got := inputIDs(v3); !reflect.DeepEqual(got, all[:3]) {
		t.Fatalf("redrawn with %v", got)
	}

	// Saving keeps the hidden fields' stored values.
	if reply := f.ui.Submission(ctx, submitted(alice, v3, nil)); !reflect.DeepEqual(reply, slackapp.SubmissionReply{}) {
		t.Fatalf("reply %+v", reply)
	}
	want := records.SubscriptionSettings{ReviewsComplete: true, RequireLabels: []string{"typed label"},
		ExcludeLabels: []string{"skip me"}, IgnoreChecks: s.IgnoreChecks, IgnoreWorkflows: s.IgnoreWorkflows}
	if got := f.sub(t, alice, apiRepo); !reflect.DeepEqual(got.Settings, want) {
		t.Errorf("stored %+v, want %+v", got.Settings, want)
	}
	f.onePublished(t, alice)
	f.slack.expect(t)
	if strings.Contains(f.log.String(), "level=ERROR") || strings.Contains(f.log.String(), "level=WARN") {
		t.Errorf("log %s", f.log)
	}
}

// A new subscription's form redraws the same way, keeps the repository
// typed, still shows a refusal beside it, and saves the defaults for the
// fields hidden, not the settings of a record the user turned down.
func TestNewSubscriptionFormRedraw(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	declined := customSettings()
	declined.IgnoreWorkflows = []string{"deploy"}
	f.seedSubs(t, records.Subscription{User: alice, Repository: apiRepo, RepositoryName: "acme/api",
		State: records.SubscriptionDeclined, Settings: declined})

	f.ui.Action(ctx, slackapp.Action{User: alice, ActionID: actionSubscribe, ViewID: "VHOME", Trigger: "trigger"})
	v0 := f.slack.expect(t, "views.open")[0].view(t)
	v1 := f.redrawn(t, tick(alice, v0, map[string]string{inputRepository: "acme/nothing", inputRequireLabels: "frontend"},
		subscriptions.ReviewsComplete))
	sameFrame(t, v0, v1)
	if got := inputIDs(v1); !reflect.DeepEqual(got, []string{inputRepository, inputEvents, inputRequireLabels, inputExcludeLabels}) {
		t.Fatalf("redrawn with %v", got)
	}
	if v1.Title.Text != "New subscription" || v1.Submit.Text != "Subscribe" {
		t.Errorf("redrawn as %q with %q", v1.Title.Text, v1.Submit.Text)
	}
	if got := initial(t, v1, inputRepository); got != "acme/nothing" {
		t.Errorf("the repository starts with %q", got)
	}

	reply := f.ui.Submission(ctx, submitted(alice, v1, nil))
	if !reflect.DeepEqual(reply.Errors, map[string]string{inputRepository: "PullCue can't find acme/nothing, or your GitHub account can't read it."}) ||
		reply.View != nil {
		t.Errorf("reply %+v", reply)
	}
	f.nonePublished(t)

	reply = f.ui.Submission(ctx, submitted(alice, v1, map[string]string{inputRepository: "acme/api"}))
	if !reflect.DeepEqual(reply, slackapp.SubmissionReply{}) {
		t.Fatalf("reply %+v", reply)
	}
	want := records.SubscriptionSettings{ReviewsComplete: true, RequiredChecksOnly: true, RequireLabels: []string{"frontend"},
		ExcludeLabels: []string{}, IgnoreChecks: []string{}, IgnoreWorkflows: []string{}}
	if got := f.sub(t, alice, apiRepo); got.State != records.SubscriptionSubscribed || !reflect.DeepEqual(got.Settings, want) {
		t.Errorf("stored %+v, want %+v", got, want)
	}
	f.onePublished(t, alice)
}

// The form that says the user is subscribed already keeps saying so when it
// is drawn again.
func TestSubscriptionFormRedrawKeepsNotice(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.seedSubs(t, records.Subscription{User: alice, Repository: apiRepo, RepositoryName: "acme/api",
		State: records.SubscriptionSubscribed, Settings: customSettings()})
	reply := f.ui.Submission(ctx, subscriptionSubmission(alice, subMetadata{}, "acme/api", subscriptions.Defaults()))
	if reply.View == nil {
		t.Fatalf("reply %+v", reply)
	}
	const notice = "You are subscribed to acme/api already. These are its settings."
	if !strings.Contains(mustJSON(t, reply.View), notice) {
		t.Fatalf("replaced with %s", mustJSON(t, reply.View))
	}
	v := f.redrawn(t, tick(alice, *reply.View, nil, subscriptions.ChecksFailed, subscriptions.WorkflowFailed))
	sameFrame(t, *reply.View, v)
	if !strings.Contains(mustJSON(t, v), notice) {
		t.Errorf("redrawn as %s", mustJSON(t, v))
	}
}

func TestSubscriptionFormRedrawBadState(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	v := SubscriptionFormView(SubscriptionForm{Edit: subscriptions.EditOf(0, subscriptions.Defaults())})
	a := tick(alice, v, nil)
	a.PrivateMetadata = "{not json"
	f.ui.Action(ctx, a)
	a = tick(alice, v, nil)
	a.ViewID = ""
	f.ui.Action(ctx, a)
	f.slack.expect(t)
	if n := strings.Count(f.log.String(), "level=WARN"); n != 2 {
		t.Errorf("log %s", f.log)
	}
}
