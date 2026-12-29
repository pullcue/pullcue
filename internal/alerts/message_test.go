// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package alerts

import (
	"reflect"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
)

func TestAlertMessage(t *testing.T) {
	a := records.Alert{
		Level:  "Error",
		Title:  "Webhooks are failing",
		Lines:  []string{"One, with:", "`401 Two`.", "See https://example.com/a/."},
		Footer: footer("1.0.0", "pullcue.example.com"),
	}
	for _, tc := range []struct {
		level, resolution string
		icon, word        string
		status            chat.Line
	}{
		{"Error", "", "🚨 ", "Error:", chat.Line{chat.Text("Open")}},
		{"Warning", "", "⚠️ ", "Warning:", chat.Line{chat.Text("Open")}},
		{"Error", "Resolved at `T`, after D.", "✅ ", "Resolved:",
			chat.Line{chat.Text("Resolved at "), chat.Code("T"), chat.Text(", after D.")}},
		{"Warning", "Resolved at `T`, after D.", "✅ ", "Resolved:",
			chat.Line{chat.Text("Resolved at "), chat.Code("T"), chat.Text(", after D.")}},
	} {
		a.Level, a.Resolution = tc.level, tc.resolution
		want := chat.NewMessage(
			chat.Line{chat.Text(tc.icon), chat.Strong(tc.word), chat.Text(" Webhooks are failing")},
			chat.Line{chat.Text("")},
			chat.Line{chat.Text("One, with:")},
			chat.Line{chat.Code("401 Two"), chat.Text(".")},
			chat.Line{chat.Text("See "), chat.Link("https://example.com/a/", ""), chat.Text(".")},
		)
		want.SmallPrint = []chat.Line{
			{chat.Strong("Priority:"), chat.Text(" " + tc.level)},
			{chat.Strong("Server:"), chat.Text(" PullCue 1.0.0 at pullcue.example.com")},
			append(chat.Line{chat.Strong("Status:"), chat.Text(" ")}, tc.status...),
		}
		if got := alertMessage(a); !reflect.DeepEqual(got, want) {
			t.Errorf("%s, %q: %+v\nwant %+v", tc.level, tc.resolution, got, want)
		}
	}
}

func TestSpans(t *testing.T) {
	for s, want := range map[string]chat.Line{
		"plain":         {chat.Text("plain")},
		"`c`":           {chat.Code("c")},
		"an odd ` one":  {chat.Text("an odd ` one")},
		"`http://a/` b": {chat.Code("http://a/"), chat.Text(" b")},
		"at https://a.example/b and https://c.example/, or so": {chat.Text("at "), chat.Link("https://a.example/b", ""),
			chat.Text(" and "), chat.Link("https://c.example/", ""), chat.Text(", or so")},
	} {
		if got := spans(s); !reflect.DeepEqual(got, want) {
			t.Errorf("spans(%q) = %+v, want %+v", s, got, want)
		}
	}
}

func TestHelloMessage(t *testing.T) {
	want := "PullCue will post here when something needs the attention of whoever runs it. PullCue 1.0.0 at pullcue.example.com."
	if got := helloMessage("1.0.0", "pullcue.example.com").PlainText(); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestResolution(t *testing.T) {
	claimed := time.Date(2026, 12, 18, 10, 0, 50, 0, time.UTC)
	for _, tc := range []struct {
		now     time.Time
		stopped bool
		want    string
	}{
		{claimed.Add(81 * time.Minute), false, "Resolved at `2026-12-18 11:21 UTC`, after 1 hour 21 minutes."},
		// Two copies, seconds apart in one minute, write the same.
		{claimed.Add(81*time.Minute + 9*time.Second), false, "Resolved at `2026-12-18 11:21 UTC`, after 1 hour 21 minutes."},
		{claimed.Add(81*time.Minute - 50*time.Second), false, "Resolved at `2026-12-18 11:21 UTC`, after 1 hour 21 minutes."},
		{claimed.Add(81 * time.Minute).In(time.FixedZone("", 3600)), false, "Resolved at `2026-12-18 11:21 UTC`, after 1 hour 21 minutes."},
		{claimed.Add(9 * time.Minute), true, "Resolved at `2026-12-18 10:09 UTC`, after 9 minutes. The copy that reported this has stopped."},
	} {
		if got := resolution(claimed, tc.now, tc.stopped); got != tc.want {
			t.Errorf("resolution at %v = %q, want %q", tc.now, got, tc.want)
		}
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-time.Minute:                  "less than a minute",
		0:                             "less than a minute",
		time.Minute:                   "1 minute",
		time.Hour:                     "1 hour",
		2*time.Hour + time.Minute:     "2 hours 1 minute",
		50*time.Hour + 30*time.Minute: "50 hours 30 minutes",
	} {
		if got := duration(d); got != want {
			t.Errorf("duration(%v) = %q, want %q", d, got, want)
		}
	}
}
