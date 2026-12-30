// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package alerts

import (
	"time"

	"github.com/pullcue/pullcue/internal/records"
)

// state is what a check found out about one kind of problem.
type state int

const (
	// unknown means the check could not judge it. It is neither new nor over.
	unknown state = iota
	// absent means there is no such problem.
	absent
	// present means there is.
	present
)

// action is what to do about one kind of problem.
type action int

const (
	// leave does nothing.
	leave action = iota
	// create stores a new record. If the problem waits for nothing, it is
	// then raised.
	create
	// write stores the changed record.
	write
	// raise claims the message and sends it.
	raise
	// settle stores the changed record, which now says that the problem is
	// over, and then does what finish does.
	settle
	// finish edits the message to say that the problem is over, and clears
	// the record.
	finish
	// clearIt clears the record, which has no message.
	clearIt
)

// question is what decide answers.
type question struct {
	key   string
	state state
	// wait is how long the problem must last, if it is present.
	wait time.Duration
	// record is the problem's record, and nil if there is none.
	record *records.Alert
	now    time.Time
	// me is this copy of PullCue, and first is true in its first check.
	me    records.AlertOwner
	first bool
	// since is when PullCue last started after a stop.
	since time.Time
}

// decide says what to do about one kind of problem, and gives the record to
// do it with.
func decide(q question) (records.Alert, action) {
	if q.state == unknown {
		return records.Alert{}, leave
	}
	if q.record == nil {
		if q.state == absent {
			return records.Alert{}, leave
		}
		a := records.Alert{Key: q.key, FirstSeen: q.now}
		if q.key == SocketKey {
			a.Owner, a.OwnerSeen = q.me, q.now
		}
		return a, create
	}

	a, st, keep, stopped := *q.record, q.state, leave, false
	if q.key == SocketKey {
		if a.Owner.Equal(q.me) {
			// Other copies go by this to tell that this one is running, so
			// it is written even when nothing else changes.
			a.OwnerSeen, keep = q.now, write
		} else {
			// What this copy knows of its own socket says nothing about
			// another's. The record stands until its owner has stopped.
			if q.now.Sub(a.OwnerSeen) < StoppedAfter {
				return a, leave
			}
			st, stopped = absent, true
		}
	}

	switch {
	case a.Resolution != "":
		// The message may say already that the problem is over, so this must
		// be finished even if the problem is back. It is then a new one.
		return a, finish
	case a.Ref != "" && st == present:
		if a.GoneSince.IsZero() {
			return a, keep
		}
		a.GoneSince = time.Time{}
		return a, write
	case a.Ref != "":
		if a.GoneSince.IsZero() {
			a.GoneSince = q.now
			return a, write
		}
		if q.now.Sub(a.GoneSince) < ResolveWait {
			return a, keep
		}
		a.Resolution = resolution(a.ClaimedAt, q.now, stopped)
		return a, settle
	case !a.ClaimedAt.IsZero():
		// Claimed, with no message. Either a copy is sending it now, or one
		// was stopped before it could say that it had. It is not sent again,
		// since it may have gone.
		if q.now.Sub(a.ClaimedAt) < ClaimPending {
			return a, leave
		}
		if st == absent {
			return a, clearIt
		}
		return a, keep
	case st == absent:
		return a, clearIt
	case q.wait > 0 && a.FirstSeen.Before(q.since):
		// It may have been put right while PullCue was stopped, so it has to
		// last from now.
		a.FirstSeen = q.now
		return a, write
	case q.wait > 0 && (q.first || q.now.Sub(a.FirstSeen) < q.wait):
		// In the first check, what was read may be from before the start, and
		// GitHub has not yet been asked to send the newest webhook again.
		return a, keep
	}
	return a, raise
}
