// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// hooked is a store that calls a function after each of its calls, which can
// make the call take a while, make it fail, or do something of its own. It calls
// it before a write too, as "putting", and then a failure keeps the write from
// being made.
type hooked struct {
	store.Store
	mu sync.Mutex
	on func(op, key string, found []store.Record) error
}

func (h *hooked) hook(on func(op, key string, found []store.Record) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.on = on
}

func (h *hooked) called(op, key string, found []store.Record, err error) error {
	h.mu.Lock()
	on := h.on
	h.mu.Unlock()
	if on == nil {
		return err
	}
	if failed := on(op, key, found); failed != nil {
		return failed
	}
	return err
}

func (h *hooked) Get(ctx context.Context, key string) (store.Record, error) {
	r, err := h.Store.Get(ctx, key)
	return r, h.called("get", key, nil, err)
}

func (h *hooked) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if err := h.called("putting", r.Key, nil, nil); err != nil {
		return "", err
	}
	v, err := h.Store.Put(ctx, r)
	return v, h.called("put", r.Key, nil, err)
}

func (h *hooked) List(ctx context.Context, prefix string) ([]store.Record, error) {
	recs, err := h.Store.List(ctx, prefix)
	return recs, h.called("list", prefix, recs, err)
}

func withHooks(t *testing.T, f func(fx *fixture, h *hooked)) {
	h := &hooked{Store: store.NewMemory()}
	scenario(t, h, func(fx *fixture) { f(fx, h) })
}

// TestLeaseAtHandle checks that a job begins with enough of the lease left, when
// the writes before it are slow.
func TestLeaseAtHandle(t *testing.T) {
	withHooks(t, func(fx *fixture, h *hooked) {
		n := fx.rule(nil)
		for i := range runPRs {
			pr := fx.pr(i+1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
			_, err := fx.db.SaveShown(context.Background(), records.Shown{PR: pr.Ref, Delivery: fake, Destination: channel, Life: pr.Life, Rule: n, Told: []string{records.PostKey}, State: records.PostOpen})
			must(t, err)
			fx.queue(fx.forChannel(i+1, records.EventMerged, records.MergedKey, n))
		}
		fx.wait(time.Hour)
		h.hook(func(op, key string, _ []store.Record) error {
			if op == "put" && strings.HasPrefix(key, "shown/") {
				time.Sleep(4 * second)
			}
			return nil
		})
		left := time.Duration(0)
		fx.rec.answers(func(_ context.Context, _ Job, res Result) Result {
			left = time.Until(fx.dest(channel).Until)
			return res
		})
		fx.start(fx.worker("a"))
		fx.wait(10 * time.Minute)
		if len(fx.jobs()) != 1 || left < leaseLeft {
			t.Errorf("%d jobs, begun with %s of the lease left", len(fx.jobs()), left)
		}
	})
}

// TestTroubleReadFails checks that a destination's record that cannot be read
// does not cost the others their try.
func TestTroubleReadFails(t *testing.T) {
	withHooks(t, func(fx *fixture, h *hooked) {
		fx.down()
		fx.channels(5)
		fx.start(fx.worker("a"))
		synctest.Wait()
		fx.told()
		h.hook(func(op, key string, _ []store.Record) error {
			if op == "get" && key == "dest/fake/D00" {
				return errors.New("the store did not answer")
			}
			return nil
		})
		fx.rec.answers(nil)
		fx.wait(readEvery + second)
		if got := fx.told(); len(got) != 4 {
			t.Errorf("told %q, want the four that can be read", got)
		}
		h.hook(nil)
		fx.wait(readEvery)
		fx.want("once it can be read", "1:merged")
	})
}

// TestWokenWhileWorked queues an entry just after its destination was listed for
// the last time.
func TestWokenWhileWorked(t *testing.T) {
	withHooks(t, func(fx *fixture, h *hooked) {
		fx.subscribe(fake)
		fx.pr(1, nil)
		w := fx.worker("a")
		first, late := fx.forSarah(1, run(1)), fx.forSarah(1, run(2))
		fx.queue(first)
		var once sync.Once
		h.hook(func(op, key string, found []store.Record) error {
			if op == "list" && strings.HasPrefix(key, "queue/fake/") && len(found) == 0 {
				once.Do(func() {
					fx.queue(late)
					w.Wake([]records.Entry{late})
					// The worker's loop has seen it before the turn ends.
					time.Sleep(second / 2)
				})
			}
			return nil
		})
		fx.start(w)
		begin := time.Now()
		fx.wait(readEvery - second)
		if got := fx.after(begin); len(got) != 2 || got[1] > 2*second {
			t.Errorf("told after %v", got)
		}
	})
}

// TestStopWhileDeciding stops a worker while it reads what a job needs.
func TestStopWhileDeciding(t *testing.T) {
	withHooks(t, func(fx *fixture, h *hooked) {
		fx.subscribe(fake)
		fx.pr(1, nil)
		fx.queue(fx.forSarah(1, run(1)))
		ctx, cancel := context.WithCancel(context.Background())
		h.hook(func(op, key string, _ []store.Record) error {
			if op == "get" && strings.HasPrefix(key, "prs/") {
				cancel()
			}
			return nil
		})
		fx.worker("a").Run(ctx)
		fx.want("after a stop")
		fx.left(1)
		if d := fx.dest(dm); d.Holder != "" || d.Fails != 0 {
			t.Errorf("the destination's record: %+v", d)
		}
	})
}

// TestReadAgainAfterRecovery checks that a reading of the queue that fails when
// a service works again does not cost the destinations their try.
func TestReadAgainAfterRecovery(t *testing.T) {
	withHooks(t, func(fx *fixture, h *hooked) {
		fx.down()
		fx.channels(5)
		fx.start(fx.worker("a"))
		fx.wait(20 * time.Minute)
		fx.told()
		failed := false
		fx.rec.answers(func(_ context.Context, _ Job, res Result) Result {
			h.hook(func(op, key string, _ []store.Record) error {
				if op == "list" && key == "queue/" && !failed {
					failed = true
					return errors.New("the store did not answer")
				}
				return nil
			})
			return res
		})
		fx.wait(lastProbe + readEvery)
		jobs := fx.jobs()
		if len(jobs) != 5 || slices.MaxFunc(jobs, func(a, b told) int { return a.at.Compare(b.at) }).at.Sub(jobs[0].at) > readEvery {
			t.Errorf("told %+v", fx.told())
		}
	})
}

// TestFreeTryAfterStoreFails has the store fail as a destination is to be tried
// because the service works again.
func TestFreeTryAfterStoreFails(t *testing.T) {
	withHooks(t, func(fx *fixture, h *hooked) {
		fx.down()
		fx.channels(5)
		fx.setDest("D04", func(d *records.Dest) { d.Fails, d.RetryAt = 8, time.Now().Add(time.Hour) })
		fx.start(fx.worker("a"))
		fx.wait(14 * second)
		fx.told()
		failed := false
		h.hook(func(op, key string, _ []store.Record) error {
			if op == "putting" && key == "dest/fake/D04" && !failed {
				failed = true
				return errors.New("the store did not answer")
			}
			return nil
		})
		fx.rec.answers(nil)
		fx.wait(5 * second)
		if got := fx.told(); len(got) != 4 || !failed {
			t.Errorf("told %q, want the other four", got)
		}
		fx.wait(readEvery)
		fx.want("once the store works", "1:merged")
	})
}

// TestFreeTryTaken has another copy take a destination as this one is about to try
// it because the service works again.
func TestFreeTryTaken(t *testing.T) {
	withHooks(t, func(fx *fixture, h *hooked) {
		fx.down()
		fx.channels(5)
		fx.setDest("D04", func(d *records.Dest) { d.Fails, d.RetryAt = 8, time.Now().Add(time.Hour) })
		fx.start(fx.worker("a"))
		fx.wait(14 * second)
		fx.told()
		taken := false
		h.hook(func(op, key string, _ []store.Record) error {
			if op != "putting" || key != "dest/fake/D04" || taken {
				return nil
			}
			taken = true
			d := fx.dest("D04")
			d.Holder, d.Until = "another copy", time.Now().Add(5*second)
			_, err := records.New(h.Store).SaveDest(context.Background(), d, time.Now().Add(destLife))
			return err
		})
		fx.rec.answers(nil)
		fx.wait(10 * time.Minute)
		if got := fx.told(); len(got) != 4 || !taken {
			t.Errorf("told %q, want the other four", got)
		}
	})
}

// TestHeldReadFails has the store fail to say whether webhooks are still to come.
func TestHeldReadFails(t *testing.T) {
	withHooks(t, func(fx *fixture, h *hooked) {
		fx.subscribe(fake)
		fx.pr(1, nil)
		fx.queue(fx.forSarah(1, run(1), time.Hour))
		h.hook(func(op, key string, _ []store.Record) error {
			if op == "list" && key == "retries/" {
				return errors.New("the store did not answer")
			}
			return nil
		})
		fx.start(fx.worker("a"))
		fx.wait(5 * time.Minute)
		fx.want("while it is not known whether more is to come")
		h.hook(nil)
		fx.wait(readEvery)
		fx.want("once it is", "1:run/1")
	})
}

// TestGiveUpFails has the store fail as a lease is given up. The copy that has it
// goes on with the destination all the same.
func TestGiveUpFails(t *testing.T) {
	withHooks(t, func(fx *fixture, h *hooked) {
		fx.subscribe(fake)
		fx.pr(1, nil)
		fx.queue(fx.forSarah(1, run(1)))
		h.hook(func(op, key string, _ []store.Record) error {
			// The lease was taken with the first write of the record.
			if op == "putting" && strings.HasPrefix(key, "dest/") {
				return errors.New("the store did not answer")
			}
			return nil
		})
		fx.start(fx.worker("a"))
		synctest.Wait()
		h.hook(nil)
		if d := fx.dest(dm); d.Holder == "" {
			t.Fatalf("the lease was given up: %+v", d)
		}
		fx.queue(fx.forSarah(1, run(2)))
		fx.wait(readEvery)
		fx.want("while its own lease stands", "1:run/1", "1:run/2")
	})
}
