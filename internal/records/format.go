package records

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/pullcue/pullcue/internal/store"
)

// Format is the format of the records this version reads and writes. A store
// is at format 1 unless its format record says otherwise. A later version that
// changes the records raises the number, and converts a store of an earlier
// format before it uses it.
const Format = 1

// formatKey is the record of the store's format. This version reads it and
// never writes it.
const formatKey = "format"

// formatDoc is the format record as a later version writes it. Its fields are
// fixed: the versions already released read them to know that they must stop.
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

// CheckFormat returns a *NewerError if a later version of PullCue has
// converted the store, or has begun to. Any other error means that the format
// could not be read. A format record this version cannot understand was written
// by a later one.
func (db *DB) CheckFormat(ctx context.Context) error {
	r, err := db.s.Get(ctx, formatKey)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the data store's format: %w", err)
	}
	var d formatDoc
	if err := json.Unmarshal(r.Value, &d); err != nil || d.Format <= 0 {
		return &NewerError{}
	}
	if f := max(d.Format, d.ConvertingTo); f > Format {
		return &NewerError{Format: f, Version: d.Version}
	}
	return nil
}
