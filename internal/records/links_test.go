// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/store"
)

var (
	alice   = chat.User{Tenant: "T1", ID: "U1"}
	bob     = chat.User{Tenant: "T1", ID: "U2"}
	linked  = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	testCtx = context.Background()
)

func newDB(t *testing.T) (*DB, *store.Memory) {
	t.Helper()
	m := store.NewMemory()
	return New(m), m
}

func link(id GitHubUserID, login string, u chat.User) Link {
	return Link{GitHubUserID: id, GitHubLogin: login, Chat: u, Source: SourceSelf, LinkedAt: linked}
}

func keys(t *testing.T, s store.Store, prefix string) []string {
	t.Helper()
	recs, err := s.List(testCtx, prefix)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		out = append(out, r.Key)
	}
	return out
}

func logins(ls []Link) []string {
	var out []string
	for _, l := range ls {
		out = append(out, l.GitHubLogin)
	}
	return out
}

func mustLinksFor(t *testing.T, db *DB, u chat.User) []Link {
	t.Helper()
	ls, err := db.LinksFor(testCtx, u)
	if err != nil {
		t.Fatal(err)
	}
	return ls
}

func TestPutLinkWritesLinkAndPointer(t *testing.T) {
	db, s := newDB(t)
	want := link(42, "octocat", alice)
	if _, _, err := db.PutLink(testCtx, want); err != nil {
		t.Fatal(err)
	}

	if got := keys(t, s, ""); !slices.Equal(got, []string{"links/42", "links_by_chat/T1/U1/42"}) {
		t.Errorf("keys = %v", got)
	}
	r, err := s.Get(testCtx, "links/42")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(r.Value, &doc); err != nil {
		t.Fatal(err)
	}
	wantDoc := map[string]any{
		"github_user_id": 42.0, "github_login": "octocat", "chat_tenant_id": "T1",
		"chat_user_id": "U1", "source": "self_oauth", "linked_at": "2026-12-17T10:00:00Z",
	}
	for k, v := range wantDoc {
		if doc[k] != v {
			t.Errorf("stored %s = %v, want %v", k, doc[k], v)
		}
	}

	got, found, err := db.Link(testCtx, 42)
	if err != nil || !found {
		t.Fatalf("Link = %v, %v", found, err)
	}
	if got != want {
		t.Errorf("Link = %+v, want %+v", got, want)
	}
	if ls := mustLinksFor(t, db, alice); len(ls) != 1 || ls[0] != want {
		t.Errorf("LinksFor = %+v", ls)
	}
}

func TestLinkMissing(t *testing.T) {
	db, _ := newDB(t)
	_, found, err := db.Link(testCtx, 7)
	if err != nil || found {
		t.Errorf("Link = %v, %v, want not found", found, err)
	}
	if ls := mustLinksFor(t, db, alice); len(ls) != 0 {
		t.Errorf("LinksFor = %+v, want none", ls)
	}
}

func TestPutLinkRefusesIncompleteLink(t *testing.T) {
	db, s := newDB(t)
	for _, l := range []Link{
		link(0, "x", alice),
		link(1, "x", chat.User{Tenant: "T1"}),
		link(1, "x", chat.User{ID: "U1"}),
	} {
		if _, _, err := db.PutLink(testCtx, l); err == nil {
			t.Errorf("PutLink(%+v) succeeded", l)
		}
	}
	if got := keys(t, s, ""); len(got) != 0 {
		t.Errorf("keys = %v, want none", got)
	}
}

func TestTwoGitHubAccountsForOneUser(t *testing.T) {
	db, _ := newDB(t)
	for _, l := range []Link{link(42, "octocat", alice), link(7, "octo-work", alice)} {
		if _, _, err := db.PutLink(testCtx, l); err != nil {
			t.Fatal(err)
		}
	}
	// Key order: "7" sorts after "42".
	if got := logins(mustLinksFor(t, db, alice)); !slices.Equal(got, []string{"octocat", "octo-work"}) {
		t.Errorf("LinksFor = %v", got)
	}
}

func TestLinkReplacedByAnotherChatUser(t *testing.T) {
	db, s := newDB(t)
	if _, found, err := db.PutLink(testCtx, link(42, "octocat", alice)); err != nil || found {
		t.Fatalf("first PutLink: replaced %v, %v", found, err)
	}
	// A pointer left behind for a third user must not be taken for the
	// previous holder: the link record says who that was.
	carol := chat.User{Tenant: "T1", ID: "U3"}
	if _, err := s.Put(testCtx, store.Record{Key: linkPointerKey(carol, 42), Value: emptyValue}); err != nil {
		t.Fatal(err)
	}
	prev, found, err := db.PutLink(testCtx, link(42, "octocat", bob))
	if err != nil {
		t.Fatal(err)
	}
	if !found || prev != link(42, "octocat", alice) {
		t.Errorf("replaced %+v, %v, want alice's link", prev, found)
	}
	if err := s.Delete(testCtx, linkPointerKey(carol, 42)); err != nil {
		t.Fatal(err)
	}
	if ls := mustLinksFor(t, db, alice); len(ls) != 0 {
		t.Errorf("first user's links = %+v, want none", ls)
	}
	if got := logins(mustLinksFor(t, db, bob)); !slices.Equal(got, []string{"octocat"}) {
		t.Errorf("second user's links = %v", got)
	}
	if got := keys(t, s, "links_by_chat/"); !slices.Equal(got, []string{"links_by_chat/T1/U2/42"}) {
		t.Errorf("pointers = %v, want only the second user's", got)
	}
}

func TestLinksForIgnoresStalePointers(t *testing.T) {
	db, s := newDB(t)
	// A pointer left behind with no link, as after a crash between the two
	// writes.
	if _, err := s.Put(testCtx, store.Record{Key: linkPointerKey(alice, 5), Value: emptyValue}); err != nil {
		t.Fatal(err)
	}
	// A pointer whose link now belongs to someone else, as after a crash
	// before the old pointer was deleted.
	if _, _, err := db.PutLink(testCtx, link(42, "octocat", bob)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(testCtx, store.Record{Key: linkPointerKey(alice, 42), Value: emptyValue}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.PutLink(testCtx, link(9, "mine", alice)); err != nil {
		t.Fatal(err)
	}
	if got := logins(mustLinksFor(t, db, alice)); !slices.Equal(got, []string{"mine"}) {
		t.Errorf("LinksFor = %v, want only the user's own link", got)
	}
}

func TestLinksForDoesNotMixUsers(t *testing.T) {
	db, _ := newDB(t)
	u1 := chat.User{Tenant: "T1", ID: "U1"}
	u10 := chat.User{Tenant: "T1", ID: "U10"}
	other := chat.User{Tenant: "T10", ID: "U1"}
	slash := chat.User{Tenant: "T1", ID: "U1/2"}
	for i, u := range []chat.User{u1, u10, other, slash} {
		if _, _, err := db.PutLink(testCtx, link(GitHubUserID(i+1), u.Tenant+":"+u.ID, u)); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []chat.User{u1, u10, other, slash} {
		got := logins(mustLinksFor(t, db, u))
		if want := []string{u.Tenant + ":" + u.ID}; !slices.Equal(got, want) {
			t.Errorf("LinksFor(%v) = %v, want %v", u, got, want)
		}
	}
}

func TestLinks(t *testing.T) {
	db, s := newDB(t)
	if ls, err := db.Links(testCtx); err != nil || len(ls) != 0 {
		t.Fatalf("Links on an empty store = %+v, %v", ls, err)
	}
	// One chat user with two accounts, and one stored under another tenant.
	carol := chat.User{Tenant: "T2", ID: "U1"}
	want := []Link{link(7, "octo-work", alice), link(42, "octocat", alice), link(100, "carol", carol)}
	for _, l := range want {
		if _, _, err := db.PutLink(testCtx, l); err != nil {
			t.Fatal(err)
		}
	}
	// Records of the same people that are not links.
	if _, err := db.ClaimLinkState(testCtx, "9", linked); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreatePerson(testCtx, samplePerson(8)); err != nil {
		t.Fatal(err)
	}
	if got, err := db.Links(testCtx); err != nil || !slices.Equal(got, want) {
		t.Errorf("Links = %+v, %v; want %+v", got, err, want)
	}
	if err := db.DeleteLink(testCtx, alice, 42); err != nil {
		t.Fatal(err)
	}
	if got, err := db.Links(testCtx); err != nil || !slices.Equal(got, []Link{want[0], want[2]}) {
		t.Errorf("Links after one was deleted = %+v, %v", got, err)
	}

	for _, value := range []string{`"damaged"`, `{"github_user_id":7}`} {
		if _, err := s.Put(testCtx, store.Record{Key: "links/9", Value: []byte(value)}); err != nil {
			t.Fatal(err)
		}
		if got, err := db.Links(testCtx); !isDamaged(err, "links/9") {
			t.Errorf("Links with %s stored = %+v, %v; want a damaged record", value, got, err)
		}
	}
}

func TestDeleteLink(t *testing.T) {
	db, s := newDB(t)
	for _, l := range []Link{link(42, "octocat", alice), link(7, "octo-work", alice)} {
		if _, _, err := db.PutLink(testCtx, l); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.DeleteLink(testCtx, alice, 42); err != nil {
		t.Fatal(err)
	}
	if got := logins(mustLinksFor(t, db, alice)); !slices.Equal(got, []string{"octo-work"}) {
		t.Errorf("LinksFor = %v", got)
	}
	if got := keys(t, s, ""); !slices.Equal(got, []string{"links/7", "links_by_chat/T1/U1/7"}) {
		t.Errorf("keys = %v", got)
	}
	// Deleting again, or a link never made, succeeds.
	if err := db.DeleteLink(testCtx, alice, 42); err != nil {
		t.Error(err)
	}
	if err := db.DeleteLink(testCtx, bob, 99); err != nil {
		t.Error(err)
	}
}

func TestDeleteLinkLeavesAnotherUsersLink(t *testing.T) {
	db, s := newDB(t)
	if _, _, err := db.PutLink(testCtx, link(42, "octocat", bob)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(testCtx, store.Record{Key: linkPointerKey(alice, 42), Value: emptyValue}); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteLink(testCtx, alice, 42); err != nil {
		t.Fatal(err)
	}
	if _, found, err := db.Link(testCtx, 42); err != nil || !found {
		t.Errorf("the other user's link: found %v, %v", found, err)
	}
	if got := keys(t, s, "links_by_chat/"); !slices.Equal(got, []string{"links_by_chat/T1/U2/42"}) {
		t.Errorf("pointers = %v, want the stale one gone and the owner's kept", got)
	}
}

func TestClaimLinkState(t *testing.T) {
	db, s := newDB(t)
	expires := linked.Add(10 * time.Minute)
	if used, err := db.LinkStateClaimed(testCtx, "abc"); err != nil || used {
		t.Errorf("before the claim, claimed = %v, %v", used, err)
	}
	claimed, err := db.ClaimLinkState(testCtx, "abc", expires)
	if err != nil || !claimed {
		t.Fatalf("first claim = %v, %v", claimed, err)
	}
	if used, err := db.LinkStateClaimed(testCtx, "abc"); err != nil || !used {
		t.Errorf("after the claim, claimed = %v, %v", used, err)
	}
	claimed, err = db.ClaimLinkState(testCtx, "abc", expires)
	if err != nil || claimed {
		t.Errorf("second claim = %v, %v, want false", claimed, err)
	}
	claimed, err = db.ClaimLinkState(testCtx, "abd", expires)
	if err != nil || !claimed {
		t.Errorf("another state = %v, %v", claimed, err)
	}
	r, err := s.Get(testCtx, "link_states/abc")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Expires.Equal(expires) {
		t.Errorf("expiry = %v, want %v", r.Expires, expires)
	}
	if _, err := db.ClaimLinkState(testCtx, "", expires); err == nil {
		t.Error("an empty state ID was claimed")
	}
}

func TestSetLinkLogin(t *testing.T) {
	db, _ := newDB(t)
	if _, _, err := db.PutLink(testCtx, link(1, "old", alice)); err != nil {
		t.Fatal(err)
	}
	if err := db.SetLinkLogin(testCtx, alice, 1, "new"); err != nil {
		t.Fatal(err)
	}
	l, _, err := db.Link(testCtx, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := link(1, "new", alice)
	if l != want {
		t.Errorf("link = %+v, want %+v", l, want)
	}

	// The link now belongs to bob: alice's stale view changes nothing.
	if _, _, err := db.PutLink(testCtx, link(1, "new", bob)); err != nil {
		t.Fatal(err)
	}
	if err := db.SetLinkLogin(testCtx, alice, 1, "other"); err != nil {
		t.Fatal(err)
	}
	if l, _, _ := db.Link(testCtx, 1); l.GitHubLogin != "new" || l.Chat != bob {
		t.Errorf("link = %+v, want bob's link unchanged", l)
	}

	// A link that has gone is not written again.
	if err := db.SetLinkLogin(testCtx, alice, 2, "nobody"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := db.Link(testCtx, 2); found {
		t.Error("SetLinkLogin created a link")
	}
}

func TestLoginSeen(t *testing.T) {
	db, mem := newDB(t)
	if _, _, err := db.PutLink(testCtx, link(1, "old", alice)); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		id    GitHubUserID
		login string
		want  string
	}{
		{1, "", "old"},
		{1, "new", "new"},
		{1, "new", "new"},
		{1, "New", "New"},
		{2, "stranger", "New"},
		{0, "nobody", "New"},
	} {
		if err := db.LoginSeen(testCtx, tt.id, tt.login); err != nil {
			t.Fatal(err)
		}
		l, _, err := db.Link(testCtx, 1)
		if err != nil {
			t.Fatal(err)
		}
		if l != link(1, tt.want, alice) {
			t.Errorf("after %d %q the link is %+v", tt.id, tt.login, l)
		}
	}
	if got := keys(t, mem, "links/"); len(got) != 1 {
		t.Errorf("links %v", got)
	}
}

// busyStore has every Put lose to another change of the same record.
type busyStore struct{ store.Store }

func (busyStore) Put(context.Context, store.Record) (store.Version, error) {
	return "", store.ErrConflict
}

// A login that loses to another change of the link is left for the next time.
func TestLoginSeenDuringAnotherChange(t *testing.T) {
	db, mem := newDB(t)
	if _, _, err := db.PutLink(testCtx, link(1, "old", alice)); err != nil {
		t.Fatal(err)
	}
	busy := New(busyStore{mem})
	if err := busy.SetLinkLogin(testCtx, alice, 1, "new"); !errors.Is(err, ErrConflict) {
		t.Fatalf("SetLinkLogin: %v, want ErrConflict", err)
	}
	if err := busy.LoginSeen(testCtx, 1, "new"); err != nil {
		t.Errorf("LoginSeen: %v", err)
	}
}
