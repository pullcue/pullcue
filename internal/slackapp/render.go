package slackapp

import (
	"strings"
	"unicode/utf8"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
)

// escaper escapes the three characters Slack's markup gives a meaning to.
var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// urlEscaper also encodes |, which would end a link's URL early.
var urlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "|", "%7C")

// render turns a message into Slack's markup: text escaped, bold text in
// asterisks, links as <url|text>, mentions as <@U…> and <#C…>, one line per
// line, a card's lines first. It is the whole of a message without a card,
// and the text Slack shows in notifications for one with a card.
func render(m chat.Message) string {
	lines := m.AllLines()
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = renderLine(line)
	}
	return strings.Join(out, "\n")
}

// renderLine renders one line as render does.
func renderLine(line chat.Line) string {
	var b strings.Builder
	for _, s := range line {
		switch s.Kind {
		case chat.SpanLink:
			b.WriteString("<" + urlEscaper.Replace(s.URL))
			if s.Text != "" {
				b.WriteString("|" + escaper.Replace(s.Text))
			}
			b.WriteString(">")
		case chat.SpanUser:
			b.WriteString("<@" + escaper.Replace(s.User.ID) + ">")
		case chat.SpanChannel:
			b.WriteString("<#" + escaper.Replace(s.Channel.ID) + ">")
		default:
			if s.Strong && strings.TrimSpace(s.Text) != "" {
				b.WriteString("*" + escaper.Replace(s.Text) + "*")
			} else {
				b.WriteString(escaper.Replace(s.Text))
			}
		}
	}
	return b.String()
}

// Slack's limits, in characters: on a container's title and subtitle, which
// Pull Cue applies to a rich text title too, on a section's text and a
// context block's texts, on the number of texts in a context block, and on a
// button's label.
const (
	maxCardTitle    = 150
	maxCardBody     = 3000
	maxContextText  = 3000
	maxContextItems = 10
	maxButtonLabel  = 75
)

// iconURLs are the pictures for a card's icons.
var iconURLs = map[chat.Icon]string{
	chat.IconApproved:         "https://pullcue.dev/assets/approved-pull-request-solid-green.png",
	chat.IconChecksFailed:     "https://pullcue.dev/assets/pr-checks-failed-solid-red.png",
	chat.IconWorkflowFailed:   "https://pullcue.dev/assets/merged-workflow-failed-solid-slate.png",
	chat.IconChangesRequested: "https://pullcue.dev/assets/pr-changes-required-solid-orange.png",
	chat.IconSubscribe:        "https://pullcue.dev/assets/subscribe-solid-teal.png",
}

// iconAlt is the alternative text for each icon's picture.
var iconAlt = map[chat.Icon]string{
	chat.IconApproved:         "Approved",
	chat.IconChecksFailed:     "Checks failed",
	chat.IconWorkflowFailed:   "Workflow failed",
	chat.IconChangesRequested: "Changes requested",
	chat.IconSubscribe:        "Subscribe",
}

// blocks lays out a message as blocks. A card is one container block, as
// cardBlock lays it out. Buttons are an actions block after the rest. Blocks
// take the place of the text, so a message with buttons and no card has its
// lines in a section first. A message with neither has no blocks, and is its
// text.
func blocks(m chat.Message) []slack.Block {
	var out []slack.Block
	switch {
	case m.Card != nil:
		out = append(out, cardBlock(m))
	case len(m.Buttons) > 0:
		if text := fitLines(m.Lines, maxCardBody); text != "" {
			out = append(out, slack.NewSectionBlock(
				slack.NewTextBlockObject(slack.MarkdownType, text, false, false), nil, nil))
		}
	}
	if len(m.Buttons) > 0 {
		out = append(out, actionsBlock(m.Buttons))
	}
	return out
}

// actionsBlock holds a message's buttons, the primary one styled so.
func actionsBlock(buttons []chat.Button) *slack.ActionBlock {
	elements := make([]slack.BlockElement, len(buttons))
	for i, b := range buttons {
		e := slack.NewButtonBlockElement(b.ID, b.Value,
			slack.NewTextBlockObject(slack.PlainTextType, plainFit(chat.Line{chat.Text(b.Label)}, maxButtonLabel), true, false))
		if b.Primary {
			e = e.WithStyle(slack.StylePrimary)
		}
		elements[i] = e
	}
	return slack.NewActionBlock("", elements...)
}

// cardBlock lays out a message's card as one container block: the card's
// title, as rich text, and its subtitle and icon as its header, then its
// body as a section, and the message's lines below a divider as a context
// block.
func cardBlock(m chat.Message) *slack.ContainerBlock {
	var children []slack.Block
	if body := fitLines(m.Card.Body, maxCardBody); body != "" {
		children = append(children, slack.NewSectionBlock(
			slack.NewTextBlockObject(slack.MarkdownType, body, false, false), nil, nil))
	}
	if items := contextItems(m.Lines); len(items) > 0 {
		if len(children) > 0 {
			children = append(children, slack.NewDividerBlock())
		}
		children = append(children, slack.NewContextBlock("", items...))
	}
	if len(children) == 0 {
		// A container needs a child block, so a card of a title alone is
		// sent as that.
		children = append(children, slack.NewSectionBlock(
			slack.NewTextBlockObject(slack.MarkdownType, " ", false, false), nil, nil))
	}
	c := slack.NewContainerBlock(children...)
	if t := richTitle(m.Card.Title); t != nil {
		c.RichTextTitle = t
	} else {
		title := plainFit(m.Card.Title, maxCardTitle)
		if title == "" {
			title = " "
		}
		c.Title = slack.NewTextBlockObject(slack.PlainTextType, title, true, false)
	}
	if sub := plainFit(m.Card.Subtitle, maxCardTitle); sub != "" {
		c.Subtitle = slack.NewTextBlockObject(slack.PlainTextType, sub, true, false)
	}
	if u, ok := iconURLs[m.Card.Icon]; ok {
		c.Icon = slack.NewImageBlockElement(u, iconAlt[m.Card.Icon])
	}
	return c
}

// richTitle is a card's title as rich text, which keeps its links, bold and
// mentions. It is nil for an empty title, or one too long for a container's
// title, which is sent as plain text instead and cut.
func richTitle(line chat.Line) *slack.RichTextBlock {
	if n := utf8.RuneCountInString(chat.NewMessage(line).PlainText()); n == 0 || n > maxCardTitle {
		return nil
	}
	elements := make([]slack.RichTextSectionElement, 0, len(line))
	for _, s := range line {
		var style *slack.RichTextSectionTextStyle
		if s.Strong {
			style = &slack.RichTextSectionTextStyle{Bold: true}
		}
		switch s.Kind {
		case chat.SpanLink:
			elements = append(elements, slack.NewRichTextSectionLinkElement(s.URL, s.Text, style))
		case chat.SpanUser:
			elements = append(elements, slack.NewRichTextSectionUserElement(s.User.ID, style))
		case chat.SpanChannel:
			elements = append(elements, slack.NewRichTextSectionChannelElement(s.Channel.ID, style))
		default:
			if s.Text != "" {
				elements = append(elements, slack.NewRichTextSectionTextElement(s.Text, style))
			}
		}
	}
	return slack.NewRichTextBlock("", slack.NewRichTextSection(elements...))
}

// plainFit is a line as plain text of at most max characters. One too long
// loses its end, which an ellipsis replaces.
func plainFit(line chat.Line, max int) string {
	plain := []rune(chat.NewMessage(line).PlainText())
	if len(plain) <= max {
		return string(plain)
	}
	return string(plain[:max-1]) + "…"
}

// fitLines renders lines, one per line, in at most max characters. The line
// that does not fit is cut as fit cuts it, and any after it are left out.
func fitLines(lines []chat.Line, max int) string {
	var b strings.Builder
	n := 0
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		sep := 0
		if n > 0 {
			sep = 1
		}
		room := max - n - sep
		if room <= 0 {
			break
		}
		s := fit(line, room)
		if sep > 0 {
			b.WriteString("\n")
		}
		b.WriteString(s)
		n += sep + utf8.RuneCountInString(s)
		if s != renderLine(line) {
			break
		}
	}
	return b.String()
}

// fit renders a line in at most max characters. One too long loses its
// markup and then its end, which an ellipsis replaces.
func fit(line chat.Line, max int) string {
	if s := renderLine(line); utf8.RuneCountInString(s) <= max {
		return s
	}
	plain := []rune(chat.NewMessage(line).PlainText())
	// Escaping lengthens the text, so cut until the escaped text fits.
	for n := min(len(plain), max); n > 0; n-- {
		s := escaper.Replace(string(plain[:n]))
		if n < len(plain) {
			s += "…"
		}
		if utf8.RuneCountInString(s) <= max {
			return s
		}
	}
	return "…"
}

// contextItems packs lines into the texts of a context block, joining lines
// while a text stays within Slack's limit. A line too long for one text is
// cut, and lines past the last text Slack allows are left out.
func contextItems(lines []chat.Line) []slack.MixedElement {
	var texts []string
	cur := ""
	for _, line := range lines {
		s := fit(line, maxContextText)
		switch {
		case cur == "":
			cur = s
		case utf8.RuneCountInString(cur)+1+utf8.RuneCountInString(s) <= maxContextText:
			cur += "\n" + s
		default:
			texts = append(texts, cur)
			cur = s
		}
	}
	if cur != "" {
		texts = append(texts, cur)
	}
	if len(texts) > maxContextItems {
		texts = texts[:maxContextItems]
	}
	items := make([]slack.MixedElement, len(texts))
	for i, t := range texts {
		items[i] = slack.NewTextBlockObject(slack.MarkdownType, t, false, false)
	}
	return items
}
