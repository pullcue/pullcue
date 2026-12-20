package records

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/store"
)

var (
	devChannel = chat.Channel{ID: "C1"}
	saver      = chat.User{Tenant: "T1", ID: "U1"}
	savedAt    = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
)

func sampleRule() Rule {
	return Rule{
		Repositories:  []RuleRepository{{ID: 100, Name: "acme/api"}, {ID: 101, Name: "acme/web"}},
		Team:          &RuleTeam{ID: 9, Name: "acme/payments"},
		RequireLabels: []string{"frontend"},
		ExcludeLabels: []string{},
		Card:          CardLarge,
		OnApproval:    ModeThread,
		OnReReview:    ModeMessage,
		OnMerge:       ModeThreadChannel,
		OnClose:       ModeEmoji,
		Channel:       devChannel,
		SavedBy:       saver,
		SavedAt:       savedAt,
	}
}

func mustAddRule(t *testing.T, db *DB, r Rule) Rule {
	t.Helper()
	saved, err := db.AddRule(testCtx, r)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func numbers(rs []Rule) []int {
	out := make([]int, len(rs))
	for i, r := range rs {
		out[i] = r.Number
	}
	return out
}

func TestRuleRoundTrip(t *testing.T) {
	db, s := newDB(t)
	added := mustAddRule(t, db, sampleRule())
	if added.Number != 1 || added.Version == "" {
		t.Fatalf("added as %d, version %q", added.Number, added.Version)
	}
	got, found, err := db.Rule(testCtx, 1)
	if err != nil || !found {
		t.Fatalf("found %v, err %v", found, err)
	}
	if !reflect.DeepEqual(got, added) {
		t.Errorf("read\n%+v\nwant\n%+v", got, added)
	}

	noTeam := sampleRule()
	noTeam.Team = nil
	noTeam.RequireLabels = nil
	noTeam.Card, noTeam.OnApproval, noTeam.OnReReview, noTeam.OnMerge, noTeam.OnClose = "", "", "", "", ""
	added = mustAddRule(t, db, noTeam)
	got, _, _ = db.Rule(testCtx, added.Number)
	if got.Team != nil || got.RequireLabels == nil || len(got.RequireLabels) != 0 {
		t.Errorf("team %v, labels %#v", got.Team, got.RequireLabels)
	}
	if got.Card != CardMedium {
		t.Errorf("card %q, want the default", got.Card)
	}
	if got.OnApproval != ModeNone || got.OnReReview != ModeNone || got.OnMerge != ModeNone || got.OnClose != ModeNone {
		t.Errorf("modes %q %q %q %q, want none", got.OnApproval, got.OnReReview, got.OnMerge, got.OnClose)
	}

	// A rule stored without the re-review setting, as one saved before there was
	// one is, reads as doing nothing.
	rec, err := s.Get(testCtx, "rules/2")
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(string(rec.Value), `"notify_on_re_review":"none",`, "", 1)
	if old == string(rec.Value) {
		t.Fatalf("the stored rule does not name the setting: %s", rec.Value)
	}
	rec.Value = []byte(old)
	if _, err := s.Put(testCtx, rec); err != nil {
		t.Fatal(err)
	}
	if got, _, err = db.Rule(testCtx, 2); err != nil || got.OnReReview != ModeNone {
		t.Errorf("an older rule reads as %q, err %v; want none", got.OnReReview, err)
	}

	if _, found, err := db.Rule(testCtx, 99); err != nil || found {
		t.Errorf("rule 99: found %v, err %v", found, err)
	}
}

func TestRuleKeyAndDocument(t *testing.T) {
	db, m := newDB(t)
	mustAddRule(t, db, sampleRule())
	r, err := m.Get(testCtx, "rules/1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"repositories":[{"id":100,"name":"acme/api"}`, `"team":{"id":9,"name":"acme/payments"}`,
		`"card_style":"large"`, `"notify_on_merge":"thread_channel"`, `"chat_channel_id":"C1"`, `"saved_by_chat_user_id":"U1"`} {
		if !strings.Contains(string(r.Value), want) {
			t.Errorf("document %s lacks %s", r.Value, want)
		}
	}
}

// A ping is stored by what it names, and a rule or a post without one has
// none in its document.
func TestPingIsStored(t *testing.T) {
	db, m := newDB(t)
	for i, tt := range []struct {
		ping Ping
		doc  string
	}{
		{Ping{}, ""},
		{Ping{User: chat.User{Tenant: "T1", ID: "U7"}}, `"ping":{"user":{"tenant":"T1","id":"U7"}}`},
		{Ping{Group: chat.Group{ID: "S7"}}, `"ping":{"group":{"id":"S7"}}`},
	} {
		r := sampleRule()
		r.Ping = tt.ping
		n := mustAddRule(t, db, r).Number
		if got, _, err := db.Rule(testCtx, n); err != nil || got.Ping != tt.ping {
			t.Errorf("rule %d: ping %+v, err %v; want %+v", n, got.Ping, err, tt.ping)
		}
		pr := PRRef{Installation: 1, Repository: 100, Number: i + 1}
		p, _, err := db.ClaimPost(testCtx, pr, chat.Channel{ID: "C1"}, n, time.Now(), time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		p.Ping, p.Seq = tt.ping, 3
		if _, err := db.PutPost(testCtx, p); err != nil {
			t.Fatal(err)
		}
		if got, _, err := db.Post(testCtx, pr, p.Channel); err != nil || got.Ping != tt.ping || got.Seq != 3 {
			t.Errorf("post: ping %+v and count %d, err %v; want %+v and 3", got.Ping, got.Seq, err, tt.ping)
		}
		for _, key := range []string{ruleKey(n), postKey(pr, p.Channel)} {
			rec, err := m.Get(testCtx, key)
			if err != nil {
				t.Fatal(err)
			}
			if doc := string(rec.Value); !strings.Contains(doc, tt.doc) || (tt.doc == "" && strings.Contains(doc, "ping")) {
				t.Errorf("%s is %s, want %q in it", key, doc, tt.doc)
			}
		}
	}
}

// A rule saved before there were card styles has none in its document.
func TestRuleSavedWithoutACardStyle(t *testing.T) {
	db, m := newDB(t)
	mustAddRule(t, db, sampleRule())
	rec, err := m.Get(testCtx, "rules/1")
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(string(rec.Value), `"card_style":"large",`, "", 1)
	if old == string(rec.Value) {
		t.Fatalf("document %s has no card style to remove", rec.Value)
	}
	rec.Value = []byte(old)
	if _, err := m.Put(testCtx, rec); err != nil {
		t.Fatal(err)
	}
	if r, found, err := db.Rule(testCtx, 1); err != nil || !found || r.Card != CardMedium {
		t.Errorf("card %q, found %v, err %v; want the default", r.Card, found, err)
	}
}

func TestRulesListInNumberOrder(t *testing.T) {
	db, _ := newDB(t)
	for range 12 {
		mustAddRule(t, db, sampleRule())
	}
	rs, err := db.Rules(testCtx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}; !slices.Equal(numbers(rs), want) {
		t.Errorf("numbers %v, want %v", numbers(rs), want)
	}
}

func TestAddRuleNeverReusesANumber(t *testing.T) {
	db, m := newDB(t)
	for range 3 {
		mustAddRule(t, db, sampleRule())
	}
	// A gap is not filled.
	if err := db.DeleteRule(testCtx, 2); err != nil {
		t.Fatal(err)
	}
	if r := mustAddRule(t, db, sampleRule()); r.Number != 4 {
		t.Errorf("after deleting rule 2: number %d, want 4", r.Number)
	}
	// Nor is the highest number, once its rule is deleted.
	if err := db.DeleteRule(testCtx, 4); err != nil {
		t.Fatal(err)
	}
	if r := mustAddRule(t, db, sampleRule()); r.Number != 5 {
		t.Errorf("after deleting the highest, rule 4: number %d, want 5", r.Number)
	}
	// Nor any number, once every rule is deleted.
	for _, n := range []int{1, 3, 5} {
		if err := db.DeleteRule(testCtx, n); err != nil {
			t.Fatal(err)
		}
	}
	if r := mustAddRule(t, db, sampleRule()); r.Number != 6 {
		t.Errorf("after deleting every rule: number %d, want 6", r.Number)
	}
	rec, err := m.Get(testCtx, "rule_counter")
	if err != nil || string(rec.Value) != `{"last":6}` {
		t.Errorf("counter %s, err %v", rec.Value, err)
	}
}

// storeRule writes a rule under its number straight to the store, as a PullCue
// that kept no counter did.
func storeRule(t *testing.T, m store.Store, n int) {
	t.Helper()
	r := sampleRule()
	r.Number = n
	rec, err := record(ruleKey(n), r.doc())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(testCtx, rec); err != nil {
		t.Fatal(err)
	}
}

func TestAddRuleWithNoCounterStartsAfterTheHighest(t *testing.T) {
	db, m := newDB(t)
	storeRule(t, m, 2)
	storeRule(t, m, 10)
	if r := mustAddRule(t, db, sampleRule()); r.Number != 11 {
		t.Errorf("number %d, want 11", r.Number)
	}
	if r := mustAddRule(t, db, sampleRule()); r.Number != 12 {
		t.Errorf("then number %d, want 12", r.Number)
	}
}

func TestAddRuleSkipsANumberAlreadyInUse(t *testing.T) {
	db, m := newDB(t)
	mustAddRule(t, db, sampleRule())
	// Rules 2 and 3 were stored by something that did not raise the counter.
	storeRule(t, m, 2)
	storeRule(t, m, 3)
	if r := mustAddRule(t, db, sampleRule()); r.Number != 4 {
		t.Errorf("number %d, want 4", r.Number)
	}
	rs, _ := db.Rules(testCtx)
	if !slices.Equal(numbers(rs), []int{1, 2, 3, 4}) {
		t.Errorf("numbers %v", numbers(rs))
	}
}

// conflictingCounter is a store where another writer raises the rule
// counter between each Get of it and the Put that follows, the first times.
type conflictingCounter struct {
	store.Store
	mu    sync.Mutex
	races int
}

func (c *conflictingCounter) Put(ctx context.Context, r store.Record) (store.Version, error) {
	c.mu.Lock()
	race := r.Key == ruleCounterKey && c.races > 0
	if race {
		c.races--
	}
	c.mu.Unlock()
	if race {
		cur, err := c.Get(ctx, ruleCounterKey)
		if err != nil {
			return "", err
		}
		var rc ruleCounter
		if err := decode(ruleCounterKey, cur, &rc); err != nil {
			return "", err
		}
		rc.Last++
		other, err := record(ruleCounterKey, rc)
		if err != nil {
			return "", err
		}
		if _, err := c.Store.Put(ctx, other); err != nil {
			return "", err
		}
	}
	return c.Store.Put(ctx, r)
}

func TestAddRuleTriesAgainWhenTheCounterChanged(t *testing.T) {
	m := store.NewMemory()
	mustAddRule(t, New(m), sampleRule())
	cs := &conflictingCounter{Store: m, races: 2}
	// The other writer took 2 and 3, so this rule gets 4.
	if r := mustAddRule(t, New(cs), sampleRule()); r.Number != 4 {
		t.Errorf("number %d, want 4", r.Number)
	}
	if cs.races != 0 {
		t.Errorf("%d races left", cs.races)
	}
}

func TestAddRuleConcurrentlyGivesDifferentNumbers(t *testing.T) {
	t.Run("with a counter", func(t *testing.T) {
		db, _ := newDB(t)
		mustAddRule(t, db, sampleRule())
		addConcurrently(t, db, 2)
	})
	t.Run("before there is a counter", func(t *testing.T) {
		db, _ := newDB(t)
		addConcurrently(t, db, 1)
	})
}

// addConcurrently adds 20 rules at once and checks that they got the numbers
// from first on, once each, and that every rule was stored.
func addConcurrently(t *testing.T, db *DB, first int) {
	t.Helper()
	const n = 20
	got := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			r, err := db.AddRule(testCtx, sampleRule())
			if err != nil {
				t.Error(err)
			}
			got[i] = r.Number
		})
	}
	wg.Wait()
	slices.Sort(got)
	for i, num := range got {
		if num != first+i {
			t.Fatalf("numbers %v, want %d to %d once each", got, first, first+n-1)
		}
	}
	rs, err := db.Rules(testCtx)
	if err != nil {
		t.Fatal(err)
	}
	if stored := numbers(rs); !slices.Equal(stored[len(stored)-n:], got) {
		t.Errorf("stored %v, want every rule added", stored)
	}
}

func TestAddRuleRefusesAnIncompleteRule(t *testing.T) {
	db, m := newDB(t)
	noRepo := sampleRule()
	noRepo.Repositories = nil
	noChannel := sampleRule()
	noChannel.Channel = chat.Channel{}
	for _, r := range []Rule{noRepo, noChannel} {
		if _, err := db.AddRule(testCtx, r); err == nil {
			t.Errorf("%+v was added", r)
		}
	}
	if ks := keys(t, m, rulesPrefix); len(ks) != 0 {
		t.Errorf("stored %v", ks)
	}
}

func TestPutRule(t *testing.T) {
	db, _ := newDB(t)
	r := mustAddRule(t, db, sampleRule())
	r.ExcludeLabels = []string{"wip"}
	changed, err := db.PutRule(testCtx, r)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Version == r.Version {
		t.Error("the version did not change")
	}
	got, _, _ := db.Rule(testCtx, r.Number)
	if !slices.Equal(got.ExcludeLabels, []string{"wip"}) || got.Version != changed.Version {
		t.Errorf("read %+v", got)
	}

	// r still has the version from before the change.
	if _, err := db.PutRule(testCtx, r); !errors.Is(err, ErrConflict) {
		t.Errorf("stale version: %v, want ErrConflict", err)
	}
	if err := db.DeleteRule(testCtx, r.Number); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutRule(testCtx, changed); !errors.Is(err, ErrConflict) {
		t.Errorf("deleted rule: %v, want ErrConflict", err)
	}
	unread := sampleRule()
	unread.Number = 5
	if _, err := db.PutRule(testCtx, unread); err == nil || errors.Is(err, ErrConflict) {
		t.Errorf("unread rule: %v, want an error that is not a conflict", err)
	}
}

func TestDeleteRule(t *testing.T) {
	db, _ := newDB(t)
	mustAddRule(t, db, sampleRule())
	mustAddRule(t, db, sampleRule())
	if err := db.DeleteRule(testCtx, 1); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteRule(testCtx, 1); err != nil {
		t.Errorf("deleting again: %v", err)
	}
	rs, _ := db.Rules(testCtx)
	if !slices.Equal(numbers(rs), []int{2}) {
		t.Errorf("numbers %v", numbers(rs))
	}
}

func TestPosts(t *testing.T) {
	db, m := newDB(t)
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	odd := chat.Channel{ID: "C/2"}

	p, claimed, err := db.ClaimPost(testCtx, pr5, devChannel, 3, at, time.Time{})
	if err != nil || !claimed {
		t.Fatalf("claimed %v, err %v", claimed, err)
	}
	if _, again, err := db.ClaimPost(testCtx, pr5, devChannel, 1, at, time.Time{}); err != nil || again {
		t.Errorf("second claim: claimed %v, err %v", again, err)
	}
	if _, err := m.Get(testCtx, "posts/7/100/5/C1"); err != nil {
		t.Errorf("key: %v", err)
	}

	p.Ref, p.Shown = "C1/1.0001", PostApproved
	if p, err = db.PutPost(testCtx, p); err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := db.ClaimPost(testCtx, pr5, odd, 4, at, time.Time{}); err != nil || !claimed {
		t.Fatalf("claim in C/2: claimed %v, err %v", claimed, err)
	}
	if _, claimed, err := db.ClaimPost(testCtx, pr15, devChannel, 4, at, time.Time{}); err != nil || !claimed {
		t.Fatalf("claim for PR 15: claimed %v, err %v", claimed, err)
	}

	got, found, err := db.Post(testCtx, pr5, devChannel)
	if err != nil || !found {
		t.Fatalf("found %v, err %v", found, err)
	}
	if got.Rule != 3 || got.Ref != "C1/1.0001" || !got.ClaimedAt.Equal(at) || got.Channel != devChannel || got.PR != pr5 || got.Shown != PostApproved {
		t.Errorf("read %+v", got)
	}

	posts, err := db.Posts(testCtx, pr5)
	if err != nil {
		t.Fatal(err)
	}
	var channels []string
	for _, p := range posts {
		channels = append(channels, p.Channel.ID)
	}
	if !slices.Equal(channels, []string{"C/2", "C1"}) {
		t.Errorf("channels %v, want only PR 5's, the slash read back", channels)
	}

	if err := db.ReleasePost(testCtx, pr5, devChannel); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := db.Post(testCtx, pr5, devChannel); found {
		t.Error("released post still there")
	}
	if _, err := db.PutPost(testCtx, p); !errors.Is(err, ErrConflict) {
		t.Errorf("write after release: %v, want ErrConflict", err)
	}
	if _, err := db.PutPost(testCtx, Post{PR: pr5, Channel: devChannel}); err == nil {
		t.Error("an unclaimed post was written")
	}
}

// A post recorded before posts showed a state has an open card.
func TestAPostThatNamesNoStateShowsOpen(t *testing.T) {
	db, m := newDB(t)
	old := `{"rule":3,"claimed_at":"2026-12-17T10:00:00Z","message_ref":"C1/1.0001"}`
	if _, err := m.Put(testCtx, store.Record{Key: "posts/7/100/5/C1", Value: []byte(old)}); err != nil {
		t.Fatal(err)
	}
	got, found, err := db.Post(testCtx, pr5, devChannel)
	if err != nil || !found || got.Shown != PostOpen || got.Ref != "C1/1.0001" {
		t.Errorf("read %+v, found %v, err %v", got, found, err)
	}
}

func TestPostsExpireAndAreDeletedWithTheirPullRequest(t *testing.T) {
	db, m := newDB(t)
	mustSavePR(t, db, samplePR(pr5))
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	if _, _, err := db.ClaimPost(testCtx, pr5, devChannel, 1, at, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ClaimPost(testCtx, otherPR, devChannel, 1, at, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetPRExpiry(testCtx, pr5, closed); err != nil {
		t.Fatal(err)
	}
	r, err := m.Get(testCtx, "posts/7/100/5/C1")
	if err != nil || !r.Expires.Equal(closed) {
		t.Errorf("post expiry %v, err %v", r.Expires, err)
	}
	if err := db.DeleteRepository(testCtx, pr5.Installation, pr5.Repository); err != nil {
		t.Fatal(err)
	}
	if ks := keys(t, m, postsPrefix); !slices.Equal(ks, []string{"posts/7/200/5/C1"}) {
		t.Errorf("posts left %v, want only the other repository's", ks)
	}
}
