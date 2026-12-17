package records

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/store"
)

var changedAt = time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)

func sampleSubscription(u chat.User, repo RepositoryID) Subscription {
	return Subscription{
		User:           u,
		Repository:     repo,
		RepositoryName: "acme/api",
		State:          SubscriptionSubscribed,
		Settings: SubscriptionSettings{
			ReviewsComplete:    true,
			ChecksFailed:       true,
			RequiredChecksOnly: false,
			WorkflowFailed:     true,
			RequireLabels:      []string{"backend"},
			ExcludeLabels:      []string{"wontfix"},
			IgnoreChecks:       []string{"test (*)", "ci/circleci: build"},
			IgnoreWorkflows:    []string{"deploy, staging"},
		},
		Offer:     "D1/1700000000.000100",
		ChangedAt: changedAt,
	}
}

func mustCreateSubscription(t *testing.T, db *DB, s Subscription) Subscription {
	t.Helper()
	created, err := db.CreateSubscription(testCtx, s)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func TestSubscriptionRoundTrip(t *testing.T) {
	db, s := newDB(t)
	want := sampleSubscription(alice, 100)
	created := mustCreateSubscription(t, db, want)
	if created.Version == "" {
		t.Fatal("created with no version")
	}
	want.Version = created.Version
	if !reflect.DeepEqual(created, want) {
		t.Errorf("created =\n%+v\nwant\n%+v", created, want)
	}

	got, found, err := db.Subscription(testCtx, alice, 100)
	if err != nil || !found {
		t.Fatalf("Subscription = found %v, %v", found, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read =\n%+v\nwant\n%+v", got, want)
	}

	if got := keys(t, s, "subscriptions/"); !slices.Equal(got, []string{"subscriptions/T1/U1/100"}) {
		t.Errorf("keys = %v", got)
	}

	// An offered record with no settings reads back with empty lists, not
	// nil, and with no offer.
	bare := Subscription{User: alice, Repository: 200, RepositoryName: "acme/web", State: SubscriptionOffered, ChangedAt: changedAt}
	mustCreateSubscription(t, db, bare)
	got, _, _ = db.Subscription(testCtx, alice, 200)
	if got.State != SubscriptionOffered || got.Offer != "" || got.Settings.RequireLabels == nil || got.Settings.IgnoreWorkflows == nil {
		t.Errorf("bare record read as %+v", got)
	}
	r, _ := s.Get(testCtx, "subscriptions/T1/U1/200")
	var doc map[string]any
	if err := json.Unmarshal(r.Value, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["offer_message_ref"]; ok {
		t.Errorf("stored an empty offer: %s", r.Value)
	}
	if doc["state"] != "offered" || doc["repository_id"] != float64(200) {
		t.Errorf("stored %s", r.Value)
	}
}

func TestSubscriptionMissing(t *testing.T) {
	db, _ := newDB(t)
	mustCreateSubscription(t, db, sampleSubscription(alice, 100))
	for _, tc := range []struct {
		u    chat.User
		repo RepositoryID
	}{{alice, 101}, {bob, 100}} {
		if _, found, err := db.Subscription(testCtx, tc.u, tc.repo); err != nil || found {
			t.Errorf("Subscription(%v, %d) = found %v, %v", tc.u, tc.repo, found, err)
		}
	}
}

func TestCreateSubscriptionTwice(t *testing.T) {
	db, _ := newDB(t)
	first := mustCreateSubscription(t, db, sampleSubscription(alice, 100))
	second := sampleSubscription(alice, 100)
	second.State = SubscriptionOffered
	if _, err := db.CreateSubscription(testCtx, second); !errors.Is(err, ErrConflict) {
		t.Fatalf("second Create = %v, want ErrConflict", err)
	}
	got, _, _ := db.Subscription(testCtx, alice, 100)
	if got.State != SubscriptionSubscribed || got.Version != first.Version {
		t.Errorf("the second Create changed the record: %+v", got)
	}
	// Another user, or another repository, is another record.
	mustCreateSubscription(t, db, sampleSubscription(bob, 100))
	mustCreateSubscription(t, db, sampleSubscription(alice, 101))
}

func TestPutSubscription(t *testing.T) {
	db, _ := newDB(t)
	created := mustCreateSubscription(t, db, sampleSubscription(alice, 100))

	changed := created
	changed.State = SubscriptionDeclined
	changed.RepositoryName = "acme/api-renamed"
	changed.Settings.IgnoreChecks = nil
	saved, err := db.PutSubscription(testCtx, changed)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Version == "" || saved.Version == created.Version {
		t.Errorf("version after Put = %q, was %q", saved.Version, created.Version)
	}
	got, _, _ := db.Subscription(testCtx, alice, 100)
	if got.State != SubscriptionDeclined || got.RepositoryName != "acme/api-renamed" || len(got.Settings.IgnoreChecks) != 0 || got.Version != saved.Version {
		t.Errorf("read after Put = %+v", got)
	}

	// The copy read before the Put is out of date.
	stale := created
	stale.State = SubscriptionSubscribed
	if _, err := db.PutSubscription(testCtx, stale); !errors.Is(err, ErrConflict) {
		t.Errorf("stale Put = %v, want ErrConflict", err)
	}
	if got, _, _ := db.Subscription(testCtx, alice, 100); got.State != SubscriptionDeclined {
		t.Errorf("the stale Put wrote: %+v", got)
	}

	// A record deleted since it was read is a conflict too.
	if err := db.DeleteSubscription(testCtx, alice, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutSubscription(testCtx, saved); !errors.Is(err, ErrConflict) {
		t.Errorf("Put after Delete = %v, want ErrConflict", err)
	}
	if _, found, _ := db.Subscription(testCtx, alice, 100); found {
		t.Error("Put after Delete created the record")
	}

	// A record that was never read cannot be written.
	if _, err := db.PutSubscription(testCtx, sampleSubscription(alice, 300)); err == nil {
		t.Error("Put with no version succeeded")
	}
}

func TestSubscriptionRefused(t *testing.T) {
	db, s := newDB(t)
	bad := map[string]func(*Subscription){
		"no tenant":     func(s *Subscription) { s.User.Tenant = "" },
		"no user":       func(s *Subscription) { s.User.ID = "" },
		"no repository": func(s *Subscription) { s.Repository = 0 },
		"no state":      func(s *Subscription) { s.State = "" },
		"unknown state": func(s *Subscription) { s.State = "maybe" },
	}
	for name, f := range bad {
		sub := sampleSubscription(alice, 100)
		f(&sub)
		if _, err := db.CreateSubscription(testCtx, sub); err == nil || errors.Is(err, ErrConflict) {
			t.Errorf("%s: Create = %v", name, err)
		}
		sub.Version = "1"
		if _, err := db.PutSubscription(testCtx, sub); err == nil || errors.Is(err, ErrConflict) {
			t.Errorf("%s: Put = %v", name, err)
		}
	}
	if got := keys(t, s, ""); len(got) != 0 {
		t.Errorf("keys = %v", got)
	}
}

func TestUserSubscriptions(t *testing.T) {
	db, s := newDB(t)
	u12 := chat.User{Tenant: "T1", ID: "U12"}
	otherTenant := chat.User{Tenant: "T2", ID: "U1"}
	for _, sub := range []Subscription{
		sampleSubscription(alice, 9),
		sampleSubscription(alice, 10),
		{User: alice, Repository: 1000, State: SubscriptionDeclined},
		sampleSubscription(u12, 9),
		sampleSubscription(bob, 9),
		sampleSubscription(otherTenant, 11),
	} {
		mustCreateSubscription(t, db, sub)
	}
	// The record of one setting for every repository is not one of these.
	if err := db.PutSubscriptions(testCtx, alice, DefaultSubscriptions); err != nil {
		t.Fatal(err)
	}

	repos := func(subs []Subscription) []RepositoryID {
		var out []RepositoryID
		for _, s := range subs {
			out = append(out, s.Repository)
		}
		return out
	}
	got, err := db.UserSubscriptions(testCtx, alice)
	if err != nil {
		t.Fatal(err)
	}
	// In order of ID, though 10 sorts before 9 as text, and not reaching U12.
	if want := []RepositoryID{9, 10, 1000}; !slices.Equal(repos(got), want) {
		t.Errorf("alice's repositories = %v, want %v", repos(got), want)
	}
	for _, sub := range got {
		if sub.User != alice || sub.Version == "" {
			t.Errorf("listed %+v", sub)
		}
	}
	if got, _ := db.UserSubscriptions(testCtx, u12); !slices.Equal(repos(got), []RepositoryID{9}) {
		t.Errorf("U12's repositories = %v", repos(got))
	}
	if got, _ := db.UserSubscriptions(testCtx, chat.User{Tenant: "T1", ID: "U3"}); len(got) != 0 {
		t.Errorf("a user with none has %v", repos(got))
	}

	// A listed record can be written back with its version.
	got[0].State = SubscriptionDeclined
	if _, err := db.PutSubscription(testCtx, got[0]); err != nil {
		t.Errorf("Put of a listed record = %v", err)
	}

	// A record whose key and repository disagree is refused.
	if _, err := s.Put(testCtx, store.Record{Key: "subscriptions/T1/U3/5", Value: json.RawMessage(`{"repository_id":6,"state":"subscribed"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UserSubscriptions(testCtx, chat.User{Tenant: "T1", ID: "U3"}); err == nil {
		t.Error("listed a record whose key and repository disagree")
	}
	if _, _, err := db.Subscription(testCtx, chat.User{Tenant: "T1", ID: "U3"}, 5); err == nil {
		t.Error("read a record whose key and repository disagree")
	}
}

func TestSubscriptionKeysEscaped(t *testing.T) {
	db, s := newDB(t)
	odd := chat.User{Tenant: "T/1", ID: "U/1"}
	mustCreateSubscription(t, db, sampleSubscription(odd, 100))
	if got := keys(t, s, "subscriptions/"); !slices.Equal(got, []string{"subscriptions/T%2F1/U%2F1/100"}) {
		t.Errorf("keys = %v", got)
	}
	got, err := db.UserSubscriptions(testCtx, odd)
	if err != nil || len(got) != 1 || got[0].User != odd {
		t.Errorf("UserSubscriptions = %+v, %v", got, err)
	}
}

func TestDeleteSubscriptions(t *testing.T) {
	db, s := newDB(t)
	u12 := chat.User{Tenant: "T1", ID: "U12"}
	mustCreateSubscription(t, db, sampleSubscription(alice, 100))
	mustCreateSubscription(t, db, sampleSubscription(alice, 101))
	mustCreateSubscription(t, db, sampleSubscription(u12, 100))
	mustCreateSubscription(t, db, sampleSubscription(bob, 100))

	if err := db.DeleteSubscription(testCtx, alice, 100); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteSubscription(testCtx, alice, 100); err != nil {
		t.Errorf("deleting again = %v", err)
	}
	if _, found, _ := db.Subscription(testCtx, alice, 100); found {
		t.Error("deleted record still there")
	}
	// Deleted, it can be created again.
	mustCreateSubscription(t, db, sampleSubscription(alice, 100))

	if err := db.DeleteUserSubscriptions(testCtx, alice); err != nil {
		t.Fatal(err)
	}
	want := []string{"subscriptions/T1/U12/100", "subscriptions/T1/U2/100"}
	if got := keys(t, s, "subscriptions/"); !slices.Equal(got, want) {
		t.Errorf("keys after deleting alice's = %v, want %v", got, want)
	}
	if err := db.DeleteUserSubscriptions(testCtx, alice); err != nil {
		t.Errorf("deleting none = %v", err)
	}
}

func TestLabelsMatch(t *testing.T) {
	pr := PullRequest{Labels: []string{"backend", "Urgent"}}
	tests := []struct {
		name             string
		require, exclude []string
		want             bool
	}{
		{"no filters", nil, nil, true},
		{"required present", []string{"backend"}, nil, true},
		{"required in another case", []string{"URGENT", "Backend"}, nil, true},
		{"required missing", []string{"backend", "frontend"}, nil, false},
		{"excluded absent", nil, []string{"wontfix"}, true},
		{"excluded present", nil, []string{"urgent"}, false},
		{"both", []string{"backend"}, []string{"wontfix"}, true},
		{"both, excluded present", []string{"backend"}, []string{"BACKEND"}, false},
	}
	for _, tt := range tests {
		if got := pr.LabelsMatch(tt.require, tt.exclude); got != tt.want {
			t.Errorf("%s: LabelsMatch = %v, want %v", tt.name, got, tt.want)
		}
	}
	if (PullRequest{}).LabelsMatch([]string{"backend"}, nil) {
		t.Error("a PR with no labels has a required one")
	}
}
