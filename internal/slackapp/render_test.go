package slackapp

import (
	"testing"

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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := render(tt.msg); got != tt.want {
				t.Errorf("render() =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}
