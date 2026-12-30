// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/pass"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// readsPR records the passes' reads and answers each with an open pull request in
// repository 100. Nothing asks it anything else.
type readsPR struct {
	pass.GitHub
	reads []string
}

func (g *readsPR) PullRequest(_ context.Context, inst int64, owner, name string, number int, _ bool) (githubapp.PullRequest, bool, error) {
	g.reads = append(g.reads, owner+"/"+name)
	return githubapp.PullRequest{RepositoryID: 100, Repository: owner + "/" + name, Number: number, State: githubapp.PROpen, HeadSHA: "aaa",
		Author: githubapp.Account{ID: 42, Login: "octocat", Type: "User"}}, inst == 7, nil
}

// A webhook about pull requests reaches the passes, which are told when it took
// place, and a ping does not.
func TestEventsReachThePasses(t *testing.T) {
	db := records.New(store.NewMemory())
	gh := &readsPR{}
	happened := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	passes := pass.NewRunner(pass.Deps{Records: db, GitHub: gh, Settings: deliveries(db), Channels: SlackDelivery,
		Wake: func([]records.Entry) {}, Now: time.Now, Log: quietLog()})
	handle := handleEvent(quietLog(), nil, passes)
	repo := githubapp.RepoRef{ID: 100, Owner: "acme", Name: "api"}
	if _, err := db.AddRule(t.Context(), records.Rule{Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}}, Channel: chat.Channel{ID: "C1"},
		OnApproval: records.ModeNone, OnMerge: records.ModeNone, OnClose: records.ModeNone}); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []githubapp.Event{
		githubapp.PingEvent{},
		githubapp.PullRequestEvent{Action: "opened", InstallationID: 7, Repository: repo, Number: 5},
	} {
		if err := handle(t.Context(), githubapp.Delivery{Event: ev}, happened); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"acme/api"}; !slices.Equal(gh.reads, want) {
		t.Errorf("reads = %q, want %q", gh.reads, want)
	}
	entries, _, err := db.Entries(t.Context())
	if err != nil || len(entries) != 1 || !entries[0].Happened.Equal(happened) {
		t.Errorf("queued %+v, %v; want the post, which happened at %v", entries, err, happened)
	}
}

// A webhook that PullCue asked for again took place when GitHub first sent it,
// and its record goes once it has been handled.
func TestReceive(t *testing.T) {
	first := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	received := first.Add(time.Hour)
	for _, tt := range []struct {
		name, guid string
		err        error
		happened   time.Time
		// kept is whether the record is left.
		kept bool
	}{
		{"asked for again", "asked", nil, first, false},
		{"asked for again, and ignored", "asked", githubapp.ErrIgnored, first, false},
		{"asked for again, and failed", "asked", errors.New("GitHub is down"), first, true},
		{"never asked for", "new", nil, received, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := records.New(store.NewMemory())
			if _, err := db.FirstRetry(t.Context(), "asked", first, first.Add(time.Minute), time.Time{}); err != nil {
				t.Fatal(err)
			}
			var got time.Time
			h := receive(quietLog(), db, func(_ context.Context, _ githubapp.Delivery, happened time.Time) error {
				got = happened
				if _, found, err := db.Retry(t.Context(), "asked"); err != nil || !found {
					t.Errorf("the record is found %v, %v while the webhook is handled", found, err)
				}
				return tt.err
			}, func() time.Time { return received })
			if err := h(t.Context(), githubapp.Delivery{GUID: tt.guid, Event: githubapp.PullRequestEvent{}}); !errors.Is(err, tt.err) {
				t.Errorf("err = %v, want %v", err, tt.err)
			}
			if !got.Equal(tt.happened) {
				t.Errorf("it took place at %v, want %v", got, tt.happened)
			}
			if _, found, err := db.Retry(t.Context(), "asked"); err != nil || found != tt.kept {
				t.Errorf("the record is found %v, %v; want %v", found, err, tt.kept)
			}
		})
	}
}

// noDeletes fails every Delete.
type noDeletes struct{ store.Store }

func (noDeletes) Delete(context.Context, string) error { return errors.New("the store is down") }

// A webhook fails if its record cannot be read, and is not handled. If the record
// cannot be deleted, the webhook has been handled all the same.
func TestReceiveWhileTheStoreFails(t *testing.T) {
	mem := store.NewMemory()
	if _, err := mem.Create(t.Context(), store.Record{Key: "retries/bad", Value: []byte(`[]`)}); err != nil {
		t.Fatal(err)
	}
	db := records.New(noDeletes{mem})
	if _, err := db.FirstRetry(t.Context(), "asked", time.Now(), time.Now(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	handled := 0
	h := receive(quietLog(), db, func(context.Context, githubapp.Delivery, time.Time) error { handled++; return nil }, time.Now)
	if err := h(t.Context(), githubapp.Delivery{GUID: "bad", Event: githubapp.PullRequestEvent{}}); err == nil || handled != 0 {
		t.Errorf("a record that cannot be read: %v, handled %d times", err, handled)
	}
	if err := h(t.Context(), githubapp.Delivery{GUID: "asked", Event: githubapp.PullRequestEvent{}}); err != nil || handled != 1 {
		t.Errorf("a record that cannot be deleted: %v, handled %d times", err, handled)
	}
}

// subscribe links the author of the pull requests to a chat user, and
// turns repository 100 on for them.
func subscribe(t *testing.T, db *records.DB) {
	t.Helper()
	ctx := context.Background()
	u := chat.User{Tenant: "T1", ID: "U1"}
	if _, _, err := db.PutLink(ctx, records.Link{GitHubUserID: 42, GitHubLogin: "octocat", Chat: u, Source: records.SourceAdmin}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreatePersonRepo(ctx, records.PersonRepo{Person: 42, Repository: 100, State: records.RepoOn}); err != nil {
		t.Fatal(err)
	}
}
