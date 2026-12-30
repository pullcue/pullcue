// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package poll

import (
	"errors"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
)

var t0 = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

// at is a time some minutes after t0.
func at(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }

func TestReservedUntil(t *testing.T) {
	reset := at(40)
	for _, tt := range []struct {
		name             string
		remaining, total int
		want             time.Time
	}{
		{"plenty left", 4000, 5000, at(0)},
		{"a fifth left", 1000, 5000, at(0)},
		{"less than a fifth left", 999, 5000, reset},
		{"less than a fifth of a larger allowance", 2999, 15000, reset},
		{"none left", 0, 5000, reset},
		{"no total given", 0, 0, at(0)},
	} {
		l := githubapp.Limit{Installation: 7, Remaining: tt.remaining, Total: tt.total, Reset: reset}
		if got := reservedUntil(l, at(0)); !got.Equal(tt.want) {
			t.Errorf("%s: until %v, want %v", tt.name, got, tt.want)
		}
	}
}

// checkWaits checks until when an installation waits, and why. A zero time is
// for one that does not wait.
func checkWaits(t *testing.T, a *Allowances, installation int64, now time.Time, why Reason, until time.Time) {
	t.Helper()
	w := a.Held(installation, now)
	if until.IsZero() {
		if w != nil {
			t.Errorf("installation %d waits at %v: %v", installation, now, w)
		}
		return
	}
	if w == nil || w.Why != why || !w.Until.Equal(until) {
		t.Errorf("installation %d at %v: %+v, want it to wait until %v for the reason %d", installation, now, w, until, why)
	}
}

func TestTheReserve(t *testing.T) {
	a := NewAllowances()
	limit := func(installation int64, resource string, remaining int, reset time.Time) {
		a.Observe(githubapp.Limit{Installation: installation, Resource: resource, Remaining: remaining, Total: 5000, Reset: reset})
	}
	checkWaits(t, a, 7, at(0), 0, time.Time{})
	limit(7, "core", 900, at(40))
	limit(7, "graphql", 4000, at(50))
	checkWaits(t, a, 7, at(0), Reserved, at(40))
	checkWaits(t, a, 8, at(0), 0, time.Time{})

	// Both allowances count, and the later one holds.
	limit(7, "graphql", 900, at(50))
	checkWaits(t, a, 7, at(0), Reserved, at(50))
	limit(7, "core", 4000, at(40))
	checkWaits(t, a, 7, at(0), Reserved, at(50))
	// The latest answer counts, also if it says that more are left.
	limit(7, "graphql", 1100, at(50))
	checkWaits(t, a, 7, at(0), 0, time.Time{})

	limit(7, "graphql", 0, at(50))
	checkWaits(t, a, 7, at(50).Add(-time.Second), Reserved, at(50))
	checkWaits(t, a, 7, at(50), 0, time.Time{})
}

func TestRefusals(t *testing.T) {
	a := NewAllowances()
	refuse := func(now, named time.Time) {
		t.Helper()
		err := a.note(7, &githubapp.Error{Status: 429, RateLimited: true, LimitedUntil: named}, now)
		if _, ok := errors.AsType[*WaitError](err); !ok {
			t.Fatalf("a refusal is noted as %v", err)
		}
	}
	// GitHub names no time, which githubapp gives as a minute after the answer. The
	// calls made at the same time are refused with it, and count as one refusal.
	for range 4 {
		refuse(at(0), at(1))
	}
	checkWaits(t, a, 7, at(0), Refused, at(1))
	checkWaits(t, a, 8, at(0), 0, time.Time{})
	checkWaits(t, a, 7, at(1), 0, time.Time{})

	// Refused again after each wait, it doubles.
	now := at(1)
	for _, minutes := range []int{2, 4, 8, 15, 15} {
		refuse(now, now.Add(time.Minute))
		until := now.Add(time.Duration(minutes) * time.Minute)
		checkWaits(t, a, 7, now, Refused, until)
		// Nothing that ends meanwhile takes the hold away.
		a.Passed(7, now.Add(time.Second))
		checkWaits(t, a, 7, until.Add(-time.Second), Refused, until)
		now = until
	}
	// GitHub's time counts if it is later.
	refuse(now, now.Add(50*time.Minute))
	checkWaits(t, a, 7, now, Refused, now.Add(50*time.Minute))
	// A refusal at the same time that names an earlier one does not bring it forward.
	refuse(now, now.Add(time.Minute))
	checkWaits(t, a, 7, now, Refused, now.Add(50*time.Minute))
	now = now.Add(50 * time.Minute)

	// After calls that were not refused it is the first again.
	a.Passed(7, now)
	refuse(now, now.Add(time.Minute))
	checkWaits(t, a, 7, now, Refused, now.Add(time.Minute))
}

func TestSuspension(t *testing.T) {
	a := NewAllowances()
	gitHubs := &githubapp.Error{Status: 403, Message: "This installation has been suspended"}
	for _, now := range []time.Time{at(0), at(15)} {
		// Two calls that were made at the same time are answered alike.
		for range 2 {
			err := a.note(7, gitHubs, now)
			if err == nil || err.Error() != gitHubs.Error() {
				t.Errorf("noted as %v, want GitHub's answer", err)
			}
			if w, ok := errors.AsType[*WaitError](err); !ok || w.Again != now.After(at(0)) {
				t.Errorf("noted at %v as %+v, want it to say whether it was suspended before", now, err)
			}
			checkWaits(t, a, 7, now, Suspended, now.Add(15*time.Minute))
		}
	}
	other := errors.New("other")
	if err := a.note(8, other, at(0)); !errors.Is(err, other) {
		t.Errorf("another error is noted as %v", err)
	}
	if err := a.note(8, nil, at(0)); err != nil {
		t.Errorf("no error is noted as %v", err)
	}
	checkWaits(t, a, 8, at(0), 0, time.Time{})
}

func TestWaiting(t *testing.T) {
	for n, minutes := range []int{1, 1, 2, 4, 8, 15, 15, 15} {
		if got := Waiting(n); got != time.Duration(minutes)*time.Minute {
			t.Errorf("Waiting(%d) = %v, want %d minutes", n, got, minutes)
		}
	}
	if got := Waiting(1000); got != 15*time.Minute {
		t.Errorf("Waiting(1000) = %v", got)
	}
}
