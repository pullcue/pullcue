package peopleleft

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	return NewRunner(Deps{Records: db, Now: now, Log: log, Chat: h.fake, Platform: "Slack", AlertsTo: chat.User{Tenant: "T1", ID: alertsTo},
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
	_, err := h.db.AddRule(h.t.Context(), records.Rule{Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}},
		Channel: chat.Channel{ID: "C1"}, Ping: records.Ping{User: chat.User{Tenant: tenant, ID: user}}, SavedAt: start})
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

// has checks which users are linked or pinged, as "link U1" and "ping U1".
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
		if r.Ping.User.ID != "" {
			got = append(got, "ping "+r.Ping.User.ID)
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
	h.logged(`level=INFO msg="people who have left Slack checked" checked=5 left=3 links_removed=2 pings_removed=2 not_answered_for=1`, 1)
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
	h.chat, h.platform = fake, "Slack"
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

// A shutdown while a user is being removed does not cut that short, so the ping does
// not go without its note.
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
