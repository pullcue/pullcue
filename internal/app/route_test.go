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

func (g *readsPR) PullRequest(_ context.Context, inst int64, owner, name string, number int) (githubapp.PullRequest, bool, error) {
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

// A webhook is handled with the time that it gives for its event. One that is ignored or
// fails is so for GitHub too.
func TestReceive(t *testing.T) {
	happened := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	for _, want := range []error{nil, githubapp.ErrIgnored, errors.New("GitHub is down")} {
		var got time.Time
		h := receive(func(_ context.Context, _ githubapp.Delivery, at time.Time) error { got = at; return want }, func() time.Time { return happened.Add(time.Hour) })
		if err := h(t.Context(), githubapp.Delivery{Event: githubapp.PullRequestEvent{UpdatedAt: happened}}); !errors.Is(err, want) || !got.Equal(happened) {
			t.Errorf("%v at %v, want %v at %v", err, got, want, happened)
		}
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
