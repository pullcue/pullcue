// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package settings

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
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// Limit is the most repositories an account can have on. It keeps the screens
// that list them within the size a chat platform allows.
const Limit = 50

// CheckLimit is how long saving a repository's form may take, checks included.
// It is one figure for several calls to GitHub, one after another. Nobody waits
// for the answer to the form meanwhile: whoever calls has given it already.
const CheckLimit = 22 * time.Second

// availableLimit is how long Read may take to ask GitHub whether each
// repository that is on is still covered by an installation.
const availableLimit = 2 * time.Second

var (
	// ErrAlreadyOn is what Add returns, with the account's record, when the
	// repository is on already.
	ErrAlreadyOn = errors.New("the repository is on already")
	// ErrNotOn is what Silence returns when the repository is not on.
	ErrNotOn = errors.New("the repository is not on")
)

// Reason is why a change was refused.
type Reason string

// The reasons for a refusal.
const (
	// ReasonNotLinked means the GitHub account is not linked to the chat
	// user who asked.
	ReasonNotLinked Reason = "not linked"
	// ReasonRepository means the repository is not one PullCue is
	// installed on and the account can read, or was not written as
	// owner/name.
	ReasonRepository Reason = "repository"
	// ReasonTooSlow means checking the repository took too long.
	ReasonTooSlow Reason = "too slow"
	// ReasonLimit means the account has Limit repositories on already.
	ReasonLimit Reason = "limit"
)

// Refusal is a change that was not made, with a message a person can act on.
type Refusal struct {
	Reason  Reason
	Message string
}

func (r *Refusal) Error() string {
	return "change refused (" + string(r.Reason) + "): " + r.Message
}

// The messages of refusals.
const (
	msgNotLinked = "Link your GitHub account first. PullCue needs it to check that you can read the repository."
	msgTooSlow   = "GitHub did not answer in time, so the repository could not be checked and your subscription was not saved. Try again in a minute."
	msgNotAName  = "Write the repository as owner/name, such as acme/api."
)

// MsgLimit says that the account is at the limit. It is the form's message:
// an offer says it in words of its own, which OfferRefused gives.
var MsgLimit = fmt.Sprintf("You have %d subscriptions, the most PullCue allows. Unsubscribe from one on the App Home tab first.", Limit)

// cantFind is the one message for a repository that does not exist, that no
// installation covers or that the account cannot read, so that it does not say
// which.
func cantFind(name string) string {
	return "PullCue can't find " + name + ", or your GitHub account can't read it."
}

// DefaultFilters are the filters a repository starts with when it is turned
// on.
func DefaultFilters() records.RepoFilters {
	return records.RepoFilters{RequiredChecksOnly: true}
}

// Change is what a person changed about a repository. What it does not name
// stays as it is.
type Change struct {
	// Set are the boxes to set for the repository, on each delivery.
	Set map[records.DeliveryName]records.Boxes
	// Follow are the boxes to return to the person's defaults. One that is
	// in Set too is returned.
	Follow map[records.DeliveryName][]records.Kind
	// The filters, each nil if it was not changed.
	RequireLabels      *[]string
	ExcludeLabels      *[]string
	RequiredChecksOnly *bool
	IgnoreChecks       *[]string
	IgnoreWorkflows    *[]string
}

// apply makes the change to a record.
func (c Change) apply(r *records.PersonRepo) {
	for d, set := range c.Set {
		for k, on := range set {
			if r.Boxes == nil {
				r.Boxes = map[records.DeliveryName]records.Boxes{}
			}
			if r.Boxes[d] == nil {
				r.Boxes[d] = records.Boxes{}
			}
			r.Boxes[d][k] = on
		}
	}
	for d, kinds := range c.Follow {
		for _, k := range kinds {
			delete(r.Boxes[d], k)
		}
	}
	for _, f := range []struct{ from, to *[]string }{
		{c.RequireLabels, &r.Filters.RequireLabels},
		{c.ExcludeLabels, &r.Filters.ExcludeLabels},
		{c.IgnoreChecks, &r.Filters.IgnoreChecks},
		{c.IgnoreWorkflows, &r.Filters.IgnoreWorkflows},
	} {
		if f.from != nil {
			*f.to = slices.Clone(*f.from)
		}
	}
	if c.RequiredChecksOnly != nil {
		r.Filters.RequiredChecksOnly = *c.RequiredChecksOnly
	}
}

// boxes are the boxes the change names, to set or to return.
func (c Change) boxes() map[records.DeliveryName][]records.Kind {
	out := kindsOf(c.Set)
	for d, kinds := range c.Follow {
		out[d] = append(out[d], kinds...)
	}
	return out
}

func kindsOf(m map[records.DeliveryName]records.Boxes) map[records.DeliveryName][]records.Kind {
	out := map[records.DeliveryName][]records.Kind{}
	for d, set := range m {
		for k := range set {
			out[d] = append(out[d], k)
		}
	}
	return out
}

// ParseLabels reads labels as a person writes them, separated by commas.
// Each is trimmed, and blanks and repeats are left out. Repeats are found
// without regard to case, as labels are matched.
func ParseLabels(s string) []string { return split(s, ",") }

// ParseNames reads the names of checks or workflows as a person writes them,
// one per line, as ParseLabels does.
func ParseNames(s string) []string { return split(s, "\n") }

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

// Settings are everything an account has chosen, as the screens show it.
type Settings struct {
	Person records.Person
	// Deliveries are the deployment's deliveries, in order.
	Deliveries []PersonDelivery
	// Repositories are those the account has a record for, in every state, by
	// name, or only the one asked for.
	Repositories []Repository
}

// PersonDelivery is a delivery as it stands for a person.
type PersonDelivery struct {
	Delivery
	// On is whether the person has it connected now.
	On bool
	// Defaults are the person's default boxes on it, or nil if they have
	// never had it connected.
	Defaults []Box
}

// Repository is a repository as it stands for a person.
type Repository struct {
	records.PersonRepo
	// Results are the repository's boxes on each delivery the person has had
	// connected, as Boxes gives them.
	Results map[records.DeliveryName][]Box
	// Available is false when the repository is on and GitHub said that no
	// installation covers it now.
	Available bool
}

// Service reads and changes what people have chosen. Every operation is for
// one GitHub account, and the caller says whose: a chat user's are those
// Accounts and AccountOf give.
type Service struct {
	db         *records.DB
	access     *access.Checker
	github     access.GitHub
	sender     chat.Sender
	deliveries Deliveries
	now        func() time.Time
	log        *slog.Logger
	// githubWeb is the GitHub site an offer's repository links to.
	githubWeb string
}

// Deps is what a Service is built from.
type Deps struct {
	Records *records.DB
	GitHub  access.GitHub
	// Sender edits an offer once it is answered.
	Sender     chat.Sender
	Deliveries Deliveries
	Now        func() time.Time
	// Log is where failures that change nothing for the person are reported.
	// Nil discards them.
	Log *slog.Logger
	// GitHubWeb is the GitHub site people visit, with no trailing slash,
	// which an offer's repository links to. Empty means no link.
	GitHubWeb string
}

// NewService returns a Service.
func NewService(d Deps) *Service {
	log := d.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{db: d.Records, access: access.NewChecker(d.GitHub), github: d.GitHub, sender: d.Sender, deliveries: d.Deliveries,
		now: d.Now, log: log, githubWeb: d.GitHubWeb}
}

// Accounts returns the GitHub accounts linked to a chat user.
func (s *Service) Accounts(ctx context.Context, user chat.User) ([]Account, error) {
	links, err := s.db.LinksFor(ctx, user)
	if err != nil {
		return nil, err
	}
	out := make([]Account, len(links))
	for i, l := range links {
		out[i] = Account{ID: l.GitHubUserID, Login: l.GitHubLogin}
	}
	return out, nil
}

// AccountOf returns the account with an ID that came back from a button or a
// form, if it is linked to the chat user who pressed. If it is not, it returns
// a *Refusal.
func (s *Service) AccountOf(ctx context.Context, user chat.User, id records.GitHubUserID) (Account, error) {
	accounts, err := s.Accounts(ctx, user)
	if err != nil {
		return Account{}, err
	}
	for _, a := range accounts {
		if a.ID == id {
			return a, nil
		}
	}
	return Account{}, &Refusal{Reason: ReasonNotLinked, Message: msgNotLinked}
}

// Read returns everything an account has chosen. GitHub is asked about all the
// repositories that are on at once, for at most availableLimit. One it does not
// answer for is taken as available, so that nothing false is shown, and the
// failure is logged.
func (s *Service) Read(ctx context.Context, a Account) (Settings, error) {
	out, err := s.read(ctx, a, func() ([]records.PersonRepo, error) { return s.db.PersonRepos(ctx, a.ID) })
	if err != nil {
		return Settings{}, err
	}
	s.available(ctx, a, out.Repositories)
	return out, nil
}

// ReadRepository returns what Read does with only one repository, if the
// account has a record for it, and without asking GitHub, so that a form can
// be drawn at once. The repository is given as available. With repo 0 there is
// none.
func (s *Service) ReadRepository(ctx context.Context, a Account, repo records.RepositoryID) (Settings, error) {
	return s.read(ctx, a, func() ([]records.PersonRepo, error) {
		if repo == 0 {
			return nil, nil
		}
		r, found, err := s.db.PersonRepo(ctx, a.ID, repo)
		if err != nil || !found {
			return nil, err
		}
		return []records.PersonRepo{r}, nil
	})
}

// read reads the person, the deliveries and the repositories that list
// returns, each as available.
func (s *Service) read(ctx context.Context, a Account, list func() ([]records.PersonRepo, error)) (Settings, error) {
	p, err := s.deliveries.Person(ctx, s.db, a, s.now())
	if err != nil {
		return Settings{}, err
	}
	out := Settings{Person: p}
	for _, d := range s.deliveries.All {
		pd := PersonDelivery{Delivery: d}
		if pd.On, err = d.Connected(ctx, a.ID); err != nil {
			return Settings{}, fmt.Errorf("asking whether the delivery %s is connected: %w", d.Name, err)
		}
		if _, met := p.Deliveries[d.Name]; met {
			pd.Defaults = Boxes(p, records.PersonRepo{}, d.Name)
		}
		out.Deliveries = append(out.Deliveries, pd)
	}
	repos, err := list()
	if err != nil {
		return Settings{}, err
	}
	for _, r := range repos {
		results := map[records.DeliveryName][]Box{}
		for _, d := range out.Deliveries {
			if d.Defaults != nil {
				results[d.Name] = Boxes(p, r, d.Name)
			}
		}
		out.Repositories = append(out.Repositories, Repository{PersonRepo: r, Results: results, Available: true})
	}
	slices.SortFunc(out.Repositories, func(a, b Repository) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.RepositoryName), strings.ToLower(b.RepositoryName)),
			cmp.Compare(a.Repository, b.Repository))
	})
	return out, nil
}

// available asks GitHub which of the repositories that are on an installation
// still covers.
func (s *Service) available(ctx context.Context, a Account, repos []Repository) {
	ctx, cancel := context.WithTimeout(ctx, availableLimit)
	defer cancel()
	errs := make([]error, len(repos))
	var wg sync.WaitGroup
	for i := range repos {
		if repos[i].State != records.RepoOn {
			continue
		}
		wg.Go(func() {
			ok, err := s.access.Available(ctx, repos[i].Repository)
			if err != nil {
				errs[i] = err
				return
			}
			repos[i].Available = ok
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		s.log.Warn("could not ask GitHub whether each repository is still available; showing them as available",
			"github_user_id", a.ID, "err", err)
	}
}

// ChangeDefaults sets the default boxes named, on each delivery named, and
// leaves the rest as they are.
func (s *Service) ChangeDefaults(ctx context.Context, a Account, set map[records.DeliveryName]records.Boxes) (records.Person, error) {
	for try := 1; ; try++ {
		p, err := s.person(ctx, a, kindsOf(set))
		if err != nil || len(set) == 0 {
			return p, err
		}
		for d, boxes := range set {
			for k, on := range boxes {
				p.Deliveries[d].Defaults[k] = on
			}
		}
		p.ChangedAt = s.now()
		if a.Login != "" {
			p.Login = a.Login
		}
		saved, err := s.db.PutPerson(ctx, p)
		if errors.Is(err, records.ErrConflict) && try < maxTries {
			continue
		}
		return saved, err
	}
}

// person reads an account's person, and checks that the boxes named are ones a
// screen could have shown them: kinds there are, on deliveries they have had
// connected.
func (s *Service) person(ctx context.Context, a Account, boxes map[records.DeliveryName][]records.Kind) (records.Person, error) {
	p, err := s.deliveries.Person(ctx, s.db, a, s.now())
	if err != nil {
		return records.Person{}, err
	}
	for d, kinds := range boxes {
		if _, met := p.Deliveries[d]; !met {
			return records.Person{}, fmt.Errorf("the GitHub user %d has never connected the delivery %q", a.ID, d)
		}
		for _, k := range kinds {
			if !slices.Contains(Kinds(), k) {
				return records.Person{}, fmt.Errorf("there is no kind of notification %q", k)
			}
		}
	}
	return p, nil
}

// Add turns on a repository typed as owner/name, with the changes the form
// makes to what a repository starts with. The repository is checked first,
// and so is the limit, all within CheckLimit. One that is on already is not
// changed: Add returns it with ErrAlreadyOn. A refusal is a *Refusal.
func (s *Service) Add(ctx context.Context, a Account, typed string, c Change) (_ records.PersonRepo, err error) {
	ctx, cancel := context.WithTimeout(ctx, CheckLimit)
	defer cancel()
	defer func(start time.Time) { err = s.failed(ctx, start, a, err) }(time.Now())
	owner, name, ok := strings.Cut(strings.TrimSpace(typed), "/")
	if !ok || owner == "" || name == "" || strings.ContainsAny(owner+name, "/ \t\r\n") {
		return records.PersonRepo{}, &Refusal{Reason: ReasonRepository, Message: msgNotAName}
	}
	if _, err := s.person(ctx, a, c.boxes()); err != nil {
		return records.PersonRepo{}, err
	}
	return s.turnOn(ctx, a, access.Repo{Owner: owner, Name: name}, func(r *records.PersonRepo, was records.RepoState) error {
		if was == records.RepoOn {
			return ErrAlreadyOn
		}
		reset(r)
		c.apply(r)
		return nil
	})
}

// TurnOn turns a repository on, as an offer's Subscribe button does. One that
// is on already keeps what was chosen for it, and any other starts afresh. The
// repository is checked first, and so is the limit. A refusal is a *Refusal.
func (s *Service) TurnOn(ctx context.Context, a Account, repo records.RepositoryID) (_ records.PersonRepo, err error) {
	defer func(start time.Time) { err = s.failed(ctx, start, a, err) }(time.Now())
	r, err := s.stored(ctx, a, repo)
	if err != nil {
		return records.PersonRepo{}, err
	}
	return s.turnOn(ctx, a, r, func(r *records.PersonRepo, was records.RepoState) error {
		if was != records.RepoOn {
			reset(r)
		}
		return nil
	})
}

// ChangeRepository changes what was chosen for a repository. The repository is
// checked first, and so is the limit, all within CheckLimit. One that was
// ignored while the form was open is turned on again, with what was chosen for
// it before. A refusal is a *Refusal.
func (s *Service) ChangeRepository(ctx context.Context, a Account, repo records.RepositoryID, c Change) (_ records.PersonRepo, err error) {
	ctx, cancel := context.WithTimeout(ctx, CheckLimit)
	defer cancel()
	defer func(start time.Time) { err = s.failed(ctx, start, a, err) }(time.Now())
	if _, err := s.person(ctx, a, c.boxes()); err != nil {
		return records.PersonRepo{}, err
	}
	r, err := s.stored(ctx, a, repo)
	if err != nil {
		return records.PersonRepo{}, err
	}
	return s.turnOn(ctx, a, r, func(r *records.PersonRepo, was records.RepoState) error {
		if was != records.RepoOn && was != records.RepoIgnored {
			reset(r)
		}
		c.apply(r)
		return nil
	})
}

// UseDefaults returns every box of a repository that is on to the person's
// defaults, on one delivery. The filters and the other deliveries' boxes stay.
// Nothing is checked on GitHub, since it only undoes a choice. If the
// repository is not on, UseDefaults returns ErrNotOn.
func (s *Service) UseDefaults(ctx context.Context, a Account, repo records.RepositoryID, d records.DeliveryName) (records.PersonRepo, error) {
	return s.apply(ctx, a, repo, func(r *records.PersonRepo, was records.RepoState) error {
		if was != records.RepoOn {
			return ErrNotOn
		}
		delete(r.Boxes, d)
		return nil
	})
}

// Ignore sets an account's record for a repository to ignored, whatever it
// was, so that nothing is sent about it and it is not offered again. This is
// both turning an offer down and removing a repository. Nothing is checked, so
// that a repository that has gone can still be removed.
func (s *Service) Ignore(ctx context.Context, a Account, repo records.RepositoryID) (records.PersonRepo, error) {
	return s.apply(ctx, a, repo, func(r *records.PersonRepo, was records.RepoState) error {
		if was == "" {
			reset(r)
		}
		r.State = records.RepoIgnored
		return nil
	})
}

// Silence stops a delivery's notifications about a repository that is on, or
// starts them again with silenced false. The repository stays on for the
// other deliveries. If it is not on, Silence returns ErrNotOn.
func (s *Service) Silence(ctx context.Context, a Account, repo records.RepositoryID, d records.DeliveryName, silenced bool) (records.PersonRepo, error) {
	if _, err := s.person(ctx, a, map[records.DeliveryName][]records.Kind{d: nil}); err != nil {
		return records.PersonRepo{}, err
	}
	return s.apply(ctx, a, repo, func(r *records.PersonRepo, was records.RepoState) error {
		if was != records.RepoOn {
			return ErrNotOn
		}
		r.Silenced = slices.DeleteFunc(slices.Clone(r.Silenced), func(x records.DeliveryName) bool { return x == d })
		if silenced {
			r.Silenced = append(r.Silenced, d)
		}
		return nil
	})
}

// AnswerOffer applies the press of an offer's Subscribe button, or of Ignore
// repository with on false, whatever the record's state is now: the last
// decision wins. Then it edits the offer, the message the button is in, to
// show the result without buttons. The button names the account the offer was
// for, which must be linked to the user who pressed. A refusal is shown in the
// offer, which keeps its buttons, and is not returned.
func (s *Service) AnswerOffer(ctx context.Context, user chat.User, offer chat.MessageRef, id records.GitHubUserID, repo records.RepositoryID, on bool) error {
	var r records.PersonRepo
	a, err := s.AccountOf(ctx, user, id)
	switch {
	case err != nil:
	case on:
		r, err = s.TurnOn(ctx, a, repo)
	default:
		r, err = s.Ignore(ctx, a, repo)
	}
	var msg chat.Message
	refusal, refused := errors.AsType[*Refusal](err)
	switch {
	case refused:
		stored, _, err := s.db.PersonRepo(ctx, id, repo)
		if err != nil {
			return err
		}
		// The name is shown to someone the account is not linked to only if
		// this is the message that told it to them.
		name := stored.RepositoryName
		if refusal.Reason == ReasonNotLinked && stored.Offer != offer {
			name = ""
		}
		msg = OfferRefused(name, id, repo, refusal, s.githubWeb)
	case err != nil:
		return err
	default:
		msg = OfferAnswered(r, s.githubWeb)
	}
	if offer == "" {
		return nil
	}
	return s.sender.Edit(ctx, offer, msg)
}

// reset gives a record what a repository starts with: every box as the
// person's defaults, silenced nowhere, and the default filters.
func reset(r *records.PersonRepo) {
	r.Boxes, r.Silenced, r.Filters = nil, nil, DefaultFilters()
}

// stored names a repository by its ID and the name in the account's record for
// it, which may be out of date, or empty if there is none.
func (s *Service) stored(ctx context.Context, a Account, repo records.RepositoryID) (access.Repo, error) {
	r, _, err := s.db.PersonRepo(ctx, a.ID, repo)
	if err != nil {
		return access.Repo{}, err
	}
	owner, name, _ := strings.Cut(r.RepositoryName, "/")
	return access.Repo{Owner: owner, Name: name, ID: repo}, nil
}

// turnOn checks a repository and the limit, makes a change to the account's
// record for it, and sets it to on. If the change returns ErrAlreadyOn, the
// record is returned with it, unchanged.
func (s *Service) turnOn(ctx context.Context, a Account, repo access.Repo, change changeFunc) (records.PersonRepo, error) {
	name := repo.String()
	if repo.Owner == "" {
		name = "this repository"
	}
	res := s.access.Check(ctx, access.NewPeople(s.github, s.db, s.log), repo,
		[]githubapp.Account{{ID: int64(a.ID), Login: a.Login}})
	if res.Err != nil {
		return records.PersonRepo{}, fmt.Errorf("checking %s: %w", name, res.Err)
	}
	if !res.Readable {
		return records.PersonRepo{}, &Refusal{Reason: ReasonRepository, Message: cantFind(name)}
	}
	id := records.RepositoryID(res.Repository.ID)

	all, err := s.db.PersonRepos(ctx, a.ID)
	if err != nil {
		return records.PersonRepo{}, err
	}
	others := 0
	for _, r := range all {
		if r.Repository != id && r.State == records.RepoOn {
			others++
		}
	}
	return s.apply(ctx, a, id, func(r *records.PersonRepo, was records.RepoState) error {
		if was != records.RepoOn && others >= Limit {
			return &Refusal{Reason: ReasonLimit, Message: MsgLimit}
		}
		if err := change(r, was); err != nil {
			return err
		}
		r.State = records.RepoOn
		r.RepositoryName = res.Repository.FullName
		return nil
	})
}

// changeFunc changes a record. was is the state it had, or "" if there was
// none.
type changeFunc func(r *records.PersonRepo, was records.RepoState) error

// apply reads an account's record for a repository, changes it and writes it
// with the version it read, or creates it if there is none. If the record
// changes in between, it reads it and changes it again, so that the last
// decision wins. If the change returns an error, nothing is written, and the
// record is returned with it as it was.
func (s *Service) apply(ctx context.Context, a Account, repo records.RepositoryID, change changeFunc) (records.PersonRepo, error) {
	for try := 1; ; try++ {
		before, found, err := s.db.PersonRepo(ctx, a.ID, repo)
		if err != nil {
			return records.PersonRepo{}, err
		}
		r := before
		if !found {
			r = records.PersonRepo{Person: a.ID, Repository: repo}
		}
		if err := change(&r, before.State); err != nil {
			return before, err
		}
		r.ChangedAt = s.now()
		var saved records.PersonRepo
		if found {
			saved, err = s.db.PutPersonRepo(ctx, r)
		} else {
			saved, err = s.db.CreatePersonRepo(ctx, r)
		}
		if errors.Is(err, records.ErrConflict) && try < maxTries {
			continue
		}
		return saved, err
	}
}

// failed is the error that turning on or changing a repository returns when it
// ended in err. A refusal, and ErrAlreadyOn, are as they are. Anything else is
// logged with how long it all took, since start, and running out of time becomes
// the refusal that says so.
func (s *Service) failed(ctx context.Context, start time.Time, a Account, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*Refusal](err); ok || errors.Is(err, ErrAlreadyOn) {
		return err
	}
	s.log.Warn("could not check or save a subscription", "github_user_id", a.ID, "duration", time.Since(start), "err", err)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &Refusal{Reason: ReasonTooSlow, Message: msgTooSlow}
	}
	return err
}
