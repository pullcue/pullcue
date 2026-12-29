// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// Each entry that leaves the queue is counted once, with what came of it.
func TestCount(t *testing.T) {
	scenario(t, store.NewMemory(), func(fx *fixture) {
		fx.pr(1, nil)
		fx.subscribe(fake)
		w := fx.worker("one")
		var counted []string
		w.Count = func(e records.Entry, outcome string) { counted = append(counted, string(e.Event)+" "+outcome) }
		want := func(when string, outcomes ...string) {
			t.Helper()
			fx.left(0)
			if !slices.Equal(counted, outcomes) {
				t.Errorf("%s: counted %q, want %q", when, counted, outcomes)
			}
			counted = nil
		}

		expiring := fx.forSarah(1, run(1))
		expiring.Queued = expiring.Queued.Add(-25 * time.Hour)
		fx.queue(expiring, fx.forSarah(1, run(2)))
		fx.start(w)
		fx.wait(readEvery)
		want("one expired and one told", "workflow_failed expired", "workflow_failed told")

		// The same again has been told already.
		fx.queue(fx.forSarah(1, run(2)))
		fx.wait(readEvery)
		want("told before", "workflow_failed not_told")

		fx.rec.answers(func(_ context.Context, job Job, _ Result) Result { return refuseAll(job, "channel_not_found") })
		fx.queue(fx.forSarah(1, run(3)))
		fx.wait(readEvery)
		want("refused", "workflow_failed refused")

		// An entry with nothing to tell, whose post cannot be edited either.
		n := fx.rule(nil)
		pr := fx.pr(2, func(pr *records.PullRequest) { pr.State = records.PRMerged })
		_, err := fx.db.SaveShown(context.Background(), records.Shown{PR: ref(2), Delivery: fake, Destination: channel, Life: pr.Life, Rule: n,
			Told: []string{records.PostKey, records.MergedKey}, State: records.PostOpen})
		must(t, err)
		fx.queue(fx.forChannel(2, records.EventMerged, records.MergedKey, n))
		fx.wait(readEvery)
		want("told before, and the edit refused", "merged refused")
	})
}

// stuck is a store that fails to delete a queue entry once, after letting through
// as many as pass.
type stuck struct {
	store.Store
	pass int
}

func (s *stuck) Delete(ctx context.Context, key string) error {
	if strings.HasPrefix(key, "queue/") {
		if s.pass--; s.pass == -1 {
			return errors.New("the store does not answer")
		}
	}
	return s.Store.Delete(ctx, key)
}

// Entries that have gone when the deletion of a later one fails are counted too.
func TestCountDeleteFails(t *testing.T) {
	scenario(t, &stuck{Store: store.NewMemory(), pass: 1}, func(fx *fixture) {
		fx.pr(1, nil)
		fx.subscribe(fake)
		w := fx.worker("one")
		var counted []string
		w.Count = func(e records.Entry, outcome string) { counted = append(counted, e.Key+" "+outcome) }
		fx.queue(fx.forSarah(1, run(1)), fx.forSarah(1, run(2)), fx.forSarah(1, run(3)))
		fx.wait(time.Hour)
		fx.start(w)
		fx.wait(time.Hour)
		fx.left(0)
		// The second and third were told before the failure.
		if want := []string{"run/1 told", "run/2 not_told", "run/3 not_told"}; !slices.Equal(counted, want) {
			t.Errorf("counted %q, want %q", counted, want)
		}
	})
}
