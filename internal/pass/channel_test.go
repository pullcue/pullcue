// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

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
	if !found || p.Rule != 1 || p.Message != posts[0].Ref {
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
	byChannel(posts)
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
	e.dir = namelessDirectory{e.chat}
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
	posts := e.posts()
	byChannel(posts)
	for _, c := range posts {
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
	pr.Reviews = []githubapp.Review{{ReviewerID: 11, Login: "alice", State: "COMMENTED"}}
	e.gh.set(pr)
	e.event(githubapp.PullRequestEvent{InstallationID: 7, Repository: repoRef, Number: 5, RequestedTeam: &githubapp.TeamRef{ID: testers.ID}})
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
			if keys := e.keys(t, "shown/"); len(keys) != 0 {
				t.Errorf("shown records %q, want none", keys)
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
	if got := e.chat.Reactions(p.Message); !slices.Equal(got, []string{"white_check_mark"}) {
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

// A post that the platform refuses leaves the channel with none, and the pull
// request's next change posts it.
func TestARefusedPostIsMadeAtTheNextChange(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, open())

	e.chat.Fail(chattest.ErrPermanent)
	e.deliver(t, teamed(open()))
	if pr, _ := e.record(t); len(pr.Teams) != 1 {
		t.Errorf("record teams = %v, want it saved", pr.Teams)
	}
	if _, found := e.post(t, chan1); found {
		t.Error("the channel is recorded as having a post that was refused")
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

// A post waits while the platform fails, and the webhook does not fail.
func TestAPostWaitsWhileThePlatformFails(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, open())

	e.chat.Fail(chattest.ErrRetryable)
	e.deliverFailing(t, teamed(open()))
	if pr, _ := e.record(t); len(pr.Teams) != 1 {
		t.Errorf("record teams = %v, want it saved", pr.Teams)
	}
	if _, found := e.post(t, chan1); found {
		t.Error("the channel is recorded as having a post that was not made")
	}

	e.chat.Fail(nil)
	e.catchUp(t)
	e.deliver(t, teamed(open()))
	if got := len(e.posts()); got != 1 {
		t.Errorf("%d posts once the platform works, want 1", got)
	}
}

func TestFollowUpsWaitWhileThePlatformFails(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeNone, records.ModeThread, records.ModeNone))
	e.addRule(t, modes(rule(chan2, true), records.ModeNone, records.ModeEmoji, records.ModeNone))
	e.deliver(t, teamed(open()))

	e.chat.Fail(chattest.ErrRetryable)
	e.deliverFailing(t, mergedTeamed())
	e.chat.Fail(nil)
	e.catchUp(t)
	e.deliver(t, mergedTeamed())
	if got := len(e.replies()); got != 1 {
		t.Errorf("%d replies, want 1", got)
	}
	p, _ := e.post(t, chan2)
	if got := e.chat.Reactions(p.Message); !slices.Equal(got, []string{"tada", "merged"}) {
		t.Errorf("reactions = %q", got)
	}
}

// A post and the reply to it that wait together go in that order.
func TestAPostAndItsFollowUpWaitTogether(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeThread, records.ModeNone))
	e.chat.Fail(chattest.ErrRetryable)
	e.deliverFailing(t, teamed(open()))
	e.deliverFailing(t, teamed(approvedPR()))
	e.chat.Fail(nil)
	e.catchUp(t)
	posts, replies := e.posts(), e.replies()
	if len(posts) != 1 || len(replies) != 1 || replies[0].Ref != posts[0].Ref {
		t.Fatalf("posts %+v and replies %+v, want a post and a reply to it", posts, replies)
	}
	e.shows(t, chan1, records.PostApproved, chat.IconApproved)
}

func TestChannelEventsAtOnceSendOnce(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeThreadChannel, records.ModeNone, records.ModeNone))
	e.deliver(t, open())
	e.gh.set(teamed(approvedPR()))
	e.atOnce(8, aboutPR)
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
