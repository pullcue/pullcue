// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
)

// escaper escapes the three characters Slack's markup gives a meaning to.
var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// urlEscaper also encodes |, which would end a link's URL early.
var urlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "|", "%7C")

// codeEscaper escapes text shown as code, which a backtick would end early.
var codeEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "`", "'")

// render turns a message into Slack's markup: text escaped, bold text in
// asterisks, code in backticks, links as <url|text>, mentions as <@U…>,
// <!subteam^S…> and <#C…>, one line per line, the summary, the callout and a
// card's lines first. Images are left out. It is the whole of a message
// without blocks, and the text Slack shows in notifications for one with
// them.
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
			b.WriteString(userMarkup(s.User.ID))
		case chat.SpanGroup:
			b.WriteString(groupMarkup(s.Group.ID))
		case chat.SpanChannel:
			b.WriteString("<#" + escaper.Replace(s.Channel.ID) + ">")
		case chat.SpanCode:
			if strings.TrimSpace(s.Text) != "" {
				b.WriteString("`" + codeEscaper.Replace(s.Text) + "`")
			}
		case chat.SpanAgo:
			b.WriteString("<!date^" + strconv.FormatInt(s.Time.Unix(), 10) + "^{ago}|" + escaper.Replace(s.Text) + ">")
		case chat.SpanImage, chat.SpanIcon:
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

// userMarkup and groupMarkup mention a user and a user group.
func userMarkup(id string) string  { return "<@" + escaper.Replace(id) + ">" }
func groupMarkup(id string) string { return "<!subteam^" + escaper.Replace(id) + ">" }

// Slack's limits, in characters: on a container's title and subtitle, which
// PullCue applies to a rich text title too, on a section's text and a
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
	chat.IconReviewRequested:  "https://pullcue.dev/assets/pr-ready-for-review-solid-blue.png",
	chat.IconReviewDismissed:  "https://pullcue.dev/assets/pr-review-dismissed-solid-blue.png",
	chat.IconMerged:           "https://pullcue.dev/assets/pr-merged-solid-purple.png",
	chat.IconClosed:           "https://pullcue.dev/assets/pr-closed-without-merging-solid-grey.png",
	chat.IconApproved:         "https://pullcue.dev/assets/approved-pull-request-solid-green.png",
	chat.IconChecksFailed:     "https://pullcue.dev/assets/pr-checks-failed-solid-red.png",
	chat.IconWorkflowFailed:   "https://pullcue.dev/assets/merged-workflow-failed-solid-slate.png",
	chat.IconChangesRequested: "https://pullcue.dev/assets/pr-changes-required-solid-orange.png",
	chat.IconSubscribe:        "https://pullcue.dev/assets/subscribe-solid-teal.png",
}

// iconEmoji are the emoji for the icons of a flat card, whose text cannot hold a
// picture. They are the ones that the form of a rule has beside what they stand for.
var iconEmoji = map[chat.Icon]string{
	chat.IconReviewRequested: "👀",
	chat.IconReviewDismissed: "🔄",
	chat.IconApproved:        "✅",
	chat.IconMerged:          "🎉",
	chat.IconClosed:          "❌",
}

// iconAlt is the alternative text for each icon's picture.
var iconAlt = map[chat.Icon]string{
	chat.IconReviewRequested:  "Open for review",
	chat.IconReviewDismissed:  "Needs another review",
	chat.IconMerged:           "Merged",
	chat.IconClosed:           "Closed without merging",
	chat.IconApproved:         "Approved",
	chat.IconChecksFailed:     "Checks failed",
	chat.IconWorkflowFailed:   "Workflow failed",
	chat.IconChangesRequested: "Changes requested",
	chat.IconSubscribe:        "Subscribe",
}

// blocks lays out a message as blocks. A card is one container block, as
// cardBlock lays it out, with the message's summary, if it has one, in a rich
// text block above it: Slack names a thread by the text of its first message
// outside a container. The callout, if there is one, is a section between
// them, not rich text: Slack refuses a message whose rich text mentions a user
// group it does not know, and a section's text it takes as it is. A flat card is
// one section, as flatCard lays it out, and the message's lines are a context
// block after it: Slack leaves a gap between blocks, so there are few. Small print
// is a context block after those, and buttons are an actions block after the
// rest. Blocks take the place of the text, so a message with no card has its
// lines in a context block if it is small, and otherwise in sections if it has
// small print or buttons, or is too long for one text. Any other message has no
// blocks, and is its text.
func blocks(m chat.Message) []slack.Block {
	var out []slack.Block
	switch {
	case m.Card != nil && m.Card.Flat:
		out = append(out, flatCard(m))
		if items := contextItems(m.Lines); len(items) > 0 {
			out = append(out, slack.NewContextBlock("", items...))
		}
	case m.Card != nil:
		if len(m.Summary) > 0 {
			out = append(out, richText(m.Summary))
		}
		if len(m.Callout) > 0 {
			out = append(out, slack.NewSectionBlock(markup(fit(m.Callout, maxCardBody)), nil, nil))
		}
		out = append(out, cardBlock(m))
	case m.Small:
		out = append(out, slack.NewContextBlock("", contextItems(m.Lines)...))
	case len(m.SmallPrint) > 0 || len(m.Buttons) > 0 || utf8.RuneCountInString(render(m)) > maxText:
		for _, text := range packLines(m.Lines, maxCardBody) {
			// Expanded, so that Slack does not fold the end of a long one.
			out = append(out, slack.NewSectionBlock(
				markup(text), nil, nil, slack.SectionBlockOptionExpand(true)))
		}
	}
	if items := contextItems(m.SmallPrint); len(items) > 0 {
		out = append(out, slack.NewContextBlock("", items...))
	}
	if len(m.Buttons) > 0 {
		out = append(out, actionsBlock(m.Buttons))
	}
	return out
}

// markup is a block's text in Slack's markup, as render writes it. It is
// verbatim: Slack would otherwise read a block's text for names too, so that
// "@channel" in a pull request's description or title notified everyone.
func markup(text string) *slack.TextBlockObject {
	return slack.NewTextBlockObject(slack.MarkdownType, text, false, true)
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
// body as a section, its quotation, and the message's lines below a divider as
// a context block.
func cardBlock(m chat.Message) *slack.ContainerBlock {
	var children []slack.Block
	if body := fitLines(m.Card.Body, maxCardBody); body != "" {
		children = append(children, slack.NewSectionBlock(
			markup(body), nil, nil))
	}
	if m.Card.Quote != "" {
		children = append(children, quoteBlock(m.Card.Quote))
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
			markup(" "), nil, nil))
	}
	c := slack.NewContainerBlock(children...)
	c.IsCollapsible, c.DefaultCollapsed = m.Card.Collapsed, m.Card.Collapsed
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

// flatCard lays out a message's flat card as one section: the message's
// summary, after the emoji for the card's icon, and the card's body below it as a
// quotation. The section is not in a container, so Slack names a thread by it.
func flatCard(m chat.Message) *slack.SectionBlock {
	// A quotation has at most twice the characters of its text, so the two stay
	// within what a section holds.
	text := fit(m.Summary, maxCardBody/2-10)
	if e := iconEmoji[m.Card.Icon]; e != "" {
		text = e + " " + text
	}
	if body := fitLines(m.Card.Body, maxCardBody/4); body != "" {
		text += "\n>" + strings.ReplaceAll(body, "\n", "\n>")
	}
	// Expanded, so that Slack does not fold the end of it.
	return slack.NewSectionBlock(markup(text), nil, nil, slack.SectionBlockOptionExpand(true))
}

// quoteBlock shows text as a quotation. It is rich text, in which Slack shows
// text as it is: in a section, Slack would format any asterisks or backticks
// in it.
func quoteBlock(text string) *slack.RichTextBlock {
	return slack.NewRichTextBlock("", &slack.RichTextQuote{
		Type: slack.RTEQuote,
		Elements: []slack.RichTextSectionElement{
			slack.NewRichTextSectionTextElement(plainFit(chat.Line{chat.Text(text)}, maxCardBody), nil),
		},
	})
}

// richTitle is a card's title as rich text, which keeps its links, bold and
// mentions. It is nil for an empty title, or one too long for a container's
// title, which is sent as plain text instead and cut.
func richTitle(line chat.Line) *slack.RichTextBlock {
	if n := utf8.RuneCountInString(chat.NewMessage(line).PlainText()); n == 0 || n > maxCardTitle {
		return nil
	}
	return richText(line)
}

// richText is a line as rich text. Images are left out.
func richText(line chat.Line) *slack.RichTextBlock {
	elements := make([]slack.RichTextSectionElement, 0, len(line))
	for _, s := range line {
		var style *slack.RichTextSectionTextStyle
		if code := s.Kind == chat.SpanCode; s.Strong || code {
			style = &slack.RichTextSectionTextStyle{Bold: s.Strong, Code: code}
		}
		switch s.Kind {
		case chat.SpanLink:
			elements = append(elements, slack.NewRichTextSectionLinkElement(s.URL, s.Text, style))
		case chat.SpanUser:
			elements = append(elements, slack.NewRichTextSectionUserElement(s.User.ID, style))
		case chat.SpanGroup:
			elements = append(elements, slack.NewRichTextSectionUserGroupElement(s.Group.ID))
		case chat.SpanChannel:
			elements = append(elements, slack.NewRichTextSectionChannelElement(s.Channel.ID, style))
		case chat.SpanImage, chat.SpanIcon:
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

// packLines renders lines, one per line, in texts of at most max characters each.
// A line that is too long for a text of its own is cut as fit cuts it.
func packLines(lines []chat.Line, max int) []string {
	var out []string
	n := 0
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		s := fit(line, max)
		size := utf8.RuneCountInString(s)
		switch {
		case len(out) > 0 && n+1+size <= max:
			out[len(out)-1] += "\n" + s
			n += 1 + size
		case s != "":
			out = append(out, s)
			n = size
		}
	}
	return out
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

// image is the picture a span shows. ok is false for a span that is not one,
// or an icon there is no picture for.
func image(s chat.Span) (el *slack.ImageBlockElement, ok bool) {
	switch s.Kind {
	case chat.SpanImage:
		return slack.NewImageBlockElement(s.URL, s.Text), s.URL != ""
	case chat.SpanIcon:
		u, ok := iconURLs[s.Icon]
		return slack.NewImageBlockElement(u, iconAlt[s.Icon]), ok
	}
	return nil, false
}

// contextItems packs lines into the elements of a context block: an image for
// each picture, and the text between them, joining lines while a text stays
// within Slack's limit. A line too long for one text is cut, and what is past
// the last element Slack allows is left out.
func contextItems(lines []chat.Line) []slack.MixedElement {
	var items []slack.MixedElement
	cur := ""
	flush := func() {
		if cur != "" {
			items = append(items, markup(cur))
			cur = ""
		}
	}
	add := func(line chat.Line) {
		s := fit(line, maxContextText)
		switch {
		case s == "":
		case cur == "":
			cur = s
		case utf8.RuneCountInString(cur)+1+utf8.RuneCountInString(s) <= maxContextText:
			cur += "\n" + s
		default:
			flush()
			cur = s
		}
	}
	for _, line := range lines {
		start := 0
		for i, s := range line {
			if el, ok := image(s); ok {
				add(line[start:i])
				flush()
				items = append(items, el)
				start = i + 1
			}
		}
		add(line[start:])
	}
	flush()
	if len(items) > maxContextItems {
		items = items[:maxContextItems]
	}
	return items
}
