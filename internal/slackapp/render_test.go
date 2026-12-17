package slackapp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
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
		`{"type":"section","text":{"type":"mrkdwn","text":"*Use \u0026lt;b\u0026gt; \u0026amp; co*"}},` +
		`{"type":"divider"},` +
		`{"type":"context","elements":[{"type":"mrkdwn","text":"Approved by \u003chttps://github.com/alice|@alice\u003e"}]}]}]`
	if string(got) != want {
		t.Errorf("blocks\n%s\nwant\n%s", got, want)
	}

	// A card with a title alone still has the child block a container
	// needs, and no subtitle, icon or divider.
	only := chat.Message{Card: &chat.Card{Title: chat.Line{chat.Strong("t"), chat.MentionUser(chat.User{ID: "U1"})}}}
	b := mustMarshal(t, blocks(only))
	want = `[{"type":"container","rich_text_title":{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[` +
		`{"type":"text","text":"t","style":{"bold":true}},{"type":"user","user_id":"U1"}]}]},` +
		`"child_blocks":[{"type":"section","text":{"type":"mrkdwn","text":" "}}]}]`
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
		`\u003chttps://github.com/acme/api/pull/7|acme/api #7\u003e  Use \u0026lt;b\u0026gt; \u0026amp; co"}},` + actions + `]`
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
	var many []chat.Line
	for range 30 {
		many = append(many, line(2000))
	}
	if n := len(lengths(many)); n != maxContextItems {
		t.Errorf("%d texts, want %d", n, maxContextItems)
	}
}

func TestEveryIconHasAPicture(t *testing.T) {
	for _, icon := range []chat.Icon{chat.IconApproved, chat.IconChecksFailed, chat.IconWorkflowFailed, chat.IconChangesRequested, chat.IconSubscribe} {
		if !strings.HasPrefix(iconURLs[icon], "https://pullcue.dev/assets/") || iconAlt[icon] == "" {
			t.Errorf("icon %q: picture %q, alternative text %q", icon, iconURLs[icon], iconAlt[icon])
		}
	}
	if len(iconURLs) != len(iconAlt) {
		t.Errorf("%d pictures and %d alternative texts", len(iconURLs), len(iconAlt))
	}
}
