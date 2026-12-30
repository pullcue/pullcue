// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	{"the lease of a copy that has gone lapses", testLapsed},
	{"a long destination's lease is written again", testRenewed},
	{"a copy that has lost its lease sends nothing", testLostLease},
	{"an earlier entry written late goes at the next listing", testEarlier},
	{"a job is tried again with longer and longer waits", testRetries},
	{"a wait that the service asks for", testAskedToWait},
	{"a refused entry is dropped, and told if it occurs again", testRefused},
	{"a panic refuses the job", testPanic},
	{"an old entry is dropped", testExpired},
	{"late entries wait for more and go together", testLateRun},
	{"late entries wait for ten minutes at most", testHeldTenMinutes},
	{"late entries wait while PullCue is behind", testHeldWhileBehind},
	{"late entries wait while nobody can tell whether PullCue is behind", testBehindUnknown},
	{"entries that waited for the service go at once", testLateByWaiting},
	{"a run ends before an offer and before a 31st pull request", testRunEnds},
	{"a service in trouble is tried with one destination", testTrouble},
	{"refusals do not end trouble", testRefusalsInTrouble},
	{"a second delivery has failures of its own", testSecondDelivery},
	{"eight destinations at once", testAtOnce},
	{"a repository is removed and added again", testLifetimes},
	{"a shown record that a stopped copy left", testLeftShown},
	{"an edit without an answer leaves the state unknown", testUnknownState},
	{"checks that failed are told one by one", testChecks},
	{"a job in hand is finished when PullCue stops", testStop},
	{"a job in hand is cut off when PullCue stops", testCutOff},
	{"an owed entry keeps its times", testOwed},
	{"single tries in trouble are counted by themselves", testSingleTries},
	{"a single try ends after one refusal", testSingleRefusal},
	{"a single try ends after one success", testSingleSuccess},
	{"no second single try starts beside one", testOneSingleTry},
	{"every destination is tried when a service works again", testRecovery},
	{"the destination that was just tried has had its try", testRecoveryOnce},
	{"a destination that waits keeps its try", testRecoveryAfter},
	{"a destination is tried once when a service works again", testRecoveryFails},
	{"a late destination that is woken keeps its try", testRecoveryWoken},
	{"a destination that another copy tries has had its try", testRecoveryElsewhere},
	{"a destination whose try is in hand has had its try", testRecoveryInHand},
	{"a destination whose try failed has another while its delivery looks for the cause", testRecoveryDiagnosing},
	{"a single try goes to a destination that may be tried", testSingleTryMay},
	{"a failure after a success is the first in a row", testFailsAfterSuccess},
	{"entries that are dropped are counted once", testDroppedOnce},
	{"a refusal in a job that is tried again is not counted", testRefusedAgain},
	{"a panic leaves the state unknown", testPanicState},
	{"nothing is sent before a wait is over", testWaitIsKept},
	{"what a failed job changed is recorded", testAgainRecorded},
	{"a delivery that fails by itself does not blame its service", testDeliveryFails(false)},
	{"a delivery that fails by itself and says to try again", testDeliveryFails(true)},
	{"a try that did something counts as the first that failed", testProgress},
	{"an empty queue forgets the tries that failed", testExpiredForgets},
	{"a damaged entry stops nothing else", testDamagedEntry},
	{"a damaged destination's record is written over", testDamagedDest},
	{"a damaged record about a pull request refuses its entries", testDamagedPR},
	{"on-time entries behind a late one are not late", testLateNothingToTell},
	{"on-time entries between late ones", testOnTimeBetweenLate},
	{"a late entry waits for a reading of the queue", testLateNeedsReading},
	{"the oldest destinations go first", testOldestFirst},
	{"a repository is removed while a post is made", testRemovedMeanwhile},
	{"a destination's record expires", testDestExpires},
	{"a delivery that fails to name a destination", testDestinationPanics},
	{"a stop leaves the destinations that wait", testStopWaiting},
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
	fx.wait(readEvery)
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
	fx.wait(readEvery)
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
	fx.wait(readEvery - time.Second)
	at := func(i int) time.Duration { return fx.jobs()[i].at.Sub(fx.jobs()[0].at) }
	if len(fx.jobs()) != 3 || at(1) != between || at(2) != 2*between {
		fx.t.Errorf("told %+v", fx.jobs())
	}
	fx.want("three entries", "1:run/1", "2:run/2", "1:run/3")
}

func testLease(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.queue(fx.forSarah(1, run(1)))
	release := make(chan struct{})
	fx.rec.answers(func(_ context.Context, _ Job, res Result) Result { <-release; return res })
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

func testLapsed(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.queue(fx.forSarah(1, run(1)))
	d := fx.dest(dm)
	d.Holder, d.Until = "a copy that has gone", time.Now().Add(leaseLife)
	_, err := fx.db.SaveDest(context.Background(), d, time.Now().Add(destLife))
	must(fx.t, err)
	fx.start(fx.worker("a"))
	fx.wait(leaseLife - time.Second)
	fx.want("while the lease stands")
	fx.wait(readEvery)
	fx.want("once it has lapsed", "1:run/1")
}

func testRenewed(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	for i := range 6 {
		fx.queue(fx.forSarah(1, run(int64(i))))
	}
	least := leaseLife
	fx.rec.answers(func(_ context.Context, _ Job, res Result) Result {
		d := fx.dest(dm)
		least = min(least, time.Until(d.Until))
		time.Sleep(50 * time.Second)
		return res
	})
	fx.start(fx.worker("a"))
	fx.start(fx.worker("b"))
	fx.wait(10 * time.Minute)
	if got := fx.told(); len(got) != 6 {
		fx.t.Errorf("told %q", got)
	}
	if least < leaseLeft {
		fx.t.Errorf("a job began with %s of its lease left", least)
	}
}

func testLostLease(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.queue(fx.forSarah(1, run(1)), fx.forSarah(1, run(2)))
	fx.rec.answers(func(ctx context.Context, job Job, res Result) Result {
		if job.Items[0].Entry.Run == 1 {
			// The copy is held up for so long that another takes the destination.
			time.Sleep(5 * time.Minute)
			d := fx.dest(dm)
			d.Holder, d.Until = "another", time.Now().Add(time.Hour)
			_, err := fx.db.SaveDest(context.Background(), d, time.Now().Add(destLife))
			must(fx.t, err)
		}
		return res
	})
	fx.start(fx.worker("a"))
	fx.wait(30 * time.Minute)
	fx.want("a lost lease", "1:run/1")
	if d := fx.dest(dm); d.Holder != "another" {
		fx.t.Errorf("the lease went to %q", d.Holder)
	}
}

func testEarlier(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.pr(2, nil)
	early := fx.forSarah(1, run(1))
	fx.queue(fx.forSarah(2, run(2)), fx.forSarah(2, run(3)))
	fx.rec.answers(func(_ context.Context, job Job, res Result) Result {
		if job.Items[0].Entry.Run == 2 {
			fx.queue(early)
		}
		return res
	})
	fx.start(fx.worker("a"))
	fx.start(fx.worker("b"))
	fx.wait(readEvery - time.Second)
	fx.want("an earlier entry", "2:run/2", "2:run/3", "1:run/1")
}

// down makes the service take nothing until up is called, and then everything.
func (fx *fixture) down() (up func()) {
	fx.rec.answers(func(_ context.Context, job Job, _ Result) Result { return failAll(job, "HTTP 503") })
	return func() { fx.rec.answers(nil) }
}

func testRetries(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	up := fx.down()
	fx.queue(fx.forSarah(1, run(1)))
	fx.start(fx.worker("a"))
	begin := time.Now()
	// The try after each wait is made at the next reading of the queue.
	fx.wait(3 * time.Hour)
	d := fx.dest(dm)
	var at []time.Duration
	for _, j := range fx.jobs() {
		at = append(at, j.at.Sub(begin))
	}
	want := []time.Duration{0, 15 * time.Second, 45 * time.Second, 90 * time.Second, 3 * time.Minute, 5*time.Minute + 45*time.Second, 11*time.Minute + 15*time.Second, 22 * time.Minute}
	for next := want[len(want)-1] + 15*time.Minute; next <= 3*time.Hour; next += 15 * time.Minute {
		want = append(want, next)
	}
	if !slices.Equal(at, want) {
		fx.t.Errorf("tried at %v, want %v", at, want)
	}
	if d.Fails != len(want) || !d.RetryAt.Equal(begin.Add(want[len(want)-1]+15*time.Minute)) || d.Holder != "" {
		fx.t.Errorf("the destination's record: %+v", d)
	}
	fx.told()
	up()
	fx.wait(15 * time.Minute)
	fx.want("once it takes messages", "1:run/1")
	if d := fx.dest(dm); d.Fails != 0 || !d.RetryAt.IsZero() {
		fx.t.Errorf("the destination's record afterwards: %+v", d)
	}
	fx.left(0)
}

func testAskedToWait(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.queue(fx.forSarah(1, run(1)))
	tries := 0
	fx.rec.answers(func(_ context.Context, job Job, res Result) Result {
		if tries++; tries <= 5 {
			res = failAll(job, "rate_limited")
			res.Wait = 7 * time.Second
		}
		return res
	})
	w := fx.worker("a")
	fx.start(w)
	synctest.Wait()
	if d := fx.dest(dm); !d.After.Equal(time.Now().Add(7*time.Second)) || d.Fails != 0 || !d.RetryAt.IsZero() {
		fx.t.Errorf("the destination's record: %+v", d)
	}
	begin := time.Now()
	fx.wait(5 * readEvery)
	// Each wait ends before the next reading of the queue, and none is longer
	// than the last, as it would be after a failure.
	if n := len(fx.jobs()); n != 6 || fx.jobs()[5].at.Sub(begin) != 5*readEvery {
		for _, j := range fx.jobs() {
			fx.t.Errorf("tried after %s", j.at.Sub(begin))
		}
	}
	if h := w.Snapshot().Services[0]; !h.Failing.IsZero() {
		fx.t.Errorf("a wait counts as a failure: %+v", h)
	}
}

func testRefused(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.rec.answers(func(_ context.Context, job Job, _ Result) Result { return refuseAll(job, "channel_not_found") })
	fx.queue(fx.forSarah(1, run(1)))
	w := fx.worker("a")
	fx.start(w)
	fx.wait(readEvery)
	fx.want("refused", "1:run/1")
	fx.left(0)
	if s := fx.shown(1, fake, dm); s.Stored() {
		fx.t.Errorf("a refusal was recorded: %+v", s)
	}
	if h := w.Snapshot().Services[0]; h.Refused != 1 || !h.Failing.IsZero() {
		fx.t.Errorf("the service is %+v", h)
	}
	fx.rec.answers(nil)
	fx.queue(fx.forSarah(1, run(1)))
	fx.wait(readEvery)
	fx.want("it occurs again", "1:run/1")
	fx.queue(fx.forSarah(1, run(1)))
	fx.wait(readEvery)
	fx.want("and again")
	fx.left(0)
}

func testPanic(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.queue(fx.forSarah(1, run(1)), fx.forSarah(1, run(2)))
	fx.rec.answers(func(_ context.Context, job Job, res Result) Result {
		if job.Items[0].Entry.Run == 1 {
			panic("no message can be built")
		}
		return res
	})
	fx.start(fx.worker("a"))
	fx.wait(readEvery)
	fx.want("a panic", "1:run/1", "1:run/2")
	fx.left(0)
	if s := fx.shown(1, fake, dm); !slices.Equal(s.Told, []string{"run/2"}) {
		fx.t.Errorf("recorded %+v", s)
	}
}

func testExpired(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	up := fx.down()
	fx.queue(fx.forSarah(1, run(1)))
	w := fx.worker("a")
	fx.start(w)
	fx.wait(12 * time.Hour)
	fx.queue(fx.forSarah(1, run(2)))
	fx.wait(11*time.Hour + 59*time.Minute)
	fx.left(2)
	fx.wait(20 * time.Minute)
	fx.left(1)
	if h := w.Snapshot().Services[0]; h.Expired != 1 {
		fx.t.Errorf("the service is %+v", h)
	}
	fx.told()
	up()
	fx.wait(16 * time.Minute)
	fx.want("what had not expired", "1:run/2")
}

func testLateRun(fx *fixture) {
	n := fx.rule(nil)
	for i := 1; i <= 4; i++ {
		fx.pr(i, func(pr *records.PullRequest) {
			pr.State = records.PRMerged
		})
	}
	w := fx.worker("a")
	fx.start(w)
	fx.wait(time.Second)
	merged := func(pr int, age time.Duration) {
		e := fx.forChannel(pr, records.EventMerged, records.MergedKey, n, age)
		fx.queue(e)
		w.Wake([]records.Entry{e})
	}
	merged(1, time.Hour)
	fx.wait(time.Minute)
	merged(2, time.Hour)
	merged(3, 0)
	begin := time.Now()
	fx.wait(time.Minute)
	fx.want("while late entries arrive")
	if s := w.Snapshot(); s.Entries != 3 || s.Destinations != 1 || s.Held != 2 || !s.HeldUntil.Equal(begin.Add(9*time.Minute)) || !s.Oldest.Equal(begin.Add(-time.Minute)) {
		fx.t.Errorf("the queue is %+v", s)
	}
	fx.wait(time.Minute + readEvery)
	if len(fx.jobs()) != 2 || !fx.jobs()[0].job.Late || fx.jobs()[0].at.Sub(begin) < quiet || fx.jobs()[1].job.Late {
		fx.t.Errorf("told %+v", fx.jobs())
	}
	fx.want("a run, and then what came on time", "1:merged 2:merged", "3:merged")
	fx.left(0)
	for i := 1; i <= 3; i++ {
		if s := fx.shown(i, fake, channel); !s.HasTold("merged") {
			fx.t.Errorf("recorded for %d: %+v", i, s)
		}
	}
	fx.wait(readEvery)
	if s := w.Snapshot(); s.Entries != 0 || s.Held != 0 || !s.Oldest.IsZero() {
		fx.t.Errorf("the queue is %+v", s)
	}
}

func testHeldTenMinutes(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.start(fx.worker("a"))
	begin := time.Now()
	for i := range 15 {
		fx.queue(fx.forSarah(1, run(int64(i)), time.Hour))
		fx.wait(time.Minute)
	}
	if len(fx.jobs()) != 1 || fx.jobs()[0].at.Sub(begin) != holdFor || len(fx.jobs()[0].job.Items) < 10 {
		fx.t.Errorf("told %+v", fx.jobs())
	}
	fx.wait(2 * time.Minute)
	if len(fx.jobs()) != 2 {
		fx.t.Errorf("told %+v", fx.jobs())
	}
	fx.left(0)
}

func testHeldWhileBehind(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	begin := time.Now()
	var mu sync.Mutex
	// A round finishes after 6 minutes, and PullCue then knows of all that happened before.
	round := begin.Add(6 * time.Minute)
	var asked []time.Time
	fx.behind = func(before time.Time) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, before)
		return time.Now().Before(round), nil
	}
	fx.queue(fx.forSarah(1, run(1), time.Hour), fx.forChannel(1, records.EventMerged, records.MergedKey, 1, time.Hour))
	fx.start(fx.worker("a"))
	fx.wait(5 * time.Minute)
	fx.want("while PullCue is behind")
	// It is asked once in each reading of the queue, however many destinations wait.
	mu.Lock()
	if want := int((5*time.Minute-quiet)/readEvery) + 1; len(asked) != want || !asked[0].Equal(begin.Add(quiet-lateAfter)) {
		fx.t.Errorf("asked %d times, first about %v; want %d and %v", len(asked), asked[0], want, begin.Add(quiet-lateAfter))
	}
	mu.Unlock()
	fx.wait(time.Minute + readEvery)
	// The channel has no post that shows the merge, and is told nothing.
	fx.want("once the round has finished", "1:run/1")

	mu.Lock()
	round = begin.Add(time.Hour)
	mu.Unlock()
	fx.queue(fx.forSarah(1, run(2), time.Hour), fx.forSarah(1, run(3)))
	fx.wait(holdFor - readEvery)
	fx.want("while the next round takes long")
	fx.wait(2 * readEvery)
	fx.want("after ten minutes", "1:run/2", "1:run/3")
}

func testBehindUnknown(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	var works atomic.Bool
	fx.behind = func(time.Time) (bool, error) {
		if works.Load() {
			return false, nil
		}
		return false, errors.New("the store did not answer")
	}
	fx.queue(fx.forSarah(1, run(1), time.Hour))
	fx.start(fx.worker("a"))
	fx.wait(5 * time.Minute)
	fx.want("while it is not known whether more is to come")
	works.Store(true)
	fx.wait(readEvery)
	fx.want("once it is", "1:run/1")
}

func testLateByWaiting(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.queue(fx.forSarah(1, run(1)), fx.forSarah(1, run(2)))
	fx.wait(2 * time.Hour)
	fx.start(fx.worker("a"))
	synctest.Wait()
	fx.want("entries that waited", "1:run/1 1:run/2")
}

func testRunEnds(fx *fixture) {
	ctx := context.Background()
	fx.subscribe(fake)
	for i := 1; i <= 32; i++ {
		fx.pr(i, nil)
	}
	const other records.RepositoryID = 200
	offered := fx.forSarah(1, records.Entry{Event: records.EventOffer})
	offered.PR.Repository = other
	_, err := fx.db.SavePR(ctx, records.PullRequest{Ref: offered.PR, State: records.PROpen, AuthorID: sarah, Life: "life1"})
	must(fx.t, err)
	_, err = fx.db.CreatePersonRepo(ctx, records.PersonRepo{Person: sarah, Repository: other, State: records.RepoOffered})
	must(fx.t, err)
	fx.queue(offered)
	for i := 1; i <= 32; i++ {
		fx.queue(fx.forSarah(i, run(1)))
	}
	fx.queue(fx.forSarah(1, run(2)))
	fx.wait(time.Hour)
	fx.start(fx.worker("a"))
	fx.wait(readEvery - time.Second)
	var jobs []string
	for _, j := range fx.jobs() {
		jobs = append(jobs, fmt.Sprint(len(j.job.Items), " ", j.job.Late))
	}
	if want := []string{"1 false", "30 true", "3 true"}; !slices.Equal(jobs, want) {
		fx.t.Errorf("told jobs of %q, want %q", jobs, want)
	}
	fx.left(0)
}

// channels queues one entry for each of n channels, and gives their names.
func (fx *fixture) channels(n int) []string {
	r := fx.rule(nil)
	fx.pr(1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	var names []string
	for i := range n {
		to := fmt.Sprintf("D%02d", i)
		names = append(names, to)
		fx.queue(fx.place(records.Entry{Event: records.EventMerged, Key: records.MergedKey, Rule: r}, fake, to, 1))
	}
	return names
}

func testTrouble(fx *fixture) {
	up := fx.down()
	fx.channels(20)
	w := fx.worker("a")
	fx.start(w)
	begin := time.Now()
	synctest.Wait()
	// Those that were begun before the third failed go on.
	if n := len(fx.jobs()); n < troubledAfter || n > atOnce {
		fx.t.Errorf("%d destinations tried at first", n)
	}
	fx.wait(20 * time.Minute)
	jobs := fx.jobs()
	var gaps []time.Duration
	tried := map[string]bool{}
	for i, j := range jobs {
		tried[j.job.Destination] = true
		if i > 0 && j.at.After(begin) {
			gaps = append(gaps, j.at.Sub(jobs[i-1].at))
		}
	}
	// A try is made at the first reading of the queue after its wait.
	if want := []time.Duration{15 * second, 30 * second, 45 * second, 90 * second, lastProbe, lastProbe}; !slices.Equal(gaps[:len(want)], want) {
		fx.t.Errorf("waited %v between the tries, want %v", gaps, want)
	}
	if len(tried) < 14 {
		fx.t.Errorf("tried only %d destinations, and the others wait longest", len(tried))
	}
	s := w.Snapshot().Services[0]
	if !s.Failing.Equal(begin) || s.Answer != "HTTP 503" || s.Diagnosis != "it is down" {
		fx.t.Errorf("the service is %+v", s)
	}
	asked := fx.rec.asked()
	for i, at := range asked {
		if i > 0 && at.Sub(asked[i-1]) < diagnoseEvery {
			fx.t.Errorf("asked what is wrong at %v", asked)
		}
	}
	fx.told()

	up()
	fx.wait(lastProbe)
	if n := len(fx.told()); n != 20 {
		fx.t.Errorf("%d destinations told once the service works, want 20", n)
	}
	fx.left(0)
	if s := w.Snapshot().Services[0]; !s.Failing.IsZero() || s.Answer != "" || s.Diagnosis != "" {
		fx.t.Errorf("the service is %+v", s)
	}
}

func testRefusalsInTrouble(fx *fixture) {
	fx.down()
	fx.channels(20)
	fx.start(fx.worker("a"))
	fx.wait(5 * time.Minute)
	fx.told()
	fx.left(20)
	fx.rec.answers(func(_ context.Context, job Job, _ Result) Result { return refuseAll(job, "internal_error") })
	fx.wait(10 * time.Minute)
	if n := len(fx.told()); n < 3 || n > 7 {
		fx.t.Errorf("%d destinations tried in ten minutes, want one every two minutes", n)
	}
}

func testSecondDelivery(fx *fixture) {
	const second records.DeliveryName = "second"
	other := newRecorder(fx.db, second)
	other.reach[sarah] = "sarah@example.com"
	fx.subscribe(fake, second)
	fx.changeRepo(func(r *records.PersonRepo) { r.Silenced = []records.DeliveryName{second} })
	fx.pr(1, nil)
	up := fx.down()
	both := func(n int64) {
		e := run(n)
		e.Account = sarah
		fx.queue(fx.forSarah(1, run(n)), fx.place(e, second, "sarah@example.com", 1))
	}
	both(1)
	w := fx.worker("a", other)
	fx.start(w)
	fx.wait(5 * time.Minute)
	if got := other.take(); len(got) != 0 {
		fx.t.Errorf("told %q while the repository is silenced there", got)
	}
	fx.changeRepo(func(r *records.PersonRepo) { r.Silenced = nil })
	both(2)
	fx.wait(readEvery)
	if got := other.take(); !slices.Equal(got, []string{"1:run/2"}) {
		fx.t.Errorf("told %q while the first delivery's service is down", got)
	}
	s := w.Snapshot().Services
	if len(s) != 2 || s[0].Delivery != fake || s[0].Failing.IsZero() || s[1].Delivery != second || !s[1].Failing.IsZero() {
		fx.t.Errorf("the services are %+v", s)
	}
	fx.left(2)
	fx.told()
	up()
	fx.wait(10 * time.Minute)
	fx.want("once it works", "1:run/1", "1:run/2")
	if a, b := fx.shown(1, fake, dm), fx.shown(1, second, "sarah@example.com"); len(a.Told) != 2 || !slices.Equal(b.Told, []string{"run/2"}) {
		fx.t.Errorf("recorded %+v and %+v", a, b)
	}
}

func testAtOnce(fx *fixture) {
	fx.channels(20)
	var mu sync.Mutex
	now, most := 0, 0
	fx.rec.answers(func(_ context.Context, _ Job, res Result) Result {
		mu.Lock()
		now++
		most = max(most, now)
		mu.Unlock()
		time.Sleep(2 * time.Second)
		mu.Lock()
		now--
		mu.Unlock()
		return res
	})
	fx.start(fx.worker("a"))
	fx.wait(readEvery - time.Second)
	if n := len(fx.told()); n != 20 || most != atOnce {
		fx.t.Errorf("%d told, %d at once", n, most)
	}
	fx.left(0)
}

// testLifetimes removes the repository while a worker is held up in a job, with
// an offer waiting behind it, and adds it again.
func testLifetimes(fx *fixture) {
	ctx := context.Background()
	n := fx.rule(nil)
	fx.pr(1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	_, err := fx.db.CreatePersonRepo(ctx, records.PersonRepo{Person: sarah, Repository: repo, State: records.RepoOffered})
	must(fx.t, err)
	fx.queue(
		fx.forChannel(1, records.EventMerged, records.MergedKey, n),
		fx.forChannel(1, records.EventMerged, "merged/second", n),
	)
	release := make(chan struct{})
	fx.rec.answers(func(_ context.Context, _ Job, res Result) Result { <-release; return res })
	fx.start(fx.worker("a"))
	synctest.Wait()
	fx.want("before", "1:merged")
	fx.queue(fx.forSarah(1, records.Entry{Event: records.EventOffer}))

	must(fx.t, fx.db.DeleteRepository(ctx, inst, repo))
	fx.pr(1, func(pr *records.PullRequest) { pr.State, pr.Life = records.PRMerged, "life2" })
	_, err = fx.db.CreatePersonRepo(ctx, records.PersonRepo{Person: sarah, Repository: repo, State: records.RepoOffered})
	if err != nil && !errors.Is(err, records.ErrConflict) {
		fx.t.Fatal(err)
	}
	close(release)
	fx.wait(time.Minute)
	fx.want("entries of the record that has gone")
	fx.left(0)
	if s := fx.shown(1, fake, channel); s.Stored() {
		fx.t.Errorf("a shown record was left: %+v", s)
	}

	e := fx.forChannel(1, records.EventMerged, records.MergedKey, n)
	e.Life = "life2"
	fx.queue(e)
	fx.wait(readEvery)
	fx.want("the new record's entry", "1:merged")
}

func testLeftShown(fx *fixture) {
	n := fx.rule(nil)
	left := records.Shown{PR: ref(1), Delivery: fake, Destination: channel, Life: "life1", Told: []string{"merged"}, State: records.PostMerged}
	_, err := fx.db.SaveShown(context.Background(), left)
	must(fx.t, err)
	fx.queue(fx.forChannel(1, records.EventMerged, records.MergedKey, n))
	fx.start(fx.worker("a"))
	fx.wait(readEvery)
	fx.want("no record")
	fx.left(0)
	if s := fx.shown(1, fake, channel); s.Stored() {
		fx.t.Errorf("a shown record was left: %+v", s)
	}
	// One of an earlier record counts as empty, and is written over.
	_, err = fx.db.SaveShown(context.Background(), left)
	must(fx.t, err)
	fx.pr(1, func(pr *records.PullRequest) { pr.State, pr.Life = records.PRMerged, "life2" })
	e := fx.forChannel(1, records.EventMerged, records.MergedKey, n)
	e.Life = "life2"
	fx.queue(e)
	fx.wait(readEvery)
	if len(fx.jobs()) != 1 || fx.jobs()[0].job.Items[0].Shows != "" {
		fx.t.Errorf("told %+v", fx.jobs())
	}
	fx.want("a new record", "1:merged")
	if s := fx.shown(1, fake, channel); s.Life != "life2" || !slices.Equal(s.Told, []string{"merged"}) {
		fx.t.Errorf("recorded %+v", s)
	}
}

func testUnknownState(fx *fixture) {
	n := fx.rule(nil)
	pr := fx.pr(1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	shown, err := fx.db.SaveShown(context.Background(), records.Shown{PR: ref(1), Delivery: fake, Destination: channel, Life: pr.Life, Rule: n,
		Told: []string{records.PostKey}, State: records.PostOpen, Notes: map[string]string{"post": "m0"}})
	must(fx.t, err)
	var stored, shows []records.PostState
	lost := true
	fx.rec.answers(func(_ context.Context, job Job, res Result) Result {
		stored = append(stored, fx.shown(1, fake, channel).State)
		shows = append(shows, job.Items[0].Shows)
		if lost {
			lost = false
			res = failAll(job, "no answer")
			res.Items[0].State = records.PostUnknown
		}
		return res
	})
	fx.queue(fx.forChannel(1, records.EventMerged, records.MergedKey, n))
	fx.start(fx.worker("a"))
	synctest.Wait()
	if s := fx.shown(1, fake, channel); s.State != records.PostUnknown || s.HasTold("merged") || s.Notes["post"] != "m0" {
		fx.t.Errorf("recorded %+v after an edit without an answer", s)
	}
	fx.wait(readEvery)
	unknown := records.PostUnknown
	if !slices.Equal(stored, []records.PostState{unknown, unknown}) || !slices.Equal(shows, []records.PostState{records.PostOpen, unknown}) {
		fx.t.Errorf("stored %q during the edits, and the post showed %q", stored, shows)
	}
	s := fx.shown(1, fake, channel)
	if s.State != records.PostMerged || !slices.Equal(s.Told, []string{"post", "merged"}) || s.Rule != shown.Rule {
		fx.t.Errorf("recorded %+v", s)
	}
}

func testChecks(fx *fixture) {
	fx.subscribe(fake)
	failed := func(head string, names ...string) {
		fx.pr(1, func(pr *records.PullRequest) {
			pr.HeadSHA, pr.Checks = head, records.HeadChecks{Head: head}
			for _, n := range names {
				pr.Checks.Failed = append(pr.Checks.Failed, records.FailedCheck{Name: n, Result: "FAILURE", URL: "https://ci/" + n})
			}
		})
		fx.queue(fx.forSarah(1, records.Entry{Event: records.EventChecksFailed, Head: head}))
	}
	// listed gives the checks of the only job, with a star for one that passed.
	listed := func(what string, want ...string) {
		fx.t.Helper()
		fx.wait(readEvery)
		var got []string
		for _, j := range fx.jobs() {
			for _, c := range j.job.Items[0].Checks {
				if c.URL == "" {
					c.Name += "*"
				}
				got = append(got, c.Name)
			}
		}
		fx.told()
		if !slices.Equal(got, want) {
			fx.t.Errorf("%s: listed %q, want %q", what, got, want)
		}
	}
	fx.start(fx.worker("a"))
	failed("aaa", "lint")
	listed("the first", "lint")
	failed("aaa", "lint")
	listed("the same once more")
	failed("aaa", "test/unit")
	listed("another, and the first has passed", "test/unit", "lint*")
	if s := fx.shown(1, fake, dm); !slices.Equal(s.Told, []string{"check/aaa/lint", "check/aaa/test/unit"}) {
		fx.t.Errorf("recorded %+v", s)
	}
	fx.queue(fx.forSarah(1, run(1)))
	fx.wait(readEvery)
	fx.told()
	failed("bbb", "lint")
	listed("on a new head commit", "lint")
	if s := fx.shown(1, fake, dm); !slices.Equal(s.Told, []string{"run/1", "check/bbb/lint"}) {
		fx.t.Errorf("recorded %+v", s)
	}
	failed("ccc")
	listed("none is failing any more")
	fx.left(0)
}

func testStop(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.queue(fx.forSarah(1, run(1)), fx.forSarah(1, run(2)))
	fx.rec.answers(func(ctx context.Context, _ Job, res Result) Result {
		time.Sleep(10 * time.Second)
		if ctx.Err() != nil {
			fx.t.Error("the job was cut off")
		}
		return res
	})
	stop := fx.start(fx.worker("a"))
	fx.wait(5 * time.Second)
	begin := time.Now()
	stop()
	if took := time.Since(begin); took != 5*time.Second {
		fx.t.Errorf("stopping took %s", took)
	}
	fx.want("a job in hand", "1:run/1")
	fx.left(1)
	if s, d := fx.shown(1, fake, dm), fx.dest(dm); !s.HasTold("run/1") || d.Holder != "" || d.Fails != 0 {
		fx.t.Errorf("recorded %+v and %+v", s, d)
	}
	fx.start(fx.worker("b"))
	fx.wait(time.Minute)
	fx.want("the next copy", "1:run/2")
}

func testCutOff(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.queue(fx.forSarah(1, run(1)))
	fx.rec.answers(func(ctx context.Context, job Job, _ Result) Result {
		<-ctx.Done()
		return failAll(job, "no answer")
	})
	stop := fx.start(fx.worker("a"))
	fx.wait(jobLimit)
	fx.want("a job that takes too long", "1:run/1")
	if d := fx.dest(dm); d.Fails != 1 || d.Holder != "" {
		fx.t.Errorf("recorded %+v", d)
	}
	fx.wait(readEvery)
	fx.want("the next try", "1:run/1")
	begin := time.Now()
	stop()
	if took := time.Since(begin); took != stopLimit {
		fx.t.Errorf("stopping took %s", took)
	}
	if d := fx.dest(dm); d.Fails != 2 || d.Holder != "" {
		fx.t.Errorf("recorded %+v", d)
	}
	fx.left(1)
}

// testOwed has an entry written from what a record owes, an hour after the pass
// that decided it was stopped.
func testOwed(fx *fixture) {
	ctx := context.Background()
	fx.subscribe(fake)
	e := fx.forSarah(1, run(1))
	offered := fx.forSarah(1, records.Entry{Event: records.EventOffer})
	offered.Account = 43
	fx.rec.reaches(43, dm)
	pr := fx.pr(1, func(pr *records.PullRequest) { pr.Owed = []records.Entry{e, offered} })
	fx.wait(time.Hour)
	pr, _, err := fx.db.PR(ctx, pr.Ref)
	must(fx.t, err)
	for range 2 {
		must(fx.t, HandOver(ctx, fx.db, pr))
	}
	got, _, err := fx.db.Entries(ctx)
	must(fx.t, err)
	if len(got) != 2 || !got[0].Queued.Equal(e.Queued) || !got[0].Happened.Equal(e.Happened) || !got[0].Saved.Equal(e.Saved) {
		fx.t.Errorf("in the queue: %+v", got)
	}
	r, found, err := fx.db.PersonRepo(ctx, 43, repo)
	must(fx.t, err)
	if !found || r.State != records.RepoOffered || r.Offer != "" || !r.ChangedAt.Equal(offered.Queued) {
		fx.t.Errorf("the offer is recorded as %+v", r)
	}
	// It is told as the late one that it is.
	fx.start(fx.worker("a"))
	fx.wait(time.Second)
	if len(fx.jobs()) == 0 || !fx.jobs()[0].job.Late {
		fx.t.Errorf("told %+v", fx.jobs())
	}
}

// failing is a store that fails to write what a destination was shown.
type failing struct {
	store.Store
	mu    sync.Mutex
	times int
}

func (f *failing) Create(ctx context.Context, r store.Record) (store.Version, error) {
	f.mu.Lock()
	fail := f.times > 0 && strings.HasPrefix(r.Key, "shown/")
	if fail {
		f.times--
	}
	f.mu.Unlock()
	if fail {
		return "", errors.New("the disk is full")
	}
	return f.Store.Create(ctx, r)
}

// TestStoreFails checks that a message whose result cannot be recorded is not
// sent again at every reading of the queue.
func TestStoreFails(t *testing.T) {
	scenario(t, &failing{Store: store.NewMemory(), times: 4}, func(fx *fixture) {
		fx.subscribe(fake)
		fx.pr(1, nil)
		fx.queue(fx.forSarah(1, run(1)))
		w := fx.worker("a")
		fx.start(w)
		begin := time.Now()
		fx.wait(time.Hour)
		var at []time.Duration
		for _, j := range fx.jobs() {
			at = append(at, j.at.Sub(begin))
		}
		if want := []time.Duration{0, 15 * time.Second, 45 * time.Second, 90 * time.Second, 3 * time.Minute}; !slices.Equal(at, want) {
			t.Errorf("sent after %v, want %v", at, want)
		}
		fx.left(0)
		if s := fx.shown(1, fake, dm); !s.HasTold("run/1") {
			t.Errorf("recorded %+v", s)
		}
		if h := w.Snapshot().Services[0]; !h.Failing.IsZero() {
			t.Errorf("the service is blamed: %+v", h)
		}
	})
}

// TestStoreFailsAfterRefusal checks that a refusal whose job has to be handed
// over again is counted once.
func TestStoreFailsAfterRefusal(t *testing.T) {
	scenario(t, &failing{Store: store.NewMemory(), times: 3}, func(fx *fixture) {
		fx.subscribe(fake)
		fx.pr(1, nil)
		fx.queue(fx.forSarah(1, run(1)), fx.forSarah(1, run(2)))
		fx.wait(time.Hour)
		fx.rec.answers(func(_ context.Context, _ Job, res Result) Result {
			res.Items[0].Outcome, res.Items[0].Why = Refused, "too long"
			return res
		})
		w := fx.worker("a")
		var counted []string
		w.Count = func(_ records.Entry, outcome string) { counted = append(counted, outcome) }
		fx.start(w)
		fx.wait(time.Hour)
		if n, h := len(fx.told()), w.Snapshot().Services[0]; n != 4 || h.Refused != 1 {
			t.Errorf("handed over %d times, and the service is %+v", n, h)
		}
		if want := []string{"refused", "told"}; !slices.Equal(counted, want) {
			t.Errorf("counted %q, want %q", counted, want)
		}
		fx.left(0)
	})
}

// testDeliveryFails has the delivery fail by itself, after it edited a post. The
// job is tried again, whether or not the result says so with again, what the post
// shows is kept, and the service is not blamed.
func testDeliveryFails(again bool) func(fx *fixture) {
	return func(fx *fixture) { deliveryFails(fx, again) }
}

func deliveryFails(fx *fixture, again bool) {
	n := fx.rule(nil)
	pr := fx.pr(1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	_, err := fx.db.SaveShown(context.Background(), records.Shown{PR: ref(1), Delivery: fake, Destination: channel, Life: pr.Life, Rule: n,
		Told: []string{records.PostKey}, State: records.PostOpen})
	must(fx.t, err)
	fx.queue(fx.forChannel(1, records.EventMerged, records.MergedKey, n))
	fx.rec.answers(func(_ context.Context, _ Job, res Result) Result {
		res.Again, res.Sent, res.Err = again, false, errors.New("the disk is full")
		// Only the first try edits the post.
		res.Reached = len(fx.jobs()) == 1
		return res
	})
	w := fx.worker("a")
	begin := time.Now()
	fx.start(w)
	fx.wait(5 * time.Second)
	if s := fx.shown(1, fake, channel); s.State != records.PostMerged || s.HasTold(records.MergedKey) {
		fx.t.Errorf("recorded %+v", s)
	}
	fx.wait(time.Minute)
	if at := fx.after(begin); !slices.Equal(at, []time.Duration{0, 15 * second, 45 * second}) {
		fx.t.Errorf("handed over after %v", at)
	}
	fx.left(1)
	if h := w.Snapshot().Services[0]; !h.Failing.IsZero() || len(fx.rec.asked()) > 0 {
		fx.t.Errorf("the service is blamed: %+v", h)
	}
	fx.rec.answers(nil)
	fx.wait(time.Minute)
	fx.left(0)
	if s := fx.shown(1, fake, channel); !s.HasTold(records.MergedKey) {
		fx.t.Errorf("recorded %+v", s)
	}
}

// testProgress has a job that gets something through at some tries, and is tried
// again all the same. Those tries begin the waits from the start.
func testProgress(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.queue(fx.forSarah(1, run(1)))
	fx.setDest(dm, func(d *records.Dest) { d.Fails = 8 })
	fx.rec.answers(func(_ context.Context, job Job, _ Result) Result {
		res := failAll(job, "no answer")
		n := len(fx.jobs())
		res.Reached = n != 2
		if n == 4 {
			res.Again, res.Err = false, errors.New("there was no time left")
		}
		if n == 5 {
			res.Wait = second
		}
		return res
	})
	fx.start(fx.worker("a"))
	var fails []int
	for n := range 5 {
		for i := 0; len(fx.jobs()) <= n; i++ {
			if i > 60 {
				fx.t.Fatalf("tried %d times, and not again within a minute", n)
			}
			fx.wait(second)
		}
		fails = append(fails, fx.dest(dm).Fails)
	}
	if want := []int{1, 2, 1, 1, 0}; !slices.Equal(fails, want) {
		fx.t.Errorf("counted %v tries that failed, want %v", fails, want)
	}
}

// TestProgressIsLost checks that a try whose result cannot be recorded counts as
// any other that failed, because the next has as much to do.
func TestProgressIsLost(t *testing.T) {
	scenario(t, &failing{Store: store.NewMemory(), times: 100}, func(fx *fixture) {
		fx.subscribe(fake)
		fx.pr(1, nil)
		fx.queue(fx.forSarah(1, run(1)))
		fx.rec.answers(func(_ context.Context, job Job, _ Result) Result {
			res := failAll(job, "no answer")
			res.Reached, res.Items[0].Notes = true, map[string]string{"edited": "yes"}
			return res
		})
		fx.start(fx.worker("a"))
		fx.wait(time.Hour)
		if n := len(fx.jobs()); n > 11 {
			t.Errorf("tried %d times in an hour", n)
		}
	})
}

// slow makes every job take a while, and then fail or not.
func slow(d time.Duration, then answer) answer {
	return func(ctx context.Context, job Job, res Result) Result {
		time.Sleep(d)
		if then != nil {
			return then(ctx, job, res)
		}
		return res
	}
}

func down(_ context.Context, job Job, _ Result) Result { return failAll(job, "HTTP 503") }

func refuse(_ context.Context, job Job, _ Result) Result { return refuseAll(job, "internal_error") }

// after gives when each job was handed over since begin.
func (fx *fixture) after(begin time.Time) []time.Duration {
	var out []time.Duration
	for _, j := range fx.jobs() {
		out = append(out, j.at.Sub(begin))
	}
	return out
}

const second = time.Second

// testSingleTries has as many destinations fail together as are worked at once.
// The first try of one alone is made after 10 seconds all the same.
func testSingleTries(fx *fixture) {
	fx.rec.answers(slow(second, down))
	fx.channels(20)
	fx.start(fx.worker("a"))
	begin := time.Now()
	fx.wait(8 * time.Minute)
	got := fx.after(begin)
	together := 0
	for together < len(got) && got[together] < 10*second {
		together++
	}
	if together < atOnce {
		fx.t.Errorf("%d destinations tried together, want %d or more", together, atOnce)
	}
	// Each is made at the first reading after its wait: 10 seconds, 20, 40, 80
	// and then 2 minutes each time.
	want := []time.Duration{15 * second, 45 * second, 90 * second, 180 * second, 315 * second, 450 * second}
	if got = got[together:]; !slices.Equal(got, want) {
		fx.t.Errorf("tried after %v, want %v", got, want)
	}
}

func testSingleRefusal(fx *fixture) {
	fx.rec.answers(slow(second, down))
	r := fx.rule(nil)
	fx.pr(1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	for i := range 5 {
		for n := range 3 {
			fx.queue(fx.place(records.Entry{Event: records.EventMerged, Key: fmt.Sprint(n), Rule: r}, fake, fmt.Sprintf("D%d", i), 1))
		}
	}
	fx.start(fx.worker("a"))
	begin := time.Now()
	fx.wait(10 * second)
	fx.told()
	fx.rec.answers(slow(second, refuse))
	fx.wait(90 * second)
	if got, want := fx.after(begin), []time.Duration{15 * second, 45 * second, 90 * second}; !slices.Equal(got, want) {
		fx.t.Errorf("tried after %v, want %v", got, want)
	}
	fx.left(12)
}

// testSingleSuccess has a service that takes one message and then none.
func testSingleSuccess(fx *fixture) {
	r := fx.rule(nil)
	fx.pr(1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	entry := func(to string, n int) {
		fx.queue(fx.place(records.Entry{Event: records.EventMerged, Key: fmt.Sprint(n), Rule: r}, fake, to, 1))
	}
	for i := range 5 {
		for n := range 3 {
			entry(fmt.Sprintf("D%d", i), n)
		}
	}
	fx.down()
	fx.start(fx.worker("a"))
	fx.wait(10 * second)
	fx.told()
	var mu sync.Mutex
	taken := false
	fx.rec.answers(func(_ context.Context, job Job, res Result) Result {
		mu.Lock()
		defer mu.Unlock()
		if taken {
			return failAll(job, "HTTP 503")
		}
		taken = true
		return res
	})
	fx.wait(10 * second)
	// The others are tried when the message is taken, and fail, so the service is
	// in trouble again. The destination that got the message leaves it at that.
	got := fx.told()
	if len(got) <= troubledAfter || slices.Contains(got, "1:1") {
		fx.t.Errorf("tried %q", got)
	}
}

func testOneSingleTry(fx *fixture) {
	fx.down()
	fx.channels(5)
	// D00 waits for an hour, unless the service comes to work again.
	d := fx.dest("D00")
	d.Fails, d.RetryAt = 8, time.Now().Add(time.Hour)
	_, err := fx.db.SaveDest(context.Background(), d, time.Now().Add(destLife))
	must(fx.t, err)
	fx.start(fx.worker("a"))
	fx.wait(14 * second)
	fx.told()
	// The service takes one message and then none, and D00's try takes a while.
	var mu sync.Mutex
	taken := false
	fx.rec.answers(func(_ context.Context, job Job, res Result) Result {
		if job.Destination == "D00" {
			time.Sleep(50 * second)
		}
		mu.Lock()
		defer mu.Unlock()
		if taken {
			return failAll(job, "HTTP 503")
		}
		taken = true
		return res
	})
	fx.wait(50 * second)
	if got := fx.told(); len(got) != 5 {
		fx.t.Errorf("%d tries, want one of each destination", len(got))
	}
	fx.rec.answers(slow(50*second, down))
	fx.wait(55 * second)
	if got := fx.told(); len(got) != 1 {
		fx.t.Errorf("%d tries while one is under way, want that one alone", len(got))
	}
}

func testRecovery(fx *fixture) {
	fx.down()
	fx.channels(20)
	fx.start(fx.worker("a"))
	fx.wait(20 * time.Minute)
	fx.told()
	fx.rec.answers(nil)
	fx.wait(lastProbe)
	jobs := fx.jobs()
	if len(jobs) != 20 {
		fx.t.Fatalf("%d told, want 20", len(jobs))
	}
	if last := jobs[len(jobs)-1].at.Sub(jobs[0].at); last != 0 {
		fx.t.Errorf("the last is told %s after the first", last)
	}
}

func testRecoveryOnce(fx *fixture) {
	fx.down()
	fx.channels(3)
	fx.queue(fx.place(records.Entry{Event: records.EventMerged, Key: "more", Rule: 1}, fake, "D00", 1))
	fx.start(fx.worker("a"))
	fx.wait(10 * second)
	fx.told()
	// D00's first entry is taken after 8 seconds, and its second is not.
	fx.rec.answers(func(_ context.Context, job Job, res Result) Result {
		if job.Destination != "D00" {
			return res
		}
		if job.Items[0].Entry.Key != "more" {
			time.Sleep(8 * second)
			return res
		}
		return failAll(job, "HTTP 503")
	})
	fx.wait(5*second + readEvery + second)
	// Its record says to wait for 10 seconds, until after the next reading.
	n := 0
	for _, j := range fx.jobs() {
		if j.job.Items[0].Entry.Key == "more" {
			n++
		}
	}
	if n != 1 {
		fx.t.Errorf("the second entry was tried %d times, want once", n)
	}
}

func testRecoveryAfter(fx *fixture) {
	ctx := context.Background()
	fx.down()
	fx.channels(6)
	d := fx.dest("D05")
	d.Fails, d.RetryAt = 8, time.Now().Add(time.Hour)
	d, err := fx.db.SaveDest(ctx, d, time.Now().Add(destLife))
	must(fx.t, err)
	fx.start(fx.worker("a"))
	fx.wait(14 * second)
	fx.told()
	d.After = time.Now().Add(40 * second)
	_, err = fx.db.SaveDest(ctx, d, time.Now().Add(destLife))
	must(fx.t, err)
	fx.rec.answers(nil)
	fx.wait(30 * second)
	if got := fx.told(); len(got) != 5 {
		fx.t.Errorf("told %q, want the other five", got)
	}
	fx.wait(10*second + readEvery)
	fx.want("once its wait is over", "1:merged")
}

// testRecoveryFails has one destination that is not told although the service
// works again.
func testRecoveryFails(fx *fixture) {
	fx.down()
	fx.channels(4)
	d := fx.dest("D03")
	d.Fails, d.RetryAt = 8, time.Now().Add(time.Hour)
	_, err := fx.db.SaveDest(context.Background(), d, time.Now().Add(destLife))
	must(fx.t, err)
	fx.start(fx.worker("a"))
	fx.wait(14 * second)
	fx.told()
	fx.rec.answers(func(_ context.Context, job Job, res Result) Result {
		if job.Destination == "D03" {
			return failAll(job, "HTTP 503")
		}
		return res
	})
	fx.wait(10 * time.Minute)
	if got := fx.told(); len(got) != 4 {
		fx.t.Errorf("told %q, want one try of each", got)
	}
}

// testRecoveryWoken has more destinations wait than are worked at once when the
// service works again, and a new entry come for the last of them, whose first is
// late.
func testRecoveryWoken(fx *fixture) {
	fx.down()
	fx.channels(20)
	fx.wait(time.Hour)
	fx.setDest("D19", func(d *records.Dest) { d.Fails, d.RetryAt = 8, time.Now().Add(time.Hour) })
	w := fx.worker("a")
	fx.start(w)
	fx.wait(14 * second)
	fx.told()
	fx.rec.answers(slow(4*second, nil))
	// The first of them is told after 5 seconds, and then the others.
	fx.wait(6 * second)
	e := fx.place(records.Entry{Event: records.EventMerged, Key: "more", Rule: 1}, fake, "D19", 1)
	fx.queue(e)
	w.Wake([]records.Entry{e})
	fx.wait(14 * second)
	if got := fx.told(); len(got) != 21 || !slices.Contains(got, "1:more") {
		fx.t.Errorf("told %q, want all twenty and the new entry", got)
	}
}

func testRecoveryElsewhere(fx *fixture) {
	fx.down()
	fx.channels(5)
	fx.setDest("D04", func(d *records.Dest) {
		d.Fails, d.RetryAt = 8, time.Now().Add(time.Hour)
		d.Holder, d.Until = "another copy", time.Now().Add(time.Minute)
	})
	fx.start(fx.worker("a"))
	fx.wait(14 * second)
	fx.told()
	fx.rec.answers(nil)
	fx.wait(10 * time.Minute)
	if got := fx.told(); len(got) != 4 {
		fx.t.Errorf("told %q, want the other four", got)
	}
}

// testRecoveryInHand has the service work again while the try of D04, which then
// fails, is in hand.
func testRecoveryInHand(fx *fixture) {
	fx.rec.answers(func(ctx context.Context, job Job, res Result) Result {
		switch job.Destination {
		case "D03":
			return slow(4*second, nil)(ctx, job, res)
		case "D04":
			return slow(6*second, down)(ctx, job, res)
		}
		return slow(second, down)(ctx, job, res)
	})
	fx.channels(5)
	fx.setDest("D04", func(d *records.Dest) { d.Fails = 8 })
	fx.start(fx.worker("a"))
	// All of them are in hand.
	fx.wait(second / 2)
	fx.rec.answers(nil)
	fx.wait(10 * time.Minute)
	if got := fx.told(); len(got) != 5+3 {
		fx.t.Errorf("%d tries, want another of the three that failed before", len(got))
	}
	fx.left(1)
}

// testRecoveryDiagnosing has the service work again a moment after the tries of
// three destinations failed, while the delivery still looks for the cause.
func testRecoveryDiagnosing(fx *fixture) {
	fx.rec.thinks = 8 * second
	fx.rec.answers(func(ctx context.Context, job Job, res Result) Result {
		if job.Destination == "D03" {
			return slow(4*second, nil)(ctx, job, res)
		}
		return slow(second, down)(ctx, job, res)
	})
	fx.channels(4)
	for i := range 3 {
		fx.setDest(fmt.Sprintf("D%02d", i), func(d *records.Dest) { d.Fails = 8 })
	}
	fx.start(fx.worker("a"))
	// All of them are in hand.
	fx.wait(second / 2)
	fx.rec.answers(nil)
	fx.wait(readEvery)
	if got := fx.told(); len(got) != 4+3 {
		fx.t.Errorf("%d tries, want another of the three that failed", len(got))
	}
	fx.left(0)
}

func testSingleTryMay(fx *fixture) {
	fx.down()
	fx.channels(3)
	fx.start(fx.worker("a"))
	fx.wait(14 * second)
	fx.told()
	// The time for another try passed longest ago for the first two.
	fx.setDest("D00", func(d *records.Dest) { d.RetryAt, d.After = time.Time{}, time.Now().Add(time.Hour) })
	fx.setDest("D01", func(d *records.Dest) {
		d.RetryAt, d.Holder, d.Until = time.Time{}, "another copy", time.Now().Add(time.Hour)
	})
	fx.wait(2 * second)
	if jobs := fx.jobs(); len(jobs) != 1 || jobs[0].job.Destination != "D02" {
		fx.t.Errorf("tried %+v, want D02 alone", jobs)
	}
}

func testFailsAfterSuccess(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.queue(fx.forSarah(1, run(1)), fx.forSarah(1, run(2)))
	fx.setDest(dm, func(d *records.Dest) { d.Fails = 5 })
	fx.rec.answers(func(_ context.Context, job Job, res Result) Result {
		if job.Items[0].Entry.Run == 1 {
			return res
		}
		return failAll(job, "HTTP 503")
	})
	fx.start(fx.worker("a"))
	fx.wait(2 * second)
	fx.want("one told and one tried", "1:run/1", "1:run/2")
	if d := fx.dest(dm); d.Fails != 1 {
		fx.t.Errorf("the destination's record: %+v", d)
	}
}

// testDroppedOnce has a run that is tried many times, with an entry in it whose
// record is damaged and one whose record has gone.
func testDroppedOnce(fx *fixture) {
	n := fx.rule(nil)
	for i := range 3 {
		fx.pr(i+1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	}
	fx.damage("prs/7/100/1")
	gone := fx.forChannel(2, records.EventMerged, records.MergedKey, n, time.Hour)
	gone.Life = "an earlier one"
	fx.queue(fx.forChannel(1, records.EventMerged, records.MergedKey, n, time.Hour), gone, fx.forChannel(3, records.EventMerged, records.MergedKey, n, time.Hour))
	up := fx.down()
	w := fx.worker("a")
	var log strings.Builder
	w.Log = slog.New(slog.NewTextHandler(&log, nil))
	fx.start(w)
	fx.wait(2 * time.Hour)
	dropped := func(what string, want int) {
		fx.t.Helper()
		refused, not := strings.Count(log.String(), "outcome=refused"), strings.Count(log.String(), "outcome=not_told ")
		if got := w.Snapshot().Services[0].Refused; got != want || refused != want || not != want {
			fx.t.Errorf("%s: %d refused, %d logged as refused and %d as not told; want %d of each", what, got, refused, not, want)
		}
	}
	if got := fx.told(); len(got) < 5 {
		fx.t.Errorf("tried %q", got)
	}
	fx.left(3)
	dropped("while the job is tried", 0)
	up()
	fx.wait(20 * time.Minute)
	fx.left(0)
	dropped("once it is finished", 1)
}

// testRefusedAgain has a job in which the service refuses one item, and does not
// answer about the other.
func testRefusedAgain(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.queue(fx.forSarah(1, run(1)), fx.forSarah(1, run(2)))
	fx.wait(time.Hour)
	again := true
	fx.rec.answers(func(_ context.Context, job Job, res Result) Result {
		if again {
			res = failAll(job, "HTTP 503")
		}
		res.Items[0].Outcome, res.Items[0].Why = Refused, "too long"
		again = false
		return res
	})
	w := fx.worker("a")
	fx.start(w)
	synctest.Wait()
	fx.left(2)
	if h := w.Snapshot().Services[0]; h.Refused != 0 || h.Failing.IsZero() {
		fx.t.Errorf("the service is %+v while the job is tried", h)
	}
	fx.wait(readEvery)
	fx.want("both tries", "1:run/1 1:run/2", "1:run/1 1:run/2")
	fx.left(0)
	if h := w.Snapshot().Services[0]; h.Refused != 1 {
		fx.t.Errorf("the service is %+v", h)
	}
	if s := fx.shown(1, fake, dm); !slices.Equal(s.Told, []string{"run/2"}) {
		fx.t.Errorf("recorded %+v", s)
	}
}

// testPanicState has a delivery panic once it may have changed a post.
func testPanicState(fx *fixture) {
	n := fx.rule(nil)
	pr := fx.pr(1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	_, err := fx.db.SaveShown(context.Background(), records.Shown{PR: ref(1), Delivery: fake, Destination: channel, Life: pr.Life, Rule: n,
		Told: []string{records.PostKey}, State: records.PostOpen, Notes: map[string]string{"post": "m0"}})
	must(fx.t, err)
	fx.rec.answers(func(context.Context, Job, Result) Result { panic("a fault after an edit") })
	fx.queue(fx.forChannel(1, records.EventMerged, records.MergedKey, n))
	fx.start(fx.worker("a"))
	fx.wait(second)
	fx.want("a panic", "1:merged")
	fx.left(0)
	if s := fx.shown(1, fake, channel); s.State != records.PostUnknown || s.HasTold(records.MergedKey) || s.Notes["post"] != "m0" {
		fx.t.Errorf("recorded %+v", s)
	}
}

func testWaitIsKept(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	first := fx.forSarah(1, run(1))
	fx.queue(first)
	fx.rec.answers(func(_ context.Context, job Job, _ Result) Result {
		res := failAll(job, "rate_limited")
		res.Wait = 40 * second
		return res
	})
	w := fx.worker("a")
	fx.start(w)
	begin := time.Now()
	synctest.Wait()
	fx.told()
	fx.rec.answers(nil)
	for range 3 {
		fx.wait(9 * second)
		// The destination is not held for the length of the wait either.
		if d := fx.dest(dm); d.Holder != "" {
			fx.t.Errorf("held during the wait: %+v", d)
		}
		w.Wake([]records.Entry{first})
	}
	fx.wait(30 * second)
	if got, want := fx.after(begin), []time.Duration{40 * second}; !slices.Equal(got, want) {
		fx.t.Errorf("sent after %v, want %v", got, want)
	}
}

// testAgainRecorded has an edit succeed and the reply after it fail.
func testAgainRecorded(fx *fixture) {
	n := fx.rule(nil)
	pr := fx.pr(1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	_, err := fx.db.SaveShown(context.Background(), records.Shown{PR: ref(1), Delivery: fake, Destination: channel, Life: pr.Life, Rule: n,
		Told: []string{records.PostKey}, State: records.PostOpen, Notes: map[string]string{"post": "m0"}})
	must(fx.t, err)
	fx.rec.answers(func(_ context.Context, job Job, _ Result) Result {
		res := failAll(job, "no answer")
		res.Reached = true
		res.Items[0].State = job.Items[0].State
		res.Items[0].Notes = map[string]string{"post": "m0", "edited": "yes"}
		return res
	})
	fx.queue(fx.forChannel(1, records.EventMerged, records.MergedKey, n))
	fx.start(fx.worker("a"))
	synctest.Wait()
	s := fx.shown(1, fake, channel)
	if s.State != records.PostMerged || s.Notes["edited"] != "yes" || s.HasTold(records.MergedKey) {
		fx.t.Errorf("recorded %+v", s)
	}
	fx.wait(readEvery)
	if jobs := fx.jobs(); len(jobs) != 2 || jobs[1].job.Items[0].Shows != records.PostMerged || jobs[1].job.Items[0].Notes["edited"] != "yes" {
		fx.t.Errorf("handed over %+v", jobs)
	}
}

func testExpiredForgets(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.down()
	fx.queue(fx.forSarah(1, run(1)))
	fx.start(fx.worker("a"))
	fx.wait(expireAfter + 20*time.Minute)
	fx.left(0)
	if d := fx.dest(dm); d.Fails != 0 || !d.RetryAt.IsZero() {
		fx.t.Errorf("the destination's record: %+v", d)
	}
}

// damage writes a record that is not what PullCue writes.
func (fx *fixture) damage(key string) {
	fx.t.Helper()
	_, err := fx.s.Put(context.Background(), store.Record{Key: key, Value: []byte(`"damaged"`)})
	must(fx.t, err)
}

func testDamagedEntry(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.damage("queue/fake/D1/2026-12-26T10:00:00.000Z/7/100/1/000")
	fx.damage("queue/fake/T1%2FU42/2026-12-26T10:00:00.000Z/7/100/1/000")
	fx.damage("queue/nonsense")
	fx.queue(fx.forSarah(1, run(1)))
	fx.start(fx.worker("a"))
	fx.wait(readEvery)
	fx.want("beside damaged entries", "1:run/1")
	recs, err := fx.s.List(context.Background(), "queue/")
	must(fx.t, err)
	if len(recs) != 0 {
		fx.t.Errorf("left in the queue: %+v", recs)
	}
}

func testDamagedDest(fx *fixture) {
	fx.down()
	fx.channels(3)
	fx.start(fx.worker("a"))
	synctest.Wait()
	fx.told()
	// The service is in trouble, and which destination to try is read from these.
	for i := range 3 {
		fx.damage(fmt.Sprintf("dest/fake/D%02d", i))
	}
	fx.rec.answers(nil)
	fx.wait(readEvery + second)
	if got := fx.told(); len(got) != 3 {
		fx.t.Errorf("told %q, want all three", got)
	}
	if d := fx.dest("D00"); d.Holder != "" || d.After.IsZero() {
		fx.t.Errorf("the record afterwards: %+v", d)
	}
}

func testDamagedPR(fx *fixture) {
	n := fx.rule(nil)
	for i := range 4 {
		fx.pr(i+1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	}
	fx.damage("shown/7/100/1/fake/" + channel)
	fx.damage("prs/7/100/2")
	for i := range 3 {
		fx.queue(fx.forChannel(i+1, records.EventMerged, records.MergedKey, n))
	}
	w := fx.worker("a")
	fx.start(w)
	fx.wait(readEvery)
	fx.want("beside damaged records", "3:merged")
	fx.left(0)
	if h := w.Snapshot().Services[0]; h.Refused != 2 || !h.Failing.IsZero() {
		fx.t.Errorf("the service is %+v", h)
	}
	// The same in a run.
	for i := range 4 {
		fx.queue(fx.forChannel(i+1, records.EventMerged, records.MergedKey, n, time.Hour))
	}
	fx.wait(quiet + readEvery)
	fx.want("a run", "3:merged! 4:merged")
	fx.left(0)
}

// testLateNothingToTell has a late entry that was told, and two behind it that
// are on time.
func testLateNothingToTell(fx *fixture) {
	n := fx.rule(nil)
	for i := range 3 {
		fx.pr(i+1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	}
	_, err := fx.db.SaveShown(context.Background(), records.Shown{PR: ref(1), Delivery: fake, Destination: channel, Life: "life1", Told: []string{"merged"}})
	must(fx.t, err)
	fx.queue(
		fx.forChannel(1, records.EventMerged, records.MergedKey, n, time.Hour),
		fx.forChannel(2, records.EventMerged, records.MergedKey, n, -quiet),
		fx.forChannel(3, records.EventMerged, records.MergedKey, n, -quiet),
	)
	fx.start(fx.worker("a"))
	fx.wait(quiet + readEvery)
	for _, j := range fx.jobs() {
		if j.job.Late {
			fx.t.Errorf("a late job with %q", j.events())
		}
	}
	fx.want("one message for each", "1:merged!", "2:merged", "3:merged")
	fx.left(0)
}

// testOnTimeBetweenLate has two entries on time between two late ones. They go with
// the late ones, unless there is no late one after them that is told.
func testOnTimeBetweenLate(fx *fixture) {
	n := fx.rule(nil)
	run := func(what string, told []int, want ...string) {
		for i := range 4 {
			fx.pr(i+1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
		}
		for i := range 4 {
			s, err := fx.db.Shown(context.Background(), ref(i+1), fake, channel)
			must(fx.t, err)
			s.Life, s.Told = "life1", nil
			if slices.Contains(told, i+1) {
				s.Told = []string{"merged"}
			}
			_, err = fx.db.SaveShown(context.Background(), s)
			must(fx.t, err)
		}
		for i, age := range []time.Duration{time.Hour, 0, 0, time.Hour} {
			fx.queue(fx.forChannel(i+1, records.EventMerged, records.MergedKey, n, age))
			fx.wait(time.Second)
		}
		fx.wait(quiet + 2*readEvery)
		fx.want(what, want...)
		fx.left(0)
	}
	fx.start(fx.worker("a"))
	run("both are told", nil, "1:merged 2:merged 3:merged 4:merged")
	run("the first is told", []int{4}, "1:merged", "2:merged", "3:merged", "4:merged!")
	run("neither is told", []int{1, 4}, "1:merged! 2:merged", "3:merged", "4:merged!")
}

func testLateNeedsReading(fx *fixture) {
	fx.subscribe(fake)
	fx.pr(1, nil)
	w := fx.worker("a")
	fx.start(w)
	begin := time.Now()
	fx.wait(second)
	// It becomes late before the next reading.
	fx.queue(fx.forSarah(1, run(1), lateAfter-2*second))
	fx.wait(5 * second)
	e := fx.forSarah(1, run(2))
	fx.queue(e)
	w.Wake([]records.Entry{e})
	fx.wait(readEvery)
	if got, want := fx.after(begin), []time.Duration{readEvery, readEvery + between}; !slices.Equal(got, want) {
		fx.t.Errorf("told after %v, want %v", got, want)
	}
}

func testOldestFirst(fx *fixture) {
	r := fx.rule(nil)
	fx.pr(1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	const n = 2 * atOnce
	for i := range n {
		// The last by name has waited longest.
		fx.queue(fx.place(records.Entry{Event: records.EventMerged, Key: records.MergedKey, Rule: r}, fake, fmt.Sprintf("D%02d", n-1-i), 1))
		time.Sleep(second)
	}
	fx.rec.answers(slow(second, nil))
	fx.start(fx.worker("a"))
	fx.wait(5 * second)
	jobs := fx.jobs()
	if len(jobs) != n {
		fx.t.Fatalf("%d told, want %d", len(jobs), n)
	}
	for _, j := range jobs[:atOnce] {
		if j.job.Destination < fmt.Sprintf("D%02d", atOnce) {
			fx.t.Errorf("%s was among the first", j.job.Destination)
		}
	}
}

// testRemovedMeanwhile removes the repository while the only entry about it is
// being told, so that no later entry cleans up.
func testRemovedMeanwhile(fx *fixture) {
	for _, again := range []bool{false, true} {
		n := fx.rule(nil)
		fx.pr(1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
		fx.queue(fx.forChannel(1, records.EventMerged, records.MergedKey, n))
		fx.rec.answers(func(_ context.Context, _ Job, res Result) Result {
			must(fx.t, fx.db.DeleteRepository(context.Background(), inst, repo))
			if again {
				fx.pr(1, func(pr *records.PullRequest) { pr.Life = "life2" })
			}
			return res
		})
		stop := fx.start(fx.worker("a"))
		fx.wait(readEvery)
		stop()
		fx.want("told", "1:merged")
		fx.left(0)
		if s := fx.shown(1, fake, channel); s.Stored() {
			fx.t.Errorf("added again %v: a shown record was left: %+v", again, s)
		}
	}
}

func testDestExpires(fx *fixture) {
	ctx := context.Background()
	fx.subscribe(fake)
	fx.pr(1, nil)
	fx.queue(fx.forSarah(1, run(1)))
	stop := fx.start(fx.worker("a"))
	synctest.Wait()
	stop()
	key := "dest/fake/T1%2FU42"
	r, err := fx.s.Get(ctx, key)
	must(fx.t, err)
	if !r.Expires.Equal(time.Now().Add(30 * 24 * time.Hour)) {
		fx.t.Errorf("it expires at %s", r.Expires)
	}
	must(fx.t, fx.db.Sweep(ctx, time.Now().Add(31*24*time.Hour)))
	if _, err := fx.s.Get(ctx, key); !errors.Is(err, store.ErrNotFound) {
		fx.t.Errorf("after a sweep: %v", err)
	}
}

// panicky is a delivery with a fault in what it does besides sending.
type panicky struct{ *recorder }

func (panicky) Destination(context.Context, records.GitHubUserID) (string, bool, error) {
	panic("no destination")
}

func (panicky) Diagnose(context.Context) string { panic("no diagnosis") }

func testDestinationPanics(fx *fixture) {
	const other records.DeliveryName = "other"
	bad := panicky{newRecorder(fx.db, other)}
	bad.answers(down)
	n := fx.rule(nil)
	fx.subscribe(fake)
	fx.pr(1, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	mine := run(1)
	mine.Account = sarah
	fx.queue(fx.place(mine, other, dm, 1), fx.forSarah(1, run(1)),
		fx.place(records.Entry{Event: records.EventMerged, Key: records.MergedKey, Rule: n}, other, channel, 1))
	w := fx.worker("a", bad)
	fx.start(w)
	fx.wait(readEvery)
	fx.want("beside a faulty delivery", "1:run/1")
	// The channel's entry is still tried, and the person's was dropped.
	fx.left(1)
	if h := w.Snapshot().Services[1]; h.Refused != 1 || h.Failing.IsZero() || h.Diagnosis == "" {
		fx.t.Errorf("the service is %+v", h)
	}
}

func testStopWaiting(fx *fixture) {
	fx.channels(20)
	fx.rec.answers(slow(second, nil))
	stop := fx.start(fx.worker("a"))
	fx.wait(second / 2)
	stop()
	if n := len(fx.told()); n != atOnce {
		fx.t.Errorf("%d told, want the %d in hand", n, atOnce)
	}
	fx.left(20 - atOnce)
}
