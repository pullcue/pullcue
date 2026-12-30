// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package catchup

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
)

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

// checkWaits checks until when an installation's looks wait, and why. A zero time is
// for one that does not wait.
func checkWaits(t *testing.T, a *allowances, installation int64, now time.Time, why reason, until time.Time) {
	t.Helper()
	err := a.check(installation, now)
	if until.IsZero() {
		if err != nil {
			t.Errorf("installation %d waits at %v: %v", installation, now, err)
		}
		return
	}
	w, ok := errors.AsType[*waitError](err)
	if !ok || w.why != why || !w.until.Equal(until) {
		t.Errorf("installation %d at %v: %+v, want it to wait until %v for the reason %d", installation, now, err, until, why)
	}
}

func TestTheReserve(t *testing.T) {
	a := newAllowances()
	limit := func(installation int64, resource string, remaining int, reset time.Time) {
		a.observe(githubapp.Limit{Installation: installation, Resource: resource, Remaining: remaining, Total: 5000, Reset: reset})
	}
	checkWaits(t, a, 7, at(0), 0, time.Time{})
	limit(7, "core", 900, at(40))
	limit(7, "graphql", 4000, at(50))
	checkWaits(t, a, 7, at(0), reserved, at(40))
	checkWaits(t, a, 8, at(0), 0, time.Time{})

	// Both allowances count, and the later one holds.
	limit(7, "graphql", 900, at(50))
	checkWaits(t, a, 7, at(0), reserved, at(50))
	limit(7, "core", 4000, at(40))
	checkWaits(t, a, 7, at(0), reserved, at(50))
	// The latest answer counts, also if it says that more are left.
	limit(7, "graphql", 1100, at(50))
	checkWaits(t, a, 7, at(0), 0, time.Time{})

	limit(7, "graphql", 0, at(50))
	checkWaits(t, a, 7, at(50).Add(-time.Second), reserved, at(50))
	checkWaits(t, a, 7, at(50), 0, time.Time{})
}

func TestRefusals(t *testing.T) {
	a := newAllowances()
	refuse := func(now, named time.Time) {
		t.Helper()
		err := a.note(7, &githubapp.Error{Status: 429, RateLimited: true, LimitedUntil: named}, now)
		if _, ok := errors.AsType[*waitError](err); !ok {
			t.Fatalf("a refusal is noted as %v", err)
		}
	}
	// GitHub names no time, which githubapp gives as a minute after the answer. The
	// calls made at the same time are refused with it, and count as one refusal.
	for range 4 {
		refuse(at(0), at(1))
	}
	checkWaits(t, a, 7, at(0), refused, at(1))
	checkWaits(t, a, 8, at(0), 0, time.Time{})
	checkWaits(t, a, 7, at(1), 0, time.Time{})

	// Refused again after each wait, it doubles.
	now := at(1)
	for _, minutes := range []int{2, 4, 8, 15, 15} {
		refuse(now, now.Add(time.Minute))
		until := now.Add(time.Duration(minutes) * time.Minute)
		checkWaits(t, a, 7, now, refused, until)
		// Nothing that ends meanwhile takes the hold away.
		a.passed(7, now.Add(time.Second))
		checkWaits(t, a, 7, until.Add(-time.Second), refused, until)
		now = until
	}
	// GitHub's time counts if it is later.
	refuse(now, now.Add(50*time.Minute))
	checkWaits(t, a, 7, now, refused, now.Add(50*time.Minute))
	// A refusal at the same time that names an earlier one does not bring it forward.
	refuse(now, now.Add(time.Minute))
	checkWaits(t, a, 7, now, refused, now.Add(50*time.Minute))
	now = now.Add(50 * time.Minute)

	// After calls that were not refused it is the first again.
	a.passed(7, now)
	refuse(now, now.Add(time.Minute))
	checkWaits(t, a, 7, now, refused, now.Add(time.Minute))
}

func TestSuspension(t *testing.T) {
	a := newAllowances()
	gitHubs := &githubapp.Error{Status: 403, Message: "This installation has been suspended"}
	for _, now := range []time.Time{at(0), at(15)} {
		// Two calls that were made at the same time are answered alike.
		for range 2 {
			err := a.note(7, gitHubs, now)
			if err == nil || err.Error() != gitHubs.Error() {
				t.Errorf("noted as %v, want GitHub's answer", err)
			}
			if w, ok := errors.AsType[*waitError](err); !ok || w.again != now.After(at(0)) {
				t.Errorf("noted at %v as %+v, want it to say whether it was suspended before", now, err)
			}
			checkWaits(t, a, 7, now, suspended, now.Add(15*time.Minute))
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

// The status page is told of a wait for GitHub's limits, and of no other.
func TestHeldUntil(t *testing.T) {
	now := at(0)
	k := NewLooker(LookerDeps{Now: func() time.Time { return now }})
	want := func(when string, until time.Time) {
		t.Helper()
		if got := k.HeldUntil(7); !got.Equal(until) {
			t.Errorf("%s: held until %v, want %v", when, got, until)
		}
	}
	want("at first", time.Time{})
	k.ObserveLimit(githubapp.Limit{Installation: 7, Resource: "core", Remaining: 10, Total: 5000, Reset: at(40)})
	want("with few calls left", at(40))
	if got := k.HeldUntil(8); !got.IsZero() {
		t.Errorf("another installation is held until %v", got)
	}
	now = at(40)
	want("when the allowance starts again", time.Time{})
	_ = k.allowances.note(7, refusedLimit(at(50)), now)
	want("after a refusal", at(50))
	now = at(50)
	_ = k.allowances.note(7, fmt.Errorf("asking: %w", githubapp.ErrInstallationSuspended), now)
	if k.allowances.check(7, now) == nil {
		t.Error("a suspended installation does not wait")
	}
	want("while suspended", time.Time{})
}
