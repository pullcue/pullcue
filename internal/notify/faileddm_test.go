package notify

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/records"
)

// A DM that fails does not hold up the pull request's channel follow-ups. If
// trying again could help, the webhook fails, and the redelivery sends the DM
// alone.
func TestAFailedDMDoesNotHoldUpTheChannels(t *testing.T) {
	for name, fail := range map[string]error{"tried again": chattest.ErrRetryable, "dropped": chattest.ErrPermanent} {
		t.Run(name, func(t *testing.T) {
			retry := errors.Is(fail, chattest.ErrRetryable)
			e := newEnv(t)
			e.addRule(t, modes(rule(chan1, false), records.ModeThread, records.ModeThread, records.ModeThread))
			e.deliver(t, open())
			e.wantPosts(t, "opened", 1)

			e.chat.FailOp(chattest.OpDM, fail)
			e.gh.set(approvedPR())
			for range 2 {
				err := e.engine.PullRequestChanged(ctx, target, Hint{})
				if errors.Is(err, chattest.ErrRetryable) != retry || (err != nil) != retry {
					t.Fatalf("PullRequestChanged = %v", err)
				}
				if got := len(e.replies()); got != 1 {
					t.Fatalf("%d replies while the DM fails, want 1", got)
				}
			}
			if p, _ := e.post(t, chan1); p.Shown != records.PostApproved {
				t.Errorf("the post shows %q, want approved", p.Shown)
			}
			if pr, _ := e.record(t); pr.Approved == retry {
				t.Errorf("record approved = %v", pr.Approved)
			}

			e.chat.FailOp(chattest.OpDM, nil)
			e.deliver(t, approvedPR())
			e.deliver(t, approvedPR())
			want := 0
			if retry {
				want = 1
			}
			if got := len(e.dms()); got != want {
				t.Errorf("%d DMs in the end, want %d", got, want)
			}
			if got := len(e.replies()); got != 1 {
				t.Errorf("%d replies in the end, want 1", got)
			}
		})
	}
}

// An offer that fails does not hold up the channel post, and the author gets no
// other DM until the offer has gone.
func TestAFailedOfferDoesNotHoldUpThePost(t *testing.T) {
	e := newEnv(t)
	e.noRecord(t)
	e.addRule(t, rule(chan1, false))
	e.chat.FailOp(chattest.OpDM, chattest.ErrRetryable)
	e.gh.set(open())
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("PullRequestChanged = %v, want the offer's error", err)
	}
	e.wantPosts(t, "the offer failed", 1)

	e.chat.FailOp(chattest.OpDM, nil)
	e.deliver(t, open())
	e.wantPosts(t, "the offer was sent", 1)
	if got := e.offers(); !slices.Equal(got, []string{offerDM}) {
		t.Errorf("offers = %q, want one", got)
	}
}

// A late DM that fails leaves the channel its one late post, and neither the
// redelivery nor another late webhook of the outage makes a second.
func TestAFailedLateDMDoesNotHoldUpTheLatePost(t *testing.T) {
	for name, fail := range map[string]error{"tried again": chattest.ErrRetryable, "dropped": chattest.ErrPermanent} {
		t.Run(name, func(t *testing.T) {
			retry := errors.Is(fail, chattest.ErrRetryable)
			e := newEnv(t)
			e.addRule(t, rule(chan1, false))
			e.chat.FailOp(chattest.OpDM, fail)
			e.gh.set(approvedPR())
			if err := e.engine.PullRequestChanged(ctx, target, Hint{LateFrom: missed}); (err != nil) != retry {
				t.Fatalf("PullRequestChanged = %v", err)
			}
			e.wantPosts(t, "the DM failed", 1)
			if got := e.posts()[0].Message.PlainText(); !strings.HasSuffix(got, latePostLine) {
				t.Errorf("post = %q, want the late line", got)
			}

			e.chat.FailOp(chattest.OpDM, nil)
			e.deliverLate(t, approvedPR())
			e.checkLate(t, withChecks(requiredFailed), "aaa")
			e.wantPosts(t, "the redelivery", 1)
			// The dropped DM is not sent again, and the next late one takes its
			// place.
			first := "PR 5 is fully approved!"
			if !retry {
				first = "Required checks failed"
			}
			if got := e.dms(); len(got) != 1 || !strings.HasPrefix(got[0], first) || !strings.HasSuffix(got[0], lateLine) {
				t.Errorf("DMs = %q, want one late DM: %s", got, first)
			}
		})
	}
}

// A webhook that finds the claim of a dropped DM does not wait for its message
// and does not fail.
func TestADroppedDMIsNotWaitedFor(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.chat.Fail(chattest.ErrPermanent)
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	e.chat.Fail(nil)
	e.now = e.now.Add(time.Second)
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	if len(e.waits) != 0 {
		t.Errorf("waits = %v, want none", e.waits)
	}
	if got := e.dms(); len(got) != 0 {
		t.Errorf("DMs = %q, want the dropped one not sent again", got)
	}
}

// A reaction the platform refuses does not fail the webhook or hold up the
// other reactions.
func TestARefusedReactionIsDropped(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, false), records.ModeEmoji, records.ModeEmoji, records.ModeEmoji))
	e.deliver(t, open())
	e.chat.FailOp(chattest.OpReact, chattest.ErrPermanent)
	e.deliver(t, approvedPR())
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}
	if pr, _ := e.record(t); !pr.Approved {
		t.Error("the record was not saved as approved")
	}
}
