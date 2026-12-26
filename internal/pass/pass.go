// Package pass handles what GitHub's webhooks say about pull requests. A pass
// over a pull request reads it, has the router decide what happened and who is
// told, saves its record, and puts what is to be told in the queue. It calls no
// service that people are told through, so trouble with one never fails a webhook.
//
// The record is saved before its entries are queued, and names them until they
// are in the queue. A pass that stops at any point is made good by the next one
// for the pull request, which is at the latest that of the webhook that GitHub
// delivers again.
package pass

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/settings"
)

// tries is how many times a pass starts when others keep saving the pull
// request's record first. GitHub can send a webhook for each of many checks at
// once.
const tries = 10

// GitHub is what a pass asks GitHub, as the installation an event came from.
type GitHub interface {
	// PullRequest reads a pull request's current state, with the checks on its
	// head commit if withChecks is true. ok is false if the pull request does not
	// exist or the installation cannot see it.
	PullRequest(ctx context.Context, installation int64, owner, name string, number int, withChecks bool) (pr githubapp.PullRequest, ok bool, err error)
}

// Delivery is what a pass asks a delivery.
type Delivery interface {
	Name() records.DeliveryName
	// Destination gives where the delivery sends the notifications of a GitHub
	// account, and false if it can reach nobody for the account. It reads the data
	// store only.
	Destination(ctx context.Context, account records.GitHubUserID) (string, bool, error)
}

// Deps is what a Runner is built from.
type Deps struct {
	Records *records.DB
	GitHub  GitHub
	// Deliveries are the ways of telling an author, in the order they are shown,
	// and Settings are the same deliveries as people's settings have them.
	Deliveries []Delivery
	Settings   settings.Deliveries
	// Channels is the delivery that the channels of the rules are on.
	Channels records.DeliveryName
	// Wake is called with the entries that a pass has queued.
	Wake func([]records.Entry)
	Now  func() time.Time
	// Wait pauses for a duration, or until ctx is done. Nil means a real timer;
	// tests pass their own.
	Wait func(ctx context.Context, d time.Duration) error
	Log  *slog.Logger
}

// Runner makes the passes that webhooks and finished waits for labels call for.
// It keeps nothing between calls: everything it must remember is in the store.
type Runner struct{ Deps }

// NewRunner returns a Runner.
func NewRunner(d Deps) *Runner {
	if d.Wait == nil {
		d.Wait = sleep
	}
	return &Runner{Deps: d}
}

// sleep waits for d, or until ctx is done.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// subject is a pull request to make a pass over, and what calls for it.
type subject struct {
	ref records.PRRef
	// owner and name are the repository's, which GitHub's query needs. They are
	// those of the webhook, which can be newer than the record's.
	owner, name string
	happened    time.Time

	// team is the team that a webhook says was requested as a reviewer, or zero.
	team records.TeamID
	// labelsWaited is set at the end of a wait for labels.
	labelsWaited bool
	// check is a check that finished, run a workflow run that failed, and kept a
	// failure that was kept for one of the record's commits. At most one is set.
	check *router.FinishedCheck
	run   *records.FailedRun
	kept  *records.Unmatched
}

// repository is the repository's name as owner/name, or empty if a part of it is
// not known, so that nothing is written.
func (s subject) repository() string {
	if s.owner == "" || s.name == "" {
		return ""
	}
	return s.owner + "/" + s.name
}

// failedRun is the workflow run that calls for the pass, if one does.
func (s subject) failedRun() *records.FailedRun {
	if s.kept != nil {
		return s.kept.Run
	}
	return s.run
}

// aboutChecks says whether a check calls for the pass.
func (s subject) aboutChecks() bool { return s.check != nil || s.kept != nil && s.kept.Run == nil }

// checkFailed says whether a check that failed calls for the pass.
func (s subject) checkFailed() bool {
	return s.check != nil && s.check.Failed || s.kept != nil && s.kept.Run == nil
}

// fate says what becomes of what calls for the pass, once the pull request's
// record is read and before anything is read from GitHub.
func (s subject) fate(old *records.PullRequest, author router.Author) router.Fate {
	switch {
	case s.kept != nil && old == nil:
		return router.Ignored
	case s.kept != nil:
		return router.KeptFate(*s.kept, *old, author)
	case s.check != nil:
		return router.CheckFate(*s.check, old, author)
	case s.run != nil:
		return router.RunFate(*s.run, old, false)
	}
	return router.Passed
}

// failure is what to keep of what calls for the pass, if its commit leads to no
// pull request.
func (s subject) failure() records.Unmatched {
	switch {
	case s.kept != nil:
		return *s.kept
	case s.run != nil:
		return router.KeepRun(s.ref.Installation, s.ref.Repository, *s.run, s.happened)
	}
	return router.KeepCheck(*s.check, s.happened)
}

// over makes a pass over a pull request, and starts again when another saved the
// record first. An error means that something failed which trying again could fix.
func (r *Runner) over(ctx context.Context, s subject) error {
	for try := range tries {
		// Only the first try waits for GitHub to name a review's teams, so that the
		// webhook stays within GitHub's time.
		err := r.try(ctx, s, try == 0)
		if !errors.Is(err, records.ErrConflict) {
			return err
		}
	}
	return fmt.Errorf("pull request %s #%d kept changing while it was saved: %w", s.repository(), s.ref.Number, records.ErrConflict)
}

// try is one try of a pass. It returns records.ErrConflict if the record changed
// while it worked.
func (r *Runner) try(ctx context.Context, s subject, wait bool) error {
	record, found, err := r.Records.PR(ctx, s.ref)
	if err != nil {
		return err
	}
	in := router.Input{Ref: s.ref, RequestedTeam: s.team, LabelsWaited: s.labelsWaited, Run: s.failedRun(), Kept: s.kept != nil,
		Delivery: r.Channels, Happened: s.happened}
	if found {
		in.Old = &record
		if err := r.handOver(ctx, record); err != nil {
			return err
		}
	}

	if s.checkFailed() && found && record.State == records.PROpen {
		// The author's settings can say that a failed check calls for nothing, and
		// that saves the read of GitHub.
		if in.Author, err = r.author(ctx, record.AuthorID, record.AuthorLogin, s); err != nil {
			return err
		}
	}
	switch s.fate(in.Old, in.Author) {
	case router.Ignored:
		if !found {
			return nil
		}
		if s.checkFailed() {
			r.logSkipped(s.ref, router.NoChecks(in.Author, record))
		}
		return r.finish(ctx, record, s.look(record.Look))
	case router.Kept:
		return r.keep(ctx, s)
	}

	if s.failedRun() == nil {
		current, ok, err := r.read(ctx, s, record, wait)
		if err != nil {
			return err
		}
		if !ok {
			return r.finish(ctx, record, nil)
		}
		in.GitHub = &current
	}
	if err := r.gather(ctx, s, &in); err != nil {
		return err
	}
	in.Now, in.Life = r.Now(), rand.Text()[:lifeLength]
	return r.carryOut(ctx, in, router.Decide(in))
}

// lifeLength is how long the random text is that tells the records of one pull
// request apart. A character has 5 random bits.
const lifeLength = 10

// look gives the commits of a record that the pass looks up kept failures for: none
// if it handles such a failure itself.
func (s subject) look(commits []string) []string {
	if s.kept != nil {
		return nil
	}
	return commits
}

// gather reads what the router needs from the data store. The author of a pass
// about a failed check has been read already.
func (r *Runner) gather(ctx context.Context, s subject, in *router.Input) error {
	var err error
	if in.Rules, err = r.Records.Rules(ctx); err != nil {
		return err
	}
	if in.Old != nil {
		// What was shown before there was a record belongs to an earlier one.
		if in.Shown, err = r.Records.ShownOf(ctx, s.ref); err != nil {
			return err
		}
	}
	if len(in.Author.Destinations) > 0 {
		return nil
	}
	if in.GitHub == nil {
		in.Author, err = r.author(ctx, in.Old.AuthorID, in.Old.AuthorLogin, s)
		return err
	}
	a := in.GitHub.Author
	s.owner, s.name, _ = strings.Cut(in.GitHub.Repository, "/")
	if err := r.renamed(ctx, records.GitHubUserID(a.ID), a.Login); err != nil {
		return err
	}
	in.Author, err = r.author(ctx, records.GitHubUserID(a.ID), a.Login, s)
	return err
}

// carryOut writes what the router decided.
func (r *Runner) carryOut(ctx context.Context, in router.Input, d router.Decision) error {
	// Other webhooks find the pull request by these. They come before the record,
	// so that a pass which stops in between is made good by the next, and writing
	// them again changes nothing.
	if d.Head != "" {
		if err := r.Records.PutHead(ctx, in.Ref, d.Head); err != nil {
			return err
		}
	}
	if d.Merge != "" {
		if err := r.Records.PutMerge(ctx, in.Ref, d.Merge); err != nil {
			return err
		}
	}
	if d.Wait != nil {
		if err := r.Records.AddWait(ctx, *d.Wait); err != nil {
			return err
		}
	}

	saved := d.Record
	if d.Save {
		var err error
		if saved, err = r.Records.SavePR(ctx, d.Record); err != nil {
			return err
		}
	}
	r.logSkipped(in.Ref, d.Skipped)
	if d.Wait != nil {
		r.Log.Info("a post waits for the labels that a workflow may add", "pr", queue.RefAttr(in.Ref), "until", d.Wait.Until)
	}
	if err := r.handOver(ctx, saved); err != nil {
		return err
	}
	if d.OldHead != "" {
		// This comes after the save, because the commit may be the head again for a
		// pass that lost it. A pointer that is left goes when the record does.
		if err := r.Records.DeleteHead(ctx, in.Ref, d.OldHead); err != nil {
			r.Log.Warn("could not delete the pointer from a pull request's last head commit", "pr", queue.RefAttr(in.Ref), "err", err)
		}
	}
	return r.finish(ctx, saved, d.Look)
}

// handOver puts the entries that a saved record owes in the queue, and tells the
// worker.
func (r *Runner) handOver(ctx context.Context, pr records.PullRequest) error {
	if len(pr.Owed) == 0 {
		return nil
	}
	if err := queue.HandOver(ctx, r.Records, pr); err != nil {
		return err
	}
	for _, e := range pr.Owed {
		r.Log.Info("notification", append(queue.LogAttrs(e), "outcome", "queued")...)
	}
	r.Wake(pr.Owed)
	return nil
}

// finish handles the failures that were kept for the commits in look, and saves
// the record with nothing left to do. What it owed is in the queue already.
//
// A record that has changed meanwhile is left to the pass that changed it, which
// does whatever it finds undone.
func (r *Runner) finish(ctx context.Context, pr records.PullRequest, look []string) error {
	var found []records.Unmatched
	var none, some []string
	for _, commit := range look {
		kept, err := r.Records.Kept(ctx, pr.Ref.Installation, pr.Ref.Repository, commit)
		if err != nil {
			return err
		}
		if len(kept) == 0 {
			none = append(none, commit)
			continue
		}
		some, found = append(some, commit), append(found, kept...)
	}
	if err := r.save(ctx)(router.Queued(pr, none)); err != nil {
		return err
	}
	if len(found) == 0 {
		return nil
	}

	owner, name, _ := strings.Cut(pr.Repository, "/")
	var errs []error
	for _, u := range found {
		errs = append(errs, r.over(ctx, subject{ref: pr.Ref, owner: owner, name: name, happened: u.Happened, kept: &u}))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("handling a failure that came before its pull request: %w", err)
	}
	now, ok, err := r.Records.PR(ctx, pr.Ref)
	if err != nil || !ok {
		return err
	}
	return r.save(ctx)(router.LookedUp(now, some))
}

// save returns a function that saves a record if there is something to save. If
// the record has changed since it was read, that is left as it is.
func (r *Runner) save(ctx context.Context) func(pr records.PullRequest, save bool) error {
	return func(pr records.PullRequest, save bool) error {
		if !save {
			return nil
		}
		if _, err := r.Records.SavePR(ctx, pr); err != nil && !errors.Is(err, records.ErrConflict) {
			return err
		}
		return nil
	}
}

// keep keeps a failure whose commit leads to a pull request that has no record
// yet, or none that says it merged. The pass that saves that record looks for the
// failure once it has. If it has saved by now it may have looked too soon, and
// this one starts again.
func (r *Runner) keep(ctx context.Context, s subject) error {
	if err := r.Records.Keep(ctx, s.failure(), r.Now().Add(router.UnmatchedLife)); err != nil {
		return err
	}
	pr, found, err := r.Records.PR(ctx, s.ref)
	if err != nil {
		return err
	}
	if found && s.fate(&pr, router.Author{}) != router.Kept {
		return records.ErrConflict
	}
	return nil
}

// logSkipped logs what an author is not told. The worker says what comes of each
// entry.
func (r *Runner) logSkipped(ref records.PRRef, skipped []router.Skipped) {
	for _, s := range skipped {
		e := records.Entry{Event: s.Event, QueuePlace: records.QueuePlace{Delivery: s.Destination.Delivery, Destination: s.Destination.Name, PR: ref}}
		r.Log.Info("notification", append(queue.LogAttrs(e), "outcome", "skipped: "+s.Why)...)
	}
}
