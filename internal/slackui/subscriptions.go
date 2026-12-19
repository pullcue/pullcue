package slackui

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/subscriptions"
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
	// Repository is the repository the form is about, or 0 for a form whose
	// repository is typed.
	Repository records.RepositoryID `json:"repository,omitempty"`
	// Already is true for the form that replaced a new one because the user
	// was subscribed to its repository already, so that a redraw keeps the
	// line that says so.
	Already bool `json:"already,omitempty"`
}

func (m subMetadata) encode() string {
	b, err := json.Marshal(m)
	if err != nil {
		panic(err) // A number and a string always encode.
	}
	return string(b)
}

func readSubMetadata(s string) (subMetadata, error) {
	var m subMetadata
	if s == "" {
		return m, nil
	}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return subMetadata{}, errors.New("the view's private metadata is not a subscription view's")
	}
	return m, nil
}

// SubscriptionForm is what the subscription form is drawn from.
type SubscriptionForm struct {
	// Edit holds the values to show. With RepositoryID 0 the repository is
	// typed, and Repository is what to start with. Otherwise it is fixed,
	// and shown by Name.
	Edit subscriptions.Edit
	Name string
	// Subscribed is true when the form changes a subscription the user has,
	// and false when saving it subscribes.
	Subscribed bool
	// Already, for a fixed repository, puts a line at the top that says the
	// user is subscribed to it already and the form shows its settings.
	Already bool
}

// SubscriptionFormView builds the subscription form: the repository, typed
// when it is new and shown when it is fixed, a checkbox for each event, a
// text input for each label field, then the choice of checks and a
// multi-line input of checks to ignore while "Checks fail" is ticked, and a
// multi-line input of workflows to ignore while "A workflow fails after
// merge" is. Ticking or clearing a box sends a block action, so that the form
// can be drawn again with the fields that belong.
func SubscriptionFormView(f SubscriptionForm) slack.ModalViewRequest {
	e := f.Edit
	title, submit := "New subscription", "Subscribe"
	if f.Subscribed {
		title, submit = "Edit subscription", "Save"
	}
	name := f.Name
	if name == "" {
		name = "Repository " + e.RepositoryID.String()
	}
	already := f.Already && e.RepositoryID != 0
	var blocks []slack.Block
	if already {
		blocks = append(blocks, section("notice", limit("You are subscribed to "+name+" already. These are its settings.", 3000)))
	}
	if e.RepositoryID == 0 {
		el := slack.NewPlainTextInputBlockElement(plain("acme/api"), inputRepository)
		if e.Repository != "" {
			el = el.WithInitialValue(e.Repository)
		}
		blocks = append(blocks, slack.NewInputBlock(inputRepository, plain("Repository"),
			plain("The repository, as owner/name. One of your linked GitHub accounts must be able to read it."), el))
	} else {
		blocks = append(blocks, mrkdwnSection("*Repository*\n"+mrkdwnEscaper.Replace(name)))
	}

	events := slack.NewCheckboxGroupsBlockElement(inputEvents)
	for _, ev := range []struct {
		value subscriptions.Event
		label string
		on    bool
	}{
		{subscriptions.ReviewsComplete, "Ready to merge", e.ReviewsComplete},
		{subscriptions.ChangesRequested, "Changes requested", e.ChangesRequested},
		{subscriptions.ChecksFailed, "Checks fail", e.ChecksFailed},
		{subscriptions.WorkflowFailed, "A workflow fails after merge", e.WorkflowFailed},
	} {
		opt := slack.NewOptionBlockObject(string(ev.value), plain(ev.label), nil)
		events.Options = append(events.Options, opt)
		if ev.on {
			events.InitialOptions = append(events.InitialOptions, opt)
		}
	}
	blocks = append(blocks,
		slack.NewInputBlock(inputEvents, plain("Notify me when"), nil, events).WithOptional(true).WithDispatchAction(true),
		subTextInput(inputRequireLabels, "Must have labels", "frontend",
			"Labels that must all be on the pull request, separated by commas.", e.RequireLabels, false),
		subTextInput(inputExcludeLabels, "Skip if labelled", "wip",
			"If any of these labels is on the pull request, nothing is sent.", e.ExcludeLabels, false),
	)
	if e.ChecksFailed {
		required := slack.NewOptionBlockObject(checksRequired, plain("Required only"), nil)
		all := slack.NewOptionBlockObject(checksAll, plain("All checks"), nil)
		checks := slack.NewRadioButtonsBlockElement(inputChecks, required, all)
		checks.InitialOption = all
		if e.RequiredChecksOnly {
			checks.InitialOption = required
		}
		blocks = append(blocks,
			slack.NewInputBlock(inputChecks, plain("Checks"),
				plain("Which failed checks send a notification: only those the base branch requires, or all of them."), checks),
			subTextInput(inputIgnoreChecks, "Ignore checks", "test (*)",
				"Check names, one per line, as GitHub shows them on the pull request. * matches any run of characters. "+
					"A failed check that matches is treated as not failed.", e.IgnoreChecks, true),
		)
	}
	if e.WorkflowFailed {
		blocks = append(blocks, subTextInput(inputIgnoreWorkflows, "Ignore workflows", "deploy",
			"Workflow names, one per line, as the Actions tab shows them. * matches any run of characters. "+
				"A failed run after merge of a matching workflow sends nothing.", e.IgnoreWorkflows, true))
	}
	return slack.ModalViewRequest{
		Type:            slack.VTModal,
		Title:           plain(title),
		Submit:          plain(submit),
		Close:           plain("Cancel"),
		CallbackID:      callbackSubscription,
		PrivateMetadata: subMetadata{Repository: e.RepositoryID, Already: already}.encode(),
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

// ReadSubscriptionForm turns a subscription form's values, by block ID, into
// a subscriptions.Edit. A field the form does not hold, because it was hidden,
// keeps base's value: base is the subscription as stored, or the defaults
// for a new one, with the repository ID from the form's private metadata.
// The service tidies the lists.
func ReadSubscriptionForm(values map[string]string, selected map[string][]string, base subscriptions.Edit) subscriptions.Edit {
	e := base
	text := func(id string, into *string) {
		if v, ok := values[id]; ok {
			*into = v
		}
	}
	text(inputRepository, &e.Repository)
	e.Repository = strings.TrimSpace(e.Repository)
	if v, ok := values[inputChecks]; ok {
		e.RequiredChecksOnly = v != checksAll
	}
	text(inputRequireLabels, &e.RequireLabels)
	text(inputExcludeLabels, &e.ExcludeLabels)
	text(inputIgnoreChecks, &e.IgnoreChecks)
	text(inputIgnoreWorkflows, &e.IgnoreWorkflows)
	if events, ok := selected[inputEvents]; ok {
		e.ReviewsComplete, e.ChangesRequested, e.ChecksFailed, e.WorkflowFailed = false, false, false, false
		for _, v := range events {
			switch subscriptions.Event(v) {
			case subscriptions.ReviewsComplete:
				e.ReviewsComplete = true
			case subscriptions.ChangesRequested:
				e.ChangesRequested = true
			case subscriptions.ChecksFailed:
				e.ChecksFailed = true
			case subscriptions.WorkflowFailed:
				e.WorkflowFailed = true
			}
		}
	}
	return e
}

// subscriptionBase is the form a subscription form's private metadata
// names, with the values its hidden fields keep: for a fixed repository the
// subscription as stored, or the defaults if there is no record, and for a
// typed one the defaults.
func (u *UI) subscriptionBase(ctx context.Context, user chat.User, m subMetadata) (SubscriptionForm, error) {
	f := SubscriptionForm{Edit: subscriptions.EditOf(m.Repository, subscriptions.Defaults()),
		Subscribed: m.Repository != 0, Already: m.Already}
	if m.Repository == 0 {
		return f, nil
	}
	sub, found, err := u.db.Subscription(ctx, user, m.Repository)
	if err != nil {
		return f, err
	}
	if found {
		f.Edit = subscriptions.EditOf(m.Repository, sub.Settings)
		f.Name = sub.RepositoryName
	}
	return f, nil
}

// subscriptionEventsChanged draws the subscription form again when a box
// under "Notify me when" is ticked or cleared, so that the checks fields are
// there only while "Checks fail" is ticked, and Ignore workflows only while
// "A workflow fails after merge" is. Slack keeps what the user entered in
// each input that is still there, since its block and action IDs are the
// same, and the new view also starts each from the value the action carries.
// A field shown again starts from the stored subscription's value, or the
// default. No hash is passed: a second tick made before the first redraw
// landed would carry the old hash and be refused, leaving the form wrong.
func (u *UI) subscriptionEventsChanged(ctx context.Context, a slackapp.Action) {
	m, err := readSubMetadata(a.PrivateMetadata)
	if err != nil || a.ViewID == "" {
		u.log.Warn("could not read a subscription form's state", "chat_user", a.User.ID, "err", err)
		return
	}
	f, err := u.subscriptionBase(ctx, a.User, m)
	if err != nil {
		u.log.Error("could not read a subscription", "chat_user", a.User.ID, "repository", m.Repository, "err", err)
		return
	}
	selected := maps.Clone(a.Chosen)
	if selected == nil {
		selected = map[string][]string{}
	}
	selected[inputEvents] = append([]string{}, a.Selected...)
	f.Edit = ReadSubscriptionForm(a.Values, selected, f.Edit)
	if err := u.views.UpdateView(ctx, a.ViewID, SubscriptionFormView(f)); err != nil {
		u.log.Error("could not redraw the subscription form", "chat_user", a.User.ID, "err", err)
	}
}

// homeSubscriptionAction handles "Subscribe to a repository", which opens an
// empty form with the default settings, and each repository's buttons: Edit
// opens the form filled from the subscription, and Unsubscribe, which Slack
// has asked the user to confirm, unsubscribes and draws the tab again. A
// repository that is no longer subscribed draws the tab again instead.
func (u *UI) homeSubscriptionAction(ctx context.Context, a slackapp.Action) {
	if a.ActionID == actionSubscribe {
		u.openSubscriptionForm(ctx, a, SubscriptionForm{Edit: subscriptions.EditOf(0, subscriptions.Defaults())})
		return
	}
	id, err := strconv.ParseInt(a.Value, 10, 64)
	if err != nil || id <= 0 {
		u.log.Warn("a subscription's button names no repository", "chat_user", a.User.ID)
		return
	}
	repo := records.RepositoryID(id)
	sub, found, err := u.db.Subscription(ctx, a.User, repo)
	if err != nil {
		u.log.Error("could not read a subscription", "chat_user", a.User.ID, "repository", repo, "err", err)
		return
	}
	if !found || sub.State != records.SubscriptionSubscribed {
		u.publishHome(ctx, a.User)
		return
	}
	if a.ActionID == actionUnsubscribe {
		// Nothing is checked first, so a repository that has gone can still
		// be unsubscribed from.
		if _, err := u.subs.Decline(ctx, a.User, repo); err != nil {
			u.log.Error("could not unsubscribe", "chat_user", a.User.ID, "repository", repo, "err", err)
			return
		}
		u.log.Info("unsubscribed", "chat_user", a.User.ID, "repository", repo)
		u.publishHome(ctx, a.User)
		return
	}
	u.openSubscriptionForm(ctx, a, SubscriptionForm{Edit: subscriptions.EditOf(repo, sub.Settings),
		Name: sub.RepositoryName, Subscribed: true})
}

// openSubscriptionForm opens the subscription form with the press's trigger.
func (u *UI) openSubscriptionForm(ctx context.Context, a slackapp.Action, f SubscriptionForm) {
	if err := u.views.OpenView(ctx, a.Trigger, SubscriptionFormView(f)); err != nil {
		u.log.Error("could not open the subscription form", "chat_user", a.User.ID, "err", err)
	}
}

// offerAction handles a subscription offer's buttons, Subscribe and Ignore
// repository, which the service answers and which edit the offer.
func (u *UI) offerAction(ctx context.Context, a slackapp.Action) {
	id, err := strconv.ParseInt(a.Value, 10, 64)
	if err != nil || id <= 0 {
		u.log.Warn("a subscription offer's button names no repository", "chat_user", a.User.ID)
		return
	}
	repo := records.RepositoryID(id)
	subscribe := a.ActionID == subscriptions.ButtonSubscribe
	if err := u.subs.AnswerOffer(ctx, a.User, a.Message, repo, subscribe); err != nil {
		u.log.Error("could not answer a subscription offer", "chat_user", a.User.ID, "repository", repo,
			"subscribe", subscribe, "err", err)
		return
	}
	u.log.Info("subscription offer answered", "chat_user", a.User.ID, "repository", repo, "subscribe", subscribe)
}

// submitSubscription saves a submitted subscription form. A refusal goes
// back as a message beside the repository, or beside the first field when
// the repository is fixed. A typed repository the user is subscribed to
// already replaces the form with that subscription's. Once it is saved, the
// App Home tab is drawn again before the form closes.
func (u *UI) submitSubscription(ctx context.Context, s slackapp.Submission) slackapp.SubmissionReply {
	answerCtx, cancel := context.WithTimeout(ctx, answerLimit)
	defer cancel()
	field := inputRepository
	m, err := readSubMetadata(s.PrivateMetadata)
	if err != nil {
		u.log.Warn("could not read a subscription form's state", "chat_user", s.User.ID, "err", err)
		return slackapp.SubmissionReply{Errors: map[string]string{inputEvents: "Something went wrong. Close the form and open it again."}}
	}
	if m.Repository != 0 {
		field = inputEvents
	}
	base, err := u.subscriptionBase(ctx, s.User, m)
	if err != nil {
		u.log.Error("could not read a subscription", "chat_user", s.User.ID, "repository", m.Repository, "err", err)
		return slackapp.SubmissionReply{Errors: map[string]string{field: "Something went wrong. Try again in a minute."}}
	}
	e := ReadSubscriptionForm(s.Values, s.Selected, base.Edit)
	e.RepositoryID = m.Repository
	saved, err := u.subs.Save(ctx, s.User, e)
	refusal, refused := errors.AsType[*subscriptions.Refusal](err)
	switch {
	case refused:
		u.log.Info("subscription refused", "chat_user", s.User.ID, "repository", m.Repository, "reason", refusal.Reason)
		msg := refusal.Message
		if refusal.Reason == subscriptions.ReasonNotLinked {
			msg = "Link your GitHub account first: run " + u.command + " connect, then try again. " +
				"PullCue needs it to check that you can read the repository."
		}
		return slackapp.SubmissionReply{Errors: map[string]string{field: msg}}
	case errors.Is(err, subscriptions.ErrAlreadySubscribed):
		u.log.Info("subscription form replaced by the one already saved", "chat_user", s.User.ID, "repository", saved.Repository)
		view := SubscriptionFormView(SubscriptionForm{Edit: subscriptions.EditOf(saved.Repository, saved.Settings),
			Name: saved.RepositoryName, Subscribed: true, Already: true})
		return slackapp.SubmissionReply{View: &view}
	case err != nil:
		u.log.Error("could not save a subscription", "chat_user", s.User.ID, "repository", m.Repository, "err", err)
		return slackapp.SubmissionReply{Errors: map[string]string{field: "Something went wrong. Try again in a minute."}}
	}
	u.log.Info("subscription saved", "chat_user", s.User.ID, "repository", saved.Repository)
	u.publishHome(answerCtx, s.User)
	return slackapp.SubmissionReply{}
}
