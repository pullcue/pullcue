package notify

import (
	"context"
	"errors"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/subscriptions"
)

// subscription reads a chat user's record for a repository. found is false
// if there is none. When the record's stored name differs from name, the
// repository's name now, the new name is written with the record's version.
// A conflict there is ignored: whatever changed the record wins, and the
// name is written next time.
func (e *Engine) subscription(ctx context.Context, u chat.User, repo records.RepositoryID, name string) (records.Subscription, bool, error) {
	s, found, err := e.db.Subscription(ctx, u, repo)
	if err != nil || !found {
		return s, found, err
	}
	if name == "" || s.RepositoryName == name {
		return s, true, nil
	}
	s.RepositoryName = name
	s.ChangedAt = e.now()
	saved, err := e.db.PutSubscription(ctx, s)
	switch {
	case err == nil:
		return saved, true, nil
	case errors.Is(err, records.ErrConflict):
		return s, true, nil
	default:
		return records.Subscription{}, false, err
	}
}

// webhookName is a repository's name as owner/name, from a webhook, or
// empty if the webhook did not give both parts, so that nothing is written.
func webhookName(owner, name string) string {
	if owner == "" || name == "" {
		return ""
	}
	return owner + "/" + name
}

// wanted says whether a subscription, found or not, asks for a personal
// notification about a pull request, and logs why not if it does not.
func (e *Engine) wanted(key records.SentKey, to chat.User, sub records.Subscription, found bool, ev subscriptions.Event, pr records.PullRequest) bool {
	switch {
	case !found || sub.State != records.SubscriptionSubscribed:
		e.logNotification(key, to.ID, "skipped: not subscribed")
	case !subscriptions.Wants(sub, ev, pr):
		e.logNotification(key, to.ID, "skipped: not wanted by the subscription")
	default:
		return true
	}
	return false
}

// offer offers the author of a pull request a subscription to its
// repository, once. The caller has found no record for the repository. The
// record is created in the offered state before the DM is sent, so that a
// repeated webhook, catch-up or another copy of Pull Cue finds it and sends
// nothing. If the DM fails and trying again could help, the record is
// deleted and the error returned, so that the redelivered webhook offers
// again. A failure that trying again cannot fix keeps the record.
//
// offered is true if this call made the record. The changes being handled
// then send no personal notification, because the author was not
// subscribed when they happened.
func (e *Engine) offer(ctx context.Context, pr records.PullRequest, author chat.User) (offered bool, err error) {
	repo := pr.Ref.Repository
	created, err := e.db.CreateSubscription(ctx, records.Subscription{
		User:           author,
		Repository:     repo,
		RepositoryName: pr.Repository,
		State:          records.SubscriptionOffered,
		ChangedAt:      e.now(),
	})
	if errors.Is(err, records.ErrConflict) {
		e.logOffer(pr.Ref, author, "skipped: already offered or decided")
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ref, err := e.sender.DM(ctx, author, subscriptions.OfferMessage(pr, e.githubWeb))
	if err != nil {
		if chat.IsPermanent(err) {
			e.log.Warn("notification", "key", "offer", "pr", refAttr(pr.Ref), "to", author.ID, "outcome", "dropped", "err", err)
			return true, nil
		}
		e.log.Warn("notification", "key", "offer", "pr", refAttr(pr.Ref), "to", author.ID, "outcome", "failed", "err", err)
		if derr := e.db.DeleteSubscription(ctx, author, repo); derr != nil {
			return false, errors.Join(err, derr)
		}
		return false, err
	}
	e.logOffer(pr.Ref, author, "sent")
	// A conflict means the user has answered already, and the reference is
	// not needed.
	created.Offer = ref
	if _, err := e.db.PutSubscription(ctx, created); err != nil && !errors.Is(err, records.ErrConflict) {
		return true, err
	}
	return true, nil
}

func (e *Engine) logOffer(pr records.PRRef, to chat.User, outcome string) {
	e.log.Info("notification", "key", "offer", "pr", refAttr(pr), "to", to.ID, "outcome", outcome)
}
