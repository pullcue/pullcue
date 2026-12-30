// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package alerts tells whoever runs PullCue, in one channel or one direct
// message on the chat platform, when something is wrong with the deployment,
// and edits that message when it is over.
//
// Every copy of PullCue checks. What they must agree on is in the store: a
// message is claimed there before it is sent, so that one problem makes one
// message however many copies see it and however often they restart.
package alerts

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
)

const (
	// Interval is how often a check runs after the first.
	Interval = 5 * time.Minute
	// ResolveWait is how long a problem must have been gone before its alert
	// says so. It is one and a half intervals, so that the second check after
	// the one that first missed it is never a hair too early.
	ResolveWait = Interval * 3 / 2
	// Recent is how lately a timed check must have read the deployment's
	// problems for another copy's not to. It is half the interval,
	// so that a copy's own last check never counts.
	Recent = Interval / 2
	// ClaimPending is how long a message that is claimed and not yet sent is
	// taken to be on its way. It is longer than sendLimit and recordLimit
	// together.
	ClaimPending = time.Minute
	// StoppedAfter is how long there may be no check before PullCue is taken
	// to have stopped: one copy, for an alert about its own socket, or every
	// copy, for a problem that has yet to last.
	StoppedAfter = 3 * Interval

	// sendLimit is how long claiming and sending a message may take, or
	// editing one, or joining the channel. With recordLimit it is less than
	// the 30 seconds that Kubernetes gives a pod to stop.
	sendLimit = 15 * time.Second
	// recordLimit is how long storing what became of a message may take. It
	// has its own limit, so that a chat platform that did not answer within
	// sendLimit cannot leave a claim behind.
	recordLimit = 5 * time.Second
)

// SocketKey is the key of the one problem that is a copy's own: its
// connection to the chat platform. Every other is the deployment's.
const SocketKey = "socket"

// helloName stands in for a problem's key where the first message is logged.
const helloName = "first-message"

// Problem is something wrong with the deployment, or with this copy of
// PullCue, at the time of a check.
type Problem struct {
	// Key names the kind of problem. There is at most one of each.
	Key string
	// Level is the first word of the alert: Error or Warning.
	Level string
	Title string
	// Lines say what is wrong and what to do. Text between backticks is
	// shown as code, and a web address as a link.
	Lines []string
	// Wait is how long the problem must last before it is told of. Zero
	// tells of it at once.
	Wait time.Duration
}

// Reading is what reading the deployment's problems found.
type Reading struct {
	// Present are the problems there are now, and Unknown the keys of those
	// that could not be judged. Any other is absent.
	Present []Problem
	Unknown []string
	// Whole is whether another copy could settle no more: nothing is unknown
	// because a fact could not be read, or only because this copy has just
	// started. A problem can be unknown in a whole reading, when what was read does
	// not settle it for any copy.
	Whole bool
}

// Destination is where alerts go. One of the two is set.
type Destination struct {
	Channel chat.Channel
	// User gets direct messages.
	User chat.User
}

// id names the destination, in the log and for its first message.
func (d Destination) id() string { return cmp.Or(d.Channel.ID, d.User.ID) }

// Failure is something that kept PullCue from posting alerts.
type Failure struct {
	At     time.Time
	Reason string
}

// Deps is what a Runner is built from.
type Deps struct {
	Records   *records.DB
	Sender    chat.Sender
	Directory chat.Directory
	To        Destination
	// Deployment reads the deployment's problems. It bounds its own time.
	Deployment func(ctx context.Context) Reading
	// Socket judges this copy's connection to the chat platform. Its
	// problem's key is SocketKey. ok is false if there is none.
	Socket func() (p Problem, ok bool)
	// Name and Started are this copy's name and when it started.
	Name    string
	Started time.Time
	// Version is PullCue's, and Host the host of its base URL.
	Version string
	Host    string
	Now     func() time.Time
	Log     *slog.Logger
}

// Runner runs the checks. Its checks must not overlap.
//
// It keeps in memory only what this copy has seen for itself, to save asking
// again. Losing it costs a call and never sends a message twice.
type Runner struct {
	Deps
	me records.AlertOwner
	// member is whether this copy has seen the bot in the channel, and
	// greeted whether it has seen that the first message was sent.
	member, greeted bool

	mu sync.Mutex
	// joinFailed and postFailed are the last attempt to join the channel and
	// to post in it, if they failed.
	joinFailed, postFailed *Failure
}

// NewRunner returns a Runner.
func NewRunner(d Deps) *Runner {
	return &Runner{Deps: d, me: records.AlertOwner{Name: d.Name, Started: d.Started}}
}

// LastFailure returns what kept this copy from posting the last time it
// tried, and false if nothing did. It may be called during a check.
func (r *Runner) LastFailure() (Failure, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Not being in the channel is why a post failed, if both did.
	if f := cmp.Or(r.joinFailed, r.postFailed); f != nil {
		return *f, true
	}
	return Failure{}, false
}

// Check is the check at startup. It joins the channel and sends the first
// message if that is needed, reads every problem there is, and sends and
// resolves alerts. It returns an error only for the store: a message that
// could not be sent is logged, and the next check tries again.
func (r *Runner) Check(ctx context.Context) error { return r.check(ctx, true) }

// TimedCheck is the check a timer runs. It is Check, with two differences.
// It does not read the deployment's problems if another copy's timed check
// has just read them all, and then leaves their alerts alone. And only it
// tells of a problem that has to last, since at startup GitHub has not yet been
// asked to send the newest webhook again.
func (r *Runner) TimedCheck(ctx context.Context) error { return r.check(ctx, false) }

func (r *Runner) check(ctx context.Context, first bool) error {
	r.join(ctx)
	if first {
		r.logOn(ctx)
	}
	errs := []error{r.hello(ctx)}

	f, err := r.read(ctx, first)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	stored, err := r.Records.Alerts(ctx)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("reading the alerts: %w", err))...)
	}

	recs := make(map[string]*records.Alert, len(stored))
	for i := range stored {
		recs[stored[i].Key] = &stored[i]
	}
	for _, p := range f.Present {
		errs = append(errs, r.act(ctx, p, present, recs[p.Key], f.since, first))
		delete(recs, p.Key)
	}
	// What is left was not found. Alerts are in order of key.
	for _, a := range stored {
		if recs[a.Key] != nil {
			errs = append(errs, r.act(ctx, Problem{Key: a.Key}, f.missing(a.Key), &a, f.since, first))
		}
	}
	return errors.Join(errs...)
}

// findings are what a check found.
type findings struct {
	Reading
	// skipped is true if the deployment's problems were not read.
	skipped bool
	// since is when PullCue last started after a stop, as the alert-check
	// record says.
	since time.Time
}

// missing is the state of a problem that is not among those present.
func (f findings) missing(key string) state {
	if key != SocketKey && (f.skipped || slices.Contains(f.Unknown, key)) {
		return unknown
	}
	return absent
}

// read reads the problems: the deployment's, unless this is a timed check
// and another has just read them all, and this copy's own.
func (r *Runner) read(ctx context.Context, first bool) (findings, error) {
	last, found, err := r.Records.AlertCheck(ctx)
	if err != nil {
		return findings{}, fmt.Errorf("reading the alert-check record: %w", err)
	}
	f := findings{since: last.Since}
	if !found || r.me.Started.Sub(last.FinishedAt) >= StoppedAfter {
		// Nothing had checked for a while when this copy started. That is
		// kept in the record, so that a copy that started at the same time
		// and comes to the record second knows it too.
		f.since = r.me.Started
	}
	// A time ahead of this copy's clock says nothing.
	age := r.Now().Sub(last.FinishedAt)
	f.skipped = !first && found && last.Complete && age >= 0 && age < Recent
	if !f.skipped {
		f.Reading = r.Deployment(ctx)
		// A first check does not tell of a problem that has to last. If it
		// let others skip theirs, a copy that keeps crashing could silence
		// them all.
		c := records.AlertCheck{FinishedAt: r.Now(), Complete: f.Whole && !first, Since: f.since}
		if err := r.Records.PutAlertCheck(ctx, c); err != nil {
			return findings{}, fmt.Errorf("writing the alert-check record: %w", err)
		}
	}
	if p, ok := r.Socket(); ok {
		f.Present = append(slices.Clip(f.Present), p)
	}
	return f, nil
}

// act does what decide says about one kind of problem. Every write carries
// the version the record was read at. A conflict means that another copy
// acted on it first, and this one then does nothing more.
func (r *Runner) act(ctx context.Context, p Problem, st state, rec *records.Alert, since time.Time, first bool) error {
	if err := ctx.Err(); err != nil {
		// PullCue is stopping. What has begun is finished, and nothing new
		// is begun.
		return err
	}
	a, do := decide(question{key: p.Key, state: st, wait: p.Wait, record: rec, now: r.Now(), me: r.me, since: since, first: first})
	var err error
	switch do {
	case create:
		if a, err = r.Records.CreateAlert(ctx, a); err == nil && p.Wait <= 0 {
			err = r.raise(ctx, a, p)
		}
	case write:
		_, err = r.Records.PutAlert(ctx, a)
	case raise:
		err = r.raise(ctx, a, p)
	case settle, finish:
		err = r.resolve(ctx, a, do == settle)
	case clearIt:
		err = r.Records.ClearAlert(ctx, a)
	}
	if err != nil && !errors.Is(err, records.ErrConflict) {
		return fmt.Errorf("the alert %s: %w", p.Key, err)
	}
	return nil
}

// limited returns a context that a shutdown does not cancel, with a limit of
// its own, for work that must not be left half done.
func limited(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), limit)
}

// raise claims an alert's message, sends it and stores its reference. If it
// cannot be sent, the claim is given up, so that the next check tries again.
func (r *Runner) raise(ctx context.Context, a records.Alert, p Problem) error {
	sendCtx, cancel := limited(ctx, sendLimit)
	defer cancel()
	claim := a
	claim.ClaimedAt = r.Now()
	claim.Level, claim.Title, claim.Lines, claim.Footer = p.Level, p.Title, p.Lines, footer(r.Version, r.Host)
	claim, err := r.Records.PutAlert(sendCtx, claim)
	if err != nil {
		return err
	}
	ref, sendErr := r.send(sendCtx, p.Key, alertMessage(claim))

	ctx, cancelRecord := limited(ctx, recordLimit)
	defer cancelRecord()
	if sendErr != nil {
		a.Version = claim.Version
		if _, err := r.Records.PutAlert(ctx, a); err != nil {
			return fmt.Errorf("giving up the claim on a message that was not sent: %w", err)
		}
		return nil
	}
	r.Log.Info("alert raised", "alert", p.Key)
	claim.Ref = ref
	if _, err := r.Records.PutAlert(ctx, claim); err != nil {
		r.Log.Error("an alert was sent but could not be stored, so it will not be marked as resolved", "alert", p.Key, "err", err)
	}
	return nil
}

// send sends a message to the destination. A failure is logged and kept for
// LastFailure.
func (r *Runner) send(ctx context.Context, key string, msg chat.Message) (chat.MessageRef, error) {
	var ref chat.MessageRef
	var err error
	if r.To.Channel.ID != "" {
		ref, err = r.Sender.Post(ctx, r.To.Channel, msg)
	} else {
		ref, err = r.Sender.DM(ctx, r.To.User, msg)
	}
	if err != nil {
		r.Log.Warn("could not send an alert", "alert", key, "err", err)
		if chat.IsPermanent(err) {
			// The bot may have been removed from the channel, so the next
			// check asks again.
			r.member = false
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.postFailed = &Failure{At: r.Now(), Reason: err.Error()}
		return "", err
	}
	r.joinFailed, r.postFailed = nil, nil
	return ref, nil
}

// resolve edits an alert's message to say that its problem is over, and
// clears the alert. With store, the record does not say so yet, and that is
// written first. From then on every copy writes the same message, and none
// takes the alert for an open one, even if the problem comes back or this
// copy stops before it is done.
func (r *Runner) resolve(ctx context.Context, a records.Alert, store bool) error {
	editCtx, cancel := limited(ctx, sendLimit)
	defer cancel()
	if store {
		var err error
		if a, err = r.Records.PutAlert(editCtx, a); err != nil {
			return err
		}
	}
	editErr := r.Sender.Edit(editCtx, a.Ref, alertMessage(a))
	if editErr != nil && !chat.IsPermanent(editErr) {
		r.Log.Warn("could not mark an alert as resolved in its message; trying again", "alert", a.Key, "err", editErr)
		return nil
	}

	ctx, cancelRecord := limited(ctx, recordLimit)
	defer cancelRecord()
	if err := r.Records.ClearAlert(ctx, a); err != nil {
		return err
	}
	if editErr != nil {
		r.Log.Warn("alert resolved, but its message could not be changed to say so", "alert", a.Key, "err", editErr)
		return nil
	}
	r.Log.Info("alert resolved", "alert", a.Key)
	return nil
}

// join brings the bot into the channel, unless this copy has seen it there.
// If the platform cannot tell whether it is there, PullCue goes on as if it
// is, and the next check asks again.
func (r *Runner) join(ctx context.Context) {
	c := r.To.Channel
	if c.ID == "" || r.member {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, sendLimit)
	defer cancel()
	in, err := r.Directory.CanPost(ctx, c)
	if err != nil {
		r.Log.Warn("could not check that PullCue is in the alerts channel; going on as if it is", "channel", c.ID, "err", err)
		return
	}
	if !in {
		err = r.Directory.Join(ctx, c)
	}
	r.member = err == nil
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil {
		r.joinFailed = nil
		return
	}
	r.Log.Warn("could not join the alerts channel", "channel", c.ID, "err", err)
	r.joinFailed = &Failure{At: r.Now(), Reason: fmt.Sprintf("PullCue could not join the alerts channel %s: %v", c.ID, err)}
}

// logOn logs where alerts go: whether the bot is in the channel, or the name of
// the user. If the platform cannot give the name, the ID stands alone.
func (r *Runner) logOn(ctx context.Context) {
	if r.To.Channel.ID != "" {
		r.Log.Info("alerts are on and go to this channel", "channel", r.To.Channel.ID, "joined", r.member)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, sendLimit)
	defer cancel()
	attrs := []any{"chat_user", r.To.User.ID}
	if name, err := r.Directory.Handle(ctx, r.To.User); err == nil && name != r.To.User.ID {
		attrs = append(attrs, "name", name)
	}
	r.Log.Info("alerts are on and go to this person", attrs...)
}

// hello sends the destination its first message, unless it has had it. It is
// claimed, sent and given up as an alert is.
func (r *Runner) hello(ctx context.Context) error {
	if r.greeted {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	sendCtx, cancel := limited(ctx, sendLimit)
	defer cancel()
	claimed, err := r.Records.ClaimAlertHello(sendCtx, r.To.id())
	if err != nil {
		return fmt.Errorf("claiming the first message: %w", err)
	}
	if claimed {
		if _, err := r.send(sendCtx, helloName, helloMessage(r.Version, r.Host)); err != nil {
			ctx, cancelRecord := limited(ctx, recordLimit)
			defer cancelRecord()
			if err := r.Records.ReleaseAlertHello(ctx, r.To.id()); err != nil {
				return fmt.Errorf("giving up the claim on the first message: %w", err)
			}
			return nil
		}
	}
	r.greeted = true
	return nil
}
