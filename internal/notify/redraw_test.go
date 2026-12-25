package notify

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/store"
)

// shows checks the state a channel's post is recorded to show, and the icon
// its message has.
func (e *env) shows(t *testing.T, c chat.Channel, state records.PostState, icon chat.Icon) {
	t.Helper()
	p, found := e.post(t, c)
	if !found {
		t.Fatalf("no post in %s", c.ID)
	}
	if p.Shown != state {
		t.Errorf("the post in %s is recorded as %q, want %q", c.ID, p.Shown, state)
	}
	m, ok := e.chat.Message(p.Ref)
	if !ok || m.Card == nil {
		t.Fatalf("the post in %s is %+v, want a card", c.ID, m)
	}
	if m.Card.Icon != icon {
		t.Errorf("the post in %s has the icon %q, want %q", c.ID, m.Card.Icon, icon)
	}
}

func TestThePostShowsTheState(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	for i, step := range []struct {
		name  string
		pr    githubapp.PullRequest
		state records.PostState
		icon  chat.Icon
	}{
		{"opened", teamed(open()), records.PostOpen, chat.IconReviewRequested},
		{"approved", teamed(approvedPR()), records.PostApproved, chat.IconApproved},
		{"approval lost", teamed(open()), records.PostOpen, chat.IconReviewRequested},
		{"closed", closedPR(teamed(open()), closedAt), records.PostClosed, chat.IconClosed},
		{"reopened", teamed(open()), records.PostOpen, chat.IconReviewRequested},
		{"approved again", teamed(approvedPR()), records.PostApproved, chat.IconApproved},
		{"merged", mergedTeamed(), records.PostMerged, chat.IconMerged},
	} {
		t.Run(step.name, func(t *testing.T) {
			// The repeat edits nothing.
			e.deliver(t, step.pr)
			e.deliver(t, step.pr)
			e.shows(t, chan1, step.state, step.icon)
			if got := len(e.edits()); got != i {
				t.Errorf("%d edits so far, want %d", got, i)
			}
		})
	}
	if got := len(e.posts()); got != 1 {
		t.Errorf("%d posts, want 1", got)
	}
	if got := len(e.replies()); got != 0 {
		t.Errorf("%d replies, want none: the rule's follow-ups are off", got)
	}
}

func TestAPostAlreadyApprovedStartsApproved(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, teamed(approvedPR()))
	e.shows(t, chan1, records.PostApproved, chat.IconApproved)
	if got := len(e.edits()); got != 0 {
		t.Errorf("%d edits, want none", got)
	}
}

// An edit shows the rest of the post as it is at that time too.
func TestAnEditShowsThePullRequestAsItIs(t *testing.T) {
	e := newEnv(t)
	r := e.addRule(t, rule(chan1, true))
	e.deliver(t, teamed(open()))
	r.Card = records.CardSmall
	if _, err := e.db.PutRule(ctx, r); err != nil {
		t.Fatal(err)
	}
	pr := labels(teamed(approvedPR()), "bug")
	pr.Title = "Add rate limits"
	e.deliver(t, pr)
	p, _ := e.post(t, chan1)
	m, _ := e.chat.Message(p.Ref)
	if got := m.PlainText(); !strings.Contains(got, "Add rate limits") || !strings.Contains(got, "bug") || !m.Card.Collapsed {
		t.Errorf("the post is %q, collapsed %v; want the new title, the label and the small card", got, m.Card.Collapsed)
	}
}

func TestAPostWhoseRuleIsGoneIsNotEdited(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, teamed(open()))
	if err := e.db.DeleteRule(ctx, 1); err != nil {
		t.Fatal(err)
	}
	e.deliver(t, mergedTeamed())
	e.shows(t, chan1, records.PostOpen, chat.IconReviewRequested)
}

func TestAnEditThatFailsIsMadeByTheRedelivery(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, teamed(open()))

	e.chat.Fail(chattest.ErrRetryable)
	e.gh.set(mergedTeamed())
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("PullRequestChanged = %v, want the edit's error", err)
	}
	// The edit may have been made all the same, as after a timeout.
	e.shows(t, chan1, records.PostUnknown, chat.IconReviewRequested)
	e.chat.Fail(nil)
	e.deliver(t, mergedTeamed())
	e.shows(t, chan1, records.PostMerged, chat.IconMerged)
}

// A post that cannot be edited, as when someone deleted it, does not fail
// the webhook or hold up another channel's.
func TestAnEditThatCannotBeMadeIsDropped(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.addRule(t, rule(chan2, true))
	e.deliver(t, teamed(open()))
	p, _ := e.post(t, chan1)
	p.Ref = "C1/gone"
	if _, err := e.db.PutPost(ctx, p); err != nil {
		t.Fatal(err)
	}
	e.deliver(t, mergedTeamed())
	if p, _ := e.post(t, chan1); p.Shown != records.PostMerged {
		t.Errorf("the post that is gone is recorded as %q, want it not tried again", p.Shown)
	}
	e.shows(t, chan2, records.PostMerged, chat.IconMerged)
	if pr, _ := e.record(t); pr.State != records.PRMerged {
		t.Error("the record was not saved")
	}
}

// editing is a sender that hands each edit to a function, which may make it
// with the sender.
type editing struct {
	*chattest.Fake
	edit func(chat.MessageRef, chat.Message) error
}

func (s *editing) Edit(_ context.Context, ref chat.MessageRef, m chat.Message) error {
	return s.edit(ref, m)
}

// One webhook's edit reaches the chat platform after a later one's, and its
// answer is lost. The record of the later edit must not be believed.
func TestAnEditThatMayHaveBeenMadeIsMadeAgain(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, teamed(open()))
	e.engine.sender = &editing{e.chat, func(ref chat.MessageRef, m chat.Message) error {
		e.engine.sender = e.chat
		e.deliver(t, mergedTeamed())
		if err := e.chat.Edit(ctx, ref, m); err != nil {
			t.Error(err)
		}
		return chattest.ErrRetryable
	}}
	e.gh.set(teamed(approvedPR()))
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("PullRequestChanged = %v, want the edit's error", err)
	}
	e.deliver(t, mergedTeamed())
	e.shows(t, chan1, records.PostMerged, chat.IconMerged)
}

// untilDone is a store that refuses a finished context, as one reached over a
// network does.
type untilDone struct{ store.Store }

func (s untilDone) Get(ctx context.Context, key string) (store.Record, error) {
	if err := ctx.Err(); err != nil {
		return store.Record{}, err
	}
	return s.Store.Get(ctx, key)
}

func (s untilDone) Put(ctx context.Context, rec store.Record) (store.Version, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return s.Store.Put(ctx, rec)
}

func (s untilDone) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Store.Delete(ctx, key)
}

// The webhook's time runs out during the edit. That what the post shows is
// not known must still be recorded.
func TestAnEditThatUsesUpTheWebhooksTimeIsRecordedAsUnknown(t *testing.T) {
	e := newEnvOver(t, store.NewMemory(), func(s store.Store) store.Store { return untilDone{s} })
	e.addRule(t, rule(chan1, true))
	e.deliver(t, teamed(open()))
	webhook, cancel := context.WithCancel(ctx)
	defer cancel()
	e.engine.sender = &editing{e.chat, func(chat.MessageRef, chat.Message) error {
		cancel()
		return webhook.Err()
	}}
	e.gh.set(teamed(approvedPR()))
	if err := e.engine.PullRequestChanged(webhook, target, Hint{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("PullRequestChanged = %v, want the edit's error", err)
	}
	e.shows(t, chan1, records.PostUnknown, chat.IconReviewRequested)
}

// With nothing to follow up, a post another webhook is sending is left to it.
func TestAPostStillBeingSentDoesNotHoldUpOtherWebhooks(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, approvedPR())
	before := len(e.chat.Calls()) // the author's DM
	if _, _, err := e.db.ClaimPost(ctx, ref, chan1, 1, clock, time.Time{}); err != nil {
		t.Fatal(err)
	}
	e.deliver(t, approvedPR())
	if calls := e.chat.Calls()[before:]; len(e.waits) != 0 || len(calls) != 0 {
		t.Errorf("waits %v, calls %+v; want none", e.waits, calls)
	}
}

// A webhook edits the post and then fails, and the pull request goes back to
// what its record says before the webhook comes again. No change is left to
// see, but the post shows the wrong state.
func TestAnEditIsUndoneThoughThePullRequestLooksUnchanged(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone))
	e.deliver(t, teamed(open()))
	e.engine.sender = &editing{e.chat, func(ref chat.MessageRef, m chat.Message) error {
		err := e.chat.Edit(ctx, ref, m)
		e.chat.Fail(chattest.ErrRetryable) // the reply that follows
		return err
	}}
	e.gh.set(teamed(approvedPR()))
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("PullRequestChanged = %v, want the reply's error", err)
	}
	e.shows(t, chan1, records.PostApproved, chat.IconApproved)
	e.engine.sender = e.chat
	e.chat.Fail(nil)
	e.deliver(t, teamed(open()))
	e.shows(t, chan1, records.PostOpen, chat.IconReviewRequested)
}

// A webhook that read the pull request before it merged edits the post after
// the merge's webhook did, and then cannot put it back.
func TestAnEditOverAFinalStateIsPutRightByTheRedelivery(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, teamed(open()))
	e.gh.set(teamed(approvedPR()))
	e.gh.before = func() {
		e.deliver(t, mergedTeamed())
		e.gh.before = func() { e.chat.Fail(chattest.ErrRetryable) }
	}
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("PullRequestChanged = %v, want the second pass's error", err)
	}
	e.chat.Fail(nil)
	e.deliver(t, mergedTeamed())
	e.shows(t, chan1, records.PostMerged, chat.IconMerged)
}

func TestThePostIsEditedBeforeTheFollowUp(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeNone, records.ModeThread, records.ModeNone))
	e.deliver(t, teamed(open()))
	e.deliver(t, mergedTeamed())
	var ops []chattest.Op
	for _, c := range e.chat.Calls() {
		if c.Op != chattest.OpDM {
			ops = append(ops, c.Op)
		}
	}
	if want := []chattest.Op{chattest.OpPost, chattest.OpEdit, chattest.OpReply}; !slices.Equal(ops, want) {
		t.Errorf("calls %q, want %q", ops, want)
	}
}

// beforePut runs a function once, just before a write of a key that replaces
// a record.
type beforePut struct {
	store.Store
	key string
	f   func()
}

func (b *beforePut) Put(ctx context.Context, rec store.Record) (store.Version, error) {
	if f := b.f; f != nil && rec.Key == b.key && rec.Version != "" {
		b.f = nil
		f()
	}
	return b.Store.Put(ctx, rec)
}

// Two webhooks edit the post at once, and the later state is written first.
// The other's edit came last, so it must put the later state back.
func TestAnEditOverALaterOneIsPutRight(t *testing.T) {
	hook := &beforePut{key: "posts/7/100/5/C1"}
	e := newEnvOver(t, store.NewMemory(), func(s store.Store) store.Store {
		hook.Store = s
		return hook
	})
	e.addRule(t, rule(chan1, true))
	e.deliver(t, teamed(open()))

	hook.f = func() {
		// The other webhook edits the post to show the merge and records
		// it. This one's edit, which the fake has already made, stands in
		// for one that reaches Slack after it.
		p, _ := e.post(t, chan1)
		stale, _ := e.chat.Message(p.Ref)
		e.deliver(t, mergedTeamed())
		e.shows(t, chan1, records.PostMerged, chat.IconMerged)
		if err := e.chat.Edit(ctx, p.Ref, stale); err != nil {
			t.Error(err)
		}
	}
	e.gh.set(teamed(approvedPR()))
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); err != nil {
		t.Fatal(err)
	}
	if hook.f != nil {
		t.Fatal("the post's record was not written")
	}
	e.shows(t, chan1, records.PostMerged, chat.IconMerged)
}

// The pull request merges between one webhook's read of it and its post. The
// webhook for the merge finds no post to edit, so the first one edits its own.
func TestAPostMadeOldByAMergeIsPutRight(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, open())

	e.gh.set(teamed(open()))
	e.gh.before = func() { e.deliver(t, mergedTeamed()) }
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); err != nil {
		t.Fatal(err)
	}
	if got := len(e.posts()); got != 1 {
		t.Fatalf("%d posts, want 1", got)
	}
	e.shows(t, chan1, records.PostMerged, chat.IconMerged)
	if got := len(e.edits()); got != 1 {
		t.Errorf("%d edits, want 1", got)
	}
}

// The pull request merges while its post is being sent, and setting the
// expiry rewrites the post's record. The message must still get into it.
func TestAPostSentWhileThePullRequestMergesIsKept(t *testing.T) {
	const key = "posts/7/100/5/C1"
	hook := &beforePut{key: key}
	e := newEnvOver(t, store.NewMemory(), func(s store.Store) store.Store {
		hook.Store = s
		return hook
	})
	e.addRule(t, pinging(rule(chan1, true), pingUser))
	e.deliver(t, open())
	want := closedAt.Add(router.Retention)
	hook.f = func() {
		old, _ := e.record(t)
		next, _ := router.Diff(ref, &old, mergedTeamed(), 0)
		if _, err := e.db.SavePR(ctx, next); err != nil {
			t.Error(err)
		}
		if err := e.db.SetPRExpiry(ctx, ref, want); err != nil {
			t.Error(err)
		}
		e.gh.set(mergedTeamed())
	}
	e.gh.set(teamed(open()))
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); err != nil {
		t.Fatal(err)
	}
	e.shows(t, chan1, records.PostMerged, chat.IconMerged)
	if got := len(e.posts()); got != 1 {
		t.Errorf("%d posts, want 1", got)
	}
	// The edit keeps the ping, which was written with the message.
	p, _ := e.post(t, chan1)
	m, _ := e.chat.Message(p.Ref)
	wantMentions(t, "the post", m, pingUser)
	// Writing the record again kept its expiry.
	if r, err := e.mem.Get(ctx, key); err != nil || !r.Expires.Equal(want) {
		t.Errorf("the post's record expires %v, err %v; want %v", r.Expires, err, want)
	}
}

// A post from before posts had cards becomes one when its state changes.
func TestAnOldPostBecomesACard(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, open())
	old, err := e.chat.Post(ctx, chan1, chat.NewMessage(chat.Line{chat.Text("an old post")}))
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := e.db.ClaimPost(ctx, ref, chan1, 1, clock, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	p.Ref = old
	if _, err := e.db.PutPost(ctx, p); err != nil {
		t.Fatal(err)
	}
	e.deliver(t, approvedPR())
	e.shows(t, chan1, records.PostApproved, chat.IconApproved)
	if got := len(e.posts()); got != 1 || !slices.Equal(e.keys(t, "posts/"), []string{"posts/7/100/5/C1"}) {
		t.Errorf("%d posts, keys %q; want the old one alone", got, e.keys(t, "posts/"))
	}
}
