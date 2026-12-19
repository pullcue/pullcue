package app

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/alerts"
	"github.com/pullcue/pullcue/internal/catchup"
	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/status"
	"github.com/pullcue/pullcue/internal/store"
)

// Catch-up that is not finishing is judged partly from when a copy started,
// so a copy that has just started cannot tell. Restarts neither end its alert
// nor repeat it.
func TestCatchUpAlertOverRestarts(t *testing.T) {
	var (
		now      = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
		finished = now
		db       = records.New(store.NewMemory())
		platform = &chattest.Fake{}
	)
	// run runs a copy for a while. It starts at the time it is.
	run := func(d time.Duration) {
		t.Helper()
		started := now
		r := alerts.NewRunner(alerts.Deps{
			Records: db, Sender: platform, Directory: platform, To: alerts.Destination{Channel: chat.Channel{ID: "C1"}},
			Deployment: func(context.Context) alerts.Reading {
				present, unknown := status.Alerts(status.Facts{CatchUp: status.CatchUp{Found: true, FinishedAt: finished}}, started, now)
				reading := alerts.Reading{Unknown: unknown, Whole: !slices.Contains(unknown, status.KeyCatchUp)}
				for _, a := range present {
					// Facts with nothing else in them have other problems.
					if a.Key == status.KeyCatchUp {
						reading.Present = append(reading.Present, alerts.Problem{Key: a.Key, Level: string(a.Level), Title: a.Title, Sentences: a.Sentences, Wait: a.Wait})
					}
				}
				return reading
			},
			Socket: func() (alerts.Problem, bool) { return alerts.Problem{}, false },
			Name:   "a", Started: started, Version: "1.0.0", Host: "pullcue.example.com",
			Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler),
		})
		if err := r.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		for end := now.Add(d); now.Before(end); {
			now = now.Add(alerts.Interval)
			if err := r.TimedCheck(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := func(when string, messages ...string) {
		t.Helper()
		got := []string{}
		for _, c := range platform.CallsOf(chattest.OpPost) {
			m, _ := platform.Message(c.Ref)
			if first, _, _ := strings.Cut(m.PlainText(), "\n"); !strings.HasPrefix(first, "PullCue will post") {
				got = append(got, first)
			}
		}
		if !slices.Equal(got, messages) {
			t.Fatalf("%s: messages %q, want %q", when, got, messages)
		}
	}

	const open = "Warning: Catch-up is not finishing"
	run(2 * time.Hour)
	want("after two hours with no pass", open)
	for range 4 {
		now = now.Add(time.Minute)
		run(50 * time.Minute)
		want("after a restart", open)
	}
	now = now.Add(time.Minute)
	run(3 * time.Hour)
	want("after a long run", open)
	if n := len(platform.CallsOf(chattest.OpEdit)); n != 0 {
		t.Errorf("%d edits of an open alert", n)
	}

	now = now.Add(catchup.Interval)
	finished = now
	run(15 * time.Minute)
	want("after a pass", "Resolved: Catch-up is not finishing")
}
