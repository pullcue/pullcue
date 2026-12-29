// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

// PeopleCheck is the record of the daily check for people who have left the
// chat platform or GitHub. Each half of the check writes its own part.
//
// One read with DB.PeopleCheck remembers its version, so a copy that is
// changed and passed to SavePeopleCheck is written only if the record has not
// changed since.
type PeopleCheck struct {
	// ChatFinishedAt is when the half that asks the chat platform last
	// finished. Zero means never.
	ChatFinishedAt time.Time
	// GitHubFinishedAt is when the half that asks GitHub last finished. Zero
	// means never.
	GitHubFinishedAt time.Time
	// Organizations are the GitHub organisations that the GitHub half knows of:
	// those that PullCue serves, and those that it waits for.
	Organizations []CheckedOrganization

	version store.Version
}

// CheckedOrganization is a GitHub organisation in the record of the check.
type CheckedOrganization struct {
	// ID is the organisation's account ID.
	ID GitHubUserID `json:"id"`
	// AwaySince is since when the organisation has had no installation, or a
	// suspended one. Zero means that it has a working one.
	AwaySince time.Time `json:"away_since,omitzero"`
}

// peopleCheckDoc is the record of the check as stored.
type peopleCheckDoc struct {
	ChatFinishedAt   time.Time             `json:"chat_finished_at,omitzero"`
	GitHubFinishedAt time.Time             `json:"github_finished_at,omitzero"`
	Organizations    []CheckedOrganization `json:"organizations,omitempty"`
}

const peopleCheckKey = "people_check"

// PeopleCheck reads the record of the check. If there is none, it returns the
// zero PeopleCheck, which says that neither half has ever finished. A damaged
// record is an error and not taken for none, because it may have held an
// organisation that is away.
func (db *DB) PeopleCheck(ctx context.Context) (PeopleCheck, error) {
	r, err := db.s.Get(ctx, peopleCheckKey)
	if errors.Is(err, store.ErrNotFound) {
		return PeopleCheck{}, nil
	}
	if err != nil {
		return PeopleCheck{}, err
	}
	var d peopleCheckDoc
	if err := decode(peopleCheckKey, r, &d); err != nil {
		return PeopleCheck{}, err
	}
	return d.peopleCheck(r.Version), nil
}

// SavePeopleCheck writes the record of the check and returns it as stored. It
// returns ErrConflict if the record has changed since it was read, or if there
// was none and one has been written since. The two halves can finish at the same
// time, so a caller that gets ErrConflict reads the record again and changes only
// its own part.
func (db *DB) SavePeopleCheck(ctx context.Context, c PeopleCheck) (PeopleCheck, error) {
	d := peopleCheckDoc{
		ChatFinishedAt:   c.ChatFinishedAt.UTC(),
		GitHubFinishedAt: c.GitHubFinishedAt.UTC(),
		Organizations:    slices.Clone(c.Organizations),
	}
	for i := range d.Organizations {
		d.Organizations[i].AwaySince = d.Organizations[i].AwaySince.UTC()
	}
	rec, err := record(peopleCheckKey, d)
	if err != nil {
		return PeopleCheck{}, err
	}
	rec.Version = c.version
	v, err := db.save(ctx, rec)
	if err != nil {
		return PeopleCheck{}, err
	}
	return d.peopleCheck(v), nil
}

func (d peopleCheckDoc) peopleCheck(v store.Version) PeopleCheck {
	return PeopleCheck{
		ChatFinishedAt:   d.ChatFinishedAt,
		GitHubFinishedAt: d.GitHubFinishedAt,
		Organizations:    d.Organizations,
		version:          v,
	}
}
