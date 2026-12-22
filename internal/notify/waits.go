package notify

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

const (
	// LabelsWait is how long after a pull request is opened, or marked ready
	// for review, a rule that skips labels waits before it posts. Labels are
	// often added by a workflow, which takes 10 to 30 seconds.
	LabelsWait = time.Minute
	// WaitInterval is how often PullCue looks for waits that have ended.
	WaitInterval = 10 * time.Second
	// waitRetry is how long after a failure a post that waited is tried
	// again, and waitRetryLimit how long after its wait ended PullCue keeps
	// trying.
	waitRetry      = time.Minute
	waitRetryLimit = 24 * time.Hour
	// waitTimeout is how long ending one wait may take.
	waitTimeout = 30 * time.Second
)

// labelsBy is when the labels that a workflow adds to a pull request are taken
// to be there. It goes by GitHub's times alone, so that every webhook, retry
// and copy of PullCue works out the same time.
func labelsBy(pr githubapp.PullRequest) time.Time {
	return pr.ReadyAt.Add(LabelsWait)
}

// WaitsOver tests the pull requests whose wait for labels has ended against
// the rules again, with their labels as they are now, and posts those that
// still match. The waits are in the store, so that a restart loses none. Two
// copies of PullCue may end the same wait, as a post is claimed before it is
// sent. A pull request that fails is logged and tried again later, until
// waitRetryLimit, and does not hold up the others.
func (e *Engine) WaitsOver(ctx context.Context) error {
	ws, err := e.db.Waits(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, w := range ws {
		if ctx.Err() != nil {
			break
		}
		if now := e.now(); now.Before(w.Until) || now.Before(w.RetryAt) {
			continue
		}
		if err := e.waitOver(ctx, w); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// waitOver ends one wait. Once begun it is not cut short when PullCue stops,
// as a webhook is not, so that no post is left claimed and not sent.
func (e *Engine) waitOver(ctx context.Context, w records.Wait) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), waitTimeout)
	defer cancel()
	owner, name, _ := strings.Cut(w.Repository, "/")
	hint := Hint{LabelsWaited: true}
	if e.now().Sub(w.Until) > LateAfter {
		hint.LateFrom = w.Until
	}
	err := e.PullRequestChanged(ctx, PR{Ref: w.PR, Owner: owner, Name: name}, hint)
	if err == nil {
		return e.db.DeleteWait(ctx, w)
	}
	// The time may have run out, and the wait must still be written.
	ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), updateTimeout)
	defer cancel()
	if e.now().Sub(w.Until) > waitRetryLimit {
		e.log.Warn("a post that waited for labels is given up", "pr", refAttr(w.PR), "err", err)
		return e.db.DeleteWait(ctx, w)
	}
	w.RetryAt = e.now().Add(waitRetry)
	e.log.Warn("a post that waited for labels failed", "pr", refAttr(w.PR), "retry_at", w.RetryAt, "err", err)
	return e.db.RetryWait(ctx, w)
}
