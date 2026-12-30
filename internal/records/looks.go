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

const (
	// LookBack is how far before the first missed webhook of a repository a look
	// at it begins. GitHub can deliver a webhook minutes after its event. It is
	// also how long before that webhook a push or a merge can lie whose checks or
	// workflow run finished after it.
	LookBack = time.Hour
	// LookLife is how long after its last addition a record that waits is given
	// up, and how long after CoveredTo a record that was looked at is kept.
	// GitHub's log holds a delivery for less, so by then it has none that is
	// covered.
	LookLife = 4 * 24 * time.Hour

	// lookMargin is how long after the newest missed webhook a look begins at the
	// earliest. GitHub moves a pull request's update time some seconds after the
	// event.
	lookMargin = time.Minute
	// lookClaimLife is how long after a copy last claimed or renewed a look
	// another may take it over.
	lookClaimLife = 3 * time.Minute
)

// looksPrefix is followed by the installation and the repository.
const looksPrefix = "looks/"

// Look is the record of a repository that missed webhooks. It waits until a copy
// of PullCue has looked at what changed in the repository since. After that it
// says which webhooks that covered, because they stay failures in GitHub's log and
// must not lead to another look.
//
// The times from FirstMissed to WaitingSince are set while the record waits, and
// every field but Count, CoveredTo and AddedAt is cleared when it has been looked
// at.
type Look struct {
	Installation InstallationID `json:"installation_id"`
	Repository   RepositoryID   `json:"repository_id"`

	// FirstMissed and NewestMissed are when GitHub tried to deliver the first and
	// the newest of the webhooks that the repository missed.
	FirstMissed  time.Time `json:"first_missed,omitzero"`
	NewestMissed time.Time `json:"newest_missed,omitzero"`
	// Mark is how far the look has got: it goes on with the pull requests updated
	// since then.
	Mark time.Time `json:"mark,omitzero"`
	// WaitingSince is since when the record has been waiting.
	WaitingSince time.Time `json:"waiting_since,omitzero"`

	// RetryAt is a time before which no copy looks.
	RetryAt time.Time `json:"retry_at,omitzero"`
	// Fails counts the looks that have failed one after another.
	Fails int `json:"fails,omitempty"`
	// FailedPR is the number of the pull request that the last look to fail at one
	// failed at, and PRFails at how many looks it has. They are zero if there is
	// none.
	FailedPR int `json:"failed_pr,omitempty"`
	PRFails  int `json:"pr_fails,omitempty"`
	// LeftOut are the numbers of the pull requests that the look goes on without,
	// because their work kept failing.
	LeftOut []int `json:"left_out,omitempty"`

	// Holder is the copy that is looking, and ClaimedAt when it last said so. It is
	// empty if none is.
	Holder    string    `json:"holder,omitempty"`
	ClaimedAt time.Time `json:"claimed_at,omitzero"`

	// Count rises each time a pass over GitHub's log adds something to the record.
	// In a Look that ClaimLook gave it stays as it was then, which is how the
	// writes of a look tell that something was added meanwhile.
	Count int `json:"count"`
	// CoveredTo is NewestMissed as it was when the record was last marked as looked
	// at. A missed webhook that is no newer adds nothing. It is zero if the record
	// never was marked.
	CoveredTo time.Time `json:"covered_to,omitzero"`
	// AddedAt is when something was last added to the record.
	AddedAt time.Time `json:"added_at"`

	version store.Version
}

func lookKey(inst InstallationID, repo RepositoryID) string {
	return looksPrefix + installationPart(inst) + repo.String()
}

// waiting reports whether the repository is still to be looked at.
func (l Look) waiting() bool { return !l.FirstMissed.IsZero() }

// add returns the record with missed webhooks added to it. added is false if they
// change nothing: they are covered, or the record has them already. A time that is
// zero is passed over.
func (l Look) add(missed []time.Time, now time.Time) (_ Look, added bool) {
	var first, newest time.Time
	for _, at := range missed {
		if !at.After(l.CoveredTo) {
			continue
		}
		if first.IsZero() || at.Before(first) {
			first = at
		}
		if at.After(newest) {
			newest = at
		}
	}
	first, newest, now = first.UTC(), newest.UTC(), now.UTC()
	mark := first.Add(-LookBack)
	switch {
	case first.IsZero():
		return l, false
	case !l.waiting():
		l.FirstMissed, l.NewestMissed, l.Mark, l.WaitingSince = first, newest, mark, now
	case first.Before(l.FirstMissed) || newest.After(l.NewestMissed):
		// A missed check moves no update time, so a look that went on from a later
		// mark would not read its pull request again. The mark goes back to an hour
		// before the earliest webhook given that is not covered. The record may have
		// that one already, if a pass reads its stretch of the log again.
		l.FirstMissed, l.NewestMissed, l.Mark = earlier(l.FirstMissed, first), later(l.NewestMissed, newest), earlier(l.Mark, mark)
	default:
		return l, false
	}
	l.Count++
	l.AddedAt = now
	return l, true
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// claimable reports whether a copy may begin a look: the repository waits, its
// time to try again has come, the newest missed webhook is old enough, and no other
// copy is looking.
func (l Look) claimable(holder string, now time.Time) bool {
	if !l.waiting() || now.Before(l.RetryAt) || !now.After(l.NewestMissed.Add(lookMargin)) {
		return false
	}
	return l.Holder == "" || l.Holder == holder || now.Sub(l.ClaimedAt) >= lookClaimLife
}

// release gives the claim up.
func (l *Look) release() { l.Holder, l.ClaimedAt = "", time.Time{} }

// AddMissed records that a repository missed webhooks that lead to a look, by the
// times at which GitHub first tried to deliver them. added is false if they change
// nothing, and nothing is written then. It tries again by itself when it loses
// against another write. A damaged record counts as none and is written over,
// because catch-up could not go on otherwise.
func (db *DB) AddMissed(ctx context.Context, inst InstallationID, repo RepositoryID, missed []time.Time, now time.Time) (added bool, err error) {
	if inst <= 0 || repo <= 0 {
		return false, errors.New("a repository to look at needs an installation and a repository")
	}
	for {
		l, err := db.look(ctx, inst, repo)
		if _, damaged := errors.AsType[*DamagedError](err); err != nil && !damaged {
			return false, err
		}
		l, added := l.add(missed, now)
		if !added {
			return false, nil
		}
		if _, err := db.saveLook(ctx, l); !errors.Is(err, ErrConflict) {
			return err == nil, err
		}
	}
}

// LookAddedAt returns when something was last added to the record of a repository,
// whether it waits or was looked at. found is false if it has none. A damaged record is
// found, with no time.
func (db *DB) LookAddedAt(ctx context.Context, inst InstallationID, repo RepositoryID) (at time.Time, found bool, err error) {
	l, err := db.look(ctx, inst, repo)
	if _, damaged := errors.AsType[*DamagedError](err); err != nil && !damaged {
		return time.Time{}, false, err
	}
	return l.AddedAt, l.version != "", nil
}

// Looks returns the records of the repositories that are still to be looked at,
// and apart from them the damaged records there.
func (db *DB) Looks(ctx context.Context) (looks []Look, damaged []*DamagedError, err error) {
	recs, err := db.s.List(ctx, looksPrefix)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range recs {
		l := Look{version: r.Version}
		if bad, ok := errors.AsType[*DamagedError](decode(r.Key, r, &l)); ok {
			damaged = append(damaged, bad)
			continue
		}
		if l.waiting() {
			looks = append(looks, l)
		}
	}
	return looks, damaged, nil
}

// ClaimLook claims the look at a repository for the copy named holder, from a
// record that Looks gave, and returns the record as claimed. The methods below
// take what it returned. claimed is false if no look may begin: the repository
// does not wait any more, it is not yet time, or another copy is looking.
//
// The record is read again only if it has changed since it was listed, and is then
// judged again, so the caller has no conflict to deal with.
func (db *DB) ClaimLook(ctx context.Context, l Look, holder string, now time.Time) (_ Look, claimed bool, err error) {
	if holder == "" || l.version == "" {
		return Look{}, false, errors.New("claiming a look needs a holder and a record that was read")
	}
	for {
		if !l.claimable(holder, now) {
			return Look{}, false, nil
		}
		l.Holder, l.ClaimedAt = holder, now.UTC()
		saved, err := db.saveLook(ctx, l)
		if err == nil {
			return saved, true, nil
		}
		if !errors.Is(err, ErrConflict) {
			return Look{}, false, err
		}
		if l, err = db.look(ctx, l.Installation, l.Repository); err != nil {
			return Look{}, false, err
		}
	}
}

// RenewLook says that the copy which claimed the look is still looking. Like each
// of the methods below, it returns ErrConflict and writes nothing if the claim is
// not that copy's any more: another has taken it over, the look has ended, or the
// record was deleted. The copy then stops looking. Those that return a Look return
// the one they were given with any error.
func (db *DB) RenewLook(ctx context.Context, l Look, now time.Time) error {
	_, err := db.changeLook(ctx, l, func(l *Look) bool {
		l.ClaimedAt = now.UTC()
		return true
	})
	return err
}

// MoveLookMark notes how far the look has got. The mark never goes back. If it
// moves, the count of failed looks starts again. current is false if something was
// added to the record since the look was claimed, and the mark then stays.
func (db *DB) MoveLookMark(ctx context.Context, l Look, mark time.Time) (_ Look, current bool, err error) {
	count := l.Count
	l, err = db.changeLook(ctx, l, func(l *Look) bool {
		current = l.Count == count
		if !current || !mark.After(l.Mark) {
			return false
		}
		l.Mark, l.Fails = mark.UTC(), 0
		return true
	})
	return l, current && err == nil, err
}

// LeaveOutPR notes that this look and those after it go on without a pull request,
// until the record is marked as looked at. The count of failed looks starts again.
func (db *DB) LeaveOutPR(ctx context.Context, l Look, pr int) (Look, error) {
	return db.changeLook(ctx, l, func(l *Look) bool {
		if !slices.Contains(l.LeftOut, pr) {
			l.LeftOut = append(l.LeftOut, pr)
		}
		l.Fails, l.FailedPR, l.PRFails = 0, 0, 0
		return true
	})
}

// FailLook ends a look that failed. The record waits, and no copy looks before
// retryAt. pr is the number of the pull request that the failure counts against, or
// zero if it counts against none.
func (db *DB) FailLook(ctx context.Context, l Look, pr int, retryAt time.Time) error {
	_, err := db.changeLook(ctx, l, func(l *Look) bool {
		l.Fails++
		if pr != 0 && pr != l.FailedPR {
			l.FailedPR, l.PRFails = pr, 0
		}
		if pr != 0 {
			l.PRFails++
		}
		l.RetryAt = retryAt.UTC()
		l.release()
		return true
	})
	return err
}

// ReleaseLook ends a look that neither succeeded nor failed, for example because
// PullCue stops. The record waits, and no copy looks before retryAt, which can be
// zero.
func (db *DB) ReleaseLook(ctx context.Context, l Look, retryAt time.Time) error {
	_, err := db.changeLook(ctx, l, func(l *Look) bool {
		l.RetryAt = retryAt.UTC()
		l.release()
		return true
	})
	return err
}

// EndLook marks a repository as looked at, which covers every webhook that the
// record has. That is also how a look is given up. ended is false if something was
// added to the record since the look was claimed. The record then waits as it is,
// and only the claim is given up.
func (db *DB) EndLook(ctx context.Context, l Look) (ended bool, err error) {
	count := l.Count
	_, err = db.changeLook(ctx, l, func(l *Look) bool {
		if ended = l.Count == count; ended {
			*l = Look{Installation: l.Installation, Repository: l.Repository,
				Count: l.Count, CoveredTo: l.NewestMissed, AddedAt: l.AddedAt, version: l.version}
		}
		l.release()
		return true
	})
	return ended && err == nil, err
}

// changeLook changes the record of a look that l claimed, and returns it as stored
// but with the count of l, or l itself with an error. change says whether there is
// anything to write. A write that loses against another is made again on the record
// as it is then, because an addition and the renewal of the claim do not end the
// look. Only a record that exists and has the claim is written.
func (db *DB) changeLook(ctx context.Context, l Look, change func(*Look) bool) (Look, error) {
	for {
		stored, err := db.look(ctx, l.Installation, l.Repository)
		if err != nil {
			return l, err
		}
		if stored.Holder == "" || stored.Holder != l.Holder {
			return l, ErrConflict
		}
		if change(&stored) {
			stored, err = db.saveLook(ctx, stored)
		}
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return l, err
		}
		stored.Count = l.Count
		return stored, nil
	}
}

// look reads the record of a repository. One that has none is returned with only
// its IDs. So is one whose record is damaged, beside the DamagedError, and
// saveLook then writes over the record.
func (db *DB) look(ctx context.Context, inst InstallationID, repo RepositoryID) (Look, error) {
	none := Look{Installation: inst, Repository: repo}
	key := lookKey(inst, repo)
	r, err := db.s.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return none, nil
	}
	if err != nil {
		return Look{}, err
	}
	none.version = r.Version
	l := none
	if err := decode(key, r, &l); err != nil {
		return none, err
	}
	return l, nil
}

// saveLook writes the record of a repository and returns it as stored. It returns
// ErrConflict if the record has changed since it was read, or if there is one and
// there was none. A record that waits has no expiry, because PullCue can be down
// for longer than any before the look is made.
func (db *DB) saveLook(ctx context.Context, l Look) (Look, error) {
	rec, err := record(lookKey(l.Installation, l.Repository), l)
	if err != nil {
		return Look{}, err
	}
	rec.Version = l.version
	if !l.waiting() {
		rec.Expires = l.CoveredTo.Add(LookLife)
	}
	if l.version, err = db.save(ctx, rec); err != nil {
		return Look{}, err
	}
	return l, nil
}

// sweepLook deletes the record of a repository whose expiry has passed, by its
// key. One that was started again after the sweep listed it is left alone. A Delete
// takes no version, so one that starts again between the read and the delete here
// is lost, as a pull request's record would be.
func (db *DB) sweepLook(ctx context.Context, key string, now time.Time) error {
	_, expired, err := db.stillExpired(ctx, key, now)
	if err != nil || !expired {
		return err
	}
	return db.s.Delete(ctx, key)
}
