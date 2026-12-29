// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
)

// retryCodes are the only answers from Slack after which the same request may
// succeed later: a fault or a limit of Slack's own, a workspace or channel that
// is being migrated, and a token that Slack refuses or that lacks something,
// which someone can fix in time. Any other code, including one PullCue does not
// know, refuses the request itself, and sending it again gets the same answer.
var retryCodes = map[string]bool{
	// Slack's own faults and limits.
	"fatal_error":            true,
	"internal_error":         true,
	"service_unavailable":    true,
	"update_failed":          true,
	"request_timeout":        true,
	"ratelimited":            true,
	"rate_limited":           true,
	"message_limit_exceeded": true,
	// Migrations.
	"org_login_required":         true,
	"team_added_to_org":          true,
	"external_channel_migrating": true,
	// The token. refusedCodes has the rest.
	"missing_scope":             true,
	"team_access_not_granted":   true,
	"two_factor_setup_required": true,
	"accesslimited":             true,
}

// refusedCodes are Slack's answers when it refuses the token itself.
var refusedCodes = map[string]bool{
	"invalid_auth":           true,
	"not_authed":             true,
	"account_inactive":       true,
	"token_revoked":          true,
	"token_expired":          true,
	"not_allowed_token_type": true,
}

// unclearCodes are Slack's answers when a request failed inside Slack. Its
// reference says of both that some aspect of the operation may have succeeded.
var unclearCodes = map[string]bool{"fatal_error": true, "internal_error": true}

// limitCodes are Slack's answers when too many requests were made and it gives
// the answer with the status 200, where it does not say how long to wait.
var limitCodes = map[string]bool{"ratelimited": true, "rate_limited": true}

// errorCode returns the error code Slack answered with, if err carries one.
func errorCode(err error) string {
	if e, ok := errors.AsType[slack.SlackErrorResponse](err); ok {
		return e.Err
	}
	return ""
}

// refusesRequest reports whether err is Slack refusing the request itself, so
// that trying again cannot help. An error with no answer from Slack in it, such
// as a timeout or a lost connection, is not. Slack gives its refusals with the
// status 200, so another status says less: of those, only the ones that blame
// the request count, and not the ones a proxy gives when it wants a sign-in or
// blocks the way.
func refusesRequest(err error) bool {
	if e, ok := errors.AsType[slack.SlackErrorResponse](err); ok {
		return !retryCodes[e.Err] && !refusedCodes[e.Err]
	}
	if e, ok := errors.AsType[slack.StatusCodeError](err); ok {
		switch e.Code {
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
			return true
		}
	}
	return false
}

// wrap names the method that failed and marks what Slack's answer says: a refusal
// of the request itself as permanent, a limit on requests with the wait that
// Slack asks for, and a fault of Slack's own as unclear.
func wrap(method string, err error) error {
	if err == nil {
		return nil
	}
	err = fmt.Errorf("slack %s: %w", method, err)
	if refusesRequest(err) {
		return chat.Permanent(err)
	}
	if e, ok := errors.AsType[*slack.RateLimitedError](err); ok {
		return chat.RateLimited(err, e.RetryAfter)
	}
	if e, ok := errors.AsType[slack.StatusCodeError](err); ok && e.Code == http.StatusTooManyRequests {
		return chat.RateLimited(err, 0)
	}
	switch code := errorCode(err); {
	case limitCodes[code]:
		return chat.RateLimited(err, 0)
	case unclearCodes[code]:
		return chat.Unclear(err)
	}
	return err
}

// IsRefused reports whether err is Slack refusing the token a call was made
// with.
func IsRefused(err error) bool { return refusedCodes[errorCode(err)] }

// IsViewGone reports whether err is Slack finding no view to update, as when
// the user has closed it.
func IsViewGone(err error) bool { return errorCode(err) == "not_found" }
