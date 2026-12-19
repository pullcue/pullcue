package main

import (
	"bytes"
	"context"
	"maps"
	"reflect"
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
