package slackui

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/subscriptions"
)

// The callback IDs of the subscription form and of the view that asks to
// confirm an unsubscribe.
const (
	callbackSubscription = "subscription_form"
	callbackUnsubscribe  = "subscription_unsubscribe"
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

// The values of the form's choice of checks.
const (
	checksRequired = "required"
	checksAll      = "all"
)

// subMetadata is what the subscription form and the unsubscribe view carry
// in their private metadata, so that nothing is kept in memory between
// requests.
type subMetadata struct {
	// Repository is the repository the view is about, or 0 for a form whose
	// repository is typed.
	Repository records.RepositoryID `json:"repository,omitempty"`
	// Offer is the offer the form was opened from, if it was.
	Offer chat.MessageRef `json:"offer,omitempty"`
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
	// and shown by Name. Offer is the offer the form was opened from, if it
	// was.
	Edit subscriptions.Edit
	Name string
	// Subscribed is true when the form changes a subscription the user has,
	// and false when saving it subscribes.
	Subscribed bool
	// Notice, if set, is shown at the top.
	Notice string
}

// SubscriptionFormView builds the subscription form: the repository, typed
// when it is new and shown when it is fixed, a checkbox for each event, the
// choice of checks, a text input for each label field and a multi-line one
// for each list of names to ignore.
func SubscriptionFormView(f SubscriptionForm) slack.ModalViewRequest {
	e := f.Edit
	title, submit := "New subscription", "Subscribe"
	if f.Subscribed {
		title, submit = "Edit subscription", "Save"
	}
	var blocks []slack.Block
	if f.Notice != "" {
		blocks = append(blocks, section("notice", limit(f.Notice, 3000)))
	}
	if e.RepositoryID == 0 {
		el := slack.NewPlainTextInputBlockElement(plain("acme/api"), inputRepository)
		if e.Repository != "" {
			el = el.WithInitialValue(e.Repository)
		}
		blocks = append(blocks, slack.NewInputBlock(inputRepository, plain("Repository"),
			plain("The repository, as owner/name. One of your linked GitHub accounts must be able to read it."), el))
	} else {
		name := f.Name
		if name == "" {
			name = "Repository " + e.RepositoryID.String()
		}
		blocks = append(blocks, mrkdwnSection("*Repository*\n"+mrkdwnEscaper.Replace(name)))
	}

	events := slack.NewCheckboxGroupsBlockElement(inputEvents)
	for _, ev := range []struct {
		value subscriptions.Event
		label string
		on    bool
	}{
		{subscriptions.ReviewsComplete, "Reviews complete", e.ReviewsComplete},
		{subscriptions.ChecksFailed, "Checks failed", e.ChecksFailed},
		{subscriptions.WorkflowFailed, "A workflow fails after merge", e.WorkflowFailed},
	} {
		opt := slack.NewOptionBlockObject(string(ev.value), plain(ev.label), nil)
		events.Options = append(events.Options, opt)
		if ev.on {
			events.InitialOptions = append(events.InitialOptions, opt)
		}
	}
	required := slack.NewOptionBlockObject(checksRequired, plain("Required only"), nil)
	all := slack.NewOptionBlockObject(checksAll, plain("All checks"), nil)
	checks := slack.NewRadioButtonsBlockElement(inputChecks, required, all)
	checks.InitialOption = all
	if e.RequiredChecksOnly {
		checks.InitialOption = required
	}

	blocks = append(blocks,
		slack.NewInputBlock(inputEvents, plain("Notify me when"), nil, events).WithOptional(true),
		slack.NewInputBlock(inputChecks, plain("Checks"),
			plain("Which failed checks send Checks failed: only those the base branch requires, or all of them."), checks),
		subTextInput(inputRequireLabels, "Must have labels", "frontend",
			"Labels that must all be on the pull request, separated by commas.", e.RequireLabels, false),
		subTextInput(inputExcludeLabels, "Skip if labelled", "wip",
			"If any of these labels is on the pull request, nothing is sent.", e.ExcludeLabels, false),
		subTextInput(inputIgnoreChecks, "Ignore checks", "test (*)",
			"Check names, one per line, as GitHub shows them on the pull request. * matches any run of characters. "+
				"A failed check that matches is treated as not failed.", e.IgnoreChecks, true),
		subTextInput(inputIgnoreWorkflows, "Ignore workflows", "deploy",
			"Workflow names, one per line, as the Actions tab shows them. * matches any run of characters. "+
				"A failed run after merge of a matching workflow sends nothing.", e.IgnoreWorkflows, true),
	)
	return slack.ModalViewRequest{
		Type:            slack.VTModal,
		Title:           plain(title),
		Submit:          plain(submit),
		Close:           plain("Cancel"),
		CallbackID:      callbackSubscription,
		PrivateMetadata: subMetadata{Repository: e.RepositoryID, Offer: e.Offer}.encode(),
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

// ReadSubscriptionForm turns a submitted subscription form's values, by
// block ID, into a subscriptions.Edit. The repository ID and the offer come
// from the form's private metadata, not from here. The service tidies the
// lists.
func ReadSubscriptionForm(values map[string]string, selected map[string][]string) subscriptions.Edit {
	e := subscriptions.Edit{
		Repository:         strings.TrimSpace(values[inputRepository]),
		RequiredChecksOnly: values[inputChecks] != checksAll,
		RequireLabels:      values[inputRequireLabels],
		ExcludeLabels:      values[inputExcludeLabels],
		IgnoreChecks:       values[inputIgnoreChecks],
		IgnoreWorkflows:    values[inputIgnoreWorkflows],
	}
	for _, v := range selected[inputEvents] {
		switch subscriptions.Event(v) {
		case subscriptions.ReviewsComplete:
			e.ReviewsComplete = true
		case subscriptions.ChecksFailed:
			e.ChecksFailed = true
		case subscriptions.WorkflowFailed:
			e.WorkflowFailed = true
		}
	}
	return e
}

// UnsubscribeView asks to confirm unsubscribing from a repository. A menu
// cannot ask to confirm one of its options and not the other, so the
// question is a view of its own, and submitting it is the confirmation.
func UnsubscribeView(sub records.Subscription) slack.ModalViewRequest {
	return slack.ModalViewRequest{
		Type:   slack.VTModal,
		Title:  plain("Unsubscribe"),
		Submit: plain("Unsubscribe"),
		Close:  plain("Cancel"),
		Blocks: slack.Blocks{BlockSet: []slack.Block{
			mrkdwnSection("Unsubscribe from *" + mrkdwnEscaper.Replace(subscriptionName(sub)) + "*?"),
			section("", "Pull Cue will stop sending you direct messages about your pull requests in it, "+
				"and won't offer it again. You can subscribe to it again on the App Home tab."),
		}},
		CallbackID:      callbackUnsubscribe,
		PrivateMetadata: subMetadata{Repository: sub.Repository}.encode(),
	}
}

// homeSubscriptionAction handles "Subscribe to a repository", which opens an
// empty form with the default settings, and each repository's menu: Edit
// opens the form filled from the subscription, and Unsubscribe the view
// that asks to confirm. A repository that is no longer subscribed draws the
// tab again instead.
func (u *UI) homeSubscriptionAction(ctx context.Context, a slackapp.Action) {
	if a.ActionID == actionSubscribe {
		u.openSubscriptionForm(ctx, a, SubscriptionForm{Edit: subscriptions.EditOf(0, subscriptions.Defaults())})
		return
	}
	op, value, _ := strings.Cut(a.Value, ":")
	id, err := strconv.ParseInt(value, 10, 64)
	if (op != menuEdit && op != menuUnsubscribe) || err != nil || id <= 0 {
		u.log.Warn("a subscription menu names no repository", "chat_user", a.User.ID)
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
	var view slack.ModalViewRequest
	if op == menuEdit {
		view = SubscriptionFormView(SubscriptionForm{Edit: subscriptions.EditOf(repo, sub.Settings),
			Name: sub.RepositoryName, Subscribed: true})
	} else {
		view = UnsubscribeView(sub)
	}
	if err := u.views.OpenView(ctx, a.Trigger, view); err != nil {
		u.log.Error("could not open a subscription view", "chat_user", a.User.ID, "err", err)
	}
}

// openSubscriptionForm opens the subscription form with the press's trigger.
func (u *UI) openSubscriptionForm(ctx context.Context, a slackapp.Action, f SubscriptionForm) {
	if err := u.views.OpenView(ctx, a.Trigger, SubscriptionFormView(f)); err != nil {
		u.log.Error("could not open the subscription form", "chat_user", a.User.ID, "err", err)
	}
}

// offerAction handles a subscription offer's buttons. Subscribe and Not this
// repository are answered by the service, which edits the offer. Customize…
// opens the form for the offer's repository, filled with the default
// settings.
func (u *UI) offerAction(ctx context.Context, a slackapp.Action) {
	id, err := strconv.ParseInt(a.Value, 10, 64)
	if err != nil || id <= 0 {
		u.log.Warn("a subscription offer's button names no repository", "chat_user", a.User.ID)
		return
	}
	repo := records.RepositoryID(id)
	if a.ActionID == subscriptions.ButtonCustomize {
		sub, _, err := u.db.Subscription(ctx, a.User, repo)
		if err != nil {
			u.log.Error("could not read a subscription", "chat_user", a.User.ID, "repository", repo, "err", err)
			return
		}
		e := subscriptions.EditOf(repo, subscriptions.Defaults())
		e.Offer = a.Message
		u.openSubscriptionForm(ctx, a, SubscriptionForm{Edit: e, Name: sub.RepositoryName})
		return
	}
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
// already replaces the form with that subscription's. Saved from the App
// Home tab, the tab is drawn again before the form closes. Saved from an
// offer, the service has edited the offer.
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
	e := ReadSubscriptionForm(s.Values, s.Selected)
	e.RepositoryID, e.Offer = m.Repository, m.Offer
	saved, err := u.subs.Save(ctx, s.User, e)
	refusal, refused := errors.AsType[*subscriptions.Refusal](err)
	switch {
	case refused:
		u.log.Info("subscription refused", "chat_user", s.User.ID, "repository", m.Repository, "reason", refusal.Reason)
		msg := refusal.Message
		if refusal.Reason == subscriptions.ReasonNotLinked {
			msg = "Link your GitHub account first: run " + u.command + " connect, then try again. " +
				"Pull Cue needs it to check that you can read the repository."
		}
		return slackapp.SubmissionReply{Errors: map[string]string{field: msg}}
	case errors.Is(err, subscriptions.ErrAlreadySubscribed):
		u.log.Info("subscription form replaced by the one already saved", "chat_user", s.User.ID, "repository", saved.Repository)
		view := SubscriptionFormView(SubscriptionForm{Edit: subscriptions.EditOf(saved.Repository, saved.Settings),
			Name: saved.RepositoryName, Subscribed: true,
			Notice: "You are subscribed to " + saved.RepositoryName + " already. These are its settings."})
		return slackapp.SubmissionReply{View: &view}
	case err != nil:
		u.log.Error("could not save a subscription", "chat_user", s.User.ID, "repository", m.Repository, "err", err)
		return slackapp.SubmissionReply{Errors: map[string]string{field: "Something went wrong. Try again in a minute."}}
	}
	u.log.Info("subscription saved", "chat_user", s.User.ID, "repository", saved.Repository, "from_offer", m.Offer != "")
	if m.Offer == "" {
		u.publishHome(answerCtx, s.User)
	}
	return slackapp.SubmissionReply{}
}

// submitUnsubscribe unsubscribes from the repository a confirmed view names,
// and draws the App Home tab again.
func (u *UI) submitUnsubscribe(ctx context.Context, s slackapp.Submission) slackapp.SubmissionReply {
	m, err := readSubMetadata(s.PrivateMetadata)
	if err != nil || m.Repository <= 0 {
		u.log.Warn("could not read an unsubscribe view's state", "chat_user", s.User.ID, "err", err)
		return slackapp.SubmissionReply{}
	}
	if _, err := u.subs.Decline(ctx, s.User, m.Repository); err != nil {
		u.log.Error("could not unsubscribe", "chat_user", s.User.ID, "repository", m.Repository, "err", err)
		return slackapp.SubmissionReply{}
	}
	u.log.Info("unsubscribed", "chat_user", s.User.ID, "repository", m.Repository)
	answerCtx, cancel := context.WithTimeout(ctx, answerLimit)
	defer cancel()
	u.publishHome(answerCtx, s.User)
	return slackapp.SubmissionReply{}
}
