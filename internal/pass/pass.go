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
	"slices"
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
	// came from, with the checks on its head commit if it is open. ok is false if the
	// pull request does not exist or the installation cannot see it.
	PullRequest(ctx context.Context, installation int64, owner, name string, number int) (pr githubapp.PullRequest, ok bool, err error)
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
	// ToldByRound, if set, is called each time that a pass which no webhook led to has
	// queued something to tell. The worker can still find that a rule leaves it out.
	ToldByRound func()
	Now         func() time.Time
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
	// check is a check that finished, and run a workflow run that failed. At most one
	// is set. A round that finds another number of failed checks gives check no name.
	check *router.FinishedCheck
	run   *records.FailedRun
	// asked is set to true once GitHub is asked for the pull request, if it is not nil.
	asked *bool
}

// repository is the repository's name as owner/name, or empty if a part of it is
// not known, so that nothing is written.
func (s subject) repository() string {
	if s.owner == "" || s.name == "" {
		return ""
	}
	return s.owner + "/" + s.name
}

// checkFailed says whether a check that failed calls for the pass.
func (s subject) checkFailed() bool { return s.check != nil && s.check.Failed }

// counts says whether what calls for the pass still does, once the pull request's
// record is read and before anything is read from GitHub.
func (s subject) counts(old *records.PullRequest, author router.Author) bool {
	switch {
	case s.check == nil && s.run == nil:
		return true
	case old == nil:
		return false
	case s.check != nil:
		return router.CheckCounts(*s.check, *old, author)
	}
	return router.RunCounts(*s.run, *old)
}

// errBusy means that others saved a pull request's record first at every try.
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
	in := router.Input{Ref: s.ref, RequestedTeam: s.team, FromLook: s.fromLook, LabelsWaited: s.labelsWaited, AboutCheck: s.check != nil, Run: s.run,
		Delivery: r.Channels, Happened: s.happened, GitHubDelivery: s.githubDelivery}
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
		return r.finish(ctx, record)
	}

	if s.run == nil {
		current, ok, err := r.read(ctx, s, record, wait)
		if err != nil {
			return err
		}
		if !ok {
			return r.finish(ctx, record)
		}
		if s.check != nil && current.ChecksErr != nil {
			return fmt.Errorf("pull request %s #%d: %w: %w", s.repository(), s.ref.Number, githubapp.ErrChecksUnknown, current.ChecksErr)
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
	tells := func(e records.Entry) bool { return e.Event != records.EventChanged }
	if r.ToldByRound != nil && in.GitHubDelivery == "" && slices.ContainsFunc(saved.Owed, tells) {
		r.ToldByRound()
	}
	if in.GitHub != nil && in.GitHub.ChecksErr != nil {
		r.Log.Warn("GitHub did not give a pull request's checks, so a check that failed is told later; anything else is told as usual",
			queue.PRAttr(in.Ref, d.Record.Repository), deliveryAttr(in.GitHubDelivery), "err", in.GitHub.ChecksErr)
	}
	r.logSkipped(d.Record, d.Skipped, in.GitHubDelivery)
	if d.Wait != nil {
		r.Log.Info("a post waits for the labels that a workflow may add", queue.PRAttr(in.Ref, d.Record.Repository), "until", d.Wait.Until, deliveryAttr(in.GitHubDelivery))
	}
	if err := r.handOver(ctx, saved); err != nil {
		return err
	}
	return r.finish(ctx, saved)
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

// finish saves a record without the entries it owed, which are in the queue.
//
// A conflict needs no other try. As a rule another pass has saved the record first. That
// one read it with these entries, and put them in the queue before it decided anything.
// Firestore can also give a conflict when nobody has saved. The record then goes on owing
// the entries. The next pass queues them again, and the worker drops those that were told.
func (r *Runner) finish(ctx context.Context, pr records.PullRequest) error {
	if len(pr.Owed) == 0 {
		return nil
	}
	pr.Owed = nil
	if _, err := r.Records.SavePR(ctx, pr); err != nil && !errors.Is(err, records.ErrConflict) {
		return err
	}
	return nil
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
