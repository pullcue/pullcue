// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

func TestConvertSubs(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	db := records.New(st)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	every := records.Boxes{}
	for _, k := range settings.Kinds() {
		every[k] = true
	}
	svc := settings.NewService(settings.Deps{Records: db, Now: func() time.Time { return now }, Deliveries: settings.Deliveries{
		First: every,
		All: []settings.Delivery{{Name: "slack", Connected: func(ctx context.Context, id records.GitHubUserID) (bool, error) {
			_, found, err := db.Link(ctx, id)
			return found, err
		}}},
	}})
	for id, login := range map[records.GitHubUserID]string{42: "alice", 43: "alice-work"} {
		if _, _, err := db.PutLink(ctx, records.Link{GitHubUserID: id, GitHubLogin: login, Chat: chat.User{Tenant: "T1", ID: "U/1"},
			Source: records.SourceSelf}); err != nil {
			t.Fatal(err)
		}
	}
	old := map[string]string{
		"subscriptions/T1/U%2F1/100": `{"repository_id":100,"repository_name":"acme/api","state":"subscribed","reviews_complete":true,
			"changes_requested":false,"checks_failed":true,"required_checks_only":false,"workflow_failed":true,"require_labels":["a"],
			"exclude_labels":["b"],"ignore_checks":["c"],"ignore_workflows":["d"],"offer_message_ref":"D1/1","changed_at":"2026-12-18T10:00:00Z"}`,
		"subscriptions/T1/U%2F1/101": `{"repository_id":101,"repository_name":"acme/web","state":"declined","changed_at":"2026-12-18T10:00:00Z"}`,
		"subscriptions/T1/U%2F1/102": `{"repository_id":102,"repository_name":"acme/new","state":"offered","changed_at":"2026-12-18T10:00:00Z"}`,
		"subscriptions/T1/U2/100":    `{"repository_id":100,"repository_name":"acme/api","state":"subscribed","changed_at":"2026-12-18T10:00:00Z"}`,
	}
	for k, v := range old {
		if _, err := st.Create(ctx, store.Record{Key: k, Value: []byte(v)}); err != nil {
			t.Fatal(err)
		}
	}
	// One account has chosen already.
	if _, err := db.CreatePersonRepo(ctx, records.PersonRepo{Person: 43, Repository: 101, State: records.RepoOn}); err != nil {
		t.Fatal(err)
	}

	// Running it twice gives the same as once.
	for i := range 2 {
		var out bytes.Buffer
		if err := convertSubs(ctx, st, db, svc, "slack", &out); err != nil {
			t.Fatal(err)
		}
		first := "copied, on"
		if i == 1 {
			first = "has a record already, which is kept"
		}
		for _, want := range []string{
			"subscriptions/T1/U2/100: no GitHub account is linked",
			"subscriptions/T1/U%2F1/102: offered and not answered",
			"subscriptions/T1/U%2F1/100 to alice (42): " + first,
			"subscriptions/T1/U%2F1/101 to alice-work (43): has a record already, which is kept",
			"4 old records read and left in place\n",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("run %d printed no %q:\n%s", i+1, want, out.String())
			}
		}
	}
	for id, states := range map[records.GitHubUserID][]records.RepoState{
		42: {records.RepoOn, records.RepoIgnored},
		43: {records.RepoOn, records.RepoOn},
	} {
		p, found, err := db.Person(ctx, id)
		if err != nil || !found || !maps.Equal(p.Deliveries["slack"].Defaults, every) {
			t.Errorf("person %d is %+v, %v, %v", id, p, found, err)
		}
		repos, err := db.PersonRepos(ctx, id)
		if err != nil || len(repos) != len(states) {
			t.Fatalf("person %d has %+v, %v", id, repos, err)
		}
		for i, want := range states {
			if repos[i].State != want {
				t.Errorf("person %d: repository %d is %s, want %s", id, repos[i].Repository, repos[i].State, want)
			}
		}
		r := repos[0]
		if want := (records.RepoFilters{RequireLabels: []string{"a"}, ExcludeLabels: []string{"b"}, IgnoreChecks: []string{"c"}, IgnoreWorkflows: []string{"d"}}); !reflect.DeepEqual(r.Filters, want) {
			t.Errorf("person %d: filters %+v", id, r.Filters)
		}
		if want := (records.Boxes{settings.ChangesRequested: false}); !maps.Equal(r.Boxes["slack"], want) ||
			r.RepositoryName != "acme/api" || !r.ChangedAt.Equal(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)) {
			t.Errorf("person %d: %+v", id, r)
		}
	}

	if err := removeSubs(ctx, st, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if left, err := st.List(ctx, "subscriptions/"); err != nil || len(left) != 0 {
		t.Errorf("left %v, %v", left, err)
	}
	if repos, _ := db.PersonRepos(ctx, 42); len(repos) != 2 {
		t.Errorf("the copies went too: %+v", repos)
	}
}

func TestRemovePRs(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	earlier := []string{"heads/7/100/aaa/5", "late/dm/42", "merges/7/100/mmm", "posts/7/100/5/C1", "prs/7/100/5", "sent/7/100/5/dm/approved/1"}
	kept := []string{"catchup", "links/42", "people/42", "people_repos/42/100", "rules/1"}
	for _, key := range slices.Concat(earlier, kept) {
		if _, err := st.Create(ctx, store.Record{Key: key, Value: []byte("{}")}); err != nil {
			t.Fatal(err)
		}
	}
	if err := records.New(st).OpenFormat(ctx); !errors.Is(err, records.ErrEarlier) {
		t.Fatalf("OpenFormat before = %v, want ErrEarlier", err)
	}
	// The second time, the store is fit already.
	for _, want := range []string{"removed 6 records", "nothing was removed"} {
		var out bytes.Buffer
		if err := removePRs(ctx, st, &out); err != nil || !strings.Contains(out.String(), want) {
			t.Errorf("printed %q, %v; want %q", out.String(), err, want)
		}
		recs, err := st.List(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range recs {
			got = append(got, r.Key)
		}
		if want := []string{"catchup", "format", "links/42", "people/42", "people_repos/42/100", "rules/1"}; !slices.Equal(got, want) {
			t.Errorf("left %q, want %q", got, want)
		}
	}
	if err := records.New(st).OpenFormat(ctx); err != nil {
		t.Errorf("OpenFormat after = %v", err)
	}
}

// A removal that stops part way can be made again.
func TestRemovePRsThatStops(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	for _, key := range []string{"heads/7/100/aaa/5", "prs/7/100/5", "sent/7/100/5/dm/approved/1"} {
		if _, err := st.Create(ctx, store.Record{Key: key, Value: []byte("{}")}); err != nil {
			t.Fatal(err)
		}
	}
	if err := removePRs(ctx, &oneDelete{Memory: st}, io.Discard); err == nil {
		t.Fatal("the removal did not stop")
	}
	var out bytes.Buffer
	if err := removePRs(ctx, st, &out); err != nil || !strings.Contains(out.String(), "removed 2 records") {
		t.Errorf("the second removal printed %q, %v", out.String(), err)
	}
}

// oneDelete makes one delete, and then none.
type oneDelete struct {
	*store.Memory
	done bool
}

func (s *oneDelete) Delete(ctx context.Context, key string) error {
	if s.done {
		return errors.New("the store is down")
	}
	s.done = true
	return s.Memory.Delete(ctx, key)
}
