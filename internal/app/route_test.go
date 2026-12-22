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
	handle := handleEvent(quietLog(), db, nil, engine, time.Now)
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
	handle := handleEvent(quietLog(), db, nil, engine, time.Now)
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
	handle := handleEvent(quietLog(), db, nil, engine, time.Now)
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

func TestIsLate(t *testing.T) {
	db := records.New(store.NewMemory())
	ctx := context.Background()
	first := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	if _, err := db.FirstRetry(ctx, "asked", first, first.Add(time.Hour), time.Time{}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, guid string
		after      time.Duration
		want       bool
	}{
		{"asked for again soon", "asked", 5 * time.Minute, false},
		{"exactly 30 minutes", "asked", 30 * time.Minute, false},
		{"more than 30 minutes", "asked", 30*time.Minute + time.Second, true},
		{"days", "asked", 48 * time.Hour, true},
		{"never asked for again", "new", 48 * time.Hour, false},
	} {
		if got, err := isLate(ctx, db, c.guid, first.Add(c.after)); err != nil || got != c.want {
			t.Errorf("%s: late %v, %v; want %v", c.name, got, err, c.want)
		}
	}
}

// A webhook that may send a notification fails if PullCue cannot read whether
// it is late. One that sends nothing is not looked up.
func TestLatenessUnreadable(t *testing.T) {
	mem := store.NewMemory()
	db := records.New(mem)
	ctx := context.Background()
	if _, err := mem.Create(ctx, store.Record{Key: "retries/g", Value: []byte(`[]`)}); err != nil {
		t.Fatal(err)
	}
	engine := notify.NewEngine(notify.Deps{Records: db, GitHub: &readsPR{}, Sender: &chattest.Fake{}, Now: time.Now, Log: quietLog(),
		Deliveries: deliveries(db), Delivery: SlackDelivery})
	handle := handleEvent(quietLog(), db, nil, engine, time.Now)
	repo := githubapp.RepoRef{ID: 100, Owner: "acme", Name: "api"}
	for _, c := range []struct {
		name  string
		event githubapp.Event
		fails bool
	}{
		{"pull request", githubapp.PullRequestEvent{Action: "opened", InstallationID: 7, Repository: repo, Number: 5}, true},
		{"review", githubapp.PullRequestReviewEvent{Action: "submitted", InstallationID: 7, Repository: repo, Number: 5}, true},
		{"failed check", githubapp.CheckRunEvent{Action: "completed", InstallationID: 7, Repository: repo, HeadSHA: "aaa", Conclusion: "failure"}, true},
		{"failed status", githubapp.StatusEvent{InstallationID: 7, Repository: repo, SHA: "aaa", State: "failure"}, true},
		{"completed run", githubapp.WorkflowRunEvent{Action: "completed", InstallationID: 7, Repository: repo, RunID: 9, HeadSHA: "mmm", Conclusion: "failure"}, true},
		{"passed check", githubapp.CheckRunEvent{Action: "completed", InstallationID: 7, Repository: repo, HeadSHA: "aaa", Conclusion: "success"}, false},
		{"successful run", githubapp.WorkflowRunEvent{Action: "completed", InstallationID: 7, Repository: repo, RunID: 9, HeadSHA: "mmm", Conclusion: "success"}, false},
		{"started run", githubapp.WorkflowRunEvent{Action: "in_progress", InstallationID: 7, Repository: repo, RunID: 9, HeadSHA: "mmm"}, false},
	} {
		if err := handle(ctx, githubapp.Delivery{GUID: "g", Event: c.event}); (err != nil) != c.fails {
			t.Errorf("%s: %v; want an error: %v", c.name, err, c.fails)
		}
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
