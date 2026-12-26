package queue

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
	{"late entries wait for webhooks that were asked for", testHeldForRetries},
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
	fx.wait(ReadEvery)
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
	fx.wait(ReadEvery - time.Second)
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
	fx.wait(5 * ReadEvery)
	// Each wait ends before the next reading of the queue, and none is longer
	// than the last, as it would be after a failure.
	if n := len(fx.jobs()); n != 6 || fx.jobs()[5].at.Sub(begin) != 5*ReadEvery {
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
	fx.wait(ReadEvery)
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
	fx.wait(ReadEvery)
	fx.want("it occurs again", "1:run/1")
	fx.queue(fx.forSarah(1, run(1)))
	fx.wait(ReadEvery)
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
	fx.wait(ReadEvery)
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
	fx.wait(time.Minute + ReadEvery)
	if len(fx.jobs()) != 1 || !fx.jobs()[0].job.Late || fx.jobs()[0].at.Sub(begin) < quiet {
		fx.t.Errorf("told %+v", fx.jobs())
	}
	fx.want("a run", "1:merged 2:merged 3:merged")
	fx.left(0)
	for i := 1; i <= 3; i++ {
		if s := fx.shown(i, fake, channel); !s.HasTold("merged") {
			fx.t.Errorf("recorded for %d: %+v", i, s)
		}
	}
	fx.wait(ReadEvery)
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

func testHeldForRetries(fx *fixture) {
	ctx := context.Background()
	fx.subscribe(fake)
	fx.pr(1, nil)
	begin := time.Now()
	_, err := fx.db.FirstRetry(ctx, "guid", begin.Add(-time.Hour), begin, begin.Add(time.Hour))
	must(fx.t, err)
	fx.queue(fx.forSarah(1, run(1), time.Hour))
	fx.start(fx.worker("a"))
	fx.wait(5 * time.Minute)
	fx.want("while a webhook is still to come")
	fx.wait(6 * time.Minute)
	fx.want("ten minutes after it was asked for", "1:run/1")
	fx.queue(fx.forSarah(1, run(2), time.Hour))
	fx.wait(quiet - ReadEvery)
	fx.want("a late entry was queued a moment ago")
	fx.wait(2 * ReadEvery)
	fx.want("nothing more is to come", "1:run/2")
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
	fx.wait(ReadEvery - time.Second)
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
	// A try is made at a reading of the queue. The count is past three already,
	// if more destinations than three were begun.
	for i, g := range gaps {
		if g < firstRetry || g > lastProbe || i > 4 && g != lastProbe {
			fx.t.Errorf("waited %v between the tries", gaps)
			break
		}
	}
	if len(tried) < 15 {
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
	fx.wait(ReadEvery)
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
	fx.wait(ReadEvery - time.Second)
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
	fx.wait(ReadEvery)
	fx.want("the new record's entry", "1:merged")
}

func testLeftShown(fx *fixture) {
	n := fx.rule(nil)
	left := records.Shown{PR: ref(1), Delivery: fake, Destination: channel, Life: "life1", Told: []string{"merged"}, State: records.PostMerged}
	_, err := fx.db.SaveShown(context.Background(), left)
	must(fx.t, err)
	fx.queue(fx.forChannel(1, records.EventMerged, records.MergedKey, n))
	fx.start(fx.worker("a"))
	fx.wait(ReadEvery)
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
	fx.wait(ReadEvery)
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
	fx.wait(ReadEvery)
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
		fx.wait(ReadEvery)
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
	fx.wait(ReadEvery)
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
	fx.wait(ReadEvery)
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
	got, err := fx.db.Entries(ctx)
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
