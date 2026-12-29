// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

func TestPeopleCheck(t *testing.T) {
	db, s := newDB(t)
	never, err := db.PeopleCheck(testCtx)
	if err != nil || !reflect.DeepEqual(never, PeopleCheck{}) {
		t.Fatalf("PeopleCheck on an empty store = %+v, %v", never, err)
	}

	// The chat half finishes before the GitHub half ever has.
	c := never
	c.ChatFinishedAt = linked.In(abroad)
	chatOnly, err := db.SavePeopleCheck(testCtx, c)
	if err != nil {
		t.Fatal(err)
	}
	stored := func(want string) {
		t.Helper()
		r, err := s.Get(testCtx, "people_check")
		if err != nil {
			t.Fatal(err)
		}
		if string(r.Value) != want {
			t.Errorf("stored as\n%s\nwant\n%s", r.Value, want)
		}
		if !r.Expires.IsZero() {
			t.Errorf("expires %v, want never", r.Expires)
		}
	}
	stored(`{"chat_finished_at":"2026-12-17T10:00:00Z"}`)

	c = chatOnly
	c.GitHubFinishedAt = linked.Add(time.Hour).In(abroad)
	c.Organizations = []CheckedOrganization{{ID: 11}, {ID: 12, AwaySince: linked.Add(time.Minute).In(abroad)}}
	saved, err := db.SavePeopleCheck(testCtx, c)
	if err != nil {
		t.Fatal(err)
	}
	stored(`{"chat_finished_at":"2026-12-17T10:00:00Z","github_finished_at":"2026-12-17T11:00:00Z",` +
		`"organizations":[{"id":11},{"id":12,"away_since":"2026-12-17T10:01:00Z"}]}`)
	got, err := db.PeopleCheck(testCtx)
	if err != nil || !reflect.DeepEqual(got, saved) {
		t.Errorf("PeopleCheck = %+v, %v; want %+v", got, err, saved)
	}
	if !got.ChatFinishedAt.Equal(linked) || !got.GitHubFinishedAt.Equal(linked.Add(time.Hour)) ||
		!slices.Equal(got.Organizations, []CheckedOrganization{{ID: 11}, {ID: 12, AwaySince: linked.Add(time.Minute)}}) {
		t.Errorf("PeopleCheck = %+v", got)
	}

	if !c.Organizations[1].AwaySince.Equal(saved.Organizations[1].AwaySince) || c.Organizations[1].AwaySince.Location() != abroad {
		t.Error("SavePeopleCheck changed the record it was given")
	}

	// The organisation is back.
	got.Organizations[1].AwaySince = time.Time{}
	if _, err := db.SavePeopleCheck(testCtx, got); err != nil {
		t.Fatal(err)
	}
	if back, err := db.PeopleCheck(testCtx); err != nil || !slices.Equal(back.Organizations, []CheckedOrganization{{ID: 11}, {ID: 12}}) || !back.GitHubFinishedAt.Equal(got.GitHubFinishedAt) {
		t.Errorf("PeopleCheck = %+v, %v; want no organisation away", back, err)
	}
	if got := keys(t, s, ""); !slices.Equal(got, []string{"people_check"}) {
		t.Errorf("keys = %v", got)
	}
}

// Two copies, or the two halves, that have read the same record cannot undo each
// other's part.
func TestPeopleCheckTwoWriters(t *testing.T) {
	db, _ := newDB(t)
	for _, name := range []string{"the first write", "a later write"} {
		read, err := db.PeopleCheck(testCtx)
		if err != nil {
			t.Fatal(err)
		}
		chat, github := read, read
		chat.ChatFinishedAt = read.ChatFinishedAt.Add(time.Hour)
		github.GitHubFinishedAt = read.GitHubFinishedAt.Add(2 * time.Hour)
		if _, err := db.SavePeopleCheck(testCtx, chat); err != nil {
			t.Fatal(err)
		}
		if _, err := db.SavePeopleCheck(testCtx, github); !errors.Is(err, ErrConflict) {
			t.Errorf("%s from an old reading = %v, want a conflict", name, err)
		}
		again, err := db.PeopleCheck(testCtx)
		if err != nil {
			t.Fatal(err)
		}
		again.GitHubFinishedAt = github.GitHubFinishedAt
		if _, err := db.SavePeopleCheck(testCtx, again); err != nil {
			t.Fatal(err)
		}
		if got, err := db.PeopleCheck(testCtx); err != nil || !got.ChatFinishedAt.Equal(chat.ChatFinishedAt) || !got.GitHubFinishedAt.Equal(github.GitHubFinishedAt) {
			t.Errorf("%s left %+v, %v; want both halves' times", name, got, err)
		}
	}
}

func TestPeopleCheckDamaged(t *testing.T) {
	db, s := newDB(t)
	if _, err := s.Put(testCtx, store.Record{Key: "people_check", Value: []byte(`"damaged"`)}); err != nil {
		t.Fatal(err)
	}
	c, err := db.PeopleCheck(testCtx)
	if !isDamaged(err, "people_check") {
		t.Errorf("PeopleCheck = %+v, %v; want a damaged record", c, err)
	}
	// What the caller got does not write over the record.
	if _, err := db.SavePeopleCheck(testCtx, c); !errors.Is(err, ErrConflict) {
		t.Errorf("SavePeopleCheck after that = %v, want a conflict", err)
	}
}
