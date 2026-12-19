package slackapp

import (
	"errors"
	"fmt"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
)

// permanentCodes are Slack's error codes about the destination: the
// channel, user or message is gone, or does not accept what was asked. Trying
// again cannot fix them. Every other failure, including a refused token and
// a rate limit, may succeed later, because someone can fix it in time.
var permanentCodes = map[string]bool{
	"channel_not_found":                        true,
	"not_in_channel":                           true,
	"is_archived":                              true,
	"is_inactive":                              true,
	"ekm_access_denied":                        true,
	"user_not_found":                           true,
	"user_disabled":                            true,
	"message_not_found":                        true,
	"cant_update_message":                      true,
	"edit_window_closed":                       true,
	"cannot_dm_bot":                            true,
	"cannot_reply_to_message":                  true,
	"msg_too_long":                             true,
	"too_many_reactions":                       true,
	"too_many_emoji":                           true,
	"not_reactable":                            true,
	"thread_locked":                            true,
	"restricted_action":                        true,
	"restricted_action_read_only_channel":      true,
	"restricted_action_thread_only_channel":    true,
	"restricted_action_non_threadable_channel": true,
	"restricted_action_thread_locked":          true,
	"method_not_supported_for_channel_type":    true,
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

// errorCode returns the error code Slack answered with, if err carries one.
func errorCode(err error) string {
	if e, ok := errors.AsType[slack.SlackErrorResponse](err); ok {
		return e.Err
	}
	return ""
}

// wrap names the method that failed and marks a failure about the
// destination as permanent.
func wrap(method string, err error) error {
	if err == nil {
		return nil
	}
	err = fmt.Errorf("slack %s: %w", method, err)
	if permanentCodes[errorCode(err)] {
		return chat.Permanent(err)
	}
	return err
}

// IsRefused reports whether err is Slack refusing the token a call was made
// with.
func IsRefused(err error) bool { return refusedCodes[errorCode(err)] }
