// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/store"
)

// Kind is a kind of personal notification, as stored. The settings package
// names the ones there are.
type Kind string

// DeliveryName names a place a person's notifications go, as stored.
type DeliveryName string

// Boxes are the boxes that are set, for each kind of notification: true for
// ticked and false for cleared. A kind that is absent is not set.
type Boxes map[Kind]bool

// Person is what a GitHub account's owner has chosen for every repository.
//
// A person read with Person carries their Version, so a copy that is changed
// and passed to PutPerson is written only if the record has not changed since.
type Person struct {
	ID GitHubUserID
	// Login is the login when the record was last written, for display.
	Login string
	// Deliveries holds each delivery the person has ever had connected.
	Deliveries map[DeliveryName]PersonDelivery
	// ChangedAt is when the record was last written.
	ChangedAt time.Time
	Version   Version
}

// PersonDelivery is one delivery of a person's.
type PersonDelivery struct {
	// ConnectedAt is when the delivery was first found connected.
	ConnectedAt time.Time
	// Defaults are the boxes of every repository that does not set its own.
	Defaults Boxes
}

// RepoState is where a person stands on one repository's notifications.
type RepoState string

// The states of a person's repository.
const (
	// RepoOffered means PullCue has offered the repository and the person
	// has not answered.
	RepoOffered RepoState = "offered"
	// RepoOn means the person gets notifications about the repository.
	RepoOn RepoState = "on"
	// RepoIgnored means the person turned the repository down or removed it,
	// and is not offered it again.
	RepoIgnored RepoState = "ignored"
)

// RepoFilters narrow down what is sent about a repository, on every delivery.
type RepoFilters struct {
	// RequireLabels must all be on a pull request, and none of
	// ExcludeLabels, for anything to be sent about it.
	RequireLabels []string
	ExcludeLabels []string
	// RequiredChecksOnly limits checks failed to the checks the base branch
	// requires.
	RequiredChecksOnly bool
	// IgnoreChecks are names of checks, and IgnoreWorkflows names of
	// workflows, whose failures send nothing. A name may hold * as a
	// wildcard.
	IgnoreChecks    []string
	IgnoreWorkflows []string
}

// PersonRepo is what a person has chosen for one repository.
//
// One read with PersonRepo or PersonRepos carries its Version, so a copy that
// is changed and passed to PutPersonRepo is written only if the record has not
// changed since.
type PersonRepo struct {
	Person     GitHubUserID
	Repository RepositoryID
	// RepositoryName is the repository's name as owner/name, for display.
	RepositoryName string
	State          RepoState
	// Silenced are the deliveries that get nothing about the repository.
	Silenced []DeliveryName
	// Boxes are the boxes set for this repository, for each delivery. One
	// that is absent follows the person's default.
	Boxes   map[DeliveryName]Boxes
	Filters RepoFilters
	// Offer is the message that offered the repository, if one was sent.
	Offer chat.MessageRef
	// ChangedAt is when the record last changed in anything but the repository's
	// name. For one that is offered it dates the offer.
	ChangedAt time.Time
	Version   Version
}

// personDoc is a person as stored.
type personDoc struct {
	ID         GitHubUserID                       `json:"github_user_id"`
	Login      string                             `json:"github_login"`
	Deliveries map[DeliveryName]personDeliveryDoc `json:"deliveries"`
	ChangedAt  time.Time                          `json:"changed_at"`
}

type personDeliveryDoc struct {
	ConnectedAt time.Time `json:"connected_at"`
	Defaults    Boxes     `json:"defaults"`
}

// personRepoDoc is a person's repository as stored.
type personRepoDoc struct {
	RepositoryID       RepositoryID           `json:"repository_id"`
	RepositoryName     string                 `json:"repository_name"`
	State              RepoState              `json:"state"`
	Silenced           []DeliveryName         `json:"silenced"`
	Boxes              map[DeliveryName]Boxes `json:"boxes"`
	RequireLabels      []string               `json:"require_labels"`
	ExcludeLabels      []string               `json:"exclude_labels"`
	RequiredChecksOnly bool                   `json:"required_checks_only"`
	IgnoreChecks       []string               `json:"ignore_checks"`
	IgnoreWorkflows    []string               `json:"ignore_workflows"`
	Offer              chat.MessageRef        `json:"offer_message_ref,omitempty"`
	ChangedAt          time.Time              `json:"changed_at"`
}

func (p Person) doc() personDoc {
	d := personDoc{ID: p.ID, Login: p.Login, Deliveries: map[DeliveryName]personDeliveryDoc{}, ChangedAt: p.ChangedAt.UTC()}
	for name, v := range p.Deliveries {
		d.Deliveries[name] = personDeliveryDoc{ConnectedAt: v.ConnectedAt.UTC(), Defaults: copyBoxes(v.Defaults)}
	}
	return d
}

func (d personDoc) person(v Version) Person {
	p := Person{ID: d.ID, Login: d.Login, Deliveries: map[DeliveryName]PersonDelivery{}, ChangedAt: d.ChangedAt, Version: v}
	for name, pd := range d.Deliveries {
		p.Deliveries[name] = PersonDelivery{ConnectedAt: pd.ConnectedAt, Defaults: copyBoxes(pd.Defaults)}
	}
	return p
}

func (r PersonRepo) doc() personRepoDoc {
	return personRepoDoc{
		RepositoryID:       r.Repository,
		RepositoryName:     r.RepositoryName,
		State:              r.State,
		Silenced:           nonNil(r.Silenced),
		Boxes:              setBoxes(r.Boxes),
		RequireLabels:      nonNil(r.Filters.RequireLabels),
		ExcludeLabels:      nonNil(r.Filters.ExcludeLabels),
		RequiredChecksOnly: r.Filters.RequiredChecksOnly,
		IgnoreChecks:       nonNil(r.Filters.IgnoreChecks),
		IgnoreWorkflows:    nonNil(r.Filters.IgnoreWorkflows),
		Offer:              r.Offer,
		ChangedAt:          r.ChangedAt.UTC(),
	}
}

func (d personRepoDoc) personRepo(id GitHubUserID, v Version) PersonRepo {
	return PersonRepo{
		Person:         id,
		Repository:     d.RepositoryID,
		RepositoryName: d.RepositoryName,
		State:          d.State,
		Silenced:       nonNil(d.Silenced),
		Boxes:          setBoxes(d.Boxes),
		Filters: RepoFilters{
			RequireLabels:      nonNil(d.RequireLabels),
			ExcludeLabels:      nonNil(d.ExcludeLabels),
			RequiredChecksOnly: d.RequiredChecksOnly,
			IgnoreChecks:       nonNil(d.IgnoreChecks),
			IgnoreWorkflows:    nonNil(d.IgnoreWorkflows),
		},
		Offer:     d.Offer,
		ChangedAt: d.ChangedAt,
		Version:   v,
	}
}

// copyBoxes copies boxes, never to nil.
func copyBoxes(b Boxes) Boxes {
	out := Boxes{}
	maps.Copy(out, b)
	return out
}

// setBoxes copies the boxes of each delivery that has any, never to nil.
func setBoxes(m map[DeliveryName]Boxes) map[DeliveryName]Boxes {
	out := map[DeliveryName]Boxes{}
	for name, b := range m {
		if len(b) > 0 {
			out[name] = copyBoxes(b)
		}
	}
	return out
}

const (
	peoplePrefix      = "people/"
	peopleReposPrefix = "people_repos/"
	repoPeoplePrefix  = "repo_people/"
)

func personKey(id GitHubUserID) string { return peoplePrefix + id.String() }

// personReposPrefix is the prefix of a person's repositories. It ends in a
// slash, so one person's prefix is never the start of another's.
func personReposPrefix(id GitHubUserID) string { return peopleReposPrefix + id.String() + "/" }

func personRepoKey(id GitHubUserID, repo RepositoryID) string {
	return personReposPrefix(id) + repo.String()
}

// repoPeoplePart is the prefix of the pointers to a repository's people. It
// ends in a slash, so one repository's prefix is never the start of another's.
func repoPeoplePart(repo RepositoryID) string { return repoPeoplePrefix + repo.String() + "/" }

func repoPersonKey(repo RepositoryID, id GitHubUserID) string {
	return repoPeoplePart(repo) + id.String()
}

// personRecord encodes a person, refusing one that cannot be stored. The
// record has the person's version.
func personRecord(p Person) (store.Record, error) {
	if p.ID <= 0 {
		return store.Record{}, errors.New("a person needs a GitHub user ID")
	}
	for name := range p.Deliveries {
		if name == "" {
			return store.Record{}, errors.New("a person's delivery needs a name")
		}
	}
	rec, err := record(personKey(p.ID), p.doc())
	if err != nil {
		return store.Record{}, err
	}
	rec.Version = p.Version
	return rec, nil
}

// readPerson decodes a stored person, checking that its key and its ID agree.
func readPerson(rec store.Record) (Person, error) {
	var d personDoc
	if err := decode(rec.Key, rec, &d); err != nil {
		return Person{}, err
	}
	if rec.Key != personKey(d.ID) {
		return Person{}, &DamagedError{Key: rec.Key, Err: fmt.Errorf("it holds the GitHub user %d", d.ID)}
	}
	return d.person(rec.Version), nil
}

// personRepoRecord encodes a person's repository, refusing one that cannot be
// stored. The record has its version.
func personRepoRecord(r PersonRepo) (store.Record, error) {
	switch {
	case r.Person <= 0:
		return store.Record{}, errors.New("a person's repository needs a GitHub user ID")
	case r.Repository <= 0:
		return store.Record{}, errors.New("a person's repository needs a repository")
	}
	switch r.State {
	case RepoOffered, RepoOn, RepoIgnored:
	default:
		return store.Record{}, fmt.Errorf("a person's repository cannot be in the state %q", r.State)
	}
	rec, err := record(personRepoKey(r.Person, r.Repository), r.doc())
	if err != nil {
		return store.Record{}, err
	}
	rec.Version = r.Version
	return rec, nil
}

// readPersonRepo decodes a person's stored repository, checking that its key
// and its repository agree.
func readPersonRepo(id GitHubUserID, rec store.Record) (PersonRepo, error) {
	var d personRepoDoc
	if err := decode(rec.Key, rec, &d); err != nil {
		return PersonRepo{}, err
	}
	if rec.Key != personRepoKey(id, d.RepositoryID) {
		return PersonRepo{}, &DamagedError{Key: rec.Key, Err: fmt.Errorf("it holds the repository %d", d.RepositoryID)}
	}
	return d.personRepo(id, rec.Version), nil
}

// create writes a new record and returns its version, or ErrConflict if there
// is one with its key already.
func (db *DB) create(ctx context.Context, rec store.Record) (Version, error) {
	v, err := db.s.Create(ctx, rec)
	if errors.Is(err, store.ErrExists) {
		return "", ErrConflict
	}
	return v, err
}

// Person reads a GitHub account's person. found is false if there is none,
// which means nothing has been chosen.
func (db *DB) Person(ctx context.Context, id GitHubUserID) (p Person, found bool, err error) {
	rec, err := db.s.Get(ctx, personKey(id))
	if errors.Is(err, store.ErrNotFound) {
		return Person{}, false, nil
	}
	if err != nil {
		return Person{}, false, err
	}
	p, err = readPerson(rec)
	if err != nil {
		return Person{}, false, err
	}
	return p, true, nil
}

// CreatePerson stores a person's first record and returns it as stored. It
// returns ErrConflict if there is one already. The version p carries is
// ignored.
func (db *DB) CreatePerson(ctx context.Context, p Person) (Person, error) {
	rec, err := personRecord(p)
	if err != nil {
		return Person{}, err
	}
	v, err := db.create(ctx, rec)
	if err != nil {
		return Person{}, err
	}
	return p.doc().person(v), nil
}

// PutPerson writes a changed person, read with Person, and returns it as
// stored. It returns ErrConflict if the record has changed or been deleted
// since it was read.
func (db *DB) PutPerson(ctx context.Context, p Person) (Person, error) {
	if p.Version == "" {
		return Person{}, errors.New("a person must be read before they are changed")
	}
	rec, err := personRecord(p)
	if err != nil {
		return Person{}, err
	}
	v, err := db.s.Put(ctx, rec)
	if err != nil {
		return Person{}, err
	}
	return p.doc().person(v), nil
}

// PersonRepo reads what a person has chosen for a repository. found is false
// if there is no record, which means nothing has been offered or decided.
func (db *DB) PersonRepo(ctx context.Context, id GitHubUserID, repo RepositoryID) (r PersonRepo, found bool, err error) {
	rec, err := db.s.Get(ctx, personRepoKey(id, repo))
	if errors.Is(err, store.ErrNotFound) {
		return PersonRepo{}, false, nil
	}
	if err != nil {
		return PersonRepo{}, false, err
	}
	r, err = readPersonRepo(id, rec)
	if err != nil {
		return PersonRepo{}, false, err
	}
	return r, true, nil
}

// PersonRepos returns every repository a person has a record for, in every
// state, in order of repository ID.
func (db *DB) PersonRepos(ctx context.Context, id GitHubUserID) ([]PersonRepo, error) {
	recs, err := db.s.List(ctx, personReposPrefix(id))
	if err != nil {
		return nil, err
	}
	out := make([]PersonRepo, 0, len(recs))
	for _, rec := range recs {
		r, err := readPersonRepo(id, rec)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	// Keys sort as text, so 10 comes before 9.
	slices.SortFunc(out, func(a, b PersonRepo) int { return cmp.Compare(a.Repository, b.Repository) })
	return out, nil
}

// CreatePersonRepo stores a person's first record for a repository and returns
// it as stored. It returns ErrConflict if there is one already. The version r
// carries is ignored.
func (db *DB) CreatePersonRepo(ctx context.Context, r PersonRepo) (PersonRepo, error) {
	rec, err := personRepoRecord(r)
	if err != nil {
		return PersonRepo{}, err
	}
	write := func() (Version, error) { return db.create(ctx, rec) }
	if r.State == RepoOn {
		return db.writeOn(ctx, r, write)
	}
	// There was no record, so there is no pointer to delete.
	v, err := write()
	if err != nil {
		return PersonRepo{}, err
	}
	return r.doc().personRepo(r.Person, v), nil
}

// PutPersonRepo writes a person's changed repository, read with PersonRepo or
// PersonRepos, and returns it as stored. It returns ErrConflict if the record
// has changed or been deleted since it was read. If the record was written and
// only its pointer could not be put right, it returns the record beside the
// error.
func (db *DB) PutPersonRepo(ctx context.Context, r PersonRepo) (PersonRepo, error) {
	if r.Version == "" {
		return PersonRepo{}, errors.New("a person's repository must be read before it is changed")
	}
	rec, err := personRepoRecord(r)
	if err != nil {
		return PersonRepo{}, err
	}
	write := func() (Version, error) { return db.s.Put(ctx, rec) }
	if r.State == RepoOn {
		return db.writeOn(ctx, r, write)
	}
	v, err := write()
	if err != nil {
		return PersonRepo{}, err
	}
	return r.doc().personRepo(r.Person, v), db.dropPointer(ctx, r.Person, r.Repository)
}

// writeOn writes the record of a repository that is on, with write, and the
// pointer from the repository to the person. The pointer is written before the
// record, so that a failure part way can leave a pointer behind, but not a
// repository that is on with no pointer. It is written again after, because
// another writer that had just turned the repository off may have deleted it
// in between: see dropPointer.
//
// After a conflict, the pointer is dropped only if the record is not on. Most
// conflicts are between two changes to a repository that is on and stays on.
func (db *DB) writeOn(ctx context.Context, r PersonRepo, write func() (Version, error)) (PersonRepo, error) {
	pointer := repoPersonKey(r.Repository, r.Person)
	if err := db.put(ctx, pointer, emptyValue); err != nil {
		return PersonRepo{}, err
	}
	v, err := write()
	if errors.Is(err, ErrConflict) {
		now, found, rerr := db.PersonRepo(ctx, r.Person, r.Repository)
		if rerr == nil && (!found || now.State != RepoOn) {
			rerr = db.dropPointer(ctx, r.Person, r.Repository)
		}
		return PersonRepo{}, errors.Join(err, rerr)
	}
	if err != nil {
		return PersonRepo{}, err
	}
	return r.doc().personRepo(r.Person, v), db.put(ctx, pointer, emptyValue)
}

// dropPointer deletes the pointer from a repository to a person whose record
// for it is not on, and writes it back if the record has been turned on
// meanwhile. With the second write of writeOn, whichever of two writers is
// last leaves a pointer to a repository that is on. Only if this one fails
// between the delete and the write back, just as another turns the repository
// on, is the pointer missing until the record is next written.
func (db *DB) dropPointer(ctx context.Context, id GitHubUserID, repo RepositoryID) error {
	pointer := repoPersonKey(repo, id)
	if err := db.s.Delete(ctx, pointer); err != nil {
		return err
	}
	r, found, err := db.PersonRepo(ctx, id, repo)
	if err != nil || !found || r.State != RepoOn {
		return err
	}
	return db.put(ctx, pointer, emptyValue)
}

// DeletePersonRepo removes a person's record for a repository, and then the
// pointer to it. Removing one that is not there succeeds.
func (db *DB) DeletePersonRepo(ctx context.Context, id GitHubUserID, repo RepositoryID) error {
	if err := db.s.Delete(ctx, personRepoKey(id, repo)); err != nil {
		return err
	}
	return db.dropPointer(ctx, id, repo)
}

// RepoPeople returns the people who have a repository on, going by the
// pointers alone, with one List. A pointer can be left behind by a write that
// failed part way, so a caller reads each person's record with PersonRepo, and
// leaves out those who have none or whose repository is not on.
func (db *DB) RepoPeople(ctx context.Context, repo RepositoryID) ([]GitHubUserID, error) {
	prefix := repoPeoplePart(repo)
	recs, err := db.s.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	out := make([]GitHubUserID, 0, len(recs))
	for _, rec := range recs {
		n, err := strconv.ParseInt(strings.TrimPrefix(rec.Key, prefix), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the pointer %q names no GitHub user", rec.Key)
		}
		out = append(out, GitHubUserID(n))
	}
	slices.Sort(out)
	return out, nil
}

// Account is a GitHub account with the login last seen for it.
type Account struct {
	ID GitHubUserID
	// Login is empty if no record gives one.
	Login string
}

// AccountsWithSettings returns every GitHub account that has anything
// DeletePerson would delete, linked or not, in order of ID. The login is the one
// in the person's record. An account can have repositories and no such record,
// because one recorded while DeletePerson worked can be left behind.
func (db *DB) AccountsWithSettings(ctx context.Context) ([]Account, error) {
	people, err := db.s.List(ctx, peoplePrefix)
	if err != nil {
		return nil, err
	}
	repos, err := db.s.List(ctx, peopleReposPrefix)
	if err != nil {
		return nil, err
	}
	logins := make(map[GitHubUserID]string, len(people))
	for _, rec := range people {
		p, err := readPerson(rec)
		if err != nil {
			return nil, err
		}
		logins[p.ID] = p.Login
	}
	for _, rec := range repos {
		id, _, _ := strings.Cut(strings.TrimPrefix(rec.Key, peopleReposPrefix), "/")
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			return nil, &DamagedError{Key: rec.Key, Err: errors.New("its key names no GitHub user")}
		}
		if _, ok := logins[GitHubUserID(n)]; !ok {
			logins[GitHubUserID(n)] = ""
		}
	}
	out := make([]Account, 0, len(logins))
	for id, login := range logins {
		out = append(out, Account{ID: id, Login: login})
	}
	slices.SortFunc(out, func(a, b Account) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// DeletePerson deletes everything a person has chosen: the pointers to their
// repositories, then the repositories' records, then the person. Repositories
// recorded while it works are deleted too, and so is a pointer written again
// before its record went. If it fails part way, calling it again finishes the
// job. Deleting a person who is not there succeeds.
//
// A repository being turned on at the same moment can still leave a pointer,
// which holds nothing but the two IDs and which readers ignore.
func (db *DB) DeletePerson(ctx context.Context, id GitHubUserID) error {
	prefix := personReposPrefix(id)
	for {
		recs, err := db.s.List(ctx, prefix)
		if err != nil {
			return err
		}
		if len(recs) == 0 {
			return db.s.Delete(ctx, personKey(id))
		}
		pointer := func(rec store.Record) string {
			return repoPeoplePrefix + strings.TrimPrefix(rec.Key, prefix) + "/" + id.String()
		}
		for _, rec := range recs {
			if err := db.s.Delete(ctx, pointer(rec)); err != nil {
				return err
			}
		}
		for _, rec := range recs {
			if err := db.s.Delete(ctx, rec.Key); err != nil {
				return err
			}
			if err := db.s.Delete(ctx, pointer(rec)); err != nil {
				return err
			}
		}
	}
}
