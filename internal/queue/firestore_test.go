// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

// openFirestore opens an empty database of the Firestore emulator, for use in a
// synctest bubble. The test is skipped without the emulator.
func openFirestore(t *testing.T) *outside {
	t.Helper()
	if os.Getenv(store.EmulatorVariable) == "" {
		t.Skip(store.EmulatorVariable + " is not set")
	}
	s, err := store.Open(context.Background(), fmt.Sprintf("firestore://queue-%d", time.Now().UnixNano()), store.Options{})
	must(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return newOutside(t, s)
}

func newOutside(t *testing.T, s store.Store) *outside {
	o := &outside{s: s, calls: make(chan func()), read: map[string]int{}}
	// A connection that is kept open would hold up a bubble's clock for good, so
	// every call is made by a goroutine outside it. The clock stands still while a
	// call is under way.
	for range 16 {
		go func() {
			for call := range o.calls {
				call()
			}
		}()
	}
	t.Cleanup(func() { close(o.calls) })
	return o
}

// outside is a store whose calls are made outside the synctest bubble of its
// caller. It counts the records that a call reads, as Firestore does.
type outside struct {
	s     store.Store
	calls chan func()

	mu   sync.Mutex
	read map[string]int
}

// call makes a call outside, and waits for it. Nothing that was made in the
// bubble may be waited for outside, so f must not use a context of the caller's.
func (o *outside) call(f func(ctx context.Context)) {
	var finished sync.Mutex
	finished.Lock()
	o.calls <- func() {
		defer finished.Unlock()
		f(context.Background())
	}
	finished.Lock()
}

// count counts the records that a call read. Firestore counts one for a query
// that finds nothing.
func (o *outside) count(what string, n int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.read[what] += max(n, 1)
}

// reads gives the records read since the last call: by readings of the queue,
// by listings of one destination's entries, and by everything else.
func (o *outside) reads() (readings, listings, others int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for what, n := range o.read {
		switch {
		case what == "list queue/":
			readings += n
		case strings.HasPrefix(what, "list queue/"):
			listings += n
		default:
			others += n
		}
	}
	o.read = map[string]int{}
	return readings, listings, others
}

func (o *outside) Get(_ context.Context, key string) (r store.Record, err error) {
	o.call(func(ctx context.Context) { r, err = o.s.Get(ctx, key) })
	o.count("get "+key, 1)
	return r, err
}

func (o *outside) Put(_ context.Context, r store.Record) (v store.Version, err error) {
	o.call(func(ctx context.Context) { v, err = o.s.Put(ctx, r) })
	return v, err
}

func (o *outside) Create(_ context.Context, r store.Record) (v store.Version, err error) {
	o.call(func(ctx context.Context) { v, err = o.s.Create(ctx, r) })
	return v, err
}

func (o *outside) Delete(_ context.Context, key string) (err error) {
	o.call(func(ctx context.Context) { err = o.s.Delete(ctx, key) })
	return err
}

func (o *outside) List(_ context.Context, prefix string) (recs []store.Record, err error) {
	o.call(func(ctx context.Context) { recs, err = o.s.List(ctx, prefix) })
	o.count("list "+prefix, len(recs))
	return recs, err
}

func (o *outside) Close() error { return nil }

func TestFirestoreQueue(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			o := openFirestore(t)
			t.Parallel()
			scenario(t, o, sc.run)
		})
	}
}

// TestFirestoreReads counts the records that the queue reads.
func TestFirestoreReads(t *testing.T) {
	t.Run("an empty queue for a day", func(t *testing.T) {
		o := openFirestore(t)
		scenario(t, o, func(fx *fixture) {
			fx.start(fx.worker("a"))
			fx.wait(24 * time.Hour)
			readings, listings, others := o.reads()
			fx.t.Logf("%d records read by readings, %d by listings, %d others", readings, listings, others)
			if readings != 24*60*4+1 || listings != 0 || others != 0 {
				fx.t.Error("want one for each reading and no others")
			}
		})
	})
	// fill queues entries for one destination about as many pull requests.
	fill := func(fx *fixture, entries int) {
		fx.subscribe(fake)
		for n := range entries {
			fx.pr(n+1, nil)
			fx.queue(fx.forSarah(n+1, run(1)))
		}
	}
	t.Run("a long destination, one message for each entry", func(t *testing.T) {
		const entries = 1000
		o := openFirestore(t)
		scenario(t, o, func(fx *fixture) {
			fill(fx, entries)
			o.reads()
			fx.start(fx.worker("a"))
			fx.wait(entries * between)
			fx.left(0)
			if n := len(fx.jobs()); n != entries {
				fx.t.Errorf("%d messages", n)
			}
			readings, listings, others := o.reads()
			fx.t.Logf("%d entries: %d records read by readings, %d by listings, %d others", entries, readings, listings, others)
			// The last is the listing of left.
			if listings > entries+2 {
				fx.t.Errorf("%d records read by listings, want each entry once", listings)
			}
		})
	})
	t.Run("a long destination after an outage", func(t *testing.T) {
		const entries = 200
		o := openFirestore(t)
		scenario(t, o, func(fx *fixture) {
			up := fx.down()
			fill(fx, entries)
			o.reads()
			fx.start(fx.worker("a"))
			fx.wait(2 * time.Hour)
			readings, listings, others := o.reads()
			fx.t.Logf("%d entries while the service is down for 2 hours: %d records read by readings, %d by listings, %d others", entries, readings, listings, others)
			tries := len(fx.told())
			if listings != tries*entries {
				fx.t.Errorf("%d records read by listings for %d tries", listings, tries)
			}
			up()
			fx.wait(20 * time.Minute)
			messages := len(fx.jobs())
			readings, listings, others = o.reads()
			fx.t.Logf("and told in %d messages after it: %d records read by readings, %d by listings, %d others", messages, readings, listings, others)
			fx.left(0)
			if want := (entries + runPRs - 1) / runPRs; messages != want {
				fx.t.Errorf("%d messages, want %d", messages, want)
			}
		})
	})
}
