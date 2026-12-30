// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package peopleleft

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/githubapp/githubtest"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

var start = time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

// The people in the tests, by the account on GitHub. alice is in acme and bob in
// globex. The others are in neither.
const (
	alice = 101 // linked, with settings
	bob   = 102 // linked, with settings
	carol = 103 // linked, with settings
	dave  = 104 // settings, no link
	erin  = 105 // the record of a repository alone, which gives no login
)

// organisation is one on GitHub.
type organisation struct {
	id    int64
	login string
	// members are the logins of its members, and hidden those that the list
	// leaves out.
	members, hidden []string
	// readers are the logins that can read its internal repository, which it has if
	// there are any.
	readers []string
	// gone is true if the app is not installed on it.
	gone      bool
	suspended time.Time
	personal  bool
}

// fakeGitHub answers for a few organisations.
type fakeGitHub struct {
	*githubtest.Accounts
	orgs []*organisation
	// listErr fails the list of installations, and membersErr and askErr the
	// members of an organisation and the questions about one login.
	listErr    error
	membersErr map[string]error
	askErr     map[string]error
	// onMembers is called at the end of each list of members, and onAsk at the start
	// of each question about one person.
	onMembers, onAsk func()
	// lists counts the lists of members, and asked are the logins asked about.
	lists int
	asked []string
	// internals counts the searches for an internal repository.
	internals int
}

func (g *fakeGitHub) Installations(context.Context) ([]githubapp.Installation, error) {
	var out []githubapp.Installation
	for _, o := range g.orgs {
		if o.gone {
			continue
		}
		kind := "Organization"
		if o.personal {
			kind = "User"
		}
		out = append(out, githubapp.Installation{ID: o.id * 10, SuspendedAt: o.suspended,
			Account: githubapp.Account{ID: o.id, Login: o.login, Type: kind}})
	}
	return out, g.listErr
}

// org finds an organisation that a call may be made on. GitHub refuses a token for
// an installation that is suspended or gone.
func (g *fakeGitHub) org(installation int64, login string) (*organisation, error) {
	for _, o := range g.orgs {
		if o.id*10 != installation {
			continue
		}
		switch {
		case o.gone:
			return nil, githubtest.NotFound()
		case !o.suspended.IsZero():
			return nil, &githubapp.Error{Status: http.StatusForbidden, Message: "This installation has been suspended"}
		case login == "" || o.login == login:
			return o, nil
		}
	}
	return nil, githubtest.NotFound()
}

func (g *fakeGitHub) Members(_ context.Context, installation int64, login string) ([]githubapp.Account, error) {
	g.lists++
	o, err := g.org(installation, login)
	if err != nil {
		return nil, err
	}
	var out []githubapp.Account
	for _, m := range o.members {
		id, err := g.ID(m)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(o.hidden, m) {
			out = append(out, githubapp.Account{ID: id, Login: m, Type: "User"})
		}
	}
	if g.onMembers != nil {
		g.onMembers()
	}
	return out, g.membersErr[login]
}

func (g *fakeGitHub) UserByID(ctx context.Context, installation, id int64) (githubapp.Account, bool, error) {
	if _, err := g.org(installation, ""); err != nil {
		return githubapp.Account{}, false, err
	}
	for _, o := range g.orgs {
		if o.id == id {
			return githubapp.Account{ID: id, Login: o.login, Type: "Organization"}, true, nil
		}
	}
	return g.Accounts.UserByID(ctx, installation, id)
}

func (g *fakeGitHub) Membership(_ context.Context, installation int64, org, login string) (bool, int64, error) {
	if login == "" {
		return false, 0, errors.New("asked about a membership of nobody")
	}
	g.asked = append(g.asked, login)
	if g.onAsk != nil {
		g.onAsk()
	}
	o, err := g.org(installation, org)
	if err != nil {
		return false, 0, err
	}
	if err := g.askErr[login]; err != nil {
		return false, 0, err
	}
	id, err := g.ID(login)
	if err != nil || !slices.Contains(o.members, login) {
		return false, 0, githubtest.NotFound()
	}
	return true, id, nil
}

func (g *fakeGitHub) Repositories(context.Context, int64) ([]githubapp.Repository, error) {
	return nil, errors.New("the check asked for repositories")
}

func (g *fakeGitHub) InternalRepository(_ context.Context, installation int64) (githubapp.Repository, bool, error) {
	g.internals++
	return g.internal(installation)
}

func (g *fakeGitHub) internal(installation int64) (githubapp.Repository, bool, error) {
	o, err := g.org(installation, "")
	if err != nil || len(o.readers) == 0 {
		return githubapp.Repository{}, false, err
	}
	return githubapp.Repository{ID: o.id * 100, FullName: o.login + "/tools", Visibility: githubapp.VisibilityInternal}, true, nil
}

func (g *fakeGitHub) RepositoryByID(_ context.Context, installation, _ int64) (githubapp.Repository, bool, error) {
	return g.internal(installation)
}

func (g *fakeGitHub) Permission(_ context.Context, installation int64, owner, name, login string) (string, int64, error) {
	o, err := g.org(installation, owner)
	if err != nil {
		return "", 0, err
	}
	if name != "tools" {
		return "", 0, errors.New("the check asked about the repository " + name)
	}
	id, err := g.ID(login)
	if err != nil {
		return "", 0, err
	}
	if slices.Contains(o.readers, login) {
		return githubapp.PermissionRead, id, nil
	}
	return githubapp.PermissionNone, id, nil
}

func (g *fakeGitHub) TeamMember(context.Context, int64, string, string, string) (bool, error) {
	return false, errors.New("the check asked for a team")
}

type harness struct {
	*Runner
	t            *testing.T
	gh           *fakeGitHub
	acme, globex *organisation
	clock        time.Time
	logs         bytes.Buffer
}

// newHarness has two organisations and the five people, of whom the last three have
// left.
func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, clock: start,
		acme:   &organisation{id: 1, login: "acme", members: []string{"alice"}},
		globex: &organisation{id: 2, login: "globex", members: []string{"bob"}},
	}
	h.gh = &fakeGitHub{orgs: []*organisation{h.acme, h.globex},
		Accounts: githubtest.NewAccounts(map[string]int64{"alice": alice, "bob": bob, "carol": carol, "dave": dave, "erin": erin})}
	db := records.New(store.NewMemory())
	h.Runner = h.copy(db)
	for id, login := range map[records.GitHubUserID]string{alice: "alice", bob: "bob", carol: "carol"} {
		l := records.Link{GitHubUserID: id, GitHubLogin: login, Chat: chat.User{Tenant: "T1", ID: "U" + id.String()}, Source: records.SourceSelf, LinkedAt: start}
		if _, _, err := db.PutLink(t.Context(), l); err != nil {
			t.Fatal(err)
		}
	}
	for id, login := range map[records.GitHubUserID]string{alice: "alice", bob: "bob", carol: "carol", dave: "dave"} {
		if _, err := db.CreatePerson(t.Context(), records.Person{ID: id, Login: login}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.CreatePersonRepo(t.Context(), records.PersonRepo{Person: erin, Repository: 100, State: records.RepoOffered}); err != nil {
		t.Fatal(err)
	}
	return h
}

// copy returns the check as one copy of PullCue runs it, with the real Linker.
func (h *harness) copy(db *records.DB) *Runner {
	log := slog.New(slog.NewTextHandler(&h.logs, nil))
	now := func() time.Time { return h.clock }
	return NewRunner(Deps{Records: db, GitHub: h.gh, Now: now, Log: log,
		Linker: linking.NewLinker(linking.Deps{Records: db, GitHub: h.gh, Now: now, Log: log})})
}

// check runs the check at a time after the start.
func (h *harness) check(at time.Duration) {
	h.t.Helper()
	h.clock = start.Add(at)
	if err := h.CheckGitHub(h.t.Context()); err != nil {
		h.t.Fatal(err)
	}
}

// fails runs the check, which must fail and leave everyone and the time as they are.
func (h *harness) fails(at time.Duration) error {
	h.t.Helper()
	before := h.record()
	h.clock = start.Add(at)
	err := h.CheckGitHub(h.t.Context())
	if err == nil {
		h.t.Error("the check did not fail")
	}
	if after := h.record(); !after.GitHubFinishedAt.Equal(before.GitHubFinishedAt) {
		h.t.Errorf("a check that failed recorded %v", after.GitHubFinishedAt)
	}
	return err
}

func (h *harness) record() records.PeopleCheck {
	h.t.Helper()
	c, err := h.db.PeopleCheck(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	return c
}

// has checks who has anything stored.
func (h *harness) has(want ...records.GitHubUserID) {
	h.t.Helper()
	stored, err := h.stored(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	var got []records.GitHubUserID
	for _, a := range stored {
		got = append(got, a.ID)
	}
	if !slices.Equal(got, want) {
		h.t.Errorf("stored are %v, want %v", got, want)
	}
}

// away are organisations that the record has as away, by ID, each since a time after
// the start.
type away map[records.GitHubUserID]time.Duration

// recorded checks the organisations in the record, and since when each is away.
func (h *harness) recorded(since away, orgs ...records.GitHubUserID) {
	h.t.Helper()
	var want []records.CheckedOrganization
	for _, id := range orgs {
		o := records.CheckedOrganization{ID: id}
		if d, ok := since[id]; ok {
			o.AwaySince = start.Add(d)
		}
		want = append(want, o)
	}
	if got := h.record().Organizations; !slices.Equal(got, want) {
		h.t.Errorf("recorded %v, want %v", got, want)
	}
}

func (h *harness) logged(want ...string) {
	h.t.Helper()
	for _, w := range want {
		if !strings.Contains(h.logs.String(), w) {
			h.t.Errorf("the log lacks %q:\n%s", w, &h.logs)
		}
	}
}

// The first check, with no record: whoever is in no organisation goes, whether they
// have a link, settings or the record of a repository alone.
func TestCheckRemovesWhoHasLeft(t *testing.T) {
	h := newHarness(t)
	h.check(0)
	h.has(alice, bob)
	h.recorded(nil, 1, 2)
	if c := h.record(); !c.GitHubFinishedAt.Equal(start) || !c.ChatFinishedAt.IsZero() {
		t.Errorf("record %+v", c)
	}
	if links, err := h.db.LinksFor(t.Context(), chat.User{Tenant: "T1", ID: "U103"}); err != nil || len(links) != 0 {
		t.Errorf("carol's links %v, %v", links, err)
	}
	// Those in the lists cost no call. erin's login is not stored, so the account is
	// read before the first question.
	if slices.Contains(h.gh.asked, "alice") || !slices.Contains(h.gh.asked, "erin") {
		t.Errorf("asked about %v", h.gh.asked)
	}
	h.logged("checked for people who have left GitHub", "organisations=2 members=2 checked=5 asked=3 left=3")
}

// carol and erin are in an organisation of the enterprise that does not have the app,
// so they are members of none that has it, and read globex's internal repository all
// the same. dave has left the enterprise.
func TestCheckKeepsWhoIsElsewhereInTheEnterprise(t *testing.T) {
	h := newHarness(t)
	h.acme.readers = []string{"alice"}
	h.globex.readers = []string{"bob", "carol", "erin"}
	h.check(0)
	h.has(alice, bob, carol, erin)
	h.logged("checked=5 asked=3 left=1")
	if h.gh.internals != 2 {
		t.Errorf("searched for an internal repository %d times, want once for each organisation", h.gh.internals)
	}

	h.globex.readers = []string{"bob", "erin"}
	h.check(day)
	h.has(alice, bob, erin)
}

// Listing all the repositories of an organisation can take many calls, so one that has
// no internal repository is not listed again for those who are kept because of
// another.
func TestCheckListsRepositoriesAgainOnlyBeforeARemoval(t *testing.T) {
	h := newHarness(t)
	h.globex.readers = []string{"bob", "carol", "dave", "erin"}
	h.check(0)
	h.has(alice, bob, carol, dave, erin)
	if h.gh.internals != 2 {
		t.Errorf("searched for an internal repository %d times, want once for each organisation", h.gh.internals)
	}
	h.gh.internals = 0
	h.globex.readers = []string{"bob", "carol", "erin"}
	h.check(day)
	h.has(alice, bob, carol, erin)
	if h.gh.internals != 3 {
		t.Errorf("searched for an internal repository %d times, want once more for acme before dave is removed", h.gh.internals)
	}
}

// The check runs once a day, however often PullCue looks and whichever copy ran it.
func TestCheckIsDueOnceADay(t *testing.T) {
	h := newHarness(t)
	other := h.copy(h.db)
	h.check(0)
	h.check(Period - time.Second)
	if err := other.CheckGitHub(t.Context()); err != nil {
		t.Fatal(err)
	}
	if h.gh.lists != 2 {
		t.Errorf("%d lists were read, want one for each organisation", h.gh.lists)
	}
	h.check(Period)
	if h.gh.lists != 4 {
		t.Errorf("%d lists were read after a day, want 4", h.gh.lists)
	}
}

// GitHub gives no account for the ID, and the login it had is a member's by now.
func TestCheckOfADeletedAccount(t *testing.T) {
	h := newHarness(t)
	h.gh.Set("carol", 999)
	h.gh.Set("erin", 0)
	h.acme.members = []string{"alice", "carol"}
	h.check(0)
	h.has(alice, bob)
}

// Membership is told by ID: someone renamed is a member still, by the list and when
// they are asked about.
func TestCheckAfterARename(t *testing.T) {
	h := newHarness(t)
	h.gh.Set("alice-new", alice)
	h.gh.Set("carol-new", carol)
	h.acme.members, h.acme.hidden = []string{"alice-new", "carol-new"}, []string{"carol-new"}
	h.check(0)
	h.has(alice, bob, carol)
	if l, _, err := h.db.Link(t.Context(), carol); err != nil || l.GitHubLogin != "carol-new" {
		t.Errorf("carol's link %+v, %v", l, err)
	}
}

// An account is asked about by its link's login, which is kept up to date, and not
// by the one in its settings.
func TestStoredPrefersTheLinksLogin(t *testing.T) {
	h := newHarness(t)
	if err := h.db.LoginSeen(t.Context(), carol, "carol-new"); err != nil {
		t.Fatal(err)
	}
	got, err := h.stored(t.Context())
	want := []records.Account{{ID: alice, Login: "alice"}, {ID: bob, Login: "bob"}, {ID: carol, Login: "carol-new"}, {ID: dave, Login: "dave"}, {ID: erin}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("stored = %+v, %v", got, err)
	}
}

// Members that a list leaves out cost a question, and are kept.
func TestCheckWithAListThatIsNotWhole(t *testing.T) {
	h := newHarness(t)
	h.acme.members, h.globex.members = []string{"alice", "dave"}, []string{"bob", "erin"}
	h.acme.hidden, h.globex.hidden = h.acme.members, h.globex.members
	h.check(0)
	h.has(alice, bob, dave, erin)
	h.logged("members=0 checked=5 asked=5 left=1")
}

func TestCheckWithNothingToGoBy(t *testing.T) {
	t.Run("no installation", func(t *testing.T) {
		h := newHarness(t)
		h.acme.gone, h.globex.gone = true, true
		h.check(0)
		h.has(alice, bob, carol, dave, erin)
		if c := h.record(); !c.GitHubFinishedAt.IsZero() || len(c.Organizations) != 0 {
			t.Errorf("record %+v, want none", c)
		}
	})
	t.Run("uninstalled from the only organisation", func(t *testing.T) {
		h := newHarness(t)
		h.gh.orgs = h.gh.orgs[:1]
		h.check(0)
		h.has(alice)
		h.acme.gone = true
		for d := day; d < 20*day; d += day {
			h.check(d)
		}
		h.has(alice)
		if c := h.record(); !c.GitHubFinishedAt.Equal(start) {
			t.Errorf("record %+v", c)
		}
	})
	t.Run("suspended in the only organisation", func(t *testing.T) {
		h := newHarness(t)
		h.gh.orgs = h.gh.orgs[:1]
		h.check(0)
		h.acme.suspended = start
		for d := day; d < 20*day; d += day {
			h.check(d)
		}
		h.has(alice)
	})
	for name, suspended := range map[string]time.Time{"a personal account": {}, "a suspended personal account": start.Add(-30 * day)} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.globex.personal, h.globex.suspended = true, suspended
			h.check(0)
			h.has(alice, bob, carol, dave, erin)
			h.recorded(nil, 1)
			if c := h.record(); !c.GitHubFinishedAt.Equal(start) {
				t.Errorf("record %+v, want the time", c)
			}
			if h.gh.lists != 0 {
				t.Errorf("%d lists were read", h.gh.lists)
			}
		})
	}
}

// Nobody is removed while the app is installed on a personal account too. The
// organisations are watched meanwhile, so one that goes when the personal account
// does gets its whole wait.
func TestOrganisationsBesideAPersonalAccount(t *testing.T) {
	everyone := []records.GitHubUserID{alice, bob, carol, dave, erin}
	begin := func(t *testing.T) (*harness, *organisation) {
		h := newHarness(t)
		jane := &organisation{id: 3, login: "jane", personal: true}
		h.gh.orgs = append(h.gh.orgs, jane)
		return h, jane
	}
	t.Run("an organisation goes with it", func(t *testing.T) {
		h, jane := begin(t)
		for d := time.Duration(0); d <= 30*day; d += day {
			h.check(d)
		}
		h.has(everyone...)
		h.recorded(nil, 1, 2)
		jane.gone, h.globex.gone = true, true
		h.check(31 * day)
		h.recorded(away{2: 31 * day}, 1, 2)
		h.check(37 * day)
		h.has(everyone...)
		h.check(38 * day)
		h.has(alice)
	})
	t.Run("an organisation that was away before goes with it", func(t *testing.T) {
		h, jane := begin(t)
		jane.gone = true
		h.check(0)
		h.globex.gone = true
		h.check(day)
		h.recorded(away{2: day}, 1, 2)
		jane.gone, h.globex.gone = false, false
		h.check(2 * day)
		h.recorded(nil, 1, 2)
		jane.gone, h.globex.gone = true, true
		h.check(30 * day)
		h.has(alice, bob)
		h.recorded(away{2: 30 * day}, 1, 2)
	})
	// With the personal account alone, the organisations have their wait, and the
	// record is then as it was before there was one.
	t.Run("only it is left", func(t *testing.T) {
		h, jane := begin(t)
		h.check(0)
		h.acme.gone, h.globex.gone = true, true
		h.check(day)
		h.recorded(away{1: day, 2: day}, 1, 2)
		h.check(8 * day)
		h.has(everyone...)
		h.recorded(nil)
		jane.gone, h.acme.gone = true, false
		h.check(9 * day)
		h.has(alice)
		h.recorded(nil, 1)
	})
}

// An organisation goes, and nobody is removed for 7 days, not even someone who left
// the other one. The two ways it can go are the same, but for how its name is found.
func TestOrganisationGoes(t *testing.T) {
	for name, set := range map[string]func(o *organisation, away bool, at time.Time){
		"uninstalled": func(o *organisation, away bool, _ time.Time) { o.gone = away },
		"suspended": func(o *organisation, away bool, at time.Time) {
			if o.suspended = at; !away {
				o.suspended = time.Time{}
			}
		},
	} {
		// begin has a first check with both there, and then bob's organisation gone and
		// alice out of the other.
		begin := func(t *testing.T) *harness {
			h := newHarness(t)
			h.check(0)
			h.has(alice, bob)
			set(h.globex, true, start.Add(time.Hour))
			h.acme.members = nil
			h.check(day)
			h.has(alice, bob)
			h.recorded(away{2: day}, 1, 2)
			if c := h.record(); !c.GitHubFinishedAt.Equal(start.Add(day)) {
				t.Errorf("record %+v, want the time", c)
			}
			h.logged("level=WARN", "nobody who has left GitHub is removed", "organisation_names=[globex] removals_from=2027-01-04")
			return h
		}
		t.Run(name+" for 7 days", func(t *testing.T) {
			h := begin(t)
			for d := 2 * day; d < 8*day; d += day {
				h.check(d)
			}
			h.check(8*day - time.Second)
			h.has(alice, bob)
			h.recorded(away{2: day}, 1, 2)
			h.check(9 * day)
			h.has()
			h.recorded(nil, 1)
			// The organisation is not waited for a second time.
			lists := h.gh.lists
			h.check(10 * day)
			h.recorded(nil, 1)
			if h.gh.lists != lists+1 {
				t.Errorf("%d lists read, want 1", h.gh.lists-lists)
			}
			// Back, it is one of the organisations again, with a wait of its own.
			set(h.globex, false, time.Time{})
			h.check(11 * day)
			h.recorded(nil, 1, 2)
			set(h.globex, true, start.Add(11*day+time.Hour))
			h.check(12 * day)
			h.recorded(away{2: 12 * day}, 1, 2)
		})
		t.Run(name+" and back", func(t *testing.T) {
			h := begin(t)
			set(h.globex, false, time.Time{})
			h.check(3 * day)
			h.has(bob)
			h.recorded(nil, 1, 2)
			// Going again starts another 7 days.
			set(h.globex, true, start.Add(3*day+time.Hour))
			h.check(9 * day)
			h.has(bob)
			h.recorded(away{2: 9 * day}, 1, 2)
		})
		t.Run(name+" while another comes", func(t *testing.T) {
			h := begin(t)
			initech := &organisation{id: 3, login: "initech", members: []string{"alice"}}
			h.gh.orgs = append(h.gh.orgs, initech)
			h.check(2 * day)
			h.recorded(away{2: day}, 1, 2, 3)
			h.check(8 * day)
			h.has(alice)
			h.recorded(nil, 1, 3)
		})
	}
}

// Each organisation has a wait of its own. dave left all of them before the first
// goes, and stays until none is waited for.
func TestTwoOrganisationsGo(t *testing.T) {
	// begin has a third organisation, erin's, which stays, and a first check with all
	// three there. The store then has dave's settings again.
	begin := func(t *testing.T) *harness {
		h := newHarness(t)
		h.gh.orgs = append(h.gh.orgs, &organisation{id: 3, login: "initech", members: []string{"erin"}})
		h.check(0)
		h.has(alice, bob, erin)
		if _, err := h.db.CreatePerson(t.Context(), records.Person{ID: dave, Login: "dave"}); err != nil {
			t.Fatal(err)
		}
		return h
	}
	t.Run("the second during the wait for the first", func(t *testing.T) {
		h := begin(t)
		h.globex.gone = true
		h.check(day)
		h.logged("organisation_names=[globex] removals_from=2027-01-04")
		h.acme.suspended = start.Add(4 * day)
		h.check(5 * day)
		h.recorded(away{1: 5 * day, 2: day}, 1, 2, 3)
		h.logged("organisation_names=\"[acme globex]\" removals_from=2027-01-08")
		// The first wait is over, and nobody goes before the second is.
		h.check(8 * day)
		h.recorded(away{1: 5 * day}, 1, 3)
		h.logged("organisation_names=[acme] removals_from=2027-01-08")
		h.check(11 * day)
		h.has(alice, bob, dave, erin)
		h.check(12 * day)
		h.has(erin)
		h.recorded(nil, 3)
	})
	t.Run("the second as the first comes back", func(t *testing.T) {
		h := begin(t)
		h.globex.gone = true
		h.check(day)
		h.check(6 * day)
		h.globex.gone, h.acme.gone = false, true
		h.check(7 * day)
		h.recorded(away{1: 7 * day}, 1, 2, 3)
		h.check(13 * day)
		h.has(alice, bob, dave, erin)
		h.check(14 * day)
		h.has(bob, erin)
		h.recorded(nil, 2, 3)
	})
	// GitHub gives the time of the latest suspension, so a return that no check saw
	// starts the wait again.
	t.Run("suspended again between two checks", func(t *testing.T) {
		h := begin(t)
		h.globex.suspended = start.Add(time.Hour)
		h.check(day)
		h.globex.suspended = start.Add(5*day + time.Hour)
		h.check(8 * day)
		h.has(alice, bob, dave, erin)
		h.recorded(away{2: 5*day + time.Hour}, 1, 2, 3)
		h.check(13 * day)
		h.has(alice, erin)
		h.recorded(nil, 1, 3)
		h.check(14 * day)
		h.recorded(nil, 1, 3)
	})
}

func TestNewOrganisation(t *testing.T) {
	h := newHarness(t)
	h.check(0)
	h.gh.orgs = append(h.gh.orgs, &organisation{id: 3, login: "initech", members: []string{"alice"}})
	h.acme.members = nil
	h.check(day)
	h.has(alice, bob)
	h.recorded(nil, 1, 2, 3)
}

// An organisation that no check has seen working is waited for too.
func TestSuspendedBeforeItWasRecorded(t *testing.T) {
	t.Run("no record", func(t *testing.T) {
		h := newHarness(t)
		h.globex.suspended = start.Add(-30 * day)
		h.check(0)
		h.has(alice, bob, carol, dave, erin)
		h.recorded(away{2: 0}, 1, 2)
		h.logged("organisation_names=[globex] removals_from=2027-01-03")
		// Uninstalled in the wait, it is still known.
		h.globex.gone = true
		h.check(day)
		h.has(alice, bob, carol, dave, erin)
		h.check(7 * day)
		h.has(alice)
		h.recorded(nil, 1)
	})
	t.Run("installed and suspended between two checks", func(t *testing.T) {
		h := newHarness(t)
		h.check(0)
		h.gh.orgs = append(h.gh.orgs, &organisation{id: 3, login: "initech", suspended: start.Add(time.Hour)})
		h.acme.members = nil
		h.check(day)
		h.has(alice, bob)
		h.recorded(away{3: day}, 1, 2, 3)
		h.check(8 * day)
		h.has(bob)
		h.recorded(nil, 1, 2)
	})
}

// An organisation that is away is named by its ID if GitHub does not give its name,
// and the check goes on.
func TestAwayOrganisationWithNoName(t *testing.T) {
	h := newHarness(t)
	h.check(0)
	h.gh.orgs = []*organisation{h.acme}
	h.check(day)
	h.recorded(away{2: day}, 1, 2)
	h.logged("organisation_names=[2]")
}

func TestCheckFailures(t *testing.T) {
	everyone := []records.GitHubUserID{alice, bob, carol, dave, erin}
	limited := &githubapp.Error{Status: http.StatusForbidden, RateLimited: true}

	t.Run("the installations", func(t *testing.T) {
		h := newHarness(t)
		h.gh.listErr = errors.New("no answer")
		if err := h.fails(0); !errors.Is(err, h.gh.listErr) {
			t.Errorf("err = %v", err)
		}
		h.has(everyone...)
	})
	t.Run("the members of one organisation", func(t *testing.T) {
		h := newHarness(t)
		h.gh.membersErr = map[string]error{"globex": limited}
		if err := h.fails(0); !strings.Contains(err.Error(), "globex") {
			t.Errorf("err = %v", err)
		}
		h.has(everyone...)
		if len(h.gh.asked) != 0 {
			t.Errorf("asked about %v", h.gh.asked)
		}
		// An hour later it is tried again.
		h.gh.membersErr = nil
		h.check(time.Hour)
		h.has(alice, bob)
	})
	t.Run("the question about one person", func(t *testing.T) {
		h := newHarness(t)
		h.gh.askErr = map[string]error{"carol": errors.New("no answer")}
		if err := h.fails(0); !strings.Contains(err.Error(), "1 of the 3 people") {
			t.Errorf("err = %v", err)
		}
		h.has(alice, bob, carol)
		h.logged("could not check whether a person has left GitHub", "github_user_id=103 github_login=carol")
		h.gh.askErr = nil
		h.check(time.Hour)
		h.has(alice, bob)
	})
	// Nobody else is asked about once GitHub allows no more calls.
	t.Run("no calls left", func(t *testing.T) {
		h := newHarness(t)
		h.gh.askErr = map[string]error{"carol": limited}
		if err := h.fails(0); !githubapp.IsRateLimited(err) {
			t.Errorf("err = %v", err)
		}
		h.has(everyone...)
		if !slices.Equal(h.gh.asked, []string{"carol"}) {
			t.Errorf("asked about %v", h.gh.asked)
		}
	})
	t.Run("the record cannot be read", func(t *testing.T) {
		h := newHarness(t)
		s := store.NewMemory()
		if _, err := s.Put(t.Context(), store.Record{Key: "people_check", Value: []byte(`"damaged"`)}); err != nil {
			t.Fatal(err)
		}
		if err := h.copy(records.New(s)).CheckGitHub(t.Context()); err == nil {
			t.Error("the check did not fail")
		}
	})
}

// The GitHub App is uninstalled from an organisation, or suspended there, while the
// check asks about its members, whom the list left out. They are not removed: the
// next check waits.
func TestOrganisationGoesDuringTheCheck(t *testing.T) {
	for name, leave := range map[string]func(*organisation){
		"uninstalled": func(o *organisation) { o.gone = true },
		"suspended":   func(o *organisation) { o.suspended = start },
		"renamed":     func(o *organisation) { o.login = "globex-new" },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.globex.hidden = []string{"bob"}
			h.gh.onMembers = func() {
				if h.gh.lists == 2 {
					leave(h.globex)
				}
			}
			if err := h.fails(0); !errors.Is(err, errChanged) {
				t.Errorf("err = %v", err)
			}
			h.has(alice, bob, carol, dave, erin)
			h.recorded(nil, 1, 2)
			h.gh.onMembers = nil
			h.check(time.Hour)
			if name == "renamed" {
				h.has(alice, bob)
				return
			}
			h.has(alice, bob, carol, dave, erin)
			h.recorded(away{2: time.Hour}, 1, 2)
		})
	}
}

// While one copy reads the lists, the other half finishes and a second copy does the
// whole check. Neither undoes what the other recorded, and nobody is removed twice.
func TestTwoCopies(t *testing.T) {
	h := newHarness(t)
	other := h.copy(h.db)
	chatDone := start.Add(time.Minute)
	h.gh.onMembers = func() {
		h.gh.onMembers = nil
		if err := h.update(t.Context(), func(c *records.PeopleCheck) { c.ChatFinishedAt = chatDone }); err != nil {
			t.Error(err)
		}
		if err := other.CheckGitHub(t.Context()); err != nil {
			t.Error(err)
		}
		h.clock = start.Add(time.Hour)
	}
	h.check(0)
	h.has(alice, bob)
	h.recorded(nil, 1, 2)
	if c := h.record(); !c.ChatFinishedAt.Equal(chatDone) || !c.GitHubFinishedAt.Equal(start.Add(time.Hour)) {
		t.Errorf("record %+v", c)
	}
	h.logged("asked=3 left=3", "asked=0 left=0")
}

// The change comes between the installations being read for a person and GitHub being
// asked about them, so the answer is the one for someone who is no member.
func TestOrganisationGoesDuringAQuestion(t *testing.T) {
	for name, leave := range map[string]func(*organisation){
		"uninstalled": func(o *organisation) { o.gone = true },
		"renamed":     func(o *organisation) { o.login = "globex-new" },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.globex.hidden = []string{"bob"}
			h.gh.onAsk = func() { leave(h.globex) }
			if err := h.fails(0); !errors.Is(err, errChanged) {
				t.Errorf("err = %v", err)
			}
			h.has(alice, bob, carol, dave, erin)
		})
	}
}

// conflicts is a store in which another writer comes first to the next write of the
// record.
type conflicts struct {
	store.Store
	first func()
}

func (s *conflicts) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if f := s.first; f != nil && r.Key == "people_check" {
		s.first = nil
		f()
	}
	return s.Store.Put(ctx, r)
}

// Two copies see at once that an organisation has gone. The time that the first of
// them noted stands, so the wait does not start again.
func TestTwoCopiesSeeAnOrganisationGo(t *testing.T) {
	h := newHarness(t)
	h.check(0)
	h.globex.gone = true
	c := h.record()
	m := store.NewMemory()
	db := records.New(m)
	s := &conflicts{Store: m}
	// The second store starts as the first one is.
	if _, err := db.SavePeopleCheck(t.Context(), records.PeopleCheck{GitHubFinishedAt: c.GitHubFinishedAt, Organizations: c.Organizations}); err != nil {
		t.Fatal(err)
	}
	h.clock = start.Add(day + time.Minute)
	other := h.copy(db)
	s.first = func() {
		h.clock = start.Add(day)
		if err := other.CheckGitHub(t.Context()); err != nil {
			t.Error(err)
		}
		h.clock = start.Add(day + 2*time.Minute)
	}
	late := h.copy(records.New(s))
	if err := late.CheckGitHub(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := db.PeopleCheck(t.Context())
	if err != nil || !got.GitHubFinishedAt.Equal(start.Add(day+2*time.Minute)) || !slices.Equal(got.Organizations, []records.CheckedOrganization{{ID: 1}, {ID: 2, AwaySince: start.Add(day)}}) {
		t.Errorf("record %+v, %v", got, err)
	}
}
