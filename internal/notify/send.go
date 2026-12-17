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
}

// send sends a notification once. It claims the key, sends the message and
// stores the message's reference. A notification claimed already is
// skipped. If sending fails and trying again could help, the claim is
// released and the error returned, so a redelivered webhook sends it. A
// failure that trying again cannot fix is logged and keeps the claim.
func (e *Engine) send(ctx context.Context, n Notification) error {
	// A claim on an open pull request is kept until the pull request
	// closes, which sets an expiry on all its records.
	s, claimed, err := e.db.Claim(ctx, n.Key, e.now(), time.Time{})
	if err != nil {
		return err
	}
	if !claimed {
		e.logNotification(n.Key, n.To, "skipped: already sent")
		return nil
	}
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
