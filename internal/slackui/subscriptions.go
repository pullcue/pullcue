package slackui

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// callbackSubscription is the callback ID of the subscription form.
const callbackSubscription = "subscription_form"

// The block IDs of the subscription form's inputs, which are also their
// action IDs.
const (
	inputRepository      = "repository"
	inputEvents          = "events"
	inputChecks          = "checks"
	inputRequireLabels   = "require_labels"
	inputExcludeLabels   = "exclude_labels"
	inputIgnoreChecks    = "ignore_checks"
	inputIgnoreWorkflows = "ignore_workflows"
)

// The values of the form's choice of checks.
const (
	checksRequired = "required"
	checksAll      = "all"
)

// subMetadata is what the subscription form carries in its private
// metadata, so that nothing is kept in memory between requests.
type subMetadata struct {
	// Account is the GitHub account whose settings the form changes. It comes
	// back from the client, so it is checked against the user's links.
	Account records.GitHubUserID `json:"account"`
	// Repository is the repository the form is about, or 0 for a form whose
	// repository is typed.
	Repository records.RepositoryID `json:"repository,omitempty"`
	// Shown is what each box was when the form was opened, so that saving it
	// names only the boxes the user changed.
	Shown records.Boxes `json:"shown,omitempty"`
	// Already is true for the form that replaced a new one because the user
	// was subscribed to its repository already, so that a redraw keeps the
	// line that says so.
	Already bool `json:"already,omitempty"`
}

func (m subMetadata) encode() string {
	b, err := json.Marshal(m)
	if err != nil {
		panic(err) // Numbers and booleans always encode.
	}
	return string(b)
}

func readSubMetadata(s string) (subMetadata, error) {
	var m subMetadata
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return subMetadata{}, errors.New("the view's private metadata is not a subscription view's")
	}
	// A form opened before settings belonged to an account names none.
	if m.Account <= 0 {
		return subMetadata{}, errors.New("the view's private metadata names no GitHub account")
	}
	return m, nil
}

// kindLabels are the kinds of notification as the form's boxes and the App
// Home tab name them, in the order shown.
var kindLabels = []struct {
	kind      records.Kind
	form, tab string
}{
	{settings.ReviewsComplete, "Reviews complete", "Reviews complete"},
	{settings.ChangesRequested, "Changes requested", "Changes requested"},
	{settings.ChecksFailed, "Checks fail", "Failed checks"},
	{settings.WorkflowFailed, "A workflow fails after merge", "Failed workflow"},
}

// SubscriptionForm is what the subscription form is drawn from.
type SubscriptionForm struct {
	// Account is the GitHub account whose settings the form changes.
	Account settings.Account
	// Repository is the repository the form changes, shown by Name. With 0
	// the repository is typed, and Typed is what to start with.
	Repository records.RepositoryID
	Name       string
	Typed      string
	// Already, for a fixed repository, puts a line at the top that says the
	// user is subscribed to it already and the form shows its settings.
	Already bool
	// Ticks are the boxes ticked, and Shown what they were when the form was
	// opened.
	Ticks records.Boxes
	Shown records.Boxes
	// The filters, as the fields hold them: labels separated by commas, and
	// names one per line.
	RequireLabels      string
	ExcludeLabels      string
	RequiredChecksOnly bool
	IgnoreChecks       string
	IgnoreWorkflows    string
}

// formOf is the form for an account's repository, as its settings were read
// with settings.Service.ReadRepository, or for a typed one with repo 0. The
// boxes are those of the delivery. A repository with no record has the
// person's defaults, as a typed one does.
func formOf(a settings.Account, repo records.RepositoryID, s settings.Settings, d records.DeliveryName) SubscriptionForm {
	f := SubscriptionForm{Account: a, Repository: repo, Ticks: records.Boxes{}, Shown: records.Boxes{}}
	var boxes []settings.Box
	for _, x := range s.Deliveries {
		if x.Name == d {
			boxes = x.Defaults
		}
	}
	filters := settings.DefaultFilters()
	for _, r := range s.Repositories {
		if r.Repository == repo {
			f.Name, boxes, filters = r.RepositoryName, r.Results[d], r.Filters
		}
	}
	for _, b := range boxes {
		f.Ticks[b.Kind], f.Shown[b.Kind] = b.On, b.On
	}
	f.RequireLabels = strings.Join(filters.RequireLabels, ", ")
	f.ExcludeLabels = strings.Join(filters.ExcludeLabels, ", ")
	f.RequiredChecksOnly = filters.RequiredChecksOnly
	f.IgnoreChecks = strings.Join(filters.IgnoreChecks, "\n")
	f.IgnoreWorkflows = strings.Join(filters.IgnoreWorkflows, "\n")
	return f
}

// SubscriptionFormView builds the subscription form: the repository, typed
// when it is new and shown when it is fixed, a checkbox for each event, a
// text input for each label field, then the choice of checks and a
// multi-line input of checks to ignore while "Checks fail" is ticked, and a
// multi-line input of workflows to ignore while "A workflow fails after
// merge" is. Ticking or clearing a box sends a block action, so that the form
// can be drawn again with the fields that belong.
func SubscriptionFormView(f SubscriptionForm) slack.ModalViewRequest {
	title, submit := "New subscription", "Subscribe"
	if f.Repository != 0 {
		title, submit = "Edit subscription", "Save"
	}
	name := repositoryName(f.Name, f.Repository)
	already := f.Already && f.Repository != 0
	var blocks []slack.Block
	if already {
		blocks = append(blocks, section("notice", limit("You are subscribed to "+name+" already. These are its settings.", 3000)))
	}
	if f.Repository == 0 {
		el := slack.NewPlainTextInputBlockElement(plain("acme/api"), inputRepository)
		if f.Typed != "" {
			el = el.WithInitialValue(f.Typed)
		}
		blocks = append(blocks, slack.NewInputBlock(inputRepository, plain("Repository"),
			plain("The repository, as owner/name. Your GitHub account @"+f.Account.Login+" must be able to read it."), el))
	} else {
		blocks = append(blocks, mrkdwnSection("*Repository*\n"+mrkdwnEscaper.Replace(name)))
	}

	events := slack.NewCheckboxGroupsBlockElement(inputEvents)
	for _, k := range kindLabels {
		opt := slack.NewOptionBlockObject(string(k.kind), plain(k.form), nil)
		events.Options = append(events.Options, opt)
		if f.Ticks[k.kind] {
			events.InitialOptions = append(events.InitialOptions, opt)
		}
	}
	blocks = append(blocks,
		slack.NewInputBlock(inputEvents, plain("Notify me when"), nil, events).WithOptional(true).WithDispatchAction(true),
		subTextInput(inputRequireLabels, "Must have labels", "frontend",
			"Labels that must all be on the pull request, separated by commas.", f.RequireLabels, false),
		subTextInput(inputExcludeLabels, "Skip if labelled", "wip",
			"If any of these labels is on the pull request, nothing is sent.", f.ExcludeLabels, false),
	)
	if f.Ticks[settings.ChecksFailed] {
		required := slack.NewOptionBlockObject(checksRequired, plain("Required only"), nil)
		all := slack.NewOptionBlockObject(checksAll, plain("All checks"), nil)
		checks := slack.NewRadioButtonsBlockElement(inputChecks, required, all)
		checks.InitialOption = all
		if f.RequiredChecksOnly {
			checks.InitialOption = required
		}
		blocks = append(blocks,
			slack.NewInputBlock(inputChecks, plain("Checks"),
				plain("Which failed checks send a notification: only those the base branch requires, or all of them."), checks),
			subTextInput(inputIgnoreChecks, "Ignore checks", "test (*)",
				"Check names, one per line, as GitHub shows them on the pull request. * matches any run of characters. "+
					"A failed check that matches is treated as not failed.", f.IgnoreChecks, true),
		)
	}
	if f.Ticks[settings.WorkflowFailed] {
		blocks = append(blocks, subTextInput(inputIgnoreWorkflows, "Ignore workflows", "deploy",
			"Workflow names, one per line, as the Actions tab shows them. * matches any run of characters. "+
				"A failed run after merge of a matching workflow sends nothing.", f.IgnoreWorkflows, true))
	}
	return slack.ModalViewRequest{
		Type:            slack.VTModal,
		Title:           plain(title),
		Submit:          plain(submit),
		Close:           plain("Cancel"),
		CallbackID:      callbackSubscription,
		PrivateMetadata: subMetadata{Account: f.Account.ID, Repository: f.Repository, Shown: f.Shown, Already: already}.encode(),
		Blocks:          slack.Blocks{BlockSet: blocks},
	}
}

// subTextInput is an optional text input whose block and action IDs are id.
func subTextInput(id, label, placeholder, hint, value string, multiline bool) *slack.InputBlock {
	el := slack.NewPlainTextInputBlockElement(plain(placeholder), id)
	el.Multiline = multiline
	if value != "" {
		el = el.WithInitialValue(value)
	}
	return slack.NewInputBlock(id, plain(label), plain(hint), el).WithOptional(true)
}

// ReadSubscriptionForm puts the values of a subscription form, by block ID,
// into f. A field the form does not hold, because it was hidden, keeps what f
// has.
func ReadSubscriptionForm(values map[string]string, selected map[string][]string, f SubscriptionForm) SubscriptionForm {
	text := func(id string, into *string) {
		if v, ok := values[id]; ok {
			*into = v
		}
	}
	text(inputRepository, &f.Typed)
	f.Typed = strings.TrimSpace(f.Typed)
	if v, ok := values[inputChecks]; ok {
		f.RequiredChecksOnly = v != checksAll
	}
	text(inputRequireLabels, &f.RequireLabels)
	text(inputExcludeLabels, &f.ExcludeLabels)
	text(inputIgnoreChecks, &f.IgnoreChecks)
	text(inputIgnoreWorkflows, &f.IgnoreWorkflows)
	if events, ok := selected[inputEvents]; ok {
		f.Ticks = records.Boxes{}
		for _, k := range kindLabels {
			f.Ticks[k.kind] = slices.Contains(events, string(k.kind))
		}
	}
	return f
}

// change is what submitting the form with these values changes: each box that
// is not what it was when the form was opened, on the delivery, and the
// filters whose fields the form held. f has been read from the same values.
func (f SubscriptionForm) change(values map[string]string, d records.DeliveryName) settings.Change {
	var c settings.Change
	set := records.Boxes{}
	for _, k := range kindLabels {
		if on := f.Ticks[k.kind]; on != f.Shown[k.kind] {
			set[k.kind] = on
		}
	}
	if len(set) > 0 {
		c.Set = map[records.DeliveryName]records.Boxes{d: set}
	}
	held := func(id string, list []string) *[]string {
		if _, ok := values[id]; !ok {
			return nil
		}
		return &list
	}
	c.RequireLabels = held(inputRequireLabels, settings.ParseLabels(f.RequireLabels))
	c.ExcludeLabels = held(inputExcludeLabels, settings.ParseLabels(f.ExcludeLabels))
	c.IgnoreChecks = held(inputIgnoreChecks, settings.ParseNames(f.IgnoreChecks))
	c.IgnoreWorkflows = held(inputIgnoreWorkflows, settings.ParseNames(f.IgnoreWorkflows))
	if _, ok := values[inputChecks]; ok {
		c.RequiredChecksOnly = &f.RequiredChecksOnly
	}
	return c
}

// subscriptionEventsChanged draws the subscription form again when a box
// under "Notify me when" is ticked or cleared, so that the checks fields are
// there only while "Checks fail" is ticked, and Ignore workflows only while
// "A workflow fails after merge" is. Slack keeps what the user entered in
// each input that is still there, since its block and action IDs are the
// same, and the new view also starts each from the value the action carries.
// A field shown again starts from the stored value, or the default. No hash is
// passed: a second tick made before the first redraw landed would carry the
// old hash and be refused, leaving the form wrong.
func (u *UI) subscriptionEventsChanged(ctx context.Context, a slackapp.Action) {
	m, err := readSubMetadata(a.PrivateMetadata)
	if err != nil || a.ViewID == "" {
		u.log.Warn("could not read a subscription form's state", "chat_user", a.User.ID, "err", err)
		return
	}
	f, _, err := u.readForm(ctx, a, m.Account, m.Repository)
	if refusal, refused := errors.AsType[*settings.Refusal](err); refused {
		// The account has been unlinked since. Saving the form says so.
		u.log.Info("subscription form not drawn again", "chat_user", a.User.ID, "github_user", m.Account, "reason", refusal.Reason)
		return
	}
	if err != nil {
		u.log.Error("could not read a subscription", "chat_user", a.User.ID, "github_user", m.Account, "repository", m.Repository, "err", err)
		return
	}
	f.Shown, f.Already = m.Shown, m.Already
	selected := maps.Clone(a.Chosen)
	if selected == nil {
		selected = map[string][]string{}
	}
	selected[inputEvents] = append([]string{}, a.Selected...)
	if err := u.views.UpdateView(ctx, a.ViewID, SubscriptionFormView(ReadSubscriptionForm(a.Values, selected, f))); err != nil {
		u.log.Error("could not redraw the subscription form", "chat_user", a.User.ID, "err", err)
	}
}

// readForm reads the form for a repository of a GitHub account, or for a
// typed one with repo 0, and whether the repository is on. An account that is
// not linked to the user who pressed is a *settings.Refusal.
func (u *UI) readForm(ctx context.Context, a slackapp.Action, id records.GitHubUserID, repo records.RepositoryID) (f SubscriptionForm, on bool, err error) {
	account, err := u.settings.AccountOf(ctx, a.User, id)
	if err != nil {
		return SubscriptionForm{}, false, err
	}
	s, err := u.settings.ReadRepository(ctx, account, repo)
	if err != nil {
		return SubscriptionForm{}, false, err
	}
	on = len(s.Repositories) == 1 && s.Repositories[0].State == records.RepoOn
	return formOf(account, repo, s, u.delivery), on, nil
}

// homeSubscriptionAction handles "Subscribe to a repository", which opens an
// empty form with the account's defaults, and each repository's buttons: Edit
// opens the form filled from the subscription, and Unsubscribe, which Slack
// has asked the user to confirm, unsubscribes and draws the tab again. If the
// tab is out of date, because the repository is no longer subscribed, the
// account is no longer linked or the button is one from before settings
// belonged to an account, the tab is drawn again instead.
func (u *UI) homeSubscriptionAction(ctx context.Context, a slackapp.Action) {
	var id records.GitHubUserID
	var repo records.RepositoryID
	var ok bool
	if a.ActionID == actionSubscribe {
		id, ok = parseAccount(a.Value)
	} else {
		id, repo, ok = settings.ParseButtonValue(a.Value)
	}
	if !ok {
		u.log.Info("a button of the App Home tab names no GitHub account, so the tab is drawn again", "chat_user", a.User.ID)
		u.publishHome(ctx, a.User)
		return
	}
	f, on, err := u.readForm(ctx, a, id, repo)
	if _, refused := errors.AsType[*settings.Refusal](err); refused || (err == nil && repo != 0 && !on) {
		u.publishHome(ctx, a.User)
		return
	}
	if err != nil {
		u.log.Error("could not read a subscription", "chat_user", a.User.ID, "github_user", id, "repository", repo, "err", err)
		return
	}
	if a.ActionID == actionUnsubscribe {
		// Nothing is checked first, so a repository that has gone can still
		// be unsubscribed from.
		if _, err := u.settings.Ignore(ctx, f.Account, repo); err != nil {
			u.log.Error("could not unsubscribe", "chat_user", a.User.ID, "github_user", id, "repository", repo, "err", err)
			return
		}
		u.log.Info("unsubscribed", "chat_user", a.User.ID, "github_user", id, "repository", repo)
		u.publishHome(ctx, a.User)
		return
	}
	if err := u.views.OpenView(ctx, a.Trigger, SubscriptionFormView(f)); err != nil {
		u.log.Error("could not open the subscription form", "chat_user", a.User.ID, "err", err)
	}
}

// offerAction handles a subscription offer's buttons, Subscribe and Ignore
// repository, which the service answers and which edit the offer. An offer
// from before settings belonged to a GitHub account does nothing.
func (u *UI) offerAction(ctx context.Context, a slackapp.Action) {
	id, repo, ok := settings.ParseButtonValue(a.Value)
	if !ok {
		u.log.Info("a subscription offer's button names no GitHub account, so it does nothing", "chat_user", a.User.ID)
		return
	}
	subscribe := a.ActionID == settings.ButtonSubscribe
	if err := u.settings.AnswerOffer(ctx, a.User, a.Message, id, repo, subscribe); err != nil {
		u.log.Error("could not answer a subscription offer", "chat_user", a.User.ID, "github_user", id, "repository", repo,
			"subscribe", subscribe, "err", err)
		return
	}
	u.log.Info("subscription offer answered", "chat_user", a.User.ID, "github_user", id, "repository", repo, "subscribe", subscribe)
}

// submitSubscription saves a submitted subscription form. A refusal goes
// back as a message beside the repository, or beside the first field when
// the repository is fixed. A typed repository the user is subscribed to
// already replaces the form with that subscription's. Once it is saved, the
// App Home tab is drawn again before the form closes.
func (u *UI) submitSubscription(ctx context.Context, s slackapp.Submission) slackapp.SubmissionReply {
	ctx, cancel := context.WithTimeout(ctx, answerLimit)
	defer cancel()
	m, err := readSubMetadata(s.PrivateMetadata)
	if err != nil {
		u.log.Warn("could not read a subscription form's state", "chat_user", s.User.ID, "err", err)
		return slackapp.SubmissionReply{Errors: map[string]string{inputEvents: "Something went wrong. Close the form and open it again."}}
	}
	field := inputRepository
	if m.Repository != 0 {
		field = inputEvents
	}
	f := ReadSubscriptionForm(s.Values, s.Selected, SubscriptionForm{Repository: m.Repository, Ticks: m.Shown, Shown: m.Shown})
	change := f.change(s.Values, u.delivery)
	var saved records.PersonRepo
	account, err := u.settings.AccountOf(ctx, s.User, m.Account)
	switch {
	case err != nil:
	case m.Repository == 0:
		saved, err = u.settings.Add(ctx, account, f.Typed, change)
	default:
		saved, err = u.settings.ChangeRepository(ctx, account, m.Repository, change)
	}
	if errors.Is(err, settings.ErrAlreadyOn) {
		var current settings.Settings
		if current, err = u.settings.ReadRepository(ctx, account, saved.Repository); err == nil {
			u.log.Info("subscription form replaced by the one already saved", "chat_user", s.User.ID, "github_user", m.Account, "repository", saved.Repository)
			f := formOf(account, saved.Repository, current, u.delivery)
			f.Already = true
			view := SubscriptionFormView(f)
			return slackapp.SubmissionReply{View: &view}
		}
	}
	refusal, refused := errors.AsType[*settings.Refusal](err)
	switch {
	case refused:
		u.log.Info("subscription refused", "chat_user", s.User.ID, "github_user", m.Account, "repository", m.Repository, "reason", refusal.Reason)
		msg := refusal.Message
		if refusal.Reason == settings.ReasonNotLinked {
			msg = "Link your GitHub account first: run " + u.command + " connect, then try again. " +
				"PullCue needs it to check that you can read the repository."
		}
		return slackapp.SubmissionReply{Errors: map[string]string{field: msg}}
	case err != nil:
		u.log.Error("could not save a subscription", "chat_user", s.User.ID, "github_user", m.Account, "repository", m.Repository, "err", err)
		return slackapp.SubmissionReply{Errors: map[string]string{field: "Something went wrong. Try again in a minute."}}
	}
	u.log.Info("subscription saved", "chat_user", s.User.ID, "github_user", m.Account, "repository", saved.Repository)
	u.publishHome(ctx, s.User)
	return slackapp.SubmissionReply{}
}
