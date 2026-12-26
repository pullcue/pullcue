package queue

import (
	"testing"
	"time"
)

func TestWaits(t *testing.T) {
	const s, m = time.Second, time.Minute
	for i, want := range []time.Duration{10 * s, 20 * s, 40 * s, 80 * s, 160 * s, 320 * s, 640 * s, 15 * m, 15 * m, 15 * m} {
		if got := retryWait(i + 1); got != want {
			t.Errorf("the wait after %d failed tries is %s, want %s", i+1, got, want)
		}
	}
	for i, want := range []time.Duration{10 * s, 20 * s, 40 * s, 80 * s, 2 * m, 2 * m} {
		if got := probeWait(troubledAfter + i); got != want {
			t.Errorf("the wait in trouble after %d failed tries is %s, want %s", troubledAfter+i, got, want)
		}
	}
	if got := retryWait(100); got != lastRetry {
		t.Errorf("the wait after 100 failed tries is %s", got)
	}
	// The random part is a fifth at most.
	w := NewWorker(Deps{Now: time.Now})
	for range 1000 {
		if got := w.extra(10 * s / 5); got < 0 || got > 2*s {
			t.Fatalf("a random part of %s", got)
		}
	}
}

func TestHealth(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	failed, asked := Result{Again: true, Why: "503"}, Result{Again: true, Wait: time.Second, Why: "429"}
	refused, worked := Result{}, Result{Reached: true}
	// half is an edit that was made, before a reply that was not taken.
	half := Result{Again: true, Reached: true, Why: "timeout"}

	type step struct {
		res       Result
		refused   bool
		fails     int
		troubled  bool
		recovered bool
	}
	h := &health{}
	for i, s := range []step{
		{res: failed, fails: 1},
		{res: asked, fails: 1},
		{res: refused, refused: true, fails: 1},
		{res: refused, fails: 1},
		{res: failed, fails: 2},
		{res: worked, fails: 0},
		{res: failed, fails: 1},
		{res: failed, fails: 2},
		{res: failed, fails: 3, troubled: true},
		{res: refused, refused: true, fails: 3, troubled: true},
		{res: asked, fails: 3, troubled: true},
		{res: failed, fails: 4, troubled: true},
		{res: worked, fails: 0, recovered: true},
		{res: worked, fails: 0},
		{res: half, fails: 1},
		{res: failed, fails: 2},
		{res: failed, fails: 3, troubled: true},
		{res: half, fails: 1, recovered: true},
	} {
		h.recovered = false
		got := h.observe(s.res, s.refused, now)
		if got != s.recovered || h.recovered != s.recovered || h.fails != s.fails || h.troubled() != s.troubled {
			t.Errorf("step %d: %+v, works again %v; want %+v", i, h, got, s)
		}
		if h.since.IsZero() != (s.fails == 0) {
			t.Errorf("step %d: failing since %s after %d fails", i, h.since, h.fails)
		}
	}
}
