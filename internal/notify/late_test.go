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

// deliverLate is deliver for a late webhook.
func (e *env) deliverLate(t *testing.T, pr githubapp.PullRequest) {
	t.Helper()
	e.gh.set(pr)
	if err := e.engine.PullRequestChanged(ctx, target, Hint{Late: true}); err != nil {
		t.Fatalf("PullRequestChanged: %v", err)
	}
}

// everyMode returns r with all four of its follow-ups in one mode.
func everyMode(r records.Rule, m records.Mode) records.Rule {
	return reReviewing(modes(r, m, m, m), m)
}

// A late event edits the post and adds the emoji, and sends no message and no
// reply, then or on a later webhook.
func TestALateEventIsNotFollowedUpInWords(t *testing.T) {
	events := []struct {
		name          string
		team          bool
		before, after githubapp.PullRequest
		state         records.PostState
		icon          chat.Icon
		emoji         []string
	}{
		{"approved", false, teamed(open()), teamed(approvedPR()), records.PostApproved, chat.IconApproved, []string{"white_check_mark"}},
		{"approved for the team", true, teamed(waiting()), waiting(approveFor("alice", testers)), records.PostApproved, chat.IconApproved, []string{"white_check_mark"}},
		{"merged", false, teamed(open()), mergedTeamed(), records.PostMerged, chat.IconMerged, []string{"tada", "merged"}},
		{"closed", false, teamed(open()), closedPR(teamed(open()), closedAt), records.PostClosed, chat.IconClosed, []string{"x"}},
		{"another review", true, complete(approveFor("alice", testers)), waiting(), records.PostOpen, chat.IconReviewRequested, []string{"arrows_counterclockwise"}},
	}
	for _, ev := range events {
		for _, mode := range records.Modes {
			t.Run(ev.name+"/"+string(mode), func(t *testing.T) {
				e := newEnv(t)
				e.addRule(t, everyMode(rule(chan1, ev.team), mode))
				e.deliver(t, teamed(waiting()))
				e.deliver(t, ev.before)
				p, found := e.post(t, chan1)
				if !found {
					t.Fatal("no post before the outage")
				}
				reacted := len(e.chat.Reactions(p.Ref))
				before := len(e.chat.Calls())
				e.deliverLate(t, ev.after)
				e.deliver(t, ev.after)

				var edits, others int
				for _, c := range e.chat.Calls()[before:] {
					switch c.Op {
					case chattest.OpEdit:
						edits++
					case chattest.OpPost, chattest.OpReply:
						others++
					}
				}
				if edits != 1 || others != 0 {
					t.Errorf("%d edits and %d posts and replies, want 1 and 0", edits, others)
				}
				e.shows(t, chan1, ev.state, ev.icon)
				var want []string
				if mode == records.ModeEmoji {
					want = ev.emoji
				}
				if got := e.chat.Reactions(p.Ref)[reacted:]; !slices.Equal(got, want) {
					t.Errorf("reactions = %q, want %q", got, want)
				}
			})
		}
	}
}

func TestAnEventAfterALateOneIsFollowedUp(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, everyMode(rule(chan1, false), records.ModeThread))
	e.deliver(t, open())
	e.deliverLate(t, approvedPR())
	e.deliver(t, mergedPR())
	if got, want := e.repliesIn(t, chan1), []string{"Merged into main"}; !slices.Equal(got, want) {
		t.Errorf("replies = %q, want %q", got, want)
	}
}

// A standing team approval is found again when the pull request is marked ready
// for review, and must not be announced then.
func TestALateTeamApprovalIsNotAnnouncedLater(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, everyMode(rule(chan1, true), records.ModeThread))
	e.deliver(t, teamed(waiting()))
	approved := waiting(approveFor("alice", testers))
	e.deliverLate(t, approved)
	e.deliver(t, draft(approved))
	e.deliver(t, approved)
	if got := e.repliesIn(t, chan1); len(got) != 0 {
		t.Errorf("replies = %q, want none", got)
	}
	if len(e.waits) != 0 {
		t.Errorf("waited %v for a message that was never to be sent", e.waits)
	}
}

// A late webhook that fails part-way saves no record, so the next one finds the
// same event, whether it is late or not.
func TestALateEventThatFailedIsNotAnnouncedLater(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, everyMode(rule(chan1, false), records.ModeThread))
	e.addRule(t, everyMode(rule(chan2, false), records.ModeEmoji))
	e.deliver(t, open())
	sender := e.engine.sender
	e.engine.sender = noReactions{sender}
	e.gh.set(approvedPR())
	if err := e.engine.PullRequestChanged(ctx, target, Hint{Late: true}); !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("PullRequestChanged: %v, want the reaction's error", err)
	}
	e.engine.sender = sender
	e.deliver(t, approvedPR())
	if got := e.replies(); len(got) != 0 {
		t.Errorf("replies = %+v, want none", got)
	}
	p, _ := e.post(t, chan2)
	if got := e.chat.Reactions(p.Ref); !slices.Equal(got, []string{"white_check_mark"}) {
		t.Errorf("reactions = %q, want the one that failed", got)
	}
}

// noReactions fails every reaction in a way that can be tried again.
type noReactions struct{ chat.Sender }

func (noReactions) React(context.Context, chat.MessageRef, string) error {
	return chattest.ErrRetryable
}

// A pull request that opened during the outage and is still open is posted, and
// one that has closed since is not.
func TestALatePullRequestIsPosted(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, pinging(rule(chan1, true), pingGroup))
	e.deliverLate(t, teamed(open()))
	e.wantPosts(t, "open", 1)
	wantMentions(t, "the post", e.posts()[0].Message, pingGroup)

	e = newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliverLate(t, mergedTeamed())
	e.wantPosts(t, "merged", 0)
}

// A wait for labels that ended during the outage may be handled before the
// webhooks PullCue missed, and finds what they are about. It is late too.
func TestTheEndOfAWaitCanBeLate(t *testing.T) {
	for _, tt := range []struct {
		name    string
		after   time.Duration
		replies int
	}{
		{"in time", time.Minute + LateAfter, 1},
		{"late", time.Minute + LateAfter + time.Second, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.addRule(t, skipping(rule(chan1, false), "wip"))
			e.addRule(t, everyMode(rule(chan2, false), records.ModeThread))
			pr := created(open(), clock)
			e.deliver(t, pr)
			e.gh.set(created(approvedPR(), clock))
			e.waitsOver(t, tt.after)
			e.wantPosts(t, "after the wait", 2)
			if got := len(e.replies()); got != tt.replies {
				t.Errorf("%d replies, want %d", got, tt.replies)
			}
		})
	}
}
