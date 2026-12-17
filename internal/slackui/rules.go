package slackui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/rules"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// The callback IDs of the rule list, the rule form, the view that says to
// link first and the view that says to invite Pull Cue first.
const (
	callbackList    = "rule_list"
	callbackForm    = "rule_form"
	callbackConnect = "rule_connect"
	callbackInvite  = "rule_invite"
)

// The action IDs of the rule list's buttons. Edit carries the rule's number
// as its value, and Delete the number and the version the list shows, as
// <number>:<version>.
const (
	actionAdd    = "rules_add"
	actionEdit   = "rules_edit"
	actionDelete = "rules_delete"
)

// answerLimit is how long the answer to a submitted form may take. Slack
// waits 3 seconds for it, and saving a rule takes up to rules.SaveLimit of
// that.
const answerLimit = 2800 * time.Millisecond

// maxListed is how many rules the list shows. Each takes two blocks, and a
// view may hold 100.
const maxListed = 45

// modeNames are the follow-up modes as the form and the list name them.
var modeNames = map[records.Mode]string{
	records.ModeNone:          "Do nothing",
	records.ModeMessage:       "Post a new message",
	records.ModeThread:        "Reply in thread",
	records.ModeThreadChannel: "Reply in thread, also in channel",
	records.ModeEmoji:         "Add a reaction",
}

// metadata is what a list or a form carries in its private metadata, so
// that nothing about it is kept in memory between requests.
type metadata struct {
	// Channel is the channel the rules post to.
	Channel string `json:"channel"`
	// List is the view ID of the list a form was pushed onto, if it was.
	List string `json:"list,omitempty"`
	// Rule and Version are the rule a form changes and the version of it that
	// was read. Rule is 0 for a new rule.
	Rule    int             `json:"rule,omitempty"`
	Version records.Version `json:"version,omitempty"`
}

func (m metadata) encode() string {
	b, err := json.Marshal(m)
	if err != nil {
		panic(err) // A struct of strings and an int always encodes.
	}
	return string(b)
}

// readMetadata reads a view's private metadata. Every list and form has a
// channel.
func readMetadata(s string) (metadata, error) {
	var m metadata
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return metadata{}, errors.New("the view's private metadata is not a rule view's")
	}
	if m.Channel == "" {
		return metadata{}, errors.New("the view's private metadata names no channel")
	}
	return m, nil
}

// RuleList is what the rule list shows.
type RuleList struct {
	Channel chat.Channel
	// Rules are the channel's rules, in the order they were added.
	Rules []records.Rule
	// Notice is shown at the top, such as why a delete was refused.
	Notice string
	// NotInChannel says, above the notice, that Pull Cue is not in the
	// channel and how to invite it.
	NotInChannel bool
}

// notInChannel says that Pull Cue is not in the channel and how to invite it,
// followed by then, which finishes the sentence.
func notInChannel(then string) string {
	return "Pull Cue is not in this channel, so the rules here cannot post. To invite it, run /invite @" +
		slackapp.CurrentSpec().BotName + " in the channel" + then
}

// ListView builds the rule list: the channel's rules, each with an Edit and
// a Delete button, and an Add button.
func ListView(l RuleList) slack.ModalViewRequest {
	var blocks []slack.Block
	if l.NotInChannel {
		blocks = append(blocks, section("not_in_channel",
			notInChannel(". Until then, rules here can be deleted, but not added or changed.")))
	}
	if l.Notice != "" {
		blocks = append(blocks, section("notice", limit(l.Notice, 3000)))
	}
	channel := "<#" + l.Channel.ID + ">"
	if len(l.Rules) == 0 {
		blocks = append(blocks, mrkdwnSection("No rules post to "+channel+" yet. Add one to have Pull Cue post pull requests here."))
	} else {
		blocks = append(blocks, mrkdwnSection("These rules post pull requests to "+channel+
			". When several match a pull request, it is posted once, and the first of them decides what follows."))
	}
	shown := l.Rules
	if len(shown) > maxListed {
		shown = shown[:maxListed]
	}
	for _, r := range shown {
		n := strconv.Itoa(r.Number)
		edit := slack.NewButtonBlockElement(actionEdit, n, plain("Edit"))
		del := slack.NewButtonBlockElement(actionDelete, n+":"+string(r.Version), plain("Delete")).
			WithStyle(slack.StyleDanger).
			WithConfirm(slack.NewConfirmationBlockObject(
				plain("Delete this rule?"),
				plain("Pull Cue will stop posting the pull requests this rule matches in this channel."),
				plain("Delete"),
				plain("Cancel"),
			).WithStyle(slack.StyleDanger))
		blocks = append(blocks,
			section("", limit(describe(r), 3000)),
			slack.NewActionBlock("rule_"+n, edit, del),
		)
	}
	if len(shown) < len(l.Rules) {
		blocks = append(blocks, slack.NewContextBlock("more", plain(fmt.Sprintf(
			"This channel has %d rules, and the list shows the first %d. Delete a rule to see more.",
			len(l.Rules), len(shown)))))
	}
	blocks = append(blocks,
		slack.NewDividerBlock(),
		slack.NewActionBlock("add", slack.NewButtonBlockElement(actionAdd, "", plain("Add a rule")).WithStyle(slack.StylePrimary)),
	)
	return slack.ModalViewRequest{
		Type:            slack.VTModal,
		Title:           plain("Channel rules"),
		Close:           plain("Close"),
		CallbackID:      callbackList,
		PrivateMetadata: metadata{Channel: l.Channel.ID}.encode(),
		Blocks:          slack.Blocks{BlockSet: blocks},
	}
}

// describe is a rule as the list shows it, by the names it was saved with.
// The rule's number is not shown: it is only how the rule is stored.
func describe(r records.Rule) string {
	repos := make([]string, len(r.Repositories))
	for i, repo := range r.Repositories {
		repos[i] = repo.Name
	}
	label := "Repositories: "
	if len(repos) == 1 {
		label = "Repository: "
	}
	lines := []string{label + strings.Join(repos, ", ")}
	if r.Team != nil {
		lines = append(lines, "Team requested: "+r.Team.Name)
	}
	if len(r.RequireLabels) > 0 {
		lines = append(lines, "Must have labels: "+strings.Join(r.RequireLabels, ", "))
	}
	if len(r.ExcludeLabels) > 0 {
		lines = append(lines, "Skip if labelled: "+strings.Join(r.ExcludeLabels, ", "))
	}
	lines = append(lines, fmt.Sprintf("When approved: %s. When merged: %s. When closed: %s.",
		modeName(r.OnApproval), modeName(r.OnMerge), modeName(r.OnClose)))
	return strings.Join(lines, "\n")
}

// modeName names a mode as the form does. An empty mode is none.
func modeName(m records.Mode) string {
	if n, ok := modeNames[m]; ok {
		return n
	}
	return modeNames[records.ModeNone]
}

// RuleForm is what the rule form is drawn from.
type RuleForm struct {
	// Edit holds the channel, and for a change the rule's number, version
	// and values as rules.EditOf gives them. Number 0 is a new rule.
	Edit rules.Edit
	// ListView is the view ID of the list the form is pushed onto, or empty
	// for a form opened by the command.
	ListView string
}

// FormView builds the rule form: a text input for the repositories, the team
// and each label field, and a select for each follow-up. Each input's block
// ID is the rules.Field it holds, so a refusal's fields name the inputs.
func FormView(f RuleForm) slack.ModalViewRequest {
	e := f.Edit
	title := "Add a rule"
	if e.Number != 0 {
		title = "Edit rule"
	}
	blocks := []slack.Block{
		mrkdwnSection("Pull Cue posts each pull request that matches this rule in <#" + e.Channel.ID +
			"> once, and then follows it up as you choose below."),
		textInput(rules.FieldRepositories, "Repositories", "acme/api, acme/web",
			"One or more, written owner/name and separated by commas. You must be able to read each on GitHub.",
			e.Repositories, false),
		textInput(rules.FieldTeam, "Team", "acme/payments",
			"A GitHub team, written org/team-slug. The rule matches pull requests that request its review. "+
				"Leave it empty to match every pull request.",
			e.Team, true),
		textInput(rules.FieldRequireLabels, "Must have labels", "frontend",
			"Labels that must all be on the pull request, separated by commas.", e.RequireLabels, true),
		textInput(rules.FieldExcludeLabels, "Skip if labelled", "wip",
			"If any of these labels is on the pull request, the rule does not match it.", e.ExcludeLabels, true),
		modeSelect(rules.FieldOnApproval, "When approved", e.OnApproval),
		modeSelect(rules.FieldOnMerge, "When merged", e.OnMerge),
		modeSelect(rules.FieldOnClose, "When closed", e.OnClose),
	}
	return slack.ModalViewRequest{
		Type:   slack.VTModal,
		Title:  plain(title),
		Submit: plain("Save"),
		Close:  plain("Cancel"),
		PrivateMetadata: metadata{
			Channel: e.Channel.ID,
			List:    f.ListView,
			Rule:    e.Number,
			Version: e.Version,
		}.encode(),
		CallbackID: callbackForm,
		Blocks:     slack.Blocks{BlockSet: blocks},
	}
}

// textInput is a one-line text input whose block and action IDs are the
// field's name.
func textInput(f rules.Field, label, placeholder, hint, value string, optional bool) *slack.InputBlock {
	el := slack.NewPlainTextInputBlockElement(plain(placeholder), string(f))
	if value != "" {
		el = el.WithInitialValue(value)
	}
	return slack.NewInputBlock(string(f), plain(label), plain(hint), el).WithOptional(optional)
}

// modeSelect is a select of the follow-up modes, with the given one chosen.
func modeSelect(f rules.Field, label string, chosen records.Mode) *slack.InputBlock {
	opts := make([]*slack.OptionBlockObject, len(records.Modes))
	el := slack.NewOptionsSelectBlockElement(slack.OptTypeStatic, plain("Choose"), string(f))
	for i, m := range records.Modes {
		opts[i] = slack.NewOptionBlockObject(string(m), plain(modeNames[m]), nil)
		if m == chosen || (chosen == "" && m == records.ModeNone) {
			el.InitialOption = opts[i]
		}
	}
	el.Options = opts
	return slack.NewInputBlock(string(f), plain(label), nil, el)
}

// ConnectView is pushed in place of the form for a user with no link.
func ConnectView(command string) slack.ModalViewRequest {
	return slack.ModalViewRequest{
		Type:       slack.VTModal,
		Title:      plain("Link GitHub first"),
		Close:      plain("Close"),
		CallbackID: callbackConnect,
		Blocks: slack.Blocks{BlockSet: []slack.Block{
			section("", "To add, change or delete a rule, link your GitHub account first. "+
				"Pull Cue needs it to check that you can read the rule's repositories."),
			section("", "Run "+command+" connect, then open the list again."),
		}},
	}
}

// InviteView is pushed in place of the form in a channel Pull Cue is not in.
func InviteView() slack.ModalViewRequest {
	return slack.ModalViewRequest{
		Type:       slack.VTModal,
		Title:      plain("Invite Pull Cue first"),
		Close:      plain("Close"),
		CallbackID: callbackInvite,
		Blocks: slack.Blocks{BlockSet: []slack.Block{
			section("", notInChannel(", then open the list again.")),
		}},
	}
}

// ReadForm turns a submitted form's values, by block ID, into a rules.Edit.
// The channel, number and version come from the form's private metadata,
// not from here. The service checks and tidies the values.
func ReadForm(values map[string]string) rules.Edit {
	v := func(f rules.Field) string { return strings.TrimSpace(values[string(f)]) }
	return rules.Edit{
		Repositories:  v(rules.FieldRepositories),
		Team:          v(rules.FieldTeam),
		RequireLabels: v(rules.FieldRequireLabels),
		ExcludeLabels: v(rules.FieldExcludeLabels),
		OnApproval:    records.Mode(v(rules.FieldOnApproval)),
		OnMerge:       records.Mode(v(rules.FieldOnMerge)),
		OnClose:       records.Mode(v(rules.FieldOnClose)),
	}
}

// mrkdwnSection is a section block of Slack's markup. Only text Pull Cue
// writes goes in one, since nothing in it is escaped.
func mrkdwnSection(text string) *slack.SectionBlock {
	return slack.NewSectionBlock(slack.NewTextBlockObject(slack.MarkdownType, text, false, false), nil, nil)
}

// limit cuts s to at most n characters.
func limit(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// listRules opens the channel's rule list, or replies why it cannot. In a
// channel Pull Cue is not in, the list says so at the top, and still lets
// rules left there be deleted.
func (u *UI) listRules(ctx context.Context, c slackapp.Command) chat.Message {
	if c.Direct {
		return text("Run " + u.command + " list in a channel to see the rules that post there.")
	}
	list, err := u.rules.List(ctx, c.Channel)
	if err != nil {
		u.log.Error("could not read a channel's rules", "channel", c.Channel.ID, "err", err)
		return failed()
	}
	view := ListView(RuleList{Channel: c.Channel, Rules: list, NotInChannel: !u.rules.CanPost(ctx, c.Channel)})
	if err := u.views.OpenView(ctx, c.Trigger, view); err != nil {
		u.log.Error("could not open the rule list", "chat_user", c.User.ID, "err", err)
		return failed()
	}
	return chat.Message{}
}

// addRule opens the form for a new rule in the channel, or replies why it
// cannot, as in a channel Pull Cue is not in.
func (u *UI) addRule(ctx context.Context, c slackapp.Command) chat.Message {
	if c.Direct {
		return text("Run " + u.command + " add in the channel the rule should post to.")
	}
	links, err := u.db.LinksFor(ctx, c.User)
	if err != nil {
		u.log.Error("could not read a chat user's links", "chat_user", c.User.ID, "err", err)
		return failed()
	}
	if len(links) == 0 {
		return text("To add a rule, link your GitHub account first: run " + u.command + " connect. " +
			"Pull Cue needs it to check that you can read the rule's repositories.")
	}
	if !u.rules.CanPost(ctx, c.Channel) {
		return text(notInChannel(", then run " + u.command + " add again."))
	}
	if err := u.views.OpenView(ctx, c.Trigger, FormView(RuleForm{Edit: rules.Edit{Channel: c.Channel}})); err != nil {
		u.log.Error("could not open the rule form", "chat_user", c.User.ID, "err", err)
		return failed()
	}
	return chat.Message{}
}

// ruleAction handles the rule list's buttons. Add and Edit push the form, or
// for a user with no link the view that says to link first, or in a channel
// Pull Cue is not in the view that says to invite it. Delete has been
// confirmed in Slack's dialog; it deletes the rule and redraws the list.
func (u *UI) ruleAction(ctx context.Context, a slackapp.Action) {
	m, err := readMetadata(a.PrivateMetadata)
	if err != nil {
		u.log.Warn("could not read a rule list's state", "chat_user", a.User.ID, "err", err)
		return
	}
	channel := chat.Channel{ID: m.Channel}
	number := 0
	value, version, _ := strings.Cut(a.Value, ":")
	if a.ActionID != actionAdd {
		if number, err = strconv.Atoi(value); err != nil || number <= 0 {
			u.log.Warn("a rule list button names no rule", "chat_user", a.User.ID, "action", a.ActionID)
			return
		}
	}

	if a.ActionID == actionDelete {
		u.deleteRule(ctx, a, channel, number, records.Version(version))
		return
	}

	links, err := u.db.LinksFor(ctx, a.User)
	if err != nil {
		u.log.Error("could not read a chat user's links", "chat_user", a.User.ID, "err", err)
		return
	}
	var view slack.ModalViewRequest
	switch {
	case len(links) == 0:
		view = ConnectView(u.command)
	case a.ActionID == actionAdd:
		view = FormView(RuleForm{Edit: rules.Edit{Channel: channel}, ListView: a.ViewID})
	default:
		r, found, err := u.db.Rule(ctx, number)
		if err != nil {
			u.log.Error("could not read a rule", "rule", number, "err", err)
			return
		}
		if !found {
			u.redrawList(ctx, a, channel, "That rule has been deleted since you opened the list.")
			return
		}
		view = FormView(RuleForm{Edit: rules.EditOf(r), ListView: a.ViewID})
	}
	if view.CallbackID == callbackForm && !u.rules.CanPost(ctx, channel) {
		view = InviteView()
	}
	if err := u.views.PushView(ctx, a.Trigger, view); err != nil {
		u.log.Error("could not open the rule form", "chat_user", a.User.ID, "err", err)
	}
}

// deleteRule deletes a rule the list shows, if it is still the version the
// list showed, and redraws the list. A refusal is shown at the top of the
// list.
func (u *UI) deleteRule(ctx context.Context, a slackapp.Action, channel chat.Channel, number int, version records.Version) {
	notice := ""
	r, found, err := u.db.Rule(ctx, number)
	switch {
	case err != nil:
		u.log.Error("could not read a rule", "rule", number, "err", err)
		notice = "Something went wrong. Try again in a minute."
	case found && r.Version != version:
		// The rule was changed since the list was drawn: delete only what
		// the user saw.
		notice = "That rule was changed since you opened the list, so it was not deleted. " +
			"The list now shows it as it is."
	case found:
		err := u.rules.Delete(ctx, a.User, number)
		var refusal *rules.Refusal
		switch {
		case errors.As(err, &refusal):
			u.log.Info("rule delete refused", "rule", number, "chat_user", a.User.ID, "reason", refusal.Reason)
			notice = u.refusalText(refusal)
		case err != nil:
			u.log.Error("could not delete a rule", "rule", number, "chat_user", a.User.ID, "err", err)
			notice = "Something went wrong. Try again in a minute."
		default:
			u.log.Info("rule deleted", "rule", number, "channel", channel.ID, "chat_user", a.User.ID)
		}
	}
	u.redrawList(ctx, a, channel, notice)
}

// redrawList draws the channel's list again in the view the action came
// from, with a notice at the top if there is one. Above the notice it says
// if Pull Cue is not in the channel.
func (u *UI) redrawList(ctx context.Context, a slackapp.Action, channel chat.Channel, notice string) {
	list, err := u.rules.List(ctx, channel)
	if err != nil {
		u.log.Error("could not read a channel's rules", "channel", channel.ID, "err", err)
		return
	}
	view := ListView(RuleList{Channel: channel, Rules: list, Notice: notice, NotInChannel: !u.rules.CanPost(ctx, channel)})
	if err := u.views.UpdateView(ctx, a.ViewID, view); err != nil {
		u.log.Error("could not redraw the rule list", "chat_user", a.User.ID, "err", err)
	}
}

// submitRule saves a submitted rule form. A refusal goes back as messages
// beside the fields at fault. After a save the user sees the list: a form
// pushed onto the list closes once the list beneath it has been redrawn, and
// a form opened by the command is replaced by the list.
func (u *UI) submitRule(ctx context.Context, s slackapp.Submission) slackapp.SubmissionReply {
	answerCtx, cancel := context.WithTimeout(ctx, answerLimit)
	defer cancel()
	m, err := readMetadata(s.PrivateMetadata)
	if err != nil {
		u.log.Warn("could not read a rule form's state", "chat_user", s.User.ID, "err", err)
		return fieldError("Something went wrong. Close the form and open it again.")
	}
	e := ReadForm(s.Values)
	e.Channel = chat.Channel{ID: m.Channel}
	e.Number, e.Version = m.Rule, m.Version
	var saved records.Rule
	if e.Number == 0 {
		saved, err = u.rules.Add(ctx, s.User, e)
	} else {
		saved, err = u.rules.Change(ctx, s.User, e)
	}
	var refusal *rules.Refusal
	switch {
	case errors.As(err, &refusal):
		u.log.Info("rule refused", "rule", e.Number, "channel", m.Channel, "chat_user", s.User.ID, "reason", refusal.Reason)
		return slackapp.SubmissionReply{Errors: u.fieldErrors(refusal)}
	case err != nil:
		u.log.Error("could not save a rule", "rule", e.Number, "channel", m.Channel, "chat_user", s.User.ID, "err", err)
		return fieldError("Something went wrong. Try again in a minute.")
	}
	u.log.Info("rule saved", "rule", saved.Number, "channel", saved.Channel.ID, "chat_user", s.User.ID)

	channel := saved.Channel
	list, err := u.rules.List(ctx, channel)
	if err != nil {
		u.log.Error("could not read a channel's rules", "channel", channel.ID, "err", err)
		return slackapp.SubmissionReply{}
	}
	view := ListView(RuleList{Channel: channel, Rules: list})
	if m.List == "" {
		return slackapp.SubmissionReply{View: &view}
	}
	// If the list beneath cannot be redrawn in time, the form is replaced by
	// the list instead, so that the user still sees the rule saved and does
	// not save it again.
	if err := u.views.UpdateView(answerCtx, m.List, view); err != nil {
		u.log.Error("could not redraw the rule list", "chat_user", s.User.ID, "err", err)
		return slackapp.SubmissionReply{View: &view}
	}
	return slackapp.SubmissionReply{}
}

// fieldError is one message, shown beside the repositories.
func fieldError(msg string) slackapp.SubmissionReply {
	return slackapp.SubmissionReply{Errors: map[string]string{string(rules.FieldRepositories): msg}}
}

// fieldErrors turns a refusal into messages by the form's block IDs. A
// message about the rule as a whole is shown beside the repositories, first.
func (u *UI) fieldErrors(r *rules.Refusal) map[string]string {
	out := map[string]string{}
	for f, msg := range r.Fields {
		if f != rules.FieldNone {
			out[string(f)] = msg
		}
	}
	if _, ok := r.Fields[rules.FieldNone]; ok {
		whole := u.refusalText(r)
		if msg, ok := out[string(rules.FieldRepositories)]; ok {
			whole += " " + msg
		}
		out[string(rules.FieldRepositories)] = whole
	}
	return out
}

// refusalText is a refusal's message about the rule as a whole. Not being
// linked gets a message that names the command to run.
func (u *UI) refusalText(r *rules.Refusal) string {
	if r.Reason == rules.ReasonNotLinked {
		return "Link your GitHub account first: run " + u.command + " connect, then try again. " +
			"Pull Cue needs it to check that you can read the rule's repositories."
	}
	if msg, ok := r.Fields[rules.FieldNone]; ok {
		return msg
	}
	// A refusal with no message about the rule as a whole, as a delete never
	// gives: show the first field's.
	for _, f := range rules.Fields {
		if msg, ok := r.Fields[f]; ok {
			return msg
		}
	}
	return "The rule was refused."
}
