// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"
)

// The outcomes of a call, as Observer is given them.
const (
	callOK          = "ok"
	callNotFound    = "not_found"
	callRateLimited = "rate_limited"
	callFailed      = "failed"
)

// Observer is told of a call to GitHub that has ended: the name of the operation,
// what came of it and how long it took. The outcome is ok, not_found, rate_limited
// or failed. The names of the operations are fixed, and hold nothing of what a call
// was about.
type Observer func(operation, outcome string, took time.Duration)

// call reports a call that began at start and ended with err.
func (o Observer) call(operation string, start time.Time, err error) {
	if o != nil {
		o(operation, outcome(err), time.Since(start))
	}
}

func outcome(err error) string {
	if err == nil {
		return callOK
	}
	if IsNotFound(err) {
		return callNotFound
	}
	if IsRateLimited(err) {
		return callRateLimited
	}
	if e, ok := errors.AsType[*GraphQLError](err); ok && e.notFound() {
		return callNotFound
	}
	return callFailed
}

// rateLimited reports whether GitHub refused a query for a rate limit, which it
// can do with the status 200. The errors for a secondary limit have no type that
// GitHub documents, so the message is looked at too.
func (e *GraphQLError) rateLimited() bool {
	return slices.ContainsFunc(e.Errors, GraphQLMessage.limitsRate)
}

func (m GraphQLMessage) limitsRate() bool {
	return m.Type == "RATE_LIMITED" || m.Type == "RATE_LIMIT" || namesRateLimit(m.Message)
}

// Limit is how many calls GitHub says an installation has left, and how many it has
// in all.
type Limit struct {
	Installation int64
	// Resource is which of GitHub's limits it is: core for the REST API, graphql
	// for the GraphQL API. Each has a count of its own.
	Resource  string
	Remaining int
	// Total is how many calls the installation has from one reset to the next, or 0
	// if GitHub does not say.
	Total int
	// Reset is when the count starts again.
	Reset time.Time
}

// observeLimit reports the limit that an answer's headers give. A limit that
// PullCue's calls do not count against is left out.
func (a *App) observeLimit(installation int64, h http.Header) {
	if a.ObserveLimit == nil {
		return
	}
	resource := h.Get("X-RateLimit-Resource")
	remaining, err := strconv.Atoi(h.Get(remainingHeader))
	reset, rerr := strconv.ParseInt(h.Get(resetHeader), 10, 64)
	if err != nil || rerr != nil || resource != "core" && resource != "graphql" {
		return
	}
	total, _ := strconv.Atoi(h.Get(limitHeader))
	a.ObserveLimit(Limit{Installation: installation, Resource: resource, Remaining: remaining, Total: total, Reset: time.Unix(reset, 0)})
}
