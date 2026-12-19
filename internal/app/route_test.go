package app

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/notify"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// readsPR records the engine's reads and answers each with an open pull
// request in repository 100.
type readsPR struct {
	reads      []string
	checkReads int
}

func (g *readsPR) PullRequest(_ context.Context, inst int64, owner, name string, number int, withChecks bool) (githubapp.PullRequest, bool, error) {
	g.reads = append(g.reads, owner+"/"+name)
	if withChecks {
		g.checkReads++
	}
	return githubapp.PullRequest{RepositoryID: 100, Repository: owner + "/" + name, Number: number, State: githubapp.PROpen, HeadSHA: "aaa",
		Author: githubapp.Account{ID: 42, Login: "octocat", Type: "User"}}, inst == 7, nil
}

func TestPullRequestEventsReachTheEngine(t *testing.T) {
	db := records.New(store.NewMemory())
	gh := &readsPR{}
	engine := notify.NewEngine(notify.Deps{Records: db, GitHub: gh, Sender: &chattest.Fake{}, Now: time.Now, Log: quietLog(),
		Deliveries: deliveries(db), Delivery: SlackDelivery})
	handle := handleEvent(quietLog(), nil, engine)
	repo := githubapp.RepoRef{ID: 100, Owner: "acme", Name: "api"}
	ctx := context.Background()

	for _, ev := range []githubapp.Event{
		githubapp.PullRequestEvent{Action: "review_requested", InstallationID: 7, Repository: repo, Number: 5, RequestedTeam: &githubapp.TeamRef{ID: 9, Slug: "testers"}},
		githubapp.PullRequestReviewEvent{Action: "submitted", InstallationID: 7, Repository: repo, Number: 5},
		// No installation: nothing to read.
		githubapp.PullRequestEvent{Action: "opened", Repository: repo, Number: 6},
	} {
		if err := handle(ctx, githubapp.Delivery{Name: "pull_request", GUID: "g", Event: ev}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"acme/api", "acme/api"}; !slices.Equal(gh.reads, want) {
		t.Errorf("reads = %q, want %q", gh.reads, want)
	}
	pr, found, err := db.PR(ctx, records.PRRef{Installation: 7, Repository: 100, Number: 5})
	if err != nil || !found {
		t.Fatalf("record: found %v, err %v", found, err)
	}
	if !slices.Equal(pr.Teams, []records.TeamID{9}) {
		t.Errorf("teams = %v, want the team the webhook named", pr.Teams)
	}
}

func TestFinishedChecksReachTheEngine(t *testing.T) {
	db := records.New(store.NewMemory())
	gh := &readsPR{}
	engine := notify.NewEngine(notify.Deps{Records: db, GitHub: gh, Sender: &chattest.Fake{}, Now: time.Now, Log: quietLog(),
		Deliveries: deliveries(db), Delivery: SlackDelivery})
	handle := handleEvent(quietLog(), nil, engine)
	repo := githubapp.RepoRef{ID: 100, Owner: "acme", Name: "api"}
	ctx := context.Background()
	subscribe(t, db)
	// The pull request is seen first, so its head commit aaa points to it.
	pr := githubapp.PullRequestEvent{Action: "opened", InstallationID: 7, Repository: repo, Number: 5}
	if err := handle(ctx, githubapp.Delivery{Name: "pull_request", GUID: "g", Event: pr}); err != nil {
		t.Fatal(err)
	}

	for _, d := range []githubapp.Delivery{
		{Name: "check_run", Event: githubapp.CheckRunEvent{Action: "completed", InstallationID: 7, Repository: repo, HeadSHA: "aaa", Conclusion: "success"}},
		{Name: "status", Event: githubapp.StatusEvent{InstallationID: 7, Repository: repo, SHA: "aaa", State: "pending"}},
		{Name: "check_run", Event: githubapp.CheckRunEvent{Action: "completed", InstallationID: 7, Repository: repo, HeadSHA: "aaa", Conclusion: "failure"}},
		{Name: "status", Event: githubapp.StatusEvent{InstallationID: 7, Repository: repo, SHA: "aaa", State: "failure"}},
	} {
		if err := handle(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	// The two failures read the checks; the check that passed and the
	// pending status cost nothing.
	if gh.checkReads != 2 {
		t.Errorf("%d reads of the checks, want 2", gh.checkReads)
	}
}

func TestWorkflowRunsAndRemovalsReachTheEngine(t *testing.T) {
	db := records.New(store.NewMemory())
	sender := &chattest.Fake{}
	engine := notify.NewEngine(notify.Deps{Records: db, GitHub: &readsPR{}, Sender: sender, Now: time.Now, Log: quietLog(),
		Deliveries: deliveries(db), Delivery: SlackDelivery})
	handle := handleEvent(quietLog(), nil, engine)
	repo := githubapp.RepoRef{ID: 100, Owner: "acme", Name: "api"}
	ctx := context.Background()
	merged := time.Now().Add(-time.Hour)
	pr := records.PRRef{Installation: 7, Repository: 100, Number: 5}
	subscribe(t, db)
	if _, err := db.SavePR(ctx, records.PullRequest{Ref: pr, Repository: "acme/api", BaseBranch: "main", AuthorID: 42,
		State: records.PRMerged, HeadSHA: "aaa", MergeSHA: "mmm", MergedAt: merged, ClosedAt: merged}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutMerge(ctx, pr, "mmm"); err != nil {
		t.Fatal(err)
	}
	exists := func() bool {
		_, found, err := db.PR(ctx, pr)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}

	run := githubapp.WorkflowRunEvent{Action: "completed", InstallationID: 7, Repository: repo, RunID: 9, Name: "post-merge",
		HeadSHA: "mmm", HeadBranch: "main", Conclusion: "failure", StartedAt: merged.Add(time.Minute)}
	for _, d := range []githubapp.Delivery{
		{Name: "workflow_run", Event: run},
		// Neither of these removes anything.
		{Name: "installation", Event: githubapp.InstallationEvent{Action: "suspend", InstallationID: 7}},
		{Name: "installation_repositories", Event: githubapp.InstallationRepositoriesEvent{Action: "added", InstallationID: 7}},
	} {
		if err := handle(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(sender.CallsOf(chattest.OpDM)); got != 1 {
		t.Errorf("%d DMs for the failed run, want 1", got)
	}
	if !exists() {
		t.Fatal("the record went before any removal")
	}

	removed := githubapp.InstallationRepositoriesEvent{Action: "removed", InstallationID: 7, RemovedRepositoryIDs: []int64{100}}
	if err := handle(ctx, githubapp.Delivery{Name: "installation_repositories", Event: removed}); err != nil {
		t.Fatal(err)
	}
	if exists() {
		t.Error("the record is still there after its repository was removed")
	}

	if _, err := db.SavePR(ctx, records.PullRequest{Ref: pr, State: records.PROpen}); err != nil {
		t.Fatal(err)
	}
	if err := handle(ctx, githubapp.Delivery{Name: "installation", Event: githubapp.InstallationEvent{Action: "deleted", InstallationID: 7}}); err != nil {
		t.Fatal(err)
	}
	if exists() {
		t.Error("the record is still there after its installation was deleted")
	}
}

// subscribe links the author of readsPR's pull requests to a chat user, and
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
