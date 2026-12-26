package pass

import (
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

// missed is when GitHub first attempted the late webhooks.
var missed = clock.Add(-time.Hour)

// deliverLate is deliver for a late webhook.
func (e *env) deliverLate(t *testing.T, pr githubapp.PullRequest) {
	t.Helper()
	e.t = t
	e.gh.set(pr)
	e.eventAt(aboutPR, missed)
}

// miss hands the passes late webhooks that arrive together, and has the worker
// tell what follows. Each sets GitHub up and gives its webhook.
func (e *env) miss(t *testing.T, webhooks ...func() githubapp.Event) {
	t.Helper()
	e.t = t
	for _, w := range webhooks {
		if err := e.r.Handle(ctx, w(), missed); err != nil {
			t.Fatal(err)
		}
	}
	e.settle()
}

// as is a webhook about the pull request as pr has it.
func (e *env) as(pr githubapp.PullRequest) func() githubapp.Event {
	return func() githubapp.Event { e.gh.set(pr); return aboutPR }
}

// failing is a webhook about a failed check, with GitHub answering pr.
func (e *env) failing(pr githubapp.PullRequest) func() githubapp.Event {
	return func() githubapp.Event { e.gh.set(pr); return failedOn("aaa") }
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
				reacted := len(e.chat.Reactions(p.Message))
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
				if got := e.chat.Reactions(p.Message)[reacted:]; !slices.Equal(got, want) {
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

// A late approval is not told to the channel. If the pull request is marked ready
// for review again while the approval stands, the channel is told then, since it
// has not been told of it.
func TestALateTeamApprovalOfAPullRequestMarkedReadyAgain(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, everyMode(rule(chan1, true), records.ModeThread))
	e.deliver(t, teamed(waiting()))
	approved := waiting(approveFor("alice", testers))
	e.deliverLate(t, approved)
	if got := e.repliesIn(t, chan1); len(got) != 0 {
		t.Errorf("replies = %q, want none for the late approval", got)
	}
	e.deliver(t, draft(approved))
	for range 2 {
		e.deliver(t, approved)
		if got := e.repliesIn(t, chan1); len(got) != 1 {
			t.Errorf("replies = %q, want one", got)
		}
	}
}

// A late reaction that fails is added at the next try, and no reply is sent.
func TestALateReactionThatFails(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, everyMode(rule(chan1, false), records.ModeThread))
	e.addRule(t, everyMode(rule(chan2, false), records.ModeEmoji))
	e.deliver(t, open())
	e.chat.FailOp(chattest.OpReact, chattest.ErrRetryable)
	e.miss(t, e.as(approvedPR()))
	e.chat.FailOp(chattest.OpReact, nil)
	e.catchUp(t)
	if got := e.replies(); len(got) != 0 {
		t.Errorf("replies = %+v, want none", got)
	}
	p, _ := e.post(t, chan2)
	if got := e.chat.Reactions(p.Message); !slices.Equal(got, []string{"white_check_mark"}) {
		t.Errorf("reactions = %q, want the one that failed", got)
	}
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

const latePostLine = "\n\nLate notification due to an outage. Other pull requests may have been missed: see the open pull requests."

// A late post says that it is late, then and when it is edited.
func TestTheLatePostSaysSo(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliverLate(t, teamed(open()))
	e.wantPosts(t, "late", 1)
	if got, want := e.posts()[0].Message.PlainText(), postText+latePostLine; got != want {
		t.Errorf("post =\n%s\nwant\n%s", got, want)
	}
	e.deliver(t, teamed(approvedPR()))
	edits := e.edits()
	if len(edits) != 1 || !strings.HasSuffix(edits[0], latePostLine) {
		t.Errorf("edits = %q, want one that still says the post is late", edits)
	}
}

// Late pull requests that arrive together give a channel one post, about the
// first. Another is posted at its next change that is in time.
func TestOneLatePostForSeveralPullRequests(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, everyMode(rule(chan1, false), records.ModeMessage))
	other := open()
	other.Number, other.Title = 6, "Another"
	e.gh.others = map[int]githubapp.PullRequest{6: other}
	aboutOther := aboutPR
	aboutOther.Number = 6
	e.miss(t, e.as(open()), func() githubapp.Event { return aboutOther })
	e.wantPosts(t, "late", 1)
	if got := e.posts()[0].Message.PlainText(); !strings.Contains(got, "Add rate limiting") || !strings.HasSuffix(got, latePostLine) {
		t.Errorf("post = %q, want the first pull request's, which says it is late", got)
	}
	other.Labels = []string{"backend"}
	e.gh.others[6] = other
	e.event(aboutOther)
	e.wantPosts(t, "labelled in time", 2)
	if got := e.posts()[1].Message.PlainText(); !strings.Contains(got, "Another") || strings.HasSuffix(got, latePostLine) {
		t.Errorf("post = %q, want the other pull request's, which does not say it is late", got)
	}
}

// What arrives late after a late message has gone gets a message of its own.
func TestLateWebhooksAfterTheLateMessage(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, false))
	e.deliverLate(t, open())
	e.deliverLate(t, approvedPR())
	e.wantPosts(t, "late", 1)
	e.deliverLate(t, open())
	e.deliverLate(t, approvedPR())
	if got := e.dms(); len(got) != 2 || !strings.HasSuffix(got[0], lateLine) || !strings.HasSuffix(got[1], lateLine) {
		t.Errorf("DMs = %q, want two late ones", got)
	}
}

// A post made before the outage is not repeated by a late webhook.
func TestALateWebhookAboutAPostedPullRequest(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, false))
	e.deliver(t, open())
	e.deliverLate(t, labels(open(), "backend"))
	e.wantPosts(t, "posted already", 1)
}

// A late post that is refused is made at the next change, and one that can be
// tried again is.
func TestALatePostThatFails(t *testing.T) {
	for name, fail := range map[string]error{"tried again": chattest.ErrRetryable, "refused": chattest.ErrPermanent} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.addRule(t, rule(chan1, false))
			e.chat.Fail(fail)
			e.miss(t, e.as(open()))
			e.chat.Fail(nil)
			if errors.Is(fail, chattest.ErrRetryable) {
				e.catchUp(t)
			} else {
				e.deliverLate(t, labels(open(), "backend"))
			}
			e.wantPosts(t, "late", 1)
			if got := e.posts()[0].Message.PlainText(); !strings.HasSuffix(got, latePostLine) {
				t.Errorf("post = %q, want the late one", got)
			}
		})
	}
}

// A collapsed card does not hide that the post is late.
func TestTheLateLineIsOutsideTheCard(t *testing.T) {
	e := newEnv(t)
	r := rule(chan1, false)
	r.Card = records.CardSmall
	e.addRule(t, r)
	e.deliverLate(t, open())
	if m := e.posts()[0].Message; !m.Card.Collapsed || len(m.SmallPrint) != 1 {
		t.Errorf("message = %+v, want a collapsed card and small print", m)
	}
}

// A wait for labels that ended during the outage may be handled before the
// webhooks PullCue missed, and finds what they are about. It is late too.
func TestTheEndOfAWaitCanBeLate(t *testing.T) {
	for _, tt := range []struct {
		name    string
		after   time.Duration
		replies int
	}{
		{"in time", 30 * time.Minute, 1},
		{"late", 31*time.Minute + time.Second, 0},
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

const lateLine = "\nLate notification due to an outage. Other updates may have been missed: see your pull requests."

// Each kind of DM says that it is late.
func TestALateDMSaysSo(t *testing.T) {
	for _, tt := range []struct {
		name string
		env  func(*testing.T) *env
		late func(*env) func() githubapp.Event
		// text is how the DM starts.
		text string
	}{
		{"approved", newEnv, func(e *env) func() githubapp.Event { return e.as(approvedPR()) }, "PR 5 is fully approved!"},
		{"changes requested", newEnv, func(e *env) func() githubapp.Event { return e.as(reviewed(changesReview("bob", "R1"))) }, "Changes requested on PR 5"},
		{"checks failed", newEnv, func(e *env) func() githubapp.Event { return e.failing(withChecks(requiredFailed)) }, "Required checks failed on PR 5"},
		{"workflow failed", merged, func(*env) func() githubapp.Event {
			return func() githubapp.Event { return failedRun(time.Minute) }
		}, "A workflow failed after PR 5 merged"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := tt.env(t)
			if tt.name != "workflow failed" {
				e.deliver(t, open())
			}
			late := tt.late(e)
			e.miss(t, late, late)
			e.miss(t, late)
			dms := e.dms()
			if len(dms) != 1 || !strings.HasPrefix(dms[0], tt.text) || !strings.HasSuffix(dms[0], lateLine) {
				t.Fatalf("DMs = %q, want one that starts %q and ends with the late line", dms, tt.text)
			}
		})
	}
}

// Late changes that arrive together give a person one DM, about the first.
func TestOneLateDMForTwoChanges(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.deliverLate(t, reviewed(changesReview("bob", "R1"), changesReview("carol", "R2")))
	if got, want := e.dms(), []string{changesDM("bob") + lateLine}; !slices.Equal(got, want) {
		t.Fatalf("DMs = %q, want %q", got, want)
	}
	// Carol's request was left out, so her next one has a DM. Bob's was not.
	e.deliver(t, reviewed(changesReview("bob", "R3"), changesReview("carol", "R4")))
	if got, want := e.dms()[1:], []string{changesDM("carol")}; !slices.Equal(got, want) {
		t.Errorf("DMs in time = %q, want %q", got, want)
	}
}

func TestALateDMThatFails(t *testing.T) {
	for name, tt := range map[string]struct {
		fail error
		want string
	}{
		"tried again": {chattest.ErrRetryable, "PR 5 is fully approved!"},
		"refused":     {chattest.ErrPermanent, "Required checks failed"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.deliver(t, open())
			e.chat.Fail(tt.fail)
			e.miss(t, e.as(approvedPR()))
			e.chat.Fail(nil)
			pr := approvedPR()
			pr.Checks = []githubapp.Check{requiredFailed}
			if err := e.r.Handle(ctx, e.failing(pr)(), missed); err != nil {
				t.Fatal(err)
			}
			e.catchUp(t)
			if got := e.dms(); len(got) != 1 || !strings.HasPrefix(got[0], tt.want) || !strings.HasSuffix(got[0], lateLine) {
				t.Errorf("DMs = %q, want one late DM: %s", got, tt.want)
			}
		})
	}
}

// A check that fails in time on a commit whose late failure was left out has a
// DM, which lists them all.
func TestACheckThatFailsAfterALateOneIsTold(t *testing.T) {
	e := newEnv(t)
	e.choose(t, allChecks)
	e.deliver(t, open())
	e.miss(t, e.as(approvedPR()), e.failing(func() githubapp.PullRequest {
		pr := approvedPR()
		pr.Checks = []githubapp.Check{requiredFailed}
		return pr
	}()))
	if got := e.dms(); len(got) != 1 || !strings.HasPrefix(got[0], "PR 5 is fully approved!") {
		t.Fatalf("DMs = %q, want the late one about the approval", got)
	}
	e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))
	got := e.dms()[1:]
	if len(got) != 1 || !strings.Contains(got[0], "required: failed") || !strings.Contains(got[0], "optional: failed") || strings.HasSuffix(got[0], lateLine) {
		t.Errorf("DMs in time = %q, want one about both checks that does not say it is late", got)
	}
}

// A late check edits a DM sent before the outage as any check does, and a DM
// that says it is late goes on saying so when it is edited.
func TestEditsAndTheLateLine(t *testing.T) {
	for _, late := range []bool{false, true} {
		e := newEnv(t)
		e.choose(t, allChecks)
		e.deliver(t, open())
		first, second := e.now, missed
		if late {
			first, second = missed, e.now.Add(15*time.Minute)
		}
		e.gh.set(withChecks(requiredFailed))
		e.eventAt(failedOn("aaa"), first)
		e.gh.set(withChecks(requiredFailed, optionalFailed))
		e.eventAt(failedOn("aaa"), second)
		edits := e.edits()
		if len(e.dms()) != 1 || len(edits) != 1 {
			t.Fatalf("first late %v: DMs %q and edits %q, want one of each", late, e.dms(), edits)
		}
		if got := strings.HasSuffix(edits[0], lateLine); got != late {
			t.Errorf("first late %v: the edited DM says it is late: %v", late, got)
		}
	}
}

func TestALateOfferIsSentAsEver(t *testing.T) {
	e := newEnv(t)
	e.noRecord(t)
	e.deliverLate(t, open())
	if got := e.dms(); len(got) != 1 || strings.HasSuffix(got[0], lateLine) {
		t.Errorf("DMs = %q, want the offer as it always is", got)
	}
}
