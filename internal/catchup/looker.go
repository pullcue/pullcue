// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package catchup

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// LookInterval is how often a timer runs Looker.Run after its first run.
const LookInterval = time.Minute

const (
	// idleListEvery is how often Run lists the records while none waits and nothing has
	// woken this copy. A list reads every record there is, those looked at already
	// included, which stay for 4 days, and Firestore charges for each. What a pass of
	// this copy adds comes with a wake. So only two records can wait this long: one that
	// another copy added and did not live to look at, and one that this copy wrote
	// although the store reported a failure.
	idleListEvery = 15 * time.Minute
	// renewEvery is how often a look says that it is still going on. Another copy
	// may take it over 3 minutes after it last did.
	renewEvery = time.Minute
	// batchSize is how many pull requests a look reads before it moves its mark, and
	// atOnce how many of them at a time.
	batchSize = 100
	atOnce    = 4
	// writeLimit bounds a write of a look's record, which a stop does not cut short. A
	// look that is stopped makes two at most, so it ends within the 30 seconds that a
	// stop allows the requests in hand.
	writeLimit = 10 * time.Second
)

// newPermissions is the part of the install guide that says how the GitHub App gets a
// permission that it lacks.
const newPermissions = "https://pullcue.dev/docs/installation/maintenance/#new-permissions-after-an-upgrade"

// LookGitHub is what a look asks GitHub, for the most part as the installation that
// covers the repository.
type LookGitHub interface {
	// RepositoryInstallationByID returns the installation that covers a repository. ok is
	// false if none does that PullCue serves.
	RepositoryInstallationByID(ctx context.Context, id int64) (inst githubapp.Installation, ok bool, err error)
	// RepositoryByID reads a repository. ok is false if it does not exist or the
	// installation cannot see it.
	RepositoryByID(ctx context.Context, installation, id int64) (repo githubapp.Repository, ok bool, err error)
	// PullRequestsUpdatedSince lists a repository's pull requests that were last
	// updated at since or later. ok is false if the repository does not exist or the
	// installation cannot see it.
	PullRequestsUpdatedSince(ctx context.Context, installation int64, owner, name string, since time.Time) (list githubapp.UpdatedPullRequests, ok bool, err error)
	// FinishedRuns lists the workflow runs on a commit that have finished, each as the
	// event of its webhook. ok is false if the installation can see no such repository,
	// and the error matches githubapp.ErrNoPermission if it may not read the runs.
	FinishedRuns(ctx context.Context, installation int64, owner, name, sha string) (runs []githubapp.WorkflowRunEvent, ok bool, err error)
}

// Passes makes the passes over the pull requests that a look finds.
type Passes interface {
	// LookAt reads a pull request, compares it with its record and queues what is to
	// be told, dated at happened. mergeSHA is the merge commit if it has merged.
	LookAt(ctx context.Context, ref records.PRRef, owner, name string, happened time.Time) (mergeSHA string, err error)
	// Handle handles a webhook that took place at happened.
	Handle(ctx context.Context, d githubapp.Delivery, happened time.Time) error
}

// Looker looks at the repositories that missed webhooks: it finds the pull requests
// that changed since, and makes a pass over each. What is to be looked at and how far
// each look has got are in the store. In memory it has what GitHub allows each
// installation, the installations without a permission, and when it last looked at each
// repository.
type Looker struct {
	db     *records.DB
	github LookGitHub
	passes Passes
	now    func() time.Time
	log    *slog.Logger

	// id names this copy in the claims of its looks, and is new at each start.
	id         string
	allowances *allowances
	// noRuns has each installation whose workflow runs the GitHub App may not read, once
	// the log says so.
	noRuns sync.Map
	// woken has something in it if Wake has been called since the timer last received
	// from it.
	woken chan struct{}
	// added is whether Wake has been called since Run last listed the records.
	added atomic.Bool
	// idleAt is when Run last listed the records, if none waited then, and zero
	// otherwise. Run alone uses it.
	idleAt time.Time
	// looked is when this copy last began a look at each repository that waits, and
	// damaged has the keys of the damaged records that it has logged. Run alone uses
	// them.
	looked  map[repoKey]time.Time
	damaged map[string]bool
}

// LookerDeps is what a Looker is built from.
type LookerDeps struct {
	Records *records.DB
	GitHub  LookGitHub
	Passes  Passes
	Now     func() time.Time
	Log     *slog.Logger
}

// NewLooker returns a Looker.
func NewLooker(d LookerDeps) *Looker {
	return &Looker{db: d.Records, github: d.GitHub, passes: d.Passes, now: d.Now, log: d.Log,
		id: rand.Text(), allowances: newAllowances(), woken: make(chan struct{}, 1), looked: map[repoKey]time.Time{}, damaged: map[string]bool{}}
}

// ObserveLimit takes in how many calls GitHub says an installation has left. It is to
// be called after each answer from GitHub, whether a look or a webhook led to the
// call. It is safe for concurrent use.
func (k *Looker) ObserveLimit(l githubapp.Limit) { k.allowances.observe(l) }

// HeldUntil returns until when this copy makes no look at an installation's repositories
// because of GitHub's limits on calls, or zero if they do not hold it up. A suspended
// installation is no such reason. It is safe for concurrent use.
func (k *Looker) HeldUntil(installation records.InstallationID) time.Time {
	w, held := errors.AsType[*waitError](k.allowances.check(int64(installation), k.now()))
	if !held || w.why == suspended {
		return time.Time{}
	}
	return w.until
}

// Wake says that there is a repository to look at, so that its look need not wait for
// the timer. It does not block, and is safe for concurrent use.
func (k *Looker) Wake() {
	k.added.Store(true)
	select {
	case k.woken <- struct{}{}:
	default:
	}
}

// Woken receives once after any number of calls to Wake. The timer that calls Run
// reads it between two runs, so a call during a run leads to one more run after it, and
// a call before the first run is kept.
func (k *Looker) Woken() <-chan struct{} { return k.woken }

// Run looks at each repository that is still to be looked at, one after another, but
// for those whose time has not come and those that another copy is looking at. Two
// runs of one Looker must not overlap. A look that fails is logged, and a later run
// tries it again. An error means that the data store failed. When ctx is done the look
// in hand is cut short, and the next run goes on from where it got to. A run does
// nothing if none waited at the last list, as idleListEvery says.
func (k *Looker) Run(ctx context.Context) error {
	now := k.now()
	if !k.added.Swap(false) && !k.idleAt.IsZero() && now.Sub(k.idleAt) < idleListEvery {
		return nil
	}
	k.idleAt = time.Time{}
	looks, damaged, err := k.db.Looks(ctx)
	if err != nil {
		return fmt.Errorf("reading which repositories are to be looked at: %w", err)
	}
	if len(looks) == 0 {
		k.idleAt = now
	}
	k.logDamaged(damaged)
	looked := map[repoKey]time.Time{}
	for _, l := range looks {
		if at, ok := k.looked[keyOf(l)]; ok {
			looked[keyOf(l)] = at
		}
	}
	k.looked = looked

	var errs []error
	for _, l := range inTurn(looks, looked) {
		if ctx.Err() != nil {
			break
		}
		if err := k.turn(ctx, l); err != nil {
			errs = append(errs, fmt.Errorf("claiming the look at the repository %d: %w", l.Repository, err))
		}
	}
	return errors.Join(errs...)
}

// logDamaged logs each damaged record once. The next missed webhook of its repository
// writes over it.
func (k *Looker) logDamaged(damaged []*records.DamagedError) {
	seen := map[string]bool{}
	for _, d := range damaged {
		seen[d.Key] = true
		if !k.damaged[d.Key] {
			k.log.Error("the record of a repository that missed webhooks is damaged, so what changed there may not have been told", "err", d)
		}
	}
	k.damaged = seen
}

// turn is a repository's turn in a run. An error means that the look could not be
// claimed.
func (k *Looker) turn(ctx context.Context, l records.Look) error {
	now := k.now()
	if !outlived(l, now) && k.allowances.check(int64(l.Installation), now) != nil {
		return nil
	}
	claim, claimed, err := k.claim(ctx, l, now)
	if err != nil || !claimed {
		return err
	}
	k.looked[keyOf(l)] = now
	if outlived(claim, now) {
		k.finish(ctx, claim, ending{how: endedOld, since: claim.Mark})
		return nil
	}

	working, stop := context.WithCancel(ctx)
	defer stop()
	var renewing sync.WaitGroup
	renewing.Go(func() { k.renew(working, claim, stop) })
	last, e := k.look(working, claim)
	stop()
	renewing.Wait()
	k.finish(ctx, last, e)
	return nil
}

// claim claims a look. A stop does not cut the write short, because a claim that was
// made and not known of would keep every copy away until it lapses.
func (k *Looker) claim(ctx context.Context, l records.Look, now time.Time) (records.Look, bool, error) {
	ctx, cancel := keep(ctx)
	defer cancel()
	return k.db.ClaimLook(ctx, l, k.id, now)
}

// keep gives a context for a write of a look's record that a stop does not cut short.
func keep(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), writeLimit)
}

// renew renews the claim of a look until ctx is done, and stops the look if the claim
// has been lost.
func (k *Looker) renew(ctx context.Context, l records.Look, stop func()) {
	t := time.NewTicker(renewEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		switch err := k.db.RenewLook(ctx, l, k.now()); {
		case errors.Is(err, records.ErrConflict):
			stop()
			return
		case err != nil && ctx.Err() == nil:
			k.log.Warn("could not record that a look at a repository is still going on; trying again", append(repoAttrs(l, ""), "next_in", renewEvery, "err", err)...)
		}
	}
}

// how is how a look ended.
type how int

const (
	// endedDone means that the look is done with every pull request.
	endedDone how = iota
	// endedAdded means that the repository missed more webhooks meanwhile, so that it
	// has to be looked at again.
	endedAdded
	// endedNothing means that there is nothing to look at any more.
	endedNothing
	// endedFailed means that the look failed.
	endedFailed
	// endedWaits means that GitHub allows the installation no more calls until later.
	endedWaits
	// endedCut means that PullCue stops, or that the claim was lost. The write that
	// follows tells which.
	endedCut
	// endedLost means that the look does not belong to this copy any more.
	endedLost
	// endedOld and endedOften mean that the look is given up, because the record has
	// waited for too long or because the look has failed too often.
	endedOld
	endedOften
)

// ending is how a look ended, with what the log says of it.
type ending struct {
	how how
	// repository is the repository's name as owner/name, or empty if it was not found
	// out. since is how far back the look went, and read has the numbers of the pull
	// requests that it read.
	repository string
	since      time.Time
	read       map[int]bool

	// why says why there is nothing to look at.
	why string
	// wait is why and until when the installation's looks wait, or nil if the look met
	// nothing of the kind. A look that failed can have met it as well.
	wait *waitError
	// err is what failed, and pr the number of the pull request whose work it was, or
	// zero if it was none's. counts is whether the failure counts against it.
	err    error
	pr     int
	counts bool
}

// after returns the ending of a look that an error stopped, or that a stop cut short.
func (e ending) after(ctx context.Context, err error) ending {
	if e.wait == nil {
		e.wait = waitOf([]error{err})
	}
	if ctx.Err() != nil {
		e.how = endedCut
		return e
	}
	switch meaningOf(err) {
	case gone:
		e.how, e.why = endedNothing, "the GitHub App is not installed there any more"
	case waits:
		e.how = endedWaits
	default:
		e.how, e.err = endedFailed, err
	}
	return e
}

// target is the repository that a look is at.
type target struct {
	installation records.InstallationID
	repository   records.RepositoryID
	owner, name  string
	// happened is the time that what the look finds is dated at.
	happened time.Time
}

func (t target) ref(pr int) records.PRRef {
	return records.PRRef{Installation: t.installation, Repository: t.repository, Number: pr}
}

// attrs names the repository in the log, and prAttrs one of its pull requests.
func (t target) attrs() []any {
	return []any{"installation", int64(t.installation), "repository", t.owner + "/" + t.name, "repository_id", int64(t.repository)}
}

func (t target) prAttrs(pr int) []any { return append(t.attrs(), "pr", pr) }

// ask makes a call to GitHub as an installation, unless its looks have to wait. An
// error that means that they have to is a *waitError.
func (k *Looker) ask(installation records.InstallationID, call func() error) error {
	if err := k.allowances.check(int64(installation), k.now()); err != nil {
		return err
	}
	return k.allowances.note(int64(installation), call(), k.now())
}

// look looks at a repository, and returns the look as it was last written and how it
// ended. finish writes that.
//
// The pull requests are read from the one that was updated first on, so that the mark
// can say how far the look has got.
func (k *Looker) look(ctx context.Context, l records.Look) (records.Look, ending) {
	e := ending{since: l.Mark, read: map[int]bool{}}
	t := target{installation: l.Installation, repository: l.Repository, happened: l.FirstMissed}
	repo, why, err := k.repository(ctx, t)
	e.repository = repo.FullName
	switch {
	case err != nil:
		return l, e.after(ctx, err)
	case why != "":
		e.how, e.why = endedNothing, why
		return l, e
	}
	t.owner, t.name, _ = strings.Cut(repo.FullName, "/")

	since := l.Mark
	// A second list finds what a long first one missed. It reaches back as far as the
	// first one's work took, so it can be long too, but only a pull request that moves
	// during both is in neither.
	for range 2 {
		// The time from before the first page is asked for, because a pull request that is
		// updated after that can be missing.
		listed := k.now()
		list, err := k.list(ctx, t, since)
		if err != nil {
			return l, e.after(ctx, err)
		}
		for batch := range slices.Chunk(toRead(list, l), batchSize) {
			var goesOn bool
			if l, e, goesOn = k.batch(ctx, t, l, e, batch, listed); !goesOn {
				return l, e
			}
		}
		if !moved(list) {
			break
		}
		// All that was updated before is done.
		since = listed.Add(-listMargin)
	}
	k.allowances.passed(int64(l.Installation), k.now())
	return l, e
}

// repository finds the repository by its ID, which stays the same when it is renamed.
// why says why there is nothing to look at, if there is not. That the installation can
// read the repository does not mean that it covers it, because it can read every public
// one, so the app is asked that too. The installation comes first, because GitHub refuses
// it a token while it is suspended, and the look has to wait then. What GitHub answers the
// app about a suspended installation is not known, and "none" would end the look for good.
func (k *Looker) repository(ctx context.Context, t target) (repo githubapp.Repository, why string, err error) {
	err = k.ask(t.installation, func() error {
		const gone = "it has been deleted, or the GitHub App does not cover it any more, or PullCue does not serve the account that owns it"
		var ok bool
		var err error
		if repo, ok, err = k.github.RepositoryByID(ctx, int64(t.installation), int64(t.repository)); err != nil {
			return err
		}
		if !ok {
			why = gone
			return nil
		}
		inst, ok, err := k.github.RepositoryInstallationByID(ctx, int64(t.repository))
		if err == nil && (!ok || inst.ID != int64(t.installation)) {
			why = gone
		}
		return err
	})
	return repo, why, err
}

// list lists the pull requests that were updated since the mark. The repository was
// found by its ID a moment before. If GitHub has no repository of that name by then,
// or another one, it was renamed or removed in between. That is a failure and does not
// end the look for good: the next look finds the repository by its ID again, or finds
// that it is gone.
func (k *Looker) list(ctx context.Context, t target, mark time.Time) (prs []githubapp.UpdatedPullRequest, err error) {
	err = k.ask(t.installation, func() error {
		list, ok, err := k.github.PullRequestsUpdatedSince(ctx, int64(t.installation), t.owner, t.name, mark)
		switch {
		case err != nil:
			return err
		case !ok:
			return fmt.Errorf("GitHub has no repository %s/%s, which it has just named", t.owner, t.name)
		case list.RepositoryID != int64(t.repository):
			return fmt.Errorf("another repository, %d, has come to be %s/%s", list.RepositoryID, t.owner, t.name)
		}
		prs = list.PullRequests
		return nil
	})
	return prs, err
}

// batch reads some of the pull requests and moves the mark. goesOn is false if the
// look has ended, and e then says how.
func (k *Looker) batch(ctx context.Context, t target, l records.Look, e ending, prs []githubapp.UpdatedPullRequest, listed time.Time) (_ records.Look, _ ending, goesOn bool) {
	errs := k.readAll(ctx, t, prs)
	for i, err := range errs {
		if err == nil {
			e.read[prs[i].Number] = true
		}
	}
	if e.wait = waitOf(errs); e.wait == nil {
		k.allowances.passed(int64(t.installation), k.now())
	}
	writing, cancel := keep(ctx)
	defer cancel()
	// What a stop cuts short has not failed, so it is not counted.
	if ctx.Err() == nil {
		var err error
		if l, err = k.leaveOut(writing, t, l, prs, errs, e.read); err != nil {
			return l, e.after(ctx, err), false
		}
	}
	current := true
	if n := doneFirst(errs); n > 0 {
		var err error
		if l, current, err = k.db.MoveLookMark(writing, l, markAfter(prs[n-1], listed)); err != nil {
			return l, e.after(ctx, err), false
		}
	}
	if i := deciding(errs); i >= 0 {
		e = e.after(ctx, errs[i])
		if e.how == endedFailed {
			e.pr, e.counts = prs[i].Number, blames(prs[i].Number, e.read)
		}
		return l, e, false
	}
	if !current {
		// The mark has gone back and stays there until the record is claimed again, so
		// whatever this look read from here on would be read once more.
		e.how = endedAdded
		return l, e, false
	}
	return l, e, true
}

// leaveOut leaves out the pull request that decides how the look goes on, if its work
// has failed at its last try, and clears its error so that the look goes on without
// it. The count then begins at the next one that fails, so no other is at its last try.
func (k *Looker) leaveOut(ctx context.Context, t target, l records.Look, prs []githubapp.UpdatedPullRequest, errs []error, read map[int]bool) (records.Look, error) {
	i := deciding(errs)
	if i < 0 || meaningOf(errs[i]) != failed || !lastTry(l, prs[i].Number) || !blames(prs[i].Number, read) {
		return l, nil
	}
	l, err := k.db.LeaveOutPR(ctx, l, prs[i].Number)
	if err != nil {
		return l, err
	}
	k.log.Error("a pull request is left out after it failed at 5 looks at its repository, so what changed there may not have been told",
		append(t.prAttrs(prs[i].Number), "err", errs[i])...)
	errs[i] = nil
	return l, nil
}

// readAll does the work of each pull request, atOnce at a time and in order, and
// returns what came of each. A failure does not hold up the others. If GitHub allows
// no more calls, or PullCue stops, no more are begun.
func (k *Looker) readAll(ctx context.Context, t target, prs []githubapp.UpdatedPullRequest) []error {
	errs := make([]error, len(prs))
	var next atomic.Int64
	var ended atomic.Bool
	var working sync.WaitGroup
	for range atOnce {
		working.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= len(prs) {
					return
				}
				if ctx.Err() != nil || ended.Load() {
					errs[i] = errUnread
					continue
				}
				errs[i] = k.ask(t.installation, func() error { return k.read(ctx, t, prs[i].Number) })
				if m := meaningOf(errs[i]); m == waits || m == gone {
					ended.Store(true)
				}
			}
		})
	}
	working.Wait()
	return errs
}

// read does the work of one pull request, within the time that a webhook has. A panic
// becomes an error, as it does for a webhook: the look is made again at each start, so
// PullCue would stop each time.
func (k *Looker) read(ctx context.Context, t target, pr int) (err error) {
	defer func() {
		if p := recover(); p != nil {
			k.log.Error("a look at a pull request panicked", append(t.prAttrs(pr), "panic", p, "stack", string(debug.Stack()))...)
			err = fmt.Errorf("the pass panicked: %v", p)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, githubapp.HandlerTimeout)
	defer cancel()
	mergeSHA, err := k.passes.LookAt(ctx, t.ref(pr), t.owner, t.name, t.happened)
	if err == nil && mergeSHA != "" {
		err = k.runsOn(ctx, t, pr, mergeSHA)
	}
	if err != nil {
		k.log.Debug("could not look at a pull request", append(t.prAttrs(pr), "err", err)...)
		return err
	}
	k.log.Debug("looked at a pull request", t.prAttrs(pr)...)
	return nil
}

// runsOn handles each workflow run that has finished on a pull request's merge commit
// as its webhook would be, but dated as all that the look finds. Those that are still
// going send a webhook when they finish. Which runs count is for the pass to say: it
// tells of none twice, so a run can be handled again at another look.
//
// Without the permission to read them the pull request is done all the same, because
// its next look would be refused too. That is a warning, once for each installation
// since the start. Either the GitHub App's registration lacks the permission, or it has
// it and an owner of the account has yet to approve it. PullCue finds out the second
// nowhere else: GitHub sends no webhook about a run without the permission, and no
// refusal either.
func (k *Looker) runsOn(ctx context.Context, t target, pr int, mergeSHA string) error {
	runs, ok, err := k.github.FinishedRuns(ctx, int64(t.installation), t.owner, t.name, mergeSHA)
	switch {
	case errors.Is(err, githubapp.ErrNoPermission):
		if _, said := k.noRuns.LoadOrStore(t.installation, true); !said {
			k.log.Warn("the GitHub App lacks the Actions permission in an account, so nobody is told of a workflow that fails there after a merge; what to do is at "+newPermissions, append(t.attrs(), "err", err)...)
		}
		return nil
	case err != nil:
		return fmt.Errorf("listing the workflow runs on the merge commit: %w", err)
	case !ok:
		k.log.Debug("GitHub shows no repository when asked for its workflow runs", t.prAttrs(pr)...)
	}
	for _, run := range runs {
		if err := k.passes.Handle(ctx, githubapp.Delivery{Event: run}, t.happened); err != nil {
			return fmt.Errorf("handling the workflow run %d on the merge commit: %w", run.RunID, err)
		}
	}
	return nil
}

// finish writes how a look ended, which gives the claim up, and logs it.
func (k *Looker) finish(ctx context.Context, l records.Look, e ending) {
	ctx, cancel := keep(ctx)
	defer cancel()
	// The installation's wait is logged whether or not the record can be written.
	if e.wait != nil {
		k.reportWait(l, e)
	}
	var wait time.Duration
	var err error
	ended := true
	switch e.how {
	case endedDone, endedNothing, endedOld:
		ended, err = k.db.EndLook(ctx, l)
	case endedFailed:
		if l.Fails+1 >= failsForLook {
			e.how = endedOften
			ended, err = k.db.EndLook(ctx, l)
			break
		}
		wait = waiting(l.Fails + 1)
		against := 0
		if e.counts {
			against = e.pr
		}
		err = k.db.FailLook(ctx, l, against, k.now().Add(wait))
	default:
		// Until when GitHub allows no more calls is kept in memory, and every copy
		// finds it out by itself.
		var retryAt time.Time
		if e.how == endedWaits && e.wait.why == suspended {
			retryAt = e.wait.until
		}
		err = k.db.ReleaseLook(ctx, l, retryAt)
	}
	switch {
	case errors.Is(err, records.ErrConflict):
		// Every write says so once the claim is lost, so nothing has been written since.
		e.how = endedLost
	case err != nil:
		k.log.Warn("could not record how a look at a repository ended, so it is made again", append(repoAttrs(l, e.repository), "err", err)...)
		return
	case !ended:
		e.how = endedAdded
	}
	if e.wait != nil {
		wait = max(wait, e.wait.until.Sub(k.now()).Round(time.Second))
	}
	k.report(l, e, wait)
}

// report logs how a look ended, in one line. wait is how long a failed one waits. One
// that waits for GitHub has the line of reportWait alone.
func (k *Looker) report(l records.Look, e ending, wait time.Duration) {
	repo, got := repoAttrs(l, e.repository), e.attrs(l)
	switch e.how {
	case endedDone:
		k.log.Info("looked at what changed in a repository that missed webhooks", got...)
	case endedAdded:
		k.log.Info("a repository missed more webhooks while PullCue looked at it, so it is looked at again", got...)
	case endedNothing:
		k.log.Info("a repository that missed webhooks is not looked at", append(repo, "reason", e.why)...)
	case endedCut:
		k.log.Info("the look at a repository was cut short, because PullCue is shutting down; it goes on after the next start", got...)
	case endedLost:
		k.log.Info("the look at a repository ended, because its record was removed or another copy of PullCue has taken the look over", repo...)
	case endedFailed:
		if e.pr != 0 {
			got = append(got, "pr", e.pr)
		}
		k.log.Warn("the look at a repository that missed webhooks failed; trying again later", append(got, "next_in", wait, "err", e.err)...)
	case endedOld:
		k.log.Error("the look at a repository is given up after 4 days, so what changed there may not have been told", append(repo, "since", e.since)...)
	case endedOften:
		if e.pr != 0 {
			repo = append(repo, "pr", e.pr)
		}
		k.log.Error("the look at a repository is given up after it failed 100 times in a row, so what changed there may not have been told", append(repo, "since", e.since, "err", e.err)...)
	}
}

// reportWait logs why the looks of an installation wait. The runs until then begin
// none there, so the line is logged once for each wait. A suspension can last for days,
// and is logged when it is first met.
func (k *Looker) reportWait(l records.Look, e ending) {
	attrs, w := e.attrs(l), e.wait
	switch {
	case w.why == reserved:
		k.log.Info("the looks at an account's repositories wait, because less than a fifth of its hourly calls to GitHub is left, which is kept for webhooks", append(attrs, "until", w.until)...)
	case w.why == refused:
		k.log.Warn("the looks at an account's repositories wait, because GitHub's rate limit is reached", append(attrs, "until", w.until, "err", w.err)...)
	case !w.again:
		k.log.Warn("the looks at an account's repositories wait, because the GitHub App is suspended there; trying again every 15 minutes", append(attrs, "err", w.err)...)
	}
}

// attrs says in the log which repository a look was at, and how far it got.
func (e ending) attrs(l records.Look) []any {
	return append(repoAttrs(l, e.repository), "since", e.since, "pull_requests", len(e.read))
}

// repoAttrs names a repository in the log. name is its name as owner/name, and is left
// out if it is not known.
func repoAttrs(l records.Look, name string) []any {
	attrs := []any{"installation", int64(l.Installation)}
	if name != "" {
		attrs = append(attrs, "repository", name)
	}
	return append(attrs, "repository_id", int64(l.Repository))
}
