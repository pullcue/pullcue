// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"context"
	"errors"
	"fmt"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
)

// HandOver puts the entries that a pull request's record owes in the queue. The
// record must have been saved first. An entry that is there already is left as
// it is, so handing over again what an earlier pass began is without harm.
func HandOver(ctx context.Context, db *records.DB, pr records.PullRequest) error {
	for _, e := range pr.Owed {
		if e.Event == records.EventOffer {
			if err := offer(ctx, db, e, pr.Repository); err != nil {
				return fmt.Errorf("recording the offer of a repository: %w", err)
			}
		}
		if err := db.Queue(ctx, e); err != nil {
			return fmt.Errorf("queueing an entry: %w", err)
		}
	}
	return nil
}

// offer records that a repository has been offered to an author, before the
// offer is queued. If the record changes meanwhile, another pass has offered the
// repository or the author has decided, and either stands: the worker looks at
// the record before it sends the offer.
func offer(ctx context.Context, db *records.DB, e records.Entry, repository string) error {
	r, found, err := db.PersonRepo(ctx, e.Account, e.PR.Repository)
	if err != nil {
		return err
	}
	r, write := router.OfferRecord(e, repository, r, found)
	switch {
	case !write:
		return nil
	case found:
		_, err = db.PutPersonRepo(ctx, r)
	default:
		_, err = db.CreatePersonRepo(ctx, r)
	}
	if errors.Is(err, records.ErrConflict) {
		return nil
	}
	return err
}
