package slackapp

import (
	"strings"

	"github.com/pullcue/pullcue/internal/chat"
)

// escaper escapes the three characters Slack's markup gives a meaning to.
var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// urlEscaper also encodes |, which would end a link's URL early.
var urlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "|", "%7C")

// render turns a message into Slack's markup: text escaped, links as
// <url|text>, mentions as <@U…> and <#C…>, one line per line.
func render(m chat.Message) string {
	var b strings.Builder
	for i, line := range m.Lines {
		if i > 0 {
			b.WriteByte('\n')
		}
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
				b.WriteString(escaper.Replace(s.Text))
			}
		}
	}
	return b.String()
}
