package notify

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// skipping returns r skipping the labels.
func skipping(r records.Rule, labels ...string) records.Rule {
	r.ExcludeLabels = labels
	return r
}

// created returns pr opened, or last marked ready for review, at a time.
func created(pr githubapp.PullRequest, at time.Time) githubapp.PullRequest {
	pr.ReadyAt = at
	return pr
}

// waitsOver runs the timer's work a time after clock.
func (e *env) waitsOver(t *testing.T, after time.Duration) {
	t.Helper()
	e.now = clock.Add(after)
	if err := e.engine.WaitsOver(ctx); err != nil {
		t.Fatalf("WaitsOver: %v", err)
	}
}

func (e *env) wantPosts(t *testing.T, when string, want int) {
	t.Helper()
	if got := len(e.posts()); got != want {
		t.Fatalf("%s: %d posts, want %d", when, got, want)
	}
}

func (e *env) wantNoWaits(t *testing.T) {
	t.Helper()
	if ks := e.keys(t, "waits/"); len(ks) != 0 {
		t.Errorf("waits left: %q", ks)
	}
}

func TestARuleThatSkipsLabelsPostsAfterTheWait(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, skipping(rule(chan1, false), "wip"))
	e.addRule(t, labelled(rule(chan2, false)))
	pr := created(open(), clock.Add(-2*time.Second))
	e.deliver(t, pr)
	if p := e.posts(); len(p) != 1 || p[0].Channel != chan2 {
		t.Fatalf("posts %+v, want one, from the rule that skips nothing", p)
	}
	// Another label meanwhile does not end the wait, or begin a second.
	e.now = clock.Add(20 * time.Second)
	e.deliver(t, labels(pr, "backend"))
	e.waitsOver(t, 57*time.Second)
	e.wantPosts(t, "before the minute is over", 1)
	if ks := e.keys(t, "waits/"); len(ks) != 1 {
		t.Fatalf("waits %q, want one", ks)
	}
	e.waitsOver(t, 58*time.Second)
	e.wantPosts(t, "once the minute is over", 2)
	e.wantNoWaits(t)
	e.waitsOver(t, 2*time.Minute)
	e.deliver(t, labels(pr, "frontend"))
	e.wantPosts(t, "afterwards", 2)
}

func TestALabelToSkipAddedDuringTheWaitStopsThePost(t *testing.T) {
	for _, webhook := range []bool{true, false} {
		e := newEnv(t)
		e.addRule(t, skipping(rule(chan1, false), "wip"))
		pr := created(open(), clock)
		e.deliver(t, pr)
		e.now = clock.Add(20 * time.Second)
		if webhook {
			e.deliver(t, labels(pr, "WIP"))
		} else {
			// The label's webhook was lost: the end of the wait reads it.
			e.gh.set(labels(pr, "WIP"))
		}
		e.waitsOver(t, time.Minute)
		e.wantPosts(t, "with the label", 0)
		e.wantNoWaits(t)
		e.deliver(t, pr)
		e.wantPosts(t, "once the label is removed", 1)
	}
}

// With opposite labels, a pull request is posted in one channel only.
func TestOppositeLabelsSplitALabelThatComesLate(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, labelled(rule(chan1, false), "frontend"))
	e.addRule(t, skipping(rule(chan2, false), "frontend"))
	pr := created(open(), clock)
	e.deliver(t, pr)
	e.now = clock.Add(20 * time.Second)
	e.deliver(t, labels(pr, "frontend"))
	e.waitsOver(t, time.Minute)
	if p := e.posts(); len(p) != 1 || p[0].Channel != chan1 {
		t.Errorf("posts %+v, want one in C1", p)
	}
}

// The first matching rule of a channel decides its post, so a later one does
// not post while the first waits.
func TestALaterRuleInTheChannelDoesNotPostDuringTheWait(t *testing.T) {
	e := newEnv(t)
	first := e.addRule(t, skipping(rule(chan1, false), "wip"))
	e.addRule(t, rule(chan1, false))
	e.deliver(t, created(open(), clock))
	e.wantPosts(t, "during the wait", 0)
	e.waitsOver(t, time.Minute)
	if p, found := e.post(t, chan1); !found || p.Rule != first.Number {
		t.Errorf("post %+v, found %v; want one by rule %d", p, found, first.Number)
	}
}

func TestAPullRequestOpenedLongAgoDoesNotWait(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, skipping(rule(chan1, true), "wip"))
	pr := created(open(), clock.Add(-time.Hour))
	e.deliver(t, pr)
	e.deliver(t, teamed(pr))
	e.wantPosts(t, "the team was requested", 1)
}

// The team's request can come after the webhook that marks the draft ready.
func TestADraftMarkedReadyWaits(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, skipping(rule(chan1, true), "wip"))
	draft := created(open(), clock.Add(-time.Hour))
	draft.Draft = true
	e.deliver(t, draft)
	pr := created(open(), clock)
	e.deliver(t, pr)
	e.now = clock.Add(3 * time.Second)
	e.deliver(t, teamed(pr))
	e.wantPosts(t, "just ready", 0)
	e.waitsOver(t, time.Minute)
	e.wantPosts(t, "after the wait", 1)
}

func TestAPullRequestNoLongerOpenAfterTheWaitIsNotPosted(t *testing.T) {
	draft := created(open(), clock)
	draft.Draft = true
	for name, pr := range map[string]githubapp.PullRequest{
		"closed": closedPR(created(open(), clock), clock), "merged": mergedTeamed(), "draft": draft,
	} {
		e := newEnv(t)
		e.addRule(t, modes(skipping(rule(chan1, false), "wip"), records.ModeThread, records.ModeThread, records.ModeThread))
		e.deliver(t, created(open(), clock))
		e.deliver(t, pr)
		e.waitsOver(t, time.Minute)
		if len(e.posts()) != 0 || len(e.replies()) != 0 {
			t.Errorf("%s: %d posts and %d replies, want none", name, len(e.posts()), len(e.replies()))
		}
		e.wantNoWaits(t)
	}
}

// A pull request approved during the wait is posted as approved, once.
func TestAnApprovalDuringTheWait(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(skipping(rule(chan1, false), "wip"), records.ModeThread, records.ModeNone, records.ModeNone))
	e.deliver(t, created(open(), clock))
	e.deliver(t, created(approvedPR(), clock))
	e.waitsOver(t, time.Minute)
	if p, found := e.post(t, chan1); !found || p.Shown != records.PostApproved {
		t.Errorf("post %+v, found %v; want one that shows approved", p, found)
	}
	if got := len(e.replies()); got != 0 {
		t.Errorf("%d replies, want 0", got)
	}
}

func TestAWaitThatFailsIsTriedAgain(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, skipping(rule(chan1, false), "wip"))
	e.deliver(t, created(open(), clock))
	setErr := func(err error) {
		e.gh.mu.Lock()
		defer e.gh.mu.Unlock()
		e.gh.err = err
	}
	setErr(errors.New("GitHub is down"))
	e.waitsOver(t, time.Minute)
	setErr(nil)
	e.waitsOver(t, time.Minute+waitRetry-time.Second)
	e.wantPosts(t, "before the retry", 0)
	e.waitsOver(t, time.Minute+waitRetry)
	e.wantPosts(t, "at the retry", 1)
	e.wantNoWaits(t)
}

func TestAWaitThatKeepsFailingIsGivenUp(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, skipping(rule(chan1, false), "wip"))
	e.deliver(t, created(open(), clock))
	e.gh.err = errors.New("suspended")
	e.waitsOver(t, time.Minute+waitRetryLimit+time.Second)
	e.wantNoWaits(t)
}

// A wait for a repository that has gone ends, and one that is removed with its
// repository is not left behind.
func TestAWaitEndsWithItsRepository(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, skipping(rule(chan1, false), "wip"))
	e.deliver(t, created(open(), clock))
	if want := []string{"waits/7/100/5/" + "1797519660"}; !slices.Equal(e.keys(t, "waits/"), want) {
		t.Errorf("waits %q, want %q", e.keys(t, "waits/"), want)
	}
	if err := e.engine.RepositoryRemoved(ctx, ref.Installation, []records.RepositoryID{ref.Repository}); err != nil {
		t.Fatal(err)
	}
	e.wantNoWaits(t)
}

// failingIn is the chat platform with posts in one channel failing.
type failingIn struct {
	*chattest.Fake
	channel chat.Channel
}

func (f failingIn) Post(ctx context.Context, c chat.Channel, m chat.Message) (chat.MessageRef, error) {
	if c == f.channel {
		return "", chattest.ErrRetryable
	}
	return f.Fake.Post(ctx, c, m)
}

// A channel that keeps failing neither moves the end of the wait of another,
// nor makes waits pile up.
func TestAFailingChannelDoesNotExtendTheWait(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, skipping(rule(chan1, false), "wip"))
	e.addRule(t, rule(chan2, false))
	draft := created(open(), clock.Add(-time.Hour))
	draft.Draft = true
	e.deliver(t, draft)
	e.engine.sender = failingIn{e.chat, chan2}
	e.gh.set(created(open(), clock))
	for i := range 3 {
		e.now = clock.Add(time.Duration(i) * 10 * time.Second)
		if err := e.engine.PullRequestChanged(ctx, target, Hint{}); err == nil {
			t.Fatal("the webhook was handled although a post failed")
		}
	}
	if ks := e.keys(t, "waits/"); len(ks) != 1 {
		t.Errorf("waits %q, want one", ks)
	}
	for i := range 5 {
		e.waitsOver(t, time.Duration(i+1)*time.Minute)
	}
	if _, found := e.post(t, chan1); !found {
		t.Error("no post in C1")
	}
	if ks := e.keys(t, "waits/"); len(ks) != 1 {
		t.Errorf("waits %q, want one", ks)
	}
}
