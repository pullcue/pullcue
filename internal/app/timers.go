// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/alerts"
	"github.com/pullcue/pullcue/internal/catchup"
	"github.com/pullcue/pullcue/internal/pass"
	"github.com/pullcue/pullcue/internal/peopleleft"
	"github.com/pullcue/pullcue/internal/poll"
	"github.com/pullcue/pullcue/internal/records"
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
	what string
	// component names the part of PullCue that does the work, for the log.
	component string
	interval  time.Duration
	// woken, if set, receives when next is to run before its tick.
	woken <-chan struct{}
	// first runs at startup, next on each tick and each time that woken receives.
	first, next func(context.Context) error
}

// timers are the catch-up pass, the looks at the repositories that missed webhooks, the
// rounds that ask GitHub what changed, the sweep, the removal of installations on other
// accounts, the posts that waited for labels, the two halves of the check for people who
// have left and, unless alerts are off, the check for alerts. The catch-up pass at
// startup always runs; one on the timer is skipped if another replica has just run one.
// The looks are a timer of their own, so that the catch-up pass keeps its interval while
// a look goes on for an hour. The two halves are timers of their own too, because the one
// for Slack can take more than half an hour, and neither waits for the other.
func (a *App) timers() []timer {
	ts := []timer{
		{what: "catch-up", component: "catchup", interval: catchup.Interval, first: a.CatchUp.Pass, next: a.CatchUp.TimedPass},
		{what: "looking at the repositories that missed webhooks", component: "look", interval: catchup.LookInterval, woken: a.Looker.Woken(), first: a.Looker.Run, next: a.Looker.Run},
		{what: "asking GitHub what changed", component: "poll", interval: poll.Interval, first: a.Poller.Run, next: a.Poller.Run},
		{what: "sweep", component: "store", interval: sweepInterval, first: a.sweep, next: a.sweep},
		{what: "uninstalling from other accounts", component: "uninstall", interval: uninstallInterval, first: a.uninstall.sweep, next: a.uninstall.sweep},
		{what: "posting what waited for labels", component: "pass", interval: pass.WaitInterval, first: a.Passes.WaitsOver, next: a.Passes.WaitsOver},
		{what: "checking for people who have left GitHub", component: "peopleleft", interval: peopleleft.Interval, first: a.PeopleLeft.CheckGitHub, next: a.PeopleLeft.CheckGitHub},
		{what: "checking for people who have left Slack", component: "peopleleft", interval: peopleleft.Interval, first: a.PeopleLeft.CheckChat, next: a.PeopleLeft.CheckChat},
	}
	if a.Alerts != nil {
		ts = append(ts, timer{what: "alerts check", component: "alerts", interval: alerts.Interval, first: a.Alerts.Check, next: a.Alerts.TimedCheck})
	}
	return ts
}

// formatInterval is how often a running PullCue checks that no later version
// has converted the store. A later version waits longer than this, and the time
// a shutdown takes, before it changes a record. Only a test changes it.
var formatInterval = time.Minute

// formatTimer checks the store's format, and calls stop with a
// *records.NewerError once a later version of PullCue has converted the store
// or has begun to. The store was checked when it was opened too.
func formatTimer(db *records.DB, stop context.CancelCauseFunc) timer {
	check := func(ctx context.Context) error {
		err := db.CheckFormat(ctx)
		if _, newer := errors.AsType[*records.NewerError](err); newer {
			stop(err)
			return nil
		}
		return err
	}
	return timer{what: "checking the data store's format", component: "store", interval: formatInterval, first: check, next: check}
}

// sweep deletes the records whose expiry has passed.
func (a *App) sweep(ctx context.Context) error {
	if err := a.Records.Sweep(ctx, a.now()); err != nil {
		return err
	}
	a.log.With("component", "store").Info("expired records deleted from the data store")
	return nil
}

// startTimers runs each timer in its own goroutine until ctx is done, one run at a
// time. A run that fails is logged, and the next tick tries again. One that is cut
// short because PullCue is stopping has not failed. wait returns once every timer has
// stopped, after any run in flight has returned.
func startTimers(ctx context.Context, log *slog.Logger, newTicker tickerFunc, ts []timer) (wait func()) {
	var wg sync.WaitGroup
	for _, t := range ts {
		log := log.With("component", t.component)
		wg.Go(func() {
			ticks, stop := newTicker(t.interval)
			defer stop()
			run := func(f func(context.Context) error) {
				if ctx.Err() != nil {
					return
				}
				switch err := f(ctx); {
				case err != nil && ctx.Err() != nil:
					log.Debug(t.what+" was cut short, because PullCue is shutting down", "err", err)
				case err != nil:
					log.Warn(t.what+" failed; trying again later", "next_in", t.interval, "err", err)
				}
			}
			run(t.first)
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticks:
					run(t.next)
				case <-t.woken:
					run(t.next)
				}
			}
		})
	}
	return wg.Wait
}
