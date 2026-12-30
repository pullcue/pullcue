// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package poll

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
)

// lookBack is how long before the start of the last finished round a round asks from.
// GitHub's search can be behind, and a pull request that it gave too late for one round
// is then found by a later one.
const lookBack = 24 * time.Hour

// round is one round of an installation.
type round struct {
	*Poller
	inst githubapp.Installation
	// record is the record of rounds as claimed. The round notes in it which pull
	// requests failed.
	record records.Rounds
	// stop ends the round, once the claim is lost.
	stop func()
	// noRuns is set once GitHub has refused the workflow runs of the account.
	noRuns atomic.Bool
}

// ending is how a round ended.
type ending struct {
	since time.Time
	// found is how many pull requests GitHub's search gave, and passes how many of them
	// were brought up to date. runs is how many workflow runs that failed after a merge
	// PullCue had not known of.
	found, passes, runs int
	// answered is whether GitHub answered for a pass, or a request for workflow runs.
	answered bool
	// failed counts the pull requests that failed.
	failed int
	// err is what kept the round from finishing, or nil if it finished. pr is the pull
	// request that it is about, if it is about one.
	err error
	pr  *subject
}

// subject is a pull request that a round compares with its record.
type subject struct {
	githubapp.FoundPullRequest
	ref records.PRRef
	// failing is set if the pull request failed in the rounds before. It gets a pass in
	// any case, and one that is not in GitHub's answer has nothing but its name.
	failing bool
	// happened is the time at which what the pass finds is dated.
	happened time.Time
	// passed is whether the pass was made and asked GitHub.
	passed bool
	// compared is set if GitHub's answer is known to lead to nothing, so that only the
	// workflow runs are to be asked for.
	compared bool
	// mergeSHA is the commit as which it has merged, once that is known. It is empty for
	// one that has not merged, or that PullCue has no record of.
	mergeSHA string
	// last is what is in memory of the merge.
	last merge
	// answered is whether GitHub answered the request for the runs on that commit.
	answered bool
	// runs is how many of the runs that failed on that commit PullCue had not known of.
	runs int
}

func (s *subject) attrs(inst githubapp.Installation) []any {
	return append(about(inst), "repository", s.repository(), "repository_id", s.RepositoryID, "pr", s.Number)
}

func (s *subject) repository() string { return s.Owner + "/" + s.Name }

// since gives the time from which a round asks. No round asks for what was updated
// before PullCue first saw the installation. Nor does it look back further than the
// records of closed pull requests are kept, because PullCue has forgotten what it told
// of those that closed before.
func since(r records.Rounds, now time.Time) time.Time {
	from := r.FinishedStart.Add(-lookBack)
	for _, t := range []time.Time{r.FirstSeen, now.Add(-router.Retention)} {
		if t.After(from) {
			from = t
		}
	}
	return from
}

// make makes the round. If the search fails, what it had found is worked on all the same.
func (r *round) make(ctx context.Context) ending {
	e := ending{since: since(r.record, r.record.BeganAt)}
	var found githubapp.PullRequestSearch
	searched := r.ask(func() (err error) {
		found, err = r.github.SearchPullRequests(ctx, r.inst.ID, r.inst.Account.Login, e.since)
		return err
	})
	e.found = len(found.PullRequests)
	if searched != nil {
		searched = fmt.Errorf("searching for the pull requests: %w", searched)
	}
	r.reportLeftOut(found)

	work, err := r.covered(ctx, r.work(found.PullRequests))
	if err != nil {
		e.err = fmt.Errorf("listing the repositories: %w", err)
		return e
	}
	errs := each(ctx, len(work), func(i int) error {
		if work[i].compared {
			return nil
		}
		return r.bring(ctx, work[i], r.compare)
	})
	r.askForRuns(ctx, work, errs)
	r.note(ctx, &e, work, errs)
	if e.err == nil {
		e.err = searched
	}
	return e
}

// askForRuns asks for the workflow runs after each merge, once every pass has had its
// turn. GitHub may refuse some of what can be hundreds of requests, and that must not keep
// the round from its passes. The merge whose runs GitHub gave the longest ago comes first,
// after those whose runs it has not given, so rounds that are cut short get to them all.
// errs is what came of the passes, and a failure here goes in its place.
func (r *round) askForRuns(ctx context.Context, work []*subject, errs []error) {
	var merged []int
	for i, s := range work {
		if errs[i] == nil && s.mergeSHA != "" {
			s.last = r.foundMerged(s.ref, s.mergeSHA)
			merged = append(merged, i)
		}
	}
	slices.SortStableFunc(merged, func(a, b int) int { return work[a].last.answeredAt.Compare(work[b].last.answeredAt) })
	for n, err := range each(ctx, len(merged), func(n int) error { return r.bring(ctx, work[merged[n]], r.runsAfterMerge) }) {
		errs[merged[n]] = err
	}
}

// ask is Allowances.Ask for the round's installation.
func (r *round) ask(call func() error) error { return r.allowances.ask(r.inst.ID, r.now, call) }

// work gives the pull requests to work on, the one that was updated first at the front:
// those of the answer, and those that failed in the rounds before. One whose answer is
// known to lead to nothing is left out, unless it has merged and has runs to ask for.
func (r *round) work(found []githubapp.FoundPullRequest) []*subject {
	var work []*subject
	refOf := func(repository int64, number int) records.PRRef {
		return records.PRRef{Installation: r.record.Installation, Repository: records.RepositoryID(repository), Number: number}
	}
	byRef := map[records.PRRef]*subject{}
	for _, f := range found {
		s := &subject{FoundPullRequest: f, ref: refOf(f.RepositoryID, f.Number), happened: r.record.FinishedStart}
		byRef[s.ref] = s
	}
	for _, f := range r.record.Failing {
		ref := refOf(int64(f.Repository), f.Number)
		s := byRef[ref]
		if s == nil {
			owner, name, _ := strings.Cut(f.Name, "/")
			s = &subject{FoundPullRequest: githubapp.FoundPullRequest{RepositoryID: int64(f.Repository), Owner: owner, Name: name, Number: f.Number}, ref: ref}
			byRef[ref] = s
		}
		s.failing, s.happened = true, f.Happened
	}
	for _, s := range byRef {
		if s.compared = !s.failing && r.remembered(s.ref, answerOf(s.FoundPullRequest)); s.compared {
			if s.mergeSHA = r.mergedAs(s.ref); s.mergeSHA == "" {
				continue
			}
		}
		work = append(work, s)
	}
	slices.SortFunc(work, func(a, b *subject) int {
		return cmp.Or(a.UpdatedAt.Compare(b.UpdatedAt), cmp.Compare(a.RepositoryID, b.RepositoryID), cmp.Compare(a.Number, b.Number))
	})
	return work
}

// covered leaves out the pull requests of the repositories that an installation on
// selected repositories does not cover, because GitHub's search also gives those of the
// account's other public repositories. The failures of such a pull request are forgotten.
//
// The list is read in each round that has something to compare. A copy that kept it
// would not know of a repository that has left, because the webhook that says so reaches
// one copy, and would tell of its pull requests as new ones. A round that has only
// workflow runs to ask for does without the list. Before it tells of a run that failed it
// asks who covers the repository.
func (r *round) covered(ctx context.Context, work []*subject) ([]*subject, error) {
	if r.inst.RepositorySelection != selected || !slices.ContainsFunc(work, func(s *subject) bool { return !s.compared }) {
		return work, nil
	}
	covers := map[int64]bool{}
	if err := r.ask(func() error {
		repos, err := r.github.Repositories(ctx, r.inst.ID)
		for _, repo := range repos {
			covers[repo.ID] = true
		}
		return err
	}); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(work, func(s *subject) bool {
		if !covers[s.RepositoryID] && s.failing {
			r.record.NoteSuccess(s.ref)
		}
		return !covers[s.RepositoryID]
	}), nil
}

// covers asks GitHub whether the installation covers a pull request's repository. One on
// all repositories does. The list that covered reads can be out of date by then, because
// the repository can leave while the round works.
func (r *round) covers(ctx context.Context, s *subject) (covered bool, err error) {
	if r.inst.RepositorySelection != selected {
		return true, nil
	}
	return r.coversNow(ctx, s.RepositoryID)
}

// coversNow asks GitHub which installation covers a repository, and reports whether it is
// this one. The question is asked as the GitHub App, so it does not count against the
// installation's allowance or say how much of that is left. It waits all the same while the
// rounds do, and if GitHub refuses it for a rate limit they wait.
func (r *round) coversNow(ctx context.Context, repository int64) (covered bool, err error) {
	err = r.ask(func() error {
		inst, ok, err := r.github.RepositoryInstallationByID(ctx, repository)
		covered = ok && inst.ID == r.inst.ID
		return err
	})
	if err != nil {
		return false, fmt.Errorf("asking whether the installation covers the repository: %w", err)
	}
	return covered, nil
}

// checkClaim ends the round if its claim has been lost. It comes before each pass, so
// that none begins then.
func (r *round) checkClaim(ctx context.Context) error {
	err := r.db.CheckRound(ctx, r.record)
	if errors.Is(err, records.ErrConflict) {
		r.stop()
		return errUnread
	}
	return err
}

// bring brings PullCue up to date with a pull request, or with the workflow runs on its
// merge commit. how is compare or runsAfterMerge.
func (r *round) bring(ctx context.Context, s *subject, how func(context.Context, *subject, []any) error) error {
	attrs := s.attrs(r.inst)
	return guard(ctx, r.log, attrs, func(ctx context.Context) error {
		err := how(ctx, s, attrs)
		if err != nil && !errors.Is(err, errUnread) {
			r.log.Debug("could not bring a pull request up to date", append(slices.Clip(attrs), "err", err)...)
		}
		return err
	})
}

// compare compares a pull request with its record, and makes a pass over it if they
// differ. The record is read when it is the pull request's turn, so that a pass that a
// webhook has led to meanwhile counts.
//
// A repository can leave an installation on selected repositories after the round listed
// them, and what is stored of it is then deleted. So for a pull request with no record
// GitHub is asked once more whether its repository is covered.
func (r *round) compare(ctx context.Context, s *subject, attrs []any) error {
	old, known, err := r.db.PR(ctx, s.ref)
	if err != nil {
		return err
	}
	checksOnly := false
	if !s.failing {
		if !differs(s.FoundPullRequest, old, known, r.record.FinishedStart) {
			checksOnly = checksDiffer(s.FoundPullRequest, old)
			if !checksOnly {
				r.remember(s.ref, answerOf(s.FoundPullRequest))
				s.mergeSHA = old.MergeSHA
				return nil
			}
		}
		// PullCue was up to date when the last finished round began, but not with a
		// pull request that it did not know.
		if !known && s.UpdatedAt.Before(s.happened) {
			s.happened = s.UpdatedAt
		}
	}
	if !known {
		if covered, err := r.covers(ctx, s); err != nil || !covered {
			return err
		}
	}
	if err := r.checkClaim(ctx); err != nil {
		return err
	}
	asked := true
	err = r.ask(func() (err error) {
		if checksOnly {
			asked, err = r.passes.RoundChecksPass(ctx, s.ref, s.Owner, s.Name, s.HeadSHA, s.happened)
		} else {
			s.mergeSHA, err = r.passes.RoundPass(ctx, s.ref, s.Owner, s.Name, s.happened)
		}
		return err
	})
	if checksOnly && errors.Is(err, githubapp.ErrChecksUnknown) {
		// Nothing else has changed, and the next round finds the same difference. As a
		// failure it would keep the round from finishing, for as long as GitHub counts
		// checks that it does not give.
		r.log.Warn("GitHub counts another number of failed checks on a pull request than PullCue knows of, and did not give them; the next round asks again",
			append(slices.Clip(attrs), "err", err)...)
		return nil
	}
	if err != nil {
		return err
	}
	if checksOnly {
		// The numbers can still differ. The author may not be told of failed checks,
		// so that the record keeps what it had, or GitHub may count in another way.
		r.remember(s.ref, answerOf(s.FoundPullRequest))
	}
	if asked {
		s.passed = true
		r.log.Debug("brought a pull request up to date", attrs...)
	}
	return nil
}

// noActions is what the log says once if the GitHub App may not read the workflow runs of
// an account. Either its registration lacks the permission, or it has it and an owner of
// the account has yet to approve it. PullCue finds out the second nowhere else: GitHub
// sends no webhook about a run without the permission, and no refusal either.
const noActions = "the GitHub App lacks the Actions permission in an account, so nobody is told of a workflow that fails there after a merge; " +
	"what to do is at https://pullcue.dev/docs/installation/maintenance/#new-permissions-after-an-upgrade"

// runsAfterMerge handles each workflow run that failed on a pull request's merge commit
// as its webhook would be. A run finishes without changing the pull request, so every
// round asks, for as long as GitHub's search gives the pull request. If nothing has
// changed since the last answer, GitHub does not count the request against the hourly
// limit. Whether it counts it against the limit for a minute is not known.
//
// Which runs count is for the pass to say. It tells of none twice, so a run can be
// handled in many rounds. That happens about once an hour, because an ETag holds no
// longer than the token that it came with, and in every round on a commit with more than
// 100 runs, whose answer has no ETag.
//
// A run that finished before the time at which the round dates what it finds is dated at
// its end. PullCue knew of it by then, or could have, and someone who was not told of it
// is told late. They may have linked since, or Slack may have refused the message.
//
// Without the permission to read the runs the pull request is done all the same. GitHub
// counts what it refuses, so the round then asks about no other, and the next round
// finds out whether an owner has approved the permission.
func (r *round) runsAfterMerge(ctx context.Context, s *subject, attrs []any) error {
	if r.noRuns.Load() {
		return nil
	}
	var answer githubapp.FinishedRuns
	var found bool
	err := r.ask(func() (err error) {
		answer, found, err = r.github.FinishedRuns(ctx, r.inst.ID, s.Owner, s.Name, s.mergeSHA, s.last.etag)
		return err
	})
	switch {
	case errors.Is(err, githubapp.ErrNoPermission):
		if r.noRuns.CompareAndSwap(false, true) {
			r.sayOnce("runs of "+records.InstallationID(r.inst.ID).String(), noActions, append(about(r.inst), "err", err)...)
		}
		return nil
	case err != nil:
		return fmt.Errorf("listing the workflow runs on the merge commit: %w", err)
	}
	s.answered = true
	r.answered(s.ref)
	switch {
	case !found:
		r.log.Debug("GitHub shows no repository when asked for its workflow runs", attrs...)
		return nil
	case answer.NotModified:
		return nil
	}
	failed := slices.DeleteFunc(answer.Runs, func(run githubapp.WorkflowRunEvent) bool { return !router.RunFailed(run) })
	if len(failed) > 0 {
		// GitHub gives the runs of a public repository that has left the installation too.
		if covered, err := r.covers(ctx, s); err != nil || !covered {
			return err
		}
		if err := r.checkClaim(ctx); err != nil {
			return err
		}
		before, _, err := r.db.PR(ctx, s.ref)
		if err != nil {
			return err
		}
		for _, run := range failed {
			happened := s.happened
			if !run.UpdatedAt.IsZero() && run.UpdatedAt.Before(happened) {
				happened = run.UpdatedAt
			}
			if err := r.passes.Handle(ctx, githubapp.Delivery{Event: run}, happened); err != nil {
				return fmt.Errorf("handling the workflow run %d on the merge commit: %w", run.RunID, err)
			}
		}
		after, _, err := r.db.PR(ctx, s.ref)
		if err != nil {
			return err
		}
		// The record goes if the repository leaves meanwhile.
		if s.runs = max(0, len(after.Runs)-len(before.Runs)); s.runs > 0 {
			r.log.Debug("found workflow runs that failed after a merge", append(slices.Clip(attrs), "runs", s.runs)...)
		}
	}
	r.handled(s.ref, answer.ETag)
	return nil
}

// differs reports whether GitHub's answer about a pull request differs from the record
// of it, so that it needs a pass. known is false if there is no record. lastStart is
// when the last finished round began. The first case that fits decides.
func differs(f githubapp.FoundPullRequest, old records.PullRequest, known bool, lastStart time.Time) bool {
	sameState := known && strings.EqualFold(string(old.State), string(f.State))
	isClosed := f.State != githubapp.PROpen
	switch {
	case len(old.Owed) > 0:
		// A pass saved the record and stopped before its entries were in the queue.
		return true
	case !known && isClosed && f.ClosedAt.Before(lastStart), isClosed && sameState:
		// Someone commented on it, or added a label.
		return false
	}
	// The times are whole seconds, so a pull request can close in the second at which it
	// was last read.
	return !known || !sameState || f.UpdatedAt.After(old.UpdatedAt) || f.HeadSHA != old.HeadSHA
}

// checksDiffer reports whether GitHub's answer about an open pull request gives another
// number of failed checks than its record, where differs finds nothing. A finished check
// does not change the time of the last update. The record of a pull request whose checks
// PullCue has never read has none.
func checksDiffer(f githubapp.FoundPullRequest, old records.PullRequest) bool {
	return old.State == records.PROpen && f.ChecksErr == nil && f.FailedChecks != len(old.Checks.Failed)
}

// note notes in the record of rounds what came of the work, and says in e what keeps the
// round from finishing. Successes come before failures, to make room for them. Once the
// round has been stopped no failure counts, because the stop may be the reason.
func (r *round) note(ctx context.Context, e *ending, work []*subject, errs []error) {
	for i, s := range work {
		if errs[i] == nil {
			r.record.NoteSuccess(s.ref)
		}
		if s.passed {
			e.passes++
		}
		e.runs += s.runs
		e.answered = e.answered || s.passed || s.answered
	}
	stopped := ctx.Err() != nil
	holds := slices.Clone(errs)
	for i, s := range work {
		if stopped || meaningOf(errs[i]) != failed {
			continue
		}
		e.failed++
		fails := r.record.NoteFailure(s.ref, s.repository(), s.happened)
		if fails < records.FailsToLetPass {
			continue
		}
		holds[i] = nil
		attrs := append(s.attrs(r.inst), "since", s.happened, "err", errs[i])
		switch fails {
		case records.FailsToLetPass:
			r.log.Error("PullCue could not bring a pull request up to date in 5 rounds, so what changed there is told late; each round tries it again", attrs...)
		case records.FailsToForget:
			r.log.Error("PullCue could not bring a pull request up to date in 300 rounds and gives it up until it changes again, so what changed there may not have been told", attrs...)
		}
	}
	if i := deciding(holds); i >= 0 {
		e.err = holds[i]
		if meaningOf(e.err) == failed {
			e.pr = work[i]
		}
	}
}

// finish writes how a round ended, and logs it in one line.
func (p *Poller) finish(ctx context.Context, r *round, e ending) {
	writing, cancel := unstopped(ctx)
	defer cancel()
	finished := e.err == nil
	err := p.db.EndRound(writing, r.record, finished, p.now())
	attrs := append(about(r.inst), "since", e.since, "found", e.found, "passes", e.passes, "runs", e.runs, "failed", e.failed)
	wait := waitOf([]error{e.err})
	if wait == nil {
		delete(p.told, r.inst.ID)
		// Only the search and the lists of a round are too few calls to show that the
		// limit has room again.
		if e.answered {
			p.allowances.passed(r.inst.ID, p.now())
		}
	}
	switch {
	case errors.Is(err, records.ErrConflict):
		p.log.Info("a round of an account ended, because the GitHub App was uninstalled there, its record was removed or another copy of PullCue has taken the round over", attrs...)
	case err != nil:
		p.log.Warn("could not record how a round of an account ended, so the next one asks for the same again", append(attrs, "err", err)...)
	case finished && e.passes+e.runs > 0:
		p.log.Info("asked GitHub what changed in an account, and brought PullCue up to date", attrs...)
	case finished:
		p.log.Debug("asked GitHub what changed in an account, and nothing had", attrs...)
	case ctx.Err() != nil:
		p.log.Info("a round of an account was cut short, because PullCue is shutting down; the first one after the next start does the rest", attrs...)
	case wait != nil:
		p.reportWait(r.inst, wait)
	case meaningOf(e.err) == gone:
		p.log.Info("a round of an account ended, because the GitHub App is not installed there any more", attrs...)
	default:
		if e.pr != nil {
			attrs = append(attrs, "repository", e.pr.repository(), "repository_id", e.pr.RepositoryID, "pr", e.pr.Number)
		}
		p.log.Warn("a round of an account did not finish; the next one asks for the same again", append(attrs, "next_in", Interval, "err", e.err)...)
	}
}

// reportWait logs why no round of an installation is made, once for each wait. A
// suspension can last for days, and is logged when it is first met.
func (p *Poller) reportWait(inst githubapp.Installation, w *WaitError) {
	told := p.told[inst.ID]
	if told.Why == w.Why && (w.Why == Suspended || told.Until.Equal(w.Until)) {
		return
	}
	p.told[inst.ID] = *w
	attrs := about(inst)
	switch w.Why {
	case Reserved:
		p.log.Info("the rounds of an account wait, because less than a fifth of its hourly calls to GitHub is left, which is kept for webhooks", append(attrs, "until", w.Until)...)
	case Refused:
		p.log.Warn("the rounds of an account wait, because GitHub's rate limit is reached", append(attrs, "until", w.Until, "err", w.Err)...)
	case Suspended:
		p.log.Warn("the rounds of an account wait, because the GitHub App is suspended there", attrs...)
	}
}

// reportLeftOut logs what GitHub's search may not have given, in one line for each
// round. It does not keep the round from finishing, because the next rounds ask for the
// same 24 hours.
func (r *round) reportLeftOut(s githubapp.PullRequestSearch) {
	if s.LeftOut == 0 && len(s.Crowded) == 0 {
		return
	}
	attrs := append(about(r.inst), "left_out", s.LeftOut, "crowded_seconds", len(s.Crowded))
	if s.LeftOutErr != nil {
		attrs = append(attrs, "err", s.LeftOutErr)
	}
	r.log.Warn("GitHub's search may not have given every pull request that changed in an account; the next round asks again", attrs...)
}
