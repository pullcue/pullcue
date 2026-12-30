// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"errors"
	"strconv"
	"time"
)

// waitsPrefix is followed by the installation, the repository, the pull
// request's number and the time the wait ends.
const waitsPrefix = "waits/"

// Wait is a pull request whose post waits for the labels a workflow may add.
type Wait struct {
	PR PRRef
	// Repository is the repository's name as owner/name, which GitHub's
	// query needs.
	Repository string
	// Until is when the wait ends, to the second. It is part of the key, so
	// that a wait that begins while another is being ended is a record of its
	// own.
	Until time.Time
	// RetryAt is when to try again, after a try that failed.
	RetryAt time.Time
	// GitHubDelivery is GitHub's ID of the webhook that led to the wait. It is empty
	// if a round led to it, and no webhook.
	GitHubDelivery string
}

type waitDoc struct {
	Installation InstallationID `json:"installation_id"`
	RepositoryID RepositoryID   `json:"repository_id"`
	Number       int            `json:"number"`
	Repository   string         `json:"repository"`
	Until        time.Time      `json:"until"`
	RetryAt      *time.Time     `json:"retry_at,omitempty"`

	GitHubDelivery string `json:"github_delivery,omitempty"`
}

func (w Wait) key() string {
	return waitsPrefix + prPart(w.PR) + "/" + strconv.FormatInt(w.Until.Unix(), 10)
}

func (w Wait) doc() waitDoc {
	return waitDoc{Installation: w.PR.Installation, RepositoryID: w.PR.Repository, Number: w.PR.Number,
		Repository: w.Repository, Until: w.Until.UTC(), RetryAt: timePtr(w.RetryAt), GitHubDelivery: w.GitHubDelivery}
}

// AddWait records a wait, unless it is recorded already.
func (db *DB) AddWait(ctx context.Context, w Wait) error {
	if w.PR.Installation <= 0 || w.PR.Repository <= 0 || w.PR.Number <= 0 || w.Until.IsZero() {
		return errors.New("a wait needs a pull request and a time")
	}
	return db.createIfAbsent(ctx, w.key(), w.doc(), time.Time{})
}

// RetryWait writes a wait back with the time to try it again.
func (db *DB) RetryWait(ctx context.Context, w Wait) error {
	return db.put(ctx, w.key(), w.doc())
}

// Waits returns every wait, whether or not it has ended.
func (db *DB) Waits(ctx context.Context) ([]Wait, error) {
	recs, err := db.s.List(ctx, waitsPrefix)
	if err != nil {
		return nil, err
	}
	out := make([]Wait, 0, len(recs))
	for _, r := range recs {
		var d waitDoc
		if err := decode(r.Key, r, &d); err != nil {
			return nil, err
		}
		out = append(out, Wait{PR: PRRef{Installation: d.Installation, Repository: d.RepositoryID, Number: d.Number},
			Repository: d.Repository, Until: d.Until, RetryAt: timeVal(d.RetryAt), GitHubDelivery: d.GitHubDelivery})
	}
	return out, nil
}

// DeleteWait removes a wait.
func (db *DB) DeleteWait(ctx context.Context, w Wait) error {
	return db.s.Delete(ctx, w.key())
}
