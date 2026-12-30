// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package pass handles what GitHub's webhooks say about pull requests, and the pull
// requests that a round or a look at a repository finds. A round, package poll's, asks
// GitHub every few minutes which pull requests changed. A pass over a pull request reads
// it, has the router decide what happened and who is told, saves its record, and
// puts what is to be told in the queue. It calls no service that people are told
// through, so trouble with one never fails a webhook.
//
// The record is saved before its entries are queued, and names them until they
// are in the queue. A pass that stops at any point is made good by the next one
// for the pull request, which is as a rule that of the next round.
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

// GitHub is what the passes and the removals of repositories ask GitHub.
type GitHub interface {
	// PullRequest reads a pull request's current state as the installation an event
	// came from, with the checks on its head commit if withChecks is true. ok is false
	// if the pull request does not exist or the installation cannot see it.
	PullRequest(ctx context.Context, installation int64, owner, name string, number int, withChecks bool) (pr githubapp.PullRequest, ok bool, err error)
	// RepositoryInstallationByID returns the installation that covers a repository.
	// ok is false if none does that PullCue serves.
	RepositoryInstallationByID(ctx context.Context, id int64) (inst githubapp.Installation, ok bool, err error)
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

// Runner makes the passes that webhooks, finished waits for labels and looks at
// repositories call for. It keeps nothing between calls: everything it must remember
// is in the store.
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
	// githubDelivery is GitHub's ID of the webhook that calls for the pass, or that
	// led to the wait for labels that has ended. It is empty if a look calls for the
	// pass.
	githubDelivery string

	// team is the team that a webhook says was requested as a reviewer, or zero.
	team records.TeamID
	// fromLook is set when a look at the repository calls for the pass.
	fromLook bool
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

// counts says whether what calls for the pass still does, once the pull request's
// record is read and before anything is read from GitHub. A failure that arrives
// before the record is kept for the pass that makes it.
func (s subject) counts(old *records.PullRequest, author router.Author) bool {
	switch {
	case s.kept == nil && s.check == nil && s.run == nil:
		return true
	case old == nil:
		return false
	case s.kept != nil:
		return router.KeptCounts(*s.kept, *old, author)
	case s.check != nil:
		return router.CheckCounts(*s.check, *old, author)
	}
	return router.RunCounts(*s.run, *old)
}

// errBusy means that others saved a pull request's record first at every try. It is
// no records.ErrConflict, on which a pass that handles a kept failure within
// another would have that one start again as well.
var errBusy = errors.New("the record kept changing while the pass worked")

// over makes a pass over a pull request, and starts again when another saved the
// record first. An error means that something failed which trying again could fix.
func (r *Runner) over(ctx context.Context, s subject) error {
	for try := range tries {
		// Only the first try waits for GitHub to name a review's teams, so that the
		// webhook stays within GitHub's time. A look comes long enough after the
		// reviews that it is there for.
		err := r.try(ctx, s, try == 0 && !s.fromLook)
		if !errors.Is(err, records.ErrConflict) {
			return err
		}
	}
	return fmt.Errorf("pull request %s #%d: %w", s.repository(), s.ref.Number, errBusy)
}

// try is one try of a pass. It returns records.ErrConflict if the record changed
// while it worked.
func (r *Runner) try(ctx context.Context, s subject, wait bool) error {
	record, found, err := r.Records.PR(ctx, s.ref)
	if err != nil {
		return err
	}
	in := router.Input{Ref: s.ref, RequestedTeam: s.team, FromLook: s.fromLook, LabelsWaited: s.labelsWaited, AboutCheck: s.aboutChecks(), Run: s.failedRun(), Kept: s.kept != nil,
		Delivery: r.Channels, Happened: s.happened, GitHubDelivery: s.githubDelivery}
	if s.check != nil && s.check.Failed {
		in.FailedCheck = s.check.Name
	}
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
	if !s.counts(in.Old, in.Author) {
		if !found {
			return nil
		}
		if s.checkFailed() {
			r.logSkipped(record, router.NoChecks(in.Author, record), s.githubDelivery)
		}
		return r.finish(ctx, record, s.lookFor(record.Look), s.happened, s.githubDelivery)
	}

	if s.failedRun() == nil {
		current, ok, err := r.read(ctx, s, record, wait)
		if err != nil {
			return err
		}
		if !ok {
			return r.finish(ctx, record, nil, s.happened, s.githubDelivery)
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

// lookFor gives the commits of a record that the pass looks up kept failures for: none
// if it handles such a failure itself.
func (s subject) lookFor(commits []string) []string {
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
	if err := r.Records.LoginSeen(ctx, records.GitHubUserID(a.ID), a.Login); err != nil {
		return err
	}
	in.Author, err = r.author(ctx, records.GitHubUserID(a.ID), a.Login, s)
	return err
}

// carryOut writes what the router decided.
func (r *Runner) carryOut(ctx context.Context, in router.Input, d router.Decision) error {
	// Other webhooks find the pull request by these. They come before the record,
	// so that a pass which stops in between is made good by the next, and writing
	// them again changes nothing. The pointer from an earlier head commit stays
	// until the record goes. The commit can be the head again, and a pass that
	// deleted the pointer could be held up until after that.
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
	r.logSkipped(d.Record, d.Skipped, in.GitHubDelivery)
	if d.Wait != nil {
		r.Log.Info("a post waits for the labels that a workflow may add", queue.PRAttr(in.Ref, d.Record.Repository), "until", d.Wait.Until, deliveryAttr(in.GitHubDelivery))
	}
	if err := r.handOver(ctx, saved); err != nil {
		return err
	}
	return r.finish(ctx, saved, d.Look, in.Happened, in.GitHubDelivery)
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
		queue.LogQueued.Write(r.Log, e, pr.Repository)
	}
	r.Wake(pr.Owed)
	return nil
}

// finish handles the failures that were kept for the commits in look, and clears
// those commits and what the record owed, which is in the queue already.
//
// happened is when the webhook of this pass took place. A failure that is older
// counts from then: the pull request did not have the commit before, so there was
// nobody to tell, and the notification is not late. githubDelivery is
// the ID of the same webhook, which is the one that the log names for such a
// failure.
func (r *Runner) finish(ctx context.Context, pr records.PullRequest, look []string, happened time.Time, githubDelivery string) error {
	var found []records.Unmatched
	var none, some []string
	for _, commit := range look {
		kept, err := r.Records.Kept(ctx, pr.Ref.Installation, pr.Ref.Repository, commit, r.Now())
		if err != nil {
			return err
		}
		if len(kept) == 0 {
			none = append(none, commit)
			continue
		}
		some, found = append(some, commit), append(found, kept...)
	}
	if err := r.clear(ctx, pr, none); err != nil {
		return err
	}
	if len(found) == 0 {
		return nil
	}

	owner, name, _ := strings.Cut(pr.Repository, "/")
	var errs []error
	for _, u := range found {
		at := u.Happened
		if at.Before(happened) {
			at = happened
		}
		errs = append(errs, r.over(ctx, subject{ref: pr.Ref, owner: owner, name: name, happened: at, githubDelivery: githubDelivery, kept: &u}))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("handling a failure that came before its pull request: %w", err)
	}
	now, ok, err := r.queued(ctx, pr.Ref)
	if err != nil || !ok {
		return err
	}
	return r.clear(ctx, now, some)
}

// clear saves a record without the commits, which the pass has dealt with, and
// without the entries it owes, which are in the queue.
//
// If another pass has saved the record meanwhile, clear reads it and tries again. The
// other cannot do it instead, since it does not know what this pass has dealt with.
// If others are first at every try, the pull request's next pass clears the rest.
func (r *Runner) clear(ctx context.Context, pr records.PullRequest, commits []string) error {
	for range tries {
		cleared, save := router.Queued(pr, commits)
		if !save {
			return nil
		}
		_, err := r.Records.SavePR(ctx, cleared)
		if !errors.Is(err, records.ErrConflict) {
			return err
		}
		var found bool
		if pr, found, err = r.queued(ctx, pr.Ref); err != nil || !found {
			return err
		}
	}
	return nil
}

// queued reads a record, and puts what another pass has left it owing in the queue.
func (r *Runner) queued(ctx context.Context, ref records.PRRef) (pr records.PullRequest, found bool, err error) {
	if pr, found, err = r.Records.PR(ctx, ref); err != nil || !found {
		return pr, false, err
	}
	return pr, true, r.handOver(ctx, pr)
}

// deliveryAttr names the webhook that a log line is about. It is left out if there is
// none, as in a look's pass.
func deliveryAttr(githubDelivery string) slog.Attr {
	if githubDelivery == "" {
		return slog.Attr{}
	}
	return slog.String("github_delivery", githubDelivery)
}

// logSkipped logs what an author is not told. The worker says what comes of each
// entry.
func (r *Runner) logSkipped(pr records.PullRequest, skipped []router.Skipped, githubDelivery string) {
	for _, s := range skipped {
		e := records.Entry{Event: s.Event, GitHubDelivery: githubDelivery, QueuePlace: records.QueuePlace{Delivery: s.Destination.Delivery, Destination: s.Destination.Name, PR: pr.Ref}}
		queue.LogSkipped.Write(r.Log, e, pr.Repository, "reason", s.Why)
	}
}
