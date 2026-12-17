package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/catchup"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// sweepInterval is how often expired records are removed after the sweep at
// startup.
const sweepInterval = 24 * time.Hour

// tickerFunc starts a ticker with the interval and returns its channel and a
// function that stops it. Tests supply their own.
type tickerFunc func(interval time.Duration) (ticks <-chan time.Time, stop func())

func realTicker(interval time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(interval)
	return t.C, t.Stop
}

// timer is work that runs without an event: once at startup, and then on
// every tick of its interval.
type timer struct {
	what     string
	interval time.Duration
	// first runs at startup, next on each tick.
	first, next func(context.Context) error
}

// timers are the catch-up pass and the sweep. The catch-up pass at startup
// always runs; one on the timer is skipped if another replica has just run
// one.
func (a *App) timers() []timer {
	return []timer{
		{what: "catch-up", interval: catchup.Interval, first: a.CatchUp.Pass, next: a.CatchUp.TimedPass},
		{what: "sweep", interval: sweepInterval, first: a.sweep, next: a.sweep},
	}
}

// sweep deletes the records whose expiry has passed.
func (a *App) sweep(ctx context.Context) error {
	if err := store.Sweep(ctx, a.Store, a.now(), records.ExpiringPrefixes()); err != nil {
		return err
	}
	a.log.Info("expired records swept")
	return nil
}

// startTimers runs each timer in its own goroutine until ctx is done. A run
// that fails is logged, and the next tick tries again. wait returns once
// every timer has stopped, after any run in flight has returned.
func startTimers(ctx context.Context, log *slog.Logger, newTicker tickerFunc, ts []timer) (wait func()) {
	var wg sync.WaitGroup
	for _, t := range ts {
		wg.Go(func() {
			ticks, stop := newTicker(t.interval)
			defer stop()
			run := func(f func(context.Context) error) {
				if ctx.Err() != nil {
					return
				}
				if err := f(ctx); err != nil {
					log.Warn(t.what+" failed; trying again at the next tick", "next_in", t.interval, "err", err)
				}
			}
			run(t.first)
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticks:
					run(t.next)
				}
			}
		})
	}
	return wg.Wait
}
