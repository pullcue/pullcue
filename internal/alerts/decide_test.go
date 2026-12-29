// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package alerts

import (
	"reflect"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/records"
)

// t0 is when the copies of most tests started.
var t0 = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

func TestDecide(t *testing.T) {
	const wait = 7*time.Minute + 30*time.Second
	now := t0.Add(10 * time.Hour)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	me := records.AlertOwner{Name: "me", Started: t0}
	other := records.AlertOwner{Name: "other", Started: t0}

	seen := func(d time.Duration) records.Alert { return records.Alert{Key: "k", FirstSeen: ago(d), Version: "v"} }
	with := func(a records.Alert, change func(*records.Alert)) records.Alert { change(&a); return a }
	claimed := func(d time.Duration) records.Alert {
		return with(seen(time.Hour), func(a *records.Alert) { a.ClaimedAt = ago(d) })
	}
	posted := with(claimed(50*time.Minute), func(a *records.Alert) { a.Ref = "C1/1" })
	gone := func(d time.Duration) records.Alert {
		return with(posted, func(a *records.Alert) { a.GoneSince = ago(d) })
	}
	settled := with(gone(wait), func(a *records.Alert) { a.Resolution = "Resolved at `2026-12-18 20:00 UTC`, after 50 minutes." })
	socket := func(a records.Alert, o records.AlertOwner, seen time.Duration) records.Alert {
		a.Key, a.Owner, a.OwnerSeen = SocketKey, o, ago(seen)
		return a
	}
	none := records.Alert{}

	for _, tc := range []struct {
		name   string
		record records.Alert // none if it has no key
		state  state
		wait   time.Duration
		first  bool
		want   records.Alert
		do     action
	}{
		{"any, unknown", posted, unknown, 0, false, none, leave},
		{"settled, unknown", settled, unknown, 0, false, none, leave},
		{"none, unknown", none, unknown, 0, false, none, leave},
		{"none, absent", none, absent, 0, false, none, leave},
		{"none, present", none, present, wait, false, records.Alert{Key: "k", FirstSeen: now}, create},
		{"none, present, first check", none, present, wait, true, records.Alert{Key: "k", FirstSeen: now}, create},

		{"not posted, present, too soon", seen(wait - 1), present, wait, false, seen(wait - 1), leave},
		{"not posted, present, has lasted", seen(wait), present, wait, false, seen(wait), raise},
		{"not posted, present, waits for nothing", seen(0), present, 0, false, seen(0), raise},
		{"not posted, present, has lasted, first check", seen(wait), present, wait, true, seen(wait), leave},
		{"not posted, present, waits for nothing, first check", seen(wait), present, 0, true, seen(wait), raise},
		{"not posted, present, seen before the stop", seen(11 * time.Hour), present, wait, false, seen(0), write},
		{"not posted, present, seen before the stop, first check", seen(11 * time.Hour), present, wait, true, seen(0), write},
		{"not posted, present, seen before the stop, waits for nothing", seen(11 * time.Hour), present, 0, false, seen(11 * time.Hour), raise},
		{"posted, present, seen before the stop", with(posted, func(a *records.Alert) { a.FirstSeen = ago(11 * time.Hour) }), present, wait, false, with(posted, func(a *records.Alert) { a.FirstSeen = ago(11 * time.Hour) }), leave},
		{"not posted, absent", seen(wait), absent, 0, false, seen(wait), clearIt},

		{"posted, present", posted, present, wait, false, posted, leave},
		{"posted, present, first check", posted, present, wait, true, posted, leave},
		{"posted, present again", gone(wait), present, wait, false, posted, write},
		{"posted, absent", posted, absent, 0, false, gone(0), write},
		{"posted, absent for less than the wait", gone(wait - 1), absent, 0, false, gone(wait - 1), leave},
		{"posted, absent for the wait", gone(wait), absent, 0, false, settled, settle},
		{"settled, absent", settled, absent, 0, false, settled, finish},
		{"settled, present again", settled, present, wait, false, settled, finish},

		{"claimed just now, present", claimed(time.Minute - 1), present, wait, false, claimed(time.Minute - 1), leave},
		{"claimed just now, absent", claimed(time.Minute - 1), absent, 0, false, claimed(time.Minute - 1), leave},
		{"claimed by a clock ahead, absent", claimed(-time.Minute), absent, 0, false, claimed(-time.Minute), leave},
		{"claimed long ago, present", claimed(time.Minute), present, wait, false, claimed(time.Minute), leave},
		{"claimed long ago, present, first check", claimed(time.Minute), present, wait, true, claimed(time.Minute), leave},
		{"claimed long ago, absent", claimed(time.Minute), absent, 0, false, claimed(time.Minute), clearIt},

		{"socket: own, present", socket(posted, me, 5*time.Minute), present, 0, false, socket(posted, me, 0), write},
		{"socket: own, not posted", socket(seen(time.Minute), me, 5*time.Minute), present, 0, false, socket(seen(time.Minute), me, 0), raise},
		{"socket: own, absent", socket(posted, me, 5*time.Minute), absent, 0, false, socket(gone(0), me, 0), write},
		{"socket: own, absent for less than the wait", socket(gone(5*time.Minute), me, 5*time.Minute), absent, 0, false, socket(gone(5*time.Minute), me, 0), write},
		{"socket: own, absent for the wait", socket(gone(wait), me, 5*time.Minute), absent, 0, false, socket(settled, me, 0), settle},
		{"socket: another's, absent here", socket(posted, other, 15*time.Minute-1), absent, 0, false, socket(posted, other, 15*time.Minute-1), leave},
		{"socket: another's, present here", socket(gone(wait), other, 15*time.Minute-1), present, 0, false, socket(gone(wait), other, 15*time.Minute-1), leave},
		{"socket: another's, not posted", socket(seen(time.Hour), other, 5*time.Minute), present, 0, false, socket(seen(time.Hour), other, 5*time.Minute), leave},
		{"socket: of one that stopped, not posted", socket(seen(time.Hour), other, 15*time.Minute), present, 0, false, socket(seen(time.Hour), other, 15*time.Minute), clearIt},
		{"socket: of one that stopped, present here", socket(posted, other, 15*time.Minute), present, 0, false, socket(gone(0), other, 15*time.Minute), write},
		{"socket: of one that stopped, gone for the wait", socket(gone(wait), other, 30*time.Minute), absent, 0, false,
			with(socket(settled, other, 30*time.Minute), func(a *records.Alert) {
				a.Resolution += " The copy that reported this has stopped."
			}), settle},
		{"socket: of this copy's last run", socket(posted, records.AlertOwner{Name: "me", Started: t0.Add(-time.Hour)}, 15*time.Minute), present, 0, true,
			socket(gone(0), records.AlertOwner{Name: "me", Started: t0.Add(-time.Hour)}, 15*time.Minute), write},
	} {
		q := question{key: "k", state: tc.state, wait: tc.wait, now: now, me: me, since: t0, first: tc.first}
		if tc.record.Key != "" {
			q.key, q.record = tc.record.Key, &tc.record
		}
		before := tc.record
		got, do := decide(q)
		if do != tc.do || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %d %+v\nwant %d %+v", tc.name, do, got, tc.do, tc.want)
		}
		if !reflect.DeepEqual(tc.record, before) {
			t.Errorf("%s: the record given was changed", tc.name)
		}
	}

	// A new record of the socket's problem belongs to the copy that makes it.
	got, do := decide(question{key: SocketKey, state: present, now: now, me: me})
	if want := (records.Alert{Key: SocketKey, FirstSeen: now, Owner: me, OwnerSeen: now}); do != create || !reflect.DeepEqual(got, want) {
		t.Errorf("a new socket record: %d %+v", do, got)
	}
}
