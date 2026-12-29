// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
)

// Copy copies every record of from into to, with its value and its expiry.
// Versions are not copied: each store gives its own. A record is written
// with Create, so nothing in to is overwritten. A record already in to with
// the same value and expiry counts as present. One with another value or
// expiry stops the copy, with that key unchanged, so that a copy into a
// store in use cannot write old data over new. A second run after a
// failure carries on where the first stopped.
func Copy(ctx context.Context, from, to Store) (copied, present int, err error) {
	recs, err := from.List(ctx, "")
	if err != nil {
		return 0, 0, fmt.Errorf("listing the records to copy: %w", err)
	}
	for _, r := range recs {
		_, err := to.Create(ctx, Record{Key: r.Key, Value: r.Value, Expires: r.Expires})
		if err == nil {
			copied++
			continue
		}
		if !errors.Is(err, ErrExists) {
			return copied, present, fmt.Errorf("copying %q: %w", r.Key, err)
		}
		old, err := to.Get(ctx, r.Key)
		if err != nil {
			return copied, present, fmt.Errorf("reading %q, which the destination already holds: %w", r.Key, err)
		}
		if !bytes.Equal(old.Value, r.Value) || !old.Expires.Equal(normalExpiry(r.Expires)) {
			return copied, present, fmt.Errorf("the destination already holds %q with another value or expiry; the copy stopped there and left it unchanged", r.Key)
		}
		present++
	}
	return copied, present, nil
}
