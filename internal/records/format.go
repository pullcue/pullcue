// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/pullcue/pullcue/internal/store"
)

// Format is the format of the records this version reads and writes. A later
// version that changes the records raises the number, and converts a store of an
// earlier format before it uses it.
//
// Format 1 is what builds before the first release wrote. They kept no record of
// it.
const Format = 2

// formatKey is the record of the store's format.
const formatKey = "format"

// formatDoc is the format record. Its fields are fixed: the versions already
// released read them to know that they must stop.
type formatDoc struct {
	// Format is the format the store's records are in.
	Format int `json:"format"`
	// ConvertingTo is set while a version converts the records, to the format
	// it converts them to.
	ConvertingTo int `json:"converting_to,omitempty"`
	// Version is the first version of PullCue that can use the store, such as
	// 0.3.0. It is only for the error's text.
	Version string `json:"version,omitempty"`
}

// NewerError means that a later version of PullCue has converted the store, or
// has begun to, so this version must not use it.
type NewerError struct {
	// Format is the format the store is in or is being converted to, or 0 if
	// the format record could not be understood.
	Format int
	// Version is the first version that can use the store, if it is known.
	Version string
}

func (e *NewerError) Error() string {
	found := "a format this version does not know"
	if e.Format > 0 {
		found = fmt.Sprintf("format %d, and this version can only use format %d", e.Format, Format)
	}
	run := "a later version of PullCue"
	if e.Version != "" {
		run = "PullCue " + e.Version + " or later"
	}
	return "the data store is newer than this version of PullCue. A later version has upgraded it, or is upgrading it, to " + found +
		". This version will not use it, because it could damage the data. Run " + run +
		" with this data store. To go back to this version, first restore a backup of the data store made before the upgrade"
}

// ErrEarlier means that the store was used with a build of PullCue from before the
// first release, whose records about pull requests this version cannot use.
var ErrEarlier = errors.New("the data store is from a build of PullCue before the first release. " +
	"Its records about pull requests have to be removed before this version can use it. Stop PullCue, and run " +
	"\"go run ./dev/tool remove-prs\" in a checkout of PullCue's source, from the directory with this configuration. " +
	"It keeps the links, people's settings and the notifications set up in channels. Or start with an empty data store")

// CheckFormat returns a *NewerError if a later version of PullCue has
// converted the store, or has begun to, and ErrEarlier if the store is of an
// earlier format. Any other error means that the format could not be read. A
// format record this version cannot understand was written by a later one. A store
// without the record is of the format before there was one if it has records about
// pull requests, and new if it has none.
func (db *DB) CheckFormat(ctx context.Context) error {
	_, err := db.checkFormat(ctx)
	return err
}

// OpenFormat checks the format of a store that has just been opened, as
// CheckFormat does, and gives a new store this version's.
func (db *DB) OpenFormat(ctx context.Context) error {
	found, err := db.checkFormat(ctx)
	if err != nil || found {
		return err
	}
	rec, err := record(formatKey, formatDoc{Format: Format})
	if err != nil {
		return err
	}
	_, err = db.s.Create(ctx, rec)
	if errors.Is(err, store.ErrExists) {
		// Another copy has written it meanwhile.
		return db.CheckFormat(ctx)
	}
	if err != nil {
		return fmt.Errorf("writing the data store's format: %w", err)
	}
	return nil
}

// checkFormat checks the format. found is false if the store is new.
func (db *DB) checkFormat(ctx context.Context) (found bool, err error) {
	r, err := db.s.Get(ctx, formatKey)
	if errors.Is(err, store.ErrNotFound) {
		prs, err := db.s.List(ctx, prsPrefix)
		if err != nil {
			return false, fmt.Errorf("looking for the records of an earlier build: %w", err)
		}
		if len(prs) > 0 {
			return false, ErrEarlier
		}
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the data store's format: %w", err)
	}
	var d formatDoc
	if err := json.Unmarshal(r.Value, &d); err != nil || d.Format <= 0 {
		return true, &NewerError{}
	}
	if f := max(d.Format, d.ConvertingTo); f > Format {
		return true, &NewerError{Format: f, Version: d.Version}
	}
	if d.Format < Format {
		return true, ErrEarlier
	}
	return true, nil
}
