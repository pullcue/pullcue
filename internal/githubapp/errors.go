// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Error is an answer from GitHub's API that is not a success. A rate limit
// is one of these too, with GitHub's own status and message.
type Error struct {
	// Method and Path name the call, without its query.
	Method string
	Path   string
	// Status is the HTTP status GitHub answered with.
	Status int
	// Message is GitHub's explanation, when it gave one.
	Message string
	// RateLimited is whether GitHub refused the call for a rate limit: it
	// answered 429, or it answered 403 and a header said that no calls are left
	// or when to try again, or the message named a rate limit.
	RateLimited bool
	// LimitedUntil is when a call can be made again, if RateLimited is true. See
	// RateLimitedUntil.
	LimitedUntil time.Time
}

func (e *Error) Error() string {
	s := fmt.Sprintf("GitHub %s %s: %d %s", e.Method, e.Path, e.Status, http.StatusText(e.Status))
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

// ErrInstallationGone means that GitHub gives no token for an installation because
// it has none with that ID, as after the app is uninstalled. The error of a call made
// with a token that was cached before then does not match it, because no token was
// asked for. A cached token can be used for up to 55 minutes.
var ErrInstallationGone = errors.New("the GitHub App has no such installation")

// ErrInstallationSuspended means that GitHub refuses an installation's call, the one
// for its token included, because the installation is suspended. The error that
// matches it is an *Error.
var ErrInstallationSuspended = errors.New("the installation is suspended")

// ErrNoPermission means that GitHub refuses a call because the installation does not
// have the permission that it needs. The error that matches it is an *Error.
var ErrNoPermission = errors.New("the installation does not have the permission")

// ErrChecksUnknown means that GitHub gave a pull request without its checks, so that
// what was to be done about them could not be. PullRequest.ChecksErr says why.
var ErrChecksUnknown = errors.New("GitHub did not give the checks")

// Is makes GitHub's answers about a suspended installation and about a permission
// match ErrInstallationSuspended and ErrNoPermission. Only the message tells them from
// any other 403.
func (e *Error) Is(target error) bool {
	if e.Status != http.StatusForbidden {
		return false
	}
	switch target {
	case ErrInstallationSuspended:
		return strings.Contains(e.Message, "installation has been suspended")
	case ErrNoPermission:
		return strings.Contains(e.Message, "not accessible by integration")
	}
	return false
}

// IsNotFound reports whether err is GitHub answering 404.
func IsNotFound(err error) bool { return hasStatus(err, http.StatusNotFound) }

// IsUnauthorized reports whether err is GitHub answering 401, which it does
// when it refuses the credentials a call was made with.
func IsUnauthorized(err error) bool { return hasStatus(err, http.StatusUnauthorized) }

// IsRateLimited reports whether err is GitHub refusing a call or a query for a
// rate limit.
func IsRateLimited(err error) bool {
	_, limited := RateLimitedUntil(err)
	return limited
}

// RateLimitedUntil reports whether err is GitHub refusing a call or a query for a
// rate limit, and until when. If GitHub names no time, until is a minute after its
// answer, the least that its documentation asks for. The documentation also asks
// for a longer wait each time that a call is refused again, which is left to the
// caller.
func RateLimitedUntil(err error) (until time.Time, limited bool) {
	if e, ok := errors.AsType[*Error](err); ok && e.RateLimited {
		return e.LimitedUntil, true
	}
	if e, ok := errors.AsType[*GraphQLError](err); ok && e.rateLimited() {
		return e.LimitedUntil, true
	}
	return time.Time{}, false
}

func hasStatus(err error, status int) bool {
	e, ok := errors.AsType[*Error](err)
	return ok && e.Status == status
}

// maxErrorBody is as much of an error's body as is read for its message.
const maxErrorBody = 64 << 10

// newError builds the error for a response, received at now, that is not a
// success.
func newError(method, path string, resp *http.Response, now time.Time) *Error {
	e := &Error{Method: method, Path: path, Status: resp.StatusCode}
	var body struct {
		Message string `json:"message"`
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if json.Unmarshal(data, &body) == nil {
		e.Message = body.Message
	}
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		e.RateLimited = true
	case http.StatusForbidden:
		e.RateLimited = resp.Header.Get(remainingHeader) == "0" || resp.Header.Get(retryAfterHeader) != "" || namesRateLimit(e.Message)
	}
	if e.RateLimited {
		e.LimitedUntil = limitedUntil(resp.Header, now)
	}
	return e
}

// The headers in which GitHub says how many calls are left and when to call again.
const (
	limitHeader      = "X-RateLimit-Limit"
	remainingHeader  = "X-RateLimit-Remaining"
	resetHeader      = "X-RateLimit-Reset"
	retryAfterHeader = "Retry-After"
)

// namesRateLimit reports whether GitHub's message gives a rate limit as the reason
// for a refusal. A refusal for a secondary limit can come without any header that
// says so. One seen on 2026-12-29 began "API rate limit exceeded for integration ID".
func namesRateLimit(message string) bool {
	return strings.Contains(strings.ToLower(message), "rate limit")
}

// unnamedWait is how long a rate limit is taken to hold if GitHub does not say.
const unnamedWait = time.Minute

// limitedUntil gives the time until which a rate limit holds, from the headers of
// the answer that said so, received at now. The time at which the count starts again
// matters only if no calls are left: GitHub sends it with every answer. If both
// headers name a time, both limits hold, so it is the later one.
func limitedUntil(h http.Header, now time.Time) time.Time {
	var until time.Time
	if seconds, err := strconv.Atoi(h.Get(retryAfterHeader)); err == nil {
		until = now.Add(time.Duration(seconds) * time.Second)
	}
	if h.Get(remainingHeader) == "0" {
		if reset, err := strconv.ParseInt(h.Get(resetHeader), 10, 64); err == nil && time.Unix(reset, 0).After(until) {
			until = time.Unix(reset, 0)
		}
	}
	if !until.After(now) {
		return now.Add(unnamedWait)
	}
	return until
}
