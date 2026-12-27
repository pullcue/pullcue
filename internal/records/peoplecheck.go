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
	// Organizations are the account IDs of the GitHub organisations that the
	// GitHub half last accepted as the ones PullCue serves.
	Organizations []GitHubUserID
	// AwaySince is since when one of Organizations has been missing or
	// suspended. Zero means that none is.
	AwaySince time.Time

	version store.Version
}

// peopleCheckDoc is the record of the check as stored.
type peopleCheckDoc struct {
	ChatFinishedAt   time.Time      `json:"chat_finished_at,omitzero"`
	GitHubFinishedAt time.Time      `json:"github_finished_at,omitzero"`
	Organizations    []GitHubUserID `json:"organizations,omitempty"`
	AwaySince        time.Time      `json:"away_since,omitzero"`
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
		AwaySince:        c.AwaySince.UTC(),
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
		AwaySince:        d.AwaySince,
		version:          v,
	}
}
