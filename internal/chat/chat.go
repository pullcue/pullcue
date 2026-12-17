// Package chat describes sending to a chat platform as the features see it:
// who and where to send to, what a message is made of, and the operations a
// platform provides. It has no code that talks to anything. The Slack
// implementation is in slackapp.
package chat

import (
	"context"
	"errors"
	"strings"
)

// User names a person on the chat platform. Both values are the platform's
// own. The rest of Pull Cue only stores and compares them.
type User struct {
	// Tenant is the platform's unit that a user ID is unique within.
	Tenant string `json:"tenant"`
	// ID is the user's ID within the tenant.
	ID string `json:"id"`
}

// Channel names a channel on the chat platform.
type Channel struct {
	ID string `json:"id"`
}

// MessageRef is whatever the platform needs to find a sent message again.
// Only the platform reads it. Pull Cue stores it and hands it back to reply
// to, edit or react to the message.
type MessageRef string

// Sender sends messages on the chat platform. Every error says, through
// IsPermanent, whether trying again could help.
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

// Directory answers questions about users and channels.
type Directory interface {
	// DisplayName gives the name the platform shows for a user.
	DisplayName(ctx context.Context, u User) (string, error)
	// CanPost says whether the bot can post in a channel: whether it is a
	// member. An error means the platform could not tell.
	CanPost(ctx context.Context, c Channel) (bool, error)
}

// Message is a message with no platform's markup in it: lines made of spans.
// The platform renders it.
type Message struct {
	// Card, if there is one, is what the message is about, shown first. A
	// platform with cards shows it as one, and Lines below it as details. One
	// without shows its lines first, as more lines.
	Card  *Card
	Lines []Line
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
// each one line, a body of lines, and an icon, each optional. A platform may
// cut long ones short, and show the subtitle without links or bold.
type Card struct {
	Title    Line
	Subtitle Line
	Body     []Line
	// Icon, if not empty, is shown beside the title, where the platform has
	// a picture for it.
	Icon Icon
}

// Icon names a picture a card can show.
type Icon string

// The icons.
const (
	// IconApproved is a pull request that is fully approved.
	IconApproved Icon = "approved"
	// IconChecksFailed is a pull request whose checks failed.
	IconChecksFailed Icon = "checks-failed"
	// IconWorkflowFailed is a workflow that failed after a pull request
	// merged.
	IconWorkflowFailed Icon = "workflow-failed"
	// IconChangesRequested is a pull request a reviewer has asked to change.
	// Nothing sends it yet.
	IconChangesRequested Icon = "changes-requested"
	// IconSubscribe is an offer to subscribe to a repository.
	IconSubscribe Icon = "subscribe"
)

// lines gives the card's lines that are not empty, in order.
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
	return out
}

// AllLines gives the message as lines alone: the card's, then the rest. It
// is how a platform with no cards shows the message.
func (m Message) AllLines() []Line {
	return append(m.Card.lines(), m.Lines...)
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
	// SpanChannel mentions a channel.
	SpanChannel
	// SpanSettings is a link to the user's own settings page in the chat
	// app, showing text. A platform that cannot link to one shows the text.
	SpanSettings
)

// Span is one piece of a line. Build one with Text, Strong, Link,
// MentionUser, MentionChannel or SettingsLink.
type Span struct {
	Kind SpanKind
	// Text is the text, or a link's text.
	Text string
	// Strong text is shown in bold, where the platform can.
	Strong bool
	// URL is a link's target.
	URL string
	// User is the user a mention names.
	User User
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

// MentionChannel is a mention of a channel.
func MentionChannel(c Channel) Span { return Span{Kind: SpanChannel, Channel: c} }

// SettingsLink is a link to the user's own settings page in the chat app,
// where they manage what Pull Cue sends them, showing text.
func SettingsLink(text string) Span { return Span{Kind: SpanSettings, Text: text} }

// NewMessage returns a message with the given lines.
func NewMessage(lines ...Line) Message { return Message{Lines: lines} }

// PlainText gives the message's text with no markup, one line per line, the
// card's first. A link gives its text, or its URL if it has none, and a link
// to the settings page its text. A mention gives @ or # and the ID, since the
// message holds no name for it.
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
			case SpanChannel:
				b.WriteString("#" + s.Channel.ID)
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
// channel. A nil err stays nil.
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
