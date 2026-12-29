// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package alerts

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
)

// footer says which PullCue posted an alert.
func footer(version, host string) string {
	return fmt.Sprintf("PullCue %s at %s", version, host)
}

// helloMessage is the first message a destination gets.
func helloMessage(version, host string) chat.Message {
	return chat.NewMessage(chat.Line{chat.Text(
		"PullCue will post here when something needs the attention of whoever runs it. " + footer(version, host) + ".")})
}

// alertMessage is the message of an alert, from what its record holds: that
// of an open problem, or, once the record says how it ended, of one that is
// over. An empty line sets what happened apart from what it is called. The
// small print tells one alert from the next. It mentions nobody.
func alertMessage(a records.Alert) chat.Message {
	icon, word, state := "🚨", a.Level, "Open"
	switch {
	case a.Resolution != "":
		icon, word, state = "✅", "Resolved", a.Resolution
	case a.Level == "Warning":
		icon = "⚠️"
	}
	lines := []chat.Line{{chat.Text(icon + " "), chat.Strong(word + ":"), chat.Text(" " + a.Title)}, {chat.Text("")}}
	for _, l := range a.Lines {
		lines = append(lines, spans(l))
	}
	return chat.Message{Lines: lines, SmallPrint: []chat.Line{
		{chat.Strong("Priority:"), chat.Text(" " + a.Level)},
		{chat.Strong("Server:"), chat.Text(" " + a.Footer)},
		append(chat.Line{chat.Strong("Status:"), chat.Text(" ")}, spans(state)...),
	}}
}

// marked finds what a line of an alert does not show as plain text: code,
// between two backticks, and a web address, without the full stop after it.
var marked = regexp.MustCompile("`([^`]+)`|https?://[^\\s`]*[^\\s`.,]")

// spans is a line of text with its code shown as code and its web addresses
// as links.
func spans(s string) chat.Line {
	var l chat.Line
	plain := func(s string) {
		if s != "" {
			l = append(l, chat.Text(s))
		}
	}
	end := 0
	for _, m := range marked.FindAllStringSubmatchIndex(s, -1) {
		plain(s[end:m[0]])
		if m[2] >= 0 {
			l = append(l, chat.Code(s[m[2]:m[3]]))
		} else {
			l = append(l, chat.Link(s[m[0]:m[1]], ""))
		}
		end = m[1]
	}
	plain(s[end:])
	return l
}

// resolution is the status of an alert that is over: when, in UTC, and how
// long after its message was claimed. copyStopped is for a problem of one
// copy of PullCue that is taken to be over because the copy has stopped. It
// is written to the minute.
func resolution(claimed, now time.Time, copyStopped bool) string {
	claimed, now = claimed.UTC().Truncate(time.Minute), now.UTC().Truncate(time.Minute)
	s := fmt.Sprintf("Resolved at `%s`, after %s.", now.Format("2006-01-02 15:04 UTC"), duration(now.Sub(claimed)))
	if copyStopped {
		s += " The copy that reported this has stopped."
	}
	return s
}

// duration writes d in hours and minutes.
func duration(d time.Duration) string {
	if d < time.Minute {
		return "less than a minute"
	}
	var parts []string
	if h := int(d / time.Hour); h > 0 {
		parts = append(parts, count(h, "hour"))
	}
	if m := int(d % time.Hour / time.Minute); m > 0 {
		parts = append(parts, count(m, "minute"))
	}
	return strings.Join(parts, " ")
}

// count writes a number of things.
func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}
