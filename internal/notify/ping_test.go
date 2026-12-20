package notify

import (
	"errors"
	"testing"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/records"
)

var (
	pingUser  = records.Ping{User: chat.User{Tenant: "T1", ID: "U7"}}
	pingGroup = records.Ping{Group: chat.Group{ID: "S7"}}
)

// mentions are the people and groups a message mentions, and so notifies.
func mentions(m chat.Message) []records.Ping {
	var out []records.Ping
	for _, l := range m.AllLines() {
		for _, s := range l {
			switch s.Kind {
			case chat.SpanUser:
				out = append(out, records.Ping{User: s.User})
			case chat.SpanGroup:
				out = append(out, records.Ping{Group: s.Group})
			}
		}
	}
	return out
}

// wantMentions checks who a message mentions. A zero want is nobody.
func wantMentions(t *testing.T, what string, m chat.Message, want records.Ping) {
	t.Helper()
	got := mentions(m)
	if want == (records.Ping{}) {
		if len(got) != 0 {
			t.Errorf("%s mentions %+v, want nobody", what, got)
		}
		return
	}
	if len(got) != 1 || got[0] != want {
		t.Errorf("%s mentions %+v, want %+v", what, got, want)
	}
}

func pinging(r records.Rule, p records.Ping) records.Rule {
	r.Ping = p
	return r
}

// A post pings once. Its edits keep the mention, and its follow-ups on approval
// and merge have none.
func TestAPostPingsOnce(t *testing.T) {
	for name, ping := range map[string]records.Ping{"a user": pingUser, "a group": pingGroup, "nobody": {}} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.addRule(t, pinging(modes(rule(chan1, true), records.ModeThread, records.ModeMessage, records.ModeNone), ping))
			e.deliver(t, teamed(open()))
			e.deliver(t, teamed(labels(open(), "backend")))
			e.deliver(t, teamed(approvedPR()))
			e.deliver(t, mergedTeamed())
			posts := e.posts()
			if len(posts) != 2 || len(e.replies()) != 1 || len(e.edits()) != 2 {
				t.Fatalf("%d posts, %d replies, %d edits; want the post and the merge, the approval, and an edit for each",
					len(posts), len(e.replies()), len(e.edits()))
			}
			wantMentions(t, "the post", posts[0].Message, ping)
			wantMentions(t, "the merge", posts[1].Message, records.Ping{})
			wantMentions(t, "the approval", e.replies()[0].Message, records.Ping{})
			for _, c := range e.chat.CallsOf(chattest.OpEdit) {
				wantMentions(t, "an edit", c.Message, ping)
			}
		})
	}
}

// An edit mentions whoever the post did, whatever the rule says by then.
func TestAnEditMentionsNobodyNew(t *testing.T) {
	for name, tt := range map[string]struct{ before, after records.Ping }{
		"added":   {records.Ping{}, pingUser},
		"changed": {pingUser, pingGroup},
		"removed": {pingGroup, records.Ping{}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			r := e.addRule(t, pinging(rule(chan1, true), tt.before))
			e.deliver(t, teamed(open()))
			r.Ping = tt.after
			if _, err := e.db.PutRule(ctx, r); err != nil {
				t.Fatal(err)
			}
			e.deliver(t, teamed(approvedPR()))
			if len(e.edits()) != 1 {
				t.Fatalf("%d edits, want 1", len(e.edits()))
			}
			wantMentions(t, "the edit", e.chat.CallsOf(chattest.OpEdit)[0].Message, tt.before)
		})
	}
}

// A pull request that has its approvals when it is first posted needs no
// review, so nobody is pinged, then or if it loses them.
func TestAPostThatNeedsNoReviewPingsNobody(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, pinging(rule(chan1, true), pingUser))
	e.deliver(t, teamed(approvedPR()))
	e.deliver(t, teamed(open()))
	if len(e.posts()) != 1 || len(e.edits()) != 1 {
		t.Fatalf("%d posts, %d edits; want one of each", len(e.posts()), len(e.edits()))
	}
	wantMentions(t, "the post", e.posts()[0].Message, records.Ping{})
	wantMentions(t, "the edit", e.chat.CallsOf(chattest.OpEdit)[0].Message, records.Ping{})
}

// When two rules in a channel match, the first decides the ping.
func TestTheFirstRuleDecidesThePing(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, pinging(rule(chan1, true), pingGroup))
	e.addRule(t, pinging(rule(chan1, true), pingUser))
	e.deliver(t, teamed(open()))
	if len(e.posts()) != 1 {
		t.Fatalf("%d posts, want 1", len(e.posts()))
	}
	wantMentions(t, "the post", e.posts()[0].Message, pingGroup)
}

// A post that fails is made again by the redelivery, with its ping.
func TestAPostMadeAgainPings(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, pinging(rule(chan1, true), pingUser))
	e.chat.Fail(chattest.ErrRetryable)
	e.gh.set(teamed(open()))
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("PullRequestChanged = %v, want the post's error", err)
	}
	e.chat.Fail(nil)
	e.deliver(t, teamed(open()))
	p, found := e.post(t, chan1)
	m, ok := e.chat.Message(p.Ref)
	if !found || !ok || p.Ping != pingUser {
		t.Fatalf("post %+v, found %v, message %v", p, found, ok)
	}
	wantMentions(t, "the post", m, pingUser)
}
