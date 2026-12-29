// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// shows checks the state a channel's post is recorded to show, and the icon
// its message has.
func (e *env) shows(t *testing.T, c chat.Channel, state records.PostState, icon chat.Icon) {
	t.Helper()
	p, found := e.post(t, c)
	if !found {
		t.Fatalf("no post in %s", c.ID)
	}
	if p.State != state {
		t.Errorf("the post in %s is recorded as %q, want %q", c.ID, p.State, state)
	}
	m, ok := e.chat.Message(p.Message)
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
	m, _ := e.chat.Message(p.Message)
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

func TestAnEditThatFailsIsMadeAgain(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, teamed(open()))

	e.chat.Fail(chattest.ErrRetryable)
	e.deliverFailing(t, mergedTeamed())
	// The edit may have been made all the same, as after a timeout.
	e.shows(t, chan1, records.PostUnknown, chat.IconReviewRequested)
	e.chat.Fail(nil)
	e.catchUp(t)
	e.shows(t, chan1, records.PostMerged, chat.IconMerged)
}

// A post that cannot be edited, as when someone deleted it, does not hold up
// another channel's.
func TestAnEditThatCannotBeMadeIsDropped(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.addRule(t, rule(chan2, true))
	e.deliver(t, teamed(open()))
	p, _ := e.post(t, chan1)
	p.Notes["post"] = "C1/gone"
	if _, err := e.db.SaveShown(ctx, p.Shown); err != nil {
		t.Fatal(err)
	}
	e.deliver(t, mergedTeamed())
	tries := e.chat.Tries(chattest.OpEdit)
	e.deliver(t, mergedTeamed())
	if got := e.chat.Tries(chattest.OpEdit); got != tries {
		t.Errorf("%d more edits of a post that is gone, want none", got-tries)
	}
	e.shows(t, chan2, records.PostMerged, chat.IconMerged)
}

// The platform makes an edit and its answer is lost, and the pull request goes
// back to what it was. The post must come to show that.
func TestAnEditThatMayHaveBeenMadeIsMadeAgain(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, teamed(open()))
	e.chat.LoseOp(chattest.OpEdit, chattest.ErrRetryable)
	e.deliverFailing(t, teamed(approvedPR()))
	e.shows(t, chan1, records.PostUnknown, chat.IconApproved)
	e.chat.LoseOp(chattest.OpEdit, nil)
	e.gh.set(teamed(open()))
	if err := e.handle(aboutPR); err != nil {
		t.Fatal(err)
	}
	e.catchUp(t)
	e.shows(t, chan1, records.PostOpen, chat.IconReviewRequested)
}

// A post is edited and the reply that follows fails, and the pull request goes
// back to what it was. The post shows that, and the reply is no longer true.
func TestAnEditIsUndoneWhileTheReplyWaits(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone))
	e.deliver(t, teamed(open()))
	e.chat.FailOp(chattest.OpReply, chattest.ErrRetryable)
	e.deliverFailing(t, teamed(approvedPR()))
	e.shows(t, chan1, records.PostApproved, chat.IconApproved)
	e.gh.set(teamed(open()))
	if err := e.handle(aboutPR); err != nil {
		t.Fatal(err)
	}
	e.chat.FailOp(chattest.OpReply, nil)
	e.catchUp(t)
	e.shows(t, chan1, records.PostOpen, chat.IconReviewRequested)
	if got := len(e.replies()); got != 0 {
		t.Errorf("%d replies, want none about an approval that is gone", got)
	}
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

// The pull request merges after one webhook's pass has read it and before that
// pass saves it. It is then as one that is seen first when it has merged.
func TestAMergeBetweenTheReadAndTheSave(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, open())

	e.gh.set(teamed(open()))
	e.gh.before = func() { e.deliver(t, mergedTeamed()) }
	e.event(aboutPR)
	// The first webhook's pass starts again, and finds nothing to post.
	if got := len(e.posts()); got != 0 {
		t.Fatalf("%d posts of a pull request that has merged, want none", got)
	}
}

// The pull request merges while its post is being sent. The post is there for the
// merge's entry to edit, and keeps its ping.
func TestAMergeWhileThePostIsSent(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, pinging(rule(chan1, true), pingUser))
	e.deliver(t, open())
	merge := func() error {
		e.gh.set(mergedTeamed())
		return e.r.Handle(ctx, githubapp.Delivery{GUID: guid, Event: aboutPR}, e.time())
	}
	e.sender = posting{e.chat, func() error { return merge() }}
	e.deliver(t, teamed(open()))
	e.shows(t, chan1, records.PostMerged, chat.IconMerged)
	if got := len(e.posts()); got != 1 {
		t.Errorf("%d posts, want 1", got)
	}
	p, _ := e.post(t, chan1)
	m, _ := e.chat.Message(p.Message)
	wantMentions(t, "the post", m, pingUser)
}

// posting calls f before each post, and fails the post if f does.
type posting struct {
	chat.Sender
	f func() error
}

func (s posting) Post(ctx context.Context, c chat.Channel, m chat.Message) (chat.MessageRef, error) {
	if err := s.f(); err != nil {
		return "", err
	}
	return s.Sender.Post(ctx, c, m)
}
