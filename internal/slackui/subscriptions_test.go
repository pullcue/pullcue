package slackui

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
)

// The fake GitHub's repositories, by ID.
const (
	apiRepo    records.RepositoryID = 100
	webRepo    records.RepositoryID = 101
	secretRepo records.RepositoryID = 102
)

// slackDelivery is the delivery the fixture's screens are for.
const slackDelivery records.DeliveryName = "slack"

// The GitHub accounts alice links. The fake GitHub lets octocat read acme/api
// and acme/web.
var (
	octocat = settings.Account{ID: 101, Login: "octocat"}
	work    = settings.Account{ID: 102, Login: "octocat-work"}
)

// ticks are the form's boxes, in the order shown.
func ticks(reviews, changes, checks, workflow bool) records.Boxes {
	return records.Boxes{settings.ReviewsComplete: reviews, settings.ChangesRequested: changes,
		settings.ChecksFailed: checks, settings.WorkflowFailed: workflow}
}

// customFilters are filters other than the defaults, with names that hold
// commas.
func customFilters() records.RepoFilters {
	return records.RepoFilters{
		RequireLabels:   []string{"frontend", "needs review"},
		ExcludeLabels:   []string{"wip"},
		IgnoreChecks:    []string{"test (ubuntu-latest, 1.27)", "lint"},
		IgnoreWorkflows: []string{"deploy"},
	}
}

// chosen is octocat's record for a repository that is on, with boxes set on
// Slack, or nil for none set.
func chosen(repo records.RepositoryID, name string, boxes records.Boxes, f records.RepoFilters) records.PersonRepo {
	r := records.PersonRepo{Person: octocat.ID, Repository: repo, RepositoryName: name, State: records.RepoOn, Filters: f}
	if boxes != nil {
		r.Boxes = map[records.DeliveryName]records.Boxes{slackDelivery: boxes}
	}
	return r
}

// customRepo is acme/api with settings other than the defaults: only Checks
// fail is ticked.
func customRepo() records.PersonRepo {
	return chosen(apiRepo, "acme/api", ticks(false, false, true, false), customFilters())
}

// shownAs is a repository as settings.Service gives it, for a person whose
// defaults are every box ticked.
func shownAs(r records.PersonRepo, available bool) settings.Repository {
	p := records.Person{ID: r.Person, Deliveries: map[records.DeliveryName]records.PersonDelivery{
		slackDelivery: {Defaults: ticks(true, true, true, true)}}}
	return settings.Repository{PersonRepo: r, Available: available,
		Results: map[records.DeliveryName][]settings.Box{slackDelivery: settings.Boxes(p, r, slackDelivery)}}
}

// newForm is octocat's form for a typed repository.
func newForm() SubscriptionForm {
	defaults := shownAs(records.PersonRepo{}, true).Results[slackDelivery]
	return formOf(octocat, 0, settings.Settings{Deliveries: []settings.PersonDelivery{
		{Delivery: settings.Delivery{Name: "other"}},
		{Delivery: settings.Delivery{Name: slackDelivery}, On: true, Defaults: defaults},
	}}, slackDelivery)
}

// editForm is octocat's form for a repository.
func editForm(r records.PersonRepo) SubscriptionForm {
	return formOf(octocat, r.Repository, settings.Settings{Repositories: []settings.Repository{shownAs(r, true)}}, slackDelivery)
}

// The form's golden files: new and edit, each with every box ticked, with
// "Checks fail" cleared, with "A workflow fails after merge" cleared, and
// with both cleared.
func TestSubscriptionFormView(t *testing.T) {
	for name, form := range map[string]SubscriptionForm{
		"new":  newForm(),
		"edit": editForm(chosen(apiRepo, "acme/api", nil, customFilters())),
	} {
		for _, c := range []struct {
			suffix           string
			checks, workflow bool
		}{{"", true, true}, {".nochecks", false, true}, {".noworkflow", true, false}, {".neither", false, false}} {
			f := form
			f.Ticks = ticks(true, true, c.checks, c.workflow)
			golden(t, "subscription."+name+c.suffix+".json", SubscriptionFormView(f))
		}
	}
	// A box set for the repository is marked, ticked or not.
	golden(t, "subscription.edit.own.json", SubscriptionFormView(editForm(chosen(apiRepo, "acme/api",
		records.Boxes{settings.ReviewsComplete: true, settings.ChecksFailed: false}, settings.DefaultFilters()))))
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
		for _, f := range []SubscriptionForm{newForm(), editForm(customRepo())} {
			f.Ticks = ticks(true, true, tt.checks, tt.workflow)
			want := tt.want
			if f.Repository == 0 {
				want = append([]string{inputRepository}, want...)
			}
			if got := inputIDs(SubscriptionFormView(f)); !reflect.DeepEqual(got, want) {
				t.Errorf("checks %v, workflow %v, repository %d: inputs %v, want %v", tt.checks, tt.workflow, f.Repository, got, want)
			}
		}
	}
	// Only the boxes send an action.
	for _, b := range SubscriptionFormView(newForm()).Blocks.BlockSet {
		if in, ok := b.(*slack.InputBlock); ok && in.DispatchAction != (in.BlockID == inputEvents) {
			t.Errorf("input %s dispatches %v", in.BlockID, in.DispatchAction)
		}
	}
}

// The boxes a form ticks are those of its own delivery, from the repository's
// record or, for one with none, from the person's defaults.
func TestFormOf(t *testing.T) {
	both := marksOf([]settings.Box{{Kind: settings.ReviewsComplete, Set: true, New: true}, {Kind: settings.ChecksFailed, New: true}, {Kind: settings.WorkflowFailed}})
	if want := map[records.Kind]string{settings.ReviewsComplete: "Set for this repository", settings.ChecksFailed: "New"}; !maps.Equal(both, want) {
		t.Errorf("marks %v, want %v", both, want)
	}
	own := editForm(chosen(apiRepo, "acme/api", records.Boxes{settings.ChecksFailed: true}, settings.DefaultFilters()))
	if want := map[records.Kind]string{settings.ChecksFailed: "Set for this repository"}; !maps.Equal(own.Marks, want) || !maps.Equal(own.Ticks, ticks(true, true, true, true)) {
		t.Errorf("a form with one box set marks %v and ticks %v", own.Marks, own.Ticks)
	}

	if f := editForm(customRepo()); !maps.Equal(f.Ticks, ticks(false, false, true, false)) || !maps.Equal(f.Shown, f.Ticks) ||
		f.Name != "acme/api" || f.RequiredChecksOnly || f.IgnoreChecks != "test (ubuntu-latest, 1.27)\nlint" || f.RequireLabels != "frontend, needs review" {
		t.Errorf("a repository's form is %+v", f)
	}
	if f := newForm(); !maps.Equal(f.Ticks, ticks(true, true, true, true)) || !maps.Equal(f.Shown, f.Ticks) || !f.RequiredChecksOnly || f.Account != octocat {
		t.Errorf("a new form is %+v", f)
	}
}

// TestSubscriptionViewLimits checks the form against Slack's limits for a modal.
func TestSubscriptionViewLimits(t *testing.T) {
	var long records.RepoFilters
	for range 30 {
		long.IgnoreChecks = append(long.IgnoreChecks, strings.Repeat("c", 90))
	}
	full := editForm(chosen(apiRepo, strings.Repeat("o", 39)+"/"+strings.Repeat("r", 100), nil, long))
	full.Already = true
	typed := newForm()
	typed.Account.Login = strings.Repeat("a", 39)
	for _, v := range []slack.ModalViewRequest{SubscriptionFormView(typed), SubscriptionFormView(full)} {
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
	defaults := settings.DefaultFilters()
	tests := []struct {
		name     string
		values   map[string]string
		selected map[string][]string
		base     SubscriptionForm
		typed    string
		// set are the boxes the change names, and filters what the base's
		// filters become.
		set     records.Boxes
		filters records.RepoFilters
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
			base:     newForm(),
			typed:    "acme/api",
			set:      records.Boxes{settings.ReviewsComplete: false},
			filters: records.RepoFilters{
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
			base:     editForm(customRepo()),
			set:      records.Boxes{settings.ChecksFailed: false},
			filters: records.RepoFilters{RequiredChecksOnly: true,
				RequireLabels: []string{}, ExcludeLabels: []string{}, IgnoreChecks: []string{}, IgnoreWorkflows: []string{}},
		},
		{
			name:     "checks and workflow fields hidden",
			values:   map[string]string{inputRequireLabels: "backend", inputExcludeLabels: ""},
			selected: map[string][]string{inputEvents: {"reviews_complete"}},
			base:     editForm(customRepo()),
			set:      records.Boxes{settings.ReviewsComplete: true, settings.ChecksFailed: false},
			filters: records.RepoFilters{RequireLabels: []string{"backend"}, ExcludeLabels: []string{},
				IgnoreChecks: customFilters().IgnoreChecks, IgnoreWorkflows: customFilters().IgnoreWorkflows},
		},
		{
			name:     "checks fields hidden in a new form",
			values:   map[string]string{inputRepository: "acme/api", inputIgnoreWorkflows: "deploy"},
			selected: map[string][]string{inputEvents: {"reviews_complete", "changes_requested", "workflow_failed"}},
			base:     newForm(),
			typed:    "acme/api",
			set:      records.Boxes{settings.ChecksFailed: false},
			filters:  records.RepoFilters{RequiredChecksOnly: true, IgnoreWorkflows: []string{"deploy"}},
		},
		{
			name:    "nothing at all",
			base:    newForm(),
			filters: defaults,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := ReadSubscriptionForm(tt.values, tt.selected, tt.base)
			if f.Typed != tt.typed || f.Repository != tt.base.Repository || f.Account != tt.base.Account {
				t.Errorf("read %+v", f)
			}
			c := f.change(tt.values, slackDelivery)
			if c.Follow != nil || !maps.Equal(c.Set[slackDelivery], tt.set) || (len(tt.set) == 0) != (c.Set == nil) {
				t.Errorf("boxes %v and followed %v, want %v and none", c.Set, c.Follow, tt.set)
			}
			got := defaults
			if tt.base.Repository != 0 {
				got = customFilters()
			}
			for _, l := range []struct{ to, from *[]string }{{&got.RequireLabels, c.RequireLabels}, {&got.ExcludeLabels, c.ExcludeLabels},
				{&got.IgnoreChecks, c.IgnoreChecks}, {&got.IgnoreWorkflows, c.IgnoreWorkflows}} {
				if l.from != nil {
					*l.to = *l.from
				}
			}
			if c.RequiredChecksOnly != nil {
				got.RequiredChecksOnly = *c.RequiredChecksOnly
			}
			if !reflect.DeepEqual(got, tt.filters) {
				t.Errorf("filters %+v, want %+v", got, tt.filters)
			}
		})
	}
}

// customTyped is what customFilters are typed as, with All checks chosen.
func customTyped(repository string) map[string]string {
	return map[string]string{inputRepository: repository, inputChecks: checksAll,
		inputRequireLabels: "frontend, needs review", inputExcludeLabels: "wip",
		inputIgnoreChecks: "test (ubuntu-latest, 1.27)\nlint", inputIgnoreWorkflows: "deploy"}
}

// savingDefaults is a form of defaults submitted with the kinds ticked.
func savingDefaults(user chat.User, v slack.ModalViewRequest, kinds ...records.Kind) slackapp.Submission {
	s := submitted(user, v, nil)
	s.CallbackID = v.CallbackID
	s.Selected[inputDefaults] = []string{}
	for _, k := range kinds {
		s.Selected[inputDefaults] = append(s.Selected[inputDefaults], string(k))
	}
	return s
}

// typing is the empty form of octocat's, submitted by user with a repository
// typed and nothing else changed.
func typing(user chat.User, repository string) slackapp.Submission {
	return submitted(user, SubscriptionFormView(newForm()), map[string]string{inputRepository: repository})
}

// press is a press of one of the App Home tab's buttons.
func press(user chat.User, button, value string) slackapp.Action {
	return slackapp.Action{User: user, ActionID: button, Value: value, ViewID: "VHOME", Trigger: "trigger"}
}

// opened presses a button that opens the form, and returns the form.
func (f fixture) opened(t *testing.T, button, value string) slack.ModalViewRequest {
	t.Helper()
	f.ui.Action(ctx, press(alice, button, value))
	calls := f.slack.expect(t, "views.open")
	if calls[0].Trigger != "trigger" {
		t.Errorf("opened with %q", calls[0].Trigger)
	}
	return calls[0].view(t)
}

// choose stores people's records for repositories as they are.
func (f fixture) choose(t *testing.T, repos ...records.PersonRepo) {
	t.Helper()
	for _, r := range repos {
		if _, err := f.db.CreatePersonRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
}

// repos returns a GitHub account's records.
func (f fixture) repos(t *testing.T, id records.GitHubUserID) []records.PersonRepo {
	t.Helper()
	r, err := f.db.PersonRepos(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// repo returns octocat's record for a repository.
func (f fixture) repo(t *testing.T, repo records.RepositoryID) records.PersonRepo {
	t.Helper()
	r, found, err := f.db.PersonRepo(ctx, octocat.ID, repo)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("octocat has no record for %d", repo)
	}
	return r
}

// asStored are filters as a record reads them back, with no nil lists.
func asStored(f records.RepoFilters) records.RepoFilters {
	for _, l := range []*[]string{&f.RequireLabels, &f.ExcludeLabels, &f.IgnoreChecks, &f.IgnoreWorkflows} {
		if *l == nil {
			*l = []string{}
		}
	}
	return f
}

// hasChosen checks a record's state, the boxes set on Slack and the filters.
func hasChosen(t *testing.T, r records.PersonRepo, state records.RepoState, boxes records.Boxes, f records.RepoFilters) {
	t.Helper()
	if r.State != state || !maps.Equal(r.Boxes[slackDelivery], boxes) || !reflect.DeepEqual(asStored(r.Filters), asStored(f)) {
		t.Errorf("stored %+v, want %s with the boxes %v and the filters %+v", r, state, boxes, f)
	}
}

// logIsQuiet checks that nothing was logged as a warning or an error.
func (f fixture) logIsQuiet(t *testing.T) {
	t.Helper()
	if strings.Contains(f.log.String(), "level=ERROR") || strings.Contains(f.log.String(), "level=WARN") {
		t.Errorf("log %s", f.log)
	}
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

// saved submits a subscription form, and checks that it says it is saving and then
// that the repository's subscription was saved.
func (f fixture) saved(t *testing.T, s slackapp.Submission, name string) {
	t.Helper()
	m, err := readSubMetadata(s.PrivateMetadata)
	if err != nil {
		t.Fatal(err)
	}
	title, want := "New subscription", "Subscribed to "+name
	if m.Repository != 0 {
		title, want = "Edit subscription", "Saved your settings for "+name
	}
	before := len(f.sender.Calls())
	if v := f.result(t, s); v.CallbackID != callbackResult || v.Title.Text != title || v.Close.Text != "Close" || v.Submit != nil ||
		!slices.Equal(sections(v), []string{want}) {
		t.Fatalf("showed %s, want %q", mustJSON(t, v), want)
	}
	if calls := f.sender.Calls()[before:]; len(calls) != 0 {
		t.Errorf("sent %+v", calls)
	}
}

// result submits a subscription form, and returns what replaced the view that
// said it was saving.
func (f fixture) result(t *testing.T, s slackapp.Submission) slack.ModalViewRequest {
	t.Helper()
	m, err := readSubMetadata(s.PrivateMetadata)
	if err != nil {
		t.Fatal(err)
	}
	f.waits(t, s, subscriptionTitle(m.Repository), "Saving…")
	c := f.slack.expect(t, "views.update")[0]
	if c.ViewID != "VFORM" {
		t.Errorf("updated %q", c.ViewID)
	}
	return c.view(t)
}

func TestSubscribeFromHome(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	v := f.opened(t, actionSubscribe, "101")
	if got, want := mustJSON(t, v), mustJSON(t, SubscriptionFormView(newForm())); got != want {
		t.Errorf("opened %s, want the empty form", got)
	}

	s := submitted(alice, v, customTyped(" acme/api "))
	s.Selected[inputEvents] = []string{"checks_failed"}
	f.saved(t, s, "acme/api")
	got := f.repo(t, apiRepo)
	if got.RepositoryName != "acme/api" {
		t.Errorf("stored %+v", got)
	}
	// Checks fail was ticked already, as the default is, so it is not set.
	hasChosen(t, got, records.RepoOn, records.Boxes{settings.ReviewsComplete: false, settings.ChangesRequested: false,
		settings.WorkflowFailed: false}, customFilters())
	if listed := listedOn(f.onePublished(t, alice)); !reflect.DeepEqual(listed, []string{"101/100"}) {
		t.Errorf("the tab lists %v", listed)
	}
	f.slack.expect(t)
}

// The button of each account's section opens that account's form, and saving
// it subscribes that account alone.
func TestSubscribeWithTheSecondAccount(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.link(t, alice, 102, "octocat-work")
	f.github.mu.Lock()
	f.github.perms["acme/api octocat-work"] = githubapp.PermissionRead
	f.github.mu.Unlock()
	f.choose(t, customRepo())
	before := f.repo(t, apiRepo)

	v := f.opened(t, actionSubscribe, "102")
	if got := mustJSON(t, v); !strings.Contains(got, "Your GitHub account @octocat-work must be able to read it.") {
		t.Errorf("opened %s, want it to name the second account", got)
	}
	f.saved(t, submitted(alice, v, map[string]string{inputRepository: "acme/api"}), "acme/api")
	got := f.repos(t, work.ID)
	if len(got) != 1 {
		t.Fatalf("the second account has %+v, want one repository", got)
	}
	hasChosen(t, got[0], records.RepoOn, nil, settings.DefaultFilters())
	if after := f.repo(t, apiRepo); !reflect.DeepEqual(after, before) {
		t.Errorf("the first account's record became %+v", after)
	}
	if listed := listedOn(f.onePublished(t, alice)); !reflect.DeepEqual(listed, []string{"101/100", "102/100"}) {
		t.Errorf("the tab lists %v", listed)
	}

	// Edit and Unsubscribe are for the account in the button too.
	if v := f.opened(t, actionEdit, "102/100"); !strings.Contains(v.PrivateMetadata, `"account":102`) {
		t.Errorf("Edit opened a form with %s", v.PrivateMetadata)
	}
	f.ui.Action(ctx, press(alice, actionUnsubscribe, "102/100"))
	if listed := listedOn(f.onePublished(t, alice)); !reflect.DeepEqual(listed, []string{"101/100"}) {
		t.Errorf("the tab lists %v", listed)
	}
}

func TestSubscriptionFormRefused(t *testing.T) {
	gone := editForm(chosen(999, "acme/deleted", nil, settings.DefaultFilters()))
	const notLinked = "Link your GitHub account first: run /pullcue connect, then try again. PullCue needs it to check that you can read the repository."
	tests := []struct {
		name  string
		s     slackapp.Submission
		field string // Empty if the form cannot come back.
		msg   string
	}{
		{"no such repository", typing(alice, "acme/nothing"), inputRepository,
			"PullCue can't find acme/nothing, or your GitHub account can't read it."},
		{"cannot read", typing(alice, "acme/secret"), inputRepository,
			"PullCue can't find acme/secret, or your GitHub account can't read it."},
		{"not owner/name", typing(alice, "api"), inputRepository,
			"Write the repository as owner/name, such as acme/api."},
		{"another person's account", typing(bob, "acme/api"), "", notLinked},
		{"another person's repository", submitted(bob, SubscriptionFormView(gone), nil), "", notLinked},
		{"fixed repository no longer available", submitted(alice, SubscriptionFormView(gone), nil), inputEvents,
			"PullCue can't find acme/deleted, or your GitHub account can't read it."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, store.NewMemory())
			f.link(t, alice, 101, "octocat")
			f.link(t, bob, 103, "hubber")
			f.choose(t, chosen(999, "acme/deleted", nil, settings.DefaultFilters()))
			before := f.repos(t, octocat.ID)
			v := f.result(t, tt.s)
			if got := sections(v); got[0] != "Your subscription was not saved." {
				t.Errorf("starts with %q", got[0])
			}
			if tt.field == "" {
				if v.CallbackID != callbackResult || sections(v)[1] != tt.msg {
					t.Errorf("showed %s", mustJSON(t, v))
				}
			} else if v.CallbackID != callbackSubscription || v.PrivateMetadata != tt.s.PrivateMetadata ||
				!maps.Equal(under(v), map[string]string{tt.field: tt.msg}) {
				t.Errorf("showed %s", mustJSON(t, v))
			} else if got, want := mustJSON(t, submitted(tt.s.User, v, nil)), mustJSON(t, tt.s); got != want {
				t.Errorf("submitting the form again sends %s, want %s", got, want)
			}

			// If the view cannot be drawn, a direct message says it.
			f.slack.failWith("views.update", "internal_error")
			f.submit(tt.s)
			f.expectDM(t, tt.s.User, "Your subscription was not saved.\n"+tt.msg+"\nOpen the Home tab to try again.")
			f.slack.expect(t, "views.update")
			if got := f.repos(t, 103); len(got) != 0 {
				t.Errorf("hubber has %+v", got)
			}
			if got := f.repos(t, octocat.ID); !reflect.DeepEqual(got, before) {
				t.Errorf("octocat has %+v, want %+v", got, before)
			}
			f.nonePublished(t)
			f.slack.expect(t)
		})
	}
}

func TestSubscriptionFormAlreadySubscribed(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.choose(t, customRepo())
	before := f.repo(t, apiRepo)
	v := f.result(t, typing(alice, "ACME/api"))
	want := editForm(customRepo())
	want.Already = true
	if got := mustJSON(t, v); got != mustJSON(t, SubscriptionFormView(want)) {
		t.Errorf("replaced with %s", got)
	}
	if after := f.repo(t, apiRepo); !reflect.DeepEqual(after, before) {
		t.Errorf("stored %+v, want %+v", after, before)
	}
	f.nonePublished(t)
}

func TestEditFromHome(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.choose(t, customRepo())
	v := f.opened(t, actionEdit, "101/100")
	if got, want := mustJSON(t, v), mustJSON(t, SubscriptionFormView(editForm(customRepo()))); got != want {
		t.Errorf("opened %s", got)
	}

	s := submitted(alice, v, map[string]string{inputChecks: checksRequired, inputRequireLabels: "", inputExcludeLabels: "",
		inputIgnoreChecks: "", inputIgnoreWorkflows: "release"})
	s.Selected[inputEvents] = []string{"reviews_complete", "changes_requested", "checks_failed", "workflow_failed"}
	f.saved(t, s, "acme/api")
	hasChosen(t, f.repo(t, apiRepo), records.RepoOn, ticks(true, true, true, true),
		records.RepoFilters{RequiredChecksOnly: true, IgnoreWorkflows: []string{"release"}})
	f.onePublished(t, alice)

	// Edit of a repository unsubscribed since the tab was drawn draws it again.
	if _, err := f.ui.settings.Ignore(ctx, octocat, apiRepo); err != nil {
		t.Fatal(err)
	}
	f.ui.Action(ctx, press(alice, actionEdit, "101/100"))
	f.slack.expect(t)
	if listed := listedOn(f.onePublished(t, alice)); len(listed) != 0 {
		t.Errorf("the tab lists %v", listed)
	}
}

// Saving names only the boxes the user changed, so a box that follows the
// default goes on following it, and one set elsewhere while the form was open
// is kept.
func TestSaveNamesOnlyTheBoxesChanged(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.choose(t, chosen(apiRepo, "acme/api", nil, settings.DefaultFilters()))
	v := f.opened(t, actionEdit, "101/100")
	if _, err := f.ui.settings.ChangeRepository(ctx, octocat, apiRepo, settings.Change{
		Set: map[records.DeliveryName]records.Boxes{slackDelivery: {settings.WorkflowFailed: false}}}); err != nil {
		t.Fatal(err)
	}
	s := submitted(alice, v, nil)
	s.Selected[inputEvents] = []string{"reviews_complete", "checks_failed", "workflow_failed"}
	f.saved(t, s, "acme/api")
	hasChosen(t, f.repo(t, apiRepo), records.RepoOn,
		records.Boxes{settings.ChangesRequested: false, settings.WorkflowFailed: false}, settings.DefaultFilters())
}

// Unsubscribe has been confirmed in Slack's dialog before the press
// arrives, so it unsubscribes at once, on a repository that is available
// and on one that is not, and draws the tab again.
func TestUnsubscribeFromHome(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	gone := customRepo()
	gone.Repository, gone.RepositoryName = 999, "acme/deleted"
	f.choose(t, chosen(apiRepo, "acme/api", nil, settings.DefaultFilters()), gone)
	if listed := listedOn(f.homeNow(t)); !reflect.DeepEqual(listed, []string{"101/100", "101/999"}) {
		t.Fatalf("the tab lists %v", listed)
	}
	unavailable := repoTexts(f.homeNow(t))[1]
	if !strings.Contains(unavailable, "Not available") {
		t.Fatalf("acme/deleted is listed as %q", unavailable)
	}

	f.ui.Action(ctx, press(alice, actionUnsubscribe, "101/999"))
	hasChosen(t, f.repo(t, 999), records.RepoIgnored, ticks(false, false, true, false), customFilters())
	if listed := listedOn(f.onePublished(t, alice)); !reflect.DeepEqual(listed, []string{"101/100"}) {
		t.Errorf("the tab lists %v", listed)
	}

	f.ui.Action(ctx, press(alice, actionUnsubscribe, "101/100"))
	if got := f.repo(t, apiRepo); got.State != records.RepoIgnored {
		t.Errorf("stored %+v", got)
	}
	if v := f.onePublished(t, alice); !strings.Contains(mustJSON(t, v), "PullCue sends you no direct messages until you subscribe") {
		t.Errorf("the tab is not the empty one: %s", mustJSON(t, v))
	}

	// Pressed again from a tab drawn before: the tab is drawn again, and
	// nothing changes.
	before := f.repo(t, apiRepo)
	f.ui.Action(ctx, press(alice, actionUnsubscribe, "101/100"))
	f.onePublished(t, alice)
	if after := f.repo(t, apiRepo); !reflect.DeepEqual(after, before) {
		t.Errorf("stored %+v, want %+v", after, before)
	}
	// No view is opened to confirm: Slack's dialog did that.
	f.slack.expect(t)
	f.logIsQuiet(t)
}

// Edit on a repository that is not available, from a tab drawn while it
// was, opens its form, whose save is refused as the form test shows.
func TestEditUnavailableFromHome(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	gone := customRepo()
	gone.Repository, gone.RepositoryName = 999, "acme/deleted"
	f.choose(t, gone)
	if got, want := mustJSON(t, f.opened(t, actionEdit, "101/999")), mustJSON(t, SubscriptionFormView(editForm(gone))); got != want {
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

// A button whose value names no account, as every one did before settings
// belonged to a GitHub account, or names one that is not linked to the person
// who pressed, changes nothing and opens nothing. Their tab is drawn again.
func TestHomeButtonsWithAnotherValue(t *testing.T) {
	values := map[string][]string{
		actionSubscribe:   {"", "x", "0", "-1", "103", "101/100"},
		actionDefaults:    {"", "x", "0", "-1", "103", "101/100"},
		actionFollow:      {"", "x", "100", "101/", "/100", "101/0", "-1/100", "101/100/1", "103/100"},
		actionEdit:        {"", "x", "100", "101/", "/100", "101/0", "-1/100", "101/100/1", "103/100"},
		actionUnsubscribe: {"", "x", "100", "101/", "/100", "101/0", "-1/100", "101/100/1", "103/100"},
	}
	for _, id := range slices.Sorted(maps.Keys(values)) {
		for _, value := range values[id] {
			t.Run(id+" "+value, func(t *testing.T) {
				f := newFixture(t, store.NewMemory())
				f.link(t, alice, 101, "octocat")
				f.link(t, bob, 103, "hubber")
				bobs := customRepo()
				bobs.Person = 103
				f.choose(t, customRepo(), bobs)
				f.ui.Action(ctx, press(alice, id, value))
				f.slack.expect(t)
				if listed := listedOn(f.onePublished(t, alice)); !reflect.DeepEqual(listed, []string{"101/100"}) {
					t.Errorf("the tab lists %v", listed)
				}
				for _, account := range []records.GitHubUserID{101, 103} {
					if got := f.repos(t, account); len(got) != 1 || got[0].State != records.RepoOn {
						t.Errorf("%d has %+v", account, got)
					}
				}
				f.logIsQuiet(t)
			})
		}
	}
}

// offerFixture is a fixture where alice, linked as octocat, has been offered
// acme/api in a DM.
func offerFixture(t *testing.T) (fixture, chat.MessageRef) {
	t.Helper()
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	ref, err := f.sender.DM(ctx, alice, settings.OfferMessage(octocat.ID, records.PullRequest{Repository: "acme/api",
		Ref: records.PRRef{Repository: apiRepo, Number: 1}}, "https://github.com"))
	if err != nil {
		t.Fatal(err)
	}
	f.choose(t, records.PersonRepo{Person: octocat.ID, Repository: apiRepo, RepositoryName: "acme/api",
		State: records.RepoOffered, Filters: settings.DefaultFilters(), Offer: ref})
	return f, ref
}

func offerPress(user chat.User, ref chat.MessageRef, button string) slackapp.Action {
	return slackapp.Action{User: user, Channel: chat.Channel{ID: "D1"}, Message: ref, ActionID: button, Value: "101/100", Trigger: "trigger"}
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
	f.ui.Action(ctx, offerPress(alice, ref, settings.ButtonSubscribe))
	hasChosen(t, f.repo(t, apiRepo), records.RepoOn, nil, settings.DefaultFilters())
	if text, buttons := f.edited(t, ref); text != subscribedText || len(buttons) != 0 {
		t.Errorf("offer edited to %q with %v", text, buttons)
	}
	// Answering an offer does not draw the tab.
	f.nonePublished(t)
	f.slack.expect(t)
}

func TestOfferDecline(t *testing.T) {
	f, ref := offerFixture(t)
	f.ui.Action(ctx, offerPress(alice, ref, settings.ButtonDecline))
	if got := f.repo(t, apiRepo); got.State != records.RepoIgnored {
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
	if got := f.repo(t, apiRepo); got.State != records.RepoOffered {
		t.Errorf("stored %+v", got)
	}
	f.logIsQuiet(t)
}

// A press on an offer already answered on the App Home tab is applied: the
// last decision wins.
func TestOfferAnsweredFromHomeFirst(t *testing.T) {
	f, ref := offerFixture(t)
	f.saved(t, submitted(alice, SubscriptionFormView(newForm()), customTyped("acme/api")), "acme/api")
	f.onePublished(t, alice)
	f.ui.Action(ctx, press(alice, actionUnsubscribe, "101/100"))
	f.onePublished(t, alice)
	if got := f.repo(t, apiRepo); got.State != records.RepoIgnored {
		t.Fatalf("stored %+v", got)
	}

	f.ui.Action(ctx, offerPress(alice, ref, settings.ButtonSubscribe))
	hasChosen(t, f.repo(t, apiRepo), records.RepoOn, nil, settings.DefaultFilters())
	if text, _ := f.edited(t, ref); text != subscribedText {
		t.Errorf("offer edited to %q", text)
	}
}

// With each call to GitHub taking 5 seconds, a subscription is saved, and with
// one that never answers the form comes back. Both are answered at once.
func TestSubscriptionWithSlowGitHub(t *testing.T) {
	timed(t, 5*time.Second, func(t *testing.T, f fixture, m *memViews) {
		if answered, _ := f.answeredAt(typing(alice, "acme/api")); answered != 0 {
			t.Errorf("answered after %v", answered)
		}
		if len(m.updates) != 1 || m.updates[0].at != 15*time.Second || sections(m.updates[0].view)[0] != "Subscribed to acme/api" {
			t.Errorf("updates %+v", m.updates)
		}
		if got := f.repo(t, apiRepo); got.State != records.RepoOn {
			t.Errorf("stored %+v", got)
		}
		if got := m.take(); len(got) != 1 {
			t.Errorf("published the tab %d times", len(got))
		}
	})
	timed(t, -1, func(t *testing.T, f fixture, m *memViews) {
		s := submitted(alice, SubscriptionFormView(newForm()), customTyped("acme/api"))
		if answered, took := f.answeredAt(s); answered != 0 || took != settings.CheckLimit {
			t.Errorf("answered after %v and done after %v", answered, took)
		}
		v := m.updates[0].view
		if got := sections(v)[0]; v.CallbackID != callbackSubscription || len(under(v)) != 0 ||
			got != "GitHub did not answer in time, so the repository could not be checked and your subscription was not saved. Try again in a minute." {
			t.Errorf("starts with %q, and has %v", got, under(v))
		}
		if got, want := mustJSON(t, submitted(alice, v, nil)), mustJSON(t, s); got != want {
			t.Errorf("submitting the form again sends %s, want %s", got, want)
		}
		m.stuck = true
		if _, took := f.answeredAt(s); took != settings.CheckLimit+drawCallLimit {
			t.Errorf("done after %v", took)
		}
		f.expectDM(t, alice, "Your subscription was not saved.\nGitHub did not answer in time.\nOpen the Home tab to try again.")
	})
}

// The defaults form is answered when it is saved, before the tab is drawn.
func TestDefaultsAnsweredBeforeTheTab(t *testing.T) {
	timed(t, -1, func(t *testing.T, f fixture, m *memViews) {
		f.choose(t, customRepo())
		answered, took := f.answeredAt(savingDefaults(alice, DefaultsFormView(newForm()), settings.ChecksFailed))
		if answered != 0 || took != 2*time.Second || len(m.take()) != 1 {
			t.Errorf("answered after %v and done after %v", answered, took)
		}
	})
}

// A failure that is not a refusal brings the form back, or without the account
// only the reason.
func TestSubscriptionFails(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.github.instErr = errors.New("502 Bad Gateway")
	const notice = "Something went wrong, and your subscription was not saved. Try again in a minute."
	if v := f.result(t, typing(alice, "acme/api")); v.CallbackID != callbackSubscription || sections(v)[0] != notice {
		t.Errorf("showed %q", sections(v))
	}
	f.nonePublished(t)

	f = newFixture(t, failingStore{store.NewMemory()})
	v := f.result(t, typing(alice, "acme/api"))
	if want := []string{"Your subscription was not saved.", "Something went wrong.", "Close this and try again in a minute."}; v.CallbackID != callbackResult || !slices.Equal(sections(v), want) {
		t.Errorf("showed %q", sections(v))
	}
}

// Someone whose view cannot be drawn, as when they closed it, is not told that a
// subscription was saved, which the tab shows, and is told that one they have already was not changed.
func TestSubscriptionNotDrawn(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.slack.failWith("views.update", "internal_error")
	f.submit(typing(alice, "acme/api"))
	f.onePublished(t, alice)
	if calls := f.sender.Calls(); len(calls) != 0 {
		t.Errorf("sent %+v", calls)
	}
	f.submit(typing(alice, "acme/api"))
	f.nonePublished(t)
	f.expectDM(t, alice, "Your subscription was not saved.\nYou are subscribed to acme/api already.\nOpen the Home tab to change its settings.")
}

// The limit refuses a 51st subscription from the offer and from the form.
func TestSubscriptionLimitFromEachPlace(t *testing.T) {
	full := func(t *testing.T) (fixture, chat.MessageRef) {
		f, ref := offerFixture(t)
		for i := range settings.Limit {
			f.choose(t, chosen(records.RepositoryID(1000+i), "acme/r", nil, settings.DefaultFilters()))
		}
		return f, ref
	}
	t.Run("the offer's Subscribe", func(t *testing.T) {
		f, ref := full(t)
		f.ui.Action(ctx, offerPress(alice, ref, settings.ButtonSubscribe))
		text, buttons := f.edited(t, ref)
		wantText := offerText + "\n\nHowever, you have 50 subscriptions, the most PullCue allows. " +
			"You will need to remove one in App Home before you can subscribe to this one."
		if text != wantText || len(buttons) != 2 {
			t.Errorf("offer edited to %q with %v", text, buttons)
		}
		if got := f.repo(t, apiRepo); got.State != records.RepoOffered {
			t.Errorf("stored %+v", got)
		}
	})
	t.Run("Subscribe to a repository", func(t *testing.T) {
		f, _ := full(t)
		if got := under(f.result(t, typing(alice, "acme/web"))); !maps.Equal(got, map[string]string{inputRepository: settings.MsgLimit}) {
			t.Errorf("messages %v", got)
		}
		f.nonePublished(t)
	})
}

// A press whose value names no account, as an offer from before settings
// belonged to a GitHub account does, does nothing.
func TestOfferButtonsWithAnOldValue(t *testing.T) {
	f, ref := offerFixture(t)
	for _, button := range []string{settings.ButtonSubscribe, settings.ButtonDecline} {
		for _, value := range []string{"", "x", "-5", "100", "101/"} {
			a := offerPress(alice, ref, button)
			a.Value = value
			f.ui.Action(ctx, a)
		}
	}
	if edits := f.sender.CallsOf(chattest.OpEdit); len(edits) != 0 {
		t.Errorf("edits %+v", edits)
	}
	if got := f.repo(t, apiRepo); got.State != records.RepoOffered {
		t.Errorf("stored %+v", got)
	}
	f.logIsQuiet(t)
}

// A press that names another person's account changes neither person's
// settings.
func TestOfferPressWithAnotherAccount(t *testing.T) {
	f, ref := offerFixture(t)
	f.link(t, bob, 103, "hubber")
	for _, button := range []string{settings.ButtonSubscribe, settings.ButtonDecline} {
		f.ui.Action(ctx, offerPress(bob, ref, button))
	}
	if got := f.repo(t, apiRepo); got.State != records.RepoOffered {
		t.Errorf("stored %+v", got)
	}
	if got := f.repos(t, 103); len(got) != 0 {
		t.Errorf("hubber has %+v", got)
	}
}

func TestSubscriptionFlowsLogNoValues(t *testing.T) {
	f, _ := offerFixture(t)
	for _, name := range []string{"acme/VALUEMARKER", "acme/web"} {
		f.submit(submitted(alice, SubscriptionFormView(newForm()), map[string]string{inputRepository: name,
			inputRequireLabels: "LABELMARKER", inputIgnoreChecks: "NAMEMARKER"}))
	}
	if got := f.repo(t, webRepo); !slices.Equal(got.Filters.RequireLabels, []string{"LABELMARKER"}) {
		t.Errorf("stored %+v, want acme/web saved", got)
	}
	for _, marker := range []string{"VALUEMARKER", "LABELMARKER", "NAMEMARKER", "trigger"} {
		if strings.Contains(f.log.String(), marker) {
			t.Errorf("the log holds %s: %s", marker, f.log)
		}
	}
}

func TestSubMetadata(t *testing.T) {
	for _, m := range []subMetadata{{Account: 101}, {Account: 101, Repository: 100, Shown: ticks(true, false, true, false), Already: true},
		{Account: 101, Shown: ticks(true, false, true, false), New: []records.Kind{settings.ChecksFailed}}} {
		got, err := readSubMetadata(m.encode())
		if err != nil || !reflect.DeepEqual(got, m) {
			t.Errorf("round trip of %+v gave %+v, %v", m, got, err)
		}
	}
	// The last two are from before settings belonged to a GitHub account.
	for _, s := range []string{"{not json", `{"account":-1}`, "", "{}", `{"repository":100}`} {
		if m, err := readSubMetadata(s); err == nil {
			t.Errorf("%q read as %+v", s, m)
		}
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(subMetadata{Account: 101, Repository: 100}.encode()), &raw); err != nil ||
		raw["account"] != float64(101) || raw["repository"] != float64(100) || len(raw) != 2 {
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
func tick(user chat.User, v slack.ModalViewRequest, typed map[string]string, events ...records.Kind) slackapp.Action {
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
	f.choose(t, chosen(apiRepo, "acme/api", ticks(true, false, false, true), customFilters()))
	all := []string{inputEvents, inputRequireLabels, inputExcludeLabels, inputChecks, inputIgnoreChecks, inputIgnoreWorkflows}
	rc, cf, wf := settings.ReviewsComplete, settings.ChecksFailed, settings.WorkflowFailed

	v0 := f.opened(t, actionEdit, "101/100")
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
	f.saved(t, submitted(alice, v3, nil), "acme/api")
	want := customFilters()
	want.RequireLabels, want.ExcludeLabels = []string{"typed label"}, []string{"skip me"}
	hasChosen(t, f.repo(t, apiRepo), records.RepoOn, ticks(true, false, false, false), want)
	f.onePublished(t, alice)
	f.slack.expect(t)
	f.logIsQuiet(t)
}

// A new subscription's form redraws the same way, keeps the repository
// typed, still shows a refusal beside it, and saves the defaults for the
// fields hidden, not the settings of a record the user turned down.
func TestNewSubscriptionFormRedraw(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	ignored := customRepo()
	ignored.State = records.RepoIgnored
	f.choose(t, ignored)

	v0 := f.opened(t, actionSubscribe, "101")
	v1 := f.redrawn(t, tick(alice, v0, map[string]string{inputRepository: "acme/nothing", inputRequireLabels: "frontend"},
		settings.ReviewsComplete))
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

	// The refused form keeps what was typed, and hides the same fields.
	v2 := f.result(t, submitted(alice, v1, nil))
	if got := under(v2); !maps.Equal(got, map[string]string{inputRepository: "PullCue can't find acme/nothing, or your GitHub account can't read it."}) {
		t.Errorf("messages %v", got)
	}
	if got := inputIDs(v2); !reflect.DeepEqual(got, inputIDs(v1)) {
		t.Errorf("the refused form has %v", got)
	}
	f.nonePublished(t)

	f.saved(t, submitted(alice, v2, map[string]string{inputRepository: "acme/api"}), "acme/api")
	hasChosen(t, f.repo(t, apiRepo), records.RepoOn, records.Boxes{settings.ChangesRequested: false, settings.ChecksFailed: false,
		settings.WorkflowFailed: false}, records.RepoFilters{RequiredChecksOnly: true, RequireLabels: []string{"frontend"}})
	f.onePublished(t, alice)
}

// The form that says the user is subscribed already keeps saying so when it
// is drawn again.
func TestSubscriptionFormRedrawKeepsNotice(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.choose(t, customRepo())
	v0 := f.result(t, typing(alice, "acme/api"))
	const notice = "You are subscribed to acme/api already. These are its settings."
	if !strings.Contains(mustJSON(t, v0), notice) {
		t.Fatalf("replaced with %s", mustJSON(t, v0))
	}
	v := f.redrawn(t, tick(alice, v0, nil, settings.ChecksFailed, settings.WorkflowFailed))
	sameFrame(t, v0, v)
	if !strings.Contains(mustJSON(t, v), notice) {
		t.Errorf("redrawn as %s", mustJSON(t, v))
	}
}

func TestSubscriptionFormRedrawBadState(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	v := SubscriptionFormView(newForm())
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

// A redraw keeps what the boxes were when the form was opened, so saving after
// one still names only the boxes the user changed, and keeps one set elsewhere
// in the meantime.
func TestRedrawKeepsWhatTheBoxesWere(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.choose(t, chosen(apiRepo, "acme/api", nil, settings.DefaultFilters()))
	v := f.opened(t, actionEdit, "101/100")
	if _, err := f.ui.settings.ChangeRepository(ctx, octocat, apiRepo, settings.Change{
		Set: map[records.DeliveryName]records.Boxes{slackDelivery: {settings.WorkflowFailed: false}}}); err != nil {
		t.Fatal(err)
	}
	v = f.redrawn(t, tick(alice, v, nil, settings.ReviewsComplete, settings.ChecksFailed, settings.WorkflowFailed))
	f.saved(t, submitted(alice, v, nil), "acme/api")
	hasChosen(t, f.repo(t, apiRepo), records.RepoOn,
		records.Boxes{settings.ChangesRequested: false, settings.WorkflowFailed: false}, settings.DefaultFilters())
}

// A form whose account has been unlinked since is not drawn again, and saving
// it says to link.
func TestSubscriptionFormAfterUnlinking(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.choose(t, customRepo())
	v := f.opened(t, actionEdit, "101/100")
	if _, err := f.ui.linker.Disconnect(ctx, alice); err != nil {
		t.Fatal(err)
	}
	f.ui.Action(ctx, tick(alice, v, nil, settings.ReviewsComplete))
	f.slack.expect(t)
	f.logIsQuiet(t)
	if got := sections(f.result(t, submitted(alice, v, nil))); len(got) != 2 || !strings.HasPrefix(got[1], "Link your GitHub account first") {
		t.Errorf("showed %q", got)
	}
}

// A form drawn again marks the boxes that are set for the repository in the
// store, not those only ticked or cleared in the form.
func TestRedrawKeepsTheMarks(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.choose(t, chosen(apiRepo, "acme/api", records.Boxes{settings.ReviewsComplete: false}, settings.DefaultFilters()))
	marks := func(v slack.ModalViewRequest) map[string]string {
		out := map[string]string{}
		for _, b := range v.Blocks.BlockSet {
			if in, ok := b.(*slack.InputBlock); ok && in.BlockID == inputEvents {
				for _, o := range in.Element.(*slack.CheckboxGroupsBlockElement).Options {
					if o.Description != nil {
						out[o.Value] = o.Description.Text
					}
				}
			}
		}
		return out
	}
	want := map[string]string{"reviews_complete": "Set for this repository"}
	v := f.opened(t, actionEdit, "101/100")
	if got := marks(v); !maps.Equal(got, want) {
		t.Errorf("opened with the marks %v, want %v", got, want)
	}
	v = f.redrawn(t, tick(alice, v, nil, settings.ReviewsComplete, settings.ChangesRequested))
	if got := marks(v); !maps.Equal(got, want) {
		t.Errorf("drawn again with the marks %v, want %v", got, want)
	}
}

// beforePut runs a step just before a record of a repository is first written.
type beforePut struct {
	store.Store
	step *func()
}

func (s beforePut) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if step := *s.step; step != nil && strings.HasPrefix(r.Key, "people_repos/") {
		*s.step = nil
		step()
	}
	return s.Store.Put(ctx, r)
}

// An Unsubscribe that lands while "Use my defaults" is handled wins.
func TestUseMyDefaultsWhileUnsubscribing(t *testing.T) {
	var step func()
	f := newFixture(t, beforePut{store.NewMemory(), &step})
	f.link(t, alice, 101, "octocat")
	f.choose(t, customRepo())
	step = func() { f.ui.Action(ctx, press(alice, actionUnsubscribe, "101/100")) }
	f.ui.Action(ctx, press(alice, actionFollow, "101/100"))
	hasChosen(t, f.repo(t, apiRepo), records.RepoIgnored, ticks(false, false, true, false), customFilters())
	f.logIsQuiet(t)
}

// failingPut fails every write of a person's settings once broken.
type failingPut struct {
	store.Store
	broken *bool
}

func (s failingPut) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if *s.broken && strings.HasPrefix(r.Key, "people") {
		return "", errors.New("the store is down")
	}
	return s.Store.Put(ctx, r)
}

// When the store fails, the form of the defaults says to try again, and "Use my
// defaults" leaves the tab as it is.
func TestDefaultsWhenTheStoreFails(t *testing.T) {
	broken := false
	f := newFixture(t, failingPut{store.NewMemory(), &broken})
	f.link(t, alice, 101, "octocat")
	f.choose(t, customRepo())
	v := f.opened(t, actionDefaults, "101")
	broken = true
	reply := f.submit(savingDefaults(alice, v))
	if reply.Errors[inputDefaults] != "Something went wrong. Try again in a minute." {
		t.Errorf("reply %+v", reply)
	}
	f.ui.Action(ctx, press(alice, actionFollow, "101/100"))
	f.nonePublished(t)
	if n := strings.Count(f.log.String(), "the store is down"); n != 2 {
		t.Errorf("%d failures logged, want 2: %s", n, f.log)
	}
	hasChosen(t, f.repo(t, apiRepo), records.RepoOn, ticks(false, false, true, false), customFilters())
}

// defaults returns the default boxes stored for an account on Slack.
func (f fixture) defaults(t *testing.T, id records.GitHubUserID) records.Boxes {
	t.Helper()
	p, found, err := f.db.Person(ctx, id)
	if err != nil || !found {
		t.Fatalf("person %d: %v, %v", id, found, err)
	}
	return p.Deliveries[slackDelivery].Defaults
}

// shownFor returns what the tab says for acme/api and acme/web.
func (f fixture) shownFor(t *testing.T) (api, web string) {
	t.Helper()
	texts := repoTexts(f.homeNow(t))
	if len(texts) != 2 {
		t.Fatalf("the tab lists %q", texts)
	}
	return texts[0], texts[1]
}

func TestSubscriptionFormRefusedView(t *testing.T) {
	f := newForm()
	f.Typed, f.Notice, f.Message = "acme/apy", "Your subscription was not saved.", "PullCue can't find acme/apy, or your GitHub account can't read it."
	golden(t, "subscription.new.refused.json", SubscriptionFormView(f))
	f = editForm(customRepo())
	f.Notice, f.Message = "Your subscription was not saved.", "PullCue can't find acme/api, or your GitHub account can't read it."
	golden(t, "subscription.edit.refused.json", SubscriptionFormView(f))
}

func TestDefaultsFormView(t *testing.T) {
	golden(t, "defaults.json", DefaultsFormView(newForm()))
}

// A default changed in the form of the defaults changes every repository that has not
// set that box, and none that has, also where the box is as the default was.
func TestDefaultsFromHome(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.choose(t, chosen(apiRepo, "acme/api", ticks(true, true, true, true), settings.DefaultFilters()),
		chosen(webRepo, "acme/web", nil, settings.DefaultFilters()))
	v := f.opened(t, actionDefaults, "101")
	if got, want := mustJSON(t, v), mustJSON(t, DefaultsFormView(newForm())); got != want {
		t.Errorf("opened %s, want %s", got, want)
	}

	s := savingDefaults(alice, v, settings.ChangesRequested, settings.ChecksFailed, settings.WorkflowFailed)
	if reply := f.submit(s); !reflect.DeepEqual(reply, slackapp.SubmissionReply{}) {
		t.Fatalf("reply %+v, want the form closed", reply)
	}
	f.onePublished(t, alice)
	if got, want := f.defaults(t, 101), ticks(false, true, true, true); !maps.Equal(got, want) {
		t.Errorf("stored the defaults %v, want %v", got, want)
	}
	hasChosen(t, f.repo(t, apiRepo), records.RepoOn, ticks(true, true, true, true), settings.DefaultFilters())
	hasChosen(t, f.repo(t, webRepo), records.RepoOn, nil, settings.DefaultFilters())
	api, web := f.shownFor(t)
	if !strings.Contains(api, "*Notify PRs when*\nReviews complete\nChanges requested\n") {
		t.Errorf("acme/api, which set the box, is %q", api)
	}
	if !strings.Contains(web, "*Notify PRs when*\nChanges requested\n") {
		t.Errorf("acme/web, which did not, is %q", web)
	}

	// "Use my defaults" returns acme/api to them.
	f.ui.Action(ctx, press(alice, actionFollow, "101/100"))
	f.onePublished(t, alice)
	hasChosen(t, f.repo(t, apiRepo), records.RepoOn, nil, settings.DefaultFilters())
	if api, _ := f.shownFor(t); !strings.Contains(api, "*Notify PRs when*\nChanges requested\n") {
		t.Errorf("acme/api, returned to the defaults, is %q", api)
	}
	f.slack.expect(t)
	f.logIsQuiet(t)
}

// Saving the defaults names only the boxes changed, so a default changed
// elsewhere while the form was open is kept.
func TestDefaultsSaveOnlyWhatChanged(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	v := f.opened(t, actionDefaults, "101")
	if _, err := f.ui.settings.ChangeDefaults(ctx, octocat, map[records.DeliveryName]records.Boxes{slackDelivery: {settings.WorkflowFailed: false}}); err != nil {
		t.Fatal(err)
	}
	f.submit(savingDefaults(alice, v, settings.ReviewsComplete, settings.ChangesRequested, settings.WorkflowFailed))
	if got, want := f.defaults(t, 101), ticks(true, true, false, false); !maps.Equal(got, want) {
		t.Errorf("stored %v, want %v", got, want)
	}
	f.onePublished(t, alice)

	// Nothing changed writes nothing.
	v = f.opened(t, actionDefaults, "101")
	before, _, _ := f.db.Person(ctx, 101)
	if reply := f.submit(savingDefaults(alice, v, settings.ReviewsComplete, settings.ChangesRequested)); reply.Errors != nil {
		t.Errorf("reply %+v", reply)
	}
	if after, _, _ := f.db.Person(ctx, 101); !reflect.DeepEqual(after, before) {
		t.Errorf("stored %+v, want %+v", after, before)
	}
}

// A kind the person's defaults do not hold is off and marked as new, and
// saving the form stores it, so that the mark goes.
func TestDefaultsWithANewKind(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	old := ticks(true, true, true, true)
	delete(old, settings.ChangesRequested)
	if _, err := f.db.CreatePerson(ctx, records.Person{ID: 101, Login: "octocat",
		Deliveries: map[records.DeliveryName]records.PersonDelivery{slackDelivery: {ConnectedAt: now, Defaults: old}}}); err != nil {
		t.Fatal(err)
	}
	v := f.opened(t, actionDefaults, "101")
	if n := strings.Count(mustJSON(t, v.Blocks), `"New"`); n != 1 {
		t.Errorf("%d boxes are marked as new in %s", n, mustJSON(t, v))
	}
	f.submit(savingDefaults(alice, v, settings.ReviewsComplete, settings.ChecksFailed, settings.WorkflowFailed))
	if got, want := f.defaults(t, 101), ticks(true, false, true, true); !maps.Equal(got, want) {
		t.Errorf("stored %v, want %v", got, want)
	}
	if v := f.opened(t, actionDefaults, "101"); strings.Contains(mustJSON(t, v), `"New"`) {
		t.Errorf("still marked as new: %s", mustJSON(t, v))
	}
}

// A kind that came with an upgrade while the form was open is not in it, so
// saving the form does not store it, and it is still new.
func TestDefaultsFormFromBeforeANewKind(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	old := ticks(true, true, true, true)
	delete(old, settings.ChangesRequested)
	if _, err := f.db.CreatePerson(ctx, records.Person{ID: 101, Login: "octocat",
		Deliveries: map[records.DeliveryName]records.PersonDelivery{slackDelivery: {ConnectedAt: now, Defaults: old}}}); err != nil {
		t.Fatal(err)
	}
	form := newForm()
	delete(form.Shown, settings.ChangesRequested)
	f.submit(savingDefaults(alice, DefaultsFormView(form), settings.ReviewsComplete, settings.ChecksFailed))
	want := records.Boxes{settings.ReviewsComplete: true, settings.ChecksFailed: true, settings.WorkflowFailed: false}
	if got := f.defaults(t, 101); !maps.Equal(got, want) {
		t.Errorf("stored %v, want %v", got, want)
	}
}

// Each account has its own defaults.
func TestDefaultsOfTheSecondAccount(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.link(t, alice, 102, "octocat-work")
	f.homeNow(t)
	v := f.opened(t, actionDefaults, "102")
	if !strings.Contains(mustJSON(t, v), "every repository @octocat-work is subscribed to") {
		t.Errorf("opened %s", mustJSON(t, v))
	}
	f.submit(savingDefaults(alice, v))
	f.onePublished(t, alice)
	if got := f.defaults(t, 102); !maps.Equal(got, ticks(false, false, false, false)) {
		t.Errorf("octocat-work's defaults are %v", got)
	}
	if got := f.defaults(t, 101); !maps.Equal(got, ticks(true, true, true, true)) {
		t.Errorf("octocat's defaults are %v", got)
	}
}

func TestDefaultsRefused(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.homeNow(t)
	v := DefaultsFormView(newForm())
	reply := f.submit(savingDefaults(bob, v))
	if want := "This GitHub account is not linked to your Slack account any more. Run /pullcue connect to link it, then try again."; reply.Errors[inputDefaults] != want {
		t.Errorf("another person's account: reply %+v", reply)
	}
	v.PrivateMetadata = "{not json"
	if reply := f.submit(savingDefaults(alice, v)); reply.Errors[inputDefaults] != "Something went wrong. Close the form and open it again." {
		t.Errorf("bad metadata: reply %+v", reply)
	}
	// A form whose boxes are not in what came back changes nothing.
	s := savingDefaults(alice, DefaultsFormView(newForm()))
	delete(s.Selected, inputDefaults)
	if reply := f.submit(s); reply.Errors[inputDefaults] != "Something went wrong. Close the form and open it again." {
		t.Errorf("no boxes: reply %+v", reply)
	}
	if got := f.defaults(t, 101); !maps.Equal(got, ticks(true, true, true, true)) {
		t.Errorf("the defaults are %v", got)
	}
	f.nonePublished(t)
}

// "Use my defaults" is there only for a repository with a box set on Slack
// that is available. Pressed on a tab that is out of date, it returns the boxes
// of one that has gone since, and leaves one that is not on any more.
func TestUseMyDefaults(t *testing.T) {
	other := chosen(apiRepo, "acme/api", nil, settings.DefaultFilters())
	other.Boxes = map[records.DeliveryName]records.Boxes{"other": {settings.ChecksFailed: false}}
	for _, tt := range []struct {
		name string
		r    settings.Repository
		want bool
	}{
		{"a box set", shownAs(customRepo(), true), true},
		{"a box set as the default is", shownAs(chosen(apiRepo, "acme/api", records.Boxes{settings.ChecksFailed: true}, settings.DefaultFilters()), true), true},
		{"none set", shownAs(chosen(apiRepo, "acme/api", nil, customFilters()), true), false},
		{"set on another delivery", shownAs(other, true), false},
		{"not available", shownAs(customRepo(), false), false},
	} {
		if got := strings.Contains(mustJSON(t, subscriptionLayout(tt.r, "your", slackDelivery, web)), `"Use my defaults"`); got != tt.want {
			t.Errorf("%s: the button is there: %v, want %v", tt.name, got, tt.want)
		}
	}

	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	gone, ignored := customRepo(), customRepo()
	gone.Repository, gone.RepositoryName = 999, "acme/deleted"
	ignored.State = records.RepoIgnored
	f.choose(t, gone, ignored)
	for _, value := range []string{"101/999", "101/100"} {
		f.ui.Action(ctx, press(alice, actionFollow, value))
		f.onePublished(t, alice)
	}
	hasChosen(t, f.repo(t, 999), records.RepoOn, nil, customFilters())
	hasChosen(t, f.repo(t, apiRepo), records.RepoIgnored, ticks(false, false, true, false), customFilters())
	f.logIsQuiet(t)
}

// A slow store does not stop the buttons that open no form, and those that open
// one are given up with the trigger.
func TestHomeButtonsWithSlowStore(t *testing.T) {
	st := &slowStore{Store: store.NewMemory()}
	f := newFixture(t, st)
	f.link(t, alice, 101, "octocat")
	f.choose(t, customRepo())
	st.wait = time.Second
	synctest.Test(t, func(t *testing.T) {
		m := &memViews{start: time.Now()}
		f.ui.views = m
		for _, a := range []slackapp.Action{press(alice, actionEdit, "101/100"), press(alice, actionSubscribe, "101"), press(alice, actionDefaults, "101")} {
			start := time.Now()
			f.ui.Action(ctx, a)
			if took := time.Since(start); took > openLimit {
				t.Errorf("%s took %v", a.ActionID, took)
			}
		}
		f.ui.Action(ctx, press(alice, actionFollow, "101/100"))
		f.ui.Action(ctx, press(alice, actionUnsubscribe, "101/100"))
	})
	st.wait = 0
	if got := f.repo(t, apiRepo); got.State != records.RepoIgnored || len(got.Boxes[slackDelivery]) != 0 {
		t.Errorf("stored %+v", got)
	}
}

// The store never answers. The check limit covers the reading of the account.
func TestSubscriptionWhenTheStoreNeverAnswers(t *testing.T) {
	st := &slowStore{Store: store.NewMemory()}
	f := newFixture(t, st)
	f.link(t, alice, 101, "octocat")
	st.wait = -1
	synctest.Test(t, func(t *testing.T) {
		m := &memViews{start: time.Now()}
		f.ui.views = m
		if answered, took := f.answeredAt(typing(alice, "acme/api")); answered != 0 || took != settings.CheckLimit {
			t.Errorf("answered after %v and done after %v", answered, took)
		}
		if len(m.updates) != 1 || sections(m.updates[0].view)[0] != "Your subscription was not saved." {
			t.Errorf("updates %+v", m.updates)
		}
	})
}

// The store stops answering during the checks, so the form cannot be drawn
// again. The view says why, and how to try again.
func TestSubscriptionRefusedWithSlowStore(t *testing.T) {
	st := &slowStore{Store: store.NewMemory()}
	f := newFixture(t, st)
	f.link(t, alice, 101, "octocat")
	f.github.wait = -1
	synctest.Test(t, func(t *testing.T) {
		m := &memViews{start: time.Now()}
		f.ui.views = m
		st.wait, st.from = -1, time.Now().Add(time.Second)
		if _, took := f.answeredAt(typing(alice, "acme/api")); took != settings.CheckLimit+drawCallLimit {
			t.Errorf("done after %v", took)
		}
		want := []string{"Your subscription was not saved.", "GitHub did not answer in time.", "Close this and try again in a minute."}
		if len(m.updates) != 1 || !slices.Equal(sections(m.updates[0].view), want) {
			t.Errorf("updates %+v", m.updates)
		}
	})
}

// A form that comes back after a refusal keeps what the boxes were when it was
// first opened, so saving it again changes only the boxes the user changed.
func TestRefusedFormKeepsWhatTheBoxesWere(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.choose(t, chosen(apiRepo, "acme/api", nil, settings.DefaultFilters()))
	v := f.opened(t, actionEdit, "101/100")
	if _, err := f.ui.settings.ChangeRepository(ctx, octocat, apiRepo, settings.Change{
		Set: map[records.DeliveryName]records.Boxes{slackDelivery: {settings.WorkflowFailed: false}}}); err != nil {
		t.Fatal(err)
	}
	s := submitted(alice, v, nil)
	s.Selected[inputEvents] = []string{"reviews_complete", "checks_failed", "workflow_failed"}
	f.github.instErr = errors.New("502 Bad Gateway")
	again := f.result(t, s)
	f.github.instErr = nil
	f.saved(t, submitted(alice, again, nil), "acme/api")
	hasChosen(t, f.repo(t, apiRepo), records.RepoOn,
		records.Boxes{settings.ChangesRequested: false, settings.WorkflowFailed: false}, settings.DefaultFilters())
}
