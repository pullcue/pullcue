// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package queue tells destinations what the entries of the queue say. An entry
// is one event for one destination, which a pass over a pull request decided and
// put in the queue. A Worker takes the entries of one destination at a time, in
// order, finds out which are still to be told, and hands them to the delivery
// they are for. An entry leaves the queue only when its delivery has finished
// with it, or when it is too old.
//
// Every copy of PullCue runs a worker. A copy sends to a destination only while
// it holds the lease in the destination's record, so that no two send to one
// destination at once. What a destination has been told is recorded after it was
// told, so a copy that stops in between leaves an entry that is told again.
//
// No delivery is named here. How an entry looks is the delivery's choice.
package queue

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
)

const (
	// readEvery is how often a worker reads the whole queue.
	readEvery = 15 * time.Second
	// atOnce is how many destinations a copy works at once.
	atOnce = 8

	// leaseLife is how long a lease lasts, and leaseLeft how much of it must be
	// left when a job is handed to its delivery. jobLimit is how long the delivery
	// has. A lease that is taken over is therefore one whose holder has stopped,
	// if the copies' clocks agree to within a minute.
	leaseLife = 3 * time.Minute
	leaseLeft = 2 * time.Minute
	jobLimit  = time.Minute
	// stopLimit is how long a job in hand has once PullCue is told to stop. It
	// leaves time to record the result within the 30 seconds that requests have.
	stopLimit = 20 * time.Second
	// destLife is how long a destination's record is kept after its last write.
	destLife = 30 * 24 * time.Hour

	// between is the time between two new messages to one destination.
	between = time.Second

	// firstRetry is how long after a failed try the next is made. Each wait after
	// that is twice as long, up to lastRetry for a destination and up to
	// lastProbe for a service in trouble, which it is after troubledAfter tries
	// that failed in a row.
	firstRetry    = 10 * time.Second
	lastRetry     = 15 * time.Minute
	lastProbe     = 2 * time.Minute
	troubledAfter = 3
	// diagnoseEvery is how often a delivery is asked what is wrong with its
	// service, and diagnoseLimit how long it may take to say.
	diagnoseEvery = time.Minute
	diagnoseLimit = 15 * time.Second

	// expireAfter is how long an entry waits before it is dropped.
	expireAfter = 24 * time.Hour
	// lateAfter is how long after its event an entry is late.
	lateAfter = 30 * time.Minute
	// quiet is how long no late entry must have been queued before late ones are
	// told, and holdFor how long they wait for that at most.
	quiet   = 2 * time.Minute
	holdFor = 10 * time.Minute
	// runPRs is how many pull requests one message can be about.
	runPRs = 30
)

// Deps is what a Worker is built from.
type Deps struct {
	Records    *records.DB
	Deliveries []Delivery
	// Name is this copy's. The worker adds when it started, so that the name in a
	// lease is new at every start.
	Name string
	Now  func() time.Time
	Log  *slog.Logger
	// Count, if set, is told what came of an entry, once it has left the queue:
	// told, not_told, refused or expired.
	Count func(e records.Entry, outcome string)
	// Behind, if set, reports whether PullCue may not know yet of something that happened
	// before a time, so that more late entries may be on their way.
	Behind func(ctx context.Context, before time.Time) (bool, error)
}

// Worker works the queue for one copy of PullCue.
type Worker struct {
	Deps
	name       string
	deliveries map[records.DeliveryName]Delivery
	// extra gives the random part of a wait.
	extra func(time.Duration) time.Duration
	// woken has something in it when there is something new to do.
	woken chan struct{}

	mu     sync.Mutex
	health map[records.DeliveryName]*health
	// last is what the last reading of the queue found.
	last *reading
	// nudged are destinations that have new entries, and turns those that the
	// last reading found something to do for. active are the ones being worked,
	// with whether to work them again after.
	nudged []router.Destination
	turns  []turn
	active map[router.Destination]bool
}

// turn is one destination to work.
type turn struct {
	to router.Destination
	// read is whether a reading of the queue found the destination. Without one a
	// late entry is left alone, because the reading shows whether more are coming.
	read bool
	// free is whether to try it before the time for another try has come, and
	// probe whether the service is in trouble, so that one try is made to see
	// whether it works again.
	free, probe bool
}

// NewWorker returns a Worker. Run starts it.
func NewWorker(d Deps) *Worker {
	w := &Worker{
		Deps:       d,
		name:       d.Name + " " + d.Now().UTC().Format(time.RFC3339Nano),
		deliveries: map[records.DeliveryName]Delivery{},
		extra:      func(most time.Duration) time.Duration { return rand.N(most + 1) },
		woken:      make(chan struct{}, 1),
		health:     map[records.DeliveryName]*health{},
		last:       &reading{},
		active:     map[router.Destination]bool{},
	}
	for _, dv := range d.Deliveries {
		w.deliveries[dv.Name()] = dv
		w.health[dv.Name()] = &health{trying: map[router.Destination]bool{}}
	}
	return w
}

// Wake tells the worker of entries that this copy has just queued, so that it
// need not wait for the next reading of the queue. One that is late already does
// wait for it.
func (w *Worker) Wake(entries []records.Entry) {
	for _, e := range entries {
		if !lateWhenQueued(e) {
			w.nudge(placeOf(e))
		}
	}
}

func placeOf(e records.Entry) router.Destination {
	return router.Destination{Delivery: e.Delivery, Name: e.Destination}
}

func (w *Worker) count(e records.Entry, outcome string) {
	if w.Count != nil {
		w.Count(e, outcome)
	}
}

func (w *Worker) nudge(to router.Destination) {
	w.mu.Lock()
	if !slices.Contains(w.nudged, to) {
		w.nudged = append(w.nudged, to)
	}
	w.mu.Unlock()
	w.wake()
}

func (w *Worker) wake() {
	select {
	case w.woken <- struct{}{}:
	default:
	}
}

// Run works the queue until ctx is done. It then starts no new job, and returns
// once the jobs in hand have finished, or have been cut off, and their leases are
// given up.
func (w *Worker) Run(ctx context.Context) {
	var working sync.WaitGroup
	defer working.Wait()
	ticks := time.NewTicker(readEvery)
	defer ticks.Stop()
	w.read(ctx)
	for ctx.Err() == nil {
		for {
			t, ok := w.next()
			if !ok {
				break
			}
			working.Go(func() {
				w.work(ctx, t)
				w.done(t)
			})
		}
		select {
		case <-ctx.Done():
		case <-ticks.C:
			w.read(ctx)
		case <-w.woken:
			if w.recovered() {
				w.read(ctx)
			}
		}
	}
}

// next takes the next destination to work, and marks it as being worked. ok is
// false if there is none, or if enough are being worked.
func (w *Worker) next() (t turn, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for len(w.active) < atOnce {
		switch {
		case len(w.nudged) > 0:
			t = turn{to: w.nudged[0]}
			w.nudged = w.nudged[1:]
		case len(w.turns) > 0:
			t = w.turns[0]
			w.turns = w.turns[1:]
		default:
			return turn{}, false
		}
		h := w.health[t.to.Delivery]
		if h == nil || h.troubled() && !t.probe {
			// The next reading finds the destination.
			continue
		}
		if _, working := w.active[t.to]; working {
			if !t.read {
				w.active[t.to] = true
			}
			continue
		}
		t.free = h.free[t.to]
		w.active[t.to] = false
		return t, true
	}
	return turn{}, false
}

// working says whether a destination of the delivery is being worked. The caller
// holds w.mu.
func (w *Worker) working(d records.DeliveryName) bool {
	for to := range w.active {
		if to.Delivery == d {
			return true
		}
	}
	return false
}

// done takes a destination that has been worked out of the active ones.
func (w *Worker) done(t turn) {
	w.mu.Lock()
	again := w.active[t.to]
	delete(w.active, t.to)
	w.mu.Unlock()
	if again {
		w.nudge(t.to)
		return
	}
	// There is room for another.
	w.wake()
}

// recovered says whether a service works again after trouble, so that the queue
// is to be read at once.
func (w *Worker) recovered() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, h := range w.health {
		if h.recovered {
			return true
		}
	}
	return false
}

// reading is what one reading of the queue found.
type reading struct {
	at time.Time
	// newestLate is when an entry that was late already was last queued.
	newestLate time.Time

	entries, destinations int
	oldest                time.Time
	held                  int
	heldUntil             time.Time

	// asked is whether Behind has been called, and behind its answer. Worker.mu guards
	// both.
	asked  bool
	behind bool
}

// line is one destination's entries, in order.
type line struct {
	to      router.Destination
	entries []records.Entry
	// held is whether the entries wait for more late ones.
	held bool
}

// read reads the whole queue and works out which destinations to work, those
// first whose entries have waited longest.
func (w *Worker) read(ctx context.Context) {
	entries, damaged, err := w.Records.Entries(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.Log.Warn("could not read the queue; trying again", "next_in", readEvery, "err", err)
		}
		return
	}
	for _, d := range damaged {
		w.Log.Error("a damaged entry of the queue is dropped", "err", d)
		if err := w.Records.DeleteDamagedEntry(ctx, d); err != nil && ctx.Err() == nil {
			w.Log.Warn("could not delete a damaged entry", "err", err)
		}
	}
	now := w.Now()
	r := &reading{at: now, entries: len(entries)}
	var lines []line
	for _, e := range entries {
		if n := len(lines); n == 0 || lines[n-1].to != placeOf(e) {
			lines = append(lines, line{to: placeOf(e)})
		}
		l := &lines[len(lines)-1]
		l.entries = append(l.entries, e)
		if r.oldest.IsZero() || e.Queued.Before(r.oldest) {
			r.oldest = e.Queued
		}
		if lateWhenQueued(e) && e.Queued.After(r.newestLate) {
			r.newestLate = e.Queued
		}
	}
	r.destinations = len(lines)
	slices.SortStableFunc(lines, func(a, b line) int { return a.entries[0].Queued.Compare(b.entries[0].Queued) })

	for i := range lines {
		l := &lines[i]
		if l.held = w.held(ctx, l.entries, r, now); !l.held {
			continue
		}
		for _, e := range l.entries {
			if late(e, now) {
				r.held++
			}
		}
		if until := l.entries[0].Queued.Add(holdFor); until.After(r.heldUntil) {
			r.heldUntil = until
		}
	}
	turns := w.choose(ctx, lines, now)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.last, w.turns = r, turns
}

// choose makes a turn of each destination that is not held. For a delivery whose
// service is in trouble it makes one at most.
func (w *Worker) choose(ctx context.Context, lines []line, now time.Time) []turn {
	var turns []turn
	probes := map[records.DeliveryName][]line{}
	w.mu.Lock()
	w.release(lines)
	for _, l := range lines {
		h := w.health[l.to.Delivery]
		switch {
		case h == nil, l.held:
		case !h.troubled():
			turns = append(turns, turn{to: l.to, read: true})
		case !now.Before(h.next) && !w.working(l.to.Delivery):
			probes[l.to.Delivery] = append(probes[l.to.Delivery], l)
		}
	}
	w.mu.Unlock()
	for _, d := range w.Deliveries {
		if to, ok := w.longestDue(ctx, probes[d.Name()], now); ok {
			turns = append(turns, turn{to: to, read: true, probe: true})
		}
	}
	return turns
}

// release lets every destination that waits be tried once whatever its time for
// another try, if its delivery's service has come to work again. One whose try is
// in hand is having it. It also forgets the destinations that wait no longer.
// The caller holds w.mu.
func (w *Worker) release(lines []line) {
	was := map[records.DeliveryName]map[router.Destination]bool{}
	for d, h := range w.health {
		was[d], h.free = h.free, map[router.Destination]bool{}
	}
	for _, l := range lines {
		h := w.health[l.to.Delivery]
		if h == nil {
			continue
		}
		if h.recovered && !h.trying[l.to] || was[l.to.Delivery][l.to] {
			h.free[l.to] = true
		}
	}
	for _, h := range w.health {
		h.recovered = false
	}
}

// longestDue gives the destination whose time for another try passed longest
// ago, of those that may be tried.
func (w *Worker) longestDue(ctx context.Context, lines []line, now time.Time) (to router.Destination, ok bool) {
	var due []records.Dest
	for _, l := range lines {
		d, err := w.dest(ctx, l.to)
		if err != nil {
			if ctx.Err() == nil {
				w.Log.Warn("could not read a destination's record, so others are tried", "to", l.to.Name, "err", err)
			}
			continue
		}
		if w.mayHold(d, now) && !now.Before(d.After) && !now.Before(d.RetryAt) {
			due = append(due, d)
		}
	}
	if len(due) == 0 {
		return router.Destination{}, false
	}
	d := slices.MinFunc(due, func(a, b records.Dest) int { return a.RetryAt.Compare(b.RetryAt) })
	return router.Destination{Delivery: d.Delivery, Name: d.Name}, true
}

// dest reads a destination's record. A damaged one counts as empty.
func (w *Worker) dest(ctx context.Context, to router.Destination) (records.Dest, error) {
	d, err := w.Records.Dest(ctx, to.Delivery, to.Name)
	if bad, ok := errors.AsType[*records.DamagedError](err); ok {
		w.Log.Error("a destination's record is damaged and will be written over", "err", bad)
		return d, nil
	}
	return d, err
}

// held says whether a destination is left alone, because its first entry is late
// and more late ones are coming, for holdFor at most. There are two signs of that: a
// late entry was queued a moment ago, for any destination, or PullCue is behind.
func (w *Worker) held(ctx context.Context, entries []records.Entry, r *reading, now time.Time) bool {
	first := entries[0]
	if !late(first, now) || now.Sub(first.Queued) >= holdFor {
		return false
	}
	newest := r.newestLate
	for _, e := range entries {
		if lateWhenQueued(e) && e.Queued.After(newest) {
			newest = e.Queued
		}
	}
	if now.Sub(newest) < quiet {
		return true
	}
	if w.Behind == nil {
		return false
	}
	w.mu.Lock()
	asked, behind := r.asked, r.behind
	w.mu.Unlock()
	if asked {
		return behind
	}
	behind, err := w.Behind(ctx, now.Add(-lateAfter))
	if err != nil {
		if ctx.Err() == nil {
			w.Log.Warn("could not read how up to date PullCue is with GitHub, so late notifications wait", "err", err)
		}
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	r.asked, r.behind = true, behind
	return behind
}

// Snapshot is how the queue stands, for the status page.
type Snapshot struct {
	// At is when the queue was last read. It is zero if it has not been read.
	// Entries, Destinations and Oldest say how many entries were waiting, for how
	// many destinations, and when the oldest was queued.
	At           time.Time
	Entries      int
	Destinations int
	Oldest       time.Time
	// Held counts the late entries that wait for more to come, until HeldUntil at
	// the latest.
	Held      int
	HeldUntil time.Time
	// Services is how this copy's sends go, for each delivery in the order they
	// were given.
	Services []Service
}

// Service is how this copy's sends to one delivery's service go.
type Service struct {
	Delivery records.DeliveryName
	// Failing is when sends began to fail, or zero if the last one went. Answer is
	// then the service's last answer, and Diagnosis what the delivery makes of it,
	// if it has been asked.
	Failing   time.Time
	Answer    string
	Diagnosis string
	// Refused and Expired count the entries that this copy has dropped since it
	// started: those that the service refused, and those that waited too long.
	Refused, Expired int
}

// Snapshot says how the queue stood when this copy last read it, and how this
// copy's sends go.
func (w *Worker) Snapshot() Snapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.last
	s := Snapshot{At: r.at, Entries: r.entries, Destinations: r.destinations, Oldest: r.oldest, Held: r.held, HeldUntil: r.heldUntil}
	for _, d := range w.Deliveries {
		h := w.health[d.Name()]
		s.Services = append(s.Services, Service{Delivery: d.Name(), Failing: h.since, Answer: h.answer, Diagnosis: h.diagnosis, Refused: h.refused, Expired: h.expired})
	}
	return s
}

// A LogLine is what the log says has come of a notification: how severe that is,
// the message, and the outcome, which is one word that never changes.
type LogLine struct {
	level            slog.Level
	message, outcome string
}

// What can come of a notification. The outcomes that the metrics count too have
// the same words there.
var (
	LogQueued          = LogLine{slog.LevelDebug, "notification queued", "queued"}
	LogSkipped         = LogLine{slog.LevelDebug, "notification skipped", "skipped"}
	LogNothingToTell   = LogLine{slog.LevelDebug, "notification had nothing to send", "nothing_to_tell"}
	LogTold            = LogLine{slog.LevelInfo, "notification sent", "told"}
	LogNotTold         = LogLine{slog.LevelInfo, "notification no longer needed", "not_told"}
	LogRefused         = LogLine{slog.LevelWarn, "notification refused, and it is not tried again", "refused"}
	LogEditRefused     = LogLine{slog.LevelWarn, "the change of a message was refused", "edit_refused"}
	LogReactionRefused = LogLine{slog.LevelWarn, "a reaction to a message was refused", "reaction_refused"}
	LogUndecided       = LogLine{slog.LevelError, "notification dropped, because PullCue cannot read what it needs for it", "refused"}
	LogExpired         = LogLine{slog.LevelError, "notification expired, because it could not be sent for 24 hours", "expired"}
)

// Write logs the line for an entry. more are fields for the end of the line.
func (l LogLine) Write(log *slog.Logger, e records.Entry, repository string, more ...any) {
	log.Log(context.Background(), l.level, l.message, append(append(logAttrs(e, repository), "outcome", l.outcome), more...)...)
}

// logAttrs gives the attributes that name an entry in the log. Every line about a
// notification has them. repository is the repository's name, as for PRAttr.
func logAttrs(e records.Entry, repository string) []any {
	attrs := []any{"key", cmp.Or(e.Key, string(e.Event)), PRAttr(e.PR, repository), "delivery", string(e.Delivery), "to", e.Destination}
	if e.GitHubDelivery != "" {
		attrs = append(attrs, "github_delivery", e.GitHubDelivery)
	}
	return attrs
}

// PRAttr names a pull request in the log, in the fields that a webhook's line has
// for it. repository is the repository's name as owner/name, and is left out if it
// is empty, because it is not known.
func PRAttr(ref records.PRRef, repository string) slog.Attr {
	attrs := []slog.Attr{slog.Int64("installation", int64(ref.Installation))}
	if repository != "" {
		attrs = append(attrs, slog.String("repository", repository))
	}
	attrs = append(attrs, slog.Int64("repository_id", int64(ref.Repository)), slog.Int("pr", ref.Number))
	// A group without a name is inlined into the line.
	return slog.GroupAttrs("", attrs...)
}
