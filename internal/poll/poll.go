// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package poll asks GitHub which pull requests changed. Every 5 minutes, and at a start
// unless one began less than 4 minutes before, a Poller makes a round of each
// installation: it searches GitHub for the pull requests of the installation's account
// that were updated in the last 24 hours, compares each with the record of it, and makes
// a pass over those that differ. So what a webhook would have told is told a few minutes
// later if the webhook never came. The 24 hours count back from the start of the last
// round that finished, which makes good an outage too.
//
// A round also asks for the workflow runs on the merge commit of each pull request that
// has merged, because a run that fails there changes nothing of the pull request.
//
// No list on GitHub shows what is no longer there. So once a day a round also compares
// what is stored with the lists of installations and of repositories, and deletes what is
// stored about one that has gone.
//
// The records of rounds are package records', and what a pass does is package pass's.
package poll

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

const (
	// Interval is the time between two rounds of an installation.
	Interval = 5 * time.Minute
	// renewEvery is how often a copy says that it is still making a round.
	renewEvery = time.Minute
	// rememberFor is how long the answers that led to nothing are remembered.
	rememberFor = time.Hour
	// selected is GitHub's word for an installation that covers some of its account's
	// repositories, and not all of them.
	selected = "selected"
)

// GitHub is what a round asks GitHub for.
type GitHub interface {
	// Installations lists the installations that PullCue serves, with the present
	// logins of their accounts.
	Installations(ctx context.Context) ([]githubapp.Installation, error)
	// Repositories lists the repositories that an installation covers.
	Repositories(ctx context.Context, installation int64) ([]githubapp.Repository, error)
	// InstallationExists reports whether the GitHub App has an installation, also one that
	// Installations leaves out. false is only GitHub's answer that there is none.
	InstallationExists(ctx context.Context, id int64) (bool, error)
	// RepositoryInstallationByID gives the installation that covers a repository, and
	// false if none does. It is asked as the GitHub App.
	RepositoryInstallationByID(ctx context.Context, id int64) (githubapp.Installation, bool, error)
	// SearchPullRequests is githubapp.Client's, as an installation.
	SearchPullRequests(ctx context.Context, installation int64, account string, since time.Time) (githubapp.PullRequestSearch, error)
	// FinishedRuns is githubapp.Client's, as an installation.
	FinishedRuns(ctx context.Context, installation int64, owner, name, sha, etag string) (runs githubapp.FinishedRuns, ok bool, err error)
}

// Passes makes the pass over a pull request.
type Passes interface {
	// RoundPass gives the commit as which the pull request has merged, or nothing if it has
	// not.
	RoundPass(ctx context.Context, ref records.PRRef, owner, name string, happened time.Time) (mergeSHA string, err error)
	// RoundChecksPass makes a pass because another number of checks has failed on head than
	// the record says. asked is false if it ended without asking GitHub, because the
	// author is not told of failed checks. The error is githubapp.ErrChecksUnknown if
	// GitHub did not give the checks.
	RoundChecksPass(ctx context.Context, ref records.PRRef, owner, name, head string, happened time.Time) (asked bool, err error)
	// Handle handles a workflow run that has finished, as its webhook. A run that did not
	// fail, or that no merge of a pull request on record led to, is nothing to it.
	Handle(ctx context.Context, d githubapp.Delivery, happened time.Time) error
}

// Poller makes the rounds. How far they have got is in the store. In memory it has what
// GitHub allows each installation, which answers led to nothing, and what GitHub last said
// of the workflow runs after each merge.
type Poller struct {
	db         *records.DB
	github     GitHub
	passes     Passes
	allowances *Allowances
	app        int64
	upToDate   func(time.Time)
	now        func() time.Time
	log        *slog.Logger
	// id names this copy of PullCue in the claim of a round.
	id string

	// told is the wait that was last logged for each installation, by its ID, and said has
	// the keys of what sayOnce has logged. Only Run, which does not overlap with itself,
	// uses them, and one goroutine at a time.
	told map[int64]WaitError
	said map[string]bool

	// nothing holds the answers that led to nothing, and since is when it was last
	// emptied. merges holds the merged pull requests whose workflow runs the rounds ask
	// for. The work on several pull requests at once adds to both. served is nil until Run
	// has listed the installations.
	mu      sync.Mutex
	served  map[records.InstallationID]served
	nothing map[records.PRRef]answer
	since   time.Time
	merges  map[records.PRRef]merge
}

// Deps is what a Poller is built from.
type Deps struct {
	Records *records.DB
	GitHub  GitHub
	Passes  Passes
	// Allowances is what GitHub allows each installation. Every answer to a call as an
	// installation is to reach it.
	Allowances *Allowances
	// App is the ID of the GitHub App as which PullCue runs.
	App int64
	// UpToDate, if set, is told at the end of each run up to when PullCue is up to date.
	UpToDate func(time.Time)
	Now      func() time.Time
	Log      *slog.Logger
}

// NewPoller returns a Poller.
func NewPoller(d Deps) *Poller {
	return &Poller{db: d.Records, github: d.GitHub, passes: d.Passes, allowances: d.Allowances, app: d.App, upToDate: d.UpToDate, now: d.Now, log: d.Log,
		id: rand.Text(), told: map[int64]WaitError{}, said: map[string]bool{}, nothing: map[records.PRRef]answer{}, merges: map[records.PRRef]merge{}}
}

// Run makes a round of each installation, one after another, and begins with the one
// whose last finished round is the oldest. After them it looks whether the installations
// that have a record of rounds, and that PullCue does not serve, have gone. Two runs of
// one Poller must not overlap. A round that does not finish is logged, and the next one
// asks from the same time. An error means that the installations could not be listed, or
// that the data store failed. When ctx is done the round in hand is cut short.
func (p *Poller) Run(ctx context.Context) error {
	served, err := p.github.Installations(ctx)
	if err != nil {
		return fmt.Errorf("listing the installations: %w", err)
	}
	// An enterprise has no login and no pull requests.
	served = slices.DeleteFunc(served, func(inst githubapp.Installation) bool { return inst.Account.Login == "" })
	rounds, err := p.rounds(ctx, served)
	if err != nil {
		return err
	}
	p.serve(served)
	slices.SortStableFunc(rounds, func(a, b records.Rounds) int { return a.FinishedAt.Compare(b.FinishedAt) })
	p.emptyMemory()

	var errs []error
	var unserved []records.Rounds
	for _, r := range rounds {
		if r.App != p.app {
			p.sayOnce(records.RoundsKey(r.Installation), "what is stored about an installation is from another GitHub App than the one that PullCue runs as, so it is not compared with GitHub, and nothing of it is deleted",
				"installation", int64(r.Installation), "app_id", r.App)
		}
		i := slices.IndexFunc(served, func(inst githubapp.Installation) bool { return inst.ID == int64(r.Installation) })
		if i < 0 {
			unserved = append(unserved, r)
			continue
		}
		if ctx.Err() != nil {
			break
		}
		if err := p.turn(ctx, served[i], r); err != nil {
			errs = append(errs, fmt.Errorf("claiming a round of the installation %d: %w", r.Installation, err))
		}
	}
	for _, r := range unserved {
		if ctx.Err() != nil {
			break
		}
		if err := p.compareInstallation(ctx, r); err != nil {
			errs = append(errs, fmt.Errorf("writing the record of rounds of the installation %d: %w", r.Installation, err))
		}
	}
	if err := p.report(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// rounds reads the records of rounds, and first makes one for each installation that has
// none. Such an installation is new to PullCue, so its first round, which is the next,
// asks for nothing from before now.
//
// The first time that PullCue runs with rounds on a store that it has used before, it
// knows the installations already. Their first rounds go on from where 0.1.0 had read
// GitHub's log to, which the catch-up record says, or from the first webhook that a
// repository of the installation had missed and that 0.1.0 had not yet made good. That
// holds until a round has begun, which is once every such installation has its record.
// Then what 0.1.0 noted of those repositories is deleted, and the catch-up record is
// marked.
//
// A copy of 0.1.0 can write both afterwards, in an upgrade with several copies or if
// someone goes back to it for a while. The next run deletes and marks again. The rounds
// have begun by then, so they go on from their own records.
func (p *Poller) rounds(ctx context.Context, served []githubapp.Installation) ([]records.Rounds, error) {
	rounds, damaged, err := p.db.Rounds(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the records of rounds: %w", err)
	}
	now := p.now()
	c, found, err := p.db.CatchUp(ctx)
	// The catch-up passes fail on a damaged record, and log it.
	if _, bad := errors.AsType[*records.DamagedError](err); err != nil && !bad {
		return nil, fmt.Errorf("reading the catch-up record: %w", err)
	}
	unmarked := err == nil && found && !c.RoundsBegun
	firstSeen, finished := now, now
	var missed map[records.InstallationID]time.Time
	if unmarked && !slices.ContainsFunc(rounds, records.Rounds.Begun) {
		firstSeen, finished = c.FirstStart, c.ReadTo
		if firstSeen.IsZero() {
			firstSeen = c.ReadTo
		}
		if missed, err = p.db.MissedBefore(ctx); err != nil {
			return nil, fmt.Errorf("reading what an earlier version of PullCue had missed: %w", err)
		}
	}
	made := false
	for _, d := range damaged {
		if !slices.ContainsFunc(served, func(inst githubapp.Installation) bool {
			return records.RoundsKey(records.InstallationID(inst.ID)) == d.Key
		}) {
			p.sayOnce(d.Key, "the record of the rounds of an installation that PullCue does not serve is damaged, and does not say which GitHub App it is from, so nothing that is stored about the installation is deleted", "err", d)
		}
	}
	for _, inst := range served {
		id := records.InstallationID(inst.ID)
		if slices.ContainsFunc(rounds, func(r records.Rounds) bool { return r.Installation == id }) {
			continue
		}
		finished := finished
		if at, ok := missed[id]; ok && at.Before(finished) {
			finished = at
		}
		added, err := p.db.AddRounds(ctx, id, p.app, firstSeen, finished)
		if err != nil {
			return nil, fmt.Errorf("making the record of rounds of the installation %d: %w", inst.ID, err)
		}
		made = true
		if !added {
			continue
		}
		attrs := append(about(inst), "since", finished)
		if i := slices.IndexFunc(damaged, func(d *records.DamagedError) bool { return d.Key == records.RoundsKey(id) }); i >= 0 {
			p.log.Error("the record of the rounds of an account was damaged and has been written over, so what changed there before may not have been told", append(attrs, "err", damaged[i])...)
			continue
		}
		p.log.Info("PullCue begins to ask GitHub which pull requests of an account changed", attrs...)
	}
	if unmarked {
		if err := p.db.ForgetMissed(ctx); err != nil {
			return nil, fmt.Errorf("deleting what an earlier version of PullCue had missed: %w", err)
		}
		if err := p.db.ChangeCatchUp(ctx, func(c *records.CatchUp) { c.RoundsBegun = true }); err != nil {
			return nil, fmt.Errorf("writing that the rounds have begun: %w", err)
		}
	}
	if !made {
		return rounds, nil
	}
	if rounds, _, err = p.db.Rounds(ctx); err != nil {
		return nil, fmt.Errorf("reading the records of rounds: %w", err)
	}
	return rounds, nil
}

// turn is an installation's turn in a run. An error means that the round could not be
// claimed.
func (p *Poller) turn(ctx context.Context, inst githubapp.Installation, last records.Rounds) error {
	now := p.now()
	w := p.allowances.held(inst.ID, now)
	if w == nil && inst.Suspended() {
		w = &WaitError{Why: Suspended, Until: now.Add(Interval)}
	}
	if w != nil {
		p.reportWait(inst, w)
		return nil
	}
	claim, claimed, err := p.claim(ctx, last, now)
	if err != nil {
		return err
	}
	if !claimed {
		p.log.Debug("a round of an account is left out, because one began less than 4 minutes ago or another copy of PullCue is making it", about(inst)...)
		return nil
	}

	r := &round{Poller: p, inst: inst, record: claim}
	var e ending
	p.whileClaimed(ctx, claim, func(working context.Context, stop func()) {
		r.stop = stop
		e = r.make(working)
		r.compareRepositories(working, e)
	})
	p.finish(ctx, r, e)
	return nil
}

// whileClaimed does work and renews a claim until it is done. stop ends the work, once the
// claim is lost.
func (p *Poller) whileClaimed(ctx context.Context, claim records.Rounds, work func(working context.Context, stop func())) {
	working, stop := context.WithCancel(ctx)
	defer stop()
	var renewing sync.WaitGroup
	renewing.Go(func() { p.renew(working, claim, stop) })
	work(working, stop)
	stop()
	renewing.Wait()
}

// claim claims a round. A stop does not cut the write short, because a claim that was
// made and not known of would keep every copy away until it lapses.
func (p *Poller) claim(ctx context.Context, last records.Rounds, now time.Time) (records.Rounds, bool, error) {
	ctx, cancel := unstopped(ctx)
	defer cancel()
	return p.db.ClaimRound(ctx, last, p.id, now)
}

// renew renews the claim of a round until ctx is done, and stops the round if the claim
// has been lost.
func (p *Poller) renew(ctx context.Context, r records.Rounds, stop func()) {
	t := time.NewTicker(renewEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		switch err := p.db.RenewRound(ctx, r, p.now()); {
		case errors.Is(err, records.ErrConflict):
			stop()
			return
		case err != nil && ctx.Err() == nil:
			p.log.Warn("could not record that a round of an account is still going on; trying again", "installation", int64(r.Installation), "next_in", renewEvery, "err", err)
		}
	}
}

// answer is what GitHub's search says of a pull request, as far as a round compares it.
type answer struct {
	state   githubapp.PRState
	updated time.Time
	head    string
	// failed is how many checks have failed, or -1 if GitHub did not say.
	failed int
}

func answerOf(f githubapp.FoundPullRequest) answer {
	a := answer{state: f.State, updated: f.UpdatedAt, head: f.HeadSHA, failed: f.FailedChecks}
	if f.ChecksErr != nil {
		a.failed = -1
	}
	return a
}

// remember notes that an answer led to nothing, or that a pass about its number of
// failed checks was made. The next rounds then leave the pull request's record unread
// while GitHub gives the same.
func (p *Poller) remember(ref records.PRRef, a answer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nothing[ref] = a
}

// remembered reports whether an answer is one that led to nothing.
func (p *Poller) remembered(ref records.PRRef, a answer) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	got, ok := p.nothing[ref]
	return ok && got == a
}

// emptyMemory forgets the answers that led to nothing once an hour. A pull request's
// record can come to need a pass while GitHub's answer stays as it is, and is then
// found within the hour. The merges that no round has found for an hour go too: GitHub's
// answers do not have them any more, or the installation is gone.
func (p *Poller) emptyMemory() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if now := p.now(); now.Sub(p.since) >= rememberFor {
		clear(p.nothing)
		maps.DeleteFunc(p.merges, func(_ records.PRRef, m merge) bool { return now.Sub(m.foundAt) >= rememberFor })
		p.since = now
	}
}

// merge is a merged pull request, as far as the rounds need it to ask for its workflow
// runs.
type merge struct {
	// sha is the commit as which it merged.
	sha string
	// foundAt is when a round last found it in GitHub's answer.
	foundAt time.Time
	// answeredAt is when GitHub last answered a request for the runs on that commit, or
	// zero if it has not.
	answeredAt time.Time
	// etag is that of the last answer, once each of its runs has been handled. It is empty
	// before that.
	etag string
}

// foundMerged notes that a round has found a merged pull request, and gives what is in
// memory of it.
func (p *Poller) foundMerged(ref records.PRRef, sha string) merge {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.merges[ref]
	m.sha, m.foundAt = sha, p.now()
	p.merges[ref] = m
	return m
}

// answered notes that GitHub has answered a request for the workflow runs on a merge
// commit.
func (p *Poller) answered(ref records.PRRef) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.merges[ref]
	m.answeredAt = p.now()
	p.merges[ref] = m
}

// handled notes that every run of an answer has been handled.
func (p *Poller) handled(ref records.PRRef, etag string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.merges[ref]
	m.etag = etag
	p.merges[ref] = m
}

// mergedAs gives the merge commit of a pull request that a round has found merged, or
// nothing.
func (p *Poller) mergedAs(ref records.PRRef) (sha string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.merges[ref].sha
}

// about names an installation and its account in the log.
func about(inst githubapp.Installation) []any {
	return []any{"installation", inst.ID, "account", inst.Account.Login}
}
