// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package catchup shows whether GitHub reaches PullCue. The status page and the alerts
// tell that from GitHub's log of the webhooks it sent, and nothing in it would change
// after a failure until something happens on GitHub. So if the newest webhook was not
// accepted, PullCue asks GitHub to send that one again. At the first start it also asks
// for the webhooks that installing the GitHub App sent, which setup mode refused.
//
// What PullCue missed is not found here. The rounds do that, in package poll.
package catchup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

const (
	// Interval is how often a pass runs after the first.
	Interval = 15 * time.Minute
	// Recent is how lately a pass must have finished, by this replica or
	// another, for a timer's pass to be skipped. It is half the interval, so
	// a replica's own previous pass, one interval ago, never counts, and
	// replicas whose timers fall in the same half of an interval run one pass
	// between them.
	Recent = Interval / 2
	// SetupWait is how long after a start PullCue asks again for the webhooks
	// that setup mode refused, if it has yet to do so. By then a proxy or a load balancer
	// should send webhooks to this copy, and not to the one in setup mode or to
	// none.
	SetupWait = time.Minute
)

// events are the webhook events PullCue acts on. ping, and events PullCue does not use,
// are not.
var events = []string{
	"check_run",
	"installation",
	"installation_repositories",
	"organization",
	"pull_request",
	"pull_request_review",
	"status",
	"workflow_run",
}

// AsksAgain reports whether sending a webhook again could help if none of its attempts
// was accepted, from its latest attempt. That is so for an event PullCue acts on, unless
// PullCue answered that attempt 400: it could not decode the webhook, and sending it
// again cannot change that. The status page and the alerts count these.
func AsksAgain(latest githubapp.Attempt) bool {
	return slices.Contains(events, latest.Event) && latest.StatusCode != http.StatusBadRequest
}

// AsksAfterSetup reports whether PullCue asks for the webhook of an attempt
// again although GitHub first sent it before PullCue's first start. It does
// for those that installing the GitHub App during setup sends. The others could
// do harm so late: one about a pull request sends a late notification if someone
// has changed to an empty store, and one that takes a repository away deletes
// what has been posted since the repository was given back.
func AsksAfterSetup(at githubapp.Attempt) bool {
	return at.Event == "installation" && at.Action == "created" ||
		at.Event == "installation_repositories" && at.Action == "added"
}

// GitHub is the app's delivery log.
type GitHub interface {
	// Deliveries returns one page of the delivery log, newest first. An
	// empty cursor asks for the first page, and next is empty after the
	// last.
	Deliveries(ctx context.Context, cursor string) (attempts []githubapp.Attempt, next string, err error)
	// Redeliver asks GitHub to send the delivery of an attempt again.
	Redeliver(ctx context.Context, id int64) error
}

// Runner makes the passes. It keeps nothing between them.
type Runner struct{ Deps }

// Deps is what a Runner is built from.
type Deps struct {
	Records *records.DB
	GitHub  GitHub
	Now     func() time.Time
	Log     *slog.Logger
	// Sleep waits for a time, or until the context is done. Only a test sets
	// it.
	Sleep func(context.Context, time.Duration)
}

// NewRunner returns a Runner.
func NewRunner(d Deps) *Runner {
	if d.Sleep == nil {
		d.Sleep = sleep
	}
	return &Runner{d}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Pass is the pass at startup. It always reads the delivery log, as pass does.
//
// With no catch-up record this is PullCue's first start, and Pass writes one
// with the current time. Until a pass has asked for the webhooks that setup mode
// refused, Pass waits SetupWait first.
func (r *Runner) Pass(ctx context.Context) error {
	c, found, err := r.Records.CatchUp(ctx)
	if err != nil {
		return fmt.Errorf("reading the catch-up record: %w", err)
	}
	if !found {
		now := r.Now()
		c = records.CatchUp{ReadTo: now, FinishedAt: now, FirstStart: now, SetupPending: true, RoundsBegun: true}
		if err := r.Records.PutCatchUp(ctx, c); err != nil {
			return fmt.Errorf("writing the first catch-up record: %w", err)
		}
		r.Log.Info("first start, so PullCue tells nothing of what happened before now", "from", now)
	}
	if c.SetupPending {
		r.Sleep(ctx, SetupWait)
		if ctx.Err() != nil {
			// PullCue is stopping. The record says what is left to do.
			return nil
		}
		// Another replica may have done it meanwhile.
		if c, _, err = r.Records.CatchUp(ctx); err != nil {
			return fmt.Errorf("reading the catch-up record: %w", err)
		}
	}
	return r.pass(ctx, c)
}

// TimedPass is the pass a timer runs. It is skipped if the catch-up record
// shows a pass that finished less than Recent ago, since another replica has
// then just done the work. The pass at startup is Pass, which always runs.
func (r *Runner) TimedPass(ctx context.Context) error {
	c, found, err := r.Records.CatchUp(ctx)
	if err != nil {
		return fmt.Errorf("reading the catch-up record: %w", err)
	}
	if !found {
		return r.Pass(ctx)
	}
	if r.Now().Sub(c.FinishedAt) < Recent {
		r.Log.Debug("GitHub's log was read a short time ago, so it is not read again", "finished_at", c.FinishedAt)
		return nil
	}
	return r.pass(ctx, c)
}

// pass reads the first page of the delivery log and asks GitHub to send again what
// toAskFor names. The catch-up record says that it did only if every call succeeded.
// Until then the webhooks that installing the GitHub App sent stay to be asked for.
//
// The record's ReadTo moves on too. Nothing reads it here once the rounds have begun, but
// a PullCue 0.1.0 that someone goes back to reads the log from there on.
func (r *Runner) pass(ctx context.Context, c records.CatchUp) error {
	start := r.Now()
	attempts, _, err := r.GitHub.Deliveries(ctx, "")
	if err != nil {
		return fmt.Errorf("reading GitHub's log of webhooks: %w", err)
	}
	var errs []error
	asked := 0
	for _, a := range toAskFor(attempts, c) {
		if ctx.Err() != nil {
			// The next pass finds the rest.
			return nil
		}
		attrs := []any{"github_delivery", a.GUID, "event", a.Event, "action", a.Action, "attempt_id", a.ID, "attempt_status", a.Status}
		if err := r.GitHub.Redeliver(ctx, a.ID); err != nil {
			if ctx.Err() == nil {
				r.Log.Warn("could not ask GitHub to send a missed webhook again", append(attrs, "err", err)...)
			}
			errs = append(errs, fmt.Errorf("asking for the webhook %s again: %w", a.GUID, err))
			continue
		}
		asked++
		r.Log.Info("asked GitHub to send a missed webhook again", attrs...)
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if err := r.Records.ChangeCatchUp(ctx, func(c *records.CatchUp) {
		if c.RoundsBegun {
			c.ReadTo = start
		}
		c.FinishedAt, c.SetupPending = r.Now(), false
	}); err != nil {
		return fmt.Errorf("writing the catch-up record: %w", err)
	}
	r.Log.Info("read GitHub's log of webhooks", "attempts", len(attempts), "asked", asked)
	return nil
}

// webhook is the attempts of one webhook on a page of the log.
type webhook struct {
	first, latest githubapp.Attempt
	accepted      bool
}

// toAskFor picks the attempts whose webhooks a pass asks GitHub to send again, from a page
// of the log, which is newest first: each webhook that installing the GitHub App sent if
// they have still to be asked for, and otherwise the newest webhook, if it was not
// accepted.
//
// Only an attempt that GitHub made by itself says when a webhook was first sent. If the
// page has none, PullCue has been asking for one webhook for so long that its first attempt
// is on a later page, and goes on with that one.
func toAskFor(attempts []githubapp.Attempt, c records.CatchUp) []githubapp.Attempt {
	byGUID := map[string]*webhook{}
	var all []*webhook
	for _, a := range attempts {
		w := byGUID[a.GUID]
		if w == nil {
			w = &webhook{latest: a}
			byGUID[a.GUID] = w
			if a.GUID != "" && AsksAgain(a) {
				all = append(all, w)
			}
		}
		w.first, w.accepted = a, w.accepted || a.OK()
	}

	if c.SetupPending {
		var out []githubapp.Attempt
		for _, w := range slices.Backward(all) {
			if !w.accepted && AsksAfterSetup(w.latest) {
				out = append(out, w.latest)
			}
		}
		return out
	}
	if len(all) == 0 {
		return nil
	}
	newest := all[0]
	for _, a := range attempts {
		if w := byGUID[a.GUID]; !a.Redelivery && slices.Contains(all, w) {
			newest = w
			break
		}
	}
	if newest.accepted || newest.first.DeliveredAt.Before(c.FirstStart) && !AsksAfterSetup(newest.latest) {
		return nil
	}
	return []githubapp.Attempt{newest.latest}
}
