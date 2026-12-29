// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
)

const (
	// WaitInterval is how often PullCue looks for waits that have ended.
	WaitInterval = 10 * time.Second
	// waitRetry is how long after a failure the end of a wait is tried again, and
	// waitRetryLimit how long after the wait ended PullCue keeps trying.
	waitRetry      = time.Minute
	waitRetryLimit = 24 * time.Hour
	// waitTimeout is how long the end of one wait may take, and noteTimeout how
	// long writing what came of it may.
	waitTimeout = 30 * time.Second
	noteTimeout = 10 * time.Second
)

// WaitsOver makes a pass for each pull request whose wait for labels has ended,
// so that the rules are tested against its labels as they are now. The waits are
// in the store, so that a restart loses none, and two copies of PullCue may end
// the same one. A pull request that fails is logged and tried again later, until
// waitRetryLimit, and does not hold up the others.
func (r *Runner) WaitsOver(ctx context.Context) error {
	ws, err := r.Records.Waits(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, w := range ws {
		if ctx.Err() != nil {
			break
		}
		if now := r.Now(); now.Before(w.Until) || now.Before(w.RetryAt) {
			continue
		}
		errs = append(errs, r.waitOver(ctx, w))
	}
	return errors.Join(errs...)
}

// waitOver ends one wait. Once begun it is not cut short when PullCue stops, as a
// webhook is not.
func (r *Runner) waitOver(ctx context.Context, w records.Wait) error {
	ctx = context.WithoutCancel(ctx)
	owner, name, _ := strings.Cut(w.Repository, "/")
	limited, cancel := context.WithTimeout(ctx, waitTimeout)
	err := r.over(limited, subject{ref: w.PR, owner: owner, name: name, happened: w.Until, githubDelivery: w.GitHubDelivery, labelsWaited: true})
	cancel()

	ctx, cancel = context.WithTimeout(ctx, noteTimeout)
	defer cancel()
	switch {
	case err == nil:
		return r.Records.DeleteWait(ctx, w)
	case r.Now().Sub(w.Until) > waitRetryLimit:
		r.Log.Error("a post that waited for labels is given up after 24 hours of trying", queue.PRAttr(w.PR, w.Repository), "github_delivery", w.GitHubDelivery, "err", err)
		return r.Records.DeleteWait(ctx, w)
	}
	w.RetryAt = r.Now().Add(waitRetry)
	r.Log.Warn("a post that waited for labels failed; trying again", queue.PRAttr(w.PR, w.Repository), "github_delivery", w.GitHubDelivery, "retry_at", w.RetryAt, "err", err)
	return r.Records.RetryWait(ctx, w)
}
