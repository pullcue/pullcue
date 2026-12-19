package records

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/store"
)

// SubscriptionState is where a chat user stands on one repository's personal
// notifications.
type SubscriptionState string

// The states of a subscription.
const (
	// SubscriptionOffered means PullCue has offered a subscription and the
	// user has not answered.
	SubscriptionOffered SubscriptionState = "offered"
	// SubscriptionSubscribed means the user gets personal notifications
	// about their pull requests in the repository.
	SubscriptionSubscribed SubscriptionState = "subscribed"
	// SubscriptionDeclined means the user turned the repository down or
	// unsubscribed, and is not offered it again.
	SubscriptionDeclined SubscriptionState = "declined"
)

// SubscriptionSettings are what a subscription asks for, in its one
// repository.
type SubscriptionSettings struct {
	ReviewsComplete  bool
	ChangesRequested bool
	ChecksFailed     bool
	// RequiredChecksOnly limits checks failed to the checks the base branch
	// requires.
	RequiredChecksOnly bool
	WorkflowFailed     bool
	// RequireLabels must all be on a pull request, and none of
	// ExcludeLabels, for anything to be sent about it.
	RequireLabels []string
	ExcludeLabels []string
	// IgnoreChecks are names of checks, and IgnoreWorkflows names of
	// workflows, whose failures send nothing. A name may hold * as a
	// wildcard.
	IgnoreChecks    []string
	IgnoreWorkflows []string
}

// Subscription is one chat user's record for one repository: whether they
// are subscribed to its personal notifications, and with what settings.
//
// A subscription read with Subscription or UserSubscriptions carries its
// Version, so a copy that is changed and passed to PutSubscription is
// written only if the record has not changed since.
type Subscription struct {
	User       chat.User
	Repository RepositoryID
	// RepositoryName is the repository's name as owner/name, for display.
	RepositoryName string
	State          SubscriptionState
	Settings       SubscriptionSettings
	// Offer is the message that offered the subscription, if one was sent.
	Offer chat.MessageRef
	// ChangedAt is when the record was last written.
	ChangedAt time.Time
	Version   Version
}

// subscriptionDoc is a subscription as stored.
type subscriptionDoc struct {
	RepositoryID       RepositoryID      `json:"repository_id"`
	RepositoryName     string            `json:"repository_name"`
	State              SubscriptionState `json:"state"`
	ReviewsComplete    bool              `json:"reviews_complete"`
	ChangesRequested   bool              `json:"changes_requested"`
	ChecksFailed       bool              `json:"checks_failed"`
	RequiredChecksOnly bool              `json:"required_checks_only"`
	WorkflowFailed     bool              `json:"workflow_failed"`
	RequireLabels      []string          `json:"require_labels"`
	ExcludeLabels      []string          `json:"exclude_labels"`
	IgnoreChecks       []string          `json:"ignore_checks"`
	IgnoreWorkflows    []string          `json:"ignore_workflows"`
	Offer              chat.MessageRef   `json:"offer_message_ref,omitempty"`
	ChangedAt          time.Time         `json:"changed_at"`
}

func (s Subscription) doc() subscriptionDoc {
	return subscriptionDoc{
		RepositoryID:       s.Repository,
		RepositoryName:     s.RepositoryName,
		State:              s.State,
		ReviewsComplete:    s.Settings.ReviewsComplete,
		ChangesRequested:   s.Settings.ChangesRequested,
		ChecksFailed:       s.Settings.ChecksFailed,
		RequiredChecksOnly: s.Settings.RequiredChecksOnly,
		WorkflowFailed:     s.Settings.WorkflowFailed,
		RequireLabels:      nonNil(s.Settings.RequireLabels),
		ExcludeLabels:      nonNil(s.Settings.ExcludeLabels),
		IgnoreChecks:       nonNil(s.Settings.IgnoreChecks),
		IgnoreWorkflows:    nonNil(s.Settings.IgnoreWorkflows),
		Offer:              s.Offer,
		ChangedAt:          s.ChangedAt.UTC(),
	}
}

func (d subscriptionDoc) subscription(u chat.User, v Version) Subscription {
	return Subscription{
		User:           u,
		Repository:     d.RepositoryID,
		RepositoryName: d.RepositoryName,
		State:          d.State,
		Settings: SubscriptionSettings{
			ReviewsComplete:    d.ReviewsComplete,
			ChangesRequested:   d.ChangesRequested,
			ChecksFailed:       d.ChecksFailed,
			RequiredChecksOnly: d.RequiredChecksOnly,
			WorkflowFailed:     d.WorkflowFailed,
			RequireLabels:      nonNil(d.RequireLabels),
			ExcludeLabels:      nonNil(d.ExcludeLabels),
			IgnoreChecks:       nonNil(d.IgnoreChecks),
			IgnoreWorkflows:    nonNil(d.IgnoreWorkflows),
		},
		Offer:     d.Offer,
		ChangedAt: d.ChangedAt,
		Version:   v,
	}
}

const subscriptionsPrefix = "subscriptions/"

// userSubscriptionsPrefix is the prefix of a chat user's subscriptions. It
// ends in a slash, so one user's prefix is never the start of another's.
func userSubscriptionsPrefix(u chat.User) string {
	return subscriptionsPrefix + segment(u.Tenant) + "/" + segment(u.ID) + "/"
}

func subscriptionKey(u chat.User, repo RepositoryID) string {
	return userSubscriptionsPrefix(u) + repo.String()
}

// checkSubscription refuses a subscription that cannot be stored.
func checkSubscription(s Subscription) error {
	switch {
	case s.User.Tenant == "" || s.User.ID == "":
		return errors.New("a subscription needs a chat tenant and user")
	case s.Repository <= 0:
		return errors.New("a subscription needs a repository")
	}
	switch s.State {
	case SubscriptionOffered, SubscriptionSubscribed, SubscriptionDeclined:
	default:
		return fmt.Errorf("a subscription cannot be in the state %q", s.State)
	}
	return nil
}

// readSubscription decodes a stored subscription of the chat user,
// checking that its key and its repository agree.
func readSubscription(u chat.User, rec store.Record) (Subscription, error) {
	var d subscriptionDoc
	if err := decode(rec.Key, rec, &d); err != nil {
		return Subscription{}, err
	}
	if rec.Key != subscriptionKey(u, d.RepositoryID) {
		return Subscription{}, fmt.Errorf("the subscription %q holds the repository %d", rec.Key, d.RepositoryID)
	}
	return d.subscription(u, rec.Version), nil
}

// Subscription reads a chat user's record for a repository. found is false
// if there is none, which means nothing has been offered or decided.
func (db *DB) Subscription(ctx context.Context, u chat.User, repo RepositoryID) (s Subscription, found bool, err error) {
	rec, err := db.s.Get(ctx, subscriptionKey(u, repo))
	if errors.Is(err, store.ErrNotFound) {
		return Subscription{}, false, nil
	}
	if err != nil {
		return Subscription{}, false, err
	}
	s, err = readSubscription(u, rec)
	if err != nil {
		return Subscription{}, false, err
	}
	return s, true, nil
}

// CreateSubscription stores a chat user's first record for a repository and
// returns it as stored. It returns ErrConflict if there is one already. The
// version s carries is ignored.
func (db *DB) CreateSubscription(ctx context.Context, s Subscription) (Subscription, error) {
	if err := checkSubscription(s); err != nil {
		return Subscription{}, err
	}
	rec, err := record(subscriptionKey(s.User, s.Repository), s.doc())
	if err != nil {
		return Subscription{}, err
	}
	v, err := db.s.Create(ctx, rec)
	if errors.Is(err, store.ErrExists) {
		return Subscription{}, ErrConflict
	}
	if err != nil {
		return Subscription{}, err
	}
	s.Version = v
	return s, nil
}

// PutSubscription writes a changed subscription, read with Subscription or
// UserSubscriptions, and returns it as stored. It returns ErrConflict if the
// record has changed or been deleted since it was read.
func (db *DB) PutSubscription(ctx context.Context, s Subscription) (Subscription, error) {
	if err := checkSubscription(s); err != nil {
		return Subscription{}, err
	}
	if s.Version == "" {
		return Subscription{}, errors.New("a subscription must be read before it is changed")
	}
	rec, err := record(subscriptionKey(s.User, s.Repository), s.doc())
	if err != nil {
		return Subscription{}, err
	}
	rec.Version = s.Version
	v, err := db.s.Put(ctx, rec)
	if err != nil {
		return Subscription{}, err
	}
	s.Version = v
	return s, nil
}

// UserSubscriptions returns every record a chat user has, in every state,
// in order of repository ID.
func (db *DB) UserSubscriptions(ctx context.Context, u chat.User) ([]Subscription, error) {
	recs, err := db.s.List(ctx, userSubscriptionsPrefix(u))
	if err != nil {
		return nil, err
	}
	out := make([]Subscription, 0, len(recs))
	for _, rec := range recs {
		s, err := readSubscription(u, rec)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	// Keys sort as text, so 10 comes before 9.
	slices.SortFunc(out, func(a, b Subscription) int { return cmp.Compare(a.Repository, b.Repository) })
	return out, nil
}

// DeleteSubscription removes a chat user's record for a repository.
// Removing one that is not there succeeds.
func (db *DB) DeleteSubscription(ctx context.Context, u chat.User, repo RepositoryID) error {
	return db.s.Delete(ctx, subscriptionKey(u, repo))
}

// DeleteUserSubscriptions removes every record a chat user has, for every
// repository.
func (db *DB) DeleteUserSubscriptions(ctx context.Context, u chat.User) error {
	recs, err := db.s.List(ctx, userSubscriptionsPrefix(u))
	if err != nil {
		return err
	}
	for _, rec := range recs {
		if err := db.s.Delete(ctx, rec.Key); err != nil {
			return err
		}
	}
	return nil
}
