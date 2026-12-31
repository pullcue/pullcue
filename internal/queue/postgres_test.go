// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/pullcue/pullcue/internal/postgrestest"
	"github.com/pullcue/pullcue/internal/store"
)

// openPostgres opens an empty Postgres database, for use in a synctest bubble.
// The test is skipped without a server.
func openPostgres(t *testing.T) *outside {
	t.Helper()
	db := postgrestest.New(t)
	s, err := store.Open(context.Background(), db.URL(db.User, ""), store.Options{PostgresPassword: db.Password})
	must(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return newOutside(t, s)
}

func TestPostgresQueue(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			o := openPostgres(t)
			t.Parallel()
			scenario(t, o, sc.run)
		})
	}
}

// TestPostgresSchedules runs the schedules of TestSchedules on Postgres, each on
// a database of its own.
func TestPostgresSchedules(t *testing.T) {
	sums := &sums{}
	t.Run("run", func(t *testing.T) {
		shards(t, *schedules, func(t *testing.T, seed uint64) bool {
			return t.Run(fmt.Sprint(seed), func(t *testing.T) {
				problem, s := schedule(t, openPostgres(t), seed, whole)
				sums.add(s)
				if problem != "" {
					t.Errorf("%s\n%s", problem, strings.Join(s.trace, "\n"))
				}
			})
		})
	})
	t.Logf("%d event keys told in %d messages, %d schedules with a stop, %d with a lost answer, %d store failures",
		sums.told.Load(), sums.messages.Load(), sums.stopped.Load(), sums.lost.Load(), sums.failed.Load())
}
