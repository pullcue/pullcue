// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"time"

	"github.com/pullcue/pullcue/internal/router"
)

// health is what this copy knows of a delivery's service, from the answers to
// its own sends.
type health struct {
	// fails counts the tries that failed in a row, for any destination, and since
	// is when the first of them did.
	fails int
	since time.Time
	// next is when the next destination may be tried while the service is in
	// trouble, and probes counts the single tries made since the trouble began.
	next   time.Time
	probes int
	// answer is the service's last answer to a try that failed, and diagnosis
	// what the delivery makes of it, as of diagnosed.
	answer    string
	diagnosis string
	diagnosed time.Time
	// recovered is set when the service works again after trouble, until the queue
	// is read. free are the destinations that waited then and have not been tried
	// since. They may be tried whatever their time for another try.
	recovered bool
	free      map[router.Destination]bool
	// trying are the destinations whose delivery has a job in hand.
	trying map[router.Destination]bool

	// refused and expired count the entries that were dropped since this copy
	// started.
	refused, expired int
}

// troubled says whether so many tries failed in a row that one destination is
// tried at a time.
func (h *health) troubled() bool { return h.fails >= troubledAfter }

// observe takes in the result of a job. probe is whether it was the one try of a
// service in trouble. It reports whether the service works again after trouble.
func (h *health) observe(res Result, refused, probe bool, now time.Time) (recovered bool) {
	if res.Reached {
		recovered = h.troubled()
		h.recovered = h.recovered || recovered
		h.fails, h.since, h.answer, h.diagnosis = 0, time.Time{}, "", ""
	}
	if res.Again && res.Wait <= 0 {
		if h.fails == 0 {
			h.since = now
		}
		h.fails++
		h.answer = res.Why
		if h.fails == troubledAfter {
			h.probes, h.next = 0, now.Add(probeWait(0))
		}
	}
	if probe && h.troubled() && (res.Again || refused) {
		h.probes++
		h.next = now.Add(probeWait(h.probes))
	}
	return recovered
}

// diagnose says whether the delivery is to be asked what is wrong, which it is
// once in diagnoseEvery while its sends fail.
func (h *health) diagnose(now time.Time) bool {
	if h.fails == 0 || !h.diagnosed.IsZero() && now.Sub(h.diagnosed) < diagnoseEvery {
		return false
	}
	h.diagnosed = now
	return true
}

// probeWait is how long to wait between two tries while a service is in trouble,
// after so many single tries.
func probeWait(probes int) time.Duration { return doubling(firstRetry, probes, lastProbe) }

// retryWait is how long a destination waits for its next try after fails tries
// that failed in a row, before the random part.
func retryWait(fails int) time.Duration { return doubling(firstRetry, fails-1, lastRetry) }

// doubling gives first, doubled times times, and most at the most.
func doubling(first time.Duration, times int, most time.Duration) time.Duration {
	d := first
	for range times {
		if d *= 2; d >= most {
			return most
		}
	}
	return d
}
