package queue

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// scenarios are the tests of a worker, which run on every backend.
var scenarios = []struct {
	name string
	run  func(fx *fixture)
}{
	{"an entry is told once and recorded", testTold},
	{"an entry of this copy is told at once", testWake},
	{"entries go in order, a second apart", testOrder},
	{"another copy leaves a held destination alone", testLease},
}

func TestQueue(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			s, err := store.Open(context.Background(), "file:"+filepath.Join(t.TempDir(), "queue.db"), store.Options{})
			must(t, err)
			t.Cleanup(func() { _ = s.Close() })
			scenario(t, s, sc.run)
		})
	}
}

func testTold(fx *fixture) {
	n := fx.rule(nil)
	fx.pr(1, func(pr *records.PullRequest) {
		pr.Channels = []records.PRChannel{{Delivery: fake, Channel: channel, Rule: n, Matched: true}}
	})
	fx.start(fx.worker("a"))
	synctest.Wait()
	fx.queue(fx.forChannel(1, records.EventNeedsReview, records.PostKey, n))
	fx.wait(ReadEvery)
	fx.want("a first post", "1:post")
	fx.left(0)
	s := fx.shown(1, fake, channel)
	if !slices.Equal(s.Told, []string{"post"}) || s.State != records.PostOpen || s.Rule != n || s.Life != "life1" || s.Notes["post"] != "m1" {
		fx.t.Errorf("recorded %+v", s)
	}
	d := fx.dest(channel)
	if d.Holder != "" || !d.Until.IsZero() || d.Fails != 0 || !d.RetryAt.IsZero() || !d.After.Equal(time.Now().Add(between)) {
		fx.t.Errorf("the destination's record afterwards: %+v", d)
	}

	// The event occurs again with the same key.
	fx.queue(fx.forChannel(1, records.EventNeedsReview, records.PostKey, n))
	fx.wait(ReadEvery)
	fx.want("the same event again", "1:post!")
	fx.left(0)
}

func testWake(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	w := fx.worker("a")
	fx.start(w)
	fx.wait(time.Second)
	for i := range 3 {
		e := fx.forSarah(1, run(int64(i)))
		fx.queue(e)
		w.Wake([]records.Entry{e})
		fx.wait(between)
		fx.want("woken", "1:"+e.Key)
	}
	fx.left(0)
}

func testOrder(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.pr(2, nil)
	first, second, third := fx.forSarah(1, run(1)), fx.forSarah(2, run(2)), fx.forSarah(1, run(3))
	fx.queue(third, first, second)
	fx.start(fx.worker("a"))
	fx.wait(ReadEvery - time.Second)
	at := func(i int) time.Duration { return fx.rec.jobs[i].at.Sub(fx.rec.jobs[0].at) }
	if len(fx.rec.jobs) != 3 || at(1) != between || at(2) != 2*between {
		fx.t.Errorf("told %+v", fx.rec.jobs)
	}
	fx.want("three entries", "1:run/1", "2:run/2", "1:run/3")
}

func testLease(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.queue(fx.forSarah(1, run(1)))
	release := make(chan struct{})
	fx.rec.answer = func(_ context.Context, _ Job, res Result) Result { <-release; return res }
	fx.start(fx.worker("a"))
	synctest.Wait()
	fx.start(fx.worker("b"))
	fx.wait(50 * time.Second)
	if d := fx.dest(dm); d.Holder == "" || !d.Until.After(time.Now()) {
		fx.t.Errorf("the lease while a job is in hand: %+v", d)
	}
	close(release)
	fx.wait(time.Minute)
	fx.want("one entry and two copies", "1:run/1")
	fx.left(0)
}
