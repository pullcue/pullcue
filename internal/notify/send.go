package notify

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
)

// Notification is one message to send at most once.
type Notification struct {
	// Key names the notification. It is claimed before the message is sent.
	Key records.SentKey
	// To is the user a DM goes to.
	To chat.User
	// Message is what is sent.
	Message chat.Message
	// Checks are the checks a checks failed DM lists, stored with it so that
	// a later failure on the same commit can tell whether to edit it.
	Checks []string
}

// send sends a notification once. It claims the key, sends the message and
// stores the message's reference. A notification claimed already is
// skipped. If sending fails and trying again could help, the claim is
// released and the error returned, so a redelivered webhook sends it. A
// failure that trying again cannot fix is logged and keeps the claim.
func (e *Engine) send(ctx context.Context, n Notification) error {
	s, claimed, err := e.claim(ctx, n.Key)
	if err != nil {
		return err
	}
	if !claimed {
		e.logNotification(n.Key, n.To, "skipped: already sent")
		return nil
	}
	return e.deliver(ctx, n, s)
}

// claim claims a notification's key. A claim on an open pull request is kept
// until the pull request closes, which sets an expiry on all its records.
func (e *Engine) claim(ctx context.Context, key records.SentKey) (records.Sent, bool, error) {
	return e.db.Claim(ctx, key, e.now(), time.Time{})
}

// deliver sends a notification whose key s has just claimed, and stores the
// message's reference and the checks it lists.
func (e *Engine) deliver(ctx context.Context, n Notification, s records.Sent) error {
	ref, err := e.sender.DM(ctx, n.To, n.Message)
	if err != nil {
		if chat.IsPermanent(err) {
			e.log.Warn("notification", "key", n.Key.String(), "pr", refAttr(n.Key.PR), "to", n.To.ID, "outcome", "dropped", "err", err)
			return nil
		}
		e.log.Warn("notification", "key", n.Key.String(), "pr", refAttr(n.Key.PR), "to", n.To.ID, "outcome", "failed", "err", err)
		if rerr := e.db.Release(ctx, n.Key); rerr != nil {
			return errors.Join(err, rerr)
		}
		return err
	}
	e.logNotification(n.Key, n.To, "sent")
	s.Ref = ref
	s.Checks = n.Checks
	_, err = e.db.PutSent(ctx, s)
	return err
}

func (e *Engine) logNotification(key records.SentKey, to chat.User, outcome string) {
	e.log.Info("notification", "key", key.String(), "pr", refAttr(key.PR), "to", to.ID, "outcome", outcome)
}

func refAttr(ref records.PRRef) slog.Value {
	return slog.GroupValue(
		slog.Int64("installation", int64(ref.Installation)),
		slog.Int64("repository", int64(ref.Repository)),
		slog.Int("number", ref.Number),
	)
}
