// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package settings

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/access"
	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/githubapp/githubtest"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// The people of the service's tests. aliceChat has alice linked and
// bobChat has bob, whose one readable repository is acme/api.
var (
	aliceChat = chat.User{Tenant: "T1", ID: "U1"}
	bobChat   = chat.User{Tenant: "T1", ID: "U2"}
	nobody    = chat.User{Tenant: "T1", ID: "U3"}
	bob       = Account{ID: 43, Login: "bob"}
)

// The repositories of the fake GitHub, by ID.
const (
	api    records.RepositoryID = 100
	web    records.RepositoryID = 101
	secret records.RepositoryID = 102
	gone   records.RepositoryID = 103
)

// fakeGitHub answers from maps keyed by lower-case names.
type fakeGitHub struct {
	*githubtest.Accounts
	mu       sync.Mutex
	installs map[string]int64
	repos    map[string]githubapp.Repository
	// perms is by "owner/name login". A pair not in it is not found.
	perms map[string]string
	// err fails every call.
	err error
	// limits are how long each search for an installation was given, or 0 if
	// it had no limit.
	limits []time.Duration
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{
		Accounts: githubtest.NewAccounts(map[string]int64{alice.Login: int64(alice.ID), bob.Login: int64(bob.ID), "alice-work": 44}),
		installs: map[string]int64{"acme/api": 7, "acme/web": 7, "acme/secret": 7},
		repos: map[string]githubapp.Repository{
			"acme/api":    {ID: int64(api), FullName: "acme/api"},
			"acme/web":    {ID: int64(web), FullName: "acme/web"},
			"acme/secret": {ID: int64(secret), FullName: "acme/secret", Private: true},
			"acme/gone":   {ID: int64(gone), FullName: "acme/gone"},
		},
		perms: map[string]string{
			"acme/api alice":    githubapp.PermissionWrite,
			"acme/web alice":    githubapp.PermissionRead,
			"acme/secret alice": githubapp.PermissionNone,
			"acme/api bob":      githubapp.PermissionRead,
		},
	}
}

func (f *fakeGitHub) failing() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *fakeGitHub) byID(id int64) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for key, r := range f.repos {
		if r.ID == id {
			return key, true
		}
	}
	return "", false
}

func (f *fakeGitHub) RepositoryInstallation(ctx context.Context, owner, name string) (githubapp.Installation, bool, error) {
	var limit time.Duration
	if d, ok := ctx.Deadline(); ok {
		limit = time.Until(d)
	}
	f.mu.Lock()
	f.limits = append(f.limits, limit)
	f.mu.Unlock()
	if err := f.failing(); err != nil {
		return githubapp.Installation{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.installs[strings.ToLower(owner+"/"+name)]
	return githubapp.Installation{ID: id}, ok, nil
}

func (f *fakeGitHub) RepositoryInstallationByID(ctx context.Context, id int64) (githubapp.Installation, bool, error) {
	key, ok := f.byID(id)
	if !ok {
		return githubapp.Installation{}, false, f.failing()
	}
	owner, name, _ := strings.Cut(key, "/")
	return f.RepositoryInstallation(ctx, owner, name)
}

func (f *fakeGitHub) Repository(_ context.Context, inst int64, owner, name string) (githubapp.Repository, bool, error) {
	if err := f.failing(); err != nil {
		return githubapp.Repository{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := strings.ToLower(owner + "/" + name)
	if f.installs[key] != inst {
		return githubapp.Repository{}, false, nil
	}
	r, ok := f.repos[key]
	return r, ok, nil
}

func (f *fakeGitHub) RepositoryByID(ctx context.Context, inst, id int64) (githubapp.Repository, bool, error) {
	key, ok := f.byID(id)
	if !ok {
		return githubapp.Repository{}, false, f.failing()
	}
	owner, name, _ := strings.Cut(key, "/")
	return f.Repository(ctx, inst, owner, name)
}

func (f *fakeGitHub) Permission(_ context.Context, _ int64, owner, name, login string) (string, int64, error) {
	if err := f.failing(); err != nil {
		return "", 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.perms[strings.ToLower(owner+"/"+name)+" "+login]
	if !ok {
		return "", 0, githubtest.NotFound()
	}
	id, err := f.ID(login)
	return p, id, err
}

func (f *fakeGitHub) Membership(context.Context, int64, string, string) (bool, int64, error) {
	return false, 0, errors.New("a subscription asked for a membership")
}

func (f *fakeGitHub) TeamMember(context.Context, int64, string, string, string) (bool, error) {
	return false, errors.New("a subscription asked for a team")
}

// rename gives a repository a new name, keeping its ID.
func (f *fakeGitHub) rename(from, to string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.repos[from]
	r.FullName = to
	delete(f.repos, from)
	f.repos[to] = r
	f.installs[to] = f.installs[from]
	delete(f.installs, from)
	for key, p := range f.perms {
		if login, ok := strings.CutPrefix(key, from+" "); ok {
			f.perms[to+" "+login] = p
		}
	}
}

type fixture struct {
	svc    *Service
	db     *records.DB
	gh     *fakeGitHub
	sender *chattest.Fake
	conn   *connections
	// offer is a DM the fake sent, standing for an offer to alice.
	offer chat.MessageRef
	log   *bytes.Buffer
}

// newFixture has alice and bob, each with the desk connected.
func newFixture(t *testing.T) fixture {
	t.Helper()
	return newFixtureOn(t, store.NewMemory())
}

func newFixtureOn(t *testing.T, st store.Store) fixture {
	t.Helper()
	db := records.New(st)
	for _, l := range []records.Link{
		{GitHubUserID: alice.ID, GitHubLogin: alice.Login, Chat: aliceChat, Source: records.SourceSelf},
		{GitHubUserID: bob.ID, GitHubLogin: bob.Login, Chat: bobChat, Source: records.SourceSelf},
	} {
		if _, _, err := db.PutLink(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	gh := newFakeGitHub()
	sender := &chattest.Fake{}
	offer, err := sender.DM(ctx, aliceChat, OfferMessage(alice.ID, records.PullRequest{Repository: "acme/api"}, site))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	conn := &connections{on: map[records.DeliveryName]bool{desk: true}}
	svc := NewService(Deps{Records: db, GitHub: gh, Sender: sender, Deliveries: conn.deliveries(), Now: func() time.Time { return now },
		Log: slog.New(slog.NewTextHandler(&buf, nil)), GitHubWeb: site})
	return fixture{svc: svc, db: db, gh: gh, sender: sender, conn: conn, offer: offer, log: &buf}
}

// seed stores records as they are, for alice unless they name a person.
func (fx fixture) seed(t *testing.T, repos ...records.PersonRepo) {
	t.Helper()
	for _, r := range repos {
		if r.Person == 0 {
			r.Person = alice.ID
		}
		mustRepo(t, fx.db, r)
	}
}

func (fx fixture) record(t *testing.T, a Account, repo records.RepositoryID) (records.PersonRepo, bool) {
	t.Helper()
	r, found, err := fx.db.PersonRepo(ctx, a.ID, repo)
	if err != nil {
		t.Fatal(err)
	}
	return r, found
}

// chosen is a repository with everything chosen for it that can be.
func chosen(state records.RepoState) records.PersonRepo {
	return records.PersonRepo{Person: alice.ID, Repository: api, RepositoryName: "acme/old-name", State: state,
		Offer:    "an offer",
		Silenced: []records.DeliveryName{desk},
		Boxes:    map[records.DeliveryName]records.Boxes{desk: {ChecksFailed: true, ReviewsComplete: false}},
		Filters: records.RepoFilters{RequireLabels: []string{"frontend"}, ExcludeLabels: []string{},
			IgnoreChecks: []string{"lint"}, IgnoreWorkflows: []string{}},
	}
}

// afresh says whether a record has what a repository starts with.
func afresh(r records.PersonRepo) bool {
	f := r.Filters
	return len(r.Silenced) == 0 && len(r.Boxes) == 0 && f.RequiredChecksOnly &&
		len(f.RequireLabels)+len(f.ExcludeLabels)+len(f.IgnoreChecks)+len(f.IgnoreWorkflows) == 0
}

// keeps says whether a record has everything chosen gives.
func keeps(r records.PersonRepo) bool {
	c := chosen(r.State)
	return r.Offer == c.Offer && slices.Equal(r.Silenced, c.Silenced) && reflect.DeepEqual(r.Boxes, c.Boxes) && reflect.DeepEqual(r.Filters, c.Filters)
}

// fill seeds n records for alice in repositories the fake GitHub does not
// know, from ID 1000 on.
func (fx fixture) fill(t *testing.T, n int, state records.RepoState) {
	t.Helper()
	for i := range n {
		fx.seed(t, records.PersonRepo{Repository: records.RepositoryID(1000 + i), RepositoryName: "acme/r", State: state})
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

func TestTurnOn(t *testing.T) {
	for _, before := range []records.RepoState{"", records.RepoOffered, records.RepoIgnored, records.RepoOn} {
		t.Run(string(before), func(t *testing.T) {
			fx := newFixture(t)
			if before != "" {
				fx.seed(t, chosen(before))
			}
			got, err := fx.svc.TurnOn(ctx, alice, api)
			if err != nil {
				t.Fatal(err)
			}
			rec, _ := fx.record(t, alice, api)
			if !reflect.DeepEqual(got, rec) {
				t.Errorf("returned %+v, stored %+v", got, rec)
			}
			if rec.State != records.RepoOn || rec.RepositoryName != "acme/api" || !rec.ChangedAt.Equal(now) {
				t.Errorf("stored %+v", rec)
			}
			// Only one that is on keeps what was chosen for it.
			if before != "" && rec.Offer != "an offer" {
				t.Error("the offer's reference was lost")
			}
			if before == records.RepoOn && !keeps(rec) || before != records.RepoOn && !afresh(rec) {
				t.Errorf("stored %+v", rec)
			}
			if people, err := fx.db.RepoPeople(ctx, api); err != nil || !slices.Equal(people, []records.GitHubUserID{alice.ID}) {
				t.Errorf("RepoPeople = %v, %v", people, err)
			}
		})
	}
}

func TestTurnOnRefused(t *testing.T) {
	offered := func(id records.RepositoryID, name string) *records.PersonRepo {
		return &records.PersonRepo{Repository: id, RepositoryName: name, State: records.RepoOffered}
	}
	tests := []struct {
		name   string
		who    Account
		repo   records.RepositoryID
		before *records.PersonRepo
		msg    string
	}{
		{"cannot read", alice, secret, offered(secret, "acme/secret"), "PullCue can't find acme/secret, or your GitHub account can't read it."},
		{"another account can", bob, web, offered(web, "acme/web"), "PullCue can't find acme/web, or your GitHub account can't read it."},
		{"not covered", alice, gone, offered(gone, "acme/gone"), "PullCue can't find acme/gone, or your GitHub account can't read it."},
		{"unknown and not recorded", alice, 999, nil, "PullCue can't find this repository, or your GitHub account can't read it."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			if tt.before != nil {
				tt.before.Person = tt.who.ID
				fx.seed(t, *tt.before)
			}
			_, err := fx.svc.TurnOn(ctx, tt.who, tt.repo)
			if ref := refusal(t, err); ref.Reason != ReasonRepository || ref.Message != tt.msg {
				t.Errorf("refusal %+v", ref)
			}
			rec, found := fx.record(t, tt.who, tt.repo)
			if found != (tt.before != nil) || found && rec.State != records.RepoOffered {
				t.Errorf("stored %+v, found %v", rec, found)
			}
		})
	}
}

func TestTurnOnGitHubFails(t *testing.T) {
	fx := newFixture(t)
	fx.gh.err = errors.New("GitHub is down")
	_, err := fx.svc.TurnOn(ctx, alice, api)
	if err == nil || errors.As(err, new(*Refusal)) {
		t.Fatalf("err = %v, want an error that is not a refusal", err)
	}
	fx.gh.err = context.DeadlineExceeded
	for name, op := range map[string]func() error{
		"turn on": func() error { _, err := fx.svc.TurnOn(ctx, alice, api); return err },
		"add":     func() error { _, err := fx.svc.Add(ctx, alice, "acme/api", Change{}); return err },
		"change":  func() error { _, err := fx.svc.ChangeRepository(ctx, alice, api, Change{}); return err },
	} {
		if ref := refusal(t, op()); ref.Reason != ReasonTooSlow || ref.Message != msgTooSlow {
			t.Errorf("%s: refusal %+v", name, ref)
		}
	}
	if _, found := fx.record(t, alice, api); found {
		t.Error("a record was stored")
	}
}

// alice has renamed her account, and someone else has the login she had.
func TestTurnOnForARenamedAccount(t *testing.T) {
	for _, tt := range []struct {
		name         string
		taker, owner string
		on           bool
	}{
		{"only the login's new owner can read it", githubapp.PermissionRead, githubapp.PermissionNone, false},
		{"only the account can read it", githubapp.PermissionNone, githubapp.PermissionRead, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			fx.gh.Set("alice-new", int64(alice.ID))
			fx.gh.Set("alice", 99)
			fx.gh.perms["acme/api alice"], fx.gh.perms["acme/api alice-new"] = tt.taker, tt.owner
			_, err := fx.svc.Add(ctx, alice, "acme/api", Change{})
			if tt.on && err != nil || !tt.on && err == nil {
				t.Errorf("error %v", err)
			}
			if _, on := fx.record(t, alice, api); on != tt.on {
				t.Errorf("a record: %v", on)
			}
			if l, _, _ := fx.db.Link(ctx, alice.ID); l.GitHubLogin != "alice-new" {
				t.Errorf("the link holds %q", l.GitHubLogin)
			}
		})
	}
}

// A form that runs out of time while the account is read by its ID still leaves
// the new login in the link, so the next try is as quick as any.
func TestRenamedAccountTooSlow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := newFixture(t)
		fx.gh.Set("alice-new", int64(alice.ID))
		fx.gh.perms["acme/api alice-new"] = githubapp.PermissionRead
		// The read has a limit of its own, which is longer.
		const read = CheckLimit + 5*time.Second
		fx.gh.OnRead(func() { time.Sleep(read) })
		_, err := fx.svc.Add(ctx, alice, "acme/api", Change{})
		if ref := refusal(t, err); ref.Reason != ReasonTooSlow {
			t.Errorf("refusal %+v", ref)
		}
		time.Sleep(read)
		synctest.Wait()
		l, _, _ := fx.db.Link(ctx, alice.ID)
		if l.GitHubLogin != "alice-new" {
			t.Fatalf("the link holds %q", l.GitHubLogin)
		}
		if _, err := fx.svc.Add(ctx, Account{ID: alice.ID, Login: l.GitHubLogin}, "acme/api", Change{}); err != nil {
			t.Error(err)
		}
		if n := fx.gh.Reads(); n != 1 {
			t.Errorf("%d reads by ID, want 1", n)
		}
	})
}

// Running out of time anywhere is the refusal that says so, whatever the
// error is.
func TestTooSlow(t *testing.T) {
	ops := map[string]func(context.Context, fixture) error{
		"turn on": func(ctx context.Context, fx fixture) error { _, err := fx.svc.TurnOn(ctx, alice, api); return err },
		"add": func(ctx context.Context, fx fixture) error {
			_, err := fx.svc.Add(ctx, alice, "acme/api", Change{})
			return err
		},
		"change": func(ctx context.Context, fx fixture) error {
			_, err := fx.svc.ChangeRepository(ctx, alice, api, Change{})
			return err
		},
	}
	for op, do := range ops {
		for _, key := range []string{"get people/42", "people/42", "get people_repos/42/100", "people_repos/42/", "people_repos/42/100"} {
			if op == "turn on" && strings.HasSuffix(key, "people/42") {
				continue // It does not read the person.
			}
			t.Run(op+", "+key, func(t *testing.T) {
				st := &hookStore{Store: store.NewMemory(), key: key, n: 1, hook: func() error { return context.DeadlineExceeded }}
				fx := newFixtureOn(t, st)
				if ref := refusal(t, do(ctx, fx)); st.hook != nil || ref.Reason != ReasonTooSlow || ref.Message != msgTooSlow {
					t.Errorf("refusal %+v", ref)
				}
			})
		}
		t.Run(op+", another error once the time is up", func(t *testing.T) {
			fx := newFixture(t)
			fx.gh.err = errors.New("the connection was closed")
			late, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
			defer cancel()
			if ref := refusal(t, do(late, fx)); ref.Reason != ReasonTooSlow {
				t.Errorf("refusal %+v", ref)
			}
		})
	}
}

// slowGitHub takes a time to answer each call, or never answers one with wait 0,
// as a call whose context ends does.
type slowGitHub struct {
	*fakeGitHub
	wait time.Duration
}

func (g slowGitHub) pause(ctx context.Context) error {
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

func (g slowGitHub) RepositoryInstallation(ctx context.Context, owner, name string) (githubapp.Installation, bool, error) {
	if err := g.pause(ctx); err != nil {
		return githubapp.Installation{}, false, err
	}
	return g.fakeGitHub.RepositoryInstallation(ctx, owner, name)
}

func (g slowGitHub) RepositoryInstallationByID(ctx context.Context, id int64) (githubapp.Installation, bool, error) {
	if err := g.pause(ctx); err != nil {
		return githubapp.Installation{}, false, err
	}
	return g.fakeGitHub.RepositoryInstallationByID(ctx, id)
}

func (g slowGitHub) Repository(ctx context.Context, inst int64, owner, name string) (githubapp.Repository, bool, error) {
	if err := g.pause(ctx); err != nil {
		return githubapp.Repository{}, false, err
	}
	return g.fakeGitHub.Repository(ctx, inst, owner, name)
}

func (g slowGitHub) RepositoryByID(ctx context.Context, inst, id int64) (githubapp.Repository, bool, error) {
	if err := g.pause(ctx); err != nil {
		return githubapp.Repository{}, false, err
	}
	return g.fakeGitHub.RepositoryByID(ctx, inst, id)
}

func (g slowGitHub) UserByID(ctx context.Context, inst, id int64) (githubapp.Account, bool, error) {
	if err := g.pause(ctx); err != nil {
		return githubapp.Account{}, false, err
	}
	return g.fakeGitHub.UserByID(ctx, inst, id)
}

func (g slowGitHub) Permission(ctx context.Context, inst int64, owner, name, login string) (string, int64, error) {
	if err := g.pause(ctx); err != nil {
		return "", 0, err
	}
	return g.fakeGitHub.Permission(ctx, inst, owner, name, login)
}

// With every call to GitHub taking 5 seconds, a repository is added and changed.
// When GitHub never answers, each ends at the limit with the refusal that says
// so, and the log says how long it took and what was being checked.
func TestASlowGitHub(t *testing.T) {
	for _, wait := range []time.Duration{5 * time.Second, 0} {
		t.Run(wait.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := newFixture(t)
				var buf strings.Builder
				fx.svc.log = slog.New(slog.NewTextHandler(&buf, nil))
				slow := slowGitHub{fakeGitHub: fx.gh, wait: wait}
				fx.svc.github, fx.svc.access = slow, access.NewChecker(slow)
				for name, do := range map[string]func() error{
					"add":    func() error { _, err := fx.svc.Add(ctx, alice, "acme/web", Change{}); return err },
					"change": func() error { _, err := fx.svc.ChangeRepository(ctx, alice, api, Change{}); return err },
				} {
					buf.Reset()
					start := time.Now()
					err := do()
					if wait != 0 {
						if err != nil {
							t.Errorf("%s: %v", name, err)
						}
						continue
					}
					if ref := refusal(t, err); ref.Reason != ReasonTooSlow || ref.Message != msgTooSlow {
						t.Errorf("%s: refusal %+v", name, ref)
					}
					if took := time.Since(start); took != CheckLimit {
						t.Errorf("%s took %v, want %v", name, took, CheckLimit)
					}
					if out := buf.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "duration=22s") || !strings.Contains(out, "checking ") {
						t.Errorf("%s: log %s", name, out)
					}
				}
			})
		})
	}
}

// How long GitHub is given. Turning on answers no form, and has the caller's
// limit, which is none here.
func TestTimeLimits(t *testing.T) {
	for _, tt := range []struct {
		name  string
		limit time.Duration
		do    func(fixture) error
	}{
		{"add", CheckLimit, func(fx fixture) error { _, err := fx.svc.Add(ctx, alice, "acme/web", Change{}); return err }},
		{"change", CheckLimit, func(fx fixture) error { _, err := fx.svc.ChangeRepository(ctx, alice, api, Change{}); return err }},
		{"read", availableLimit, func(fx fixture) error { _, err := fx.svc.Read(ctx, alice); return err }},
		{"turn on", 0, func(fx fixture) error { _, err := fx.svc.TurnOn(ctx, alice, api); return err }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			fx.seed(t, records.PersonRepo{Repository: api, RepositoryName: "acme/api", State: records.RepoOn})
			if err := tt.do(fx); err != nil {
				t.Fatal(err)
			}
			if len(fx.gh.limits) != 1 {
				t.Fatalf("GitHub was asked %d times", len(fx.gh.limits))
			}
			// A slow machine uses some of the limit before it asks.
			if got := fx.gh.limits[0]; got > tt.limit || tt.limit > 0 && got <= 0 {
				t.Errorf("GitHub was given %v, want at most %v", got, tt.limit)
			}
		})
	}
}

func TestLimit(t *testing.T) {
	t.Run("one more is refused", func(t *testing.T) {
		fx := newFixture(t)
		fx.fill(t, Limit, records.RepoOn)
		fx.seed(t, records.PersonRepo{Repository: api, RepositoryName: "acme/api", State: records.RepoIgnored})
		for name, op := range map[string]func() error{
			"turn on": func() error { _, err := fx.svc.TurnOn(ctx, alice, api); return err },
			"add":     func() error { _, err := fx.svc.Add(ctx, alice, "acme/web", Change{}); return err },
			"change":  func() error { _, err := fx.svc.ChangeRepository(ctx, alice, api, Change{}); return err },
		} {
			if ref := refusal(t, op()); ref.Reason != ReasonLimit || ref.Message != MsgLimit {
				t.Errorf("%s: refusal %+v", name, ref)
			}
		}
		if rec, _ := fx.record(t, alice, api); rec.State != records.RepoIgnored {
			t.Errorf("state %s", rec.State)
		}
		if _, found := fx.record(t, alice, web); found {
			t.Error("acme/web was stored")
		}
	})
	t.Run("the last is allowed, and can be changed", func(t *testing.T) {
		fx := newFixture(t)
		fx.fill(t, Limit-1, records.RepoOn)
		for range 2 {
			if _, err := fx.svc.TurnOn(ctx, alice, api); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := fx.svc.ChangeRepository(ctx, alice, api, Change{}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("only those that are on count", func(t *testing.T) {
		fx := newFixture(t)
		fx.fill(t, Limit, records.RepoIgnored)
		fx.seed(t, records.PersonRepo{Repository: 2000, State: records.RepoOffered})
		if _, err := fx.svc.TurnOn(ctx, alice, api); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("another account's do not count", func(t *testing.T) {
		fx := newFixture(t)
		fx.fill(t, Limit, records.RepoOn)
		if _, err := fx.svc.TurnOn(ctx, bob, api); err != nil {
			t.Fatal(err)
		}
	})
}

func TestAdd(t *testing.T) {
	for _, before := range []records.RepoState{"", records.RepoOffered, records.RepoIgnored} {
		t.Run(string(before), func(t *testing.T) {
			fx := newFixture(t)
			if before != "" {
				fx.seed(t, chosen(before))
			}
			got, err := fx.svc.Add(ctx, alice, "  ACME/Api ", Change{
				Set:             map[records.DeliveryName]records.Boxes{desk: {WorkflowFailed: false}},
				ExcludeLabels:   &[]string{"wip"},
				IgnoreChecks:    &[]string{"test (ubuntu-latest, 1.27)"},
				RequireLabels:   nil,
				IgnoreWorkflows: nil,
			})
			if err != nil {
				t.Fatal(err)
			}
			rec, _ := fx.record(t, alice, api)
			// Nothing chosen before is left.
			want := records.RepoFilters{RequiredChecksOnly: true, RequireLabels: []string{}, ExcludeLabels: []string{"wip"},
				IgnoreChecks: []string{"test (ubuntu-latest, 1.27)"}, IgnoreWorkflows: []string{}}
			if !reflect.DeepEqual(got, rec) || rec.State != records.RepoOn || rec.RepositoryName != "acme/api" ||
				len(rec.Silenced) != 0 || !reflect.DeepEqual(rec.Filters, want) ||
				!reflect.DeepEqual(rec.Boxes, map[records.DeliveryName]records.Boxes{desk: {WorkflowFailed: false}}) {
				t.Errorf("returned %+v, stored %+v", got, rec)
			}
		})
	}
}

func TestAddAlreadyOn(t *testing.T) {
	fx := newFixture(t)
	fx.seed(t, chosen(records.RepoOn))
	before, _ := fx.record(t, alice, api)
	got, err := fx.svc.Add(ctx, alice, "acme/api", Change{RequireLabels: &[]string{"other"}})
	if !errors.Is(err, ErrAlreadyOn) {
		t.Fatalf("err = %v", err)
	}
	after, _ := fx.record(t, alice, api)
	if !reflect.DeepEqual(got, before) || !reflect.DeepEqual(after, before) {
		t.Errorf("returned %+v, stored %+v, want %+v unchanged", got, after, before)
	}
}

func TestAddRefused(t *testing.T) {
	for _, tt := range []struct{ typed, msg string }{
		{"api", msgNotAName},
		{"", msgNotAName},
		{"acme/api/extra", msgNotAName},
		{"acme /api", msgNotAName},
		{"acme/no-such-repo", "PullCue can't find acme/no-such-repo, or your GitHub account can't read it."},
		{"acme/secret", "PullCue can't find acme/secret, or your GitHub account can't read it."},
		{"other/api", "PullCue can't find other/api, or your GitHub account can't read it."},
	} {
		t.Run(tt.typed, func(t *testing.T) {
			fx := newFixture(t)
			_, err := fx.svc.Add(ctx, alice, tt.typed, Change{})
			if ref := refusal(t, err); ref.Reason != ReasonRepository || ref.Message != tt.msg {
				t.Errorf("refusal %+v", ref)
			}
			if repos, _ := fx.db.PersonRepos(ctx, alice.ID); len(repos) != 0 {
				t.Errorf("stored %+v", repos)
			}
		})
	}
}

func TestChangeRepository(t *testing.T) {
	onlyRequired := true
	tests := []struct {
		name   string
		change Change
		want   func(*records.PersonRepo)
	}{
		{"nothing", Change{}, func(*records.PersonRepo) {}},
		{"a box set, to what it is by default", Change{Set: map[records.DeliveryName]records.Boxes{desk: {ChangesRequested: true}}},
			func(r *records.PersonRepo) { r.Boxes[desk][ChangesRequested] = true }},
		{"a box returned", Change{Follow: map[records.DeliveryName][]records.Kind{desk: {ChecksFailed}}},
			func(r *records.PersonRepo) { delete(r.Boxes[desk], ChecksFailed) }},
		{"a box both set and returned is returned", Change{Set: map[records.DeliveryName]records.Boxes{desk: {ChecksFailed: false}},
			Follow: map[records.DeliveryName][]records.Kind{desk: {ChecksFailed}}},
			func(r *records.PersonRepo) { delete(r.Boxes[desk], ChecksFailed) }},
		{"every box returned", Change{Follow: map[records.DeliveryName][]records.Kind{desk: Kinds()}},
			func(r *records.PersonRepo) { delete(r.Boxes, desk) }},
		{"one list emptied", Change{RequireLabels: &[]string{}},
			func(r *records.PersonRepo) { r.Filters.RequireLabels = []string{} }},
		{"every filter", Change{RequireLabels: &[]string{"a"}, ExcludeLabels: &[]string{"b"}, RequiredChecksOnly: &onlyRequired,
			IgnoreChecks: &[]string{"c"}, IgnoreWorkflows: &[]string{"d"}},
			func(r *records.PersonRepo) {
				r.Filters = records.RepoFilters{RequireLabels: []string{"a"}, ExcludeLabels: []string{"b"}, RequiredChecksOnly: true,
					IgnoreChecks: []string{"c"}, IgnoreWorkflows: []string{"d"}}
			}},
	}
	for _, tt := range tests {
		// One ignored while the form was open is turned on as it was.
		for _, state := range []records.RepoState{records.RepoOn, records.RepoIgnored} {
			t.Run(tt.name+", "+string(state), func(t *testing.T) {
				fx := newFixture(t)
				fx.seed(t, chosen(state))
				got, err := fx.svc.ChangeRepository(ctx, alice, api, tt.change)
				if err != nil {
					t.Fatal(err)
				}
				rec, _ := fx.record(t, alice, api)
				want := chosen(records.RepoOn)
				tt.want(&want)
				want.RepositoryName, want.ChangedAt, want.Version = "acme/api", now, rec.Version
				if !reflect.DeepEqual(got, rec) || !reflect.DeepEqual(rec, want) {
					t.Errorf("returned %+v\nstored   %+v\nwant     %+v", got, rec, want)
				}
			})
		}
	}
	// One whose record has gone, or that was only offered, starts afresh.
	for _, state := range []records.RepoState{"", records.RepoOffered} {
		fx := newFixture(t)
		if state != "" {
			fx.seed(t, chosen(state))
		}
		got, err := fx.svc.ChangeRepository(ctx, alice, api, Change{})
		if err != nil || got.State != records.RepoOn || !afresh(got) {
			t.Errorf("from %q: %+v, %v", state, got, err)
		}
	}
}

func TestChangeRepositoryFollowsRename(t *testing.T) {
	fx := newFixture(t)
	fx.seed(t, records.PersonRepo{Repository: api, RepositoryName: "acme/api", State: records.RepoOn})
	fx.gh.rename("acme/api", "acme/api-v2")
	got, err := fx.svc.ChangeRepository(ctx, alice, api, Change{})
	if err != nil || got.Repository != api || got.RepositoryName != "acme/api-v2" {
		t.Errorf("saved %+v, %v", got, err)
	}
}

// Boxes no screen could have shown are refused, and nothing is written.
func TestBoxesThatAreNotThere(t *testing.T) {
	for name, set := range map[string]map[records.DeliveryName]records.Boxes{
		"a delivery never connected": {pocket: {ChecksFailed: true}},
		"an unknown delivery":        {"moon": {ChecksFailed: true}},
		"an unknown kind":            {desk: {"eclipse": true}},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(t)
			fx.seed(t, chosen(records.RepoOn))
			before, _ := fx.record(t, alice, api)
			follow := map[records.DeliveryName][]records.Kind{}
			for d, b := range set {
				follow[d] = slices.Collect(maps.Keys(b))
			}
			_, errDefaults := fx.svc.ChangeDefaults(ctx, alice, set)
			_, errAdd := fx.svc.Add(ctx, alice, "acme/web", Change{Set: set})
			_, errSet := fx.svc.ChangeRepository(ctx, alice, api, Change{Set: set})
			_, errFollow := fx.svc.ChangeRepository(ctx, alice, api, Change{Follow: follow})
			for _, err := range []error{errDefaults, errAdd, errSet, errFollow} {
				if err == nil || errors.As(err, new(*Refusal)) {
					t.Errorf("err = %v", err)
				}
			}
			if rec, _ := fx.record(t, alice, api); !reflect.DeepEqual(rec, before) {
				t.Errorf("stored %+v", rec)
			}
			if _, found := fx.record(t, alice, web); found {
				t.Error("acme/web was stored")
			}
			if p, _, _ := fx.db.Person(ctx, alice.ID); !maps.Equal(p.Deliveries[desk].Defaults, firstBoxes) || len(p.Deliveries) != 1 {
				t.Errorf("the person is %+v", p)
			}
		})
	}
}

func TestIgnore(t *testing.T) {
	for _, before := range []records.RepoState{"", records.RepoOffered, records.RepoOn, records.RepoIgnored} {
		t.Run(string(before), func(t *testing.T) {
			// Nothing is checked, so one that GitHub cannot be asked about can
			// be removed.
			fx := newFixture(t)
			fx.gh.err = errors.New("GitHub is down")
			if before != "" {
				fx.seed(t, chosen(before))
			}
			got, err := fx.svc.Ignore(ctx, alice, api)
			if err != nil {
				t.Fatal(err)
			}
			rec, _ := fx.record(t, alice, api)
			if !reflect.DeepEqual(got, rec) || rec.State != records.RepoIgnored || !rec.ChangedAt.Equal(now) {
				t.Errorf("returned %+v, stored %+v", got, rec)
			}
			if before == "" && !afresh(rec) || before != "" && !keeps(rec) {
				t.Errorf("stored %+v", rec)
			}
			if people, err := fx.db.RepoPeople(ctx, api); err != nil || len(people) != 0 {
				t.Errorf("RepoPeople = %v, %v", people, err)
			}
		})
	}
}

func TestSilence(t *testing.T) {
	fx := newFixture(t)
	fx.conn.on[pocket] = true
	fx.seed(t, records.PersonRepo{Repository: api, RepositoryName: "acme/api", State: records.RepoOn,
		Boxes: map[records.DeliveryName]records.Boxes{desk: {ChecksFailed: true}}})
	for _, step := range []struct {
		d        records.DeliveryName
		silenced bool
		want     []records.DeliveryName
	}{
		{pocket, true, []records.DeliveryName{pocket}},
		{pocket, true, []records.DeliveryName{pocket}},
		{desk, true, []records.DeliveryName{pocket, desk}},
		{pocket, false, []records.DeliveryName{desk}},
		{pocket, false, []records.DeliveryName{desk}},
		{desk, false, []records.DeliveryName{}},
	} {
		got, err := fx.svc.Silence(ctx, alice, api, step.d, step.silenced)
		if err != nil {
			t.Fatal(err)
		}
		rec, _ := fx.record(t, alice, api)
		if !reflect.DeepEqual(got, rec) || !slices.Equal(rec.Silenced, step.want) || rec.State != records.RepoOn || !rec.Boxes[desk][ChecksFailed] {
			t.Errorf("after %s, %v: returned %+v, stored %+v", step.d, step.silenced, got, rec)
		}
	}
	if _, err := fx.svc.Silence(ctx, alice, api, "moon", true); err == nil {
		t.Error("an unknown delivery was silenced")
	}
}

func TestUseDefaults(t *testing.T) {
	fx := newFixture(t)
	fx.conn.on[pocket] = true
	fx.seed(t, records.PersonRepo{Repository: api, RepositoryName: "acme/api", State: records.RepoOn,
		Filters: records.RepoFilters{RequireLabels: []string{"frontend"}},
		Boxes:   map[records.DeliveryName]records.Boxes{desk: boxes(true, false, true, false), pocket: {ChecksFailed: false}}})
	for range 2 {
		got, err := fx.svc.UseDefaults(ctx, alice, api, desk)
		if err != nil {
			t.Fatal(err)
		}
		rec, _ := fx.record(t, alice, api)
		if !reflect.DeepEqual(got, rec) || rec.State != records.RepoOn || !slices.Equal(rec.Filters.RequireLabels, []string{"frontend"}) ||
			!reflect.DeepEqual(rec.Boxes, map[records.DeliveryName]records.Boxes{pocket: {ChecksFailed: false}}) {
			t.Errorf("returned %+v, stored %+v", got, rec)
		}
	}
}

// One that is not on is left as it is, so that the press of a button on a tab
// that is out of date does not turn it on.
func TestUseDefaultsNotOn(t *testing.T) {
	for _, state := range []records.RepoState{"", records.RepoOffered, records.RepoIgnored} {
		fx := newFixture(t)
		if state != "" {
			fx.seed(t, chosen(state))
		}
		before, _ := fx.record(t, alice, api)
		if _, err := fx.svc.UseDefaults(ctx, alice, api, desk); !errors.Is(err, ErrNotOn) {
			t.Errorf("from %q: err = %v", state, err)
		}
		if after, _ := fx.record(t, alice, api); !reflect.DeepEqual(after, before) {
			t.Errorf("from %q: stored %+v", state, after)
		}
	}
}

func TestSilenceNotOn(t *testing.T) {
	for _, state := range []records.RepoState{"", records.RepoOffered, records.RepoIgnored} {
		fx := newFixture(t)
		if state != "" {
			fx.seed(t, chosen(state))
		}
		before, _ := fx.record(t, alice, api)
		if _, err := fx.svc.Silence(ctx, alice, api, desk, false); !errors.Is(err, ErrNotOn) {
			t.Errorf("from %q: err = %v", state, err)
		}
		if after, _ := fx.record(t, alice, api); !reflect.DeepEqual(after, before) {
			t.Errorf("from %q: stored %+v", state, after)
		}
	}
}

func TestChangeDefaults(t *testing.T) {
	fx := newFixture(t)
	fx.conn.on[pocket] = true
	fx.seed(t, records.PersonRepo{Repository: api, RepositoryName: "acme/api", State: records.RepoOn,
		Boxes: map[records.DeliveryName]records.Boxes{desk: {ReviewsComplete: true}}})

	if p, err := fx.svc.Read(ctx, alice); err != nil || !p.Person.ChangedAt.Equal(now) {
		t.Fatalf("Read = %+v, %v", p, err)
	}

	// Only the boxes named change, on the delivery named.
	fx.svc.now = func() time.Time { return later }
	got, err := fx.svc.ChangeDefaults(ctx, alice, map[records.DeliveryName]records.Boxes{desk: {ReviewsComplete: false, ChecksFailed: true}})
	if err != nil {
		t.Fatal(err)
	}
	p, _, _ := fx.db.Person(ctx, alice.ID)
	if !reflect.DeepEqual(got, p) || !maps.Equal(p.Deliveries[desk].Defaults, boxes(false, true, true, true)) ||
		!maps.Equal(p.Deliveries[pocket].Defaults, firstBoxes) || !p.ChangedAt.Equal(later) {
		t.Errorf("returned %+v, stored %+v", got, p)
	}
	// A box set for a repository stays, and the others follow.
	r, _ := fx.record(t, alice, api)
	if want := []Box{{Kind: ReviewsComplete, On: true, Set: true}, {Kind: ChangesRequested, On: true}, {Kind: ChecksFailed, On: true},
		{Kind: WorkflowFailed, On: true}}; !reflect.DeepEqual(Boxes(p, r, desk), want) {
		t.Errorf("boxes %+v", Boxes(p, r, desk))
	}

	// The login is written as it is now.
	renamed := alice
	renamed.Login = "renamed"
	if p, err := fx.svc.ChangeDefaults(ctx, renamed, map[records.DeliveryName]records.Boxes{desk: {ReviewsComplete: false}}); err != nil || p.Login != "renamed" {
		t.Errorf("after a rename: %+v, %v", p, err)
	}
	p, _, _ = fx.db.Person(ctx, alice.ID)

	// Naming nothing writes nothing, even for someone with no settings.
	if again, err := fx.svc.ChangeDefaults(ctx, alice, nil); err != nil || !reflect.DeepEqual(again, p) {
		t.Errorf("ChangeDefaults of nothing = %+v, %v", again, err)
	}
	fx.conn.on = map[records.DeliveryName]bool{}
	if p, err := fx.svc.ChangeDefaults(ctx, bob, nil); err != nil || p.ID != bob.ID {
		t.Errorf("ChangeDefaults of nothing = %+v, %v", p, err)
	}
	if _, found, _ := fx.db.Person(ctx, bob.ID); found {
		t.Error("a person with nothing connected was stored")
	}
}

func TestAccounts(t *testing.T) {
	fx := newFixture(t)
	if _, _, err := fx.db.PutLink(ctx, records.Link{GitHubUserID: 44, GitHubLogin: "alice-work", Chat: aliceChat, Source: records.SourceSelf}); err != nil {
		t.Fatal(err)
	}
	work := Account{ID: 44, Login: "alice-work"}
	if got, err := fx.svc.Accounts(ctx, aliceChat); err != nil || !slices.Equal(got, []Account{alice, work}) {
		t.Errorf("Accounts = %v, %v", got, err)
	}
	if got, err := fx.svc.Accounts(ctx, nobody); err != nil || len(got) != 0 {
		t.Errorf("Accounts(nobody) = %v, %v", got, err)
	}
	for _, a := range []Account{alice, work} {
		if got, err := fx.svc.AccountOf(ctx, aliceChat, a.ID); err != nil || got != a {
			t.Errorf("AccountOf(%d) = %v, %v", a.ID, got, err)
		}
	}
	for _, c := range []struct {
		user chat.User
		id   records.GitHubUserID
	}{{aliceChat, bob.ID}, {nobody, alice.ID}, {aliceChat, 0}, {chat.User{Tenant: "T2", ID: "U1"}, alice.ID}} {
		got, err := fx.svc.AccountOf(ctx, c.user, c.id)
		if ref := refusal(t, err); ref.Reason != ReasonNotLinked || ref.Message != msgNotLinked || got != (Account{}) {
			t.Errorf("AccountOf(%v, %d) = %v, %+v", c.user, c.id, got, ref)
		}
	}
}

func TestAnswerOffer(t *testing.T) {
	tests := []struct {
		name   string
		before records.RepoState
		on     bool
		state  records.RepoState
		text   string
	}{
		{"subscribe", records.RepoOffered, true, records.RepoOn, subscribedText},
		{"ignore repository", records.RepoOffered, false, records.RepoIgnored, ignoredText},
		{"subscribe after ignoring it elsewhere", records.RepoIgnored, true, records.RepoOn, subscribedText},
		{"ignore after turning it on elsewhere", records.RepoOn, false, records.RepoIgnored, ignoredText},
		{"subscribe after the record was removed", "", true, records.RepoOn, subscribedText},
		{"ignore after the record was removed", "", false, records.RepoIgnored,
			"Repository ignored\nYou will receive no notifications for your PRs in this repository. You can subscribe in the App Home tab"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			if tt.before != "" {
				fx.seed(t, records.PersonRepo{Repository: api, RepositoryName: "acme/api", State: tt.before, Offer: fx.offer})
			}
			if err := fx.svc.AnswerOffer(ctx, aliceChat, fx.offer, alice.ID, api, tt.on); err != nil {
				t.Fatal(err)
			}
			if rec, _ := fx.record(t, alice, api); rec.State != tt.state {
				t.Errorf("state %s, want %s", rec.State, tt.state)
			}
			calls := fx.sender.CallsOf(chattest.OpEdit)
			if len(calls) != 1 || calls[0].Ref != fx.offer {
				t.Fatalf("calls %+v", calls)
			}
			m := calls[0].Message
			if got := m.PlainText(); got != tt.text || len(m.Buttons) != 0 || m.Card == nil || m.Card.Icon != "" {
				t.Errorf("offer edited to %q with %d buttons, card %+v", got, len(m.Buttons), m.Card)
			}
			// The ignored repository links to GitHub.
			if tt.state == records.RepoIgnored && tt.before != "" &&
				!reflect.DeepEqual(m.Card.Title[1], chat.Link("https://github.com/acme/api", "acme/api")) {
				t.Errorf("title %+v", m.Card.Title)
			}
		})
	}
}

func TestAnswerOfferRefused(t *testing.T) {
	fx := newFixture(t)
	fx.fill(t, Limit, records.RepoOn)
	fx.seed(t, records.PersonRepo{Repository: api, RepositoryName: "acme/api", State: records.RepoOffered, Offer: fx.offer})
	if err := fx.svc.AnswerOffer(ctx, aliceChat, fx.offer, alice.ID, api, true); err != nil {
		t.Fatal(err)
	}
	if rec, _ := fx.record(t, alice, api); rec.State != records.RepoOffered {
		t.Errorf("state %s", rec.State)
	}
	calls := fx.sender.CallsOf(chattest.OpEdit)
	if len(calls) != 1 {
		t.Fatalf("calls %+v", calls)
	}
	msg := calls[0].Message
	if got := msg.PlainText(); got != offerTitle+"\n"+offerAsk+"\n\n"+offerLimitText {
		t.Errorf("offer edited to %q", got)
	}
	if msg.Card == nil || msg.Card.Icon != chat.IconSubscribe || !reflect.DeepEqual(msg.Buttons, offerButtonsWant) {
		t.Errorf("offer edited to %+v", msg)
	}

	// Once a place is free, Subscribe works.
	if _, err := fx.svc.Ignore(ctx, alice, 1000); err != nil {
		t.Fatal(err)
	}
	if err := fx.svc.AnswerOffer(ctx, aliceChat, fx.offer, alice.ID, api, true); err != nil {
		t.Fatal(err)
	}
	if rec, _ := fx.record(t, alice, api); rec.State != records.RepoOn {
		t.Errorf("state %s", rec.State)
	}
}

// Neither button does anything for an account that is not linked to the user
// who pressed. The offer names the repository only if it is the message that
// offered it to that account.
func TestAnswerOfferForAnotherAccount(t *testing.T) {
	const why = "However, you will need to link your GitHub account first, so that PullCue can check that you can read this repository."
	for _, on := range []bool{true, false} {
		fx := newFixture(t)
		fx.seed(t, records.PersonRepo{Repository: api, RepositoryName: "acme/api", State: records.RepoOffered, Offer: fx.offer})
		other, err := fx.sender.DM(ctx, bobChat, chat.Message{})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			user  chat.User
			offer chat.MessageRef
			want  string
		}{
			{nobody, fx.offer, offerTitle + "\n" + offerAsk + "\n\n" + why},
			{bobChat, other, "Subscribe to this repository?\n" + strings.ReplaceAll(offerAsk, "acme/api", "this repository") + "\n\n" + why},
		} {
			if err := fx.svc.AnswerOffer(ctx, c.user, c.offer, alice.ID, api, on); err != nil {
				t.Fatal(err)
			}
			calls := fx.sender.CallsOf(chattest.OpEdit)
			last := calls[len(calls)-1]
			if got := last.Message.PlainText(); last.Ref != c.offer || got != c.want || !reflect.DeepEqual(last.Message.Buttons, offerButtonsWant) {
				t.Errorf("%v edited to %q", last.Ref, got)
			}
		}
		if rec, _ := fx.record(t, alice, api); rec.State != records.RepoOffered {
			t.Errorf("state %s", rec.State)
		}
	}
}

func TestAnswerOfferWithNoMessage(t *testing.T) {
	fx := newFixture(t)
	for _, user := range []chat.User{nobody, aliceChat} {
		if err := fx.svc.AnswerOffer(ctx, user, "", alice.ID, api, true); err != nil {
			t.Fatal(err)
		}
	}
	if rec, _ := fx.record(t, alice, api); rec.State != records.RepoOn {
		t.Errorf("state %s", rec.State)
	}
	if calls := fx.sender.CallsOf(chattest.OpEdit); len(calls) != 0 {
		t.Errorf("edited %+v", calls)
	}
}

func TestAnswerOfferFails(t *testing.T) {
	fx := newFixture(t)
	fx.seed(t, records.PersonRepo{Repository: api, RepositoryName: "acme/api", State: records.RepoOffered, Offer: fx.offer})
	fx.gh.err = errors.New("GitHub is down")
	if err := fx.svc.AnswerOffer(ctx, aliceChat, fx.offer, alice.ID, api, true); err == nil {
		t.Error("no error")
	}
	if calls := fx.sender.CallsOf(chattest.OpEdit); len(calls) != 0 {
		t.Errorf("the offer was edited: %+v", calls)
	}
	fx.gh.err = nil
	fx.sender.Fail(chattest.ErrRetryable)
	if err := fx.svc.AnswerOffer(ctx, aliceChat, fx.offer, alice.ID, api, false); err == nil {
		t.Error("no error when the edit failed")
	}
	if rec, _ := fx.record(t, alice, api); rec.State != records.RepoIgnored {
		t.Errorf("state %s", rec.State)
	}
}

// Two changes made at the same moment both land, whichever is written first.
func TestTwoChangesAtOnce(t *testing.T) {
	set := func(k records.Kind, on bool) map[records.DeliveryName]records.Boxes {
		return map[records.DeliveryName]records.Boxes{desk: {k: on}}
	}
	t.Run("a repository", func(t *testing.T) {
		st := &hookStore{Store: store.NewMemory(), key: "people_repos/42/100", n: 2}
		fx := newFixtureOn(t, st)
		st.hook = func() error {
			_, err := fx.svc.ChangeRepository(ctx, alice, api, Change{Set: set(ReviewsComplete, false)})
			return err
		}
		fx.seed(t, records.PersonRepo{Repository: api, RepositoryName: "acme/api", State: records.RepoOn})
		got, err := fx.svc.ChangeRepository(ctx, alice, api, Change{Set: set(ChecksFailed, true), RequireLabels: &[]string{"a"}})
		if err != nil {
			t.Fatal(err)
		}
		rec, _ := fx.record(t, alice, api)
		if st.hook != nil || !reflect.DeepEqual(got, rec) || !slices.Equal(rec.Filters.RequireLabels, []string{"a"}) ||
			!maps.Equal(rec.Boxes[desk], records.Boxes{ReviewsComplete: false, ChecksFailed: true}) {
			t.Errorf("returned %+v, stored %+v", got, rec)
		}
	})
	t.Run("the defaults", func(t *testing.T) {
		st := &hookStore{Store: store.NewMemory(), key: "people/42", n: 2}
		fx := newFixtureOn(t, st)
		st.hook = func() error {
			_, err := fx.svc.ChangeDefaults(ctx, alice, set(ReviewsComplete, false))
			return err
		}
		got, err := fx.svc.ChangeDefaults(ctx, alice, set(ChecksFailed, true))
		if err != nil {
			t.Fatal(err)
		}
		if st.hook != nil || !maps.Equal(got.Deliveries[desk].Defaults, boxes(false, true, true, true)) {
			t.Errorf("saved %+v", got)
		}
	})
	t.Run("a new repository", func(t *testing.T) {
		st := &hookStore{Store: store.NewMemory(), key: "people_repos/42/100", n: 1}
		fx := newFixtureOn(t, st)
		st.hook = func() error {
			_, err := fx.svc.Add(ctx, alice, "acme/api", Change{RequireLabels: &[]string{"first"}})
			return err
		}
		got, err := fx.svc.Add(ctx, alice, "acme/api", Change{RequireLabels: &[]string{"second"}})
		if st.hook != nil || !errors.Is(err, ErrAlreadyOn) || !slices.Equal(got.Filters.RequireLabels, []string{"first"}) {
			t.Errorf("Add = %+v, %v", got, err)
		}
	})
}

func TestChangesGiveUp(t *testing.T) {
	mem := store.NewMemory()
	fx := newFixtureOn(t, mem)
	fx.seed(t, records.PersonRepo{Repository: api, RepositoryName: "acme/api", State: records.RepoOn})
	if _, err := fx.svc.Read(ctx, alice); err != nil {
		t.Fatal(err)
	}
	busyRepo, busyPerson := &busyStore{Store: mem, key: "people_repos/42/100"}, &busyStore{Store: mem, key: "people/42"}
	if _, err := newFixtureOn(t, busyRepo).svc.Ignore(ctx, alice, api); !errors.Is(err, records.ErrConflict) || busyRepo.writes != maxTries {
		t.Errorf("Ignore = %v after %d tries", err, busyRepo.writes)
	}
	_, err := newFixtureOn(t, busyPerson).svc.ChangeDefaults(ctx, alice, map[records.DeliveryName]records.Boxes{desk: {ChecksFailed: true}})
	if !errors.Is(err, records.ErrConflict) || busyPerson.writes != maxTries {
		t.Errorf("ChangeDefaults = %v after %d tries", err, busyPerson.writes)
	}
}

func TestRead(t *testing.T) {
	fx := newFixture(t)
	fx.seed(t,
		records.PersonRepo{Repository: web, RepositoryName: "acme/web", State: records.RepoOn,
			Boxes: map[records.DeliveryName]records.Boxes{desk: {ChecksFailed: true}}},
		records.PersonRepo{Repository: gone, RepositoryName: "acme/Gone", State: records.RepoOn},
		records.PersonRepo{Repository: 999, RepositoryName: "Acme/deleted", State: records.RepoOn},
		records.PersonRepo{Repository: api, RepositoryName: "acme/api", State: records.RepoOn},
		records.PersonRepo{Repository: secret, RepositoryName: "acme/secret", State: records.RepoOffered},
		records.PersonRepo{Repository: 998, RepositoryName: "acme/ignored", State: records.RepoIgnored},
		records.PersonRepo{Person: bob.ID, Repository: 997, RepositoryName: "acme/others", State: records.RepoOn},
	)
	got, err := fx.svc.Read(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	type entry struct {
		name      string
		state     records.RepoState
		available bool
	}
	var listed []entry
	for _, r := range got.Repositories {
		listed = append(listed, entry{r.RepositoryName, r.State, r.Available})
	}
	// GitHub is asked only about those that are on.
	want := []entry{{"acme/api", records.RepoOn, true}, {"Acme/deleted", records.RepoOn, false}, {"acme/Gone", records.RepoOn, false},
		{"acme/ignored", records.RepoIgnored, true}, {"acme/secret", records.RepoOffered, true}, {"acme/web", records.RepoOn, true}}
	if !slices.Equal(listed, want) {
		t.Errorf("listed %v, want %v", listed, want)
	}

	// The person, with the delivery that reading added.
	if p, _, _ := fx.db.Person(ctx, alice.ID); !reflect.DeepEqual(got.Person, p) || p.Login != "alice" {
		t.Errorf("person %+v, stored %+v", got.Person, p)
	}
	defaults := []Box{{Kind: ReviewsComplete, On: true}, {Kind: ChangesRequested, On: true}, {Kind: ChecksFailed}, {Kind: WorkflowFailed, On: true}}
	if len(got.Deliveries) != 2 {
		t.Fatalf("deliveries %+v", got.Deliveries)
	}
	if d := got.Deliveries[0]; d.Name != desk || !d.On || !reflect.DeepEqual(d.Defaults, defaults) {
		t.Errorf("the first delivery is %+v", d)
	}
	if d := got.Deliveries[1]; d.Name != pocket || d.On || d.Defaults != nil {
		t.Errorf("the second delivery is %+v", d)
	}
	set := slices.Clone(defaults)
	set[2] = Box{Kind: ChecksFailed, On: true, Set: true}
	for i, want := range map[int][]Box{0: defaults, 5: set} {
		if r := got.Repositories[i]; !reflect.DeepEqual(r.Results, map[records.DeliveryName][]Box{desk: want}) {
			t.Errorf("%s has %+v", r.RepositoryName, r.Results)
		}
	}

	// A delivery that is not connected now keeps its boxes.
	fx.conn.on = map[records.DeliveryName]bool{pocket: true}
	if got, err = fx.svc.Read(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if a, b := got.Deliveries[0], got.Deliveries[1]; a.On || !b.On || !reflect.DeepEqual(a.Defaults, defaults) || !reflect.DeepEqual(b.Defaults, defaults) {
		t.Errorf("deliveries %+v", got.Deliveries)
	}

	// When GitHub cannot be asked, every repository is shown as available.
	fx.gh.err = errors.New("GitHub is down")
	if got, err = fx.svc.Read(ctx, alice); err != nil {
		t.Fatal(err)
	}
	for _, r := range got.Repositories {
		if !r.Available {
			t.Errorf("%s shown as not available", r.RepositoryName)
		}
	}
	if !strings.Contains(fx.log.String(), "showing them as available") {
		t.Errorf("log %s", fx.log)
	}

	// Someone with nothing connected and nothing chosen.
	fx.conn.on = map[records.DeliveryName]bool{}
	none, err := fx.svc.Read(ctx, Account{ID: 50, Login: "carol"})
	if err != nil || len(none.Repositories) != 0 || len(none.Deliveries) != 2 || none.Deliveries[0].Defaults != nil {
		t.Errorf("Read(carol) = %+v, %v", none, err)
	}
	fx.conn.err = errors.New("cannot tell")
	if _, err := fx.svc.Read(ctx, alice); !errors.Is(err, fx.conn.err) {
		t.Errorf("err = %v", err)
	}
}

func TestReadRepository(t *testing.T) {
	fx := newFixture(t)
	fx.seed(t, chosen(records.RepoOn), records.PersonRepo{Repository: web, RepositoryName: "acme/web", State: records.RepoIgnored})
	all, err := fx.svc.Read(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	fx.gh.limits = nil
	for _, want := range []struct {
		repo  records.RepositoryID
		repos []Repository
	}{{api, all.Repositories[:1]}, {web, all.Repositories[1:]}, {999, nil}, {0, nil}} {
		got, err := fx.svc.ReadRepository(ctx, alice, want.repo)
		if err != nil || !reflect.DeepEqual(got.Person, all.Person) || len(got.Deliveries) != 2 ||
			!reflect.DeepEqual(got.Deliveries[0].Defaults, all.Deliveries[0].Defaults) || !reflect.DeepEqual(got.Repositories, want.repos) {
			t.Errorf("ReadRepository(%d) = %+v, %v", want.repo, got, err)
		}
	}
	if len(fx.gh.limits) != 0 {
		t.Errorf("GitHub was asked %d times", len(fx.gh.limits))
	}
}

func TestParse(t *testing.T) {
	if got, want := ParseLabels(" frontend,, Frontend , needs review "), []string{"frontend", "needs review"}; !slices.Equal(got, want) {
		t.Errorf("ParseLabels = %q", got)
	}
	if got, want := ParseNames("test (ubuntu-latest, 1.27)\n\n  lint  \r\nLINT\n"), []string{"test (ubuntu-latest, 1.27)", "lint"}; !slices.Equal(got, want) {
		t.Errorf("ParseNames = %q", got)
	}
	if got := ParseLabels(""); got == nil || len(got) != 0 {
		t.Errorf("ParseLabels of nothing = %#v", got)
	}
}
