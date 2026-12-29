// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package peopleleft

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/rules"
	"github.com/pullcue/pullcue/internal/store"
)

// answer is what the chat platform says about one user.
type answer struct {
	account chat.Account
	known   bool
	err     error
}

var (
	active  = answer{account: chat.Account{Handle: "@someone"}, known: true}
	gone    = answer{account: chat.Account{Handle: "@dana", Deactivated: true}, known: true}
	unknown = answer{}
)

func failing(err error) answer { return answer{err: err} }
func limited(wait time.Duration) answer {
	return failing(chat.RateLimited(errors.New("ratelimited"), wait))
}

// chatHarness has a store, a chat platform and copies of PullCue over them, with the
// real Linker and rules service.
type chatHarness struct {
	*Runner
	t     *testing.T
	store *faulty
	fake  *chattest.Fake
	clock time.Time
	logs  bytes.Buffer
	log   *slog.Logger

	mu sync.Mutex
	// answers are what is said of each user, in turn, and the last one from then on.
	// A user with none is active.
	answers map[string][]answer
	// asked are the user IDs asked about, and paused the waits.
	asked  []string
	paused []time.Duration

	// groups are the user groups of each workspace, and groupsErr the failures to
	// list them. workspacesErr is the failure to list the workspaces, which are
	// those of groups and groupsErr, in order of name.
	groups    map[string][]chat.UserGroup
	groupsErr map[string]error
	// limitedLists is how many times the platform answers first that it was asked
	// for groups too often.
	limitedLists  int
	workspacesErr error
	// listed are the workspaces asked about.
	listed []string
}

// platform is the chat platform of a harness.
type platform struct {
	*chattest.Fake
	h *chatHarness
}

func (p platform) Workspaces(context.Context) ([]string, error) {
	all := slices.Concat(slices.Collect(maps.Keys(p.h.groups)), slices.Collect(maps.Keys(p.h.groupsErr)))
	slices.Sort(all)
	return all, p.h.workspacesErr
}

func (p platform) UserGroups(ctx context.Context, workspace string) ([]chat.UserGroup, error) {
	p.h.mu.Lock()
	defer p.h.mu.Unlock()
	p.h.listed = append(p.h.listed, workspace)
	if p.h.limitedLists > 0 {
		p.h.limitedLists--
		return nil, limited(30 * time.Second).err
	}
	return p.h.groups[workspace], cmp.Or(ctx.Err(), p.h.groupsErr[workspace])
}

// faulty is a store that fails the writes and deletes of one key while it is set.
type faulty struct {
	store.Store
	key string
}

func (f *faulty) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if r.Key == f.key {
		return "", errors.New("the store is down")
	}
	return f.Store.Put(ctx, r)
}

func (f *faulty) Delete(ctx context.Context, key string) error {
	if key == f.key {
		return errors.New("the store is down")
	}
	return f.Store.Delete(ctx, key)
}

func newChatHarness(t *testing.T, alertsTo string) *chatHarness {
	t.Helper()
	h := &chatHarness{t: t, clock: start, store: &faulty{Store: store.NewMemory()}, fake: &chattest.Fake{}, answers: map[string][]answer{}}
	h.fake.AccountOf = func(u chat.User) (chat.Account, bool, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.asked = append(h.asked, u.ID)
		a := active
		if list := h.answers[u.ID]; len(list) > 0 {
			if a = list[0]; len(list) > 1 {
				h.answers[u.ID] = list[1:]
			}
		}
		return a.account, a.known, a.err
	}
	h.log = slog.New(slog.NewTextHandler(&h.logs, nil))
	h.Runner = h.copy(alertsTo)
	return h
}

// copy returns the check as one copy of PullCue runs it.
func (h *chatHarness) copy(alertsTo string) *Runner {
	db, log := records.New(h.store), h.log
	now := func() time.Time { return h.clock }
	return NewRunner(Deps{Records: db, Now: now, Log: log, Chat: platform{h.fake, h}, Platform: "Slack", AlertsTo: chat.User{Tenant: "T1", ID: alertsTo},
		Linker: linking.NewLinker(linking.Deps{Records: db, Now: now, Log: log}),
		Rules:  rules.NewService(rules.Deps{Records: db, Directory: h.fake, Sender: h.fake, Now: now, Log: log, Platform: "Slack"}),
		Pause: func(ctx context.Context, d time.Duration) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.paused = append(h.paused, d)
			return ctx.Err()
		}})
}

// link links a GitHub account to a user, and gives the account settings.
func (h *chatHarness) link(id records.GitHubUserID, tenant, user string) {
	h.t.Helper()
	l := records.Link{GitHubUserID: id, GitHubLogin: "gh-" + id.String(), Chat: chat.User{Tenant: tenant, ID: user}, Source: records.SourceSelf, LinkedAt: start}
	if _, _, err := h.db.PutLink(h.t.Context(), l); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.db.CreatePerson(h.t.Context(), records.Person{ID: id, Login: l.GitHubLogin}); err != nil && !errors.Is(err, records.ErrConflict) {
		h.t.Fatal(err)
	}
}

// rule adds a rule that pings a user.
func (h *chatHarness) rule(tenant, user string) {
	h.t.Helper()
	h.pinging(records.Ping{User: chat.User{Tenant: tenant, ID: user}})
}

func (h *chatHarness) pinging(p records.Ping) {
	h.t.Helper()
	_, err := h.db.AddRule(h.t.Context(), records.Rule{Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}},
		Channel: chat.Channel{ID: "C1"}, Ping: p, SavedAt: start})
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *chatHarness) check(at time.Duration) {
	h.t.Helper()
	h.clock = start.Add(at)
	if err := h.CheckChat(h.t.Context()); err != nil {
		h.t.Fatal(err)
	}
	h.finished(at)
}

// fails runs the check, which must fail and record no time.
func (h *chatHarness) fails(at time.Duration) error {
	h.t.Helper()
	before, _ := h.db.PeopleCheck(h.t.Context())
	h.clock = start.Add(at)
	err := h.CheckChat(h.t.Context())
	if err == nil {
		h.t.Error("the check did not fail")
	}
	if after, _ := h.db.PeopleCheck(h.t.Context()); !after.ChatFinishedAt.Equal(before.ChatFinishedAt) {
		h.t.Errorf("a check that failed recorded %v", after.ChatFinishedAt)
	}
	return err
}

// finished checks when the record says that the half last finished. The other
// half's part must be as it was.
func (h *chatHarness) finished(at time.Duration) {
	h.t.Helper()
	c, err := h.db.PeopleCheck(h.t.Context())
	if err != nil || !c.ChatFinishedAt.Equal(start.Add(at)) || !c.GitHubFinishedAt.IsZero() || c.Organizations != nil {
		h.t.Errorf("record %+v, %v; want the chat platform's half finished %v after the start, and nothing else", c, err, at)
	}
}

// has checks which users are linked, and who is pinged, as "link U1" and "ping U1".
func (h *chatHarness) has(want ...string) {
	h.t.Helper()
	links, err := h.db.Links(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	all, err := h.db.Rules(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	var got []string
	for _, l := range links {
		got = append(got, "link "+l.Chat.ID)
	}
	for _, r := range all {
		if id := r.Ping.User.ID + r.Ping.Group.ID; id != "" {
			got = append(got, "ping "+id)
		}
	}
	if !slices.Equal(got, want) {
		h.t.Errorf("stored are %v, want %v", got, want)
	}
}

func (h *chatHarness) logged(want string, times int) {
	h.t.Helper()
	if n := strings.Count(h.logs.String(), want); n != times {
		h.t.Errorf("the log has %q %d times, want %d:\n%s", want, n, times, &h.logs)
	}
}

const alertsWarning = `level=WARN msg="the Slack user that PULLCUE_ALERTS_TO names has been deactivated, so alerts reach nobody" name=@dana chat_user=U5`

// Everyone who is linked or pinged is asked about once, whatever tenants they are
// stored with, and so is the user that alerts go to. Those who were deactivated lose
// their links and pings. What they chose stays.
func TestCheckChat(t *testing.T) {
	h := newChatHarness(t, "U5")
	h.link(1, "T1", "U1")
	h.link(2, "E9", "U1") // the same user, linked while they had another tenant
	h.link(3, "T1", "U2")
	h.link(4, "T1", "U3")
	h.rule("T1", "U4") // pinged, and not linked
	h.rule("T9", "U1") // the tenant is that of whoever saved the rule
	h.rule("T1", "U2")
	h.rule("", "") // pings nobody
	h.answers = map[string][]answer{"U1": {gone}, "U3": {unknown}, "U4": {gone}, "U5": {gone}}
	h.check(0)
	h.has("link U2", "link U3", "ping U2")
	if want := []string{"U1", "U2", "U3", "U4", "U5"}; !slices.Equal(h.asked, want) {
		t.Errorf("asked about %v, want %v", h.asked, want)
	}
	if want := slices.Repeat([]time.Duration{time.Second}, 4); !slices.Equal(h.paused, want) {
		t.Errorf("paused %v, want %v", h.paused, want)
	}
	h.logged(`level=INFO msg="checked for people who have left Slack" checked=5 left=3 links_removed=2 pings_removed=2 not_answered_for=1`, 1)
	h.logged(alertsWarning, 1)
	if people, err := h.db.AccountsWithSettings(t.Context()); err != nil || len(people) != 4 {
		t.Errorf("settings of %v are left, %v; want all four accounts'", people, err)
	}
}

func TestCheckChatWithNobodyStored(t *testing.T) {
	h := newChatHarness(t, "")
	h.check(0)
	if len(h.asked)+len(h.paused) != 0 {
		t.Errorf("asked about %v, paused %v", h.asked, h.paused)
	}
	h.logged("checked=0 left=0 links_removed=0 pings_removed=0 not_answered_for=0", 1)
}

// What each answer does to the user, between two others who have left. An answer
// that stops the half leaves the first removed and the last not asked about.
func TestCheckChatAnswers(t *testing.T) {
	const minute = time.Minute
	for name, tt := range map[string]struct {
		answers []answer
		// removed is whether the user goes, stops whether the half fails, and pauses
		// the waits before it goes on or stops, without those between users.
		removed, stops bool
		pauses         []time.Duration
	}{
		"deactivated":                 {answers: []answer{gone}, removed: true},
		"active":                      {answers: []answer{active}},
		"unknown to the platform":     {answers: []answer{unknown}},
		"asked too often once":        {answers: []answer{limited(30 * time.Second), gone}, removed: true, pauses: []time.Duration{30 * time.Second}},
		"asked too often twice":       {answers: []answer{limited(30 * time.Second), limited(2 * time.Hour), active}, pauses: []time.Duration{30 * time.Second, 2 * time.Hour}},
		"asked too often three times": {answers: []answer{limited(time.Second), limited(time.Second), limited(time.Second), gone}, stops: true, pauses: []time.Duration{time.Second, time.Second}},
		"asked too often, not saying": {answers: []answer{limited(0), gone}, removed: true, pauses: []time.Duration{minute}},
		"no answer":                   {answers: []answer{failing(context.DeadlineExceeded), gone}, stops: true},
		"refused":                     {answers: []answer{failing(chat.Permanent(errors.New("invalid_arguments"))), gone}, stops: true},
		"refused, and deactivated":    {answers: []answer{{account: gone.account, known: true, err: errors.New("internal_error")}}, stops: true},
		"no answer after a wait":      {answers: []answer{limited(time.Second), failing(errors.New("token_revoked")), gone}, stops: true, pauses: []time.Duration{time.Second}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newChatHarness(t, "")
			for i, u := range []string{"U1", "U2", "U3"} {
				h.link(records.GitHubUserID(i+1), "T1", u)
			}
			h.rule("T1", "U2")
			h.answers = map[string][]answer{"U1": {gone}, "U2": tt.answers, "U3": {gone}}
			pauses := append([]time.Duration{askEvery}, tt.pauses...)
			var want []string
			if !tt.removed {
				want = []string{"link U2", "ping U2"}
			}
			if tt.stops {
				if err := h.fails(0); !strings.Contains(err.Error(), "U2") {
					t.Errorf("err = %v, want it to name the user", err)
				}
				want = []string{"link U2", "link U3", "ping U2"}
				h.logged("people who have left", 0)
			} else {
				h.check(0)
				pauses = append(pauses, askEvery)
			}
			h.has(want...)
			if !slices.Equal(h.paused, pauses) {
				t.Errorf("paused %v, want %v", h.paused, pauses)
			}
			if !tt.stops {
				return
			}
			// An hour later it starts again with the first user who is still stored.
			h.asked, h.answers["U2"] = nil, []answer{gone}
			h.check(time.Hour)
			h.has()
			if !slices.Equal(h.asked, []string{"U2", "U3"}) {
				t.Errorf("then asked about %v", h.asked)
			}
		})
	}
}

// An answer to one user ends the row of refusals, so two for each of several users
// do not stop the half.
func TestCheckChatLimitedForEveryUser(t *testing.T) {
	h := newChatHarness(t, "")
	for i := range 4 {
		u := fmt.Sprintf("U%d", i)
		h.link(records.GitHubUserID(i+1), "T1", u)
		h.answers[u] = []answer{limited(time.Second), limited(time.Second), active}
	}
	h.check(0)
	h.has("link U0", "link U1", "link U2", "link U3")
}

// What can happen to many people at once, as the design lists it.
func TestCheckChatOfManyPeople(t *testing.T) {
	everyone := []string{"link U1", "link U2", "link U3", "ping U1", "ping U2"}
	begin := func(t *testing.T, a answer) *chatHarness {
		h := newChatHarness(t, "")
		for i, u := range []string{"U1", "U2", "U3"} {
			h.link(records.GitHubUserID(i+1), "T1", u)
			h.answers[u] = []answer{a}
		}
		h.rule("T1", "U1")
		h.rule("T1", "U2")
		return h
	}
	t.Run("the app is removed, or its token revoked", func(t *testing.T) {
		h := begin(t, failing(errors.New("account_inactive")))
		_ = h.fails(0)
		h.has(everyone...)
		if len(h.asked) != 1 {
			t.Errorf("asked about %v, want one", h.asked)
		}
	})
	t.Run("the tokens of another workspace, or a workspace out of reach", func(t *testing.T) {
		h := begin(t, unknown)
		h.check(0)
		h.has(everyone...)
		h.logged("checked=3 left=0 links_removed=0 pings_removed=0 not_answered_for=3", 1)
	})
	t.Run("all are deactivated, and come back", func(t *testing.T) {
		h := begin(t, gone)
		h.check(0)
		h.has()
		if people, err := h.db.AccountsWithSettings(t.Context()); err != nil || len(people) != 3 {
			t.Errorf("settings of %v are left, %v", people, err)
		}
		clear(h.answers)
		h.link(1, "T1", "U1")
		h.check(day)
		h.has("link U1")
	})
}

// The half runs once a day, whichever copy ran it. The user that alerts go to is
// warned about each time.
func TestCheckChatIsDueOnceADay(t *testing.T) {
	h := newChatHarness(t, "U5")
	other := h.copy("U5")
	h.answers["U5"] = []answer{gone}
	h.check(0)
	h.clock = start.Add(Period - time.Second)
	for _, r := range []*Runner{h.Runner, other} {
		if err := r.CheckChat(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	h.logged(alertsWarning, 1)
	h.check(Period)
	h.logged(alertsWarning, 2)
}

// Neither half needs the other to have run or to succeed.
func TestHalvesHaveTheirOwnTimes(t *testing.T) {
	h := newHarness(t)
	fake := &chattest.Fake{AccountOf: func(chat.User) (chat.Account, bool, error) { return chat.Account{}, false, errors.New("no answer") }}
	h.chat, h.platform = platform{Fake: fake}, "Slack"
	h.pause = func(context.Context, time.Duration) error { return nil }
	if err := h.CheckChat(t.Context()); err == nil {
		t.Error("the chat platform's half did not fail")
	}
	h.check(0)
	h.has(alice, bob)
	fake.AccountOf = nil
	h.gh.listErr = errors.New("no answer")
	h.clock = start.Add(day)
	if err := h.CheckChat(t.Context()); err != nil {
		t.Error(err)
	}
	_ = h.fails(day)
	if c := h.record(); !c.ChatFinishedAt.Equal(start.Add(day)) || !c.GitHubFinishedAt.Equal(start) || len(c.Organizations) != 2 {
		t.Errorf("record %+v", c)
	}
}

// If the links or the pings of someone who has left cannot be removed, the others
// are, the half fails, and the next one finds what is left and removes it.
func TestCheckChatFinishesTheJob(t *testing.T) {
	for name, tt := range map[string]struct {
		key  string
		left []string
	}{
		"the ping is left": {"rules/1", []string{"ping U1"}},
		"the link is left": {"links/1", []string{"link U1"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newChatHarness(t, "")
			h.link(1, "T1", "U1")
			h.rule("T1", "U1")
			h.link(2, "T1", "U2")
			h.answers = map[string][]answer{"U1": {gone}, "U2": {gone}}
			h.store.key = tt.key
			if err := h.fails(0); !strings.Contains(err.Error(), "1 of the 2 users") {
				t.Errorf("err = %v", err)
			}
			h.has(tt.left...)
			h.logged("could not remove everything stored about a deactivated chat user", 1)
			h.store.key = ""
			h.check(time.Hour)
			h.has()
		})
		// The event has no retry of its own. The check does what it left.
		t.Run(name+" by the event", func(t *testing.T) {
			h := newChatHarness(t, "")
			h.link(1, "T1", "U1")
			h.rule("T1", "U1")
			h.answers["U1"] = []answer{gone}
			h.store.key = tt.key
			if _, _, err := h.ChatUserLeft(t.Context(), "U1", "@dana"); err == nil {
				t.Error("err = nil, want the store's error")
			}
			h.has(tt.left...)
			h.store.key = ""
			h.check(0)
			h.has()
		})
	}
}

// Two copies that both find the same user gone, and the event, post one note between
// them.
func TestCheckChatByTwoCopies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newChatHarness(t, "")
		h.link(1, "T1", "U1")
		h.rule("T1", "U1")
		// Each copy asks before either removes anything.
		var both sync.WaitGroup
		both.Add(2)
		h.fake.AccountOf = func(chat.User) (chat.Account, bool, error) {
			both.Done()
			both.Wait()
			return gone.account, true, nil
		}
		var running sync.WaitGroup
		for _, r := range []*Runner{h.Runner, h.copy("")} {
			running.Go(func() {
				if err := r.CheckChat(t.Context()); err != nil {
					t.Error(err)
				}
			})
		}
		running.Go(func() {
			both.Wait()
			if _, _, err := h.ChatUserLeft(t.Context(), "U1", "@dana"); err != nil {
				t.Error(err)
			}
		})
		running.Wait()
		synctest.Wait()
		h.has()
		if posts := h.fake.CallsOf(chattest.OpPost); len(posts) != 1 {
			t.Errorf("%d notes, want 1: %+v", len(posts), posts)
		}
		h.logged("ping removed from a rule", 1)
	})
}

// stopping is a store that begins a shutdown just before a rule is written, and
// loses the answer to a write whose context has ended.
type stopping struct {
	store.Store
	stop context.CancelFunc
}

func (s stopping) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if strings.HasPrefix(r.Key, "rules/") {
		s.stop()
	}
	v, err := s.Store.Put(ctx, r)
	return v, cmp.Or(ctx.Err(), err)
}

// A shutdown while a user is being removed does not cut that short.
func TestCheckChatFinishesAUserAtShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newChatHarness(t, "")
		h.rule("T1", "U1")
		h.link(2, "T1", "U2")
		h.answers = map[string][]answer{"U1": {gone}, "U2": {gone}}
		ctx, cancel := context.WithCancel(t.Context())
		h.store.Store = stopping{h.store.Store, cancel}
		if err := h.CheckChat(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v", err)
		}
		synctest.Wait()
		h.has("link U2")
		if posts := h.fake.CallsOf(chattest.OpPost); len(posts) != 1 {
			t.Errorf("%d notes, want 1", len(posts))
		}
	})
}

// A shutdown ends the wait between two questions, and one that the platform asks
// for.
func TestCheckChatStopsAtShutdown(t *testing.T) {
	for name, first := range map[string]answer{"between two users": active, "asked to wait": limited(5 * time.Hour)} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newChatHarness(t, "")
				h.link(1, "T1", "U1")
				h.link(2, "T1", "U2")
				h.answers = map[string][]answer{"U1": {first}, "U2": {gone}}
				h.pause = pause
				ctx, cancel := context.WithCancel(t.Context())
				began, done := time.Now(), make(chan error, 1)
				go func() { done <- h.CheckChat(ctx) }()
				time.Sleep(askEvery / 2)
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Errorf("err = %v", err)
				}
				if took := time.Since(began); took != askEvery/2 {
					t.Errorf("stopped after %v", took)
				}
				h.has("link U1", "link U2")
			})
		})
	}
}

func group(id string, disabled bool) chat.UserGroup {
	return chat.UserGroup{Group: chat.Group{ID: id}, Handle: "@" + strings.ToLower(id), Disabled: disabled}
}

// Only a group that the platform lists as disabled is taken off the rules that ping
// it. The groups of every workspace are asked for, a few seconds apart.
func TestCheckGroups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newChatHarness(t, "")
		h.link(1, "T1", "U1")
		h.answers = map[string][]answer{"U1": {gone}}
		for _, id := range []string{"S1", "S2", "S3", "S4", "S1"} {
			h.pinging(records.Ping{Group: chat.Group{ID: id}})
		}
		h.rule("T1", "U1")
		h.rule("T1", "U2")
		// S3 is in no list. S5 is disabled, and no rule pings it.
		h.groups = map[string][]chat.UserGroup{
			"W1": {group("S1", true), group("S2", false), group("S5", true)},
			"W2": {group("S1", true), group("S4", true)},
			"W3": nil,
		}
		h.check(0)
		synctest.Wait()
		h.has("ping S2", "ping S3", "ping U2")
		if want := []string{"W1", "W2", "W3"}; !slices.Equal(h.listed, want) {
			t.Errorf("listed the groups of %v, want %v", h.listed, want)
		}
		if want := []time.Duration{askEvery, askEvery, groupsEvery, askEvery, askEvery, groupsEvery}; !slices.Equal(h.paused, want) {
			t.Errorf("paused %v, want %v", h.paused, want)
		}
		h.logged("checked=2 left=1 links_removed=1 pings_removed=4 not_answered_for=0", 1)
		h.logged("level=WARN", 0)
		time.Sleep(time.Minute)
		if posts := h.fake.CallsOf(chattest.OpPost); len(posts) != 4 {
			t.Errorf("%d notes, want 4", len(posts))
		}

		// A day later S4 is not pinged, and S2 has been disabled as well.
		h.groups["W1"][1].Disabled = true
		h.check(day)
		h.has("ping S3", "ping U2")
		synctest.Wait()
	})
}

// No rule pings a group, so the platform is not asked about any.
func TestCheckWithNoGroupPinged(t *testing.T) {
	h := newChatHarness(t, "")
	h.rule("T1", "U1")
	h.groups = map[string][]chat.UserGroup{"W1": {group("S1", true)}}
	h.workspacesErr = errors.New("not to be asked")
	h.check(0)
	h.has("ping U1")
	h.logged("level=WARN", 0)
	if len(h.listed) != 0 {
		t.Errorf("listed the groups of %v", h.listed)
	}
}

// Groups that cannot be listed are left, and the half finishes without them. A
// rule that cannot be written is tried again an hour later.
func TestCheckGroupsFailures(t *testing.T) {
	begin := func(t *testing.T) *chatHarness {
		h := newChatHarness(t, "")
		h.pinging(records.Ping{Group: chat.Group{ID: "S1"}})
		h.groups = map[string][]chat.UserGroup{"W2": {group("S1", true)}}
		return h
	}
	t.Run("one workspace", func(t *testing.T) {
		h := begin(t)
		h.groupsErr = map[string]error{"W1": errors.New("slack: usergroups.list: internal_error")}
		h.check(0)
		h.has()
		h.logged(`level=WARN msg="could not check the user groups that rules ping" workspace=W1 err="slack: usergroups.list: internal_error"`, 1)
	})
	t.Run("the permission is missing", func(t *testing.T) {
		h := begin(t)
		noAccess := chat.NoAccess(errors.New("missing_scope"))
		h.groups, h.groupsErr = nil, map[string]error{"W1": noAccess, "W2": noAccess}
		h.check(0)
		h.has("ping S1")
		h.logged("level=WARN", 1)
		if len(h.listed) != 1 {
			t.Errorf("listed the groups of %v, want one workspace", h.listed)
		}
	})
	t.Run("asked too often", func(t *testing.T) {
		h := begin(t)
		h.limitedLists = 2
		h.check(0)
		h.has()
		if want := []time.Duration{30 * time.Second, 30 * time.Second, askEvery}; !slices.Equal(h.paused, want) {
			t.Errorf("paused %v, want %v", h.paused, want)
		}
	})
	t.Run("the workspaces", func(t *testing.T) {
		h := begin(t)
		h.workspacesErr = errors.New("slack: auth.teams.list: internal_error")
		h.check(0)
		h.has("ping S1")
		h.logged("level=WARN", 1)
	})
	t.Run("the store", func(t *testing.T) {
		h := begin(t)
		h.store.key = "rules/1"
		_ = h.fails(0)
		h.has("ping S1")
		h.logged(`msg="could not remove every ping of a disabled user group" user_group=S1`, 1)
		h.store.key = ""
		h.check(time.Hour)
		h.has()
	})
}

// The notes about several disabled groups are a second apart. A shutdown lets the
// removal that has begun finish, with its note, and begins no other.
func TestCheckGroupsInTurn(t *testing.T) {
	for _, stops := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			h := newChatHarness(t, "")
			for _, id := range []string{"S1", "S2", "S3"} {
				h.pinging(records.Ping{Group: chat.Group{ID: id}})
			}
			h.groups = map[string][]chat.UserGroup{"W1": {group("S1", true), group("S2", true), group("S3", true)}}
			h.pause = pause
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want, notes := []string(nil), 3
			if stops {
				h.store.Store = stopping{h.store.Store, cancel}
				want, notes = []string{"ping S2", "ping S3"}, 1
			}
			began := time.Now()
			if err := h.CheckChat(ctx); errors.Is(err, context.Canceled) != stops {
				t.Errorf("err = %v", err)
			}
			if took := time.Since(began); took != time.Duration(notes)*askEvery {
				t.Errorf("took %v for %d removals", took, notes)
			}
			synctest.Wait()
			h.has(want...)
			if posts := h.fake.CallsOf(chattest.OpPost); len(posts) != notes {
				t.Errorf("%d notes, want %d", len(posts), notes)
			}
			if c, _ := h.db.PeopleCheck(t.Context()); c.ChatFinishedAt.IsZero() != stops {
				t.Errorf("recorded %v", c.ChatFinishedAt)
			}
		})
	}
}
