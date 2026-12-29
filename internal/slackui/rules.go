// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/rules"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// The callback IDs of the rule list, the rule form, the view that asks to
// confirm a delete, the view that says to link first and the one that says
// PullCue is installed nowhere.
const (
	callbackList    = "rule_list"
	callbackForm    = "rule_form"
	callbackDelete  = "rule_delete"
	callbackConnect = "rule_connect"
	callbackNoOrgs  = "rule_no_orgs"
)

// The action IDs of the rule list's Add button and of each rule's menu.
const (
	actionAdd  = "rules_add"
	actionRule = "rules_menu"
)

// The values of a rule's menu options start with what the option does. Edit
// goes on with the rule's number, edit:<number>, and Delete with the number
// and the version the list shows, delete:<number>:<version>.
const (
	menuEdit   = "edit"
	menuDelete = "delete"
)

// maxListed is how many rules the list shows. Each takes three blocks, a
// divider and two sections, and a view may hold 100.
const maxListed = 30

// maxRepositories and maxLabels are the most characters that a rule's repositories,
// and its labels of each kind, may take in its section, which may hold 3,000.
const (
	maxRepositories = 1200
	maxLabels       = 500
)

// maxOrgs is how many organisations the form's select lists, which is as
// many options as Slack allows in one.
const maxOrgs = 100

// modeNames are the follow-up modes as the form and the list name them.
var modeNames = map[records.Mode]string{
	records.ModeNone:          "Do nothing",
	records.ModeMessage:       "Post a new message",
	records.ModeThread:        "Reply in thread",
	records.ModeThreadChannel: "Reply in thread, also in channel",
	records.ModeEmoji:         "Add a reaction",
}

// cardNames are the card styles as the form and the list name them.
var cardNames = map[records.CardStyle]string{
	records.CardLarge:      "Large card",
	records.CardMedium:     "Medium card",
	records.CardMediumFlat: "Medium Flat",
	records.CardSmall:      "Small card",
}

// happenings are the things that can happen to a pull request, as the list and
// the form name them, by the field that says what PullCue does then.
var happenings = map[rules.Field]string{
	rules.FieldCard:       "👀 Needs a review",
	rules.FieldOnApproval: "✅ Approved",
	rules.FieldOnReReview: "🔄 Another review required",
	rules.FieldOnMerge:    "🎉 Merged",
	rules.FieldOnClose:    "❌ Closed",
}

// metadata is what the help, a list or a form carries in its private metadata, so
// that nothing about it is kept in memory between requests.
type metadata struct {
	// Channel is the channel the rules post to, or for the help the one where the
	// command was run.
	Channel string `json:"channel"`
	// Direct is true for help that was opened in a direct message.
	Direct bool `json:"direct,omitempty"`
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

// readMetadata reads a view's private metadata. The help, every list and every
// form has a channel.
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
	// GitHubWeb is the GitHub site the names link to, with no trailing
	// slash. Empty, the names are not links.
	GitHubWeb string
	Channel   chat.Channel
	// Rules are the channel's rules, in the order they were added.
	Rules []records.Rule
	// Notice is shown at the top, such as why a delete was refused.
	Notice string
}

// ListView builds the rule list: the channel's rules, each with a menu to
// edit or delete it, and an Add button, or why there is none in a channel that
// has as many as it can.
func ListView(l RuleList) slack.ModalViewRequest {
	var blocks []slack.Block
	if l.Notice != "" {
		blocks = append(blocks, errorAlert("notice", l.Notice)...)
	}
	channel := "<#" + l.Channel.ID + ">"
	if len(l.Rules) == 0 {
		blocks = append(blocks, mrkdwnSection(channel+" has no notifications yet. Add one to have PullCue post pull requests here."))
	} else {
		blocks = append(blocks, mrkdwnSection("These notifications are set up in "+channel+
			". If a pull request fits more than one, it is posted once, and the first one in this list decides what follows."))
	}
	shown := l.Rules
	if len(shown) > maxListed {
		shown = shown[:maxListed]
	}
	for _, r := range shown {
		n := strconv.Itoa(r.Number)
		menu := slack.NewOverflowBlockElement(actionRule,
			slack.NewOptionBlockObject(menuEdit+":"+n, plain("Edit"), nil),
			slack.NewOptionBlockObject(menuDelete+":"+n+":"+string(r.Version), plain("Delete"), nil),
		)
		blocks = append(blocks, slack.NewDividerBlock())
		blocks = append(blocks, ruleBlocks(r, l.GitHubWeb, "rule_"+n, menu)...)
	}
	if len(shown) < len(l.Rules) {
		blocks = append(blocks, slack.NewContextBlock("more", plain(fmt.Sprintf(
			"This channel has %d notifications set up, and the list shows the first %d. Delete one to see more.",
			len(l.Rules), len(shown)))))
	}
	blocks = append(blocks, slack.NewDividerBlock())
	if n := len(l.Rules); n >= rules.Limit {
		blocks = append(blocks, section("full", rules.LimitMessage(n)))
	} else {
		blocks = append(blocks,
			slack.NewActionBlock("add", slack.NewButtonBlockElement(actionAdd, "", plain("Add a new notification"))))
	}
	return slack.ModalViewRequest{
		Type:  slack.VTModal,
		Title: plain("Channel notifications"),
		// Slack draws only a submit button in green, so the close button is that.
		Submit:          plain("Close"),
		CallbackID:      callbackList,
		PrivateMetadata: metadata{Channel: l.Channel.ID}.encode(),
		Blocks:          slack.Blocks{BlockSet: blocks},
	}
}

// DeleteView asks to confirm the delete of a rule the list shows, and shows
// the rule, its names linked to githubWeb as in the list. list is the view
// ID of the list it is pushed onto.
func DeleteView(r records.Rule, list, githubWeb string) slack.ModalViewRequest {
	blocks := []slack.Block{mrkdwnSection("PullCue will stop posting the pull requests that this notification covers in <#" + r.Channel.ID + ">.")}
	blocks = append(blocks, ruleBlocks(r, githubWeb, "", nil)...)
	return slack.ModalViewRequest{
		Type:            slack.VTModal,
		Title:           plain("Delete notification"),
		Submit:          plain("Delete"),
		Close:           plain("Cancel"),
		CallbackID:      callbackDelete,
		PrivateMetadata: metadata{Channel: r.Channel.ID, List: list, Rule: r.Number, Version: r.Version}.encode(),
		Blocks:          slack.Blocks{BlockSet: blocks},
	}
}

// ruleBlocks shows a rule by the names it was saved with: a section for what it
// matches, with the accessory if there is one, and a section for what PullCue
// does when something happens to a pull request. The repositories and team link to their pages on
// web, the GitHub site, unless it is empty. The rule's number is not shown: it is
// only how the rule is stored.
func ruleBlocks(r records.Rule, web, blockID string, accessory slack.BlockElement) []slack.Block {
	repos := make([]string, len(r.Repositories))
	for i, repo := range r.Repositories {
		repos[i] = bold(link(web, repo.Name, repo.Name))
	}
	lines := []string{names(repos, "and", maxRepositories)}
	if t := r.Team; t != nil {
		org, slug, _ := strings.Cut(t.Name, "/")
		lines = append(lines, "Team requested: "+link(web, "orgs/"+org+"/teams/"+slug, rules.NameIn(rules.EditOf(r).Org, t.Name)))
	}
	if n := len(r.RequireLabels); n > 0 {
		label := "Must have the labels: "
		if n == 1 {
			label = "Must have the label: "
		}
		lines = append(lines, label+names(escapeAll(r.RequireLabels), "and", maxLabels))
	}
	if len(r.ExcludeLabels) > 0 {
		lines = append(lines, "Skip if labelled: "+names(escapeAll(r.ExcludeLabels), "or", maxLabels))
	}
	var acc *slack.Accessory
	if accessory != nil {
		acc = slack.NewAccessory(accessory)
	}
	matches := slack.NewTextBlockObject(slack.MarkdownType, strings.Join(lines, "\n"), false, false)
	return []slack.Block{
		slack.NewSectionBlock(matches, nil, acc, slack.SectionBlockOptionBlockID(blockID)),
		ruleActions(r),
	}
}

// ruleActions has a row for each thing that can happen to a pull request, with what
// PullCue does then beside it. Slack lays fields out in two columns.
func ruleActions(r records.Rule) *slack.SectionBlock {
	posts := cardName(r.Card)
	if who := pingMarkup(r.Ping); who != "" {
		posts += ", pings " + who
	}
	var fields []*slack.TextBlockObject
	for _, row := range []struct {
		happens rules.Field
		does    string
	}{
		{rules.FieldCard, posts},
		{rules.FieldOnApproval, modeName(r.OnApproval)},
		{rules.FieldOnReReview, modeName(r.OnReReview)},
		{rules.FieldOnMerge, modeName(r.OnMerge)},
		{rules.FieldOnClose, modeName(r.OnClose)},
	} {
		for _, text := range []string{bold(happenings[row.happens]), row.does} {
			fields = append(fields, slack.NewTextBlockObject(slack.MarkdownType, text, false, false))
		}
	}
	return slack.NewSectionBlock(nil, fields, nil)
}

// pingMarkup mentions p in Slack's markup, as a view shows it, which notifies
// nobody. It is empty if p is nobody.
func pingMarkup(p records.Ping) string {
	switch {
	case p.Group != chat.Group{}:
		return "<!subteam^" + mrkdwnEscaper.Replace(p.Group.ID) + ">"
	case p.User != chat.User{}:
		return "<@" + mrkdwnEscaper.Replace(p.User.ID) + ">"
	}
	return ""
}

// names lists values that are in Slack's markup, with word before the last. Those
// that do not fit in max characters are left out, whole, and an ellipsis says so.
func names(values []string, word string, max int) string {
	last := len(values) - 1
	text := values[last]
	if last > 0 {
		text = strings.Join(values[:last], ", ") + " " + word + " " + text
	}
	if len([]rune(text)) <= max {
		return text
	}
	text = ""
	for _, v := range values {
		if len([]rune(text+v+", …")) > max {
			break
		}
		text += v + ", "
	}
	return text + "…"
}

// bold is a label in bold, in Slack's markup.
func bold(label string) string { return "*" + label + "*" }

// link is Slack's markup for text, escaped, linking to path on web. Empty
// web gives the text alone.
func link(web, path, text string) string {
	if web == "" {
		return mrkdwnEscaper.Replace(text)
	}
	parts := strings.Split(path, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return "<" + mrkdwnEscaper.Replace(web+"/"+strings.Join(parts, "/")) + "|" + mrkdwnEscaper.Replace(text) + ">"
}

// escapeAll escapes each of names for Slack's markup.
func escapeAll(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = mrkdwnEscaper.Replace(n)
	}
	return out
}

// mrkdwnEscaper escapes the three characters Slack's markup gives meaning to
// in text that is not PullCue's own.
var mrkdwnEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// modeName names a mode as the form does. An empty mode is none.
func modeName(m records.Mode) string {
	if n, ok := modeNames[m]; ok {
		return n
	}
	return modeNames[records.ModeNone]
}

// cardName names a card style. An empty style is the default.
func cardName(c records.CardStyle) string {
	if n, ok := cardNames[c]; ok {
		return n
	}
	return cardNames[records.DefaultCardStyle]
}

// RuleForm is what the rule form is drawn from.
type RuleForm struct {
	// Edit holds the channel, and for a change the rule's number, version
	// and values as rules.EditOf gives them. Number 0 is a new rule.
	Edit rules.Edit
	// ListView is the view ID of the list the form is pushed onto, or empty
	// for a form opened by the command.
	ListView string
	// Organizations are those a rule can name, as rules.Service lists them.
	Organizations []string
	// Groups is the menu of user groups.
	Groups GroupMenu
	// Notice is shown at the top of a form that was not saved, and Messages say
	// under each field what is wrong with it. One for rules.FieldNone goes under
	// the notice.
	Notice   string
	Messages map[rules.Field]string
}

// FormView builds the rule form. Who is pinged, and what PullCue does when something
// happens to a pull request, are rows with a menu at the right. What is typed, which
// is the repositories, the team and the labels, is an input the width of the form,
// because Slack has no other place for one, and so is the organisation, to go with
// them. The block ID of each input and row is the rules.Field it holds, so a
// refusal's fields name them.
func FormView(f RuleForm) slack.ModalViewRequest {
	e := f.Edit
	blocks := slices.Concat([]slack.Block{
		mrkdwnSection("Choose which pull requests PullCue posts in <#" + e.Channel.ID +
			">. It posts each one once, and then follows it up as you choose below."),
		orgSelect(e.Org, f.Organizations),
		textInput(rules.FieldRepositories, "Repositories", "api, web",
			"One or more repositories in the organisation, separated by commas. You must be able to read each on GitHub.",
			e.Repositories, false),
		textInput(rules.FieldTeam, "Team", "payments",
			"A team in the organisation, by its slug. Only pull requests that request its review are posted. "+
				"Leave it empty to post every pull request.",
			e.Team, true),
		// Slack itself adds "(optional)" to the label of each optional input, but
		// not to a row.
		slack.NewDividerBlock(),
		header("Labels"),
		textInput(rules.FieldRequireLabels, "Must have labels", "frontend",
			"Labels that must all be on the pull request, separated by commas.", e.RequireLabels, true),
		textInput(rules.FieldExcludeLabels, "Skip if labelled", "wip",
			"A pull request with any of these labels is not posted. "+
				"PullCue posts a new pull request after a minute, so that a workflow has time to add its labels.", e.ExcludeLabels, true),
		slack.NewDividerBlock(),
		header("Ping (optional)"),
	}, pingRows(e.Ping, f.Groups), []slack.Block{
		slack.NewDividerBlock(),
		header("Actions"),
		cardRow("PullCue posts it when it is ready for review. A larger card shows more of its description.", e.Card),
		modeRow(rules.FieldOnApproval, "The team approved it. With no team, it has every review it needs.", e.OnApproval),
		modeRow(rules.FieldOnReReview, "The team's approval was dismissed, for example by a new push.", e.OnReReview),
		modeRow(rules.FieldOnMerge, "", e.OnMerge),
		modeRow(rules.FieldOnClose, "", e.OnClose),
	})
	return slack.ModalViewRequest{
		Type:   slack.VTModal,
		Title:  plain(formTitle(e.Number)),
		Submit: plain("Save"),
		Close:  plain("Cancel"),
		PrivateMetadata: metadata{
			Channel: e.Channel.ID,
			List:    f.ListView,
			Rule:    e.Number,
			Version: e.Version,
		}.encode(),
		CallbackID: callbackForm,
		Blocks:     slack.Blocks{BlockSet: f.withMessages(blocks)},
	}
}

// formTitle is the title of the form for a rule, or for a new one with number 0.
func formTitle(number int) string {
	if number == 0 {
		return "Add a notification"
	}
	return "Edit notification"
}

// withMessages adds the form's notice and messages to its blocks. The notice names
// the fields that have a message, because it may be further down than the view
// shows.
func (f RuleForm) withMessages(blocks []slack.Block) []slack.Block {
	var out []slack.Block
	if f.Notice != "" {
		out = append(out, errorAlert("notice", f.Notice+f.whereMessagesAre(blocks))...)
	}
	if msg := f.Messages[rules.FieldNone]; msg != "" {
		out = append(out, errorAlert("whole", msg)...)
	}
	for _, b := range blocks {
		out = append(out, b)
		if field, _ := fieldIn(b); field != rules.FieldNone && f.Messages[field] != "" {
			out = append(out, errorAlert("", f.Messages[field])...)
		}
	}
	return out
}

// fieldIn is the field that a block of the form holds, with its label, or FieldNone
// if it holds none.
func fieldIn(b slack.Block) (rules.Field, string) {
	switch b := b.(type) {
	case *slack.InputBlock:
		return rules.Field(b.BlockID), b.Label.Text
	case *slack.SectionBlock:
		if b.Accessory != nil {
			label, _, _ := strings.Cut(b.Text.Text, "\n")
			return rules.Field(b.BlockID), strings.Trim(label, "*")
		}
	}
	return rules.FieldNone, ""
}

// whereMessagesAre ends the notice with the labels of the fields that have a
// message, or is empty if none has.
func (f RuleForm) whereMessagesAre(blocks []slack.Block) string {
	var labels []string
	for _, b := range blocks {
		if field, label := fieldIn(b); field != rules.FieldNone && f.Messages[field] != "" {
			labels = append(labels, `"`+label+`"`)
		}
	}
	switch n := len(labels); n {
	case 0:
		return ""
	case 1:
		return " See the message under " + labels[0] + "."
	default:
		return " See the messages under " + strings.Join(labels[:n-1], ", ") + " and " + labels[n-1] + "."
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

// orgSelect is a select of the organisations, with the given one chosen, or
// the only one if there is one. A chosen one that would not be listed, such
// as an organisation PullCue was removed from or one past maxOrgs, is listed
// first, so that the form shows the rule as it is. Past maxOrgs, the hint
// says that some are left out.
func orgSelect(chosen string, orgs []string) *slack.InputBlock {
	listed := orgs
	if chosen != "" {
		i := slices.IndexFunc(orgs, func(o string) bool { return strings.EqualFold(o, chosen) })
		switch {
		case i < 0:
			listed = append([]string{chosen}, orgs...)
		case i >= maxOrgs:
			listed = append([]string{orgs[i]}, slices.Delete(slices.Clone(orgs), i, i+1)...)
		}
	}
	hint := "The GitHub organisation, or personal account, that owns the repositories and the team."
	if len(listed) > maxOrgs {
		hint = fmt.Sprintf("PullCue is installed on %d organisations and accounts, and only the first %d can be listed here.",
			len(listed), maxOrgs)
		listed = listed[:maxOrgs]
	}
	el := slack.NewOptionsSelectBlockElement(slack.OptTypeStatic, plain("Choose"), string(rules.FieldOrg))
	for _, o := range listed {
		opt := slack.NewOptionBlockObject(o, plain(o), nil)
		if strings.EqualFold(o, chosen) || (chosen == "" && len(listed) == 1) {
			el.InitialOption = opt
		}
		el.Options = append(el.Options, opt)
	}
	return slack.NewInputBlock(string(rules.FieldOrg), plain("Organisation"), plain(hint), el)
}

// NoOrgsView is shown in place of the form when PullCue is installed on no
// organisation or account, so that no rule could name a repository.
func NoOrgsView() slack.ModalViewRequest {
	return slack.ModalViewRequest{
		Type:       slack.VTModal,
		Title:      plain("Not installed yet"),
		Close:      plain("Close"),
		CallbackID: callbackNoOrgs,
		Blocks:     slack.Blocks{BlockSet: []slack.Block{section("", msgNoOrgs)}},
	}
}

// msgNoOrgs says that PullCue is installed nowhere yet.
const msgNoOrgs = "PullCue is not installed on any GitHub organisation or account yet, so there are no repositories to choose. " +
	"Install the GitHub App, then try again."

// msgOrgsFailed says that the form cannot be shown, because GitHub did not list
// the organisations.
const msgOrgsFailed = "PullCue could not reach GitHub to list your organisations. Close this and try again in a minute."

// loadingView is what the rule form is opened as, until the organisations have
// been listed.
func loadingView() slack.ModalViewRequest {
	return WaitingView("Loading form…", "PullCue is asking GitHub which organisations it is installed on.", "try again.")
}

// loadForm lists the organisations a rule can name, and the user groups of the
// workspace meanwhile, and draws the form with them in place of the loading view. A
// user who has closed that view has lost nothing, so they are told nothing.
func (u *UI) loadForm(ctx context.Context, user chat.User, workspace, loading string, f RuleForm) {
	var asking sync.WaitGroup
	asking.Go(func() { f.Groups = u.groupMenu(ctx, workspace, f.Edit.Ping.Group) })
	orgs, err := u.rules.Organizations(ctx)
	asking.Wait()
	var view slack.ModalViewRequest
	switch {
	case err != nil:
		u.log.Error("could not list the organisations PullCue is installed on", "chat_user", user.ID, "err", err)
		view = ResultView("Form not loaded", "Close", errorAlert("", msgOrgsFailed)...)
	case len(orgs) == 0:
		view = NoOrgsView()
	default:
		f.Organizations = orgs
		view = FormView(f)
	}
	ctx, cancel := drawing(ctx)
	defer cancel()
	err = u.updateView(ctx, loading, view)
	switch {
	case slackapp.IsViewGone(err):
		u.log.Debug("the rule form was closed while it loaded", "chat_user", user.ID)
	case err != nil:
		u.log.Error("could not draw the rule form", "chat_user", user.ID, "err", err)
	}
}

// cardRow is the form's row for a pull request that needs a review, with a select of
// the card styles and the given one chosen.
func cardRow(explain string, chosen records.CardStyle) *slack.SectionBlock {
	el := slack.NewOptionsSelectBlockElement(slack.OptTypeStatic, plain("Choose"), string(rules.FieldCard))
	for _, c := range records.CardStyles {
		opt := slack.NewOptionBlockObject(string(c), plain(cardNames[c]), nil)
		if c == chosen || (chosen == "" && c == records.DefaultCardStyle) {
			el.InitialOption = opt
		}
		el.Options = append(el.Options, opt)
	}
	return formRow(rules.FieldCard, happenings[rules.FieldCard], explain, el)
}

// modeRow is the form's row for a follow-up, with a select of the modes and the given
// one chosen.
func modeRow(f rules.Field, explain string, chosen records.Mode) *slack.SectionBlock {
	el := slack.NewOptionsSelectBlockElement(slack.OptTypeStatic, plain("Choose"), string(f))
	for _, m := range records.Modes {
		opt := slack.NewOptionBlockObject(string(m), plain(modeNames[m]), nil)
		if m == chosen || (chosen == "" && m == records.ModeNone) {
			el.InitialOption = opt
		}
		el.Options = append(el.Options, opt)
	}
	return formRow(f, happenings[f], explain, el)
}

// formRow names a field, explains it unless explain is empty, and has its menu at
// the right. A plain select there cannot be cleared, so it is only for a field that
// always has a choice.
func formRow(f rules.Field, label, explain string, el slack.BlockElement) *slack.SectionBlock {
	text := bold(label)
	if explain != "" {
		text += "\n" + explain
	}
	row := mrkdwnSection(text)
	row.BlockID, row.Accessory = string(f), slack.NewAccessory(el)
	return row
}

// header starts a part of the form.
func header(text string) *slack.HeaderBlock {
	return slack.NewHeaderBlock(plain(text), slack.HeaderBlockOptionLevel(headerLevel))
}

// headerLevel is the size of a header in the form, from 1, the largest, to 4.
const headerLevel = 2

// ConnectView is pushed in place of the form for a user with no link. next says
// how to link and what to do then.
func ConnectView(next string) slack.ModalViewRequest {
	return slack.ModalViewRequest{
		Type:       slack.VTModal,
		Title:      plain("Link GitHub first"),
		Close:      plain("Close"),
		CallbackID: callbackConnect,
		Blocks: slack.Blocks{BlockSet: []slack.Block{
			section("", "To add, change or delete a channel notification, link your GitHub account first. "+
				"PullCue needs it to check that you can read the notification's repositories."),
			section("", next),
		}},
	}
}

// ReadForm turns a submitted form's values, by block ID, into a rules.Edit,
// but for the ping, which readPing reads. The channel, number and version come
// from the form's private metadata, not from here. The service checks and
// tidies the values.
func ReadForm(values map[string]string) rules.Edit {
	v := func(f rules.Field) string { return strings.TrimSpace(values[string(f)]) }
	return rules.Edit{
		Org:           v(rules.FieldOrg),
		Repositories:  v(rules.FieldRepositories),
		Team:          v(rules.FieldTeam),
		RequireLabels: v(rules.FieldRequireLabels),
		ExcludeLabels: v(rules.FieldExcludeLabels),
		Card:          records.CardStyle(v(rules.FieldCard)),
		OnApproval:    records.Mode(v(rules.FieldOnApproval)),
		OnReReview:    records.Mode(v(rules.FieldOnReReview)),
		OnMerge:       records.Mode(v(rules.FieldOnMerge)),
		OnClose:       records.Mode(v(rules.FieldOnClose)),
	}
}

// mrkdwnSection is a section block of Slack's markup. It escapes nothing, so text
// that is not PullCue's own must be escaped first.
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

// notInChannel is the reply to a command run in a channel PullCue is not
// in: how to invite it, then to run the command, with action, again.
func (u *UI) notInChannel(action string) chat.Message {
	return text("PullCue is not in this channel, so it cannot post here. Run /invite @" +
		slackapp.CurrentSpec().BotName + " to invite it, then run " + u.command + " " + action + " again.")
}

// listRules opens the channel's rule list, or replies why it cannot, as in a
// channel PullCue is not in, where the rules cannot post.
func (u *UI) listRules(ctx context.Context, c slackapp.Command) chat.Message {
	ctx, cancel := opening(ctx)
	defer cancel()
	if c.Direct {
		return text("Run " + u.command + " list in a channel to see its notifications.")
	}
	if !u.rules.CanPost(ctx, c.Channel) {
		return u.notInChannel("list")
	}
	list, err := u.rules.List(ctx, c.Channel)
	if err != nil {
		u.log.Error("could not read a channel's rules", "channel", c.Channel.ID, "err", err)
		return failed()
	}
	view := ListView(RuleList{GitHubWeb: u.githubWeb, Channel: c.Channel, Rules: list})
	if _, err := u.views.OpenView(ctx, c.Trigger, view); err != nil {
		u.log.Error("could not open the rule list", "chat_user", c.User.ID, "err", err)
		return failed()
	}
	return chat.Message{}
}

// addRule opens the form for a new rule in the channel, or replies why it
// cannot, as in a channel PullCue is not in. The form opens as a loading view,
// and the command is answered then.
func (u *UI) addRule(ctx context.Context, c slackapp.Command, answer func(chat.Message)) {
	toOpen, cancel := opening(ctx)
	defer cancel()
	if why := u.cannotAdd(toOpen, c); len(why.Lines) > 0 {
		answer(why)
		return
	}
	loading, err := u.views.OpenView(toOpen, c.Trigger, loadingView())
	if err != nil {
		u.log.Error("could not open the rule form", "chat_user", c.User.ID, "err", err)
		answer(failed())
		return
	}
	answer(chat.Message{})
	u.loadForm(ctx, c.User, c.Workspace, loading, RuleForm{Edit: rules.Edit{Channel: c.Channel}})
}

// cannotAdd is the reply to a command that asks to add a rule where the user
// cannot, or no message. It asks GitHub nothing.
func (u *UI) cannotAdd(ctx context.Context, c slackapp.Command) chat.Message {
	if c.Direct {
		return text("Run " + u.command + " add in the channel where you want the notifications.")
	}
	links, err := u.db.LinksFor(ctx, c.User)
	if err != nil {
		u.log.Error("could not read a chat user's links", "chat_user", c.User.ID, "err", err)
		return failed()
	}
	if len(links) == 0 {
		return text("To add a channel notification, link your GitHub account first: run " + u.command + " connect. " +
			"PullCue needs it to check that you can read the notification's repositories.")
	}
	if !u.rules.CanPost(ctx, c.Channel) {
		return u.notInChannel("add")
	}
	list, err := u.rules.List(ctx, c.Channel)
	if err != nil {
		u.log.Error("could not read a channel's rules", "channel", c.Channel.ID, "err", err)
		return failed()
	}
	if len(list) >= rules.Limit {
		return text(rules.LimitMessage(len(list)))
	}
	return chat.Message{}
}

// ruleAction handles the rule list's Add button and each rule's menu. Add
// and Edit push the form, as a loading view first, and Delete the view that asks
// to confirm, or for a user with no link each pushes the view that says to link
// first.
func (u *UI) ruleAction(ctx context.Context, a slackapp.Action) {
	toOpen, cancel := opening(ctx)
	defer cancel()
	m, err := readMetadata(a.PrivateMetadata)
	if err != nil {
		u.log.Warn("could not read a rule list's state", "chat_user", a.User.ID, "err", err)
		return
	}
	channel := chat.Channel{ID: m.Channel}
	op, number, version := "", 0, ""
	if a.ActionID == actionRule {
		var value string
		op, value, _ = strings.Cut(a.Value, ":")
		value, version, _ = strings.Cut(value, ":")
		if number, err = strconv.Atoi(value); (op != menuEdit && op != menuDelete) || err != nil || number <= 0 {
			u.log.Warn("a rule list menu names no rule", "chat_user", a.User.ID)
			return
		}
	}

	links, err := u.db.LinksFor(toOpen, a.User)
	if err != nil {
		u.log.Error("could not read a chat user's links", "chat_user", a.User.ID, "err", err)
		return
	}
	var view slack.ModalViewRequest
	// form is what a loading view becomes.
	var form *RuleForm
	switch {
	case len(links) == 0:
		view = ConnectView("Run " + u.command + " connect, then open the list again.")
	case a.ActionID == actionAdd:
		list, err := u.rules.List(toOpen, channel)
		if err != nil {
			u.log.Error("could not read a channel's rules", "channel", channel.ID, "err", err)
			return
		}
		if len(list) >= rules.Limit {
			// Others have added rules since the list was drawn. It says so in
			// place of the button.
			u.redrawList(ctx, a.User, a.ViewID, channel, "")
			return
		}
		view, form = loadingView(), &RuleForm{Edit: rules.Edit{Channel: channel}, ListView: a.ViewID}
	default:
		r, found, err := u.db.Rule(toOpen, number)
		if err != nil {
			u.log.Error("could not read a rule", "rule", number, "err", err)
			return
		}
		switch {
		case !found:
			u.redrawList(ctx, a.User, a.ViewID, channel, "That notification has been deleted since you opened the list.")
			return
		case op == menuEdit:
			view, form = loadingView(), &RuleForm{Edit: rules.EditOf(r), ListView: a.ViewID}
		case r.Version != records.Version(version):
			// Confirm the delete of only what the user saw.
			u.redrawList(ctx, a.User, a.ViewID, channel, msgChangedSinceList)
			return
		default:
			view = DeleteView(r, a.ViewID, u.githubWeb)
		}
	}
	pushed, err := u.views.PushView(toOpen, a.Trigger, view)
	if err != nil {
		u.log.Error("could not push a rule view", "chat_user", a.User.ID, "err", err)
		return
	}
	if form != nil {
		u.loadForm(ctx, a.User, a.Workspace, pushed, *form)
	}
}

// msgChangedSinceList says that a rule was not deleted because it changed
// after the list was drawn.
const msgChangedSinceList = "That notification was changed since you opened the list, so it was not deleted. " +
	"The list now shows it as it is."

// submitDelete deletes the rule a confirmed delete view names, if it is still
// the version the view showed. The view says "Deleting notification…" at once, and then how
// it ended, on top of the list, which is drawn again first.
func (u *UI) submitDelete(ctx context.Context, s slackapp.Submission, answer func(slackapp.SubmissionReply)) {
	const notDeleted = "Notification not deleted"
	m, err := readMetadata(s.PrivateMetadata)
	if err != nil || m.Rule <= 0 {
		u.log.Warn("could not read a delete view's state", "chat_user", s.User.ID, "err", err)
		view := ResultView(notDeleted, "Close", errorAlert("", "Something went wrong, and the notification was not deleted. Close this and try again.")...)
		answer(slackapp.SubmissionReply{View: &view})
		return
	}
	started := time.Now()
	waiting := answerWaiting(s, answer, "Deleting notification…", "PullCue is checking with GitHub that you can delete this notification.", u.lookAtList())

	channel := chat.Channel{ID: m.Channel}
	why := u.deleteRule(ctx, s.User, channel, m.Rule, m.Version)
	work := time.Since(started)
	ctx, cancel := drawing(ctx)
	defer cancel()
	u.redrawList(ctx, s.User, m.List, channel, "")
	r := result{user: s.User, waiting: waiting, work: work,
		view: DoneView("Notification deleted", section("", "PullCue does not use it for new pull requests any more."))}
	if why != "" {
		r.view = ResultView(notDeleted, backToList, errorAlert("", why)...)
		r.missed = notDone(aboutRule(channel, "deleted"), []string{why}, "Run "+u.command+" list in the channel to see its notifications.")
	}
	u.draw(ctx, r)
}

// backToList closes a result that is on top of the rule list, and not the list.
const backToList = "Back to the list"

// lookAtList is what a user can do when a rule's waiting view stays.
func (u *UI) lookAtList() string {
	return "run " + u.command + " list to see whether your change was made."
}

// aboutRule starts the direct message about a rule that was not done, which is
// "saved" or "deleted".
func aboutRule(c chat.Channel, done string) chat.Line {
	return chat.Line{chat.Text("Your channel notification for "), chat.MentionChannel(c), chat.Text(" was not " + done + ".")}
}

// deleteRule deletes a rule if it is still the given version, and returns why it
// was not deleted, or nothing.
func (u *UI) deleteRule(ctx context.Context, user chat.User, channel chat.Channel, number int, version records.Version) string {
	err := u.rules.Delete(ctx, user, number, version)
	refusal, refused := errors.AsType[*rules.Refusal](err)
	switch {
	case refused:
		u.log.Info("channel notification rule not deleted", "rule", number, "channel", channel.ID, "chat_user", user.ID, "reason", refusal.Reason, "fields", refusal.At())
		return u.refusalText(refusal)
	case err != nil:
		u.log.Error("could not delete a rule", "rule", number, "chat_user", user.ID, "err", err)
		return "Something went wrong. Try again in a minute."
	}
	u.log.Info("channel notification rule deleted", "rule", number, "channel", channel.ID, "chat_user", user.ID)
	return ""
}

// redrawList draws the channel's list again in the view it is in, with a notice
// at the top if there is one. It takes at most drawCallLimit, so that a slow
// store leaves time to draw what is above the list.
func (u *UI) redrawList(ctx context.Context, user chat.User, listView string, channel chat.Channel, notice string) {
	ctx, cancel := context.WithTimeout(ctx, drawCallLimit)
	defer cancel()
	view, err := u.listOf(ctx, channel, notice)
	if err != nil {
		return
	}
	err = u.views.UpdateView(ctx, listView, view)
	switch {
	case slackapp.IsViewGone(err):
		u.log.Debug("the rule list was closed before it could be redrawn", "chat_user", user.ID)
	case err != nil:
		u.log.Error("could not redraw the rule list", "chat_user", user.ID, "err", err)
	}
}

// listOf is the channel's list as it is now, read within drawCallLimit. It logs a
// failure.
func (u *UI) listOf(ctx context.Context, channel chat.Channel, notice string) (slack.ModalViewRequest, error) {
	ctx, cancel := context.WithTimeout(ctx, drawCallLimit)
	defer cancel()
	list, err := u.rules.List(ctx, channel)
	if err != nil {
		u.log.Error("could not read a channel's rules", "channel", channel.ID, "err", err)
		return slack.ModalViewRequest{}, err
	}
	return ListView(RuleList{GitHubWeb: u.githubWeb, Channel: channel, Rules: list, Notice: notice}), nil
}

// submitRule saves a submitted rule form. The view says "Saving notification…" at once. After
// a save, one that was pushed onto the list shows the rule, on top of the list
// drawn again, and one that the command opened is replaced by the list. A form
// that was refused, or could not be checked, comes back with what the user typed
// and what is wrong. If saving the same form again cannot help, only the reason
// is shown.
func (u *UI) submitRule(ctx context.Context, s slackapp.Submission, answer func(slackapp.SubmissionReply)) {
	m, err := readMetadata(s.PrivateMetadata)
	if err != nil {
		u.log.Warn("could not read a rule form's state", "chat_user", s.User.ID, "err", err)
		answer(fieldError("Something went wrong. Close the form and open it again."))
		return
	}
	started := time.Now()
	waiting := answerWaiting(s, answer, "Saving notification…", "PullCue is checking the repositories with GitHub.", u.lookAtList())

	channel := chat.Channel{ID: m.Channel}
	e := ReadForm(s.Values)
	e.Channel = channel
	e.Number, e.Version = m.Rule, m.Version
	e.Ping = readPing(s.Selected, s.User.Tenant)
	var saved records.Rule
	if e.Number == 0 {
		saved, err = u.rules.Add(ctx, s.User, e)
	} else {
		saved, err = u.rules.Change(ctx, s.User, e)
	}
	work := time.Since(started)

	ctx, cancel := drawing(ctx)
	defer cancel()
	r := result{user: s.User, waiting: waiting, work: work}
	about := aboutRule(channel, "saved")
	closing := "Close"
	if m.List != "" {
		closing = backToList
	}
	if err == nil {
		u.log.Info("channel notification rule saved", "rule", saved.Number, "channel", saved.Channel.ID, "chat_user", s.User.ID)
		blocks := ruleBlocks(saved, u.githubWeb, "", nil)
		r.view = ResultView("Notification saved", "Close", blocks...)
		if m.List != "" {
			r.view = DoneView("Notification saved", blocks...)
			u.redrawList(ctx, s.User, m.List, saved.Channel, "")
		} else if list, err := u.listOf(ctx, saved.Channel, ""); err == nil {
			r.view = list
		}
		u.draw(ctx, r)
		return
	}

	f := RuleForm{Edit: e, ListView: m.List, Organizations: s.Options[string(rules.FieldOrg)]}
	_, f.Groups.Shown = s.Selected[string(rules.FieldPingGroup)]
	// Slack is asked for the group's name only if the form is drawn again.
	formAgain := func() slack.ModalViewRequest {
		if e.Ping.Group.ID != "" {
			f.Groups = u.groupMenu(ctx, s.Workspace, e.Ping.Group)
		}
		return FormView(f)
	}
	toList := "Run " + u.command + " list in the channel to see its notifications."
	again := "Run " + u.command + " list in the channel and choose Edit to open the form again."
	if e.Number == 0 {
		again = "Run " + u.command + " add in the channel to open the form again."
	}
	refusal, refused := errors.AsType[*rules.Refusal](err)
	if !refused {
		u.log.Error("could not save a rule", "rule", e.Number, "channel", m.Channel, "chat_user", s.User.ID, "err", err)
		f.Notice = "Something went wrong, and the notification was not saved. Save again in a minute."
		r.view = formAgain()
		r.missed = notDone(about, []string{"Something went wrong."}, again)
		u.draw(ctx, r)
		return
	}
	u.log.Info("channel notification rule not saved", "rule", e.Number, "channel", m.Channel, "chat_user", s.User.ID, "reason", refusal.Reason, "fields", refusal.At())
	switch refusal.Reason {
	case rules.ReasonNotLinked, rules.ReasonChanged, rules.ReasonLimit:
		why := u.refusalText(refusal)
		if refusal.Reason != rules.ReasonNotLinked {
			again = toList
		}
		r.missed = notDone(about, []string{why}, again)
		r.view = ResultView("Notification not saved", closing, errorAlert("", why)...)
		if m.List != "" {
			u.redrawList(ctx, s.User, m.List, channel, "")
		}
	case rules.ReasonTooSlow:
		f.Notice = u.refusalText(refusal)
		r.view = formAgain()
		r.missed = notDone(about, []string{"GitHub did not answer in time."}, again)
	default:
		f.Notice, f.Messages = "This notification was not saved.", refusal.Fields
		r.view = formAgain()
		r.missed = notDone(about, refusalTexts(refusal), again)
	}
	u.draw(ctx, r)
}

// refusalTexts are a refusal's messages, in the order of the form.
func refusalTexts(r *rules.Refusal) []string {
	var out []string
	for _, f := range rules.Fields {
		if msg, ok := r.Fields[f]; ok {
			out = append(out, msg)
		}
	}
	return out
}

// fieldError is one message, shown beside the repositories.
func fieldError(msg string) slackapp.SubmissionReply {
	return slackapp.SubmissionReply{Errors: map[string]string{string(rules.FieldRepositories): msg}}
}

// refusalText is a refusal's message about the rule as a whole. Not being
// linked gets a message that names the command to run.
func (u *UI) refusalText(r *rules.Refusal) string {
	if r.Reason == rules.ReasonNotLinked {
		return "Link your GitHub account first: run " + u.command + " connect, then try again. " +
			"PullCue needs it to check that you can read the notification's repositories."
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
	return "PullCue refused the change."
}
