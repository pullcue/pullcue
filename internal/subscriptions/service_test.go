package subscriptions

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

var (
	ctx    = context.Background()
	dev    = chat.User{Tenant: "T1", ID: "U1"}
	other  = chat.User{Tenant: "T1", ID: "U2"}
	nobody = chat.User{Tenant: "T1", ID: "U3"}
	now    = time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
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
	mu       sync.Mutex
	installs map[string]int64
	repos    map[string]githubapp.Repository
	// perms is by "owner/name login". A pair not in it is not found.
	perms map[string]string
	// err fails every call.
	err error
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{
		installs: map[string]int64{"acme/api": 7, "acme/web": 7, "acme/secret": 7},
		repos: map[string]githubapp.Repository{
			"acme/api":    {ID: int64(api), FullName: "acme/api"},
			"acme/web":    {ID: int64(web), FullName: "acme/web"},
			"acme/secret": {ID: int64(secret), FullName: "acme/secret", Private: true},
			"acme/gone":   {ID: int64(gone), FullName: "acme/gone"},
		},
		perms: map[string]string{
			"acme/api octocat":    githubapp.PermissionWrite,
			"acme/web octocat":    githubapp.PermissionRead,
			"acme/secret octocat": githubapp.PermissionNone,
			"acme/api hubot":      githubapp.PermissionRead,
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

func (f *fakeGitHub) RepositoryInstallation(_ context.Context, owner, name string) (githubapp.Installation, bool, error) {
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

func (f *fakeGitHub) Permission(_ context.Context, _ int64, owner, name, login string) (string, error) {
	if err := f.failing(); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.perms[strings.ToLower(owner+"/"+name)+" "+login]
	if !ok {
		return "", &githubapp.Error{Status: http.StatusNotFound}
	}
	return p, nil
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
	// offer is a DM the fake sent, standing for an offer.
	offer chat.MessageRef
	log   *bytes.Buffer
}

// newFixture links dev to octocat, and other to hubot.
func newFixture(t *testing.T) fixture {
	t.Helper()
	return newFixtureOn(t, store.NewMemory())
}

func newFixtureOn(t *testing.T, st store.Store) fixture {
	t.Helper()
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
	sender := &chattest.Fake{}
	offer, err := sender.DM(ctx, dev, OfferMessage(records.PullRequest{Repository: "acme/api"}))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	svc := NewService(Deps{Records: db, GitHub: gh, Sender: sender, Now: func() time.Time { return now },
		Log: slog.New(slog.NewTextHandler(&buf, nil))})
	return fixture{svc: svc, db: db, gh: gh, sender: sender, offer: offer, log: &buf}
}

// seed stores records as they are, for dev unless they name a user.
func (fx fixture) seed(t *testing.T, subs ...records.Subscription) {
	t.Helper()
	for _, s := range subs {
		if s.User == (chat.User{}) {
			s.User = dev
		}
		if _, err := fx.db.CreateSubscription(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
}

func (fx fixture) record(t *testing.T, u chat.User, repo records.RepositoryID) (records.Subscription, bool) {
	t.Helper()
	s, found, err := fx.db.Subscription(ctx, u, repo)
	if err != nil {
		t.Fatal(err)
	}
	return s, found
}

// custom are settings other than the defaults.
func custom() records.SubscriptionSettings {
	return records.SubscriptionSettings{ChecksFailed: true, RequireLabels: []string{"frontend"},
		ExcludeLabels: []string{}, IgnoreChecks: []string{"lint"}, IgnoreWorkflows: []string{}}
}

// stored is settings as a record reads them back, with no nil lists.
func stored(s records.SubscriptionSettings) records.SubscriptionSettings {
	for _, l := range []*[]string{&s.RequireLabels, &s.ExcludeLabels, &s.IgnoreChecks, &s.IgnoreWorkflows} {
		if *l == nil {
			*l = []string{}
		}
	}
	return s
}

// fill seeds n subscribed records for dev in repositories the fake GitHub
// does not know, from ID 1000 on.
func (fx fixture) fill(t *testing.T, n int, state records.SubscriptionState) {
	t.Helper()
	for i := range n {
		fx.seed(t, records.Subscription{Repository: records.RepositoryID(1000 + i), RepositoryName: "acme/r", State: state})
	}
}

// same says whether a subscription returned is the one stored, comparing
// lists as stored.
func same(returned, rec records.Subscription) bool {
	returned.Settings = stored(returned.Settings)
	return reflect.DeepEqual(returned, rec)
}

func refusal(t *testing.T, err error) *Refusal {
	t.Helper()
	ref, ok := errors.AsType[*Refusal](err)
	if !ok {
		t.Fatalf("error %v, want a refusal", err)
	}
	return ref
}

func TestSubscribe(t *testing.T) {
	tests := []struct {
		name     string
		before   *records.Subscription
		settings records.SubscriptionSettings
	}{
		{name: "no record", settings: Defaults()},
		{name: "offered", before: &records.Subscription{State: records.SubscriptionOffered, Settings: custom()}, settings: Defaults()},
		{name: "declined", before: &records.Subscription{State: records.SubscriptionDeclined, Settings: custom()}, settings: Defaults()},
		{name: "subscribed already keeps its settings",
			before: &records.Subscription{State: records.SubscriptionSubscribed, Settings: custom()}, settings: custom()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			if tt.before != nil {
				b := *tt.before
				b.Repository, b.RepositoryName = api, "acme/old-name"
				fx.seed(t, b)
			}
			got, err := fx.svc.Subscribe(ctx, dev, api)
			if err != nil {
				t.Fatal(err)
			}
			rec, _ := fx.record(t, dev, api)
			if !same(got, rec) {
				t.Errorf("returned %+v, stored %+v", got, rec)
			}
			if rec.State != records.SubscriptionSubscribed || rec.RepositoryName != "acme/api" ||
				!reflect.DeepEqual(rec.Settings, stored(tt.settings)) || !rec.ChangedAt.Equal(now) {
				t.Errorf("stored %+v", rec)
			}
			if calls := fx.sender.CallsOf(chattest.OpEdit); len(calls) != 0 {
				t.Errorf("sent %v", calls)
			}
		})
	}
}

func TestSubscribeRefused(t *testing.T) {
	tests := []struct {
		name   string
		user   chat.User
		repo   records.RepositoryID
		before *records.Subscription
		reason Reason
		msg    string
	}{
		{name: "not linked", user: nobody, repo: api, reason: ReasonNotLinked, msg: msgNotLinked},
		{name: "cannot read", user: dev, repo: secret,
			before: &records.Subscription{Repository: secret, RepositoryName: "acme/secret", State: records.SubscriptionOffered},
			reason: ReasonRepository, msg: "Pull Cue can't find acme/secret, or your GitHub account can't read it."},
		{name: "another user's account cannot read it", user: other, repo: web,
			before: &records.Subscription{User: other, Repository: web, RepositoryName: "acme/web", State: records.SubscriptionOffered},
			reason: ReasonRepository, msg: "Pull Cue can't find acme/web, or your GitHub account can't read it."},
		{name: "not covered", user: dev, repo: gone,
			before: &records.Subscription{Repository: gone, RepositoryName: "acme/gone", State: records.SubscriptionOffered},
			reason: ReasonRepository, msg: "Pull Cue can't find acme/gone, or your GitHub account can't read it."},
		{name: "unknown and not recorded", user: dev, repo: 999,
			reason: ReasonRepository, msg: "Pull Cue can't find this repository, or your GitHub account can't read it."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			if tt.before != nil {
				fx.seed(t, *tt.before)
			}
			_, err := fx.svc.Subscribe(ctx, tt.user, tt.repo)
			ref := refusal(t, err)
			if ref.Reason != tt.reason || ref.Message != tt.msg {
				t.Errorf("refusal %+v", ref)
			}
			rec, found := fx.record(t, tt.user, tt.repo)
			if tt.before == nil && found {
				t.Errorf("stored %+v", rec)
			}
			if tt.before != nil && rec.State != tt.before.State {
				t.Errorf("state %s, want it unchanged", rec.State)
			}
		})
	}
}

func TestSubscribeGitHubFails(t *testing.T) {
	fx := newFixture(t)
	fx.gh.err = errors.New("GitHub is down")
	_, err := fx.svc.Subscribe(ctx, dev, api)
	if err == nil || errors.As(err, new(*Refusal)) {
		t.Fatalf("err = %v, want an error that is not a refusal", err)
	}
	fx.gh.err = context.DeadlineExceeded
	_, err = fx.svc.Subscribe(ctx, dev, api)
	if ref := refusal(t, err); ref.Message != msgTooSlow {
		t.Errorf("refusal %+v", ref)
	}
	if _, found := fx.record(t, dev, api); found {
		t.Error("a record was stored")
	}
}

func TestLimit(t *testing.T) {
	t.Run("the 51st is refused", func(t *testing.T) {
		fx := newFixture(t)
		fx.fill(t, Limit, records.SubscriptionSubscribed)
		fx.seed(t, records.Subscription{Repository: api, RepositoryName: "acme/api", State: records.SubscriptionOffered})
		_, err := fx.svc.Subscribe(ctx, dev, api)
		if ref := refusal(t, err); ref.Reason != ReasonLimit || ref.Message != MsgLimit {
			t.Errorf("refusal %+v", ref)
		}
		_, err = fx.svc.Save(ctx, dev, Edit{Repository: "acme/web", ReviewsComplete: true})
		if ref := refusal(t, err); ref.Reason != ReasonLimit {
			t.Errorf("refusal %+v", ref)
		}
		if rec, _ := fx.record(t, dev, api); rec.State != records.SubscriptionOffered {
			t.Errorf("state %s", rec.State)
		}
		if _, found := fx.record(t, dev, web); found {
			t.Error("acme/web was stored")
		}
	})
	t.Run("the 50th is allowed", func(t *testing.T) {
		fx := newFixture(t)
		fx.fill(t, Limit-1, records.SubscriptionSubscribed)
		if _, err := fx.svc.Subscribe(ctx, dev, api); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("offered and declined do not count", func(t *testing.T) {
		fx := newFixture(t)
		fx.fill(t, Limit, records.SubscriptionDeclined)
		fx.seed(t, records.Subscription{User: dev, Repository: 2000, State: records.SubscriptionOffered})
		if _, err := fx.svc.Subscribe(ctx, dev, api); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a subscription at the limit can be changed", func(t *testing.T) {
		fx := newFixture(t)
		fx.fill(t, Limit-1, records.SubscriptionSubscribed)
		fx.seed(t, records.Subscription{Repository: api, RepositoryName: "acme/api", State: records.SubscriptionSubscribed, Settings: Defaults()})
		if _, err := fx.svc.Subscribe(ctx, dev, api); err != nil {
			t.Fatal(err)
		}
		if _, err := fx.svc.Save(ctx, dev, Edit{RepositoryID: api, ChecksFailed: true}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("another user's subscriptions do not count", func(t *testing.T) {
		fx := newFixture(t)
		for i := range Limit {
			fx.seed(t, records.Subscription{User: other, Repository: records.RepositoryID(1000 + i), State: records.SubscriptionSubscribed})
		}
		if _, err := fx.svc.Subscribe(ctx, dev, api); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSaveTyped(t *testing.T) {
	fx := newFixture(t)
	fx.seed(t, records.Subscription{Repository: api, RepositoryName: "acme/api", State: records.SubscriptionDeclined, Settings: Defaults()})
	got, err := fx.svc.Save(ctx, dev, Edit{
		Repository:      "  ACME/Api ",
		ReviewsComplete: true,
		WorkflowFailed:  true,
		RequireLabels:   " frontend,, Frontend , needs review ",
		ExcludeLabels:   "wip",
		IgnoreChecks:    "test (ubuntu-latest, 1.27)\n\n  lint  \nLINT\n",
		IgnoreWorkflows: "deploy\r\nrelease",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := records.SubscriptionSettings{
		ReviewsComplete: true,
		WorkflowFailed:  true,
		RequireLabels:   []string{"frontend", "needs review"},
		ExcludeLabels:   []string{"wip"},
		IgnoreChecks:    []string{"test (ubuntu-latest, 1.27)", "lint"},
		IgnoreWorkflows: []string{"deploy", "release"},
	}
	rec, _ := fx.record(t, dev, api)
	if !same(got, rec) || rec.State != records.SubscriptionSubscribed || rec.RepositoryName != "acme/api" ||
		!reflect.DeepEqual(rec.Settings, want) {
		t.Errorf("returned %+v, stored %+v", got, rec)
	}
}

func TestSaveTypedAlreadySubscribed(t *testing.T) {
	fx := newFixture(t)
	fx.seed(t, records.Subscription{Repository: api, RepositoryName: "acme/api", State: records.SubscriptionSubscribed, Settings: custom()})
	before, _ := fx.record(t, dev, api)
	got, err := fx.svc.Save(ctx, dev, Edit{Repository: "acme/api", ReviewsComplete: true})
	if !errors.Is(err, ErrAlreadySubscribed) {
		t.Fatalf("err = %v", err)
	}
	after, _ := fx.record(t, dev, api)
	if !reflect.DeepEqual(got, before) || !reflect.DeepEqual(after, before) {
		t.Errorf("returned %+v, stored %+v, want %+v unchanged", got, after, before)
	}
}

func TestSaveTypedRefused(t *testing.T) {
	tests := []struct {
		typed  string
		reason Reason
		msg    string
	}{
		{"api", ReasonRepository, msgNotAName},
		{"", ReasonRepository, msgNotAName},
		{"acme/api/extra", ReasonRepository, msgNotAName},
		{"acme /api", ReasonRepository, msgNotAName},
		{"acme/no-such-repo", ReasonRepository, "Pull Cue can't find acme/no-such-repo, or your GitHub account can't read it."},
		{"acme/secret", ReasonRepository, "Pull Cue can't find acme/secret, or your GitHub account can't read it."},
		{"other/api", ReasonRepository, "Pull Cue can't find other/api, or your GitHub account can't read it."},
	}
	for _, tt := range tests {
		t.Run(tt.typed, func(t *testing.T) {
			fx := newFixture(t)
			_, err := fx.svc.Save(ctx, dev, Edit{Repository: tt.typed, ReviewsComplete: true})
			if ref := refusal(t, err); ref.Reason != tt.reason || ref.Message != tt.msg {
				t.Errorf("refusal %+v", ref)
			}
			if subs, _ := fx.db.UserSubscriptions(ctx, dev); len(subs) != 0 {
				t.Errorf("stored %+v", subs)
			}
		})
	}
	fx := newFixture(t)
	if _, err := fx.svc.Save(ctx, nobody, Edit{Repository: "acme/api"}); refusal(t, err).Reason != ReasonNotLinked {
		t.Errorf("err = %v", err)
	}
}

func TestSaveByIDFollowsRename(t *testing.T) {
	fx := newFixture(t)
	fx.seed(t, records.Subscription{Repository: api, RepositoryName: "acme/api", State: records.SubscriptionSubscribed, Settings: Defaults()})
	fx.gh.rename("acme/api", "acme/api-v2")
	// The repository typed is ignored when the form names one by its ID.
	got, err := fx.svc.Save(ctx, dev, Edit{RepositoryID: api, Repository: "acme/web", ChecksFailed: true, RequiredChecksOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	want := stored(records.SubscriptionSettings{ChecksFailed: true, RequiredChecksOnly: true})
	if got.Repository != api || got.RepositoryName != "acme/api-v2" || !reflect.DeepEqual(got.Settings, want) {
		t.Errorf("saved %+v", got)
	}
	if _, found := fx.record(t, dev, web); found {
		t.Error("acme/web was stored")
	}
}

func TestSaveFromOffer(t *testing.T) {
	fx := newFixture(t)
	fx.seed(t, records.Subscription{Repository: api, RepositoryName: "acme/api", State: records.SubscriptionOffered, Offer: fx.offer})
	got, err := fx.svc.Save(ctx, dev, Edit{RepositoryID: api, Offer: fx.offer, ReviewsComplete: true, IgnoreChecks: "lint"})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != records.SubscriptionSubscribed || !reflect.DeepEqual(got.Settings.IgnoreChecks, []string{"lint"}) {
		t.Errorf("saved %+v", got)
	}
	calls := fx.sender.CallsOf(chattest.OpEdit)
	if len(calls) != 1 || calls[0].Op != chattest.OpEdit || calls[0].Ref != fx.offer {
		t.Fatalf("calls %+v", calls)
	}
	if text := calls[0].Message.PlainText(); text != "Subscribed to acme/api. Change this on the App Home tab." ||
		len(calls[0].Message.Buttons) != 0 {
		t.Errorf("offer edited to %q with %d buttons", text, len(calls[0].Message.Buttons))
	}
}

func TestSaveFromOfferRefusedOrFailing(t *testing.T) {
	fx := newFixture(t)
	fx.fill(t, Limit, records.SubscriptionSubscribed)
	fx.seed(t, records.Subscription{Repository: api, RepositoryName: "acme/api", State: records.SubscriptionOffered, Offer: fx.offer})
	if _, err := fx.svc.Save(ctx, dev, Edit{RepositoryID: api, Offer: fx.offer}); refusal(t, err).Reason != ReasonLimit {
		t.Errorf("err = %v", err)
	}
	if calls := fx.sender.CallsOf(chattest.OpEdit); len(calls) != 0 {
		t.Errorf("the offer was edited: %+v", calls)
	}

	// A failed edit of the offer is logged: the subscription is saved.
	fx = newFixture(t)
	fx.seed(t, records.Subscription{Repository: api, RepositoryName: "acme/api", State: records.SubscriptionOffered, Offer: fx.offer})
	fx.sender.Fail(chattest.ErrRetryable)
	if _, err := fx.svc.Save(ctx, dev, Edit{RepositoryID: api, Offer: fx.offer}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := fx.record(t, dev, api); rec.State != records.SubscriptionSubscribed {
		t.Errorf("state %s", rec.State)
	}
	if !strings.Contains(fx.log.String(), "could not edit a subscription offer") {
		t.Errorf("log %s", fx.log)
	}
}

func TestDecline(t *testing.T) {
	for _, before := range []records.SubscriptionState{"", records.SubscriptionOffered, records.SubscriptionSubscribed, records.SubscriptionDeclined} {
		t.Run(string(before), func(t *testing.T) {
			fx := newFixture(t)
			settings := Defaults()
			if before != "" {
				settings = custom()
				fx.seed(t, records.Subscription{Repository: gone, RepositoryName: "acme/gone", State: before, Settings: settings})
			}
			// Nothing is checked, so a repository no installation covers
			// can be unsubscribed from, and an unlinked user can decline.
			for _, u := range []chat.User{dev} {
				got, err := fx.svc.Decline(ctx, u, gone)
				if err != nil {
					t.Fatal(err)
				}
				rec, _ := fx.record(t, u, gone)
				if !same(got, rec) || rec.State != records.SubscriptionDeclined ||
					!reflect.DeepEqual(rec.Settings, stored(settings)) {
					t.Errorf("returned %+v, stored %+v", got, rec)
				}
			}
		})
	}
	fx := newFixture(t)
	if _, err := fx.svc.Decline(ctx, nobody, api); err != nil {
		t.Errorf("declining while not linked: %v", err)
	}
}

func TestAnswerOffer(t *testing.T) {
	tests := []struct {
		name      string
		before    records.SubscriptionState
		subscribe bool
		state     records.SubscriptionState
		text      string
	}{
		{"subscribe", records.SubscriptionOffered, true, records.SubscriptionSubscribed,
			"Subscribed to acme/api. Change this on the App Home tab."},
		{"not this repository", records.SubscriptionOffered, false, records.SubscriptionDeclined,
			"Not subscribed to acme/api. Pull Cue won't offer it again. You can subscribe on the App Home tab."},
		{"subscribe after declining on the App Home tab", records.SubscriptionDeclined, true, records.SubscriptionSubscribed,
			"Subscribed to acme/api. Change this on the App Home tab."},
		{"decline after subscribing on the App Home tab", records.SubscriptionSubscribed, false, records.SubscriptionDeclined,
			"Not subscribed to acme/api. Pull Cue won't offer it again. You can subscribe on the App Home tab."},
		{"subscribe after the record was removed", "", true, records.SubscriptionSubscribed,
			"Subscribed to acme/api. Change this on the App Home tab."},
		{"decline after the record was removed", "", false, records.SubscriptionDeclined,
			"Not subscribed to this repository. Pull Cue won't offer it again. You can subscribe on the App Home tab."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			if tt.before != "" {
				fx.seed(t, records.Subscription{Repository: api, RepositoryName: "acme/api", State: tt.before, Settings: Defaults(), Offer: fx.offer})
			}
			if err := fx.svc.AnswerOffer(ctx, dev, fx.offer, api, tt.subscribe); err != nil {
				t.Fatal(err)
			}
			if rec, _ := fx.record(t, dev, api); rec.State != tt.state {
				t.Errorf("state %s, want %s", rec.State, tt.state)
			}
			calls := fx.sender.CallsOf(chattest.OpEdit)
			if len(calls) != 1 || calls[0].Op != chattest.OpEdit || calls[0].Ref != fx.offer {
				t.Fatalf("calls %+v", calls)
			}
			if got := calls[0].Message.PlainText(); got != tt.text || len(calls[0].Message.Buttons) != 0 {
				t.Errorf("offer edited to %q with %d buttons", got, len(calls[0].Message.Buttons))
			}
		})
	}
}

func TestAnswerOfferRefused(t *testing.T) {
	fx := newFixture(t)
	fx.fill(t, Limit, records.SubscriptionSubscribed)
	fx.seed(t, records.Subscription{Repository: api, RepositoryName: "acme/api", State: records.SubscriptionOffered, Offer: fx.offer})
	if err := fx.svc.AnswerOffer(ctx, dev, fx.offer, api, true); err != nil {
		t.Fatal(err)
	}
	if rec, _ := fx.record(t, dev, api); rec.State != records.SubscriptionOffered {
		t.Errorf("state %s", rec.State)
	}
	calls := fx.sender.CallsOf(chattest.OpEdit)
	if len(calls) != 1 || calls[0].Op != chattest.OpEdit {
		t.Fatalf("calls %+v", calls)
	}
	msg := calls[0].Message
	if got := msg.PlainText(); got != MsgLimit+"\nGet notifications about your PRs in acme/api?" {
		t.Errorf("offer edited to %q", got)
	}
	want := []chat.Button{
		{ID: ButtonSubscribe, Label: "Subscribe", Value: "100", Primary: true},
		{ID: ButtonCustomize, Label: "Customize…", Value: "100"},
		{ID: ButtonDecline, Label: "Not this repository", Value: "100"},
	}
	if !reflect.DeepEqual(msg.Buttons, want) {
		t.Errorf("buttons %+v", msg.Buttons)
	}

	// Once a place is free, Subscribe works.
	if _, err := fx.svc.Decline(ctx, dev, 1000); err != nil {
		t.Fatal(err)
	}
	if err := fx.svc.AnswerOffer(ctx, dev, fx.offer, api, true); err != nil {
		t.Fatal(err)
	}
	if rec, _ := fx.record(t, dev, api); rec.State != records.SubscriptionSubscribed {
		t.Errorf("state %s", rec.State)
	}
}

func TestAnswerOfferFails(t *testing.T) {
	fx := newFixture(t)
	fx.seed(t, records.Subscription{Repository: api, RepositoryName: "acme/api", State: records.SubscriptionOffered, Offer: fx.offer})
	fx.gh.err = errors.New("GitHub is down")
	if err := fx.svc.AnswerOffer(ctx, dev, fx.offer, api, true); err == nil {
		t.Error("no error")
	}
	if calls := fx.sender.CallsOf(chattest.OpEdit); len(calls) != 0 {
		t.Errorf("the offer was edited: %+v", calls)
	}
	fx.gh.err = nil
	fx.sender.Fail(chattest.ErrRetryable)
	if err := fx.svc.AnswerOffer(ctx, dev, fx.offer, api, false); err == nil {
		t.Error("no error when the edit failed")
	}
	if rec, _ := fx.record(t, dev, api); rec.State != records.SubscriptionDeclined {
		t.Errorf("state %s", rec.State)
	}
}

// conflictOnce changes a record under its writer the first time one is
// written over, as another copy of Pull Cue would.
type conflictOnce struct {
	store.Store
	mu   sync.Mutex
	done bool
	// meddle changes the stored record.
	meddle func()
}

func (c *conflictOnce) Put(ctx context.Context, r store.Record) (store.Version, error) {
	c.mu.Lock()
	first := !c.done && r.Version != ""
	if first {
		c.done = true
	}
	c.mu.Unlock()
	if first {
		c.meddle()
	}
	return c.Store.Put(ctx, r)
}

func TestVersionConflictTriesAgain(t *testing.T) {
	st := &conflictOnce{Store: store.NewMemory()}
	fx := newFixtureOn(t, st)
	fx.seed(t, records.Subscription{Repository: api, RepositoryName: "acme/api", State: records.SubscriptionOffered, Settings: Defaults()})
	st.meddle = func() {
		rec, _ := fx.record(t, dev, api)
		rec.State = records.SubscriptionSubscribed
		rec.Settings = custom()
		if _, err := fx.db.PutSubscription(ctx, rec); err != nil {
			t.Error(err)
		}
	}
	got, err := fx.svc.Decline(ctx, dev, api)
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := fx.record(t, dev, api)
	// The decline is applied to the record as the other writer left it.
	if got.State != records.SubscriptionDeclined || !same(got, rec) || !reflect.DeepEqual(rec.Settings, stored(custom())) {
		t.Errorf("returned %+v, stored %+v", got, rec)
	}
}

func TestList(t *testing.T) {
	fx := newFixture(t)
	fx.seed(t,
		records.Subscription{Repository: web, RepositoryName: "acme/web", State: records.SubscriptionSubscribed},
		records.Subscription{Repository: gone, RepositoryName: "acme/Gone", State: records.SubscriptionSubscribed},
		records.Subscription{Repository: 999, RepositoryName: "Acme/deleted", State: records.SubscriptionSubscribed},
		records.Subscription{Repository: api, RepositoryName: "acme/api", State: records.SubscriptionSubscribed},
		records.Subscription{Repository: secret, RepositoryName: "acme/secret", State: records.SubscriptionOffered},
		records.Subscription{Repository: 998, RepositoryName: "acme/declined", State: records.SubscriptionDeclined},
		records.Subscription{User: other, Repository: 997, RepositoryName: "acme/others", State: records.SubscriptionSubscribed},
	)
	got, err := fx.svc.List(ctx, dev)
	if err != nil {
		t.Fatal(err)
	}
	type entry struct {
		name      string
		available bool
	}
	var listed []entry
	for _, l := range got {
		listed = append(listed, entry{l.RepositoryName, l.Available})
	}
	want := []entry{{"acme/api", true}, {"Acme/deleted", false}, {"acme/Gone", false}, {"acme/web", true}}
	if !reflect.DeepEqual(listed, want) {
		t.Errorf("listed %v, want %v", listed, want)
	}

	// When GitHub cannot be asked, every repository is shown as available.
	fx.gh.err = errors.New("GitHub is down")
	got, err = fx.svc.List(ctx, dev)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range got {
		if !l.Available {
			t.Errorf("%s shown as not available", l.RepositoryName)
		}
	}
	if !strings.Contains(fx.log.String(), "showing them as available") {
		t.Errorf("log %s", fx.log)
	}

	none, err := fx.svc.List(ctx, nobody)
	if err != nil || len(none) != 0 {
		t.Errorf("List(nobody) = %v, %v", none, err)
	}
}

func TestEditOf(t *testing.T) {
	s := records.SubscriptionSettings{
		ReviewsComplete: true, RequiredChecksOnly: true,
		RequireLabels: []string{"a", "b c"}, ExcludeLabels: []string{"wip"},
		IgnoreChecks: []string{"test (ubuntu-latest, 1.27)", "lint"}, IgnoreWorkflows: []string{"deploy"},
	}
	e := EditOf(api, s)
	want := Edit{RepositoryID: api, ReviewsComplete: true, RequiredChecksOnly: true, RequireLabels: "a, b c", ExcludeLabels: "wip",
		IgnoreChecks: "test (ubuntu-latest, 1.27)\nlint", IgnoreWorkflows: "deploy"}
	if e != want {
		t.Errorf("EditOf = %+v", e)
	}
	if got := e.Settings(); !reflect.DeepEqual(got, s) {
		t.Errorf("Settings = %+v, want %+v", got, s)
	}
	if got := (Edit{}).Settings(); !reflect.DeepEqual(got, stored(records.SubscriptionSettings{})) {
		t.Errorf("empty Settings = %+v", got)
	}
}
