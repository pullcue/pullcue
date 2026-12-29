// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package rules

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/githubapp/githubtest"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

var (
	ctx     = context.Background()
	dev     = chat.User{Tenant: "T1", ID: "U1"}
	other   = chat.User{Tenant: "T1", ID: "U2"}
	nobody  = chat.User{Tenant: "T1", ID: "U3"}
	channel = chat.Channel{ID: "C1"}
	now     = time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
)

// fakeGitHub answers from maps keyed by lower-case names.
type fakeGitHub struct {
	*githubtest.Accounts
	mu sync.Mutex
	// installs gives the installation that covers a repository.
	installs map[string]int64
	repos    map[string]githubapp.Repository
	// perms is by "owner/name login". A pair not in it is not found.
	perms map[string]string
	teams map[string]githubapp.Team
	// members is by "org/slug login", and memberErr fails every team
	// membership check.
	members   map[string]bool
	memberErr error
	// outsiders are the logins that are not in the organisation acme.
	outsiders map[string]bool
	// memberChecks counts the team membership checks.
	memberChecks int
	// insts are the app's installations.
	insts []githubapp.Installation
	// err fails every call.
	err error
	// installErr fails the installation lookup of one repository.
	installErr map[string]error
	// onPermission is called on each permission check.
	onPermission func()
	calls        int
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{
		Accounts: githubtest.NewAccounts(map[string]int64{"octocat": 1, "hubot": 2, "monalisa": 3}),
		installs: map[string]int64{"acme/api": 7, "acme/web": 7, "acme/secret": 7, "solo/tool": 8},
		repos: map[string]githubapp.Repository{
			"acme/api":    {ID: 100, FullName: "acme/api", Owner: githubapp.Account{ID: 50, Login: "acme", Type: "Organization"}},
			"acme/web":    {ID: 101, FullName: "acme/web", Owner: githubapp.Account{ID: 50, Login: "acme", Type: "Organization"}},
			"acme/secret": {ID: 102, FullName: "acme/secret", Private: true, Owner: githubapp.Account{ID: 50, Login: "acme", Type: "Organization"}},
			"solo/tool":   {ID: 200, FullName: "solo/tool", Owner: githubapp.Account{Login: "solo", Type: "User"}},
		},
		perms: map[string]string{
			"acme/api octocat":    githubapp.PermissionWrite,
			"acme/web octocat":    githubapp.PermissionRead,
			"acme/secret octocat": githubapp.PermissionNone,
			"solo/tool octocat":   githubapp.PermissionAdmin,
			"acme/api hubot":      githubapp.PermissionRead,
			"acme/web hubot":      githubapp.PermissionRead,
		},
		teams: map[string]githubapp.Team{
			"acme/payments": {ID: 9, Slug: "payments", Org: "acme", OrgID: 50},
			"acme/hidden":   {ID: 11, Slug: "hidden", Org: "acme", OrgID: 50, Secret: true},
			"acme/covert":   {ID: 12, Slug: "covert", Org: "acme", OrgID: 50, Secret: true},
		},
		members: map[string]bool{"acme/hidden hubot": true},
		insts: []githubapp.Installation{
			{ID: 8, Account: githubapp.Account{Login: "solo", Type: "User"}},
			{ID: 7, Account: githubapp.Account{ID: 50, Login: "acme", Type: "Organization"}},
		},
	}
}

func (f *fakeGitHub) Installations(context.Context) ([]githubapp.Installation, error) {
	if err := f.call(); err != nil {
		return nil, err
	}
	return f.insts, nil
}

func (f *fakeGitHub) call() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.err
}

func notFound() error { return githubtest.NotFound() }

func (f *fakeGitHub) RepositoryInstallation(_ context.Context, owner, name string) (githubapp.Installation, bool, error) {
	if err := f.call(); err != nil {
		return githubapp.Installation{}, false, err
	}
	if err := f.installErr[strings.ToLower(owner+"/"+name)]; err != nil {
		return githubapp.Installation{}, false, err
	}
	id, ok := f.installs[strings.ToLower(owner+"/"+name)]
	return githubapp.Installation{ID: id}, ok, nil
}

// byID gives the name a repository is under now, by its ID.
func (f *fakeGitHub) byID(id int64) (string, bool) {
	for key, r := range f.repos {
		if r.ID == id {
			return key, true
		}
	}
	return "", false
}

func (f *fakeGitHub) RepositoryInstallationByID(ctx context.Context, id int64) (githubapp.Installation, bool, error) {
	key, ok := f.byID(id)
	if !ok {
		if err := f.call(); err != nil {
			return githubapp.Installation{}, false, err
		}
		return githubapp.Installation{}, false, nil
	}
	owner, name, _ := strings.Cut(key, "/")
	return f.RepositoryInstallation(ctx, owner, name)
}

func (f *fakeGitHub) RepositoryByID(ctx context.Context, inst, id int64) (githubapp.Repository, bool, error) {
	key, ok := f.byID(id)
	if !ok {
		if err := f.call(); err != nil {
			return githubapp.Repository{}, false, err
		}
		return githubapp.Repository{}, false, nil
	}
	owner, name, _ := strings.Cut(key, "/")
	return f.Repository(ctx, inst, owner, name)
}

func (f *fakeGitHub) Repository(_ context.Context, inst int64, owner, name string) (githubapp.Repository, bool, error) {
	if err := f.call(); err != nil {
		return githubapp.Repository{}, false, err
	}
	key := strings.ToLower(owner + "/" + name)
	if f.installs[key] != inst {
		return githubapp.Repository{}, false, nil
	}
	r, ok := f.repos[key]
	return r, ok, nil
}

func (f *fakeGitHub) Permission(_ context.Context, inst int64, owner, name, login string) (string, int64, error) {
	if err := f.call(); err != nil {
		return "", 0, err
	}
	if f.onPermission != nil {
		f.onPermission()
	}
	p, ok := f.perms[strings.ToLower(owner+"/"+name)+" "+login]
	if !ok {
		return "", 0, notFound()
	}
	id, err := f.ID(login)
	return p, id, err
}

// Membership has everyone as a member of acme, but whoever is in outsiders.
func (f *fakeGitHub) Membership(_ context.Context, _ int64, org, login string) (bool, int64, error) {
	if err := f.call(); err != nil {
		return false, 0, err
	}
	id, err := f.ID(login)
	if err != nil || org != "acme" || f.outsiders[login] {
		return false, 0, notFound()
	}
	return true, id, nil
}

func (f *fakeGitHub) Team(_ context.Context, inst int64, org, slug string) (githubapp.Team, bool, error) {
	if err := f.call(); err != nil {
		return githubapp.Team{}, false, err
	}
	t, ok := f.teams[strings.ToLower(org+"/"+slug)]
	return t, ok, nil
}

func (f *fakeGitHub) TeamByID(_ context.Context, _, org, id int64) (githubapp.Team, bool, error) {
	if err := f.call(); err != nil {
		return githubapp.Team{}, false, err
	}
	for _, t := range f.teams {
		if t.ID == id && t.OrgID == org {
			return t, true, nil
		}
	}
	return githubapp.Team{}, false, nil
}

func (f *fakeGitHub) TeamMember(_ context.Context, inst int64, org, slug, login string) (bool, error) {
	if err := f.call(); err != nil {
		return false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.memberChecks++
	if f.memberErr != nil {
		return false, f.memberErr
	}
	return f.members[strings.ToLower(org+"/"+slug)+" "+login], nil
}

type fixture struct {
	svc *Service
	st  store.Store
	db  *records.DB
	gh  *fakeGitHub
	dir *chattest.Fake
}

// newFixture links dev to octocat, and other to octocat's colleague hubot.
func newFixture(t *testing.T) fixture {
	t.Helper()
	st := store.NewMemory()
	db := records.New(st)
	for _, l := range []records.Link{
		{GitHubUserID: 1, GitHubLogin: "octocat", Chat: dev, Source: records.SourceSelf},
		{GitHubUserID: 2, GitHubLogin: "hubot", Chat: other, Source: records.SourceSelf},
	} {
		if _, _, err := db.PutLink(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	gh := newFakeGitHub()
	dir := &chattest.Fake{}
	svc := NewService(Deps{Records: db, GitHub: gh, Directory: dir, Sender: dir, Now: func() time.Time { return now }})
	return fixture{svc: svc, st: st, db: db, gh: gh, dir: dir}
}

func goodEdit() Edit {
	return Edit{
		Channel:       channel,
		Org:           "acme",
		Repositories:  "api, web",
		Team:          "payments",
		RequireLabels: "frontend",
		OnApproval:    records.ModeThread,
		OnReReview:    records.ModeMessage,
		OnMerge:       records.ModeThreadChannel,
		OnClose:       records.ModeEmoji,
	}
}

func refusal(t *testing.T, err error) *Refusal {
	t.Helper()
	ref, ok := errors.AsType[*Refusal](err)
	if !ok {
		t.Fatalf("error %v, want a refusal", err)
	}
	return ref
}

func fields(r *Refusal) []Field {
	return slices.Sorted(maps.Keys(r.Fields))
}

func (fx fixture) ruleNumbers(t *testing.T) []int {
	t.Helper()
	rs, err := fx.db.Rules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, r := range rs {
		out = append(out, r.Number)
	}
	return out
}

func TestAdd(t *testing.T) {
	fx := newFixture(t)
	e := goodEdit()
	e.Repositories = " Acme/API ,acme/web, "
	e.RequireLabels = "frontend, Frontend, ,urgent"
	e.ExcludeLabels = "wip"
	e.Card = records.CardSmall
	r, err := fx.svc.Add(ctx, dev, e)
	if err != nil {
		t.Fatal(err)
	}
	want := records.Rule{
		Number:        1,
		Repositories:  []records.RuleRepository{{ID: 100, Name: "acme/api"}, {ID: 101, Name: "acme/web"}},
		Team:          &records.RuleTeam{ID: 9, Name: "acme/payments"},
		RequireLabels: []string{"frontend", "urgent"},
		ExcludeLabels: []string{"wip"},
		Card:          records.CardSmall,
		OnApproval:    records.ModeThread,
		OnReReview:    records.ModeMessage,
		OnMerge:       records.ModeThreadChannel,
		OnClose:       records.ModeEmoji,
		Channel:       channel,
		SavedBy:       dev,
		SavedAt:       now,
		Version:       r.Version,
	}
	if !reflect.DeepEqual(r, want) {
		t.Errorf("added\n%+v\nwant\n%+v", r, want)
	}
	stored, _, _ := fx.db.Rule(ctx, 1)
	if !reflect.DeepEqual(stored, want) {
		t.Errorf("stored\n%+v\nwant\n%+v", stored, want)
	}
}

func TestAddWithNoTeamOrModes(t *testing.T) {
	fx := newFixture(t)
	r, err := fx.svc.Add(ctx, dev, Edit{Channel: channel, Org: "solo", Repositories: "solo/tool"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Card != records.CardMedium || r.Team != nil || r.OnApproval != records.ModeNone || r.OnReReview != records.ModeNone || r.OnMerge != records.ModeNone || r.OnClose != records.ModeNone {
		t.Errorf("added %+v", r)
	}
}

func TestAddRefusals(t *testing.T) {
	cannotFind := func(name string) string {
		return "PullCue cannot find " + name + ". Check the name, that PullCue is installed on it, and that you can read it on GitHub."
	}
	tests := []struct {
		name  string
		edit  func(*Edit)
		setup func(fixture)
		field Field
		msg   string
	}{
		{"no organisation", func(e *Edit) { e.Org = " " }, nil,
			FieldOrg, "Choose the organisation that owns the repositories."},
		{"an organisation with a slash", func(e *Edit) { e.Org = "acme/api" }, nil,
			FieldOrg, "Choose the organisation that owns the repositories."},
		{"no repositories", func(e *Edit) { e.Repositories = " , " }, nil,
			FieldRepositories, "Name at least one repository."},
		{"the organisation written too", func(e *Edit) { e.Repositories = "ACME/api, web"; e.Team = "Acme/payments" }, nil,
			"", ""},
		{"a repository with two slashes", func(e *Edit) { e.Repositories = "acme/api/x" }, nil,
			FieldRepositories, `"acme/api/x" is not a repository name.`},
		{"repositories separated by a space", func(e *Edit) { e.Repositories = "api web" }, nil,
			FieldRepositories, `"api web" is not a repository name.`},
		{"a repository twice", func(e *Edit) { e.Repositories = "api, ACME/api" }, nil,
			FieldRepositories, "api is named twice."},
		{"an unknown repository", func(e *Edit) { e.Repositories = "api, nope" }, nil,
			FieldRepositories, cannotFind("acme/nope")},
		{"a repository the user cannot read", func(e *Edit) { e.Repositories = "secret" }, nil,
			FieldRepositories, cannotFind("acme/secret")},
		{"two repositories", func(e *Edit) { e.Repositories = "secret, api, lib" }, nil,
			FieldRepositories, "PullCue cannot find acme/secret or acme/lib. Check the name, that PullCue is installed on it, and that you can read it on GitHub."},
		{"a repository in another organisation", func(e *Edit) { e.Repositories = "api, solo/tool"; e.Team = "" }, nil,
			FieldRepositories, "solo/tool is not in acme. A notification can only name one organisation's repositories and team. Add another notification for solo."},
		{"a team in another organisation", func(e *Edit) { e.Team = "other/payments" }, nil,
			FieldTeam, "other/payments is not in acme. A notification can only name one organisation's repositories and team. Add another notification for other."},
		{"a team with two slashes", func(e *Edit) { e.Team = "acme/pay/ments" }, nil,
			FieldTeam, `"acme/pay/ments" is not a team name.`},
		{"a team for a personal account", func(e *Edit) { e.Org = "solo"; e.Repositories = "tool"; e.Team = "x" }, nil,
			FieldTeam, "solo/tool belongs to a personal account, which has no teams. Leave the team empty."},
		{"an unknown team", func(e *Edit) { e.Team = "nope" }, nil,
			FieldTeam, "PullCue cannot find the team acme/nope."},
		{"a label in both lists", func(e *Edit) { e.RequireLabels = "frontend, wip"; e.ExcludeLabels = "WIP, Frontend" }, nil,
			FieldExcludeLabels, "A label cannot be both required and skipped: WIP and Frontend."},
		{"an unknown card style", func(e *Edit) { e.Card = "Huge" }, nil,
			FieldCard, "Choose one of large, medium, medium_flat or small."},
		{"a ping of a person and a group", func(e *Edit) { e.Ping = records.Ping{User: dev, Group: chat.Group{ID: "S7"}} }, nil,
			FieldPingGroup, "Choose a person or a user group, not both."},
		{"a ping of a group that has no ID", func(e *Edit) { e.Ping.Group.ID = "S7> <!channel" }, nil,
			FieldPingGroup, "Choose a user group from the list."},
		{"an unknown re-review mode", func(e *Edit) { e.OnReReview = "shout" }, nil,
			FieldOnReReview, "Choose one of none, message, thread, thread_channel or emoji."},
		{"an unknown approval mode", func(e *Edit) { e.OnApproval = "shout" }, nil,
			FieldOnApproval, "Choose one of none, message, thread, thread_channel or emoji."},
		{"an unknown merge mode", func(e *Edit) { e.OnMerge = "Thread" }, nil,
			FieldOnMerge, "Choose one of none, message, thread, thread_channel or emoji."},
		{"an unknown close mode", func(e *Edit) { e.OnClose = "x" }, nil,
			FieldOnClose, "Choose one of none, message, thread, thread_channel or emoji."},
		{"a channel the bot cannot post in", nil, func(fx fixture) { fx.dir.NoPost = map[chat.Channel]bool{channel: true} },
			FieldNone, "PullCue is not in this channel, so it cannot post here. Invite PullCue to the channel, then save again."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			if tt.setup != nil {
				tt.setup(fx)
			}
			e := goodEdit()
			if tt.edit != nil {
				tt.edit(&e)
			}
			_, err := fx.svc.Add(ctx, dev, e)
			if tt.field == "" && tt.msg == "" {
				// The organisation may be written before a name too.
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			ref := refusal(t, err)
			if ref.Reason != ReasonCheck {
				t.Errorf("reason %q", ref.Reason)
			}
			if got := fields(ref); !slices.Equal(got, []Field{tt.field}) {
				t.Errorf("fields %q, want %q", got, tt.field)
			}
			if got := ref.Fields[tt.field]; got != tt.msg {
				t.Errorf("message\n%s\nwant\n%s", got, tt.msg)
			}
			if n := fx.ruleNumbers(t); len(n) != 0 {
				t.Errorf("rules %v were saved", n)
			}
		})
	}
}

func TestAddReportsEveryFieldAtOnce(t *testing.T) {
	fx := newFixture(t)
	e := goodEdit()
	e.Team = "acme/nope"
	e.ExcludeLabels = "frontend"
	e.OnClose = "x"
	ref := refusal(t, func() error { _, err := fx.svc.Add(ctx, dev, e); return err }())
	want := []Field{FieldExcludeLabels, FieldOnClose, FieldTeam}
	if got := fields(ref); !slices.Equal(got, want) {
		t.Errorf("fields %q, want %q", got, want)
	}
}

// The three reasons a repository cannot be used give the same message, so a
// refusal does not tell whether a private repository exists.
func TestOneMessageForMissingUninstalledAndUnreadable(t *testing.T) {
	fx := newFixture(t)
	fx.gh.installs["acme/gone"] = 7 // installed, but GitHub no longer finds it
	var msgs []string
	for _, repo := range []string{"acme/nope", "acme/lib", "acme/secret", "acme/gone"} {
		_, err := fx.svc.Add(ctx, dev, Edit{Channel: channel, Org: "acme", Repositories: repo})
		msgs = append(msgs, strings.ReplaceAll(refusal(t, err).Fields[FieldRepositories], repo, "<repo>"))
	}
	for _, m := range msgs[1:] {
		if m != msgs[0] {
			t.Errorf("messages differ:\n%s", strings.Join(msgs, "\n"))
		}
	}
}

func TestTwoAccountsEachReadingOneRepository(t *testing.T) {
	fx := newFixture(t)
	if _, _, err := fx.db.PutLink(ctx, records.Link{GitHubUserID: 3, GitHubLogin: "monalisa", Chat: dev, Source: records.SourceSelf}); err != nil {
		t.Fatal(err)
	}
	// octocat cannot read acme/secret. monalisa can read it, and not acme/api.
	fx.gh.perms["acme/secret monalisa"] = githubapp.PermissionRead
	r, err := fx.svc.Add(ctx, dev, Edit{Channel: channel, Org: "acme", Repositories: "acme/api, acme/secret"})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Repositories) != 2 {
		t.Errorf("repositories %+v", r.Repositories)
	}
}

func TestUnlinkedUserCanListAndNotEdit(t *testing.T) {
	fx := newFixture(t)
	added, err := fx.svc.Add(ctx, dev, goodEdit())
	if err != nil {
		t.Fatal(err)
	}
	list, err := fx.svc.List(ctx, channel)
	if err != nil || len(list) != 1 {
		t.Fatalf("list %+v, err %v", list, err)
	}
	calls := fx.gh.calls

	_, err = fx.svc.Add(ctx, nobody, goodEdit())
	if ref := refusal(t, err); ref.Reason != ReasonNotLinked || ref.Fields[FieldNone] == "" {
		t.Errorf("add: %+v", ref)
	}
	_, err = fx.svc.Change(ctx, nobody, EditOf(added))
	if ref := refusal(t, err); ref.Reason != ReasonNotLinked {
		t.Errorf("change: %+v", ref)
	}
	if ref := refusal(t, fx.svc.Delete(ctx, nobody, added.Number, added.Version)); ref.Reason != ReasonNotLinked {
		t.Errorf("delete: %+v", ref)
	}
	if fx.gh.calls != calls {
		t.Error("GitHub was asked about an unlinked user")
	}
	if n := fx.ruleNumbers(t); !slices.Equal(n, []int{1}) {
		t.Errorf("rules %v", n)
	}
	stored, _, _ := fx.db.Rule(ctx, 1)
	if stored.Version != added.Version {
		t.Error("the rule changed")
	}
}

func TestList(t *testing.T) {
	fx := newFixture(t)
	elsewhere := goodEdit()
	elsewhere.Channel = chat.Channel{ID: "C2"}
	for _, e := range []Edit{goodEdit(), elsewhere, goodEdit()} {
		if _, err := fx.svc.Add(ctx, dev, e); err != nil {
			t.Fatal(err)
		}
	}
	list, err := fx.svc.List(ctx, channel)
	if err != nil {
		t.Fatal(err)
	}
	var got []int
	for _, r := range list {
		got = append(got, r.Number)
	}
	if !slices.Equal(got, []int{1, 3}) {
		t.Errorf("C1's rules %v, want 1 and 3", got)
	}
	if list, _ := fx.svc.List(ctx, chat.Channel{ID: "C9"}); len(list) != 0 {
		t.Errorf("C9's rules %+v", list)
	}
}

func TestChange(t *testing.T) {
	fx := newFixture(t)
	added, err := fx.svc.Add(ctx, dev, goodEdit())
	if err != nil {
		t.Fatal(err)
	}
	e := EditOf(added)
	e.Channel = chat.Channel{ID: "C2"} // a change keeps the rule's channel
	e.Repositories = "acme/web"
	e.Team = ""
	e.OnClose = records.ModeNone
	changed, err := fx.svc.Change(ctx, other, e)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Number != 1 || changed.Channel != channel || changed.Team != nil || changed.SavedBy != other ||
		changed.OnClose != records.ModeNone || changed.OnMerge != records.ModeThreadChannel ||
		!reflect.DeepEqual(changed.Repositories, []records.RuleRepository{{ID: 101, Name: "acme/web"}}) {
		t.Errorf("changed %+v", changed)
	}
	stored, _, _ := fx.db.Rule(ctx, 1)
	if !reflect.DeepEqual(stored, changed) {
		t.Errorf("stored %+v", stored)
	}
	if n := fx.ruleNumbers(t); !slices.Equal(n, []int{1}) {
		t.Errorf("rules %v", n)
	}
}

func TestOrganizations(t *testing.T) {
	fx := newFixture(t)
	// Sorted without regard to case, each once, and none without a login.
	fx.gh.insts = append(fx.gh.insts,
		githubapp.Installation{ID: 9, Account: githubapp.Account{Login: "Beta", Type: "Organization"}},
		githubapp.Installation{ID: 10, Account: githubapp.Account{Login: "ACME", Type: "Organization"}},
		githubapp.Installation{ID: 11},
	)
	orgs, err := fx.svc.Organizations(ctx)
	if want := []string{"acme", "Beta", "solo"}; err != nil || !slices.Equal(orgs, want) {
		t.Errorf("organisations %q, err %v, want %q", orgs, err, want)
	}
	fx.gh.err = errors.New("boom")
	if _, err := fx.svc.Organizations(ctx); err == nil {
		t.Error("a failure was not returned")
	}
}

// EditOf writes names outside the rule's organisation in full, as a rule
// saved before rules named one organisation may hold.
func TestEditOfTwoOrganizations(t *testing.T) {
	r := records.Rule{
		Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}, {ID: 200, Name: "solo/tool"}},
		Team:         &records.RuleTeam{ID: 9, Name: "other/payments"},
	}
	if e := EditOf(r); e.Org != "acme" || e.Repositories != "api, solo/tool" || e.Team != "other/payments" {
		t.Errorf("EditOf gave %+v", e)
	}
}

func TestEditOf(t *testing.T) {
	fx := newFixture(t)
	e := goodEdit()
	e.Repositories = "acme/api,acme/web"
	e.RequireLabels = "frontend,urgent"
	e.ExcludeLabels = "wip"
	e.Card = records.CardLarge
	e.Ping.Group.ID = "S0Group7"
	added, err := fx.svc.Add(ctx, dev, e)
	if err != nil {
		t.Fatal(err)
	}
	got := EditOf(added)
	want := Edit{
		Channel: channel, Number: 1, Version: added.Version,
		Org: "acme", Repositories: "api, web", Team: "payments", RequireLabels: "frontend, urgent", ExcludeLabels: "wip",
		Card: records.CardLarge, Ping: records.Ping{Group: chat.Group{ID: "S0Group7"}},
		OnApproval: records.ModeThread, OnReReview: records.ModeMessage, OnMerge: records.ModeThreadChannel, OnClose: records.ModeEmoji,
	}
	if got != want {
		t.Errorf("EditOf\n%+v\nwant\n%+v", got, want)
	}
}

func TestChangeThatDropsARepositoryTheUserCannotRead(t *testing.T) {
	fx := newFixture(t)
	fx.gh.perms["acme/secret hubot"] = githubapp.PermissionRead
	added, err := fx.svc.Add(ctx, other, Edit{Channel: channel, Org: "acme", Repositories: "acme/api, acme/secret"})
	if err != nil {
		t.Fatal(err)
	}
	// octocat can read acme/api, and not acme/secret, which the rule names now.
	e := EditOf(added)
	e.Repositories = "acme/api"
	_, err = fx.svc.Change(ctx, dev, e)
	ref := refusal(t, err)
	want := "You cannot change this notification, because PullCue cannot find acme/secret, which it names now, or you cannot read it on GitHub."
	if ref.Reason != ReasonCheck || ref.Fields[FieldRepositories] != want || len(ref.Fields) != 1 {
		t.Errorf("refusal %+v", ref)
	}
	stored, _, _ := fx.db.Rule(ctx, 1)
	if stored.Version != added.Version {
		t.Error("the rule changed")
	}
}

func TestChangeOfARepositoryWhoseNameNowFindsAnother(t *testing.T) {
	fx := newFixture(t)
	added, err := fx.svc.Add(ctx, dev, Edit{Channel: channel, Org: "acme", Repositories: "acme/api, acme/web"})
	if err != nil {
		t.Fatal(err)
	}
	// acme/web was renamed to one octocat cannot read, and a new repository
	// that octocat can read took its name.
	rename(fx.gh, "acme/web", "acme/web-old")
	delete(fx.gh.perms, "acme/web-old octocat")
	fx.gh.installs["acme/web"] = 7
	fx.gh.repos["acme/web"] = githubapp.Repository{ID: 999, FullName: "acme/web", Owner: githubapp.Account{ID: 50, Login: "acme", Type: "Organization"}}
	fx.gh.perms["acme/web octocat"] = githubapp.PermissionRead
	e := EditOf(added)
	e.Repositories = "acme/api"
	if _, err := fx.svc.Change(ctx, dev, e); refusal(t, err).Fields[FieldRepositories] == "" {
		t.Errorf("refusal %v", err)
	}
}

// A repository the rule names, written as it was saved, is the same
// repository after a rename, and the rule takes its new name.
func TestChangeKeepingARenamedRepository(t *testing.T) {
	fx := newFixture(t)
	added, err := fx.svc.Add(ctx, dev, Edit{Channel: channel, Org: "acme", Repositories: "acme/api, acme/web"})
	if err != nil {
		t.Fatal(err)
	}
	rename(fx.gh, "acme/web", "acme/site")
	e := EditOf(added)
	e.ExcludeLabels = "wip"
	changed, err := fx.svc.Change(ctx, dev, e)
	if err != nil {
		t.Fatal(err)
	}
	want := []records.RuleRepository{{ID: 100, Name: "acme/api"}, {ID: 101, Name: "acme/site"}}
	if !reflect.DeepEqual(changed.Repositories, want) {
		t.Errorf("repositories %+v, want %+v", changed.Repositories, want)
	}
}

func TestChangeOnAStaleVersion(t *testing.T) {
	fx := newFixture(t)
	added, err := fx.svc.Add(ctx, dev, goodEdit())
	if err != nil {
		t.Fatal(err)
	}
	first := EditOf(added)
	first.ExcludeLabels = "wip"
	if _, err := fx.svc.Change(ctx, dev, first); err != nil {
		t.Fatal(err)
	}
	second := EditOf(added) // read before the first change
	second.ExcludeLabels = "draft"
	_, err = fx.svc.Change(ctx, other, second)
	if ref := refusal(t, err); ref.Reason != ReasonChanged || ref.Fields[FieldNone] == "" {
		t.Errorf("refusal %+v", ref)
	}
	stored, _, _ := fx.db.Rule(ctx, 1)
	if !slices.Equal(stored.ExcludeLabels, []string{"wip"}) {
		t.Errorf("stored %+v", stored)
	}

	noVersion := EditOf(stored)
	noVersion.Version = ""
	if _, err := fx.svc.Change(ctx, dev, noVersion); refusal(t, err).Reason != ReasonChanged {
		t.Errorf("no version: %v", err)
	}
}

func TestChangeOfADeletedRule(t *testing.T) {
	fx := newFixture(t)
	added, err := fx.svc.Add(ctx, dev, goodEdit())
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.svc.Delete(ctx, dev, added.Number, added.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.svc.Change(ctx, dev, EditOf(added)); refusal(t, err).Reason != ReasonChanged {
		t.Errorf("change: %v", err)
	}
	if n := fx.ruleNumbers(t); len(n) != 0 {
		t.Errorf("rules %v", n)
	}
}

// A rule changed by someone else while the checks run is not overwritten.
func TestChangeRacingAnotherChange(t *testing.T) {
	fx := newFixture(t)
	added, err := fx.svc.Add(ctx, dev, goodEdit())
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	fx.gh.onPermission = func() {
		once.Do(func() {
			r := added
			r.ExcludeLabels = []string{"theirs"}
			if _, err := fx.db.PutRule(ctx, r); err != nil {
				t.Error(err)
			}
		})
	}
	e := EditOf(added)
	e.ExcludeLabels = "mine"
	if _, err := fx.svc.Change(ctx, dev, e); refusal(t, err).Reason != ReasonChanged {
		t.Errorf("change: %v", err)
	}
	stored, _, _ := fx.db.Rule(ctx, 1)
	if !slices.Equal(stored.ExcludeLabels, []string{"theirs"}) {
		t.Errorf("stored %+v", stored)
	}
}

func TestTwoAddsAtOnce(t *testing.T) {
	fx := newFixture(t)
	const n = 10
	got := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			e := goodEdit()
			e.Channel = chat.Channel{ID: fmt.Sprint("C", i)} // One channel does not take ten.
			r, err := fx.svc.Add(ctx, dev, e)
			if err != nil {
				t.Error(err)
			}
			got[i] = r.Number
		})
	}
	wg.Wait()
	slices.Sort(got)
	if !slices.Equal(got, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) {
		t.Errorf("numbers %v", got)
	}
}

func TestDelete(t *testing.T) {
	fx := newFixture(t)
	fx.gh.perms["acme/secret hubot"] = githubapp.PermissionRead
	secret, err := fx.svc.Add(ctx, other, Edit{Channel: channel, Org: "acme", Repositories: "acme/secret"})
	if err != nil {
		t.Fatal(err)
	}
	open, err := fx.svc.Add(ctx, other, Edit{Channel: channel, Org: "acme", Repositories: "acme/api"})
	if err != nil {
		t.Fatal(err)
	}

	// octocat cannot read acme/secret.
	ref := refusal(t, fx.svc.Delete(ctx, dev, secret.Number, secret.Version))
	want := "You cannot delete this notification, because PullCue cannot find acme/secret, which it names, or you cannot read it on GitHub."
	if ref.Reason != ReasonCheck || ref.Fields[FieldNone] != want {
		t.Errorf("refusal %+v", ref)
	}
	if err := fx.svc.Delete(ctx, dev, open.Number, open.Version); err != nil {
		t.Fatal(err)
	}
	if n := fx.ruleNumbers(t); !slices.Equal(n, []int{secret.Number}) {
		t.Errorf("rules %v", n)
	}
	if err := fx.svc.Delete(ctx, dev, open.Number, open.Version); err != nil {
		t.Errorf("deleting a deleted rule: %v", err)
	}
}

// In a channel PullCue is not in, a change is refused like an add, and a
// delete is allowed, as from a list opened before PullCue was removed.
func TestChangeAndDeleteWhereThePlatformCannotPost(t *testing.T) {
	fx := newFixture(t)
	added, err := fx.svc.Add(ctx, dev, goodEdit())
	if err != nil {
		t.Fatal(err)
	}
	fx.dir.NoPost = map[chat.Channel]bool{channel: true}
	e := EditOf(added)
	e.OnClose = records.ModeNone
	_, err = fx.svc.Change(ctx, dev, e)
	if ref := refusal(t, err); ref.Reason != ReasonCheck || !slices.Equal(fields(ref), []Field{FieldNone}) || ref.Fields[FieldNone] != msgNoPost {
		t.Errorf("refusal %+v", ref)
	}
	if stored, _, _ := fx.db.Rule(ctx, added.Number); stored.Version != added.Version {
		t.Error("the change was saved")
	}
	if err := fx.svc.Delete(ctx, dev, added.Number, added.Version); err != nil {
		t.Fatal(err)
	}
	if n := fx.ruleNumbers(t); len(n) != 0 {
		t.Errorf("rules %v", n)
	}
}

// When the platform cannot say whether PullCue is in the channel, the rule
// is saved as before the check existed, and the failure is logged with the
// platform's error, which names any missing scope.
func TestAPlatformThatCannotTellDoesNotStopASave(t *testing.T) {
	fx := newFixture(t)
	var buf strings.Builder
	svc := NewService(Deps{Records: fx.db, GitHub: fx.gh, Directory: fx.dir, Now: func() time.Time { return now },
		Log: slog.New(slog.NewTextHandler(&buf, nil))})
	fx.dir.CanPostErr = errors.New("slack conversations.info: missing_scope: add channels:read and groups:read")
	if _, err := svc.Add(ctx, dev, goodEdit()); err != nil {
		t.Fatal(err)
	}
	if !svc.CanPost(ctx, channel) {
		t.Error("CanPost answered no")
	}
	log := buf.String()
	if strings.Count(log, "level=WARN") != 2 || !strings.Contains(log, "channels:read and groups:read") || !strings.Contains(log, "channel=C1") {
		t.Errorf("log %s", log)
	}
}

// deadlineDirectory records the deadline CanPost's context has.
type deadlineDirectory struct {
	chattest.Fake
	deadline time.Time
}

func (d *deadlineDirectory) CanPost(ctx context.Context, _ chat.Channel) (bool, error) {
	d.deadline, _ = ctx.Deadline()
	return true, nil
}

func TestTheChannelCheckHasALimit(t *testing.T) {
	fx := newFixture(t)
	dir := &deadlineDirectory{}
	svc := NewService(Deps{Records: fx.db, GitHub: fx.gh, Directory: dir, Now: func() time.Time { return now }})
	start := time.Now()
	if !svc.CanPost(ctx, channel) {
		t.Error("CanPost answered no")
	}
	end := time.Now()
	if dir.deadline.Before(start.Add(postCheckLimit)) || dir.deadline.After(end.Add(postCheckLimit)) {
		t.Errorf("deadline %v after the start, want %v", dir.deadline.Sub(start), postCheckLimit)
	}
}

func TestRunningOutOfTime(t *testing.T) {
	fx := newFixture(t)
	fx.gh.err = context.DeadlineExceeded
	_, err := fx.svc.Add(ctx, dev, goodEdit())
	ref := refusal(t, err)
	if ref.Reason != ReasonTooSlow || ref.Fields[FieldNone] != msgTooSlow || len(ref.Fields) != 1 {
		t.Errorf("refusal %+v", ref)
	}
	if n := fx.ruleNumbers(t); len(n) != 0 {
		t.Errorf("rules %v", n)
	}
}

// deadlineGitHub records the deadline of the context each call gets.
type deadlineGitHub struct {
	*fakeGitHub
	mu        sync.Mutex
	deadlines []time.Time
}

func (d *deadlineGitHub) RepositoryInstallation(ctx context.Context, owner, name string) (githubapp.Installation, bool, error) {
	dl, ok := ctx.Deadline()
	if ok {
		d.mu.Lock()
		d.deadlines = append(d.deadlines, dl)
		d.mu.Unlock()
	}
	return d.fakeGitHub.RepositoryInstallation(ctx, owner, name)
}

func TestTheChecksHaveALimit(t *testing.T) {
	fx := newFixture(t)
	gh := &deadlineGitHub{fakeGitHub: fx.gh}
	svc := NewService(Deps{Records: fx.db, GitHub: gh, Directory: fx.dir, Now: func() time.Time { return now }})
	start := time.Now()
	if _, err := svc.Add(ctx, dev, goodEdit()); err != nil {
		t.Fatal(err)
	}
	end := time.Now()
	if len(gh.deadlines) != 2 {
		t.Fatalf("%d calls had a deadline, want 2", len(gh.deadlines))
	}
	for _, dl := range gh.deadlines {
		if dl.Before(start.Add(CheckLimit)) || dl.After(end.Add(CheckLimit)) {
			t.Errorf("deadline %v after the start, want %v", dl.Sub(start), CheckLimit)
		}
	}
}

// slowGitHub takes a time to answer each call, or never answers one with wait 0,
// as a call whose context ends does.
type slowGitHub struct {
	*fakeGitHub
	wait time.Duration
	// before is called when the first call starts.
	before func()
	once   sync.Once
}

func (g *slowGitHub) pause(ctx context.Context) error {
	g.once.Do(func() {
		if g.before != nil {
			g.before()
		}
	})
	if g.wait == 0 {
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case <-time.After(g.wait):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *slowGitHub) RepositoryInstallation(ctx context.Context, owner, name string) (githubapp.Installation, bool, error) {
	if err := g.pause(ctx); err != nil {
		return githubapp.Installation{}, false, err
	}
	return g.fakeGitHub.RepositoryInstallation(ctx, owner, name)
}

func (g *slowGitHub) RepositoryInstallationByID(ctx context.Context, id int64) (githubapp.Installation, bool, error) {
	if err := g.pause(ctx); err != nil {
		return githubapp.Installation{}, false, err
	}
	return g.fakeGitHub.RepositoryInstallationByID(ctx, id)
}

func (g *slowGitHub) Repository(ctx context.Context, inst int64, owner, name string) (githubapp.Repository, bool, error) {
	if err := g.pause(ctx); err != nil {
		return githubapp.Repository{}, false, err
	}
	return g.fakeGitHub.Repository(ctx, inst, owner, name)
}

func (g *slowGitHub) RepositoryByID(ctx context.Context, inst, id int64) (githubapp.Repository, bool, error) {
	if err := g.pause(ctx); err != nil {
		return githubapp.Repository{}, false, err
	}
	return g.fakeGitHub.RepositoryByID(ctx, inst, id)
}

func (g *slowGitHub) Permission(ctx context.Context, inst int64, owner, name, login string) (string, int64, error) {
	if err := g.pause(ctx); err != nil {
		return "", 0, err
	}
	return g.fakeGitHub.Permission(ctx, inst, owner, name, login)
}

func (g *slowGitHub) Team(ctx context.Context, inst int64, org, slug string) (githubapp.Team, bool, error) {
	if err := g.pause(ctx); err != nil {
		return githubapp.Team{}, false, err
	}
	return g.fakeGitHub.Team(ctx, inst, org, slug)
}

func (g *slowGitHub) TeamByID(ctx context.Context, inst, org, id int64) (githubapp.Team, bool, error) {
	if err := g.pause(ctx); err != nil {
		return githubapp.Team{}, false, err
	}
	return g.fakeGitHub.TeamByID(ctx, inst, org, id)
}

func (g *slowGitHub) Installations(ctx context.Context) ([]githubapp.Installation, error) {
	if err := g.pause(ctx); err != nil {
		return nil, err
	}
	return g.fakeGitHub.Installations(ctx)
}

// With every call to GitHub taking 5 seconds, a rule is added, changed and
// deleted, and the organisations are listed. The rule has a team, which makes
// four calls in a row.
func TestASlowGitHub(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := newFixture(t)
		svc := NewService(Deps{Records: fx.db, GitHub: &slowGitHub{fakeGitHub: fx.gh, wait: 5 * time.Second}, Directory: fx.dir, Now: time.Now})
		added, err := svc.Add(ctx, dev, goodEdit())
		if err != nil {
			t.Fatalf("add: %v", err)
		}
		changed, err := svc.Change(ctx, dev, EditOf(added))
		if err != nil {
			t.Fatalf("change: %v", err)
		}
		if err := svc.Delete(ctx, dev, changed.Number, changed.Version); err != nil {
			t.Errorf("delete: %v", err)
		}
		if orgs, err := svc.Organizations(ctx); err != nil || len(orgs) != 2 {
			t.Errorf("organisations %v, %v", orgs, err)
		}
	})
}

func (g *slowGitHub) Membership(ctx context.Context, inst int64, org, login string) (bool, int64, error) {
	if err := g.pause(ctx); err != nil {
		return false, 0, err
	}
	return g.fakeGitHub.Membership(ctx, inst, org, login)
}

func (g *slowGitHub) TeamMember(ctx context.Context, inst int64, org, slug, login string) (bool, error) {
	if err := g.pause(ctx); err != nil {
		return false, err
	}
	return g.fakeGitHub.TeamMember(ctx, inst, org, slug, login)
}

func (g *slowGitHub) UserByID(ctx context.Context, inst, id int64) (githubapp.Account, bool, error) {
	if err := g.pause(ctx); err != nil {
		return githubapp.Account{}, false, err
	}
	return g.fakeGitHub.UserByID(ctx, inst, id)
}

// noTeamAnswer never answers a question about a team.
type noTeamAnswer struct{ *fakeGitHub }

func (noTeamAnswer) Team(ctx context.Context, _ int64, _, _ string) (githubapp.Team, bool, error) {
	<-ctx.Done()
	return githubapp.Team{}, false, ctx.Err()
}

// When it is the team that GitHub does not answer about, the log says so.
func TestTeamNeverAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := newFixture(t)
		var buf strings.Builder
		svc := NewService(Deps{Records: fx.db, GitHub: noTeamAnswer{fx.gh}, Directory: fx.dir, Now: time.Now,
			Log: slog.New(slog.NewTextHandler(&buf, nil))})
		e := goodEdit()
		e.Team = "payments"
		if ref := refusal(t, second(svc.Add(ctx, dev, e))); ref.Reason != ReasonTooSlow {
			t.Errorf("refusal %+v", ref)
		}
		if out := buf.String(); !strings.Contains(out, "checking the team acme/payments") {
			t.Errorf("log %s", out)
		}
	})
}

// When GitHub never answers, each operation ends at the limit with the refusal
// that says so, and the log says how long it took and what was being checked.
func TestGitHubNeverAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := newFixture(t)
		added, err := fx.svc.Add(ctx, dev, goodEdit())
		if err != nil {
			t.Fatal(err)
		}
		var buf strings.Builder
		svc := NewService(Deps{Records: fx.db, GitHub: &slowGitHub{fakeGitHub: fx.gh}, Directory: fx.dir, Now: time.Now,
			Log: slog.New(slog.NewTextHandler(&buf, nil))})
		for _, tt := range []struct {
			name, msg string
			do        func() error
		}{
			{"add", msgTooSlow, func() error { return second(svc.Add(ctx, dev, goodEdit())) }},
			{"change", msgTooSlow, func() error { return second(svc.Change(ctx, dev, EditOf(added))) }},
			{"delete", msgTooSlowDelete, func() error { return svc.Delete(ctx, dev, added.Number, added.Version) }},
		} {
			buf.Reset()
			start := time.Now()
			ref := refusal(t, tt.do())
			if ref.Reason != ReasonTooSlow || len(ref.Fields) != 1 || ref.Fields[FieldNone] != tt.msg {
				t.Errorf("%s: refusal %+v", tt.name, ref)
			}
			if took := time.Since(start); took != CheckLimit {
				t.Errorf("%s took %v, want %v", tt.name, took, CheckLimit)
			}
			if out := buf.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "duration=22s") || !strings.Contains(out, "acme/api") {
				t.Errorf("%s: log %s", tt.name, out)
			}
		}
		start := time.Now()
		if _, err := svc.Organizations(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != CheckLimit {
			t.Errorf("listing the organisations took %v and gave %v", time.Since(start), err)
		}
		if n := fx.ruleNumbers(t); !slices.Equal(n, []int{added.Number}) {
			t.Errorf("rules %v", n)
		}
	})
}

// A rule that changes while the checks of its delete run is not deleted, and one
// that somebody else deletes meanwhile is gone, which is not an error.
func TestDeleteOfARuleThatChangesDuringTheChecks(t *testing.T) {
	for _, gone := range []bool{false, true} {
		t.Run(fmt.Sprintf("deleted %v", gone), func(t *testing.T) {
			fx := newFixture(t)
			added, err := fx.svc.Add(ctx, dev, goodEdit())
			if err != nil {
				t.Fatal(err)
			}
			fx.svc.waitForNotes()
			notes := len(fx.notes(t))
			gh := &slowGitHub{fakeGitHub: fx.gh, wait: time.Nanosecond, before: func() {
				if gone {
					err = fx.db.DeleteRule(ctx, added.Number)
				} else {
					added.OnClose = records.ModeNone
					_, err = fx.db.PutRule(ctx, added)
				}
				if err != nil {
					t.Error(err)
				}
			}}
			svc := NewService(Deps{Records: fx.db, GitHub: gh, Directory: fx.dir, Sender: fx.dir, Now: time.Now})
			err = svc.Delete(ctx, dev, added.Number, added.Version)
			svc.waitForNotes()
			if gone {
				if err != nil {
					t.Error(err)
				}
			} else {
				if ref := refusal(t, err); ref.Reason != ReasonChanged || ref.Fields[FieldNone] != msgChangedDelete {
					t.Errorf("refusal %+v", ref)
				}
				if n := fx.ruleNumbers(t); !slices.Equal(n, []int{added.Number}) {
					t.Errorf("rules %v", n)
				}
			}
			if n := len(fx.notes(t)); n != notes {
				t.Errorf("%d notes, want %d", n, notes)
			}
		})
	}
}

// A rule that changed before the delete was confirmed is refused at once,
// without asking GitHub.
func TestDeleteOfAnOldVersion(t *testing.T) {
	fx := newFixture(t)
	added, err := fx.svc.Add(ctx, dev, goodEdit())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.svc.Change(ctx, dev, EditOf(added)); err != nil {
		t.Fatal(err)
	}
	calls := fx.gh.calls
	if ref := refusal(t, fx.svc.Delete(ctx, dev, added.Number, added.Version)); ref.Reason != ReasonChanged {
		t.Errorf("refusal %+v", ref)
	}
	if fx.gh.calls != calls {
		t.Error("GitHub was asked")
	}
}

// A channel takes Limit rules, and refuses one more without asking GitHub. One
// that has more, from before the limit, can still have them changed and deleted.
func TestLimit(t *testing.T) {
	fx := newFixture(t)
	for range Limit {
		if _, err := fx.svc.Add(ctx, dev, goodEdit()); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(want string) {
		t.Helper()
		calls := fx.gh.calls
		ref := refusal(t, second(fx.svc.Add(ctx, dev, goodEdit())))
		if ref.Reason != ReasonLimit || len(ref.Fields) != 1 || ref.Fields[FieldNone] != want {
			t.Errorf("refusal %+v", ref)
		}
		if fx.gh.calls != calls {
			t.Error("GitHub was asked")
		}
	}
	refused("This channel has 5 notifications set up, the most PullCue allows. Delete one to add another.")
	elsewhere := goodEdit()
	elsewhere.Channel = chat.Channel{ID: "C2"}
	if _, err := fx.svc.Add(ctx, dev, elsewhere); err != nil {
		t.Errorf("another channel: %v", err)
	}

	rs, err := fx.svc.List(ctx, channel)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := fx.db.AddRule(ctx, rs[0]); err != nil {
			t.Fatal(err)
		}
	}
	refused("This channel has 7 notifications set up, and PullCue allows 5. Delete 3 to add another.")
	changed, err := fx.svc.Change(ctx, dev, EditOf(rs[0]))
	if err != nil {
		t.Fatalf("change: %v", err)
	}
	if err := fx.svc.Delete(ctx, dev, changed.Number, changed.Version); err != nil {
		t.Errorf("delete: %v", err)
	}
}

func TestAGitHubFailureIsNotARefusal(t *testing.T) {
	fx := newFixture(t)
	fx.gh.err = &githubapp.Error{Status: http.StatusBadGateway}
	_, err := fx.svc.Add(ctx, dev, goodEdit())
	if err == nil {
		t.Fatal("added")
	}
	if _, ok := errors.AsType[*Refusal](err); ok {
		t.Errorf("error %v is a refusal", err)
	}
}

func TestRefusalError(t *testing.T) {
	r := &Refusal{Reason: ReasonCheck, Fields: map[Field]string{FieldTeam: "No team.", FieldNone: "No bot.", FieldRepositories: "No repo."}}
	want := "rule refused (check failed): No bot.; repositories: No repo.; team: No team."
	if r.Error() != want {
		t.Errorf("Error() = %q, want %q", r.Error(), want)
	}
}

// withOld adds the private repository acme/old, which only hubot can read.
func withOld(gh *fakeGitHub) {
	gh.installs["acme/old"] = 7
	gh.repos["acme/old"] = githubapp.Repository{ID: 103, FullName: "acme/old", Private: true,
		Owner: githubapp.Account{ID: 50, Login: "acme", Type: "Organization"}}
	gh.perms["acme/old hubot"] = githubapp.PermissionRead
	gh.perms["acme/secret hubot"] = githubapp.PermissionRead
}

// uncover makes GitHub answer that no installation covers a repository.
func uncover(gh *fakeGitHub, repo string) { delete(gh.installs, repo) }

// rename gives a repository a new name, as GitHub does: its ID, installation
// and permissions go with it, and the old name finds nothing.
func rename(gh *fakeGitHub, from, to string) {
	r := gh.repos[from]
	r.FullName = to
	gh.repos[to], gh.installs[to] = r, gh.installs[from]
	delete(gh.repos, from)
	delete(gh.installs, from)
	for k, p := range gh.perms {
		if repo, login, _ := strings.Cut(k, " "); repo == from {
			gh.perms[to+" "+login] = p
			delete(gh.perms, k)
		}
	}
}

// A rule naming a repository that no installation covers any more can be
// deleted by any linked user who can read its other repositories.
func TestDeleteOfARuleNamingARepositoryNoLongerCovered(t *testing.T) {
	cannotDelete := func(name string) string {
		return "You cannot delete this notification, because PullCue cannot find " + name + ", which it names, or you cannot read it on GitHub."
	}
	tests := []struct {
		name  string
		repos string
		setup func(*fakeGitHub)
		user  chat.User
		// reason and msg are the refusal expected, or empty if the rule is
		// deleted. failed means an error that is not a refusal.
		reason Reason
		msg    string
		failed bool
	}{
		{name: "its only repository is not installed", repos: "acme/old",
			setup: func(gh *fakeGitHub) { uncover(gh, "acme/old") }},
		{name: "its only repository was deleted", repos: "acme/old",
			setup: func(gh *fakeGitHub) { delete(gh.repos, "acme/old") }},
		{name: "one not installed and one the user can read", repos: "acme/old, acme/api",
			setup: func(gh *fakeGitHub) { uncover(gh, "acme/old") }},
		{name: "one not installed and one installed that the user cannot read", repos: "acme/old, acme/secret",
			setup:  func(gh *fakeGitHub) { uncover(gh, "acme/old") },
			reason: ReasonCheck, msg: cannotDelete("acme/secret")},
		{name: "an installed private repository the user cannot read", repos: "acme/old",
			reason: ReasonCheck, msg: cannotDelete("acme/old")},
		{name: "renamed, and its name now finds another repository", repos: "acme/old",
			setup: func(gh *fakeGitHub) {
				rename(gh, "acme/old", "acme/renamed")
				gh.installs["acme/old"] = 7
				gh.repos["acme/old"] = githubapp.Repository{ID: 999, FullName: "acme/old",
					Owner: githubapp.Account{ID: 50, Login: "acme", Type: "Organization"}}
				gh.perms["acme/old octocat"] = githubapp.PermissionRead
			},
			reason: ReasonCheck, msg: cannotDelete("acme/old")},
		{name: "renamed, and its name now finds nothing", repos: "acme/old",
			setup:  func(gh *fakeGitHub) { rename(gh, "acme/old", "acme/renamed") },
			reason: ReasonCheck, msg: cannotDelete("acme/old")},
		{name: "renamed, and the user can read it", repos: "acme/old",
			setup: func(gh *fakeGitHub) {
				rename(gh, "acme/old", "acme/renamed")
				gh.perms["acme/renamed octocat"] = githubapp.PermissionRead
			}},
		{name: "the installation lookup fails", repos: "acme/old, acme/api",
			setup: func(gh *fakeGitHub) {
				gh.installErr = map[string]error{"acme/old": &githubapp.Error{Status: http.StatusBadGateway}}
			},
			failed: true},
		{name: "the installation lookup runs out of time", repos: "acme/old",
			setup:  func(gh *fakeGitHub) { gh.installErr = map[string]error{"acme/old": context.DeadlineExceeded} },
			reason: ReasonTooSlow, msg: msgTooSlowDelete},
		{name: "an unlinked user", repos: "acme/old",
			setup: func(gh *fakeGitHub) { uncover(gh, "acme/old") },
			user:  nobody, reason: ReasonNotLinked, msg: msgNotLinked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			withOld(fx.gh)
			added, err := fx.svc.Add(ctx, other, Edit{Channel: channel, Org: "acme", Repositories: tt.repos})
			if err != nil {
				t.Fatal(err)
			}
			if tt.setup != nil {
				tt.setup(fx.gh)
			}
			user := dev
			if tt.user != (chat.User{}) {
				user = tt.user
			}
			err = fx.svc.Delete(ctx, user, added.Number, added.Version)
			switch {
			case tt.failed:
				if err == nil {
					t.Fatal("deleted")
				}
				if _, ok := errors.AsType[*Refusal](err); ok {
					t.Errorf("error %v is a refusal", err)
				}
			case tt.reason != "":
				ref := refusal(t, err)
				if ref.Reason != tt.reason || len(ref.Fields) != 1 {
					t.Errorf("refusal %+v", ref)
				}
				var got string
				for _, m := range ref.Fields {
					got = m
				}
				if got != tt.msg {
					t.Errorf("message\n%s\nwant\n%s", got, tt.msg)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				if n := fx.ruleNumbers(t); len(n) != 0 {
					t.Errorf("rules %v are left", n)
				}
				return
			}
			stored, found, _ := fx.db.Rule(ctx, added.Number)
			if !found || stored.Version != added.Version {
				t.Error("the rule was deleted or changed")
			}
		})
	}
}

func TestChangeThatDropsARepositoryNoLongerCovered(t *testing.T) {
	fx := newFixture(t)
	withOld(fx.gh)
	added, err := fx.svc.Add(ctx, other, Edit{Channel: channel, Org: "acme", Repositories: "acme/old, acme/api"})
	if err != nil {
		t.Fatal(err)
	}
	uncover(fx.gh, "acme/old")
	e := EditOf(added)
	e.Repositories = "acme/api"
	changed, err := fx.svc.Change(ctx, dev, e)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(changed.Repositories, []records.RuleRepository{{ID: 100, Name: "acme/api"}}) || changed.SavedBy != dev {
		t.Errorf("changed %+v", changed)
	}
}

func TestChangeThatKeepsARepositoryNoLongerCovered(t *testing.T) {
	tests := []struct {
		name  string
		repos string
		want  string
	}{
		{"kept", "acme/api, ACME/old",
			"acme/old is no longer available to PullCue. Remove it from the notification."},
		{"kept beside one that cannot be found", "acme/old, acme/nope, acme/older",
			"acme/old and acme/older are no longer available to PullCue. Remove them from the notification. " +
				"PullCue cannot find acme/nope. Check the name, that PullCue is installed on it, and that you can read it on GitHub."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			withOld(fx.gh)
			fx.gh.installs["acme/older"] = 7
			fx.gh.repos["acme/older"] = githubapp.Repository{ID: 104, FullName: "acme/older",
				Owner: githubapp.Account{ID: 50, Login: "acme", Type: "Organization"}}
			fx.gh.perms["acme/older hubot"] = githubapp.PermissionRead
			added, err := fx.svc.Add(ctx, other, Edit{Channel: channel, Org: "acme", Repositories: "acme/old, acme/older, acme/api"})
			if err != nil {
				t.Fatal(err)
			}
			uncover(fx.gh, "acme/old")
			delete(fx.gh.repos, "acme/older")
			e := EditOf(added)
			e.Repositories = tt.repos
			e.ExcludeLabels = "wip"
			_, err = fx.svc.Change(ctx, dev, e)
			ref := refusal(t, err)
			if ref.Reason != ReasonCheck || !slices.Equal(fields(ref), []Field{FieldRepositories}) {
				t.Errorf("refusal %+v", ref)
			}
			if got := ref.Fields[FieldRepositories]; got != tt.want {
				t.Errorf("message\n%s\nwant\n%s", got, tt.want)
			}
			stored, _, _ := fx.db.Rule(ctx, added.Number)
			if stored.Version != added.Version {
				t.Error("the rule changed")
			}
		})
	}
}

// Adding a repository that no installation covers is refused with the one
// message, whatever the rule it replaces named.
func TestAddOfARepositoryNoLongerCovered(t *testing.T) {
	fx := newFixture(t)
	withOld(fx.gh)
	if _, err := fx.svc.Add(ctx, other, Edit{Channel: channel, Org: "acme", Repositories: "acme/old"}); err != nil {
		t.Fatal(err)
	}
	uncover(fx.gh, "acme/old")
	_, err := fx.svc.Add(ctx, other, Edit{Channel: channel, Org: "acme", Repositories: "acme/old"})
	want := "PullCue cannot find acme/old. Check the name, that PullCue is installed on it, and that you can read it on GitHub."
	if got := refusal(t, err).Fields[FieldRepositories]; got != want {
		t.Errorf("message %q", got)
	}
}

// A secret team is accepted only from one of its members. Anyone else gets
// the answer for a team that does not exist, so the form does not tell them
// that it exists. A visible team needs no membership, and a secret team the
// rule names already is kept by anyone who may change the rule.
func TestSecretTeam(t *testing.T) {
	fx := newFixture(t)
	e := goodEdit()
	e.Team = "nope"
	missing := refusal(t, func() error { _, err := fx.svc.Add(ctx, dev, e); return err }()).Fields[FieldTeam]
	if missing != "PullCue cannot find the team acme/nope." {
		t.Fatalf("a team that does not exist: %q", missing)
	}

	// octocat is in no team, and payments is visible.
	if _, err := fx.svc.Add(ctx, dev, goodEdit()); err != nil || fx.gh.memberChecks != 0 {
		t.Errorf("a visible team: %v, %d membership checks", err, fx.gh.memberChecks)
	}

	e.Team = "hidden"
	ref := refusal(t, func() error { _, err := fx.svc.Add(ctx, dev, e); return err }())
	if got, want := ref.Fields[FieldTeam], strings.Replace(missing, "acme/nope", "acme/hidden", 1); got != want || len(ref.Fields) != 1 {
		t.Errorf("a secret team, from someone not in it: %v, want only %q", ref.Fields, want)
	}

	added, err := fx.svc.Add(ctx, other, e)
	if err != nil {
		t.Fatalf("a secret team, from a member: %v", err)
	}
	if want := (&records.RuleTeam{ID: 11, Name: "acme/hidden"}); !reflect.DeepEqual(added.Team, want) {
		t.Errorf("team %+v, want %+v", added.Team, want)
	}

	// octocat can read the rule's repositories, so may change it, and sees
	// the team in it already.
	change := EditOf(added)
	change.RequireLabels = "urgent"
	checks := fx.gh.memberChecks
	if _, err := fx.svc.Change(ctx, dev, change); err != nil || fx.gh.memberChecks != checks {
		t.Errorf("a change by someone not in the secret team the rule names: %v, %d membership checks", err, fx.gh.memberChecks-checks)
	}
	stored, _, err := fx.db.Rule(ctx, added.Number)
	if err != nil {
		t.Fatal(err)
	}
	change = EditOf(stored)
	change.Team = "covert"
	ref = refusal(t, func() error { _, err := fx.svc.Change(ctx, dev, change); return err }())
	if got, want := ref.Fields[FieldTeam], "PullCue cannot find the team acme/covert."; got != want {
		t.Errorf("a change to another secret team: %q, want %q", got, want)
	}

	// Someone with several accounts needs one in the team.
	if _, _, err := fx.db.PutLink(ctx, records.Link{GitHubUserID: 3, GitHubLogin: "monalisa", Chat: dev, Source: records.SourceSelf}); err != nil {
		t.Fatal(err)
	}
	fx.gh.perms["acme/api monalisa"] = githubapp.PermissionRead
	fx.gh.members["acme/covert monalisa"] = true
	if _, err := fx.svc.Change(ctx, dev, change); err != nil {
		t.Errorf("a secret team, from someone with a second account in it: %v", err)
	}

	// When GitHub cannot say, nothing is saved.
	fx.gh.memberErr = errors.New("GitHub is down")
	e.Team = "covert"
	e.Repositories = "api"
	if _, err := fx.svc.Add(ctx, other, e); err == nil || errors.As(err, new(*Refusal)) {
		t.Errorf("a membership check that failed: %v", err)
	}
}

// renameOctocat gives octocat, whom dev has linked, another login, and leaves the
// old one to monalisa's owner, who is account 3.
func (fx fixture) renameOctocat(to string) {
	fx.gh.Set(to, 1)
	fx.gh.Set("octocat", 3)
}

// login is the login in the link of a GitHub account.
func (fx fixture) login(t *testing.T, id records.GitHubUserID) string {
	t.Helper()
	l, _, err := fx.db.Link(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return l.GitHubLogin
}

// The owner of a link has renamed their account, and someone else has the old
// login. What the new owner of the login can read opens nothing.
func TestRenamedAccountReadsRepositories(t *testing.T) {
	seed := func(t *testing.T) (fixture, records.Rule) {
		fx := newFixture(t)
		r, err := fx.svc.Add(ctx, other, goodEdit())
		if err != nil {
			t.Fatal(err)
		}
		return fx, r
	}
	t.Run("only the login's new owner can read them", func(t *testing.T) {
		fx, r := seed(t)
		fx.renameOctocat("octo-new")
		if ref := refusal(t, second(fx.svc.Add(ctx, dev, goodEdit()))); ref.Fields[FieldRepositories] == "" {
			t.Errorf("refusal %+v", ref)
		}
		if err := fx.svc.Delete(ctx, dev, r.Number, r.Version); err == nil {
			t.Error("deleted a rule on repositories the account cannot read")
		}
		if got := fx.login(t, 1); got != "octo-new" {
			t.Errorf("the link holds %q", got)
		}
	})
	t.Run("deleting is the first that finds the new login", func(t *testing.T) {
		fx, r := seed(t)
		fx.renameOctocat("octo-new")
		if err := fx.svc.Delete(ctx, dev, r.Number, r.Version); err == nil {
			t.Error("deleted a rule on repositories the account cannot read")
		}
		if got := fx.login(t, 1); got != "octo-new" {
			t.Errorf("the link holds %q", got)
		}
	})
	t.Run("only the account can read them", func(t *testing.T) {
		fx, r := seed(t)
		fx.renameOctocat("octo-new")
		for _, repo := range []string{"acme/api", "acme/web"} {
			fx.gh.perms[repo+" octo-new"] = githubapp.PermissionRead
			fx.gh.perms[repo+" octocat"] = githubapp.PermissionNone
		}
		if err := second(fx.svc.Add(ctx, dev, goodEdit())); err != nil {
			t.Error(err)
		}
		if n := fx.gh.Reads(); n != 1 {
			t.Errorf("%d reads by ID for two repositories, want 1", n)
		}
		if err := fx.svc.Delete(ctx, dev, r.Number, r.Version); err != nil {
			t.Error(err)
		}
		if got := fx.login(t, 1); got != "octo-new" {
			t.Errorf("the link holds %q", got)
		}
	})
}

// The same for the members of a secret team.
func TestRenamedAccountInASecretTeam(t *testing.T) {
	for _, tt := range []struct {
		name, member string
		outsider     bool
		found        bool
	}{
		{"only the login's new owner is in it", "octocat", false, false},
		{"only the login's new owner is in the organisation", "octocat", true, false},
		{"only the account is in it", "octo-new", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			fx.renameOctocat("octo-new")
			fx.gh.outsiders = map[string]bool{"octo-new": tt.outsider}
			for _, repo := range []string{"acme/api", "acme/web"} {
				fx.gh.perms[repo+" octo-new"] = githubapp.PermissionRead
			}
			fx.gh.members = map[string]bool{"acme/hidden " + tt.member: true}
			e := goodEdit()
			e.Team = "hidden"
			err := second(fx.svc.Add(ctx, dev, e))
			if tt.found {
				if err != nil {
					t.Error(err)
				}
			} else if got := refusal(t, err).Fields[FieldTeam]; got != "PullCue cannot find the team acme/hidden." {
				t.Errorf("refused with %q", got)
			}
			if n := fx.gh.Reads(); n != 1 {
				t.Errorf("%d reads by ID for one form, want 1", n)
			}
			if got := fx.login(t, 1); got != "octo-new" {
				t.Errorf("the link holds %q", got)
			}
		})
	}
}

// second is the error of a call that gives two results.
func second[T any](_ T, err error) error { return err }

// A change that leaves the team as it was written keeps the rule's own team,
// whatever has been renamed since.
func TestChangeFollowsTheTeam(t *testing.T) {
	const missing = "PullCue cannot find the team acme/payments."
	acme := githubapp.Account{ID: 50, Login: "acme", Type: "Organization"}
	// move has a repository belong to another account, under its stored ID.
	move := func(f *fakeGitHub, from, to string, owner githubapp.Account, inst int64) {
		r := f.repos[from]
		r.FullName, r.Owner = to, owner
		delete(f.repos, from)
		delete(f.installs, from)
		f.repos[to], f.installs[to] = r, inst
		f.perms[to+" octocat"] = githubapp.PermissionRead
	}
	renameTeam := func(f *fakeGitHub) {
		delete(f.teams, "acme/payments")
		f.teams["acme/billing"] = githubapp.Team{ID: 9, Slug: "billing", Org: "acme", OrgID: 50}
	}
	for _, tt := range []struct {
		name string
		now  func(*fakeGitHub)
		edit func(*Edit)
		want records.RuleTeam
		msg  string
	}{
		{"nothing renamed", func(*fakeGitHub) {}, nil, records.RuleTeam{ID: 9, Name: "acme/payments"}, ""},
		{"the team renamed", renameTeam, nil, records.RuleTeam{ID: 9, Name: "acme/billing"}, ""},
		{"the team written in another case", renameTeam, func(e *Edit) { e.Org, e.Team = "Acme", "ACME/Payments" }, records.RuleTeam{ID: 9, Name: "acme/billing"}, ""},
		{"another team has the old name", func(f *fakeGitHub) {
			renameTeam(f)
			f.teams["acme/payments"] = githubapp.Team{ID: 20, Slug: "payments", Org: "acme", OrgID: 50}
		}, nil, records.RuleTeam{ID: 9, Name: "acme/billing"}, ""},
		{"a secret team has the old name", func(f *fakeGitHub) {
			renameTeam(f)
			f.teams["acme/payments"] = githubapp.Team{ID: 20, Slug: "payments", Org: "acme", OrgID: 50, Secret: true}
		}, nil, records.RuleTeam{ID: 9, Name: "acme/billing"}, ""},
		{"the organisation renamed", func(f *fakeGitHub) {
			acme := acme
			acme.Login = "acme-new"
			move(f, "acme/api", "acme-new/api", acme, 7)
			move(f, "acme/web", "acme-new/web", acme, 7)
			delete(f.teams, "acme/payments")
			f.teams["acme-new/payments"] = githubapp.Team{ID: 9, Slug: "payments", Org: "acme-new", OrgID: 50}
		}, nil, records.RuleTeam{ID: 9, Name: "acme-new/payments"}, ""},
		{"the team deleted", func(f *fakeGitHub) { delete(f.teams, "acme/payments") }, nil, records.RuleTeam{}, missing},
		{"the team deleted, and another has its name", func(f *fakeGitHub) {
			f.teams["acme/payments"] = githubapp.Team{ID: 20, Slug: "payments", Org: "acme", OrgID: 50}
		}, nil, records.RuleTeam{}, missing},
		{"another team written", renameTeam, func(e *Edit) { e.Team = "billing" }, records.RuleTeam{ID: 9, Name: "acme/billing"}, ""},
		{"the first repository moved to another organisation", func(f *fakeGitHub) {
			move(f, "acme/api", "globex/api", githubapp.Account{ID: 60, Login: "globex", Type: "Organization"}, 9)
		}, nil, records.RuleTeam{}, "The team must be in the same organisation as the repositories. It is in acme, which does not own globex/api."},
		{"another repository moved to another organisation", func(f *fakeGitHub) {
			move(f, "acme/web", "globex/web", githubapp.Account{ID: 60, Login: "globex", Type: "Organization"}, 9)
		}, nil, records.RuleTeam{}, "The team must be in the same organisation as the repositories. It is in acme, which does not own globex/web."},
		{"another organisation has the login now", func(f *fakeGitHub) {
			move(f, "acme/web", "acme/web", githubapp.Account{ID: 60, Login: "acme", Type: "Organization"}, 9)
		}, nil, records.RuleTeam{}, "The team must be in the same organisation as the repositories. It is in acme, which does not own acme/web."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			r, err := fx.svc.Add(ctx, dev, goodEdit())
			if err != nil {
				t.Fatal(err)
			}
			tt.now(fx.gh)
			e := EditOf(r)
			if tt.edit != nil {
				tt.edit(&e)
			}
			changed, err := fx.svc.Change(ctx, dev, e)
			if tt.msg != "" {
				if ref := refusal(t, err); ref.Fields[FieldTeam] != tt.msg || len(ref.Fields) != 1 {
					t.Errorf("refused with %v, want %q", ref.Fields, tt.msg)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if *changed.Team != tt.want {
				t.Errorf("team %+v, want %+v", *changed.Team, tt.want)
			}
		})
	}
}

// The new name of a secret team is for its members. A rule that names the team
// shows only the name it was saved with.
func TestSecretTeamRenamed(t *testing.T) {
	for _, tt := range []struct {
		name string
		who  chat.User
		team string
		org  string
		want string // The name saved, or empty for a refusal.
	}{
		{"someone outside it leaves the team as it was", dev, "hidden", "acme", "acme/hidden"},
		{"a member leaves the team as it was", other, "hidden", "acme", "acme/layoffs"},
		{"someone outside it guesses the new name", dev, "layoffs", "acme", ""},
		{"a member writes the new name", other, "layoffs", "acme", "acme/layoffs"},
		{"the organisation renamed too, and someone outside it", dev, "hidden", "acme-new", "acme-new/hidden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			e := goodEdit()
			e.Team = "hidden"
			r, err := fx.svc.Add(ctx, other, e)
			if err != nil {
				t.Fatal(err)
			}
			delete(fx.gh.teams, "acme/hidden")
			fx.gh.teams[tt.org+"/layoffs"] = githubapp.Team{ID: 11, Slug: "layoffs", Org: tt.org, OrgID: 50, Secret: true}
			fx.gh.members = map[string]bool{"acme/layoffs hubot": true}
			change := EditOf(r)
			change.Team = tt.team
			changed, err := fx.svc.Change(ctx, tt.who, change)
			fx.svc.waitForNotes()
			if tt.want == "" {
				if got := refusal(t, err).Fields[FieldTeam]; got != "PullCue cannot find the team acme/"+tt.team+"." {
					t.Errorf("refused with %q", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if want := (records.RuleTeam{ID: 11, Name: tt.want}); *changed.Team != want {
				t.Errorf("team %+v, want %+v", *changed.Team, want)
			}
			if !strings.HasSuffix(tt.want, "layoffs") {
				if notes := fmt.Sprint(fx.dir.Calls()); strings.Contains(notes, "layoffs") {
					t.Errorf("the channel was told the new name: %s", notes)
				}
			}
		})
	}
}
