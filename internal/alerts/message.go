package alerts

import (
	"fmt"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
)

// footer is the line of an alert that says which PullCue posted it.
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
// over. It mentions nobody.
func alertMessage(a records.Alert) chat.Message {
	first := a.Level + ": " + a.Title
	if a.Resolution != "" {
		first = "Resolved: " + a.Title
	}
	lines := []chat.Line{
		{chat.Strong(first)},
		{chat.Text(strings.Join(a.Sentences, " "))},
		{chat.Text(a.Footer)},
	}
	if a.Resolution != "" {
		lines = append(lines, chat.Line{chat.Text(a.Resolution)})
	}
	return chat.NewMessage(lines...)
}

// resolution is the last line of an alert that is over: when, in UTC, and
// how long after its message was claimed. copyStopped is for a problem of
// one copy of PullCue that is taken to be over because the copy has stopped.
// It is written to the minute.
func resolution(claimed, now time.Time, copyStopped bool) string {
	claimed, now = claimed.UTC().Truncate(time.Minute), now.UTC().Truncate(time.Minute)
	s := fmt.Sprintf("Resolved at %s, after %s.", now.Format("2006-01-02 15:04 UTC"), duration(now.Sub(claimed)))
	if copyStopped {
		s = "The copy that reported this has stopped. " + s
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
