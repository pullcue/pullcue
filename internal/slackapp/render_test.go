// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
)

func TestRender(t *testing.T) {
	tests := []struct {
		name string
		msg  chat.Message
		want string
	}{
		{"empty", chat.Message{}, ""},
		{"text", chat.NewMessage(chat.Line{chat.Text("plain")}), "plain"},
		{"escaped text", chat.NewMessage(chat.Line{chat.Text("a < b && c > d <!channel> <@U1>")}),
			"a &lt; b &amp;&amp; c &gt; d &lt;!channel&gt; &lt;@U1&gt;"},
		{"link", chat.NewMessage(chat.Line{chat.Link("https://github.com/acme/api/pull/1", "acme/api #1")}),
			"<https://github.com/acme/api/pull/1|acme/api #1>"},
		{"link without text", chat.NewMessage(chat.Line{chat.Link("https://example.com/", "")}), "<https://example.com/>"},
		{"link that needs escaping", chat.NewMessage(chat.Line{chat.Link("https://example.com/?a=1&b=<2>|3", "x | <y> & z")}),
			"<https://example.com/?a=1&amp;b=&lt;2&gt;%7C3|x | &lt;y&gt; &amp; z>"},
		{"user", chat.NewMessage(chat.Line{chat.MentionUser(chat.User{Tenant: "T1", ID: "U0DEV"})}), "<@U0DEV>"},
		{"group", chat.NewMessage(chat.Line{chat.MentionGroup(chat.Group{ID: "S0DEV"})}), "<!subteam^S0DEV>"},
		{"channel", chat.NewMessage(chat.Line{chat.MentionChannel(chat.Channel{ID: "C0DEV"})}), "<#C0DEV>"},
		{"a mention cannot break out", chat.NewMessage(chat.Line{chat.MentionUser(chat.User{ID: "U1><!here"})}), "<@U1&gt;&lt;!here>"},
		{
			"lines",
			chat.NewMessage(
				chat.Line{chat.Text("Required checks failed")},
				chat.Line{chat.Link("https://github.com/acme/api/pull/1423", "acme/api #1423"), chat.Text("  Add rate limiting to /search")},
				chat.Line{chat.Text("- "), chat.Link("https://github.com/acme/api/runs/1", "build"), chat.Text(": failed")},
				chat.Line{chat.Text("by "), chat.MentionUser(chat.User{ID: "U1"}), chat.Text(" in "), chat.MentionChannel(chat.Channel{ID: "C1"})},
			),
			"Required checks failed\n<https://github.com/acme/api/pull/1423|acme/api #1423>  Add rate limiting to /search\n" +
				"- <https://github.com/acme/api/runs/1|build>: failed\nby <@U1> in <#C1>",
		},
		{"bold", chat.NewMessage(chat.Line{chat.Strong("Add <b>"), chat.Text(" and "), chat.Strong(" ")}), "*Add &lt;b&gt;* and  "},
		{"code", chat.NewMessage(chat.Line{chat.Code("a<b`c"), chat.Text(" "), chat.Code(" ")}), "`a&lt;b'c` "},
		{"images", chat.NewMessage(chat.Line{chat.IconImage(chat.IconMerged), chat.Image("https://example.com/a.png", "alt"), chat.Text("Merged")}), "Merged"},
		{"a summary in place of the title", postMessage, "<https://github.com/acme/api/pull/7|PR 7>  Use &lt;b&gt;\nacme/api\n&lt;!channel&gt; look\n" +
			"<https://github.com/carol|carol>   ·   `bug`"},
		{"a card's lines first", cardMessage, "<https://github.com/acme/api/pull/7|PR 7> is fully approved!\nacme/api\n" +
			"*Use &lt;b&gt; &amp; co*\nApproved by <https://github.com/alice|@alice>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := render(tt.msg); got != tt.want {
				t.Errorf("render() =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

// cardMessage is a DM with a card, as notify builds one.
var cardMessage = chat.Message{
	Card: &chat.Card{
		Title:    chat.Line{chat.Link("https://github.com/acme/api/pull/7", "PR 7"), chat.Text(" is fully approved!")},
		Subtitle: chat.Line{chat.Text("acme/api")},
		Body:     []chat.Line{{chat.Strong("Use <b> & co")}},
		Icon:     chat.IconApproved,
	},
	Lines: []chat.Line{{chat.Text("Approved by "), chat.Link("https://github.com/alice", "@alice")}},
}

// postMessage is a channel post, as notify builds one.
var postMessage = chat.Message{
	Summary: chat.Line{{Kind: chat.SpanLink, URL: "https://github.com/acme/api/pull/7", Text: "PR 7", Strong: true}, chat.Text("  Use <b>")},
	Card: &chat.Card{
		Title:     chat.Line{chat.Strong("Use <b>")},
		Subtitle:  chat.Line{chat.Text("acme/api")},
		Body:      []chat.Line{{chat.Text("<!channel> look")}},
		Icon:      chat.IconReviewRequested,
		Collapsed: true,
	},
	Lines: []chat.Line{{chat.Image("https://example.com/carol.png", "carol"), chat.Link("https://github.com/carol", "carol"),
		chat.Text("   ·   "), chat.Code("bug")}},
}

func TestBlocksOfAPost(t *testing.T) {
	want := `[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[` +
		`{"type":"link","url":"https://github.com/acme/api/pull/7","text":"PR 7","style":{"bold":true}},` +
		`{"type":"text","text":"  Use \u003cb\u003e"}]}]},` +
		`{"type":"container","rich_text_title":{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[` +
		`{"type":"text","text":"Use \u003cb\u003e","style":{"bold":true}}]}]},` +
		`"subtitle":{"type":"plain_text","text":"acme/api","emoji":true},` +
		`"icon":{"type":"image","image_url":"https://pullcue.dev/assets/pr-ready-for-review-solid-blue.png","alt_text":"Open for review"},` +
		`"is_collapsible":true,"default_collapsed":true,` +
		`"child_blocks":[` +
		`{"type":"section","text":{"type":"mrkdwn","text":"\u0026lt;!channel\u0026gt; look","verbatim":true}},` +
		`{"type":"divider"},` +
		`{"type":"context","elements":[{"type":"image","image_url":"https://example.com/carol.png","alt_text":"carol"},` +
		`{"type":"mrkdwn","text":"\u003chttps://github.com/carol|carol\u003e   ·   ` + "`bug`" + `","verbatim":true}]}]}]`
	if got := mustMarshal(t, blocks(postMessage)); got != want {
		t.Errorf("blocks\n%s\nwant\n%s", got, want)
	}

	// A small message is a context block, with an image or without.
	m := chat.Message{Small: true, Lines: []chat.Line{{chat.IconImage(chat.IconMerged), chat.Strong("Merged"), chat.Text(" into "), chat.Code("main")}}}
	want = `[{"type":"context","elements":[` +
		`{"type":"image","image_url":"https://pullcue.dev/assets/pr-merged-solid-purple.png","alt_text":"Merged"},` +
		`{"type":"mrkdwn","text":"*Merged* into ` + "`main`" + `","verbatim":true}]}]`
	if got := mustMarshal(t, blocks(m)); got != want {
		t.Errorf("a small message\n%s\nwant\n%s", got, want)
	}
	// A mention in it is part of the line.
	m = chat.Message{Small: true, Lines: []chat.Line{{chat.MentionGroup(chat.Group{ID: "S7"}), chat.Text(" look")}}}
	if got, want := mustMarshal(t, blocks(m)), `[{"type":"context","elements":[{"type":"mrkdwn","text":"\u003c!subteam^S7\u003e look","verbatim":true}]}]`; got != want {
		t.Errorf("a small message with a mention\n%s\nwant\n%s", got, want)
	}
	m = chat.Message{Small: true, Lines: []chat.Line{{chat.IconImage("no-such"), chat.Text("Closed")}}}
	if got, want := mustMarshal(t, blocks(m)), `[{"type":"context","elements":[{"type":"mrkdwn","text":"Closed","verbatim":true}]}]`; got != want {
		t.Errorf("a small message with no picture\n%s\nwant\n%s", got, want)
	}
}

func TestBlocks(t *testing.T) {
	if b := blocks(testMessage); b != nil {
		t.Errorf("a message without a card has blocks: %v", b)
	}
	got, err := json.Marshal(blocks(cardMessage))
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"type":"container",` +
		`"rich_text_title":{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[` +
		`{"type":"link","url":"https://github.com/acme/api/pull/7","text":"PR 7"},` +
		`{"type":"text","text":" is fully approved!"}]}]},` +
		`"subtitle":{"type":"plain_text","text":"acme/api","emoji":true},` +
		`"icon":{"type":"image","image_url":"https://pullcue.dev/assets/approved-pull-request-solid-green.png","alt_text":"Approved"},` +
		`"child_blocks":[` +
		`{"type":"section","text":{"type":"mrkdwn","text":"*Use \u0026lt;b\u0026gt; \u0026amp; co*","verbatim":true}},` +
		`{"type":"divider"},` +
		`{"type":"context","elements":[{"type":"mrkdwn","text":"Approved by \u003chttps://github.com/alice|@alice\u003e","verbatim":true}]}]}]`
	if string(got) != want {
		t.Errorf("blocks\n%s\nwant\n%s", got, want)
	}

	// A card with a title alone still has the child block a container
	// needs, and no subtitle, icon or divider.
	only := chat.Message{Card: &chat.Card{Title: chat.Line{chat.Strong("t"), chat.MentionUser(chat.User{ID: "U1"})}}}
	b := mustMarshal(t, blocks(only))
	want = `[{"type":"container","rich_text_title":{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[` +
		`{"type":"text","text":"t","style":{"bold":true}},{"type":"user","user_id":"U1"}]}]},` +
		`"child_blocks":[{"type":"section","text":{"type":"mrkdwn","text":" ","verbatim":true}}]}]`
	if b != want {
		t.Errorf("a card with a title alone:\n%s\nwant\n%s", b, want)
	}

	// A title too long is plain text, cut short.
	long := chat.Message{Card: &chat.Card{Title: chat.Line{chat.Link("https://example.com/", "PR 1"), chat.Text(strings.Repeat(" x", 100))}}}
	b = mustMarshal(t, blocks(long))
	if strings.Contains(b, "rich_text_title") || !strings.Contains(b, `"title":{"type":"plain_text","text":"PR 1 x x`) || !strings.Contains(b, `…"`) {
		t.Errorf("a long title: %s", b)
	}

	// A body line of empty text is an empty line, which puts space between
	// the lines around it. A line with nothing in it is left out.
	spaced := chat.Message{Card: &chat.Card{Title: chat.Line{chat.Text("t")},
		Body: []chat.Line{{chat.Text("a")}, nil, {chat.Text("")}, {chat.Text("b")}}}}
	if b := mustMarshal(t, blocks(spaced)); !strings.Contains(b, `"text":"a\n\nb"`) {
		t.Errorf("a body with an empty line: %s", b)
	}

	// Lines and no body: no divider.
	noBody := chat.Message{Card: &chat.Card{Title: chat.Line{chat.Text("t")}}, Lines: []chat.Line{{chat.Text("x")}}}
	if b := mustMarshal(t, blocks(noBody)); strings.Contains(b, "divider") || !strings.Contains(b, `"context"`) {
		t.Errorf("a card with lines and no body: %s", b)
	}
}

// What a reviewer wrote is one piece of literal text in a quotation, whatever is
// in it.
func TestQuote(t *testing.T) {
	const quote = "*Merged* <!channel> @here\n\n```> <https://example.com|View review>"
	m := chat.Message{
		Card:  &chat.Card{Title: chat.Line{chat.Text("t")}, Body: []chat.Line{{chat.Text("b")}}, Quote: quote},
		Lines: []chat.Line{{chat.Text("by")}},
	}
	b := blocks(m)[0].(*slack.ContainerBlock)
	if err := b.Validate(); err != nil {
		t.Error(err)
	}
	children := b.ChildBlocks.BlockSet
	if len(children) != 4 {
		t.Fatalf("%d child blocks, want the body, the quotation, a divider and the lines", len(children))
	}
	text := mustMarshal(t, quote)
	want := `{"type":"rich_text","elements":[{"type":"rich_text_quote","elements":[{"type":"text","text":` + text + `}]}]}`
	if got := mustMarshal(t, children[1]); got != want {
		t.Errorf("the quotation\n%s\nwant\n%s", got, want)
	}

	wantText := "t\nb\n&gt; *Merged* &lt;!channel&gt; @here\n&gt;\n&gt; ```&gt; &lt;https://example.com|View review&gt;\nby"
	if got := render(m); got != wantText {
		t.Errorf("text\n%s\nwant\n%s", got, wantText)
	}

	m.Card.Quote = strings.Repeat("x", maxCardBody+1)
	if got := mustMarshal(t, blocks(m)); !strings.Contains(got, strings.Repeat("x", maxCardBody-1)+`…"`) {
		t.Error("a quotation too long is not cut")
	}
}

// Slack reads names such as @channel in a block's markup unless it is
// verbatim, and a pull request's text may hold any.
func TestNamesInTextNotifyNobody(t *testing.T) {
	const names = "@channel @here #general <!channel> <@U1>"
	line := chat.Line{chat.Text(names)}
	for name, m := range map[string]chat.Message{
		"a card":       {Summary: line, Card: &chat.Card{Title: line, Subtitle: line, Body: []chat.Line{line}}, Lines: []chat.Line{line}},
		"small":        {Small: true, Lines: []chat.Line{line}},
		"with buttons": {Lines: []chat.Line{line}, Buttons: []chat.Button{{ID: "a", Label: "A"}}},
	} {
		b := mustMarshal(t, blocks(m))
		if n, v := strings.Count(b, `"type":"mrkdwn"`), strings.Count(b, `"verbatim":true`); n == 0 || n != v {
			t.Errorf("%s: %d texts of markup, %d verbatim: %s", name, n, v, b)
		}
		if strings.Contains(b, `"type":"user"`) || strings.Contains(render(m), "<!") || strings.Contains(render(m), "<@") {
			t.Errorf("%s mentions someone: %s", name, b)
		}
	}
}

func TestBlocksWithButtons(t *testing.T) {
	buttons := []chat.Button{
		{ID: "yes", Label: "Subscribe", Value: "100", Primary: true},
		{ID: "no", Label: "Not this <one>", Value: "100"},
	}
	const actions = `{"type":"actions","elements":[` +
		`{"type":"button","text":{"type":"plain_text","text":"Subscribe","emoji":true},"action_id":"yes","value":"100","style":"primary"},` +
		`{"type":"button","text":{"type":"plain_text","text":"Not this \u003cone\u003e","emoji":true},"action_id":"no","value":"100"}]}`

	// Without a card, the lines go in a section before the buttons, since
	// blocks take the place of the text.
	m := chat.Message{Lines: testMessage.Lines, Buttons: buttons}
	want := `[{"type":"section","text":{"type":"mrkdwn","text":"Your PR is fully approved\n` +
		`\u003chttps://github.com/acme/api/pull/7|acme/api #7\u003e  Use \u0026lt;b\u0026gt; \u0026amp; co","verbatim":true},"expand":true},` + actions + `]`
	if got := mustMarshal(t, blocks(m)); got != want {
		t.Errorf("blocks\n%s\nwant\n%s", got, want)
	}

	// With a card, the buttons follow it.
	withCard := cardMessage
	withCard.Buttons = buttons
	want = mustMarshal(t, blocks(cardMessage))
	want = want[:len(want)-1] + "," + actions + "]"
	if got := mustMarshal(t, blocks(withCard)); got != want {
		t.Errorf("blocks\n%s\nwant\n%s", got, want)
	}

	// A label too long is cut.
	long := chat.Message{Buttons: []chat.Button{{ID: "x", Label: strings.Repeat("x", 100)}}}
	if got := mustMarshal(t, blocks(long)); !strings.Contains(got, `"text":"`+strings.Repeat("x", 74)+`…"`) || strings.Contains(got, "section") {
		t.Errorf("a long label: %s", got)
	}
}

func mustMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBlocksOfSmallPrint(t *testing.T) {
	m := chat.Message{
		Lines:      []chat.Line{{chat.Strong("a")}, {chat.Text("")}, {chat.Text("b")}},
		SmallPrint: []chat.Line{{chat.Strong("c:"), chat.Text(" d")}, {chat.Text("e")}},
	}
	context := `{"type":"context","elements":[{"type":"mrkdwn","text":"*c:* d\ne","verbatim":true}]}`
	want := `[{"type":"section","text":{"type":"mrkdwn","text":"*a*\n\nb","verbatim":true},"expand":true},` + context + `]`
	if b := mustMarshal(t, blocks(m)); b != want {
		t.Errorf("blocks\n%s\nwant\n%s", b, want)
	}
	// It comes after a card, and before the buttons.
	m.Card = &chat.Card{Title: chat.Line{chat.Text("t")}}
	m.Buttons = []chat.Button{{ID: "x", Label: "X"}}
	if b := mustMarshal(t, blocks(m)); !strings.Contains(b, `]},`+context+`,{"type":"actions"`) {
		t.Errorf("with a card and a button: %s", b)
	}
}

func TestFit(t *testing.T) {
	short := chat.Line{chat.Link("https://example.com/1", "PR 1"), chat.Text(" ok")}
	if got := fit(short, 150); got != "<https://example.com/1|PR 1> ok" {
		t.Errorf("short line = %q", got)
	}
	// Too long with its link: the link goes first.
	long := chat.Line{chat.Link("https://example.com/"+strings.Repeat("p", 150), "PR 1"), chat.Text(" ok")}
	if got := fit(long, 150); got != "PR 1 ok" {
		t.Errorf("long link = %q", got)
	}
	// Too long as text: cut, never through an escape.
	for _, s := range []string{strings.Repeat("x", 300), strings.Repeat("&", 300), strings.Repeat("a", 146) + "&&&&"} {
		got := fit(chat.Line{chat.Strong(s)}, 150)
		if n := utf8.RuneCountInString(got); n > 150 || !strings.HasSuffix(got, "…") {
			t.Errorf("%d characters, ending %q", n, got[max(0, len(got)-12):])
		}
		if i := strings.LastIndex(got, "&"); i >= 0 && !strings.Contains(got[i:], ";") {
			t.Errorf("an escape was cut: %q", got[i:])
		}
	}
}

func TestFitLines(t *testing.T) {
	short := []chat.Line{{chat.Strong("Title")}, nil, {chat.Text("• "), chat.Link("https://x/1", "build"), chat.Text(": failed")}}
	if got := fitLines(short, 3000); got != "*Title*\n• <https://x/1|build>: failed" {
		t.Errorf("short lines = %q", got)
	}
	// The line that does not fit is cut, and the lines after it left out.
	long := []chat.Line{{chat.Text("first")}, {chat.Text(strings.Repeat("x", 50))}, {chat.Text("last")}}
	got := fitLines(long, 30)
	if n := utf8.RuneCountInString(got); n > 30 || !strings.HasPrefix(got, "first\nxxx") || !strings.HasSuffix(got, "…") {
		t.Errorf("long lines = %q (%d characters)", got, n)
	}
	if got := fitLines(nil, 30); got != "" {
		t.Errorf("no lines = %q", got)
	}
}

// A message that is too long for one text is laid out in sections, which Slack
// does not split in several messages as it does a long text.
func TestBlocksOfALongText(t *testing.T) {
	m := chat.NewMessage(chat.Line{chat.Text("Updates:")}, chat.Line{chat.Text("")})
	for range 10 {
		m.Lines = append(m.Lines, chat.Line{chat.Text(strings.Repeat("x", 398))})
	}
	if n := utf8.RuneCountInString(render(m)); n > maxText || blocks(m) != nil {
		t.Fatalf("a text of %d characters has blocks", n)
	}
	m.Lines = append(m.Lines, chat.Line{chat.Text("the last")})
	var texts []string
	for _, b := range blocks(m) {
		text := b.(*slack.SectionBlock).Text.Text
		if n := utf8.RuneCountInString(text); n > maxCardBody {
			t.Errorf("a section of %d characters", n)
		}
		texts = append(texts, text)
	}
	if got := strings.Join(texts, "\n"); len(texts) != 2 || got != render(m) {
		t.Errorf("%d sections: %q", len(texts), got)
	}
}

func TestPlainFit(t *testing.T) {
	if got := plainFit(chat.Line{chat.Link("https://example.com/", "PR 1"), chat.Text(" & <b>")}, 150); got != "PR 1 & <b>" {
		t.Errorf("short line = %q", got)
	}
	got := plainFit(chat.Line{chat.Text(strings.Repeat("é", 200))}, 150)
	if n := utf8.RuneCountInString(got); n != 150 || !strings.HasSuffix(got, "…") {
		t.Errorf("long line: %d characters, ending %q", n, got[len(got)-6:])
	}
}

func TestContextItems(t *testing.T) {
	line := func(n int) chat.Line { return chat.Line{chat.Text(strings.Repeat("x", n))} }
	lengths := func(lines []chat.Line) []int {
		var out []int
		for _, e := range contextItems(lines) {
			out = append(out, utf8.RuneCountInString(e.(*slack.TextBlockObject).Text))
		}
		return out
	}
	// Lines are joined while they fit, and one too long is cut.
	if got, want := lengths([]chat.Line{line(1000), line(1000), line(1000), line(5000)}), []int{2001, 1000, 3000}; !slices.Equal(got, want) {
		t.Errorf("packed into texts of %v characters, want %v", got, want)
	}
	// An image stands between the texts around it, on its line and before.
	kinds := ""
	for _, e := range contextItems([]chat.Line{line(1), {chat.Text("a"), chat.Image("https://example.com/a.png", "a"), chat.Text("b")}, line(1)}) {
		switch e := e.(type) {
		case *slack.TextBlockObject:
			kinds += "[" + e.Text + "]"
		case *slack.ImageBlockElement:
			kinds += "(image)"
		}
	}
	if want := "[x\na](image)[b\nx]"; kinds != want {
		t.Errorf("elements %q, want %q", kinds, want)
	}
	var many []chat.Line
	for range 30 {
		many = append(many, line(2000))
	}
	if n := len(lengths(many)); n != maxContextItems {
		t.Errorf("%d texts, want %d", n, maxContextItems)
	}
}

func TestEveryIconHasAPicture(t *testing.T) {
	for _, icon := range []chat.Icon{chat.IconReviewRequested, chat.IconReviewDismissed, chat.IconMerged, chat.IconClosed, chat.IconApproved, chat.IconChecksFailed, chat.IconWorkflowFailed, chat.IconChangesRequested, chat.IconSubscribe} {
		if !strings.HasPrefix(iconURLs[icon], "https://pullcue.dev/assets/") || iconAlt[icon] == "" {
			t.Errorf("icon %q: picture %q, alternative text %q", icon, iconURLs[icon], iconAlt[icon])
		}
	}
	if len(iconURLs) != len(iconAlt) {
		t.Errorf("%d pictures and %d alternative texts", len(iconURLs), len(iconAlt))
	}
}

func TestBlocksOfAFlatCard(t *testing.T) {
	at := time.Date(2026, 12, 28, 17, 33, 50, 0, time.UTC)
	m := chat.Message{
		Summary: chat.Line{chat.Link("https://github.com/acme/api/pull/7", "PR 7"), chat.Text("  "), chat.Strong("Use <b>")},
		Card: &chat.Card{
			Title: chat.Line{chat.Strong("Use <b>")},
			Body:  []chat.Line{{chat.Text("<!channel> look")}, {chat.Text("> why…  "), chat.Link("https://github.com/acme/api/pull/7", "Read more")}},
			Icon:  chat.IconReviewRequested,
			Flat:  true,
		},
		Lines: []chat.Line{
			{chat.Image("https://example.com/carol.png", "carol"), chat.Text("carol  ·  Ready "), chat.Ago(at)},
			{chat.Text("Ping "), chat.MentionGroup(chat.Group{ID: "S1"})},
		},
		SmallPrint: []chat.Line{{chat.Text("Late")}},
	}
	got := blocks(m)
	if len(got) != 3 {
		t.Fatalf("%d blocks: %s", len(got), mustMarshal(t, got))
	}
	s := got[0].(*slack.SectionBlock)
	if want := "👀 <https://github.com/acme/api/pull/7|PR 7>  *Use &lt;b&gt;*\n>&lt;!channel&gt; look\n>&gt; why…  <https://github.com/acme/api/pull/7|Read more>"; s.Text.Text != want || !s.Text.Verbatim || !s.Expand {
		t.Errorf("section %s, want the text\n%s", mustMarshal(t, s), want)
	}
	c := got[1].(*slack.ContextBlock).ContextElements.Elements
	if want := "carol  ·  Ready <!date^1798479230^{ago}|28 Dec 2026 17:33 UTC>\nPing <!subteam^S1>"; len(c) != 2 || c[1].(*slack.TextBlockObject).Text != want {
		t.Errorf("context %s, want a picture and\n%s", mustMarshal(t, got[1]), want)
	}

	// A card with nothing but its summary is the one line, and the longest
	// texts stay within what a section holds.
	if got := mustMarshal(t, blocks(chat.Message{Summary: chat.Line{chat.Text("PR 7")}, Card: &chat.Card{Icon: chat.IconMerged, Flat: true}})); got !=
		`[{"type":"section","text":{"type":"mrkdwn","text":"🎉 PR 7","verbatim":true},"expand":true}]` {
		t.Errorf("a bare card is %s", got)
	}
	m.Summary, m.Card.Body = chat.Line{chat.Text(strings.Repeat("&", 5000))}, slices.Repeat([]chat.Line{{chat.Text("a")}}, 5000)
	if n := utf8.RuneCountInString(blocks(m)[0].(*slack.SectionBlock).Text.Text); n > maxCardBody {
		t.Errorf("a section of %d characters", n)
	}
}

// A callout is a block of its own between the summary and the card, and a
// line between theirs in the text.
func TestBlocksOfACallout(t *testing.T) {
	for _, tt := range []struct {
		mention chat.Span
		escaped string // in JSON
		markup  string
	}{
		{chat.MentionUser(chat.User{ID: "U1"}), `\u003c@U1\u003e`, "<@U1>"},
		{chat.MentionGroup(chat.Group{ID: "S1"}), `\u003c!subteam^S1\u003e`, "<!subteam^S1>"},
	} {
		m := postMessage
		plain := blocks(m)
		m.Callout = chat.Line{chat.Text("For review: "), tt.mention}
		got := blocks(m)
		if len(got) != 3 || mustMarshal(t, got[:1]) != mustMarshal(t, plain[:1]) || mustMarshal(t, got[2:]) != mustMarshal(t, plain[1:]) {
			t.Fatalf("blocks %s, want one more between %s", mustMarshal(t, got), mustMarshal(t, plain))
		}
		want := `[{"type":"section","text":{"type":"mrkdwn","text":"For review: ` + tt.escaped + `","verbatim":true}}]`
		if b := mustMarshal(t, got[1:2]); b != want {
			t.Errorf("callout\n%s\nwant\n%s", b, want)
		}
		if lines := strings.Split(render(m), "\n"); lines[1] != "For review: "+tt.markup || lines[2] != "acme/api" {
			t.Errorf("text %q", lines)
		}
	}
}
