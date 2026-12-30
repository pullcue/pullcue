// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package catchup reads GitHub's webhook delivery log and asks GitHub to
// send again the deliveries that PullCue did not handle, so that webhooks
// missed while it was stopped, unreachable or failing are handled late
// rather than lost. It also has the look at a repository that missed webhooks,
// which finds what changed there from GitHub's present state.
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
	// Overlap is how far before the catch-up record's time a pass reads,
	// for deliveries that reached the log late.
	Overlap = 5 * time.Minute
	// LogLife is how long GitHub keeps a delivery in its log. A pass never
	// reads further back.
	LogLife = 3 * 24 * time.Hour
	// RetryLimit is how long after first asking for a delivery again PullCue
	// keeps asking. It asks once more than that if GitHub has not sent the
	// delivery since.
	RetryLimit = 24 * time.Hour
	// RetryRecordLife is how long a retried-delivery record is kept: until
	// GitHub has dropped the delivery from its log.
	RetryRecordLife = 4 * 24 * time.Hour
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

// events are the webhook events PullCue acts on, and so the only ones worth
// asking for again. ping, and events PullCue does not use, are not.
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

// AsksAfterSetup reports whether PullCue asks for the webhook of an attempt
// again after its first start, however long before that GitHub sent it. It does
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

// Runner runs passes over the delivery log. It keeps nothing between passes:
// what it must remember is in the store.
type Runner struct {
	db     *records.DB
	github GitHub
	now    func() time.Time
	log    *slog.Logger
	// finished and sleep are never nil.
	finished func(time.Time)
	sleep    func(context.Context, time.Duration)
}

// Deps is what a Runner is built from.
type Deps struct {
	Records *records.DB
	GitHub  GitHub
	Now     func() time.Time
	Log     *slog.Logger
	// Finished, if set, is told when a pass last succeeded, by this copy or
	// another: after each pass, and whenever the catch-up record is read.
	Finished func(time.Time)
	// Sleep waits for a time, or until the context is done. Only a test sets
	// it.
	Sleep func(context.Context, time.Duration)
}

// NewRunner returns a Runner.
func NewRunner(d Deps) *Runner {
	finished := d.Finished
	if finished == nil {
		finished = func(time.Time) {}
	}
	wait := d.Sleep
	if wait == nil {
		wait = sleep
	}
	return &Runner{db: d.Records, github: d.GitHub, now: d.Now, log: d.Log, finished: finished, sleep: wait}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// group is every attempt of one delivery, by its GUID.
type group struct {
	guid string
	// first is the earliest attempt read, latest the newest.
	first, latest githubapp.Attempt
	ok            bool
	// inWindow is true if an attempt is newer than the time the pass reads
	// back to.
	inWindow bool
	// asked is when PullCue first asked for the delivery again, once that is
	// noted. It is noted before GitHub is asked, so a pass that stopped in
	// between leaves the time of a request that was never made.
	asked time.Time
}

// Pass is the pass at startup. It always reads the delivery log, as pass does.
//
// With no catch-up record this is PullCue's first start, and Pass writes one
// with the current time. Until a pass has asked for the webhooks that setup mode
// refused, Pass waits SetupWait first.
func (r *Runner) Pass(ctx context.Context) error {
	c, found, err := r.db.CatchUp(ctx)
	if err != nil {
		return fmt.Errorf("reading the catch-up record: %w", err)
	}
	if !found {
		now := r.now()
		c = records.CatchUp{ReadTo: now, FinishedAt: now, FirstStart: now, SetupPending: true}
		if err := r.db.PutCatchUp(ctx, c); err != nil {
			return fmt.Errorf("writing the first catch-up record: %w", err)
		}
		r.log.Info("first start, so catch-up begins from now", "from", now)
	}
	r.finished(c.FinishedAt)
	if c.SetupPending {
		r.sleep(ctx, SetupWait)
		if ctx.Err() != nil {
			// PullCue is stopping. The record says what is left to do.
			return nil
		}
		// Another replica may have done it meanwhile.
		if c, _, err = r.db.CatchUp(ctx); err != nil {
			return fmt.Errorf("reading the catch-up record: %w", err)
		}
	}
	return r.pass(ctx, c)
}

// pass reads the delivery log back to the time in the catch-up record, less
// the overlap, and asks GitHub to redeliver each delivery of an event PullCue
// handles that has no successful attempt, oldest first. It records that it asks
// for each before it asks for the first. The catch-up record moves forward
// only if every call succeeded; otherwise pass returns the errors and the next
// one reads the same stretch again.
//
// The first pass also asks for the older deliveries that AsksAfterSetup names,
// if they are on the pages it reads. A new GitHub App's whole log is
// usually on the first page.
func (r *Runner) pass(ctx context.Context, c records.CatchUp) error {
	start := r.now()
	since := c.ReadTo.Add(-Overlap)
	if oldest := start.Add(-LogLife); since.Before(oldest) {
		since = oldest
	}
	attempts, pages, err := r.read(ctx, since)
	if err != nil {
		return fmt.Errorf("reading the delivery log: %w", err)
	}

	missed := pending(groups(attempts, since), c.SetupPending)
	var asked, givenUp int
	var errs []error
	// Every record is written before the first webhook is asked for. Until its
	// webhook has been handled a record says that it is still to come, and late
	// notifications wait for it.
	for _, g := range missed {
		if ctx.Err() != nil {
			break
		}
		if err := r.note(ctx, g); err != nil {
			errs = append(errs, err)
		}
	}
	for _, g := range missed {
		if ctx.Err() != nil {
			break
		}
		if g.asked.IsZero() {
			// It could not be noted, which is an error already.
			continue
		}
		retried, err := r.ask(ctx, g)
		switch {
		case err != nil:
			errs = append(errs, err)
		case retried:
			asked++
		default:
			givenUp++
		}
	}
	if ctx.Err() != nil {
		// The catch-up record still says what is left to do.
		r.log.Info("catch-up was cut short, because PullCue is shutting down; the next pass does the rest", "since", since, "missed", len(missed), "asked", asked)
		return nil
	}
	attrs := []any{"since", since, "pages", pages, "attempts", len(attempts), "asked", asked, "given_up", givenUp, "failed", len(errs)}
	if len(errs) > 0 {
		r.log.Warn("catch-up pass failed", attrs...)
		return errors.Join(errs...)
	}
	end := r.now()
	if err := r.db.PutCatchUp(ctx, records.CatchUp{ReadTo: start, FinishedAt: end, FirstStart: c.FirstStart}); err != nil {
		return fmt.Errorf("writing the catch-up record: %w", err)
	}
	r.finished(end)
	r.log.Info("catch-up pass finished", attrs...)
	return nil
}

// TimedPass is the pass a timer runs. It is skipped if the catch-up record
// shows a pass that finished less than Recent ago, since another replica has
// then just done the work. The pass at startup is Pass, which always runs.
func (r *Runner) TimedPass(ctx context.Context) error {
	c, found, err := r.db.CatchUp(ctx)
	if err != nil {
		return fmt.Errorf("reading the catch-up record: %w", err)
	}
	if !found {
		return r.Pass(ctx)
	}
	if r.now().Sub(c.FinishedAt) < Recent {
		r.finished(c.FinishedAt)
		r.log.Info("catch-up pass skipped, because one finished recently", "finished_at", c.FinishedAt)
		return nil
	}
	r.finished(c.FinishedAt)
	return r.pass(ctx, c)
}

// read lists the delivery log, newest first, a page at a time, until a page
// reaches back to since or the log ends.
func (r *Runner) read(ctx context.Context, since time.Time) (attempts []githubapp.Attempt, pages int, err error) {
	cursor := ""
	for {
		page, next, err := r.github.Deliveries(ctx, cursor)
		if err != nil {
			return nil, pages, err
		}
		pages++
		attempts = append(attempts, page...)
		if next == "" || len(page) == 0 || reaches(page, since) {
			return attempts, pages, nil
		}
		cursor = next
	}
}

// reaches reports whether a page holds an attempt from since or earlier.
func reaches(page []githubapp.Attempt, since time.Time) bool {
	for _, a := range page {
		if !a.DeliveredAt.After(since) {
			return true
		}
	}
	return false
}

// groups gathers the attempts by GUID. Every attempt read counts towards
// whether a delivery succeeded, but only a delivery with an attempt after
// since is in the pass's window: the ones before were the previous pass's.
func groups(attempts []githubapp.Attempt, since time.Time) []*group {
	byGUID := make(map[string]*group)
	var out []*group
	for _, a := range attempts {
		if a.GUID == "" {
			continue
		}
		g := byGUID[a.GUID]
		if g == nil {
			g = &group{guid: a.GUID, first: a, latest: a}
			byGUID[a.GUID] = g
			out = append(out, g)
		}
		if earlier(a, g.first) {
			g.first = a
		}
		if earlier(g.latest, a) {
			g.latest = a
		}
		g.ok = g.ok || a.OK()
		g.inWindow = g.inWindow || a.DeliveredAt.After(since)
	}
	return out
}

// AsksAgain reports whether catch-up asks for a delivery again when none of
// its attempts succeeded, from its latest attempt. It does for an event
// PullCue handles, unless PullCue answered that attempt 400: it could not
// decode the delivery, and sending it again cannot change that.
func AsksAgain(latest githubapp.Attempt) bool {
	return slices.Contains(events, latest.Event) && latest.StatusCode != http.StatusBadRequest
}

// pending picks the deliveries to ask for again, oldest first by their
// first attempt: those in the window, of an event PullCue handles, with no
// successful attempt, unless AsksAgain rules them out. With setup, those that
// AsksAfterSetup names can be from before the window.
func pending(gs []*group, setup bool) []*group {
	var out []*group
	for _, g := range gs {
		in := g.inWindow || setup && AsksAfterSetup(g.latest)
		if !in || g.ok || !AsksAgain(g.latest) {
			continue
		}
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b *group) int {
		switch {
		case earlier(a.first, b.first):
			return -1
		case earlier(b.first, a.first):
			return 1
		}
		return 0
	})
	return out
}

// earlier orders attempts by time, and by ID within a second, since GitHub
// gives times to the second and IDs in the order it made the attempts.
func earlier(a, b githubapp.Attempt) bool {
	if !a.DeliveredAt.Equal(b.DeliveredAt) {
		return a.DeliveredAt.Before(b.DeliveredAt)
	}
	return a.ID < b.ID
}

// note records that PullCue asks GitHub for a delivery again, and when it first
// did.
func (r *Runner) note(ctx context.Context, g *group) error {
	now := r.now()
	first, err := r.db.FirstRetry(ctx, g.guid, g.first.DeliveredAt, now, now.Add(RetryRecordLife))
	if err != nil && ctx.Err() == nil {
		r.log.Warn("could not record that a missed webhook is asked for again", "github_delivery", g.guid, "err", err)
	}
	if err != nil {
		return fmt.Errorf("recording the retried delivery %s: %w", g.guid, err)
	}
	g.asked = first
	return nil
}

// ask asks GitHub to redeliver a delivery's latest attempt, unless PullCue
// first asked for it more than RetryLimit ago and GitHub has sent it since.
// retried is false when it gave up.
func (r *Runner) ask(ctx context.Context, g *group) (retried bool, err error) {
	attrs := []any{"github_delivery", g.guid, "event", g.latest.Event, "action", g.latest.Action,
		"attempt_id", g.latest.ID, "attempt_status", g.latest.Status, "first_asked", g.asked}
	if r.now().Sub(g.asked) > RetryLimit && g.latest.DeliveredAt.After(g.asked) {
		r.log.Error("a missed webhook is given up after 24 hours", attrs...)
		return false, nil
	}
	if err := r.github.Redeliver(ctx, g.latest.ID); err != nil {
		if ctx.Err() == nil {
			r.log.Warn("could not ask GitHub to send a missed webhook again", append(attrs, "err", err)...)
		}
		return false, fmt.Errorf("asking for the delivery %s again: %w", g.guid, err)
	}
	r.log.Info("asked GitHub to send a missed webhook again", attrs...)
	return true, nil
}
