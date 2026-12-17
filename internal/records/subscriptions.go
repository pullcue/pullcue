package records

import (
	"context"
	"errors"

	"github.com/pullcue/pullcue/internal/chat"
)

// Subscriptions are the personal notifications a chat user wants.
type Subscriptions struct {
	ReviewsComplete bool `json:"reviews_complete"`
	ChecksFailed    bool `json:"checks_failed"`
	// RequiredChecksOnly limits checks failed to the checks the base branch
	// requires.
	RequiredChecksOnly bool `json:"required_checks_only"`
	WorkflowFailed     bool `json:"workflow_failed"`
}

// DefaultSubscriptions are a user's subscriptions until they change them:
// every event, and required checks only.
var DefaultSubscriptions = Subscriptions{
	ReviewsComplete:    true,
	ChecksFailed:       true,
	RequiredChecksOnly: true,
	WorkflowFailed:     true,
}

const subscriptionsPrefix = "subscriptions/"

func subscriptionsKey(u chat.User) string {
	return subscriptionsPrefix + segment(u.Tenant) + "/" + segment(u.ID)
}

// Subscriptions reads a chat user's subscriptions. A user with no record, or
// a setting missing from it, reads as DefaultSubscriptions.
func (db *DB) Subscriptions(ctx context.Context, u chat.User) (Subscriptions, error) {
	s := DefaultSubscriptions
	if _, err := db.get(ctx, subscriptionsKey(u), &s); err != nil {
		return Subscriptions{}, err
	}
	return s, nil
}

// PutSubscriptions writes a chat user's subscriptions.
func (db *DB) PutSubscriptions(ctx context.Context, u chat.User, s Subscriptions) error {
	if u.Tenant == "" || u.ID == "" {
		return errors.New("subscriptions need a chat tenant and user")
	}
	return db.put(ctx, subscriptionsKey(u), s)
}

// DeleteSubscriptions removes a chat user's subscriptions, so that they read
// as the defaults again.
func (db *DB) DeleteSubscriptions(ctx context.Context, u chat.User) error {
	return db.s.Delete(ctx, subscriptionsKey(u))
}
