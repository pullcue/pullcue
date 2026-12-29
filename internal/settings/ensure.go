// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package settings

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/pullcue/pullcue/internal/records"
)

// maxTries is how many times a change is read and written when the record
// changes between the two.
const maxTries = 5

// Person reads an account's person. A delivery they have connected that their
// record lacks is added to it first, as withDelivery says, so that every
// caller finds it there. A person who has no record, and nothing connected, is
// returned with only their ID and login, and nothing is stored.
func (ds Deliveries) Person(ctx context.Context, db *records.DB, a Account, now time.Time) (records.Person, error) {
	for try := 1; ; try++ {
		p, err := ds.person(ctx, db, a, now)
		if errors.Is(err, records.ErrConflict) && try < maxTries {
			continue
		}
		if err != nil {
			return records.Person{}, fmt.Errorf("reading the settings of the GitHub user %d: %w", a.ID, err)
		}
		return p, nil
	}
}

// person is one try of Person. It returns records.ErrConflict if a record
// changed while it worked.
//
// The repositories are written before the person, so that a failure part way
// is put right by the next call, which finds the delivery still missing. They
// are read before the person is known to lack the delivery. Nobody can have
// changed the delivery's boxes by then, so what is written over is never a
// choice the person made.
func (ds Deliveries) person(ctx context.Context, db *records.DB, a Account, now time.Time) (records.Person, error) {
	p, found, err := db.Person(ctx, a.ID)
	if err != nil {
		return records.Person{}, err
	}
	if !found {
		p = records.Person{ID: a.ID, Login: a.Login}
	}
	var missing []records.DeliveryName
	for _, d := range ds.All {
		if _, ok := p.Deliveries[d.Name]; ok {
			continue
		}
		connected, err := d.Connected(ctx, a.ID)
		if err != nil {
			return records.Person{}, fmt.Errorf("asking whether the delivery %s is connected: %w", d.Name, err)
		}
		if connected {
			missing = append(missing, d.Name)
		}
	}
	if len(missing) == 0 {
		return p, nil
	}
	repos, err := db.PersonRepos(ctx, a.ID)
	if err != nil {
		return records.Person{}, err
	}
	again, _, err := db.Person(ctx, a.ID)
	if err != nil {
		return records.Person{}, err
	}
	if again.Version != p.Version {
		return records.Person{}, records.ErrConflict
	}

	changed := map[records.RepositoryID]bool{}
	for _, name := range missing {
		var copied []records.RepositoryID
		p, repos, copied = withDelivery(p, repos, name, ds.First, now)
		for _, id := range copied {
			changed[id] = true
		}
	}
	for _, r := range repos {
		if !changed[r.Repository] {
			continue
		}
		r.ChangedAt = now
		if _, err := db.PutPersonRepo(ctx, r); err != nil {
			return records.Person{}, err
		}
	}
	p.ChangedAt = now
	if a.Login != "" {
		p.Login = a.Login
	}
	if !found {
		return db.CreatePerson(ctx, p)
	}
	return db.PutPerson(ctx, p)
}

// withDelivery adds a newly connected delivery to a person. Their first starts
// with the boxes in first. A later one starts as a copy of the one connected
// first: its defaults, and the boxes set for each repository. A repository
// silenced there is not silenced on the new one. copied names the
// repositories whose boxes changed. Its arguments are left as they are.
func withDelivery(p records.Person, repos []records.PersonRepo, name records.DeliveryName, first records.Boxes, now time.Time) (
	next records.Person, nextRepos []records.PersonRepo, copied []records.RepositoryID) {
	from, later := earliest(p)
	defaults := first
	if later {
		defaults = p.Deliveries[from].Defaults
	}
	deliveries := maps.Clone(p.Deliveries)
	if deliveries == nil {
		deliveries = map[records.DeliveryName]records.PersonDelivery{}
	}
	deliveries[name] = records.PersonDelivery{ConnectedAt: now, Defaults: maps.Clone(defaults)}
	p.Deliveries = deliveries
	if !later {
		return p, repos, nil
	}
	nextRepos = make([]records.PersonRepo, len(repos))
	for i, r := range repos {
		// An earlier try may have copied boxes and then failed.
		if set := r.Boxes[from]; !maps.Equal(set, r.Boxes[name]) {
			r.Boxes = maps.Clone(r.Boxes)
			r.Boxes[name] = maps.Clone(set)
			copied = append(copied, r.Repository)
		}
		nextRepos[i] = r
	}
	return p, nextRepos, copied
}

// earliest is the delivery a person connected first, or the first by name of
// those connected at the same moment. ok is false if they have none.
func earliest(p records.Person) (name records.DeliveryName, ok bool) {
	for n, d := range p.Deliveries {
		at := p.Deliveries[name].ConnectedAt
		if !ok || d.ConnectedAt.Before(at) || (d.ConnectedAt.Equal(at) && n < name) {
			name, ok = n, true
		}
	}
	return name, ok
}
