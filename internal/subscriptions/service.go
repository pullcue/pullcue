package subscriptions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/access"
	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
)

// Limit is the most repositories a user can be subscribed to. It keeps the
// App Home tab, which lists them, within Slack's limit on a view's size.
const Limit = 50

// SaveLimit is how long saving the form may take, checks included. Slack
// waits 3 seconds for the answer to a form.
const SaveLimit = 2500 * time.Millisecond

// availableLimit is how long List may take to ask GitHub whether each
// subscribed repository is still covered by an installation.
const availableLimit = 2 * time.Second

// maxTries is how many times a change is read and written when the record
// changes between the two.
const maxTries = 5

// ErrAlreadySubscribed is what Save returns, with the subscription, when a
// repository typed as new is one the user is subscribed to already.
var ErrAlreadySubscribed = errors.New("already subscribed to the repository")

// Reason is why a subscription was refused.
type Reason string

// The reasons for a refusal.
const (
	// ReasonNotLinked means the user has no linked GitHub account, so what
	// they can read is unknown.
	ReasonNotLinked Reason = "not linked"
	// ReasonRepository means the repository is not one PullCue is
	// installed on and the user can read, or was not written as owner/name.
	ReasonRepository Reason = "repository"
	// ReasonTooSlow means checking the repository took too long.
	ReasonTooSlow Reason = "too slow"
	// ReasonLimit means the user is subscribed to Limit repositories
	// already.
	ReasonLimit Reason = "limit"
)

// Refusal is a subscription that was not made, with a message a user can act
// on.
type Refusal struct {
	Reason  Reason
	Message string
}

func (r *Refusal) Error() string {
	return "subscription refused (" + string(r.Reason) + "): " + r.Message
}

// The messages of refusals.
const (
	msgNotLinked = "Link your GitHub account first. PullCue needs it to check that you can read the repository."
	msgTooSlow   = "Checking the repository took too long. Try again."
	msgNotAName  = "Write the repository as owner/name, such as acme/api."
)

// MsgLimit says that the user is at the limit. It is the form's message: an
// offer says it in words of its own, which OfferRefused gives.
var MsgLimit = fmt.Sprintf("You have %d subscriptions, the most PullCue allows. Unsubscribe from one on the App Home tab first.", Limit)

// cantFind is the one message for a repository that does not exist, that no
// installation covers or that the user cannot read, so that it does not say
// which.
func cantFind(name string) string {
	return "PullCue can't find " + name + ", or your GitHub account can't read it."
}

// Edit is a subscription as a user wrote it in the form.
type Edit struct {
	// Repository is owner/name, as typed for a new subscription.
	// RepositoryID names the repository instead, when the form was opened
	// for one, and then Repository is ignored.
	Repository   string
	RepositoryID records.RepositoryID

	ReviewsComplete    bool
	ChangesRequested   bool
	ChecksFailed       bool
	RequiredChecksOnly bool
	WorkflowFailed     bool
	// RequireLabels and ExcludeLabels are labels separated by commas.
	RequireLabels string
	ExcludeLabels string
	// IgnoreChecks and IgnoreWorkflows are names, one per line.
	IgnoreChecks    string
	IgnoreWorkflows string
}

// EditOf gives a subscription's settings as the form shows them.
func EditOf(repo records.RepositoryID, s records.SubscriptionSettings) Edit {
	return Edit{
		RepositoryID:       repo,
		ReviewsComplete:    s.ReviewsComplete,
		ChangesRequested:   s.ChangesRequested,
		ChecksFailed:       s.ChecksFailed,
		RequiredChecksOnly: s.RequiredChecksOnly,
		WorkflowFailed:     s.WorkflowFailed,
		RequireLabels:      strings.Join(s.RequireLabels, ", "),
		ExcludeLabels:      strings.Join(s.ExcludeLabels, ", "),
		IgnoreChecks:       strings.Join(s.IgnoreChecks, "\n"),
		IgnoreWorkflows:    strings.Join(s.IgnoreWorkflows, "\n"),
	}
}

// Settings reads an edit's settings: labels separated by commas, names one
// per line, each trimmed, with blanks and repeats left out. Repeats are found
// without regard to case, as labels and names are matched.
func (e Edit) Settings() records.SubscriptionSettings {
	return records.SubscriptionSettings{
		ReviewsComplete:    e.ReviewsComplete,
		ChangesRequested:   e.ChangesRequested,
		ChecksFailed:       e.ChecksFailed,
		RequiredChecksOnly: e.RequiredChecksOnly,
		WorkflowFailed:     e.WorkflowFailed,
		RequireLabels:      split(e.RequireLabels, ","),
		ExcludeLabels:      split(e.ExcludeLabels, ","),
		IgnoreChecks:       split(e.IgnoreChecks, "\n"),
		IgnoreWorkflows:    split(e.IgnoreWorkflows, "\n"),
	}
}

func split(s, sep string) []string {
	out := []string{}
	for part := range strings.SplitSeq(s, sep) {
		part = strings.TrimSpace(part)
		if part != "" && !slices.ContainsFunc(out, func(x string) bool { return strings.EqualFold(x, part) }) {
			out = append(out, part)
		}
	}
	return out
}

// Listed is a subscription as the App Home tab lists it.
type Listed struct {
	records.Subscription
	// Available is false when GitHub said that no installation covers the
	// repository now.
	Available bool
}

// Service lists a user's subscriptions and changes them, checking each
// repository a user subscribes to first.
type Service struct {
	db     *records.DB
	access *access.Checker
	sender chat.Sender
	now    func() time.Time
	log    *slog.Logger
	// githubWeb is the GitHub site an offer's repository links to.
	githubWeb string
}

// Deps is what a Service is built from.
type Deps struct {
	Records *records.DB
	GitHub  access.GitHub
	// Sender edits an offer once it is answered.
	Sender chat.Sender
	Now    func() time.Time
	// Log is where failures that change nothing for the user are reported.
	// Nil discards them.
	Log *slog.Logger
	// GitHubWeb is the GitHub site users visit, with no trailing slash,
	// which an offer's repository links to. Empty means no link.
	GitHubWeb string
}

// NewService returns a Service.
func NewService(d Deps) *Service {
	log := d.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{db: d.Records, access: access.NewChecker(d.GitHub), sender: d.Sender, now: d.Now, log: log,
		githubWeb: d.GitHubWeb}
}

// List returns the repositories a user is subscribed to, by name, each with
// whether an installation still covers it. GitHub is asked about all of them
// at once, for at most availableLimit. One it does not answer for is taken
// as available, so that nothing false is shown, and the failure is logged.
func (s *Service) List(ctx context.Context, user chat.User) ([]Listed, error) {
	all, err := s.db.UserSubscriptions(ctx, user)
	if err != nil {
		return nil, err
	}
	var out []Listed
	for _, sub := range all {
		if sub.State == records.SubscriptionSubscribed {
			out = append(out, Listed{Subscription: sub, Available: true})
		}
	}
	slices.SortFunc(out, func(a, b Listed) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.RepositoryName), strings.ToLower(b.RepositoryName)),
			cmp.Compare(a.Repository, b.Repository))
	})

	ctx, cancel := context.WithTimeout(ctx, availableLimit)
	defer cancel()
	errs := make([]error, len(out))
	var wg sync.WaitGroup
	for i := range out {
		wg.Go(func() {
			ok, err := s.access.Available(ctx, out[i].Repository)
			if err != nil {
				errs[i] = err
				return
			}
			out[i].Available = ok
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		s.log.Warn("could not ask GitHub whether each subscribed repository is still available; showing them as available",
			"chat_user", user.ID, "err", err)
	}
	return out, nil
}

// Subscribe subscribes a user to a repository, as an offer's Subscribe
// button does: with the default settings, or with its own if the user is
// subscribed already. The repository is checked first, and so is the
// limit. A refusal is a *Refusal.
func (s *Service) Subscribe(ctx context.Context, user chat.User, repo records.RepositoryID) (records.Subscription, error) {
	r, err := s.stored(ctx, user, repo)
	if err != nil {
		return records.Subscription{}, err
	}
	return s.subscribe(ctx, user, r, nil, false)
}

// Save saves the subscription form: it subscribes the user to the
// repository the edit names, with its settings, or changes the settings of
// one they are subscribed to. The repository is checked first, and so is
// the limit, all within SaveLimit. A repository typed as new that the user
// is subscribed to already is not changed: Save returns it with
// ErrAlreadySubscribed. A refusal is a *Refusal.
func (s *Service) Save(ctx context.Context, user chat.User, e Edit) (records.Subscription, error) {
	checkCtx, cancel := context.WithTimeout(ctx, SaveLimit)
	defer cancel()
	var r access.Repo
	typed := e.RepositoryID == 0
	if typed {
		owner, name, ok := strings.Cut(strings.TrimSpace(e.Repository), "/")
		if !ok || owner == "" || name == "" || strings.ContainsAny(owner+name, "/ \t\r\n") {
			return records.Subscription{}, &Refusal{Reason: ReasonRepository, Message: msgNotAName}
		}
		r = access.Repo{Owner: owner, Name: name}
	} else {
		var err error
		if r, err = s.stored(checkCtx, user, e.RepositoryID); err != nil {
			return records.Subscription{}, err
		}
	}
	settings := e.Settings()
	return s.subscribe(checkCtx, user, r, &settings, typed)
}

// Decline sets a user's record for a repository to declined, whatever it
// was, so that it is not offered again. This is both turning an offer down
// and unsubscribing. Nothing is checked, so that a repository that has gone
// can still be unsubscribed from.
func (s *Service) Decline(ctx context.Context, user chat.User, repo records.RepositoryID) (records.Subscription, error) {
	return s.apply(ctx, user, repo, func(sub *records.Subscription, found bool) error {
		if !found {
			sub.Settings = Defaults()
		}
		sub.State = records.SubscriptionDeclined
		return nil
	})
}

// AnswerOffer applies the press of an offer's Subscribe button, or of Ignore
// repository with subscribe false, whatever the record's state is now:
// the last decision wins. Then it edits the offer, the message the button
// is in, to show the result without buttons. A refusal is shown in the
// offer, which keeps its buttons, and is not returned.
func (s *Service) AnswerOffer(ctx context.Context, user chat.User, offer chat.MessageRef, repo records.RepositoryID, subscribe bool) error {
	var sub records.Subscription
	var err error
	if subscribe {
		sub, err = s.Subscribe(ctx, user, repo)
	} else {
		sub, err = s.Decline(ctx, user, repo)
	}
	var msg chat.Message
	refusal, refused := errors.AsType[*Refusal](err)
	switch {
	case refused:
		stored, _, err := s.db.Subscription(ctx, user, repo)
		if err != nil {
			return err
		}
		msg = OfferRefused(stored.RepositoryName, repo, refusal, s.githubWeb)
	case err != nil:
		return err
	default:
		msg = OfferAnswered(sub, s.githubWeb)
	}
	if offer == "" {
		return nil
	}
	return s.sender.Edit(ctx, offer, msg)
}

// stored names a repository the user has a record for, by its ID and the
// name in the record, which may be out of date or empty.
func (s *Service) stored(ctx context.Context, user chat.User, repo records.RepositoryID) (access.Repo, error) {
	sub, _, err := s.db.Subscription(ctx, user, repo)
	if err != nil {
		return access.Repo{}, err
	}
	owner, name, _ := strings.Cut(sub.RepositoryName, "/")
	return access.Repo{Owner: owner, Name: name, ID: repo}, nil
}

// subscribe checks a repository and the limit, and then sets the user's
// record for it to subscribed. With settings nil, a record that was not
// subscribed gets the defaults, and one that was keeps its own. With typed,
// a repository the user is subscribed to already is returned unchanged with
// ErrAlreadySubscribed.
func (s *Service) subscribe(ctx context.Context, user chat.User, r access.Repo, settings *records.SubscriptionSettings, typed bool) (records.Subscription, error) {
	name := r.String()
	if r.Owner == "" {
		name = "this repository"
	}
	links, err := s.db.LinksFor(ctx, user)
	if err != nil {
		return records.Subscription{}, tooSlow(ctx, err)
	}
	if len(links) == 0 {
		return records.Subscription{}, &Refusal{Reason: ReasonNotLinked, Message: msgNotLinked}
	}
	logins := make([]string, len(links))
	for i, l := range links {
		logins[i] = l.GitHubLogin
	}
	res := s.access.Check(ctx, r, logins)
	if res.Err != nil {
		return records.Subscription{}, tooSlow(ctx, fmt.Errorf("checking %s: %w", name, res.Err))
	}
	if !res.Readable {
		return records.Subscription{}, &Refusal{Reason: ReasonRepository, Message: cantFind(name)}
	}
	repo := records.RepositoryID(res.Repository.ID)

	all, err := s.db.UserSubscriptions(ctx, user)
	if err != nil {
		return records.Subscription{}, tooSlow(ctx, err)
	}
	others := 0
	for _, sub := range all {
		if sub.Repository == repo {
			if typed && sub.State == records.SubscriptionSubscribed {
				return sub, ErrAlreadySubscribed
			}
			continue
		}
		if sub.State == records.SubscriptionSubscribed {
			others++
		}
	}
	saved, err := s.apply(ctx, user, repo, func(sub *records.Subscription, found bool) error {
		wasSubscribed := found && sub.State == records.SubscriptionSubscribed
		if !wasSubscribed && others >= Limit {
			return &Refusal{Reason: ReasonLimit, Message: MsgLimit}
		}
		switch {
		case settings != nil:
			sub.Settings = *settings
		case !wasSubscribed:
			sub.Settings = Defaults()
		}
		sub.State = records.SubscriptionSubscribed
		sub.RepositoryName = res.Repository.FullName
		return nil
	})
	return saved, tooSlow(ctx, err)
}

// apply reads a user's record for a repository, changes it and writes it
// with the version it read, or creates it if there is none. If the record
// changes in between, it reads it and changes it again, so that the last
// decision wins.
func (s *Service) apply(ctx context.Context, user chat.User, repo records.RepositoryID,
	change func(sub *records.Subscription, found bool) error) (records.Subscription, error) {
	for try := 1; ; try++ {
		sub, found, err := s.db.Subscription(ctx, user, repo)
		if err != nil {
			return records.Subscription{}, err
		}
		if !found {
			sub = records.Subscription{User: user, Repository: repo}
		}
		if err := change(&sub, found); err != nil {
			return records.Subscription{}, err
		}
		sub.ChangedAt = s.now()
		var saved records.Subscription
		if found {
			saved, err = s.db.PutSubscription(ctx, sub)
		} else {
			saved, err = s.db.CreateSubscription(ctx, sub)
		}
		if errors.Is(err, records.ErrConflict) && try < maxTries {
			continue
		}
		return saved, err
	}
}

// tooSlow turns running out of time into the refusal that says so.
func tooSlow(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*Refusal](err); ok {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &Refusal{Reason: ReasonTooSlow, Message: msgTooSlow}
	}
	return err
}
