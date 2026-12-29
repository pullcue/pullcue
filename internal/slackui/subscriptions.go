// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackui

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// The callback IDs of the subscription form and of the form of an account's
// defaults.
const (
	callbackSubscription = "subscription_form"
	callbackDefaults     = "defaults_form"
)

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

// inputDefaults is the block ID of the boxes in the form of an account's
// defaults, and their action ID.
const inputDefaults = "defaults"

// The values of the form's choice of checks.
const (
	checksRequired = "required"
	checksAll      = "all"
)

// subMetadata is what the subscription form carries in its private
// metadata, so that nothing is kept in memory between requests. The form of an
// account's defaults carries the account and the boxes.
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
	// New are the boxes that the form of an account's defaults marked as new.
	New []records.Kind `json:"new,omitempty"`
	// Already is true for the form that replaced a new one because the user
	// was subscribed to its repository already, so that a redraw keeps the
	// line that says so.
	Already bool `json:"already,omitempty"`
}

func (m subMetadata) encode() string {
	b, err := json.Marshal(m)
	if err != nil {
		panic(err) // Numbers, booleans and strings always encode.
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
	// Notice is shown at the top of a form that was not saved, and Message under
	// the repository's input, or under the events when the repository is fixed.
	Notice  string
	Message string
	// Ticks are the boxes ticked, and Shown what they were when the form was
	// opened.
	Ticks records.Boxes
	Shown records.Boxes
	// Marks are what is said below a box's label.
	Marks map[records.Kind]string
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
	f.Marks = marksOf(boxes)
	f.RequireLabels = strings.Join(filters.RequireLabels, ", ")
	f.ExcludeLabels = strings.Join(filters.ExcludeLabels, ", ")
	f.RequiredChecksOnly = filters.RequiredChecksOnly
	f.IgnoreChecks = strings.Join(filters.IgnoreChecks, "\n")
	f.IgnoreWorkflows = strings.Join(filters.IgnoreWorkflows, "\n")
	return f
}

// marksOf gives a mark to each box that is set for the repository, and to each
// that came with a later release than the person's defaults.
func marksOf(boxes []settings.Box) map[records.Kind]string {
	marks := map[records.Kind]string{}
	for _, b := range boxes {
		switch {
		case b.Set:
			marks[b.Kind] = "Set for this repository"
		case b.New:
			marks[b.Kind] = "New"
		}
	}
	return marks
}

// kindBoxes are the checkboxes of both forms, one for each kind, with its mark.
func kindBoxes(id string, ticks records.Boxes, marks map[records.Kind]string) *slack.CheckboxGroupsBlockElement {
	boxes := slack.NewCheckboxGroupsBlockElement(id)
	for _, k := range kindLabels {
		opt := slack.NewOptionBlockObject(string(k.kind), plain(k.form), nil)
		if m := marks[k.kind]; m != "" {
			opt.Description = plain(m)
		}
		boxes.Options = append(boxes.Options, opt)
		if ticks[k.kind] {
			boxes.InitialOptions = append(boxes.InitialOptions, opt)
		}
	}
	return boxes
}

// ticked are the boxes ticked, from the values a form's checkboxes were
// submitted with.
func ticked(values []string) records.Boxes {
	ticks := records.Boxes{}
	for _, k := range kindLabels {
		ticks[k.kind] = slices.Contains(values, string(k.kind))
	}
	return ticks
}

// SubscriptionFormView builds the subscription form: the repository, typed
// when it is new and shown when it is fixed, a checkbox for each event, a
// text input for each label field, then the choice of checks and a
// multi-line input of checks to ignore while "Checks fail" is ticked, and a
// multi-line input of workflows to ignore while "A workflow fails after
// merge" is. Ticking or clearing a box sends a block action, so that the form
// can be drawn again with the fields that belong.
func SubscriptionFormView(f SubscriptionForm) slack.ModalViewRequest {
	title, submit := subscriptionTitle(f.Repository), "Subscribe"
	if f.Repository != 0 {
		submit = "Save"
	}
	name := repositoryName(f.Name, f.Repository)
	already := f.Already && f.Repository != 0
	var blocks []slack.Block
	if f.Notice != "" {
		blocks = append(blocks, errorAlert("refused", f.Notice)...)
	}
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

	blocks = append(blocks,
		slack.NewInputBlock(inputEvents, plain("Notify me when"),
			plain("A box follows your defaults until you change it here. One you change is set for this repository."),
			kindBoxes(inputEvents, f.Ticks, f.Marks)).WithOptional(true).WithDispatchAction(true),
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
		Blocks:          slack.Blocks{BlockSet: f.withMessage(blocks)},
	}
}

// subscriptionTitle is the title of the form for a repository, or for a typed
// one with 0.
func subscriptionTitle(repo records.RepositoryID) string {
	if repo == 0 {
		return "New subscription"
	}
	return "Edit subscription"
}

// withMessage adds the form's message to its blocks, under the input it is
// about.
func (f SubscriptionForm) withMessage(blocks []slack.Block) []slack.Block {
	if f.Message == "" {
		return blocks
	}
	about := inputRepository
	if f.Repository != 0 {
		about = inputEvents
	}
	i := slices.IndexFunc(blocks, func(b slack.Block) bool { return b.ID() == about })
	return slices.Insert(blocks, i+1, errorAlert("", f.Message)...)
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
		f.Ticks = ticked(events)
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
		u.log.Debug("subscription form not drawn again", "chat_user", a.User.ID, "github_user_id", m.Account, "reason", refusal.Reason)
		return
	}
	if err != nil {
		u.log.Error("could not read a subscription", "chat_user", a.User.ID, "github_user_id", m.Account, "repository_id", m.Repository, "err", err)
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
// empty form with the account's defaults, "Edit my defaults", which opens the
// form that changes them, and each repository's buttons: Edit opens the form
// filled from the subscription, "Use my defaults" returns its boxes to the
// defaults, and Unsubscribe, which Slack has asked the user to confirm,
// unsubscribes. The last two draw the tab again. If the tab is out of date,
// because the repository is no longer subscribed, the account is no longer
// linked or the button is one from before settings belonged to an account, the
// tab is drawn again instead.
func (u *UI) homeSubscriptionAction(ctx context.Context, a slackapp.Action) {
	// The two that open no form need no trigger, so a slow store does not stop
	// them.
	toOpen := ctx
	if a.ActionID != actionFollow && a.ActionID != actionUnsubscribe {
		var cancel context.CancelFunc
		toOpen, cancel = opening(ctx)
		defer cancel()
	}
	var id records.GitHubUserID
	var repo records.RepositoryID
	var ok bool
	if a.ActionID == actionSubscribe || a.ActionID == actionDefaults {
		id, ok = parseAccount(a.Value)
	} else {
		id, repo, ok = settings.ParseButtonValue(a.Value)
	}
	if !ok {
		u.log.Debug("a button of the App Home tab names no GitHub account, so the tab is drawn again", "chat_user", a.User.ID)
		u.publishHome(ctx, a.User)
		return
	}
	f, on, err := u.readForm(toOpen, a, id, repo)
	if _, refused := errors.AsType[*settings.Refusal](err); refused || (err == nil && repo != 0 && !on) {
		u.publishHome(ctx, a.User)
		return
	}
	if err != nil {
		u.log.Error("could not read the settings for a press", "action_id", a.ActionID, "chat_user", a.User.ID, "github_user_id", id, "repository_id", repo, "err", err)
		return
	}
	view := SubscriptionFormView(f)
	switch a.ActionID {
	case actionDefaults:
		view = DefaultsFormView(f)
	case actionFollow:
		u.followDefaults(ctx, a, f)
		return
	case actionUnsubscribe:
		// Nothing is checked first, so a repository that has gone can still
		// be unsubscribed from.
		if _, err := u.settings.Ignore(ctx, f.Account, repo); err != nil {
			u.log.Error("could not unsubscribe", "chat_user", a.User.ID, "github_user_id", id, "repository_id", repo, "err", err)
			return
		}
		u.log.Info("unsubscribed from a repository", "chat_user", a.User.ID, "github_user_id", id, "repository_id", repo)
		u.publishHome(ctx, a.User)
		return
	}
	if _, err := u.views.OpenView(toOpen, a.Trigger, view); err != nil {
		u.log.Error("could not open the form", "action_id", a.ActionID, "chat_user", a.User.ID, "err", err)
	}
}

// followDefaults returns every box of a repository to the account's defaults,
// and draws the tab again. A repository unsubscribed from since the button was
// pressed stays so: the tab then shows what is so.
func (u *UI) followDefaults(ctx context.Context, a slackapp.Action, f SubscriptionForm) {
	_, err := u.settings.UseDefaults(ctx, f.Account, f.Repository, u.delivery)
	if err != nil && !errors.Is(err, settings.ErrNotOn) {
		u.log.Error("could not return a repository to the defaults", "chat_user", a.User.ID, "github_user_id", f.Account.ID, "repository_id", f.Repository, "err", err)
		return
	}
	if err == nil {
		u.log.Info("repository set back to the default notification settings", "chat_user", a.User.ID, "github_user_id", f.Account.ID, "repository_id", f.Repository)
	}
	u.publishHome(ctx, a.User)
}

// DefaultsFormView builds the form of an account's defaults from the form for
// a typed repository, whose boxes they are: a line that says what they are for,
// and a checkbox for each kind.
func DefaultsFormView(f SubscriptionForm) slack.ModalViewRequest {
	var added []records.Kind
	for _, k := range kindLabels {
		if f.Marks[k.kind] != "" {
			added = append(added, k.kind)
		}
	}
	return slack.ModalViewRequest{
		Type:            slack.VTModal,
		Title:           plain("Edit my defaults"),
		Submit:          plain("Save"),
		Close:           plain("Cancel"),
		CallbackID:      callbackDefaults,
		PrivateMetadata: subMetadata{Account: f.Account.ID, Shown: f.Shown, New: added}.encode(),
		Blocks: slack.Blocks{BlockSet: []slack.Block{
			section("about", "These apply to every repository @"+f.Account.Login+" is subscribed to. "+
				"A box you have set for one repository stays as you set it."),
			slack.NewInputBlock(inputDefaults, plain("Notify me when"), nil, kindBoxes(inputDefaults, f.Ticks, f.Marks)).WithOptional(true),
		}},
	}
}

// submitDefaults saves the form of an account's defaults. It names only the
// boxes that are not what they were when the form was opened, and those it
// marked as new, ticked or not, so that they are new no more. Saving asks GitHub
// nothing, so the form is answered when it is done: it closes, and then the App
// Home tab is drawn again.
func (u *UI) submitDefaults(ctx context.Context, s slackapp.Submission, answer func(slackapp.SubmissionReply)) {
	reply := u.saveDefaults(ctx, s)
	answer(reply)
	if reply.Errors == nil {
		u.publishHome(ctx, s.User)
	}
}

// answerLimit is how long the save of a form that is answered when it is done
// may take. Slack waits 3 seconds for the answer.
const answerLimit = 2800 * time.Millisecond

// saveDefaults saves the form of an account's defaults, within answerLimit, and
// returns the answer to it: nothing, or why it was not saved.
func (u *UI) saveDefaults(ctx context.Context, s slackapp.Submission) slackapp.SubmissionReply {
	ctx, cancel := context.WithTimeout(ctx, answerLimit)
	defer cancel()
	refuse := func(msg string) slackapp.SubmissionReply {
		return slackapp.SubmissionReply{Errors: map[string]string{inputDefaults: msg}}
	}
	m, err := readSubMetadata(s.PrivateMetadata)
	if err != nil {
		u.log.Warn("could not read the defaults form's state", "chat_user", s.User.ID, "err", err)
		return refuse("Something went wrong. Close the form and open it again.")
	}
	values, ok := s.Selected[inputDefaults]
	if !ok {
		u.log.Warn("the defaults form came back with no boxes", "chat_user", s.User.ID)
		return refuse("Something went wrong. Close the form and open it again.")
	}
	set := records.Boxes{}
	for k, on := range ticked(values) {
		if on != m.Shown[k] || slices.Contains(m.New, k) {
			set[k] = on
		}
	}
	change := map[records.DeliveryName]records.Boxes{}
	if len(set) > 0 {
		change[u.delivery] = set
	}
	account, err := u.settings.AccountOf(ctx, s.User, m.Account)
	if err == nil {
		_, err = u.settings.ChangeDefaults(ctx, account, change)
	}
	refusal, refused := errors.AsType[*settings.Refusal](err)
	switch {
	case refused:
		u.log.Info("default notification settings not saved", "chat_user", s.User.ID, "github_user_id", m.Account, "reason", refusal.Reason)
		return refuse("This GitHub account is not linked to your Slack account any more. Run " + u.command + " connect to link it, then try again.")
	case err != nil:
		u.log.Error("could not save the defaults", "chat_user", s.User.ID, "github_user_id", m.Account, "err", err)
		return refuse("Something went wrong. Try again in a minute.")
	}
	u.log.Info("default notification settings saved", "chat_user", s.User.ID, "github_user_id", m.Account)
	return slackapp.SubmissionReply{}
}

// offerAction handles a subscription offer's buttons, Subscribe and Ignore
// repository, which the service answers and which edit the offer. An offer
// from before settings belonged to a GitHub account does nothing.
func (u *UI) offerAction(ctx context.Context, a slackapp.Action) {
	id, repo, ok := settings.ParseButtonValue(a.Value)
	if !ok {
		u.log.Debug("a subscription offer's button names no GitHub account, so it does nothing", "chat_user", a.User.ID)
		return
	}
	subscribe := a.ActionID == settings.ButtonSubscribe
	if err := u.settings.AnswerOffer(ctx, a.User, a.Message, id, repo, subscribe); err != nil {
		u.log.Error("could not answer a subscription offer", "chat_user", a.User.ID, "github_user_id", id, "repository_id", repo,
			"subscribe", subscribe, "err", err)
		return
	}
	u.log.Info("subscription offer answered", "chat_user", a.User.ID, "github_user_id", id, "repository_id", repo, "subscribe", subscribe)
}

// submitSubscription saves a submitted subscription form. The view says
// "Saving subscription…" at once, and then that it was saved, and the App Home tab
// is drawn again. A form that was refused, or could not be checked, comes back with
// what the user typed and what is wrong. If they typed a repository they are
// subscribed to already, the form of that subscription is shown.
func (u *UI) submitSubscription(ctx context.Context, s slackapp.Submission, answer func(slackapp.SubmissionReply)) {
	m, err := readSubMetadata(s.PrivateMetadata)
	if err != nil {
		u.log.Warn("could not read a subscription form's state", "chat_user", s.User.ID, "err", err)
		answer(slackapp.SubmissionReply{Errors: map[string]string{inputEvents: "Something went wrong. Close the form and open it again."}})
		return
	}
	started := time.Now()
	waiting := answerWaiting(s, answer, "Saving subscription…", "PullCue is checking the repository with GitHub.", "look at the Home tab to see whether your change was made.")

	f := ReadSubscriptionForm(s.Values, s.Selected, SubscriptionForm{Repository: m.Repository, Ticks: m.Shown, Shown: m.Shown})
	change := f.change(s.Values, u.delivery)
	var saved records.PersonRepo
	// Reading the account counts against the limit too.
	work, done := context.WithTimeout(ctx, settings.CheckLimit)
	account, err := u.settings.AccountOf(work, s.User, m.Account)
	switch {
	case err != nil:
	case m.Repository == 0:
		saved, err = u.settings.Add(work, account, f.Typed, change)
	default:
		saved, err = u.settings.ChangeRepository(work, account, m.Repository, change)
	}
	done()
	r := result{user: s.User, waiting: waiting, work: time.Since(started)}

	ctx, cancel := drawing(ctx)
	defer cancel()
	if err == nil {
		u.log.Info("subscription saved", "chat_user", s.User.ID, "github_user_id", m.Account,
			"repository", saved.RepositoryName, "repository_id", saved.Repository)
		name := repositoryName(saved.RepositoryName, saved.Repository)
		text := "Subscribed to " + name
		if m.Repository != 0 {
			text = "Saved your settings for " + name
		}
		r.view = ResultView("Subscription saved", "Close", section("", limit(text, 3000)))
		u.draw(ctx, r)
		u.publishHome(ctx, s.User)
		return
	}

	// What is wrong: notice at the top of the form, and message beside what it is
	// about. why is the reason alone, for a user who has no form to look at, who
	// is told besides to try again, if that can help.
	const notSaved = "Your subscription was not saved."
	notice, message, why := notSaved, "", ""
	retry := "Close this and try again in a minute."
	hasForm := account.ID != 0
	refusal, refused := errors.AsType[*settings.Refusal](err)
	switch {
	case errors.Is(err, settings.ErrAlreadyOn):
		if view, ok := u.alreadyOn(ctx, s, account, saved.Repository); ok {
			r.view = view
			r.missed = notDone(chat.Line{chat.Text(notSaved)},
				[]string{"You are subscribed to " + repositoryName(saved.RepositoryName, saved.Repository) + " already."}, "Open the Home tab to change its settings.")
			u.draw(ctx, r)
			return
		}
		hasForm, why = false, "Something went wrong."
	case refused:
		u.log.Info("subscription not saved", "chat_user", s.User.ID, "github_user_id", m.Account, "repository_id", m.Repository, "reason", refusal.Reason)
		switch refusal.Reason {
		case settings.ReasonNotLinked:
			why = "Link your GitHub account first: run " + u.command + " connect, then try again. " +
				"PullCue needs it to check that you can read the repository."
			retry = ""
		case settings.ReasonTooSlow:
			notice, why = refusal.Message, "GitHub did not answer in time."
		default:
			message, why, retry = refusal.Message, refusal.Message, ""
		}
	default:
		u.log.Error("could not save a subscription", "chat_user", s.User.ID, "github_user_id", m.Account, "repository_id", m.Repository, "err", err)
		notice, why = "Something went wrong, and your subscription was not saved. Try again in a minute.", "Something went wrong."
	}
	r.missed = notDone(chat.Line{chat.Text(notSaved)}, []string{why}, toHomeTab)
	if hasForm {
		r.view, hasForm = u.sameForm(ctx, s, m, account, notice, message)
	}
	if !hasForm {
		// The form cannot be drawn without the account and its settings.
		blocks := errorAlert("", why)
		if retry != "" {
			blocks = append(blocks, section("", retry))
		}
		r.view = ResultView("Subscription not saved", "Close", blocks...)
	}
	u.draw(ctx, r)
}

// toHomeTab ends the direct message about a subscription that was not saved.
const toHomeTab = "Open the Home tab to try again."

// sameForm is a submitted subscription form as the user left it, with what is
// wrong with it. ok is false if it cannot be drawn, which is logged.
func (u *UI) sameForm(ctx context.Context, s slackapp.Submission, m subMetadata, a settings.Account, notice, message string) (_ slack.ModalViewRequest, ok bool) {
	f, ok := u.storedForm(ctx, s.User, a, m.Repository)
	if !ok {
		return slack.ModalViewRequest{}, false
	}
	f.Shown, f.Already = m.Shown, m.Already
	f = ReadSubscriptionForm(s.Values, s.Selected, f)
	f.Notice, f.Message = notice, message
	return SubscriptionFormView(f), true
}

// alreadyOn is the form of a subscription that the user has already. ok is false
// if it cannot be drawn, which is logged.
func (u *UI) alreadyOn(ctx context.Context, s slackapp.Submission, a settings.Account, repo records.RepositoryID) (_ slack.ModalViewRequest, ok bool) {
	f, ok := u.storedForm(ctx, s.User, a, repo)
	if !ok {
		return slack.ModalViewRequest{}, false
	}
	u.log.Debug("subscription form replaced by the one already saved", "chat_user", s.User.ID, "github_user_id", a.ID, "repository_id", repo)
	f.Already = true
	return SubscriptionFormView(f), true
}

// storedForm is the form for an account's repository as it is stored, read within
// drawCallLimit.
func (u *UI) storedForm(ctx context.Context, user chat.User, a settings.Account, repo records.RepositoryID) (_ SubscriptionForm, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, drawCallLimit)
	defer cancel()
	current, err := u.settings.ReadRepository(ctx, a, repo)
	if err != nil {
		u.log.Error("could not read a subscription", "chat_user", user.ID, "github_user_id", a.ID, "repository_id", repo, "err", err)
		return SubscriptionForm{}, false
	}
	return formOf(a, repo, current, u.delivery), true
}
