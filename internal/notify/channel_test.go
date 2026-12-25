package notify

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
)

var (
	chan1 = chat.Channel{ID: "C1"}
	chan2 = chat.Channel{ID: "C2"}
)

const postText = "PR 5  Add rate limiting\nacme/api  ·  for acme/testers\noctocat (@U42)"

// rule is a rule for the pull request's repository that posts in c and, if
// team is set, names the testers team. Its follow-ups are none.
func rule(c chat.Channel, team bool) records.Rule {
	r := records.Rule{
		Repositories: []records.RuleRepository{{ID: ref.Repository, Name: "acme/api"}},
		OnApproval:   records.ModeNone,
		OnMerge:      records.ModeNone,
		OnClose:      records.ModeNone,
		Channel:      c,
	}
	if team {
		r.Team = &records.RuleTeam{ID: records.TeamID(testers.ID), Name: "acme/testers"}
	}
	return r
}

// modes returns r with three of its follow-ups set.
func modes(r records.Rule, approval, merge, closing records.Mode) records.Rule {
	r.OnApproval, r.OnMerge, r.OnClose = approval, merge, closing
	return r
}

// labelled returns r requiring the labels.
func labelled(r records.Rule, labels ...string) records.Rule {
	r.RequireLabels = labels
	return r
}

func (e *env) addRule(t *testing.T, r records.Rule) records.Rule {
	t.Helper()
	saved, err := e.db.AddRule(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

// teamed returns pr with the testers team requested.
func teamed(pr githubapp.PullRequest) githubapp.PullRequest {
	pr.RequestedTeams = []githubapp.Team{testers}
	pr.ReviewRequests = 1
	return pr
}

func labels(pr githubapp.PullRequest, ls ...string) githubapp.PullRequest {
	pr.Labels = ls
	return pr
}

func closedPR(pr githubapp.PullRequest, at time.Time) githubapp.PullRequest {
	pr.State = githubapp.PRClosed
	pr.ClosedAt = at
	return pr
}

func mergedTeamed() githubapp.PullRequest {
	pr := teamed(approvedPR())
	pr.State = githubapp.PRMerged
	pr.MergeSHA, pr.MergedAt, pr.ClosedAt = "mmm0000", closedAt, closedAt
	return pr
}

func (e *env) posts() []chattest.Call { return e.chat.CallsOf(chattest.OpPost) }

func (e *env) replies() []chattest.Call { return e.chat.CallsOf(chattest.OpReply) }

// post reads the pull request's post in a channel.
func (e *env) post(t *testing.T, c chat.Channel) (records.Post, bool) {
	t.Helper()
	p, found, err := e.db.Post(ctx, ref, c)
	if err != nil {
		t.Fatal(err)
	}
	return p, found
}

func TestAMatchPostsOnce(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))

	e.deliver(t, open())
	if got := len(e.posts()); got != 0 {
		t.Fatalf("%d posts before the team was requested, want 0", got)
	}
	e.deliver(t, teamed(open()))
	e.deliver(t, teamed(open()))
	e.deliver(t, teamed(labels(open(), "backend")))

	posts := e.posts()
	if len(posts) != 1 {
		t.Fatalf("%d posts, want 1", len(posts))
	}
	if posts[0].Channel != chan1 {
		t.Errorf("posted in %v, want %v", posts[0].Channel, chan1)
	}
	if got := posts[0].Message.PlainText(); got != postText {
		t.Errorf("post =\n%s\nwant\n%s", got, postText)
	}
	p, found := e.post(t, chan1)
	if !found || p.Rule != 1 || p.Ref != posts[0].Ref {
		t.Errorf("post record = %+v, %v; want rule 1 and the message's ref", p, found)
	}
}

func TestPostNamesAnUnlinkedAuthorByLogin(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, false))
	pr := labels(open(), "frontend", "bug")
	pr.Author = githubapp.Account{ID: 77, Login: "hubot", Type: "User"}
	e.deliver(t, pr)
	posts := e.posts()
	if len(posts) != 1 {
		t.Fatalf("%d posts, want 1", len(posts))
	}
	want := "PR 5  Add rate limiting\nacme/api\nhubot   ·   🏷️ bug  frontend"
	if got := posts[0].Message.PlainText(); got != want {
		t.Errorf("post =\n%s\nwant\n%s", got, want)
	}
}

func TestAPostFollowsItsRulesCardAndNamesTheAuthor(t *testing.T) {
	e := newEnv(t)
	e.chat.Names = map[chat.User]string{author: "Octo"}
	large, small := rule(chan1, true), rule(chan2, false)
	large.Card, small.Card = records.CardLarge, records.CardSmall
	e.addRule(t, large)
	e.addRule(t, small)
	pr := teamed(open())
	pr.Description, pr.AuthorURL, pr.AuthorAvatar = "One.\nTwo.\nThree.", "https://github.com/octocat", "https://example.com/octocat.png"
	e.deliver(t, pr)
	posts := e.posts()
	if len(posts) != 2 {
		t.Fatalf("%d posts, want 2", len(posts))
	}
	for i, want := range []string{
		"PR 5  Add rate limiting\nacme/api  ·  for acme/testers\nOne.\nTwo.\nThree.\noctocat (@Octo)",
		// The second post keeps nothing of the first's rule.
		"PR 5  Add rate limiting\nacme/api\nOne.\nTwo.\nThree.\noctocat (@Octo)",
	} {
		if got := posts[i].Message.PlainText(); got != want {
			t.Errorf("post %d =\n%s\nwant\n%s", i, got, want)
		}
		if got := posts[i].Message.Card.Collapsed; got != (i == 1) {
			t.Errorf("post %d collapsed = %v", i, got)
		}
		if got := posts[i].Message.Lines[0][0]; got != chat.Image(pr.AuthorAvatar, "octocat") {
			t.Errorf("post %d starts its footer with %+v, want the avatar", i, got)
		}
	}
}

// namelessDirectory cannot give a name.
type namelessDirectory struct{ chat.Directory }

func (namelessDirectory) DisplayName(context.Context, chat.User) (string, error) {
	return "", errors.New("users.info: ratelimited")
}

func TestAPostGoesWithoutANameThatCannotBeRead(t *testing.T) {
	e := newEnv(t)
	e.engine.dir = namelessDirectory{e.chat}
	e.addRule(t, rule(chan1, true))
	e.deliver(t, teamed(open()))
	posts := e.posts()
	if len(posts) != 1 {
		t.Fatalf("%d posts, want 1", len(posts))
	}
	if got, want := posts[0].Message.PlainText(), strings.TrimSuffix(postText, " (@U42)"); got != want {
		t.Errorf("post =\n%s\nwant\n%s", got, want)
	}
}

func TestTwoRulesInOneChannelPostOnceWithTheLowestRule(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, false), records.ModeEmoji, records.ModeNone, records.ModeNone))
	e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone))

	e.deliver(t, teamed(open()))
	posts := e.posts()
	if len(posts) != 1 {
		t.Fatalf("%d posts, want 1", len(posts))
	}
	if got := posts[0].Message.PlainText(); strings.Contains(got, "acme/testers") {
		t.Errorf("post = %q, want rule 1's, which names no team", got)
	}
	if p, _ := e.post(t, chan1); p.Rule != 1 {
		t.Errorf("post's rule = %d, want 1", p.Rule)
	}

	e.deliver(t, teamed(approvedPR()))
	if got := len(e.replies()); got != 0 {
		t.Errorf("%d replies, want none: rule 1 reacts", got)
	}
	if got := e.chat.Reactions(posts[0].Ref); !slices.Equal(got, []string{"white_check_mark"}) {
		t.Errorf("reactions = %q, want rule 1's", got)
	}
}

func TestTwoRulesInTwoChannelsPostTwice(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.addRule(t, rule(chan2, false))
	e.deliver(t, teamed(open()))
	e.deliver(t, teamed(open()))
	var got []chat.Channel
	for _, c := range e.posts() {
		got = append(got, c.Channel)
	}
	if !slices.Equal(got, []chat.Channel{chan1, chan2}) {
		t.Errorf("posted in %v, want C1 and C2 once each", got)
	}
}

func TestALabelAddedLaterPostsThen(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, labelled(rule(chan1, true), "frontend"))
	e.deliver(t, teamed(open()))
	if got := len(e.posts()); got != 0 {
		t.Fatalf("%d posts without the label, want 0", got)
	}
	e.deliver(t, teamed(labels(open(), "Frontend")))
	if got := len(e.posts()); got != 1 {
		t.Errorf("%d posts once the label was added, want 1", got)
	}
}

func TestALabelRemovedKeepsThePostAndItsFollowUps(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(labelled(rule(chan1, true), "frontend"), records.ModeThread, records.ModeNone, records.ModeNone))
	e.deliver(t, teamed(labels(open(), "frontend")))
	e.deliver(t, teamed(open()))
	if got := len(e.posts()); got != 1 {
		t.Fatalf("%d posts, want 1", got)
	}
	e.deliver(t, teamed(approvedPR()))
	replies := e.replies()
	if len(replies) != 1 || replies[0].Ref != e.posts()[0].Ref {
		t.Fatalf("replies = %+v, want one to the post", replies)
	}
	if got := replies[0].Message.PlainText(); got != "Approved by @alice for acme/testers" {
		t.Errorf("reply = %q", got)
	}
}

func TestADraftIsPostedWhenReady(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	draft := teamed(open())
	draft.Draft = true
	e.deliver(t, draft)
	e.deliver(t, labels(draft, "wip"))
	if got := len(e.posts()); got != 0 {
		t.Fatalf("%d posts of a draft, want 0", got)
	}
	e.deliver(t, teamed(open()))
	if got := len(e.posts()); got != 1 {
		t.Errorf("%d posts once ready, want 1", got)
	}
}

func TestATeamRemovedByGitHubStillMatches(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, open())
	// The webhook names the team, but by the time the pull request is read a
	// member has reviewed for it and GitHub has removed the request.
	pr := open()
	pr.Reviews = []githubapp.Review{{Login: "alice", State: "COMMENTED"}}
	e.gh.set(pr)
	if err := e.engine.PullRequestChanged(ctx, target, Hint{RequestedTeam: records.TeamID(testers.ID)}); err != nil {
		t.Fatal(err)
	}
	if got := len(e.posts()); got != 1 {
		t.Errorf("%d posts, want 1", got)
	}
}

func TestAClosedPullRequestIsNeverPostedFirst(t *testing.T) {
	for name, pr := range map[string]githubapp.PullRequest{
		"merged": mergedTeamed(),
		"closed": closedPR(teamed(open()), closedAt),
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.addRule(t, modes(rule(chan1, true), records.ModeMessage, records.ModeMessage, records.ModeMessage))
			e.deliver(t, pr)
			if got := len(e.chat.Calls()); got != 0 {
				t.Errorf("%d chat calls, want none", got)
			}
			if keys := e.keys(t, "posts/"); len(keys) != 0 {
				t.Errorf("post records %q, want none", keys)
			}
		})
	}
}

func TestFollowUpModes(t *testing.T) {
	events := []struct {
		name  string
		to    githubapp.PullRequest
		text  string
		react []string
	}{
		{"approved", teamed(approvedPR()), "Approved by @alice for acme/testers", []string{"white_check_mark"}},
		{"merged", mergedTeamed(), "Merged into main", []string{"tada", "merged"}},
		{"closed", closedPR(teamed(open()), closedAt), "Closed without merging", []string{"x"}},
	}
	for _, ev := range events {
		for _, mode := range records.Modes {
			t.Run(ev.name+"/"+string(mode), func(t *testing.T) {
				e := newEnv(t)
				e.addRule(t, modes(rule(chan1, true), mode, mode, mode))
				e.deliver(t, teamed(open()))
				post := e.posts()[0].Ref
				before := len(e.chat.Calls())
				e.deliver(t, ev.to)
				e.deliver(t, ev.to)

				// The post itself is edited in every mode, as
				// TestThePostShowsTheState checks.
				var calls []chattest.Call
				for _, c := range e.chat.Calls()[before:] {
					if c.Op != chattest.OpDM && c.Op != chattest.OpEdit {
						calls = append(calls, c)
					}
				}
				switch mode {
				case records.ModeNone:
					if len(calls) != 0 {
						t.Errorf("calls = %+v, want none", calls)
					}
				case records.ModeMessage:
					if len(calls) != 1 || calls[0].Op != chattest.OpPost || calls[0].Channel != chan1 {
						t.Fatalf("calls = %+v, want one new post in C1", calls)
					}
					if got, want := calls[0].Message.PlainText(), ev.text+"  ·  "+prLineText; got != want {
						t.Errorf("message = %q, want %q", got, want)
					}
				case records.ModeThread, records.ModeThreadChannel:
					if len(calls) != 1 || calls[0].Op != chattest.OpReply || calls[0].Ref != post {
						t.Fatalf("calls = %+v, want one reply to the post", calls)
					}
					if calls[0].AlsoInChannel != (mode == records.ModeThreadChannel) {
						t.Errorf("also in channel = %v", calls[0].AlsoInChannel)
					}
					if got := calls[0].Message.PlainText(); got != ev.text {
						t.Errorf("reply = %q, want %q", got, ev.text)
					}
				case records.ModeEmoji:
					for _, c := range calls {
						if c.Op != chattest.OpReact || c.Ref != post {
							t.Errorf("call %+v, want only reactions to the post", c)
						}
					}
					if got := e.chat.Reactions(post); !slices.Equal(got, ev.react) {
						t.Errorf("reactions = %q, want %q", got, ev.react)
					}
				}
			})
		}
	}
}

func TestApprovedTwiceRepliesTwiceAndReactsOnce(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone))
	e.addRule(t, modes(rule(chan2, true), records.ModeEmoji, records.ModeNone, records.ModeNone))
	e.deliver(t, teamed(open()))
	e.deliver(t, teamed(approvedPR()))
	e.deliver(t, teamed(open()))
	e.deliver(t, teamed(approvedPR()))
	e.deliver(t, teamed(approvedPR()))

	if got := len(e.replies()); got != 2 {
		t.Errorf("%d replies in C1, want 2", got)
	}
	p, _ := e.post(t, chan2)
	if got := e.chat.Reactions(p.Ref); !slices.Equal(got, []string{"white_check_mark"}) {
		t.Errorf("reactions in C2 = %q, want one", got)
	}
}

func TestClosedTwiceRepliesTwice(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeNone, records.ModeNone, records.ModeThread))
	e.deliver(t, teamed(open()))
	e.deliver(t, closedPR(teamed(open()), closedAt))
	e.deliver(t, teamed(open()))
	e.deliver(t, closedPR(teamed(open()), closedAt.Add(time.Hour)))
	e.deliver(t, closedPR(teamed(open()), closedAt.Add(time.Hour)))
	if got := len(e.replies()); got != 2 {
		t.Errorf("%d replies, want 2", got)
	}
	if got := len(e.posts()); got != 1 {
		t.Errorf("%d posts, want 1: reopening does not post again", got)
	}
}

func TestAPostWhoseRuleIsGoneGetsNoFollowUp(t *testing.T) {
	t.Run("deleted", func(t *testing.T) {
		e := newEnv(t)
		e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeThread, records.ModeThread))
		e.deliver(t, teamed(open()))
		if err := e.db.DeleteRule(ctx, 1); err != nil {
			t.Fatal(err)
		}
		e.deliver(t, mergedTeamed())
		if got := len(e.replies()); got != 0 {
			t.Errorf("%d replies, want 0", got)
		}
	})
	t.Run("deleted, and another rule added in the channel", func(t *testing.T) {
		e := newEnv(t)
		e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeThread, records.ModeThread))
		e.deliver(t, teamed(open()))
		if err := e.db.DeleteRule(ctx, 1); err != nil {
			t.Fatal(err)
		}
		// The new rule does not take the deleted rule's number, so the old
		// post is not followed up in the new rule's modes.
		if r := e.addRule(t, modes(rule(chan1, false), records.ModeMessage, records.ModeMessage, records.ModeMessage)); r.Number == 1 {
			t.Fatal("the new rule took the deleted rule's number")
		}
		e.deliver(t, mergedTeamed())
		if got := len(e.chat.Calls()) - 1; got != 0 {
			t.Errorf("%d chat calls after the post, want 0", got)
		}
	})
}

func TestAPostThatFailsPermanentlyIsTriedOnTheNextChange(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, open())

	e.chat.Fail(chattest.ErrPermanent)
	e.deliver(t, teamed(open()))
	if pr, _ := e.record(t); len(pr.Teams) != 1 {
		t.Errorf("record teams = %v, want it saved", pr.Teams)
	}
	if _, found := e.post(t, chan1); found {
		t.Error("the post's claim was kept after a permanent failure")
	}

	e.chat.Fail(nil)
	e.deliver(t, teamed(open()))
	if got := len(e.posts()); got != 0 {
		t.Errorf("%d posts on a webhook with no change, want 0", got)
	}
	e.deliver(t, teamed(labels(open(), "bug")))
	if got := len(e.posts()); got != 1 {
		t.Errorf("%d posts on the next change, want 1", got)
	}
}

func TestAPostThatFailsRetryablyFailsTheWebhook(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, open())

	e.chat.Fail(chattest.ErrRetryable)
	e.gh.set(teamed(open()))
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("PullRequestChanged = %v, want the post's error", err)
	}
	if pr, _ := e.record(t); len(pr.Teams) != 0 {
		t.Errorf("record teams = %v, want it unchanged", pr.Teams)
	}
	if _, found := e.post(t, chan1); found {
		t.Error("the post's claim was kept")
	}

	e.chat.Fail(nil)
	e.deliver(t, teamed(open()))
	e.deliver(t, teamed(open()))
	if got := len(e.posts()); got != 1 {
		t.Errorf("%d posts after the redelivery, want 1", got)
	}
}

func TestAFollowUpThatFailsIsSentByTheRedelivery(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeNone, records.ModeThread, records.ModeNone))
	e.addRule(t, modes(rule(chan2, true), records.ModeNone, records.ModeEmoji, records.ModeNone))
	e.deliver(t, teamed(open()))

	e.chat.Fail(chattest.ErrRetryable)
	e.gh.set(mergedTeamed())
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("PullRequestChanged = %v, want the follow-ups' error", err)
	}
	if pr, _ := e.record(t); pr.State != records.PROpen {
		t.Error("the record was saved as merged")
	}
	e.chat.Fail(nil)
	e.deliver(t, mergedTeamed())
	e.deliver(t, mergedTeamed())
	if got := len(e.replies()); got != 1 {
		t.Errorf("%d replies, want 1", got)
	}
	p, _ := e.post(t, chan2)
	if got := e.chat.Reactions(p.Ref); !slices.Equal(got, []string{"tada", "merged"}) {
		t.Errorf("reactions = %q", got)
	}
}

func TestAPostStillBeingPosted(t *testing.T) {
	claimPending := func(t *testing.T, e *env) records.Post {
		t.Helper()
		p, claimed, err := e.db.ClaimPost(ctx, ref, chan1, 1, clock.Add(-time.Second), time.Time{})
		if err != nil || !claimed {
			t.Fatalf("claim: %v, %v", claimed, err)
		}
		return p
	}
	t.Run("posted during the wait", func(t *testing.T) {
		e := newEnv(t)
		e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone))
		e.deliver(t, open())
		p := claimPending(t, e)
		e.onWait = func() {
			ref, err := e.chat.Post(ctx, chan1, chat.NewMessage())
			if err != nil {
				t.Error(err)
			}
			p.Ref = ref
			if _, err := e.db.PutPost(ctx, p); err != nil {
				t.Error(err)
			}
		}
		// Teamed and approved at once: the post waits, then the follow-up
		// replies to the other webhook's post.
		e.deliver(t, teamed(approvedPR()))
		if got := len(e.posts()); got != 1 {
			t.Errorf("%d posts, want only the other webhook's", got)
		}
		if r := e.replies(); len(r) != 1 || r[0].Ref != e.posts()[0].Ref {
			t.Errorf("replies = %+v, want one to the other webhook's post", r)
		}
		if pr, _ := e.record(t); !pr.Approved {
			t.Error("the record was not saved")
		}
	})
	t.Run("given up during the wait", func(t *testing.T) {
		e := newEnv(t)
		e.addRule(t, rule(chan1, true))
		e.deliver(t, open())
		claimPending(t, e)
		e.onWait = func() {
			if err := e.db.ReleasePost(ctx, ref, chan1); err != nil {
				t.Error(err)
			}
		}
		e.gh.set(teamed(open()))
		if err := e.engine.PullRequestChanged(ctx, target, Hint{}); err == nil {
			t.Fatal("PullRequestChanged = nil, want the webhook failed")
		}
		if pr, _ := e.record(t); len(pr.Teams) != 0 {
			t.Error("the record was saved")
		}
		e.onWait = nil
		e.deliver(t, teamed(open()))
		if got := len(e.posts()); got != 1 {
			t.Errorf("%d posts after the redelivery, want 1", got)
		}
	})
	t.Run("still not posted after the wait", func(t *testing.T) {
		e := newEnv(t)
		e.addRule(t, rule(chan1, true))
		e.deliver(t, open())
		claimPending(t, e)
		e.gh.set(teamed(open()))
		err := e.engine.PullRequestChanged(ctx, target, Hint{})
		if err == nil || !strings.Contains(err.Error(), "still being posted") {
			t.Errorf("PullRequestChanged = %v, want the webhook failed so it comes again", err)
		}
		if got := len(e.chat.Calls()); got != 0 {
			t.Errorf("%d chat calls, want none", got)
		}
	})
	t.Run("a follow-up to a post claimed more than a minute ago", func(t *testing.T) {
		e := newEnv(t)
		e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeThread, records.ModeThread))
		e.deliver(t, open())
		if _, _, err := e.db.ClaimPost(ctx, ref, chan1, 1, clock.Add(-pendingLost), time.Time{}); err != nil {
			t.Fatal(err)
		}
		e.deliver(t, mergedTeamed())
		if len(e.waits) != 0 || len(e.chat.Calls()) != 0 {
			t.Errorf("waits %v, calls %+v; want none for a lost post", e.waits, e.chat.Calls())
		}
	})
}

func TestChannelEventsAtOnceSendOnce(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeThreadChannel, records.ModeNone, records.ModeNone))
	e.deliver(t, open())
	e.gh.set(teamed(approvedPR()))

	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() { errs <- e.engine.PullRequestChanged(ctx, target, Hint{}) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil && !errors.Is(err, records.ErrConflict) && !strings.Contains(err.Error(), "still being") {
			t.Errorf("PullRequestChanged: %v", err)
		}
	}
	e.deliver(t, teamed(approvedPR()))
	if got := len(e.posts()); got != 1 {
		t.Errorf("%d posts, want 1", got)
	}
	if got := len(e.replies()); got != 1 {
		t.Errorf("%d replies, want 1", got)
	}
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}
}

func TestPostsExpireWithThePullRequest(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeNone, records.ModeThread, records.ModeNone))
	e.deliver(t, teamed(open()))
	e.deliver(t, mergedTeamed())
	for _, prefix := range []string{"posts/", "sent/"} {
		recs, err := e.mem.List(ctx, prefix)
		if err != nil {
			t.Fatal(err)
		}
		if len(recs) == 0 {
			t.Fatalf("no records under %s", prefix)
		}
		for _, r := range recs {
			if want := closedAt.Add(router.Retention); !r.Expires.Equal(want) {
				t.Errorf("%s expires %v, want %v", r.Key, r.Expires, want)
			}
		}
	}
}
