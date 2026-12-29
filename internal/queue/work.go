// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime/debug"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
)

// lease is a destination that this copy holds.
type lease struct {
	w *Worker
	// rec is the destination's record as last written, with what the next write is
	// to change in it.
	rec records.Dest
	// ctx is not cancelled when PullCue is told to stop, so that what is in hand
	// is recorded.
	ctx context.Context
}

// mayHold says whether this copy may take a destination's lease: no other copy
// has one that has not lapsed.
func (w *Worker) mayHold(d records.Dest, now time.Time) bool {
	return d.Holder == "" || d.Holder == w.name || !now.Before(d.Until)
}

// take takes a destination's lease. It returns nil if the destination is to be
// left alone: another copy has it, or the time for the next message or the next
// try has not come.
func (w *Worker) take(ctx context.Context, t turn) (*lease, error) {
	d, err := w.dest(ctx, t.to)
	if err != nil {
		return nil, err
	}
	now := w.Now()
	switch {
	case !w.mayHold(d, now):
		w.triedElsewhere(t.to)
		return nil, nil
	case !t.free && now.Before(d.RetryAt):
		return nil, nil
	case now.Before(d.After):
		if wait := d.After.Sub(now); wait < readEvery {
			// It comes before the next reading of the queue does.
			time.AfterFunc(wait, func() { w.nudge(t.to) })
		}
		return nil, nil
	}
	l := &lease{w: w, rec: d, ctx: ctx}
	err = l.hold()
	if errors.Is(err, records.ErrConflict) {
		w.triedElsewhere(t.to)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return l, nil
}

// triedElsewhere notes that another copy tries a destination, so that its time
// for another try counts from here on.
func (w *Worker) triedElsewhere(to router.Destination) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.health[to.Delivery].free, to)
}

// trying notes the same of a try that this copy begins, and that the try is in
// hand until observe has its result.
func (w *Worker) trying(to router.Destination) {
	w.mu.Lock()
	defer w.mu.Unlock()
	h := w.health[to.Delivery]
	delete(h.free, to)
	h.trying[to] = true
}

// hold writes the lease for its full time.
func (l *lease) hold() error {
	now := l.w.Now()
	next := l.rec
	next.Holder, next.Until = l.w.name, now.Add(leaseLife)
	return l.save(next, now)
}

// renew writes the lease again if too little of it is left to begin a job.
func (l *lease) renew() error {
	if l.rec.Until.Sub(l.w.Now()) >= leaseLeft {
		return nil
	}
	return l.hold()
}

// giveUp gives the lease up, so that another copy can take it at once.
func (l *lease) giveUp() error {
	next := l.rec
	next.Holder, next.Until = "", time.Time{}
	return l.save(next, l.w.Now())
}

func (l *lease) save(d records.Dest, now time.Time) error {
	saved, err := l.w.Records.SaveDest(l.ctx, d, now.Add(destLife))
	if err != nil {
		return err
	}
	l.rec = saved
	return nil
}

// failed notes a try that failed, to be written when the lease is given up.
func (l *lease) failed() {
	l.rec.Fails++
	wait := retryWait(l.rec.Fails)
	l.rec.RetryAt = l.w.Now().Add(wait + l.w.extra(wait/5))
}

// done notes that nothing is left to be tried again, to be written in the same
// way.
func (l *lease) done() { l.rec.Fails, l.rec.RetryAt = 0, time.Time{} }

// notBefore notes that nothing is sent to the destination for a while.
func (l *lease) notBefore(wait time.Duration) {
	if at := l.w.Now().Add(wait); at.After(l.rec.After) {
		l.rec.After = at
	}
}

// errStop ends the work on a destination without a fault.
var errStop = errors.New("the destination is left for now")

// work works one destination: it takes the lease, and goes through the entries
// until there are none, a job has to be tried again, or ctx is done.
func (w *Worker) work(ctx context.Context, t turn) {
	keep := context.WithoutCancel(ctx)
	l, err := w.take(keep, t)
	if err != nil {
		w.Log.Warn("could not take a destination's lease", "to", t.to.Name, "err", err)
		return
	}
	if l == nil {
		return
	}
	err = w.goThrough(ctx, l, t)
	switch {
	case errors.Is(err, records.ErrConflict):
		// Another copy has the destination, or a pull request's records were
		// removed. If the lease is still this copy's, giving it up succeeds.
		w.Log.Info("a destination's records changed while it was worked, so it is left", "to", t.to.Name)
	case err != nil && !errors.Is(err, errStop):
		// If the data store fails after a message went, the message goes again, so
		// that is kept from happening at every reading of the queue.
		w.Log.Warn("could not work a destination; trying again", "to", t.to.Name, "err", err)
		l.failed()
	}
	if err := l.giveUp(); err != nil && !errors.Is(err, records.ErrConflict) {
		w.Log.Warn("could not give up a destination's lease, so it lapses", "to", t.to.Name, "until", l.rec.Until, "err", err)
	}
	w.diagnose(ctx, t.to.Delivery)
}

// goThrough goes through the entries of a destination that this copy holds. It
// returns nil once there are none left.
func (w *Worker) goThrough(ctx context.Context, l *lease, t turn) error {
	for {
		entries, err := w.Records.EntriesFor(l.ctx, t.to.Delivery, t.to.Name)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			l.done()
			return nil
		}
		for len(entries) > 0 {
			if !w.pause(ctx, l.rec.After) || !w.mayTry(t) {
				return errStop
			}
			if entries, err = w.dropExpired(l.ctx, entries); err != nil {
				return err
			}
			if len(entries) == 0 {
				break
			}
			now := w.Now()
			if late(entries[0], now) && (!t.read || w.held(l.ctx, entries, w.lastReading(), now)) {
				return errStop
			}
			n, err := w.job(ctx, l, &t, entries[:jobLength(entries, now)], now)
			if err != nil {
				return err
			}
			entries = entries[n:]
		}
	}
}

// pause waits until a time. It returns false if ctx is done first.
func (w *Worker) pause(ctx context.Context, until time.Time) bool {
	if wait := until.Sub(w.Now()); wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
	return ctx.Err() == nil
}

// mayTry says whether a turn may begin another job. While the service is in
// trouble only a probe may, until it has made its one try.
func (w *Worker) mayTry(t turn) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return t.probe || !w.health[t.to.Delivery].troubled()
}

func (w *Worker) lastReading() *reading {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last
}

// dropExpired deletes the entries that have waited too long, and returns the
// others.
func (w *Worker) dropExpired(ctx context.Context, entries []records.Entry) ([]records.Entry, error) {
	now := w.Now()
	if !slices.ContainsFunc(entries, func(e records.Entry) bool { return expired(e, now) }) {
		return entries, nil
	}
	var left []records.Entry
	for _, e := range entries {
		if !expired(e, now) {
			left = append(left, e)
			continue
		}
		if err := w.Records.DeleteEntry(ctx, e); err != nil {
			return nil, err
		}
		// The record is read for the repository's name only, so the line does
		// without it if that fails.
		pr, _, _ := w.Records.PR(ctx, e.PR)
		w.Log.Warn("notification", append(LogAttrs(e, pr.Repository), "outcome", "expired", "queued", e.Queued)...)
		w.count(e, "expired")
		w.mu.Lock()
		w.health[e.Delivery].expired++
		w.mu.Unlock()
	}
	return left, nil
}

// jobLength is how many of the entries at the front of a destination's line make
// up the next job: one, or if that is late a run of them, up to the last that is
// late. A run also ends before an offer and before the first entry about one pull
// request too many. What comes on time after the last late entry goes out as on any
// day.
func jobLength(entries []records.Entry, now time.Time) int {
	n := 1
	if !late(entries[0], now) {
		return n
	}
	prs := map[records.PRRef]bool{}
	for i, e := range entries {
		prs[e.PR] = true
		if e.Event == records.EventOffer || len(prs) > runPRs {
			break
		}
		if late(e, now) {
			n = i + 1
		}
	}
	return n
}

// job decides what each entry is worth, hands those that are worth something to
// the delivery and records what came of it. It returns how many of the entries it
// was about. If none that is to be told is late, those are the entries up to the
// first that is to be told, and otherwise those before the first that is on time
// with no late one to tell after it. So an entry on time goes in a message of its
// own unless it stands between two late ones. It returns errStop if the job has to
// be tried again, the delivery's own error if that is why, and records.ErrConflict
// if another copy has the destination.
func (w *Worker) job(ctx context.Context, l *lease, t *turn, entries []records.Entry, now time.Time) (n int, err error) {
	d := w.deliveries[t.to.Delivery]
	j := newJudge(w.Records, d, t.to)
	job := Job{Destination: t.to.Name}
	var ds []decision
	// first is the first entry to tell, and after the first that is to be told and
	// on time, since the last late one.
	first, after := -1, -1
	for i, e := range entries {
		it, why, err := j.decide(l.ctx, e)
		if err != nil && !neverDecided(err) {
			return 0, err
		}
		if it.Level == Tell {
			if first < 0 {
				first = i
			}
			switch it.Late = late(e, now); {
			case it.Late:
				job.Late, after = true, -1
			case after < 0:
				after = i
			}
		}
		ds = append(ds, decision{it, why, err})
	}
	switch {
	case job.Late && after >= 0:
		entries = entries[:after]
	case !job.Late && first >= 0:
		entries = entries[:first+1]
	}
	for i := range entries {
		if ds[i].item.Level != Nothing {
			job.Items = append(job.Items, ds[i].item)
		}
	}
	if len(job.Items) == 0 {
		if err := l.renew(); err != nil {
			return 0, err
		}
		if err := w.finish(l, j, entries, outcomes(entries, ds, nil)); err != nil {
			return 0, err
		}
		w.dropped(j, entries, ds)
		return len(entries), nil
	}
	if err := w.doubt(l.ctx, j, job); err != nil {
		return 0, err
	}
	if err := l.renew(); err != nil {
		return 0, err
	}
	if ctx.Err() != nil {
		return 0, errStop
	}
	w.trying(t.to)
	res := w.handle(ctx, d, job)
	if err := w.record(l, t, j, entries, ds, job, res); err != nil {
		return 0, err
	}
	w.dropped(j, entries, ds)
	return len(entries), nil
}

// decision is what an entry is worth: an item, and why it is not to be told, or
// the reason that it can never be decided.
type decision struct {
	item Item
	why  string
	err  error
}

// neverDecided says whether an entry can never be decided, because a record that
// it takes is damaged or the delivery fails.
func neverDecided(err error) bool {
	_, damaged := errors.AsType[*records.DamagedError](err)
	return damaged || errors.Is(err, errDelivery)
}

// dropped logs the entries of a finished job that its delivery was not to tell,
// and counts those that could not be decided.
func (w *Worker) dropped(j *judge, entries []records.Entry, ds []decision) {
	for i, e := range entries {
		switch d := ds[i]; {
		case d.err != nil:
			w.Log.Warn("notification", append(LogAttrs(e, j.repository(e.PR)), "outcome", "refused", "err", d.err)...)
			w.refused(e.Delivery, 1)
		case d.item.Level != Tell && e.Event != records.EventChanged:
			w.Log.Info("notification", append(LogAttrs(e, j.repository(e.PR)), "outcome", "not told: "+d.why)...)
		}
	}
}

// outcomes gives what to count each entry of a job as, or "" for one that is not
// counted. items are what came of the job's items, which are the entries worth
// something, in order: "told", "refused" or "".
func outcomes(entries []records.Entry, ds []decision, items []string) []string {
	all := make([]string, len(entries))
	for i, e := range entries {
		if ds[i].item.Level != Nothing {
			all[i], items = items[0], items[1:]
		}
		switch {
		case ds[i].err != nil:
			all[i] = "refused"
		case all[i] == "" && e.Event != records.EventChanged:
			all[i] = "not_told"
		}
	}
	return all
}

// refused counts entries that were refused and have left the queue.
func (w *Worker) refused(d records.DeliveryName, n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.health[d].refused += n
}

// doubt writes, before a job changes the state that posts show, that it is not
// known. A copy that stops after an edit, and an edit whose answer is lost, leave
// it so.
func (w *Worker) doubt(ctx context.Context, j *judge, job Job) error {
	for _, it := range job.Items {
		s := j.subjects[it.Entry.PR]
		if it.Shows == "" || it.Shows == it.State || s.stored.State == records.PostUnknown {
			continue
		}
		next := s.stored
		next.State = records.PostUnknown
		saved, err := w.Records.SaveShown(ctx, next)
		if err != nil {
			return err
		}
		s.stored = saved
	}
	return nil
}

// handle hands a job to its delivery, for jobLimit at most, or for stopLimit once
// PullCue is told to stop. A delivery that fails to build a message refuses it.
func (w *Worker) handle(ctx context.Context, d Delivery, job Job) (res Result) {
	limited, cancel := context.WithTimeout(context.WithoutCancel(ctx), jobLimit)
	defer cancel()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(stopLimit, cancel) })()
	defer func() {
		if p := recover(); p != nil {
			w.Log.Error("a delivery failed while it handled a job, which is dropped", "delivery", string(d.Name()), "to", job.Destination, "panic", p, "stack", string(debug.Stack()))
			res = Result{}
		}
		for i := len(res.Items); i < len(job.Items); i++ {
			res.Items = append(res.Items, noResult(job.Items[i]))
		}
	}()
	return d.Handle(limited, job)
}

// noResult is what became of an item that a delivery said nothing about.
func noResult(it Item) ItemResult {
	r := ItemResult{Outcome: Refused, Why: "the delivery gave no result", Notes: it.Notes, State: it.Shows}
	if it.Shows != it.State && it.Shows != "" {
		r.State = records.PostUnknown
	}
	if it.Level != Tell {
		r.Outcome = NothingToTell
	}
	return r
}

// record records the result of a job: what each destination has been told and
// shown first, and then the entries' deletion. If the job has to be tried again,
// no entry is deleted or recorded as told. ds are what the entries are worth.
func (w *Worker) record(l *lease, t *turn, j *judge, entries []records.Entry, ds []decision, job Job, res Result) error {
	again := res.Again || res.Err != nil
	// A failure of PullCue's own says nothing about the service.
	res.Again = res.Again && res.Err == nil
	refused := 0
	items := make([]string, len(job.Items))
	for i, it := range job.Items {
		s, r := j.subjects[it.Entry.PR], res.Items[i]
		if it.Entry.Event != records.EventOffer {
			s.handled = true
			s.shown.Notes = r.Notes
			if it.Entry.Account == 0 {
				s.shown.State = r.State
			}
		}
		if again {
			continue
		}
		switch {
		case r.Outcome == Refused:
			refused++
			w.Log.Warn("notification", append(LogAttrs(it.Entry, it.PR.Repository), "outcome", "refused", "err", r.Why)...)
			items[i] = "refused"
		case it.Level == Tell && r.Outcome == Told:
			s.shown = tell(s.shown, it)
			if r.Approved {
				s.shown = tellApproval(s.shown, it)
			}
			w.Log.Info("notification", append(LogAttrs(it.Entry, it.PR.Repository), "outcome", "told", "late", it.Late)...)
			items[i] = "told"
		case it.Level == Tell:
			w.Log.Info("notification", append(LogAttrs(it.Entry, it.PR.Repository), "outcome", "nothing to tell")...)
		}
	}
	w.observe(t, res, refused > 0)
	if res.Sent {
		l.notBefore(between)
	}
	if again {
		// What the job did is recorded before the try is counted. A try that did
		// something leaves less to do, so it counts as the first that failed.
		if err := w.saveShown(l.ctx, j); err != nil {
			w.Log.Warn("could not record what a destination is shown", "to", t.to.Name, "err", err)
		} else if res.Reached {
			l.done()
		}
		switch {
		case res.Again && res.Wait > 0:
			l.notBefore(res.Wait)
		case res.Again:
			l.failed()
		}
		if res.Again {
			w.Log.Warn("a destination could not be told; trying again", "delivery", string(t.to.Delivery), "to", t.to.Name, "entries", len(entries), "fails", l.rec.Fails, "err", res.Why)
		}
		return cmp.Or(res.Err, errStop)
	}
	if err := w.finish(l, j, entries, outcomes(entries, ds, items)); err != nil {
		return err
	}
	w.refused(t.to.Delivery, refused)
	return nil
}

// observe takes a job's result into what is known of the delivery's service. A
// probe that finds the service working goes on as any other turn does.
func (w *Worker) observe(t *turn, res Result, refused bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	h := w.health[t.to.Delivery]
	delete(h.trying, t.to)
	if h.observe(res, refused, t.probe, w.Now()) {
		w.wake()
	}
	if res.Reached || refused {
		t.probe = false
	}
}

// finish records what the destination has been told and shown, and then deletes
// a job's entries. Each is counted as its outcome once it has gone, so that a
// failure on the way neither misses one nor counts one twice. The tries that
// failed before count no longer.
func (w *Worker) finish(l *lease, j *judge, entries []records.Entry, outcomes []string) error {
	if err := w.saveShown(l.ctx, j); err != nil {
		return err
	}
	for i, e := range entries {
		if s := j.subjects[e.PR]; s != nil && s.stored.Stored() && s.stored.Life == e.Life && (!s.found || s.pr.Life != e.Life) {
			// It was made for a record that has gone, by a copy that stopped before
			// it could find that out.
			if err := w.Records.DeleteShown(l.ctx, s.stored); err != nil {
				return err
			}
			s.stored = records.Shown{}
		}
		if err := w.Records.DeleteEntry(l.ctx, e); err != nil {
			return err
		}
		if outcomes[i] != "" {
			w.count(e, outcomes[i])
		}
	}
	l.done()
	return nil
}

// saveShown writes what a destination has been told and shown about each pull
// request that a job handled, if that has changed. If it cannot be written for one,
// it is for the others all the same, because the message that told them has gone.
// Only a data store that fails twice ends that. Its failure is the error rather
// than a conflict, so that the message waits before it goes again.
func (w *Worker) saveShown(ctx context.Context, j *judge) error {
	var conflict, failure error
	for _, ref := range j.order {
		s := j.subjects[ref]
		if !s.handled || sameShown(s.stored, s.shown) {
			continue
		}
		switch err := w.saveSubject(ctx, ref, s); {
		case err == nil:
		case errors.Is(err, records.ErrConflict):
			conflict = err
		case failure != nil:
			return failure
		default:
			failure = err
		}
	}
	return cmp.Or(failure, conflict)
}

func (w *Worker) saveSubject(ctx context.Context, ref records.PRRef, s *subject) error {
	// The version is that of the last write, which doubt may have made.
	next := s.stored
	next.Life, next.Told, next.State, next.Rule, next.Notes = s.shown.Life, s.shown.Told, s.shown.State, s.shown.Rule, s.shown.Notes
	saved, err := w.Records.SaveShown(ctx, next)
	if err != nil {
		return fmt.Errorf("recording what a destination was shown: %w", err)
	}
	created := !s.stored.Stored()
	s.stored = saved
	if !created {
		return nil
	}
	// The repository may have left the installation since the pull request's
	// record was read, and then nothing else deletes this one.
	pr, found, err := w.Records.PR(ctx, ref)
	if err != nil {
		return err
	}
	if !found || pr.Life != saved.Life {
		if err := w.Records.DeleteShown(ctx, saved); err != nil {
			return err
		}
		s.stored = records.Shown{}
	}
	return nil
}

// sameShown says whether two shown records say the same. A record that says
// nothing is the same as none.
func sameShown(a, b records.Shown) bool {
	says := func(s records.Shown) bool { return len(s.Told) > 0 || s.State != "" || len(s.Notes) > 0 }
	if !says(b) && (!a.Stored() || !says(a)) {
		return true
	}
	return a.Life == b.Life && a.State == b.State && a.Rule == b.Rule && slices.Equal(a.Told, b.Told) &&
		(len(a.Notes) == 0 && len(b.Notes) == 0 || reflect.DeepEqual(a.Notes, b.Notes))
}

// diagnose asks a delivery what is wrong with its service, if its sends fail and
// it has not been asked for a while.
func (w *Worker) diagnose(ctx context.Context, name records.DeliveryName) {
	w.mu.Lock()
	h := w.health[name]
	ask := ctx.Err() == nil && h.diagnose(w.Now())
	since, answer := h.since, h.answer
	w.mu.Unlock()
	if !ask {
		return
	}
	limited, cancel := context.WithTimeout(ctx, diagnoseLimit)
	defer cancel()
	found := w.askWhy(limited, name)
	w.Log.Warn("messages cannot be sent", "delivery", string(name), "since", since, "last_answer", answer, "diagnosis", found)
	w.mu.Lock()
	defer w.mu.Unlock()
	if h.fails > 0 {
		h.diagnosis = found
	}
}

// askWhy asks a delivery what is wrong with its service.
func (w *Worker) askWhy(ctx context.Context, name records.DeliveryName) (found string) {
	defer func() {
		if p := recover(); p != nil {
			w.Log.Error("a delivery failed while it looked for what is wrong", "delivery", string(name), "panic", p, "stack", string(debug.Stack()))
			found = "not known"
		}
	}()
	return w.deliveries[name].Diagnose(ctx)
}
