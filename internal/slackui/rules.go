package slackui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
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

// answerLimit is how long the answer to a submitted form may take. Slack
// waits 3 seconds for it, and saving a rule takes up to rules.SaveLimit of
// that.
const answerLimit = 2800 * time.Millisecond

// maxListed is how many rules the list shows. Each takes three blocks, a
// divider and two sections, and a view may hold 100.
const maxListed = 30

// maxField is the most characters a section's field may hold.
const maxField = 2000

// maxOrgs is how many organisations the form's select lists, which is as
// many options as Slack allows in one.
const maxOrgs = 100

// orgsLimit is how long listing the organisations may take before a view
// opens. The view must open within 3 seconds of the trigger.
const orgsLimit = time.Second

// modeNames are the follow-up modes as the form and the list name them.
var modeNames = map[records.Mode]string{
	records.ModeNone:          "Do nothing",
	records.ModeMessage:       "Post a new message",
	records.ModeThread:        "Reply in thread",
	records.ModeThreadChannel: "Reply in thread, also in channel",
	records.ModeEmoji:         "Add a reaction",
}

// cardNames are the card styles as the list names them, and cardOptions as
// the form does, with what each shows.
var (
	cardNames = map[records.CardStyle]string{
		records.CardLarge:  "Large",
		records.CardMedium: "Medium",
		records.CardSmall:  "Small",
	}
	cardOptions = map[records.CardStyle]string{
		records.CardLarge:  "Large: the whole description",
		records.CardMedium: "Medium: the first two lines of the description",
		records.CardSmall:  "Small: only the title, until it is opened",
	}
)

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
// edit or delete it, and an Add button.
func ListView(l RuleList) slack.ModalViewRequest {
	var blocks []slack.Block
	if l.Notice != "" {
		blocks = append(blocks, section("notice", limit(l.Notice, 3000)))
	}
	channel := "<#" + l.Channel.ID + ">"
	if len(l.Rules) == 0 {
		blocks = append(blocks, mrkdwnSection("No rules post to "+channel+" yet. Add one to have PullCue post pull requests here."))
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
		menu := slack.NewOverflowBlockElement(actionRule,
			slack.NewOptionBlockObject(menuEdit+":"+n, plain("Edit"), nil),
			slack.NewOptionBlockObject(menuDelete+":"+n+":"+string(r.Version), plain("Delete"), nil),
		)
		blocks = append(blocks, slack.NewDividerBlock())
		blocks = append(blocks, ruleBlocks(r, l.GitHubWeb, "rule_"+n, menu)...)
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

// DeleteView asks to confirm the delete of a rule the list shows, and shows
// the rule, its names linked to githubWeb as in the list. list is the view
// ID of the list it is pushed onto.
func DeleteView(r records.Rule, list, githubWeb string) slack.ModalViewRequest {
	blocks := []slack.Block{mrkdwnSection("PullCue will stop posting the pull requests this rule matches in <#" + r.Channel.ID + ">.")}
	blocks = append(blocks, ruleBlocks(r, githubWeb, "", nil)...)
	return slack.ModalViewRequest{
		Type:            slack.VTModal,
		Title:           plain("Delete rule"),
		Submit:          plain("Delete"),
		Close:           plain("Cancel"),
		CallbackID:      callbackDelete,
		PrivateMetadata: metadata{Channel: r.Channel.ID, List: list, Rule: r.Number, Version: r.Version}.encode(),
		Blocks:          slack.Blocks{BlockSet: blocks},
	}
}

// ruleBlocks shows a rule by the names it was saved with, in two sections of
// labelled fields: what it matches, with the accessory if there is one, and
// how it posts and what follows. The organisation, repositories and team link to their pages
// on web, the GitHub site, unless it is empty. The rule's number is not
// shown: it is only how the rule is stored.
func ruleBlocks(r records.Rule, web, blockID string, accessory slack.BlockElement) []slack.Block {
	// The names as the form would show them: the organisation, and the
	// repositories and team within it.
	org := rules.EditOf(r).Org
	repos := make([]string, len(r.Repositories))
	for i, repo := range r.Repositories {
		repos[i] = link(web, repo.Name, rules.NameIn(org, repo.Name))
	}
	label := "Repositories"
	if len(repos) == 1 {
		label = "Repository"
	}
	matches := []*slack.TextBlockObject{
		field(bold("Organisation"), link(web, org, org)),
		field(bold(label), repos...),
	}
	if t := r.Team; t != nil {
		teamOrg, slug, _ := strings.Cut(t.Name, "/")
		matches = append(matches, field(bold("Team requested"), link(web, "orgs/"+teamOrg+"/teams/"+slug, rules.NameIn(org, t.Name))))
	}
	if len(r.RequireLabels) > 0 {
		matches = append(matches, field(bold("Must have labels"), escapeAll(r.RequireLabels)...))
	}
	if len(r.ExcludeLabels) > 0 {
		matches = append(matches, field(bold("Skip if labelled"), escapeAll(r.ExcludeLabels)...))
	}
	var acc *slack.Accessory
	if accessory != nil {
		acc = slack.NewAccessory(accessory)
	}
	follows := []*slack.TextBlockObject{
		field(bold("Card"), cardName(r.Card)),
	}
	if m := pingMarkup(r.Ping); m != "" {
		follows = append(follows, field(bold("Ping"), m))
	}
	follows = append(follows,
		field(":white_check_mark: "+bold("When approved"), modeName(r.OnApproval)),
		field(":arrows_counterclockwise: "+bold("When another review is required"), modeName(r.OnReReview)),
		field(":tada: "+bold("When merged"), modeName(r.OnMerge)),
		field(":x: "+bold("When closed"), modeName(r.OnClose)),
	)
	return []slack.Block{
		slack.NewSectionBlock(nil, matches, acc, slack.SectionBlockOptionBlockID(blockID)),
		slack.NewSectionBlock(nil, follows, nil),
	}
}

// field is a section's field: a heading over values, both in Slack's
// markup, the values separated by commas. Values that do not fit in maxField
// are left out, whole, and an ellipsis says so.
func field(heading string, values ...string) *slack.TextBlockObject {
	text := heading + "\n"
	for i, v := range values {
		sep := ""
		if i > 0 {
			sep = ", "
		}
		// Keep room for ", …" after every value but the last.
		room := maxField - len([]rune(text)) - len([]rune(sep+v))
		if i < len(values)-1 {
			room -= len([]rune(", …"))
		}
		if room < 0 {
			text += sep + "…"
			break
		}
		text += sep + v
	}
	return slack.NewTextBlockObject(slack.MarkdownType, text, false, false)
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
}

// FormView builds the rule form: a text input for the repositories, the team
// and each label field, a select for the card and each follow-up, and a rich
// text input for the ping. A line above the follow-ups says when a pull request
// is posted, which is not a choice. Each input's block ID is the rules.Field it
// holds, so a refusal's fields name the inputs.
func FormView(f RuleForm) slack.ModalViewRequest {
	e := f.Edit
	title := "Add a rule"
	if e.Number != 0 {
		title = "Edit rule"
	}
	blocks := []slack.Block{
		mrkdwnSection("PullCue posts each pull request that matches this rule in <#" + e.Channel.ID +
			"> once, and then follows it up as you choose below."),
		orgSelect(e.Org, f.Organizations),
		textInput(rules.FieldRepositories, "Repositories", "api, web",
			"One or more repositories in the organisation, separated by commas. You must be able to read each on GitHub.",
			e.Repositories, false),
		textInput(rules.FieldTeam, "Team", "payments",
			"A team in the organisation, by its slug. The rule matches pull requests that request its review. "+
				"Leave it empty to match every pull request.",
			e.Team, true),
		textInput(rules.FieldRequireLabels, "Must have labels", "frontend",
			"Labels that must all be on the pull request, separated by commas.", e.RequireLabels, true),
		textInput(rules.FieldExcludeLabels, "Skip if labelled", "wip",
			"If any of these labels is on the pull request, the rule does not match it.", e.ExcludeLabels, true),
		cardSelect(e.Card),
		pingInput(e.Ping),
		mrkdwnSection(bold("When ready for review") + "\nPullCue posts each PR when it is ready for review. Choose what happens after that."),
		modeSelect(rules.FieldOnApproval, "When approved", "", e.OnApproval),
		modeSelect(rules.FieldOnReReview, "When another review is required",
			"The team approved the pull request, then its approval was dismissed, for example by a new push.", e.OnReReview),
		modeSelect(rules.FieldOnMerge, "When merged", "", e.OnMerge),
		modeSelect(rules.FieldOnClose, "When closed", "", e.OnClose),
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
	hint := "The GitHub organisation, or personal account, that owns the rule's repositories and team."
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

// NoOrgsView is pushed in place of the form when PullCue is installed on no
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
const msgNoOrgs = "PullCue is not installed on any GitHub organisation or account yet, so a rule cannot name any repositories. " +
	"Install the GitHub App, then try again."

// organisations lists the organisations a rule can name, within orgsLimit.
// It logs a failure.
func (u *UI) organizations(ctx context.Context, user chat.User) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, orgsLimit)
	defer cancel()
	orgs, err := u.rules.Organizations(ctx)
	if err != nil {
		u.log.Error("could not list the organisations PullCue is installed on", "chat_user", user.ID, "err", err)
	}
	return orgs, err
}

// modeSelect is a select of the follow-up modes, with the given one chosen,
// and with the hint under it unless that is empty.
func modeSelect(f rules.Field, label, hint string, chosen records.Mode) *slack.InputBlock {
	opts := make([]*slack.OptionBlockObject, len(records.Modes))
	el := slack.NewOptionsSelectBlockElement(slack.OptTypeStatic, plain("Choose"), string(f))
	for i, m := range records.Modes {
		opts[i] = slack.NewOptionBlockObject(string(m), plain(modeNames[m]), nil)
		if m == chosen || (chosen == "" && m == records.ModeNone) {
			el.InitialOption = opts[i]
		}
	}
	el.Options = opts
	in := slack.NewInputBlock(string(f), plain(label), nil, el)
	if hint != "" {
		in.Hint = plain(hint)
	}
	return in
}

// cardSelect is a select of the card styles, with the given one chosen.
func cardSelect(chosen records.CardStyle) *slack.InputBlock {
	el := slack.NewOptionsSelectBlockElement(slack.OptTypeStatic, plain("Choose"), string(rules.FieldCard))
	for _, c := range records.CardStyles {
		opt := slack.NewOptionBlockObject(string(c), plain(cardOptions[c]), nil)
		if c == chosen || (chosen == "" && c == records.DefaultCardStyle) {
			el.InitialOption = opt
		}
		el.Options = append(el.Options, opt)
	}
	return slack.NewInputBlock(string(rules.FieldCard), plain("Card"),
		plain("How much of a pull request's description each post shows."), el)
}

// pingInput is a rich text input for who the posts mention, with the given
// one in it. A rich text input offers people and user groups as the user
// types @, as Slack's message box does, and submits their IDs. No select
// lists user groups, and listing them would take a scope of its own.
func pingInput(p records.Ping) *slack.InputBlock {
	el := slack.NewRichTextInputBlockElement(plain("@payments-duty"), string(rules.FieldPing))
	var mention slack.RichTextSectionElement
	switch {
	case p.Group != chat.Group{}:
		mention = slack.NewRichTextSectionUserGroupElement(p.Group.ID)
	case p.User != chat.User{}:
		mention = slack.NewRichTextSectionUserElement(p.User.ID, nil)
	}
	if mention != nil {
		el.InitialValue = slack.NewRichTextBlock("", slack.NewRichTextSection(mention))
	}
	return slack.NewInputBlock(string(rules.FieldPing), plain("Ping"),
		plain("One person or user group to mention in each post that needs a review. Type @ and choose from the list. "+
			"Leave it empty to ping nobody."), el).WithOptional(true)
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

// onePing matches the markup of one mention, of a user or of a user group.
var onePing = regexp.MustCompile(`^<(?:@([A-Z0-9]+)|!subteam\^([A-Z0-9]+))>$`)

// msgOnePing refuses a ping that is anything but one mention.
const msgOnePing = "Type @ and choose one person or one user group from Slack's list, with no other text. " +
	"@here, @channel and @everyone cannot be used."

// readPing reads what the form's ping input holds. ok is false unless that
// is one mention of a person or a user group, or nothing. tenant is the one
// the form's user is in.
func readPing(values map[string]string, tenant string) (p records.Ping, ok bool) {
	v := strings.TrimSpace(values[string(rules.FieldPing)])
	if v == "" {
		return records.Ping{}, true
	}
	m := onePing.FindStringSubmatch(v)
	switch {
	case m == nil:
		return records.Ping{}, false
	case m[1] != "":
		return records.Ping{User: chat.User{Tenant: tenant, ID: m[1]}}, true
	}
	return records.Ping{Group: chat.Group{ID: m[2]}}, true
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
				"PullCue needs it to check that you can read the rule's repositories."),
			section("", "Run "+command+" connect, then open the list again."),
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

// mrkdwnSection is a section block of Slack's markup. Only text PullCue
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

// notInChannel is the reply to a command run in a channel PullCue is not
// in: how to invite it, then to run the command, with action, again.
func (u *UI) notInChannel(action string) chat.Message {
	return text("PullCue is not in this channel, so it cannot post here. Run /invite @" +
		slackapp.CurrentSpec().BotName + " to invite it, then run " + u.command + " " + action + " again.")
}

// listRules opens the channel's rule list, or replies why it cannot, as in a
// channel PullCue is not in, where the rules cannot post.
func (u *UI) listRules(ctx context.Context, c slackapp.Command) chat.Message {
	if c.Direct {
		return text("Run " + u.command + " list in a channel to see the rules that post there.")
	}
	if !u.rules.CanPost(ctx, c.Channel) {
		return u.notInChannel("list")
	}
	list, err := u.rules.List(ctx, c.Channel)
	if err != nil {
		u.log.Error("could not read a channel's rules", "channel", c.Channel.ID, "err", err)
		return failed()
	}
	if err := u.views.OpenView(ctx, c.Trigger, ListView(RuleList{GitHubWeb: u.githubWeb, Channel: c.Channel, Rules: list})); err != nil {
		u.log.Error("could not open the rule list", "chat_user", c.User.ID, "err", err)
		return failed()
	}
	return chat.Message{}
}

// addRule opens the form for a new rule in the channel, or replies why it
// cannot, as in a channel PullCue is not in.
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
			"PullCue needs it to check that you can read the rule's repositories.")
	}
	if !u.rules.CanPost(ctx, c.Channel) {
		return u.notInChannel("add")
	}
	orgs, err := u.organizations(ctx, c.User)
	if err != nil {
		return failed()
	}
	if len(orgs) == 0 {
		return text(msgNoOrgs)
	}
	if err := u.views.OpenView(ctx, c.Trigger, FormView(RuleForm{Edit: rules.Edit{Channel: c.Channel}, Organizations: orgs})); err != nil {
		u.log.Error("could not open the rule form", "chat_user", c.User.ID, "err", err)
		return failed()
	}
	return chat.Message{}
}

// ruleAction handles the rule list's Add button and each rule's menu. Add
// and Edit push the form, and Delete the view that asks to confirm, or for a
// user with no link each pushes the view that says to link first.
func (u *UI) ruleAction(ctx context.Context, a slackapp.Action) {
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

	links, err := u.db.LinksFor(ctx, a.User)
	if err != nil {
		u.log.Error("could not read a chat user's links", "chat_user", a.User.ID, "err", err)
		return
	}
	var orgs []string
	if len(links) > 0 && (a.ActionID == actionAdd || op == menuEdit) {
		if orgs, err = u.organizations(ctx, a.User); err != nil {
			return
		}
	}
	var view slack.ModalViewRequest
	switch {
	case len(links) == 0:
		view = ConnectView(u.command)
	case a.ActionID == actionAdd && len(orgs) == 0:
		view = NoOrgsView()
	case a.ActionID == actionAdd:
		view = FormView(RuleForm{Edit: rules.Edit{Channel: channel}, ListView: a.ViewID, Organizations: orgs})
	default:
		r, found, err := u.db.Rule(ctx, number)
		if err != nil {
			u.log.Error("could not read a rule", "rule", number, "err", err)
			return
		}
		switch {
		case !found:
			u.redrawList(ctx, a, channel, "That rule has been deleted since you opened the list.")
			return
		case op == menuEdit:
			view = FormView(RuleForm{Edit: rules.EditOf(r), ListView: a.ViewID, Organizations: orgs})
		case r.Version != records.Version(version):
			// Confirm the delete of only what the user saw.
			u.redrawList(ctx, a, channel, msgChangedSinceList)
			return
		default:
			view = DeleteView(r, a.ViewID, u.githubWeb)
		}
	}
	if err := u.views.PushView(ctx, a.Trigger, view); err != nil {
		u.log.Error("could not push a rule view", "chat_user", a.User.ID, "err", err)
	}
}

// msgChangedSinceList says that a rule was not deleted because it changed
// after the list was drawn.
const msgChangedSinceList = "That rule was changed since you opened the list, so it was not deleted. " +
	"The list now shows it as it is."

// submitDelete deletes the rule a confirmed delete view names, if it is
// still the version the view showed, and shows the list, with a refusal at
// its top.
func (u *UI) submitDelete(ctx context.Context, s slackapp.Submission) slackapp.SubmissionReply {
	answerCtx, cancel := context.WithTimeout(ctx, answerLimit)
	defer cancel()
	m, err := readMetadata(s.PrivateMetadata)
	if err != nil || m.Rule <= 0 {
		u.log.Warn("could not read a delete view's state", "chat_user", s.User.ID, "err", err)
		return slackapp.SubmissionReply{}
	}
	channel := chat.Channel{ID: m.Channel}
	notice := u.deleteRule(ctx, s.User, channel, m.Rule, m.Version)
	return u.showList(ctx, answerCtx, s.User, channel, m.List, notice)
}

// deleteRule deletes a rule if it is still the given version, and returns
// what the list should say at its top: why it was not deleted, or nothing.
func (u *UI) deleteRule(ctx context.Context, user chat.User, channel chat.Channel, number int, version records.Version) string {
	r, found, err := u.db.Rule(ctx, number)
	switch {
	case err != nil:
		u.log.Error("could not read a rule", "rule", number, "err", err)
		return "Something went wrong. Try again in a minute."
	case !found:
		return ""
	case r.Version != version:
		return msgChangedSinceList
	}
	err = u.rules.Delete(ctx, user, number)
	var refusal *rules.Refusal
	switch {
	case errors.As(err, &refusal):
		u.log.Info("rule delete refused", "rule", number, "chat_user", user.ID, "reason", refusal.Reason)
		return u.refusalText(refusal)
	case err != nil:
		u.log.Error("could not delete a rule", "rule", number, "chat_user", user.ID, "err", err)
		return "Something went wrong. Try again in a minute."
	}
	u.log.Info("rule deleted", "rule", number, "channel", channel.ID, "chat_user", user.ID)
	return ""
}

// redrawList draws the channel's list again in the view the action came
// from, with a notice at the top if there is one.
func (u *UI) redrawList(ctx context.Context, a slackapp.Action, channel chat.Channel, notice string) {
	list, err := u.rules.List(ctx, channel)
	if err != nil {
		u.log.Error("could not read a channel's rules", "channel", channel.ID, "err", err)
		return
	}
	if err := u.views.UpdateView(ctx, a.ViewID, ListView(RuleList{GitHubWeb: u.githubWeb, Channel: channel, Rules: list, Notice: notice})); err != nil {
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
	var ok bool
	if e.Ping, ok = readPing(s.Values, s.User.Tenant); !ok {
		return slackapp.SubmissionReply{Errors: map[string]string{string(rules.FieldPing): msgOnePing}}
	}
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
	return u.showList(ctx, answerCtx, s.User, saved.Channel, m.List, "")
}

// showList is the answer to a submitted view that shows the channel's list
// afterwards. A view pushed onto the list, whose ID is listView, closes once
// the list beneath it has been redrawn by answerCtx's deadline; a view with
// no list beneath, or whose list could not be redrawn in time, is replaced by
// the list, so that the user still sees the result and does not submit
// again.
func (u *UI) showList(ctx, answerCtx context.Context, user chat.User, channel chat.Channel, listView, notice string) slackapp.SubmissionReply {
	list, err := u.rules.List(ctx, channel)
	if err != nil {
		u.log.Error("could not read a channel's rules", "channel", channel.ID, "err", err)
		return slackapp.SubmissionReply{}
	}
	view := ListView(RuleList{GitHubWeb: u.githubWeb, Channel: channel, Rules: list, Notice: notice})
	if listView == "" {
		return slackapp.SubmissionReply{View: &view}
	}
	if err := u.views.UpdateView(answerCtx, listView, view); err != nil {
		u.log.Error("could not redraw the rule list", "chat_user", user.ID, "err", err)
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
			"PullCue needs it to check that you can read the rule's repositories."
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
