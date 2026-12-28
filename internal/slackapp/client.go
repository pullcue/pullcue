// Package slackapp talks to Slack: the Web API calls PullCue makes, and
// the install model. It implements chat.Sender and chat.Directory. It reads
// no store and decides nothing.
package slackapp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/httpclient"
)

// Client calls Slack's Web API with the bot token. It is safe for
// concurrent use.
type Client struct {
	api    *slack.Client
	token  string
	apiURL string
	http   *http.Client
	// calls makes every call with http.
	calls *meter

	mu      sync.Mutex
	install Install
	// appID is the Slack App's ID, which links to its Home tab need.
	appID string
}

var (
	_ chat.Sender    = (*Client)(nil)
	_ chat.Directory = (*Client)(nil)
)

// callTimeout is how long one call to Slack may take, so that a call Slack does
// not answer leaves the rest of a webhook time to go on.
const callTimeout = 15 * time.Second

// NewClient returns a client that calls Slack with the bot token. apiURL is
// the Web API's root with a trailing slash. Empty means Slack's own; tests
// pass a local server's.
func NewClient(botToken, apiURL string) *Client {
	if apiURL == "" {
		apiURL = slack.APIURL
	}
	hc := httpclient.New(callTimeout)
	calls := &meter{http: hc}
	return &Client{
		api:    slack.New(botToken, slack.OptionAPIURL(apiURL), slack.OptionHTTPClient(calls)),
		token:  botToken,
		apiURL: apiURL,
		http:   hc,
		calls:  calls,
	}
}

// Observe has observe told of each call to Slack. Call it before the first one.
func (c *Client) Observe(observe Observer) { c.calls.observe = observe }

// APIURL is the Web API's root the client calls, with a trailing slash.
func (c *Client) APIURL() string { return c.apiURL }

// Install is the install model, as auth.test describes it.
type Install struct {
	// TeamID is the workspace the token belongs to.
	TeamID string
	// EnterpriseID is the Grid organisation, if the workspace is in one.
	EnterpriseID string
	// OrgLevel is true for an org-level install on a Grid organisation.
	OrgLevel bool
	// BotUserID is the bot's own user.
	BotUserID string
	// BotID is the bot's ID, which bots.info reads the app's ID from.
	BotID string
}

// Model names the install model for the log.
func (i Install) Model() string {
	switch {
	case i.OrgLevel:
		return "org-level install"
	case i.EnterpriseID != "":
		return "workspace install in a Grid organisation"
	default:
		return "workspace install"
	}
}

// Tenant is the chat tenant of the install's users, by the same rule as for
// the users named in Slack's payloads.
func (i Install) Tenant() string { return tenant(i.EnterpriseID, i.TeamID) }

// CheckInstall calls auth.test, keeps the install model it describes and
// returns it. IsRefused tells a refused token from any other failure.
//
// slack-go's AuthTest does not return is_enterprise_install, so this call
// is made directly.
func (c *Client) CheckInstall(ctx context.Context) (Install, error) {
	a, _, err := c.authTest(ctx, c.token)
	if err != nil {
		return Install{}, err
	}
	inst := a.install()
	c.mu.Lock()
	c.install = inst
	c.mu.Unlock()
	return inst, nil
}

// Diagnose asks Slack with auth.test why it takes no messages, and says in a few
// words what the answer shows. auth.test does not post, so its success does not
// show that Slack takes messages.
func (c *Client) Diagnose(ctx context.Context) string {
	_, _, err := c.authTest(ctx, c.token)
	switch code := errorCode(err); {
	case err == nil:
		return "Slack answers and takes no messages"
	case IsRefused(err):
		return "Slack refuses PullCue's token: " + code
	case code != "":
		return "Slack answers a check of PullCue's token with " + code
	}
	if e, ok := errors.AsType[slack.StatusCodeError](err); ok {
		return fmt.Sprintf("Slack answers a check of PullCue's token with HTTP %d", e.Code)
	}
	return "Slack cannot be reached"
}

// authAnswer is auth.test's answer. Called with an app-level token, it names
// only the app.
type authAnswer struct {
	Team                string `json:"team"`
	User                string `json:"user"`
	TeamID              string `json:"team_id"`
	EnterpriseID        string `json:"enterprise_id"`
	UserID              string `json:"user_id"`
	BotID               string `json:"bot_id"`
	IsEnterpriseInstall bool   `json:"is_enterprise_install"`
	AppID               string `json:"app_id"`
}

func (a authAnswer) install() Install {
	return Install{
		TeamID:       a.TeamID,
		EnterpriseID: a.EnterpriseID,
		OrgLevel:     a.IsEnterpriseInstall,
		BotUserID:    a.UserID,
		BotID:        a.BotID,
	}
}

// authTest calls auth.test with token and returns its answer and headers.
//
// slack-go's AuthTest does not return is_enterprise_install, so this call
// is made directly.
func (c *Client) authTest(ctx context.Context, token string) (authAnswer, http.Header, error) {
	var a authAnswer
	h, err := c.callWith(ctx, "auth.test", token, &a)
	return a, h, err
}

// callWith calls a Web API method that takes no arguments, with token in the
// Authorization header, and decodes a successful answer into out. Slack's
// refusal is returned as a slack.SlackErrorResponse, so that errorCode and
// IsRefused read it. No error holds the token.
func (c *Client) callWith(ctx context.Context, method, token string, out any) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiURL+method, strings.NewReader(""))
	if err != nil {
		return nil, wrap(method, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.calls.Do(req)
	if err != nil {
		return nil, wrap(method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, wrap(method, slack.StatusCodeError{Code: resp.StatusCode, Status: resp.Status})
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, wrap(method, err)
	}
	var status struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &status); err != nil {
		return nil, wrap(method, fmt.Errorf("decoding the answer: %w", err))
	}
	if !status.OK {
		return nil, wrap(method, slack.SlackErrorResponse{Err: status.Error})
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return nil, wrap(method, fmt.Errorf("decoding the answer: %w", err))
		}
	}
	return resp.Header, nil
}

// Install returns the install model CheckInstall found, or the zero value
// if it has not succeeded.
func (c *Client) Install() Install {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.install
}

// CheckApp reads the Slack App's ID with bots.info, for the bot that
// CheckInstall found, and keeps it. auth.test does not give it. With the
// app's ID and the workspace's, a link to the user's settings page is sent
// as a link that opens the app's Home tab. Without them it is sent as text.
func (c *Client) CheckApp(ctx context.Context) (string, error) {
	bot, err := c.checkBot(ctx)
	return bot.AppID, err
}

// Workspace is a Slack workspace.
type Workspace struct {
	ID   string
	Name string
}

// workspacesPage is how many workspaces each call to auth.teams.list asks
// for.
const workspacesPage = 100

// Workspaces lists the workspaces the bot token can reach, with
// auth.teams.list, page by page. For an org-level install these are the
// workspaces the app has been added to.
func (c *Client) Workspaces(ctx context.Context) ([]Workspace, error) {
	var all []Workspace
	p := slack.ListTeamsParameters{Limit: workspacesPage}
	for {
		teams, next, err := c.api.ListTeamsContext(ctx, p)
		if err != nil {
			return nil, wrap("auth.teams.list", err)
		}
		for _, t := range teams {
			all = append(all, Workspace{ID: t.ID, Name: t.Name})
		}
		if next == "" {
			return all, nil
		}
		p.Cursor = next
	}
}

// checkBot does CheckApp's work, and returns all bots.info says about the bot.
func (c *Client) checkBot(ctx context.Context) (slack.Bot, error) {
	inst := c.Install()
	if inst.BotID == "" {
		return slack.Bot{}, errors.New("slack: bots.info: the bot's ID is not known, because auth.test has not succeeded")
	}
	p := slack.GetBotInfoParameters{Bot: inst.BotID}
	if inst.OrgLevel {
		// An org-level token must name the organisation the bot is in.
		p.TeamID = inst.EnterpriseID
	}
	bot, err := c.api.GetBotInfoContext(ctx, p)
	if err != nil {
		return slack.Bot{}, wrap("bots.info", err)
	}
	if bot.AppID == "" {
		return slack.Bot{}, errors.New("slack: bots.info: the answer names no app")
	}
	c.mu.Lock()
	c.appID = bot.AppID
	c.mu.Unlock()
	return *bot, nil
}

// homeURL is Slack's deep link to the app's Home tab in the install's
// workspace, or empty if the app's ID or the workspace is not known. An
// org-level install has no one workspace, so it has no link.
func (c *Client) homeURL() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	// auth.test may name a team for an org-level install, but it is not a
	// workspace the user is known to be in.
	if c.appID == "" || c.install.TeamID == "" || c.install.OrgLevel {
		return ""
	}
	return "slack://app?team=" + url.QueryEscape(c.install.TeamID) + "&id=" + url.QueryEscape(c.appID) + "&tab=home"
}

// profileURL is Slack's deep link to a user's profile in the install's
// workspace, or empty if the workspace is not known, as for an org-level
// install.
func (c *Client) profileURL(u chat.User) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.install.TeamID == "" || c.install.OrgLevel || u.ID == "" {
		return ""
	}
	return "slack://user?team=" + url.QueryEscape(c.install.TeamID) + "&id=" + url.QueryEscape(u.ID)
}

// withDeepLinks gives msg with each link to the user's settings page made a
// link to the app's Home tab, and each profile a link to the user's, or text
// when there is no link to make. msg itself is not changed.
func (c *Client) withDeepLinks(msg chat.Message) chat.Message {
	home := c.homeURL()
	deep := func(s chat.Span) bool { return s.Kind == chat.SpanSettings || s.Kind == chat.SpanProfile }
	resolve := func(line chat.Line) chat.Line {
		if !slices.ContainsFunc(line, deep) {
			return line
		}
		out := slices.Clone(line)
		for i, s := range out {
			if !deep(s) {
				continue
			}
			u := home
			if s.Kind == chat.SpanProfile {
				u = c.profileURL(s.User)
			}
			if u == "" {
				out[i] = chat.Span{Kind: chat.SpanText, Text: s.Text, Strong: s.Strong}
			} else {
				out[i] = chat.Span{Kind: chat.SpanLink, Text: s.Text, Strong: s.Strong, URL: u}
			}
		}
		return out
	}
	lines := func(ls []chat.Line) []chat.Line {
		if ls == nil {
			return nil
		}
		out := make([]chat.Line, len(ls))
		for i, l := range ls {
			out[i] = resolve(l)
		}
		return out
	}
	if msg.Card != nil {
		card := *msg.Card
		card.Title, card.Subtitle, card.Body = resolve(card.Title), resolve(card.Subtitle), lines(card.Body)
		msg.Card = &card
	}
	msg.Summary, msg.Callout = resolve(msg.Summary), resolve(msg.Callout)
	msg.Lines, msg.SmallPrint = lines(msg.Lines), lines(msg.SmallPrint)
	return msg
}

// A message reference on Slack is the channel's ID and the message's
// timestamp, joined by refSep. Neither contains it.
const refSep = "/"

func makeRef(channel, ts string) chat.MessageRef {
	return chat.MessageRef(channel + refSep + ts)
}

// parseRef splits a reference made by makeRef. A reference that is not one
// is a permanent error, since no retry can make it one.
func parseRef(ref chat.MessageRef) (channel, ts string, err error) {
	channel, ts, ok := strings.Cut(string(ref), refSep)
	if !ok || channel == "" || ts == "" {
		return "", "", chat.Permanent(fmt.Errorf("slack: %q is not a message reference", ref))
	}
	return channel, ts, nil
}

// messageOptions are the options for sending msg: its markup, its blocks if
// it has any, and no unfurling of links.
func messageOptions(msg chat.Message) []slack.MsgOption {
	opts := []slack.MsgOption{
		slack.MsgOptionText(render(msg), false),
		slack.MsgOptionDisableLinkUnfurl(),
		slack.MsgOptionDisableMediaUnfurl(),
	}
	if b := blocks(msg); len(b) > 0 {
		opts = append(opts, slack.MsgOptionBlocks(b...))
	}
	return opts
}

// post calls chat.postMessage and returns the reference to the new message,
// in the channel Slack answers with.
func (c *Client) post(ctx context.Context, channel string, opts ...slack.MsgOption) (chat.MessageRef, error) {
	ch, ts, err := c.api.PostMessageContext(ctx, channel, opts...)
	if err != nil {
		return "", wrap("chat.postMessage", err)
	}
	return makeRef(ch, ts), nil
}

// DM sends a direct message to the user's ID. The reference holds the DM
// conversation Slack answers with, so that Edit can find the message.
func (c *Client) DM(ctx context.Context, to chat.User, msg chat.Message) (chat.MessageRef, error) {
	return c.post(ctx, to.ID, messageOptions(c.withDeepLinks(msg))...)
}

// Post posts a message in a channel.
func (c *Client) Post(ctx context.Context, to chat.Channel, msg chat.Message) (chat.MessageRef, error) {
	return c.post(ctx, to.ID, messageOptions(c.withDeepLinks(msg))...)
}

// Reply replies in the message's thread, and with alsoInChannel sends the
// reply to the channel too.
func (c *Client) Reply(ctx context.Context, to chat.MessageRef, msg chat.Message, alsoInChannel bool) (chat.MessageRef, error) {
	channel, ts, err := parseRef(to)
	if err != nil {
		return "", err
	}
	opts := append(messageOptions(c.withDeepLinks(msg)), slack.MsgOptionTS(ts))
	if alsoInChannel {
		opts = append(opts, slack.MsgOptionBroadcast())
	}
	return c.post(ctx, channel, opts...)
}

// maxText is how many characters of text Slack's chat.update takes, and
// chat.postMessage takes without splitting the message in several.
const maxText = 4000

// Edit replaces a message's text, and its blocks: an edit with none removes
// any the message had. The text of a message with blocks, which stands in for
// them, is cut to what an edit takes.
func (c *Client) Edit(ctx context.Context, ref chat.MessageRef, msg chat.Message) error {
	channel, ts, err := parseRef(ref)
	if err != nil {
		return err
	}
	msg = c.withDeepLinks(msg)
	text, b := render(msg), blocks(msg)
	if len(b) > 0 && utf8.RuneCountInString(text) > maxText {
		text = fitLines(msg.AllLines(), maxText)
	}
	_, _, _, err = c.api.UpdateMessageContext(ctx, channel, ts,
		slack.MsgOptionText(text, false), slack.MsgOptionBlocks(b...))
	return wrap("chat.update", err)
}

// reactScope is the bot scope React needs. No other call needs it.
const reactScope = "reactions:write"

// React adds a reaction, named without colons. A reaction that is already
// there counts as added. When the token lacks the scope, the error is marked as
// lacking an access, and names the scope that Slack asks for.
func (c *Client) React(ctx context.Context, ref chat.MessageRef, name string) error {
	channel, ts, err := parseRef(ref)
	if err != nil {
		return err
	}
	err = c.api.AddReactionContext(ctx, name, slack.NewRefToMessage(channel, ts))
	switch errorCode(err) {
	case "already_reacted":
		return nil
	case "missing_scope":
		e, _ := errors.AsType[slack.SlackErrorResponse](err)
		return chat.NoAccess(fmt.Errorf("%w: the Slack App needs the bot scope %s, and must be reinstalled after it is added",
			wrap("reactions.add", err), cmp.Or(e.Needed, reactScope)))
	}
	return wrap("reactions.add", err)
}

// PublishHome publishes view as the user's App Home tab, in place of what
// was there.
func (c *Client) PublishHome(ctx context.Context, u chat.User, view slack.HomeTabViewRequest) error {
	view.Type = slack.VTHomeTab
	_, err := c.api.PublishViewContext(ctx, slack.PublishViewContextRequest{UserID: u.ID, View: view})
	return wrap("views.publish", err)
}

// OpenView opens a modal with the trigger of a command or a button press, and
// returns its view ID. A trigger works once and lasts 3 seconds.
func (c *Client) OpenView(ctx context.Context, trigger string, view slack.ModalViewRequest) (string, error) {
	view.Type = slack.VTModal
	resp, err := c.api.OpenViewContext(ctx, trigger, view)
	if err != nil {
		return "", wrap("views.open", err)
	}
	return resp.ID, nil
}

// PushView puts a modal on top of the one whose button gave the trigger, and
// returns its view ID.
func (c *Client) PushView(ctx context.Context, trigger string, view slack.ModalViewRequest) (string, error) {
	view.Type = slack.VTModal
	resp, err := c.api.PushViewContext(ctx, trigger, view)
	if err != nil {
		return "", wrap("views.push", err)
	}
	return resp.ID, nil
}

// UpdateView replaces an open modal, named by its view ID.
func (c *Client) UpdateView(ctx context.Context, viewID string, view slack.ModalViewRequest) error {
	view.Type = slack.VTModal
	_, err := c.api.UpdateViewContext(ctx, view, "", "", viewID)
	return wrap("views.update", err)
}

// UpdateExternalView replaces an open modal, named by the external ID it was
// given. IsViewGone reports the error for a view that is not open, which one
// given in the answer to a submission is not until Slack has taken the answer.
func (c *Client) UpdateExternalView(ctx context.Context, externalID string, view slack.ModalViewRequest) error {
	view.Type = slack.VTModal
	_, err := c.api.UpdateViewContext(ctx, view, externalID, "", "")
	return wrap("views.update", err)
}

// DisplayName gives the user's display name, or their real name if they
// have none, or their user name.
func (c *Client) DisplayName(ctx context.Context, u chat.User) (string, error) {
	info, err := c.api.GetUserInfoContext(ctx, u.ID)
	if err != nil {
		return "", wrap("users.info", err)
	}
	for _, name := range []string{info.Profile.DisplayName, info.Profile.RealName, info.RealName, info.Name} {
		if name != "" {
			return name, nil
		}
	}
	return u.ID, nil
}

// Handle gives the user's Slack user name, with an @. It is the name field of
// users.info. Slack says it can change, and does not guarantee that it is
// unique. The display name and the real name are never used, since anyone can
// set theirs to another person's. Without a user name, or with one that holds
// characters that do not print, which could hide or reverse the text around
// it, the handle is the user's ID.
func (c *Client) Handle(ctx context.Context, u chat.User) (string, error) {
	info, err := c.api.GetUserInfoContext(ctx, u.ID)
	if err != nil {
		return "", wrap("users.info", err)
	}
	return handle(u.ID, info.Name), nil
}

// handle is the handle of the user with the ID, from the name field of Slack's
// user object, as Handle describes.
func handle(id, name string) string {
	unprintable := func(r rune) bool { return !unicode.IsPrint(r) }
	if name == "" || strings.ContainsFunc(name, unprintable) {
		return id
	}
	return "@" + name
}

// unknownUserCodes are Slack's answers to users.info about a user that it does
// not know or does not show to the bot. The bot of another workspace gets them
// for everyone.
var unknownUserCodes = map[string]bool{"user_not_found": true, "user_not_visible": true}

// Account asks Slack about a user with users.info. The account is deactivated only
// if Slack gives the user and says that they are deleted, which is what the
// user_change event says of someone who was deactivated.
func (c *Client) Account(ctx context.Context, u chat.User) (a chat.Account, known bool, err error) {
	info, err := c.api.GetUserInfoContext(ctx, u.ID)
	if unknownUserCodes[errorCode(err)] {
		return chat.Account{}, false, nil
	}
	if err != nil {
		return chat.Account{}, false, wrap("users.info", err)
	}
	return chat.Account{Handle: handle(u.ID, info.Name), Deactivated: info.Deleted}, true, nil
}

// membershipScopes are the bot scopes CanPost needs: channels:read for public
// channels and groups:read for private ones. They read a channel's
// information and members, never its messages.
var membershipScopes = []string{"channels:read", "groups:read"}

// CanPost asks Slack with conversations.info whether the bot is a member of
// the channel. A channel Slack does not find for the bot is one it is not in,
// since a private channel is hidden from a bot that was never invited. Any
// other failure is an error. When the token lacks a scope, as it does when
// the app was not reinstalled after the scopes were added, the error names
// the scopes to add.
func (c *Client) CanPost(ctx context.Context, ch chat.Channel) (bool, error) {
	_, member, err := c.Membership(ctx, ch)
	return member, err
}

// Membership is CanPost with the channel's name, without its #. The name is
// empty for a channel the bot cannot see.
func (c *Client) Membership(ctx context.Context, ch chat.Channel) (name string, member bool, err error) {
	info, err := c.api.GetConversationInfoContext(ctx, &slack.GetConversationInfoInput{ChannelID: ch.ID})
	switch code := errorCode(err); {
	case code == "channel_not_found":
		return "", false, nil
	case code == "missing_scope":
		return "", false, fmt.Errorf("%w: the Slack App needs the bot scopes %s, and must be reinstalled after they are added",
			wrap("conversations.info", err), strings.Join(membershipScopes, " and "))
	case err != nil:
		return "", false, wrap("conversations.info", err)
	}
	return info.Name, info.IsMember, nil
}

// joinScope is the bot scope Join needs. It lets the bot join public
// channels only.
const joinScope = "channels:join"

// groupsScope is the bot scope that lists the workspace's user groups. No call
// needs it yet. PullCue asks for it so that a channel rule can offer user
// groups to ping later without every Slack App being installed again.
const groupsScope = "usergroups:read"

// Join makes the bot a member of a public channel with conversations.join.
// Slack answers ok for a channel the bot is already in. Nobody but a member
// can bring it into a private one. When the token lacks the scope, the error
// names it, as CanPost's does.
func (c *Client) Join(ctx context.Context, ch chat.Channel) error {
	_, _, _, err := c.api.JoinConversationContext(ctx, ch.ID)
	if errorCode(err) == "missing_scope" {
		return fmt.Errorf("%w: the Slack App needs the bot scope %s, and must be reinstalled after it is added",
			wrap("conversations.join", err), joinScope)
	}
	return wrap("conversations.join", err)
}
