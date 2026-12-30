// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

//go:build live

package githubapp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
)

// liveApp returns an App built from the configuration in the repository
// root, so that no credential passes through whoever runs the test.
func liveApp(t *testing.T) (*App, config.Config) {
	t.Helper()
	cfg, _, err := config.Load("../..", os.Environ())
	if err != nil {
		t.Fatalf("loading the configuration: %v", err)
	}
	if cfg.GitHub.AppID == 0 || !cfg.GitHub.PrivateKey.IsSet() {
		t.Skip("the GitHub App's ID or private key is not set")
	}
	return NewApp(cfg.GitHub.AppID, cfg.GitHub.PrivateKey.Reveal(), cfg.GitHub.APIURL, cfg.GitHub.GraphQLURL, time.Now), cfg
}

func TestLiveApp(t *testing.T) {
	a, cfg := liveApp(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	reg, err := a.Registration(ctx)
	if err != nil {
		t.Fatalf("registration: %v", err)
	}
	t.Logf("app %s owned by %s, %d permissions, events %v", reg.Slug, reg.Owner.Login, len(reg.Permissions), reg.Events)
	if diffs := CurrentSpec().Diff(reg); len(diffs) != 0 {
		t.Errorf("the registration differs from the spec:\n%q", diffs)
	}

	// The development app is private, and on its owner's account alone.
	if c := a.Check(ctx, CurrentSpec()); c.Public || c.PublicErr != nil || len(c.Installations) == 0 || len(c.Ignored) != 0 {
		t.Errorf("public %v (%v), %d installations, %d ignored", c.Public, c.PublicErr, len(c.Installations), len(c.Ignored))
	}
	// GitHub shows a public app to anyone.
	if public, err := a.public(ctx, Registration{ID: 29110, Slug: "dependabot", Owner: Account{Type: "Organization"}}, false); err != nil || !public {
		t.Errorf("a public app: %v, %v", public, err)
	}

	insts, err := a.Installations(ctx)
	if err != nil {
		t.Fatalf("installations: %v", err)
	}
	t.Logf("%d installations", len(insts))

	sandbox, ok, err := a.RepositoryInstallation(ctx, "pullcue", "sandbox")
	if err != nil || !ok {
		t.Fatalf("the sandbox's installation: %v, installed %v", err, ok)
	}
	found := false
	for _, inst := range insts {
		found = found || inst.ID == sandbox.ID
	}
	if !found {
		t.Errorf("installation %d covers the sandbox and is not in the list", sandbox.ID)
	}
	t.Logf("the sandbox is covered by installation %d on %s (%s)", sandbox.ID, sandbox.Account.Login, sandbox.Account.Type)

	if _, ok, err := a.RepositoryInstallation(ctx, "pullcue", "no-such-repository-here"); err != nil || ok {
		t.Errorf("an unknown repository: installed %v, %v", ok, err)
	}

	// The installation token works for a call made as the installation.
	if _, err := a.Client(sandbox.ID).call(ctx, "list_repositories", http.MethodGet, "/installation/repositories", nil, nil); err != nil {
		t.Errorf("a call as the installation: %v", err)
	}

	attempts, next, err := a.Deliveries(ctx, "")
	if err != nil {
		t.Fatalf("deliveries: %v", err)
	}
	if len(attempts) == 0 {
		t.Fatal("the delivery log is empty")
	}
	t.Logf("first page: %d attempts, newest %s %s %q, another page: %v",
		len(attempts), attempts[0].Event, attempts[0].Action, attempts[0].Status, next != "")
	if next != "" {
		more, _, err := a.Deliveries(ctx, next)
		if err != nil || len(more) == 0 {
			t.Errorf("second page: %d attempts, %v", len(more), err)
		}
	}
	d, err := a.DeliveryAttempt(ctx, attempts[0].ID)
	if err != nil {
		t.Fatalf("one delivery: %v", err)
	}
	if d.GUID != attempts[0].GUID || len(d.Payload) == 0 || d.Headers[http.CanonicalHeaderKey("X-GitHub-Event")] == "" {
		t.Errorf("delivery %d: guid %q, %d bytes of payload, %d headers", d.ID, d.GUID, len(d.Payload), len(d.Headers))
	}

	// A key GitHub does not know is refused as unauthorised.
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewApp(cfg.GitHub.AppID, other, cfg.GitHub.APIURL, cfg.GitHub.GraphQLURL, time.Now).Registration(ctx); !IsUnauthorized(err) {
		t.Errorf("a wrong key: %v", err)
	}
}

// TestLiveClient makes the calls as the sandbox's installation. The pull
// request checks need PULLCUE_LIVE_PR: the number of an open sandbox pull
// request into main that adds FAIL_REQUIRED and FAIL_OPTIONAL, whose checks
// have finished.
func TestLiveClient(t *testing.T) {
	a, _ := liveApp(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	inst, ok, err := a.RepositoryInstallation(ctx, "pullcue", "sandbox")
	if err != nil || !ok {
		t.Fatalf("the sandbox's installation: %v, installed %v", err, ok)
	}
	c := a.Client(inst.ID)

	repo, ok, err := c.Repository(ctx, "pullcue", "sandbox")
	if err != nil || !ok || repo.FullName != "pullcue/sandbox" || repo.Private || repo.Owner.Type != "Organization" || repo.ID == 0 {
		t.Errorf("the sandbox: %+v, ok %v, err %v", repo, ok, err)
	}
	if _, ok, err := c.Repository(ctx, "pullcue", "no-such-repository-here"); err != nil || ok {
		t.Errorf("an unknown repository: ok %v, err %v", ok, err)
	}

	// The same, by the repository's ID.
	byID, ok, err := a.RepositoryInstallationByID(ctx, repo.ID)
	if err != nil || !ok || byID.ID != inst.ID {
		t.Errorf("the sandbox's installation by ID: %+v, installed %v, %v", byID, ok, err)
	}
	if again, ok, err := c.RepositoryByID(ctx, repo.ID); err != nil || !ok || again != repo {
		t.Errorf("the sandbox by ID: %+v, ok %v, err %v", again, ok, err)
	}
	// Repository 1 is public and the app is not installed on it. The installation can
	// read it all the same.
	if other, ok, err := c.RepositoryByID(ctx, 1); err != nil || !ok || other.Private {
		t.Errorf("a public repository the app is not installed on: %+v, ok %v, err %v", other, ok, err)
	}
	if _, ok, err := a.RepositoryInstallationByID(ctx, 1); err != nil || ok {
		t.Errorf("a repository the app is not installed on: installed %v, %v", ok, err)
	}

	repos, err := c.Repositories(ctx)
	if err != nil {
		t.Fatalf("the installation's repositories: %v", err)
	}
	found := false
	for _, r := range repos {
		found = found || r.ID == repo.ID
	}
	if !found {
		t.Errorf("the sandbox is not among the installation's %d repositories", len(repos))
	}

	team, ok, err := c.Team(ctx, "pullcue", "testers")
	if err != nil || !ok || team.ID == 0 || team.Slug != "testers" || team.Org != "pullcue" || team.OrgID != repo.Owner.ID {
		t.Errorf("the testers team: %+v, ok %v, err %v", team, ok, err)
	}
	if byID, ok, err := c.TeamByID(ctx, team.OrgID, team.ID); err != nil || !ok || byID != team {
		t.Errorf("the testers team by ID: %+v, ok %v, err %v", byID, ok, err)
	}
	if _, ok, err := c.TeamByID(ctx, team.OrgID, 1); err != nil || ok {
		t.Errorf("an unknown team by ID: ok %v, err %v", ok, err)
	}
	if _, ok, err := c.Team(ctx, "pullcue", "no-such-team-here"); err != nil || ok {
		t.Errorf("an unknown team: ok %v, err %v", ok, err)
	}

	if member, _, err := c.Membership(ctx, "pullcue", "octocat"); !IsNotFound(err) || member {
		t.Errorf("octocat a member: %v, err %v", member, err)
	}
	if perm, _, err := c.Permission(ctx, "pullcue", "sandbox", "octocat"); err != nil || perm != PermissionRead {
		t.Errorf("octocat on the public sandbox: %q, err %v", perm, err)
	}
	// pullcue/pullcue is private, and octocat is no collaborator on it.
	if perm, _, err := c.Permission(ctx, "pullcue", "pullcue", "octocat"); err != nil || perm != PermissionNone {
		t.Errorf("octocat on a private repository: %q, err %v", perm, err)
	}
	if user, ok, err := c.User(ctx, "octocat"); err != nil || !ok || user.ID == 0 || user.Type != "User" {
		t.Errorf("octocat: %+v, ok %v, err %v", user, ok, err)
	}
	if _, ok, err := c.PullRequest(ctx, "pullcue", "sandbox", 999999, true); err != nil || ok {
		t.Errorf("an unknown pull request: ok %v, err %v", ok, err)
	}
	// pullcue/pullcue is private, where GitHub refuses a Commit object to an
	// app without Contents. Its PR 1 merged with one check, licenses.
	private, ok, err := c.PullRequest(ctx, "pullcue", "pullcue", 1, true)
	if err != nil || !ok || private.State != PRMerged || len(private.MergeSHA) != 40 || private.HeadSHA == "" || len(private.Checks) == 0 {
		t.Errorf("a merged pull request in a private repository: %+v, ok %v, err %v", private, ok, err)
	}

	number, _ := strconv.Atoi(os.Getenv("PULLCUE_LIVE_PR"))
	if number == 0 {
		t.Skip("PULLCUE_LIVE_PR is not set, so the pull request checks are skipped")
	}
	pr, ok, err := c.PullRequest(ctx, "pullcue", "sandbox", number, true)
	if err != nil || !ok {
		t.Fatalf("pull request %d: ok %v, err %v", number, ok, err)
	}
	t.Logf("pull request %d: %s, draft %v, author %s (%s %d), decision %q, %d review requests, teams %+v, reviews %+v, labels %v",
		pr.Number, pr.State, pr.Draft, pr.Author.Login, pr.Author.Type, pr.Author.ID, pr.ReviewDecision,
		pr.ReviewRequests, pr.RequestedTeams, pr.Reviews, pr.Labels)
	if pr.RepositoryID != repo.ID || pr.Repository != repo.FullName || pr.State != PROpen || pr.BaseBranch != "main" || pr.HeadSHA == "" {
		t.Errorf("pull request %d: %+v", number, pr)
	}
	checks := map[string]Check{}
	for _, ch := range pr.Checks {
		t.Logf("check %q: result %s, failed %v, required %v, %s", ch.Name, ch.Result, ch.Failed(), ch.Required, ch.URL)
		checks[ch.Name] = ch
	}
	if ch := checks["required"]; !ch.Failed() || !ch.Required {
		t.Errorf("the required check: %+v", ch)
	}
	if ch := checks["optional"]; !ch.Failed() || ch.Required {
		t.Errorf("the optional check: %+v", ch)
	}

	// The author is a member of the organisation, and can be looked up.
	if member, account, err := c.Membership(ctx, "pullcue", pr.Author.Login); err != nil || !member || account != pr.Author.ID {
		t.Errorf("the author %s a member: %v, account %d, err %v", pr.Author.Login, member, account, err)
	}
	if user, ok, err := c.User(ctx, pr.Author.Login); err != nil || !ok || user.ID != pr.Author.ID {
		t.Errorf("the author %s: %+v, ok %v, err %v", pr.Author.Login, user, ok, err)
	}

	without, ok, err := c.PullRequest(ctx, "pullcue", "sandbox", number, false)
	if err != nil || !ok || without.Checks != nil || without.HeadSHA != pr.HeadSHA {
		t.Errorf("without checks: ok %v, err %v, checks %v", ok, err, without.Checks)
	}
}

// TestLiveTeamMember asks, as the sandbox's installation, who is in the testers
// team: vibesquirrel is, and octocat is not. It only reads.
func TestLiveTeamMember(t *testing.T) {
	a, _ := liveApp(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	inst, ok, err := a.RepositoryInstallation(ctx, "pullcue", "sandbox")
	if err != nil || !ok {
		t.Fatalf("the sandbox's installation: %v, installed %v", err, ok)
	}
	c := a.Client(inst.ID)
	for _, tt := range []struct {
		slug, login string
		want        bool
	}{
		{"testers", "vibesquirrel", true},
		{"testers", "octocat", false},
		{"no-such-team-here", "vibesquirrel", false},
	} {
		if got, err := c.TeamMember(ctx, "pullcue", tt.slug, tt.login); err != nil || got != tt.want {
			t.Errorf("%s in pullcue/%s: member %v, err %v", tt.login, tt.slug, got, err)
		}
	}
}

// livePeople makes People's calls with an App's clients.
type livePeople struct{ *App }

func (l livePeople) UserByID(ctx context.Context, installation, id int64) (Account, bool, error) {
	return l.Client(installation).UserByID(ctx, id)
}

func (l livePeople) Permission(ctx context.Context, installation int64, owner, name, login string) (string, int64, error) {
	return l.Client(installation).Permission(ctx, owner, name, login)
}

func (l livePeople) Membership(ctx context.Context, installation int64, org, login string) (bool, int64, error) {
	return l.Client(installation).Membership(ctx, org, login)
}

func (l livePeople) TeamMember(ctx context.Context, installation int64, org, slug, login string) (bool, error) {
	return l.Client(installation).TeamMember(ctx, org, slug, login)
}

// TestLivePeople asks about vibesquirrel and octocat with their own logins, with
// one that belongs to the other, and with one that no account can have. The
// answers are the same each time. It only reads.
func TestLivePeople(t *testing.T) {
	a, _ := liveApp(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	inst, ok, err := a.RepositoryInstallation(ctx, "pullcue", "sandbox")
	if err != nil || !ok {
		t.Fatalf("the sandbox's installation: %v, installed %v", err, ok)
	}
	const squirrel, octocat = 365590094, 583231
	for _, tt := range []struct {
		id     int64
		login  string
		member bool
		now    string
	}{
		{squirrel, "vibesquirrel", true, ""},
		{squirrel, "octocat", true, "vibesquirrel"},
		{squirrel, "no--such--account", true, "vibesquirrel"},
		{octocat, "octocat", false, ""},
		{octocat, "vibesquirrel", false, "octocat"},
	} {
		var renamed string
		p := NewPeople(livePeople{a}, slog.New(slog.DiscardHandler), func(_ context.Context, _ int64, login string) { renamed = login })
		who := Account{ID: tt.id, Login: tt.login}
		if got, err := p.CanRead(ctx, inst.ID, "pullcue", "pullcue", who); err != nil || got != tt.member {
			t.Errorf("%d as %s reads pullcue/pullcue: %v, err %v", tt.id, tt.login, got, err)
		}
		if got, err := p.IsMember(ctx, inst.ID, "pullcue", who); err != nil || got != tt.member {
			t.Errorf("%d as %s in pullcue: %v, err %v", tt.id, tt.login, got, err)
		}
		if got, err := p.IsTeamMember(ctx, inst.ID, "pullcue", "testers", who); err != nil || got != tt.member {
			t.Errorf("%d as %s in pullcue/testers: %v, err %v", tt.id, tt.login, got, err)
		}
		if renamed != tt.now {
			t.Errorf("%d as %s: new login %q, want %q", tt.id, tt.login, renamed, tt.now)
		}
	}
}

// TestLiveMembers lists the members of the pullcue organisation as its
// installation. vibesquirrel conceals its membership. It also reads the
// organisation's name by its ID. It only reads.
func TestLiveMembers(t *testing.T) {
	a, _ := liveApp(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	inst, ok, err := a.RepositoryInstallation(ctx, "pullcue", "sandbox")
	if err != nil || !ok {
		t.Fatalf("the sandbox's installation: %v, installed %v", err, ok)
	}
	c := a.Client(inst.ID)
	members, err := c.Members(ctx, "pullcue")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		t.Logf("listed: %s (%s %d)", m.Login, m.Type, m.ID)
	}
	var public []Account
	if _, err := c.call(ctx, "list_public_members", http.MethodGet, "/orgs/pullcue/public_members", nil, &public); err != nil {
		t.Fatal(err)
	}
	for _, m := range public {
		t.Logf("public: %s (%s %d)", m.Login, m.Type, m.ID)
	}
	const squirrel = 365590094
	is := func(m Account) bool { return m.ID == squirrel }
	if slices.ContainsFunc(public, is) {
		t.Error("vibesquirrel's membership is public, so this says nothing of concealed members")
	}
	if !slices.ContainsFunc(members, is) {
		t.Error("the list leaves out vibesquirrel, whose membership is concealed")
	}
	if org, ok, err := c.UserByID(ctx, inst.Account.ID); err != nil || !ok || org.Login != "pullcue" || org.Type != "Organization" {
		t.Errorf("the organisation by its ID: %+v, ok %v, err %v", org, ok, err)
	}
}

// TestLiveUpdatedPullRequests lists the pull requests of pullcue/outage-test, a public
// repository made for simulated outages, as its installation. It also asks for a
// token for an installation that is not the app's. It changes nothing.
func TestLiveUpdatedPullRequests(t *testing.T) {
	a, _ := liveApp(t)
	limits := map[string]Limit{}
	a.ObserveLimit = func(l Limit) { limits[l.Resource] = l }
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	inst, ok, err := a.RepositoryInstallation(ctx, "pullcue", "outage-test")
	if err != nil || !ok {
		t.Fatalf("the repository's installation: %v, installed %v", err, ok)
	}
	c := a.Client(inst.ID)
	repo, ok, err := c.Repository(ctx, "pullcue", "outage-test")
	if err != nil || !ok {
		t.Fatalf("the repository: ok %v, err %v", ok, err)
	}
	all, ok, err := c.PullRequestsUpdatedSince(ctx, "pullcue", "outage-test", time.Time{})
	if err != nil || !ok || all.RepositoryID != repo.ID || len(all.PullRequests) < 2 {
		t.Fatalf("%d pull requests in repository %d, ok %v, err %v", len(all.PullRequests), all.RepositoryID, ok, err)
	}
	t.Logf("%d pull requests, the last updated %+v", len(all.PullRequests), all.PullRequests[0])
	for i, p := range all.PullRequests {
		if p.Number == 0 || p.UpdatedAt.IsZero() || (p.State == PROpen) != p.ClosedAt.IsZero() ||
			i > 0 && p.UpdatedAt.After(all.PullRequests[i-1].UpdatedAt) {
			t.Errorf("pull request %d in the list: %+v", i, p)
		}
	}
	since := all.PullRequests[len(all.PullRequests)/2].UpdatedAt
	some, _, err := c.PullRequestsUpdatedSince(ctx, "pullcue", "outage-test", since)
	if n := len(some.PullRequests); err != nil || n == 0 || n >= len(all.PullRequests) || some.PullRequests[n-1].UpdatedAt.Before(since) {
		t.Errorf("%d pull requests since %v, err %v", n, since, err)
	}
	if _, ok, err := c.PullRequestsUpdatedSince(ctx, "pullcue", "no-such-repository-here", since); err != nil || ok {
		t.Errorf("an unknown repository: ok %v, err %v", ok, err)
	}
	for _, resource := range []string{"core", "graphql"} {
		if l := limits[resource]; l.Total < 5000 || l.Remaining > l.Total {
			t.Errorf("the limit %s: %+v", resource, l)
		}
	}
	if _, _, err := a.Client(1).Repository(ctx, "pullcue", "outage-test"); !errors.Is(err, ErrInstallationGone) {
		t.Errorf("an installation that is not the app's: %v", err)
	}
}

// TestLiveSearchPullRequests searches the pullcue organisation, as its installation, and
// compares what it says of pullcue/outage-test with that repository's own list and with
// the read of one pull request. It changes nothing.
func TestLiveSearchPullRequests(t *testing.T) {
	a, _ := liveApp(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	inst, ok, err := a.RepositoryInstallation(ctx, "pullcue", "outage-test")
	if err != nil || !ok {
		t.Fatalf("the repository's installation: %v, installed %v", err, ok)
	}
	c := a.Client(inst.ID)
	list, ok, err := c.PullRequestsUpdatedSince(ctx, "pullcue", "outage-test", time.Time{})
	if err != nil || !ok || len(list.PullRequests) < 2 {
		t.Fatalf("the repository's list: %d pull requests, ok %v, err %v", len(list.PullRequests), ok, err)
	}
	// Half of the list, so that the search has to leave some out.
	since := list.PullRequests[len(list.PullRequests)/2].UpdatedAt
	found, err := c.SearchPullRequests(ctx, inst.Account.Login, since)
	if err != nil || found.LeftOut != 0 || found.Crowded != nil {
		t.Fatalf("the search: %d left out for %v, crowded %v, err %v", found.LeftOut, found.LeftOutErr, found.Crowded, err)
	}
	var got, want []UpdatedPullRequest
	failed := FoundPullRequest{}
	for _, p := range found.PullRequests {
		if p.RepositoryID == 0 || p.Owner != "pullcue" || p.Name == "" || p.Number == 0 || p.BaseBranch == "" || len(p.HeadSHA) != 40 ||
			(p.State == PROpen) != p.ClosedAt.IsZero() || (p.State == PRMerged) == p.MergedAt.IsZero() {
			t.Errorf("found %+v", p)
		}
		if p.RepositoryID == list.RepositoryID {
			got = append(got, UpdatedPullRequest{Number: p.Number, UpdatedAt: p.UpdatedAt, State: p.State, ClosedAt: p.ClosedAt})
			if p.FailedChecks > failed.FailedChecks {
				failed = p
			}
		}
	}
	for _, p := range list.PullRequests {
		if !p.UpdatedAt.Before(since) {
			want = append(want, p)
		}
	}
	byNumber := func(a, b UpdatedPullRequest) int { return a.Number - b.Number }
	slices.SortFunc(got, byNumber)
	slices.SortFunc(want, byNumber)
	if !slices.Equal(got, want) {
		t.Errorf("in the search\n%+v\nin the repository's list\n%+v", got, want)
	}
	t.Logf("%d pull requests since %v, %d of them in pullcue/outage-test", len(found.PullRequests), since, len(got))
	if failed.Number == 0 {
		t.Fatal("no pull request with a failed check")
	}
	pr, ok, err := c.PullRequest(ctx, failed.Owner, failed.Name, failed.Number, true)
	if err != nil || !ok || !pr.UpdatedAt.Equal(failed.UpdatedAt) || pr.HeadSHA != failed.HeadSHA || pr.BaseBranch != failed.BaseBranch || !pr.MergedAt.Equal(failed.MergedAt) {
		t.Errorf("read %+v, ok %v, err %v, found %+v", pr, ok, err, failed)
	}
	if n := len(slices.DeleteFunc(pr.Checks, func(c Check) bool { return !c.Failed() })); n != failed.FailedChecks {
		t.Errorf("pull request %d has %d failed checks, and %d in the search", failed.Number, n, failed.FailedChecks)
	}
}

// TestLiveFinishedRuns lists the workflow runs on the merge commit of a pull request of
// pullcue/outage-test, one of which failed. It changes nothing.
func TestLiveFinishedRuns(t *testing.T) {
	a, _ := liveApp(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	inst, ok, err := a.RepositoryInstallation(ctx, "pullcue", "outage-test")
	if err != nil || !ok {
		t.Fatalf("the repository's installation: %v, installed %v", err, ok)
	}
	c := a.Client(inst.ID)
	pr, ok, err := c.PullRequest(ctx, "pullcue", "outage-test", 4, false)
	if err != nil || !ok || pr.State != PRMerged || pr.MergeSHA != mergeCommitRun.HeadSHA || pr.BaseBranch != mergeCommitRun.HeadBranch {
		t.Fatalf("pull request 4: %+v, ok %v, err %v", pr, ok, err)
	}
	answer, ok, err := c.FinishedRuns(ctx, "pullcue", "outage-test", pr.MergeSHA, "")
	if err != nil || !ok || answer.NotModified || answer.ETag == "" {
		t.Fatalf("its runs: ok %v, err %v, not modified %v, ETag %q", ok, err, answer.NotModified, answer.ETag)
	}
	runs := answer.Runs
	for _, r := range runs {
		t.Logf("run %+v", r)
	}
	want := mergeCommitRun
	want.InstallationID = inst.ID
	if !slices.Contains(runs, want) {
		t.Errorf("runs %+v, want %+v among them", runs, want)
	}
	// Asked again, GitHub says that nothing has changed. With another token, which a new
	// App has, it was seen to send the runs again.
	again, ok, err := c.FinishedRuns(ctx, "pullcue", "outage-test", pr.MergeSHA, answer.ETag)
	if err != nil || !ok || !again.NotModified || len(again.Runs) != 0 || again.ETag != answer.ETag {
		t.Errorf("asked again: %+v, ok %v, err %v", again, ok, err)
	}
	other, ok, err := NewApp(a.id, a.key, a.api, a.graphQL, a.now).Client(inst.ID).FinishedRuns(ctx, "pullcue", "outage-test", pr.MergeSHA, answer.ETag)
	if err != nil || !ok || !other.NotModified && !slices.Equal(other.Runs, runs) {
		t.Errorf("asked again with another token: %+v, ok %v, err %v", other, ok, err)
	}
	t.Logf("not modified for another token: %v", other.NotModified)
	if runs, ok, err := c.FinishedRuns(ctx, "pullcue", "outage-test", "0000000000000000000000000000000000000000", ""); err != nil || !ok || len(runs.Runs) != 0 {
		t.Errorf("an unknown commit: %d runs, ok %v, err %v", len(runs.Runs), ok, err)
	}
	if _, ok, err := c.FinishedRuns(ctx, "pullcue", "no-such-repository-here", pr.MergeSHA, ""); err != nil || ok {
		t.Errorf("an unknown repository: ok %v, err %v", ok, err)
	}
}

// TestLiveCheck checks the development app: GitHub accepts it, its
// registration is as this release needs, and it is installed once, on two
// repositories.
func TestLiveCheck(t *testing.T) {
	a, _ := liveApp(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c := a.Check(ctx, CurrentSpec())
	if !c.Accepted() {
		t.Fatalf("not accepted: %v", c.Err)
	}
	t.Logf("app %s (%q) owned by %s", c.Registration.Slug, c.Registration.Name, c.Registration.Owner.Login)
	if len(c.Differences) != 0 {
		t.Errorf("differences %q", c.Differences)
	}
	if c.InstallationsErr != nil {
		t.Fatalf("installations: %v", c.InstallationsErr)
	}
	for _, inst := range c.Installations {
		t.Logf("installation %d on %s (%s), %s, suspended %v, %d repositories, err %v", inst.ID, inst.Account.Login,
			inst.Account.Type, inst.RepositorySelection, inst.Suspended(), inst.Repositories, inst.RepositoriesErr)
	}
	if len(c.Installations) != 1 {
		t.Fatalf("%d installations, want 1", len(c.Installations))
	}
	inst := c.Installations[0]
	if inst.Account.Login != "pullcue" || inst.RepositorySelection != "selected" || inst.Suspended() ||
		inst.Repositories != 2 || inst.RepositoriesErr != nil {
		t.Errorf("installation %+v", inst)
	}
}
