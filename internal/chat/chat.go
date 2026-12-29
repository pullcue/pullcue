// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package chat describes sending to a chat platform as the features see it:
// who and where to send to, what a message is made of, and the operations a
// platform provides. It has no code that talks to anything. The Slack
// implementation is in slackapp.
package chat

import (
	"context"
	"errors"
	"strings"
	"time"
)

// User names a person on the chat platform. Both values are the platform's
// own. The rest of PullCue only stores and compares them.
type User struct {
	// Tenant is the platform's unit that a user ID is unique within.
	Tenant string `json:"tenant"`
	// ID is the user's ID within the tenant.
	ID string `json:"id"`
}

// Group names a group of people on the chat platform who can be mentioned
// together.
type Group struct {
	ID string `json:"id"`
}

// Channel names a channel on the chat platform.
type Channel struct {
	ID string `json:"id"`
}

// MessageRef is whatever the platform needs to find a sent message again.
// Only the platform reads it. PullCue stores it and hands it back to reply
// to, edit or react to the message.
type MessageRef string

// Sender sends messages on the chat platform. Every error says, through
// IsPermanent, whether trying again could help. Of one that is not permanent,
// IsRateLimited, IsUnclear and LacksAccess say more.
type Sender interface {
	// DM sends a direct message to a user.
	DM(ctx context.Context, to User, msg Message) (MessageRef, error)
	// Post posts a message in a channel.
	Post(ctx context.Context, to Channel, msg Message) (MessageRef, error)
	// Reply replies to a message, in its thread on a platform that has
	// threads. With alsoInChannel the reply is shown in the channel too.
	Reply(ctx context.Context, to MessageRef, msg Message, alsoInChannel bool) (MessageRef, error)
	// Edit replaces a message's content.
	Edit(ctx context.Context, ref MessageRef, msg Message) error
	// React adds the named reaction to a message. Adding one that is already
	// there succeeds.
	React(ctx context.Context, ref MessageRef, name string) error
}

// Directory answers questions about users and channels, and brings the bot
// into a channel.
type Directory interface {
	// DisplayName gives the name the platform shows for a user.
	// Users choose it themselves, and two can have the same one, so it does
	// not say which account a user is.
	DisplayName(ctx context.Context, u User) (string, error)
	// Handle gives the platform's own name for a user's account, written as
	// the platform writes it, such as @dev, or the user's ID if there is no
	// such name. It is never the display name. An error means the platform
	// could not be asked.
	Handle(ctx context.Context, u User) (string, error)
	// Account gives what the platform says of a user's account. known is false
	// if the platform answers that it has no such user to show to the bot, which
	// does not mean that the account was deactivated. An error says, through
	// IsRateLimited, whether the platform took the question.
	Account(ctx context.Context, u User) (a Account, known bool, err error)
	// CanPost says whether the bot can post in a channel: whether it is a
	// member. An error means the platform could not tell.
	CanPost(ctx context.Context, c Channel) (bool, error)
	// Join makes the bot a member of a channel. Joining one it is already in
	// succeeds, and so does joining any on a platform where a bot needs no
	// membership to post. An error says, through IsPermanent, whether trying
	// again could help.
	Join(ctx context.Context, c Channel) error
}

// Account is what the platform says of a user's account.
type Account struct {
	// Handle is what Directory.Handle gives for the user.
	Handle string
	// Deactivated is true if the platform says that the account has been
	// deactivated.
	Deactivated bool
}

// UserGroup is what the platform says of a group of people that can be
// mentioned.
type UserGroup struct {
	Group Group
	// Handle is what a person types to mention the group, as the platform writes
	// it, such as @payments-duty.
	Handle string
	// Name is the group's longer name, such as Payments on call.
	Name string
	// Disabled is true if the platform says that the group has been disabled. A
	// mention of it notifies nobody.
	Disabled bool
}

// Message is a message with no platform's markup in it: lines made of spans.
// The platform renders it.
type Message struct {
	// Summary, if not empty, is one line of text above the card that names
	// what the message is about, so that a reply to it can be shown as one to
	// that. Where the card is shown as lines, it takes the place of the
	// card's title, which says the same.
	Summary Line
	// Callout, if not empty, is one line shown under the summary, above the
	// card and outside it, that calls on someone to look.
	Callout Line
	// Card, if there is one, is what the message is about, shown first. A
	// platform with cards shows it as one, and Lines below it as details. One
	// without shows its lines first, as more lines.
	Card  *Card
	Lines []Line
	// Small marks a message with no card that a platform should show in small
	// print, such as a note on an earlier message.
	Small bool
	// SmallPrint, if there is any, is shown after the card and the lines, set
	// apart from them and smaller where the platform can.
	SmallPrint []Line
	// Buttons, if there are any, are shown after the rest. A message edited
	// to one with no buttons loses those it had.
	Buttons []Button
}

// Button is a button in a message. A press reaches the chat platform's
// handler with the button's ID and value, and the reference of the message
// it is in.
type Button struct {
	// ID says what the button does.
	ID string
	// Label is the button's text.
	Label string
	// Value names what the button acts on.
	Value string
	// Primary marks the button a platform should show as the main one.
	Primary bool
}

// Card presents one item, such as a pull request: a title and a subtitle,
// each one line, a body of lines, a quotation, and an icon, each optional. A
// platform may cut long ones short, and show the subtitle without links or bold.
type Card struct {
	Title    Line
	Subtitle Line
	Body     []Line
	// Quote, if not empty, is text that someone else wrote, shown after the body
	// and set apart as a quotation. It is shown as it is: nothing in it is
	// markup, a link or a mention. It may have several lines.
	Quote string
	// Icon, if not empty, is shown beside the title, where the platform has
	// a picture for it.
	Icon Icon
	// Collapsed shows the card closed, with only its title, subtitle and icon
	// to see until the reader opens it, where the platform can.
	Collapsed bool
	// Flat shows the card as text with no frame around it, to take less room:
	// the message's summary with the icon before it, and the body as a
	// quotation. The title, the subtitle and Quote are not shown.
	Flat bool
}

// Icon names a picture a card can show.
type Icon string

// The icons.
const (
	// IconReviewRequested is a pull request that is open for review.
	IconReviewRequested Icon = "review-requested"
	// IconReviewDismissed is a pull request that needs another review, because
	// an approval was dismissed.
	IconReviewDismissed Icon = "review-dismissed"
	// IconMerged is a pull request that has merged.
	IconMerged Icon = "merged"
	// IconClosed is a pull request that was closed without merging.
	IconClosed Icon = "closed"
	// IconApproved is a pull request that is fully approved.
	IconApproved Icon = "approved"
	// IconChecksFailed is a pull request whose checks failed.
	IconChecksFailed Icon = "checks-failed"
	// IconWorkflowFailed is a workflow that failed after a pull request
	// merged.
	IconWorkflowFailed Icon = "workflow-failed"
	// IconChangesRequested is a pull request a reviewer has asked to change.
	IconChangesRequested Icon = "changes-requested"
	// IconSubscribe is an offer to subscribe to a repository.
	IconSubscribe Icon = "subscribe"
)

// lines gives the card's lines that are not empty, in order, and then the lines
// of its quotation, each after "> ".
func (c *Card) lines() []Line {
	if c == nil {
		return nil
	}
	var out []Line
	for _, l := range append([]Line{c.Title, c.Subtitle}, c.Body...) {
		if len(l) > 0 {
			out = append(out, l)
		}
	}
	if c.Quote != "" {
		for l := range strings.Lines(c.Quote) {
			out = append(out, Line{Text(strings.TrimRight("> "+l, " \r\n"))})
		}
	}
	return out
}

// AllLines gives the message as lines alone: the summary, the callout, the
// card's, the message's, then the small print after an empty line. It is how a
// platform with no cards shows the message.
func (m Message) AllLines() []Line {
	var out []Line
	card := m.Card
	if len(m.Summary) > 0 {
		out = append(out, m.Summary)
		if card != nil {
			untitled := *card
			untitled.Title = nil
			card = &untitled
		}
	}
	if len(m.Callout) > 0 {
		out = append(out, m.Callout)
	}
	out = append(append(out, card.lines()...), m.Lines...)
	if len(m.SmallPrint) > 0 && len(out) > 0 {
		out = append(out, Line{Text("")})
	}
	return append(out, m.SmallPrint...)
}

// Line is one line of a message.
type Line []Span

// SpanKind says what a span is.
type SpanKind int

// The kinds of span.
const (
	// SpanText is plain text.
	SpanText SpanKind = iota
	// SpanLink is a link with text.
	SpanLink
	// SpanUser mentions a user.
	SpanUser
	// SpanGroup mentions a group of people.
	SpanGroup
	// SpanChannel mentions a channel.
	SpanChannel
	// SpanSettings is a link to the user's own settings page in the chat
	// app, showing text. A platform that cannot link to one shows the text.
	SpanSettings
	// SpanProfile names a user without notifying them, linking to their
	// profile in the chat app. A platform that cannot link to one shows the
	// text.
	SpanProfile
	// SpanCode is text shown as code, such as a branch or a label.
	SpanCode
	// SpanImage is a small picture. Only the Lines of a small message,
	// or below a card, show one, where the platform can. Elsewhere it is left
	// out.
	SpanImage
	// SpanIcon is one of the icons, shown as SpanImage is.
	SpanIcon
	// SpanAgo is how long ago a time was, such as "3 minutes ago", which the
	// platform keeps up to date. One that cannot shows the time itself.
	SpanAgo
)

// Span is one piece of a line. Build one with Text, Strong, Link,
// MentionUser, MentionGroup, MentionChannel, SettingsLink, Profile, Code, Image,
// IconImage or Ago.
type Span struct {
	Kind SpanKind
	// Text is the text, a link's text, or the words that stand in for an
	// image.
	Text string
	// Strong text is shown in bold, where the platform can.
	Strong bool
	// Time is the time a SpanAgo counts from.
	Time time.Time
	// URL is a link's target, or where an image is.
	URL string
	// Icon is the icon a SpanIcon shows.
	Icon Icon
	// User is the user a mention or a profile link names.
	User User
	// Group is the group a mention names.
	Group Group
	// Channel is the channel a mention names.
	Channel Channel
}

// Text is a span of plain text.
func Text(s string) Span { return Span{Kind: SpanText, Text: s} }

// Strong is a span of plain text shown in bold.
func Strong(s string) Span { return Span{Kind: SpanText, Text: s, Strong: true} }

// Link is a link to url showing text. Empty text shows the URL.
func Link(url, text string) Span { return Span{Kind: SpanLink, URL: url, Text: text} }

// MentionUser is a mention of a user.
func MentionUser(u User) Span { return Span{Kind: SpanUser, User: u} }

// MentionGroup is a mention of a group of people.
func MentionGroup(g Group) Span { return Span{Kind: SpanGroup, Group: g} }

// MentionChannel is a mention of a channel.
func MentionChannel(c Channel) Span { return Span{Kind: SpanChannel, Channel: c} }

// SettingsLink is a link to the user's own settings page in the chat app,
// where they manage what PullCue sends them, showing text.
func SettingsLink(text string) Span { return Span{Kind: SpanSettings, Text: text} }

// Profile names a user with text, linked to their profile in the chat app.
// Unlike a mention, it does not notify them.
func Profile(u User, text string) Span { return Span{Kind: SpanProfile, User: u, Text: text} }

// Code is a span of text shown as code.
func Code(s string) Span { return Span{Kind: SpanCode, Text: s} }

// Image is the small picture at url. alt says what it shows.
func Image(url, alt string) Span { return Span{Kind: SpanImage, URL: url, Text: alt} }

// IconImage is an icon shown in a line.
func IconImage(i Icon) Span { return Span{Kind: SpanIcon, Icon: i} }

// Ago is how long ago t was. Its text is the time itself, to the minute in UTC.
func Ago(t time.Time) Span {
	return Span{Kind: SpanAgo, Time: t, Text: t.UTC().Format("2 Jan 2006 15:04 UTC")}
}

// NewMessage returns a message with the given lines.
func NewMessage(lines ...Line) Message { return Message{Lines: lines} }

// PlainText gives the message's text with no markup, one line per line, the
// card's first. A link gives its text, or its URL if it has none, and a link
// to the settings page its text. A mention gives @ or # and the ID, since the
// message holds no name for it. An image is left out.
func (m Message) PlainText() string {
	var b strings.Builder
	for i, line := range m.AllLines() {
		if i > 0 {
			b.WriteByte('\n')
		}
		for _, s := range line {
			switch s.Kind {
			case SpanLink:
				if s.Text != "" {
					b.WriteString(s.Text)
				} else {
					b.WriteString(s.URL)
				}
			case SpanUser:
				b.WriteString("@" + s.User.ID)
			case SpanGroup:
				b.WriteString("@" + s.Group.ID)
			case SpanChannel:
				b.WriteString("#" + s.Channel.ID)
			case SpanImage, SpanIcon:
			default:
				b.WriteString(s.Text)
			}
		}
	}
	return b.String()
}

// permanentError marks an error that trying again cannot fix.
type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Permanent marks err as one that trying again cannot fix, such as a deleted
// channel or a message the platform refuses. A nil err stays nil.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

// IsPermanent reports whether err, or an error it wraps, was marked with
// Permanent. Any other error may succeed if tried again.
func IsPermanent(err error) bool {
	_, ok := errors.AsType[*permanentError](err)
	return ok
}

// rateLimitedError marks an error with how long the platform asks to wait.
type rateLimitedError struct {
	err  error
	wait time.Duration
}

func (e *rateLimitedError) Error() string { return e.err.Error() }
func (e *rateLimitedError) Unwrap() error { return e.err }

// RateLimited marks err as the platform not taking a request because too many of
// its kind were made. wait is how long it asks not to be sent another of that
// kind, or zero if it does not say. A nil err stays nil.
func RateLimited(err error, wait time.Duration) error {
	if err == nil {
		return nil
	}
	return &rateLimitedError{err: err, wait: max(wait, 0)}
}

// IsRateLimited reports whether err, or an error it wraps, was marked with
// RateLimited, and the wait it was marked with.
func IsRateLimited(err error) (wait time.Duration, limited bool) {
	e, ok := errors.AsType[*rateLimitedError](err)
	if !ok {
		return 0, false
	}
	return e.wait, true
}

// unclearError marks an error that leaves open whether the request was carried
// out.
type unclearError struct{ err error }

func (e *unclearError) Error() string { return e.err.Error() }
func (e *unclearError) Unwrap() error { return e.err }

// Unclear marks err as the platform's answer to a request that failed inside the
// platform and may have been carried out all the same. An error with no answer
// from the platform in it, such as a timeout, is not marked. A nil err stays nil.
func Unclear(err error) error {
	if err == nil {
		return nil
	}
	return &unclearError{err: err}
}

// IsUnclear reports whether err, or an error it wraps, was marked with Unclear.
func IsUnclear(err error) bool {
	_, ok := errors.AsType[*unclearError](err)
	return ok
}

// noAccessError marks an error that is about an access one kind of request needs.
type noAccessError struct{ err error }

func (e *noAccessError) Error() string { return e.err.Error() }
func (e *noAccessError) Unwrap() error { return e.err }

// NoAccess marks err as the platform refusing a kind of request because PullCue
// was not given an access that the other kinds do not need. A nil err stays nil.
func NoAccess(err error) error {
	if err == nil {
		return nil
	}
	return &noAccessError{err: err}
}

// LacksAccess reports whether err, or an error it wraps, was marked with
// NoAccess.
func LacksAccess(err error) bool {
	_, ok := errors.AsType[*noAccessError](err)
	return ok
}
