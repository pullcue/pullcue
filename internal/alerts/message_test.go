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
		Level:     "Error",
		Title:     "Webhooks are failing",
		Sentences: []string{"One.", "Two."},
		Footer:    footer("1.0.0", "pullcue.example.com"),
	}
	rest := []chat.Line{{chat.Text("One. Two.")}, {chat.Text("PullCue 1.0.0 at pullcue.example.com")}}
	if got, want := alertMessage(a), (chat.Message{Lines: append([]chat.Line{{chat.Strong("Error: Webhooks are failing")}}, rest...)}); !reflect.DeepEqual(got, want) {
		t.Errorf("open: %+v\nwant %+v", got, want)
	}
	a.Resolution = "Resolved at T, after D."
	want := chat.Message{Lines: append(append([]chat.Line{{chat.Strong("Resolved: Webhooks are failing")}}, rest...), chat.Line{chat.Text("Resolved at T, after D.")})}
	if got := alertMessage(a); !reflect.DeepEqual(got, want) {
		t.Errorf("resolved: %+v\nwant %+v", got, want)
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
		{claimed.Add(81 * time.Minute), false, "Resolved at 2026-12-18 11:21 UTC, after 1 hour 21 minutes."},
		// Two copies, seconds apart in one minute, write the same.
		{claimed.Add(81*time.Minute + 9*time.Second), false, "Resolved at 2026-12-18 11:21 UTC, after 1 hour 21 minutes."},
		{claimed.Add(81*time.Minute - 50*time.Second), false, "Resolved at 2026-12-18 11:21 UTC, after 1 hour 21 minutes."},
		{claimed.Add(81 * time.Minute).In(time.FixedZone("", 3600)), false, "Resolved at 2026-12-18 11:21 UTC, after 1 hour 21 minutes."},
		{claimed.Add(9 * time.Minute), true, "The copy that reported this has stopped. Resolved at 2026-12-18 10:09 UTC, after 9 minutes."},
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
