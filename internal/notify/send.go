package notify

import (
	"context"
	"errors"
	"fmt"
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
	// Channel is the channel a new message is posted in, for a notification
	// that is not a DM.
	Channel chat.Channel
	// ReplyTo is the message a reply goes to, for a reply in a channel
	// post's thread. AlsoInChannel shows the reply in the channel too.
	ReplyTo       chat.MessageRef
	AlsoInChannel bool
	// Message is what is sent.
	Message chat.Message
	// Checks are the checks a checks failed DM lists, stored with it so that
	// a later failure on the same commit can tell whether to edit it.
	Checks []string
	// LateFrom is as in Hint, for a DM, and Person is the GitHub account the DM
	// is for. A person is sent one late DM for each outage, and not the others.
	LateFrom time.Time
	Person   records.GitHubUserID
	// Reviewer is the login of the reviewer a changes requested DM is about.
	Reviewer string
}

// lateNoticeLife is how long PullCue keeps the time of a person's late DM, or of
// a channel's late post. It is longer than the 3 days GitHub can send a missed
// webhook again for, so that one outage never sends two.
const lateNoticeLife = 4 * 24 * time.Hour

// send sends a notification once. It claims the key, sends the message and
// stores the message's reference. A notification claimed already is
// skipped. If sending fails and trying again could help, the claim is
// released and the error returned, so a redelivered webhook sends it. A
// failure that trying again cannot fix is logged and keeps the claim.
//
// A notification that another webhook claimed and is still sending is not
// skipped until that webhook has stored its message. If it gives up its
// claim instead, or is still sending after a short wait, send returns an
// error, so that the caller saves nothing that would hide the change from
// the redelivered webhooks.
//
// sent is whether the message has gone, by this call or before it.
func (e *Engine) send(ctx context.Context, n Notification) (sent bool, err error) {
	s, claimed, err := e.claim(ctx, n.Key)
	if err != nil {
		return false, err
	}
	if claimed {
		return e.deliver(ctx, n, s)
	}
	s, found, err := e.settled(ctx, n.Key)
	if err != nil {
		return false, err
	}
	if !found {
		return false, fmt.Errorf("the notification %s was given up by the webhook sending it, so this one is left for the next delivery", n.Key)
	}
	e.logNotification(n.Key, n.dest(), "skipped: already sent")
	return s.Ref != "", nil
}

// settled reads a notification that is claimed already. If it has no
// message yet and was claimed less than pendingLost ago, another webhook is
// still sending it, so settled waits pendingWait and reads it again, and
// returns an error if the message is still not there. found is false if the
// claim was released. A claim with no message that is older than
// pendingLost is returned as it is: its process stopped before it stored the
// message, or it was dropped or left out as late. Either way the notification
// counts as sent.
func (e *Engine) settled(ctx context.Context, key records.SentKey) (s records.Sent, found bool, err error) {
	s, found, err = e.db.Sent(ctx, key)
	if err != nil || !found || s.Ref != "" || e.now().Sub(s.ClaimedAt) >= pendingLost {
		return s, found, err
	}
	if err := e.wait(ctx, pendingWait); err != nil {
		return records.Sent{}, false, err
	}
	s, found, err = e.db.Sent(ctx, key)
	if err != nil {
		return records.Sent{}, false, err
	}
	if found && s.Ref == "" && e.now().Sub(s.ClaimedAt) < pendingLost {
		return records.Sent{}, false, fmt.Errorf("the notification %s is still being sent, so this one is left for the next delivery", key)
	}
	return s, found, nil
}

// claim claims a notification's key. A claim on an open pull request is kept
// until the pull request closes, which sets an expiry on all its records.
func (e *Engine) claim(ctx context.Context, key records.SentKey) (records.Sent, bool, error) {
	return e.db.Claim(ctx, key, e.now(), time.Time{})
}

// forgo claims the key of a notification that is not to be sent, unless it is
// claimed already. The claim is dated pendingLost back, so that a webhook that
// finds it counts the notification as sent and does not wait for its message.
func (e *Engine) forgo(ctx context.Context, key records.SentKey) error {
	_, _, err := e.db.Claim(ctx, key, e.now().Add(-pendingLost), time.Time{})
	return err
}

// deliver sends a notification whose key s has just claimed, and stores the
// message's reference and the checks it lists. A late DM says that it is late,
// and is sent only if it is the person's first for its outage. sent is whether
// the message has gone.
func (e *Engine) deliver(ctx context.Context, n Notification, s records.Sent) (sent bool, err error) {
	late := !n.LateFrom.IsZero()
	if late {
		first, err := e.db.ClaimLateNotice(ctx, n.Person, n.LateFrom, e.now(), e.now().Add(lateNoticeLife))
		if err != nil {
			return false, errors.Join(err, e.release(ctx, n.Key))
		}
		if !first {
			return false, e.leaveOutLate(ctx, n, s)
		}
		n.Message = LateMessage(n.Message, e.githubWeb)
	}
	var ref chat.MessageRef
	switch {
	case n.ReplyTo != "":
		ref, err = e.sender.Reply(ctx, n.ReplyTo, n.Message, n.AlsoInChannel)
	case n.Channel.ID != "":
		ref, err = e.sender.Post(ctx, n.Channel, n.Message)
	default:
		ref, err = e.sender.DM(ctx, n.To, n.Message)
	}
	if err != nil {
		if late {
			// Nothing has told the person of the outage, so another late DM may.
			if rerr := e.releaseLateNotice(ctx, n.Person); rerr != nil {
				e.log.Warn("could not release a late notice, so the person is sent no late DM", "key", n.Key.String(), "pr", refAttr(n.Key.PR), "to", n.dest(), "err", rerr)
			}
		}
		if chat.IsPermanent(err) {
			e.log.Warn("notification", "key", n.Key.String(), "pr", refAttr(n.Key.PR), "to", n.dest(), "outcome", "dropped", "err", err)
			if serr := e.settle(ctx, s); serr != nil {
				e.log.Warn("could not mark a dropped notification as settled, so webhooks in the next minute wait for it", "key", n.Key.String(), "pr", refAttr(n.Key.PR), "err", serr)
			}
			return false, nil
		}
		e.log.Warn("notification", "key", n.Key.String(), "pr", refAttr(n.Key.PR), "to", n.dest(), "outcome", "failed", "err", err)
		if rerr := e.release(ctx, n.Key); rerr != nil {
			return false, errors.Join(err, rerr)
		}
		return false, err
	}
	e.logNotification(n.Key, n.dest(), "sent")
	s.Ref = ref
	s.Checks = n.Checks
	s.Late = late
	_, err = e.db.PutSent(ctx, s)
	return true, err
}

// leaveOutLate settles the claim s of a late DM that is not sent, because the
// person has been sent another. The claim of a checks failed DM is released
// instead: there is one for each commit, and a check that fails on the commit
// later, in time, must still be able to send it.
func (e *Engine) leaveOutLate(ctx context.Context, n Notification, s records.Sent) error {
	e.logNotification(n.Key, n.dest(), "skipped: late, the person has been told")
	if n.Checks != nil {
		return e.release(ctx, n.Key)
	}
	return e.settle(ctx, s)
}

// settle dates the claim s of a notification that will not be sent pendingLost
// back, as forgo does, so that no other webhook waits for its message. It has
// its own time, as release does.
func (e *Engine) settle(ctx context.Context, s records.Sent) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), updateTimeout)
	defer cancel()
	s.ClaimedAt = s.ClaimedAt.Add(-pendingLost)
	_, err := e.db.PutSent(ctx, s)
	return err
}

// release gives up the claim on a notification. It has its own time, as the
// webhook's may have run out waiting for the chat platform.
func (e *Engine) release(ctx context.Context, key records.SentKey) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), updateTimeout)
	defer cancel()
	return e.db.Release(ctx, key)
}

// releaseLateNotice gives up the claim on a person's late DM. It has its own
// time, as release does.
func (e *Engine) releaseLateNotice(ctx context.Context, person records.GitHubUserID) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), updateTimeout)
	defer cancel()
	return e.db.ReleaseLateNotice(ctx, person)
}

// dest names where a notification goes, for logs: the user a DM goes to,
// or the channel.
func (n Notification) dest() string {
	if n.Channel.ID != "" {
		return n.Channel.ID
	}
	return n.To.ID
}

// logNotification logs what became of a notification. to is the chat user
// or channel ID it goes to.
func (e *Engine) logNotification(key records.SentKey, to string, outcome string) {
	e.log.Info("notification", "key", key.String(), "pr", refAttr(key.PR), "to", to, "outcome", outcome)
}

func refAttr(ref records.PRRef) slog.Value {
	return slog.GroupValue(
		slog.Int64("installation", int64(ref.Installation)),
		slog.Int64("repository", int64(ref.Repository)),
		slog.Int("number", ref.Number),
	)
}
