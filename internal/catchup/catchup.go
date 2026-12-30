// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package catchup finds out what PullCue missed while it was stopped, unreachable
// or failing. It reads GitHub's webhook delivery log for the deliveries that PullCue
// did not handle. For most of them it looks at the repository that they were about,
// which finds what changed there from GitHub's present state. The few that say that
// something has gone it asks GitHub to send again.
package catchup

import (
	"cmp"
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
// catching up on. ping, and events PullCue does not use, are not.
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
// what it must remember is in the store, and so is which repositories a Looker is to
// look at.
type Runner struct {
	db     *records.DB
	github GitHub
	now    func() time.Time
	log    *slog.Logger
	// finished, wake and sleep are never nil.
	finished func(time.Time)
	wake     func()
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
	// Wake, if set, is told that a pass has recorded a repository to look at.
	Wake func()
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
	wake := d.Wake
	if wake == nil {
		wake = func() {}
	}
	wait := d.Sleep
	if wait == nil {
		wait = sleep
	}
	return &Runner{db: d.Records, github: d.GitHub, now: d.Now, log: d.Log, finished: finished, wake: wake, sleep: wait}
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
	// sent is when GitHub first tried to deliver it, and zero if that is not known.
	// An attempt that GitHub made because it was asked to does not say.
	sent time.Time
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
		c = records.CatchUp{ReadTo: now, FinishedAt: now, FirstStart: now, SetupPending: true, RoundsBegun: true}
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
// the overlap, and does what todoFor says with each delivery that has no successful
// attempt. It records the repositories to look at, and wakes the looker. Then it asks
// GitHub to redeliver the others, oldest first, and records that it asks for each
// before it asks for the first. The catch-up record moves forward only if every
// call succeeded; otherwise pass returns the errors and the next one reads the same
// stretch again. A webhook that a look has covered adds nothing then. After an upgrade
// the first rounds have to know up to when the log had been read, so the record moves
// only once they have begun.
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
	if err := r.date(ctx, missed); err != nil {
		return fmt.Errorf("reading when the missed webhooks were first sent: %w", err)
	}
	// Every record is written before the first webhook is asked for. Until its
	// webhook has been handled, or its repository looked at, a record says that
	// something is still to come, and late notifications wait for it. The webhook of a
	// repository's removal deletes what is stored about it, unless a record says that it
	// missed webhooks and GitHub says that it was given back. So none is asked for until
	// the next pass if a record could not be written.
	toLookAt, errs := r.lookAt(ctx, missed)
	var asked, givenUp int
	if len(errs) == 0 {
		asked, givenUp, errs = r.askFor(ctx, toAskFor(missed))
	}
	if asked == 0 && len(errs) == 0 {
		var over int
		asked, over, errs = r.askFor(ctx, toProve(attempts, missed, c))
		givenUp += over
	}
	if ctx.Err() != nil {
		// The catch-up record still says what is left to do.
		r.log.Info("catch-up was cut short, because PullCue is shutting down; the next pass does the rest", "since", since, "missed", len(missed), "to_look_at", toLookAt, "asked", asked)
		return nil
	}
	attrs := []any{"since", since, "pages", pages, "attempts", len(attempts), "to_look_at", toLookAt, "asked", asked, "given_up", givenUp, "failed", len(errs)}
	if len(errs) > 0 {
		r.log.Warn("catch-up pass failed", attrs...)
		return errors.Join(errs...)
	}
	end := r.now()
	if err := r.db.ChangeCatchUp(ctx, func(c *records.CatchUp) {
		if c.RoundsBegun {
			c.ReadTo = start
		}
		c.FinishedAt, c.SetupPending = end, false
	}); err != nil {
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
		// There is one such attempt. GitHub can list it twice, with the same time.
		if !a.Redelivery {
			g.sent = a.DeliveredAt
		}
		g.ok = g.ok || a.OK()
		g.inWindow = g.inWindow || a.DeliveredAt.After(since)
	}
	return out
}

// AsksAgain reports whether PullCue missed a delivery when none of its attempts
// succeeded, from its latest attempt, so that sending it again could help. That is so
// for an event PullCue handles, unless PullCue answered that attempt 400: it could not
// decode the delivery, and sending it again cannot change that. The status page and the
// alerts count these. todoFor says what a pass does with each.
func AsksAgain(latest githubapp.Attempt) bool {
	return slices.Contains(events, latest.Event) && latest.StatusCode != http.StatusBadRequest
}

// todo is what a pass does with a missed webhook.
type todo int

const (
	// nothing: the webhook would have led to nothing.
	nothing todo = iota
	// askAgain: the pass asks GitHub to send it again.
	askAgain
	// lookLater: the pass records that its repository is to be looked at.
	lookLater
)

// todoFor says what a pass does with a missed webhook, from its latest attempt. A
// webhook about a pull request, a review, a check or a workflow run says that something
// has changed in a repository, which a look at the repository finds. The others say
// that something has gone or was added, and GitHub lists nothing that has gone, so they
// are asked for. A webhook that does not name its repository is asked for too, since
// there is nothing to look at.
func todoFor(latest githubapp.Attempt) todo {
	if !AsksAgain(latest) {
		return nothing
	}
	switch latest.Event {
	case "check_run", "workflow_run":
		if latest.Action != "completed" {
			return nothing
		}
	case "pull_request", "pull_request_review", "status":
	default:
		return askAgain
	}
	if latest.InstallationID <= 0 || latest.RepositoryID <= 0 {
		return askAgain
	}
	return lookLater
}

// toAskFor picks the missed webhooks that a pass asks for again.
func toAskFor(missed []*group) []*group {
	var out []*group
	for _, g := range missed {
		if todoFor(g.latest) == askAgain {
			out = append(out, g)
		}
	}
	return out
}

// toProve picks the webhook that a pass asks for when it has asked for no other, if the
// newest attempt was not accepted, of those that AsksAgain names. Without it they would be
// nothing but failures until something happens on GitHub, and nobody could tell whether
// GitHub reaches PullCue. The status page and the alerts go by the same attempts, so an
// accepted ping does not count.
//
// It is the newest that was missed, whatever todoFor says of it, but for one that the pass
// has just given up. It is never one from before PullCue's first start, for the reason that
// AsksAfterSetup gives, so one with no known time is left out.
func toProve(attempts []githubapp.Attempt, missed []*group, c records.CatchUp) []*group {
	if len(missed) == 0 || c.SetupPending {
		return nil
	}
	// Each webhook in missed has one of these.
	counted := slices.DeleteFunc(slices.Clone(attempts), func(a githubapp.Attempt) bool { return !AsksAgain(a) })
	if slices.MaxFunc(counted, order).OK() {
		return nil
	}
	var newest *group
	for _, g := range missed {
		// One that was to be asked for has been given up, or it would have been.
		if g.sent.IsZero() || g.sent.Before(c.FirstStart) || todoFor(g.latest) == askAgain {
			continue
		}
		if newest == nil || g.sent.After(newest.sent) {
			newest = g
		}
	}
	if newest == nil {
		return nil
	}
	return []*group{newest}
}

// pending picks the deliveries that were missed, oldest first by their first
// attempt: those in the window, of an event PullCue handles, with no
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
	slices.SortFunc(out, func(a, b *group) int { return order(a.first, b.first) })
	return out
}

// order compares attempts by time, and by ID within a second, since GitHub
// gives times to the second and IDs in the order it made the attempts.
func order(a, b githubapp.Attempt) int {
	return cmp.Or(a.DeliveredAt.Compare(b.DeliveredAt), cmp.Compare(a.ID, b.ID))
}

func earlier(a, b githubapp.Attempt) bool { return order(a, b) < 0 }

// date completes when GitHub first tried to deliver each missed webhook, from the
// records of those that were asked for again. The pages can hold no more of such a
// webhook than the attempts that GitHub made when it was asked.
func (r *Runner) date(ctx context.Context, missed []*group) error {
	if len(missed) == 0 {
		return nil
	}
	first, err := r.db.FirstDelivered(ctx)
	if err != nil {
		return err
	}
	for _, g := range missed {
		if at, ok := first[g.guid]; ok && (g.sent.IsZero() || at.Before(g.sent)) {
			g.sent = at
		}
	}
	return nil
}

// lookAt records which repositories are to be looked at because of what was missed,
// and since when. It returns how many repositories it added something to, and wakes the
// looker if there are any.
//
// A webhook adds nothing if the time of its first attempt is not known. That attempt was
// accepted, or is so old that a look has covered it, and what failed since is an attempt
// that someone asked for. With the time of that one, a webhook that fails at every
// request would lead to a look each time.
func (r *Runner) lookAt(ctx context.Context, missed []*group) (added int, errs []error) {
	var repos []repoKey
	times := make(map[repoKey][]time.Time)
	for _, g := range missed {
		if todoFor(g.latest) != lookLater {
			continue
		}
		if g.sent.IsZero() {
			r.log.Debug("a missed webhook leads to no look at its repository, because GitHub's log does not show when it was first sent", "github_delivery", g.guid,
				"event", g.latest.Event, "action", g.latest.Action, "installation", g.latest.InstallationID, "repository_id", g.latest.RepositoryID)
			continue
		}
		key := repoKey{records.InstallationID(g.latest.InstallationID), records.RepositoryID(g.latest.RepositoryID)}
		if times[key] == nil {
			repos = append(repos, key)
		}
		times[key] = append(times[key], g.sent)
	}
	for _, key := range repos {
		if ctx.Err() != nil {
			break
		}
		changed, err := r.db.AddMissed(ctx, key.installation, key.repository, times[key], r.now())
		if err != nil {
			if ctx.Err() == nil {
				r.log.Warn("could not record that a repository missed webhooks", "installation", int64(key.installation), "repository_id", int64(key.repository), "err", err)
			}
			errs = append(errs, fmt.Errorf("recording that the repository %d is to be looked at: %w", key.repository, err))
		}
		if changed {
			added++
		}
	}
	if added > 0 {
		r.wake()
	}
	return added, errs
}

// askFor asks GitHub to send webhooks again. It records that it asks for each before it
// asks for the first.
func (r *Runner) askFor(ctx context.Context, gs []*group) (asked, givenUp int, errs []error) {
	for _, g := range gs {
		if ctx.Err() != nil {
			break
		}
		if err := r.note(ctx, g); err != nil {
			errs = append(errs, err)
		}
	}
	for _, g := range gs {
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
	return asked, givenUp, errs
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
