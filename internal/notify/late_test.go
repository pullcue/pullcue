package notify

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// missed is when GitHub first attempted the late webhooks.
var missed = clock.Add(-time.Hour)

// deliverLate is deliver for a late webhook.
func (e *env) deliverLate(t *testing.T, pr githubapp.PullRequest) {
	t.Helper()
	e.gh.set(pr)
	if err := e.engine.PullRequestChanged(ctx, target, Hint{LateFrom: missed}); err != nil {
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
	if err := e.engine.PullRequestChanged(ctx, target, Hint{LateFrom: missed}); !errors.Is(err, chattest.ErrRetryable) {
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

const latePostLine = "\n\nLate notification due to an outage. Other pull requests may have been missed: see the open pull requests."

// toldOf claims a channel's late post, as another pull request's does.
func (e *env) toldOf(t *testing.T, c chat.Channel) {
	t.Helper()
	if got, err := e.db.ClaimLatePost(ctx, c, missed, clock, clock.Add(lateNoticeLife)); err != nil || !got {
		t.Fatalf("ClaimLatePost = %v, %v", got, err)
	}
}

// A channel's first late post says that it is late, then and when it is edited,
// and takes the channel's late notice.
func TestTheLatePostSaysSo(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliverLate(t, teamed(open()))
	e.wantPosts(t, "late", 1)
	if got, want := e.posts()[0].Message.PlainText(), postText+latePostLine; got != want {
		t.Errorf("post =\n%s\nwant\n%s", got, want)
	}
	r, err := e.mem.Get(ctx, "late/channels/C1")
	if err != nil || !r.Expires.Equal(clock.Add(lateNoticeLife)) {
		t.Errorf("late notice expires %v, %v; want %v", r.Expires, err, clock.Add(lateNoticeLife))
	}
	e.deliver(t, teamed(approvedPR()))
	edits := e.chat.CallsOf(chattest.OpEdit)
	if len(edits) != 1 || !strings.HasSuffix(edits[0].Message.PlainText(), latePostLine) {
		t.Errorf("edits = %+v, want one that still says the post is late", edits)
	}
}

// A late pull request is left out of a channel that has had its late post, and
// posted in one that has not.
func TestOneLatePostPerChannel(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, everyMode(rule(chan1, false), records.ModeMessage))
	e.addRule(t, rule(chan2, false))
	e.toldOf(t, chan1)
	e.now = clock.Add(time.Minute)
	e.deliverLate(t, open())
	e.deliverLate(t, open())
	e.wantPosts(t, "late", 1)
	if c := e.posts()[0].Channel; c != chan2 {
		t.Errorf("posted in %v, want %v", c, chan2)
	}
	if _, found := e.post(t, chan1); found {
		t.Error("the post left out is claimed")
	}
	// Nothing says more of the pull request in the channel, until a change that
	// posts one.
	e.deliver(t, approvedPR())
	e.wantPosts(t, "approved in time", 1)
	e.deliver(t, labels(approvedPR(), "backend"))
	e.wantPosts(t, "labelled in time", 2)
	last := e.posts()[1]
	if last.Channel != chan1 || strings.HasSuffix(last.Message.PlainText(), latePostLine) {
		t.Errorf("post = %+v, want one in C1 that does not say it is late", last)
	}
	if len(e.waits) != 0 {
		t.Errorf("waited %v for a post that was never to be made", e.waits)
	}
}

// A second outage has its own late post and its own late DM, however soon it is.
func TestASecondOutage(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, false))
	if _, err := e.db.ClaimLateNotice(ctx, 42, missed, clock, clock.Add(lateNoticeLife)); err != nil {
		t.Fatal(err)
	}
	e.toldOf(t, chan1)
	e.now = clock.Add(2 * time.Hour)
	e.gh.set(approvedPR())
	if err := e.engine.PullRequestChanged(ctx, target, Hint{LateFrom: clock.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	e.wantPosts(t, "after the second outage", 1)
	if got := e.dms(); len(got) != 1 || !strings.HasSuffix(got[0], lateLine) {
		t.Errorf("DMs = %q, want one late one", got)
	}
}

// A post made before the outage is found again by a late webhook that would
// post, and is neither repeated nor counted as the channel's late post.
func TestALateWebhookAboutAPostedPullRequest(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, false))
	e.deliver(t, open())
	e.deliverLate(t, labels(open(), "backend"))
	e.wantPosts(t, "posted already", 1)
	if n := e.lateNotices(t); n != 0 {
		t.Errorf("%d late notices, want 0", n)
	}
}

// A late post that cannot be sent leaves the channel's late notice free.
func TestALatePostThatFailsIsNotTheOne(t *testing.T) {
	for name, fail := range map[string]error{"tried again": chattest.ErrRetryable, "dropped": chattest.ErrPermanent} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.addRule(t, rule(chan1, false))
			e.chat.Fail(fail)
			e.gh.set(open())
			err := e.engine.PullRequestChanged(ctx, target, Hint{LateFrom: missed})
			if (err != nil) != errors.Is(fail, chattest.ErrRetryable) {
				t.Fatalf("PullRequestChanged: %v", err)
			}
			if got := append(e.keys(t, "late/"), e.keys(t, "posts/")...); len(got) != 0 {
				t.Errorf("claims left = %q, want none", got)
			}
			e.chat.Fail(nil)
			e.deliverLate(t, labels(open(), "backend"))
			if got := e.posts(); !strings.HasSuffix(got[len(got)-1].Message.PlainText(), latePostLine) {
				t.Errorf("last post = %+v, want the late one", got[len(got)-1])
			}
		})
	}
}

// Another pull request can take the channel's late post after this one's was
// claimed. This one then gives up its claim.
func TestTwoLatePostsAtOnce(t *testing.T) {
	in := &interrupt{}
	e := newEnvOver(t, store.NewMemory(), func(s store.Store) store.Store { in.Store = s; return in })
	e.addRule(t, rule(chan1, false))
	in.f = func() { e.toldOf(t, chan1) }
	e.deliverLate(t, open())
	if in.f != nil {
		t.Fatal("no late post was claimed, so nothing was tested")
	}
	e.wantPosts(t, "late", 0)
	if _, found := e.post(t, chan1); found {
		t.Error("the post left out is still claimed")
	}
}

// refusing fails to create a late notice, by which time the webhook's time has
// run out.
type refusing struct {
	untilDone
	cancel func()
}

func (s *refusing) Create(ctx context.Context, r store.Record) (store.Version, error) {
	if s.cancel != nil && strings.HasPrefix(r.Key, "late/") {
		s.cancel()
		return "", ctx.Err()
	}
	return s.Store.Create(ctx, r)
}

// A late post whose notice cannot be claimed, or which uses up the webhook's
// time, still gives up its claims.
func TestALatePostThatRunsOutOfTime(t *testing.T) {
	for _, during := range []string{"notice", "post"} {
		t.Run(during, func(t *testing.T) {
			s := &refusing{}
			e := newEnvOver(t, store.NewMemory(), func(m store.Store) store.Store { s.Store = m; return s })
			e.addRule(t, rule(chan1, false))
			short, cancel := context.WithCancel(ctx)
			defer cancel()
			if during == "notice" {
				s.cancel = cancel
			} else {
				e.engine.sender = posting{e.chat, func() error { cancel(); return context.Canceled }}
			}
			e.gh.set(open())
			if err := e.engine.PullRequestChanged(short, target, Hint{LateFrom: missed}); !errors.Is(err, context.Canceled) {
				t.Fatalf("PullRequestChanged = %v, want that the time ran out", err)
			}
			if got := append(e.keys(t, "late/"), e.keys(t, "posts/")...); len(got) != 0 {
				t.Errorf("claims left = %q, want none", got)
			}
		})
	}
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

// Another webhook can write the post's record while the late post is being sent.
func TestALatePostWhoseRecordChanges(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, false))
	e.engine.sender = posting{e.chat, func() error {
		p, _ := e.post(t, chan1)
		_, err := e.db.PutPost(ctx, p)
		return err
	}}
	e.deliverLate(t, open())
	if p, _ := e.post(t, chan1); p.Ref == "" || !p.Late {
		t.Errorf("post = %+v, want one with a message that says it is late", p)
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

func TestLatePostLinksToTheOpenPullRequests(t *testing.T) {
	repos := func(r records.Rule, names ...string) records.Rule {
		r.Repositories = nil
		for i, n := range names {
			r.Repositories = append(r.Repositories, records.RuleRepository{ID: records.RepositoryID(i + 1), Name: n})
		}
		return r
	}
	all := []records.Rule{
		repos(rule(chan1, false), "acme/api", "acme/web"),
		repos(rule(chan2, false), "acme/secret"),
		repos(rule(chan1, true), "acme/web", "acme/docs"),
	}
	m := latePostMessage(chat.Message{}, "https://github.example.com", channelRepositories(all, chan1))
	want := chat.Link("https://github.example.com/pulls?q=is%3Aopen+is%3Apr+repo%3Aacme%2Fapi+repo%3Aacme%2Fweb+repo%3Aacme%2Fdocs", "the open pull requests")
	if got := m.SmallPrint[0][1]; got != want {
		t.Errorf("link = %+v, want %+v", got, want)
	}

	var many []string
	for i := range maxLinkedRepositories {
		many = append(many, fmt.Sprintf("acme/service-%d", i))
	}
	m = latePostMessage(chat.Message{}, "https://github.com", append(many, "octo/web"))
	want = chat.Link("https://github.com/pulls?q=is%3Aopen+is%3Apr+user%3Aacme+user%3Aocto", "the open pull requests")
	if got := m.SmallPrint[0][1]; got != want {
		t.Errorf("link for many = %+v, want %+v", got, want)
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

// A wait that ended in an outage the channel has been told of has no post, however
// long after the late post it is handled.
func TestTheEndOfAWaitAfterTheLatePost(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, skipping(rule(chan1, false), "wip"))
	e.deliver(t, created(open(), clock))
	told := clock.Add(time.Minute + LateAfter)
	if _, err := e.db.ClaimLatePost(ctx, chan1, clock, told, told.Add(lateNoticeLife)); err != nil {
		t.Fatal(err)
	}
	e.waitsOver(t, 2*time.Minute+LateAfter)
	e.wantPosts(t, "after the wait", 0)
	e.wantNoWaits(t)
}

const lateLine = "\nLate notification due to an outage. Other updates may have been missed: see your pull requests."

// lateNotices counts the late notices that are claimed.
func (e *env) lateNotices(t *testing.T) int {
	t.Helper()
	return len(e.keys(t, "late/"))
}

func (e *env) checkLate(t *testing.T, pr githubapp.PullRequest, sha string) {
	t.Helper()
	c := failedOn(sha)
	c.LateFrom = missed
	e.check(t, pr, c)
}

// Each kind of DM says that it is late, and is not sent if the author has had a
// late DM. A webhook in time then sends its DM as ever.
func TestOneLateDM(t *testing.T) {
	failing := withChecks(requiredFailed)
	for _, tt := range []struct {
		name string
		env  func(*testing.T) *env
		late func(*testing.T, *env)
		// text is how the DM starts.
		text string
	}{
		{"approved", newEnv, func(t *testing.T, e *env) { e.deliverLate(t, approvedPR()) }, "PR 5 is fully approved!"},
		{"changes requested", newEnv, func(t *testing.T, e *env) { e.deliverLate(t, reviewed(changesReview("bob", "R1"))) }, "Changes requested on PR 5"},
		{"checks failed", newEnv, func(t *testing.T, e *env) { e.checkLate(t, failing, "aaa") }, "Required checks failed on PR 5"},
		{"workflow failed", merged, func(t *testing.T, e *env) {
			if err := e.engine.WorkflowRunFinished(ctx, failedRun(time.Minute), missed); err != nil {
				t.Fatal(err)
			}
		}, "A workflow failed after PR 5 merged"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := tt.env(t)
			if tt.name != "workflow failed" {
				e.deliver(t, open())
			}
			tt.late(t, e)
			tt.late(t, e)
			dms := e.dms()
			if len(dms) != 1 || !strings.HasPrefix(dms[0], tt.text) || !strings.HasSuffix(dms[0], lateLine) {
				t.Fatalf("DMs = %q, want one that starts %q and ends with the late line", dms, tt.text)
			}
			r, err := e.mem.Get(ctx, "late/42")
			if err != nil || !r.Expires.Equal(clock.Add(lateNoticeLife)) {
				t.Errorf("late notice expires %v, %v; want %v", r.Expires, err, clock.Add(lateNoticeLife))
			}

			e = tt.env(t)
			if tt.name != "workflow failed" {
				e.deliver(t, open())
			}
			if _, err := e.db.ClaimLateNotice(ctx, 42, missed, clock, clock.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			e.now = clock.Add(time.Minute)
			tt.late(t, e)
			tt.late(t, e)
			if got := e.dms(); len(got) != 0 {
				t.Errorf("DMs after the person was told = %q, want none", got)
			}
			if len(e.waits) != 0 {
				t.Errorf("waited %v for a message that was never to be sent", e.waits)
			}
		})
	}
}

func TestLateDMsForTwoChangesInOneWebhook(t *testing.T) {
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

// A webhook that another one made start again finds its own DM, and one it left
// out, as they were.
func TestALateWebhookThatStartsAgain(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	pr := reviewed(changesReview("bob", "R1"), changesReview("carol", "R2"))
	e.gh.set(pr)
	e.engine.sender = &pushingDM{Sender: e.chat, push: func() {
		old, _ := e.record(t)
		if _, err := e.db.SavePR(ctx, old); err != nil {
			t.Error(err)
		}
	}}
	if err := e.engine.PullRequestChanged(ctx, target, Hint{LateFrom: missed}); err != nil {
		t.Fatal(err)
	}
	if got, want := e.dms(), []string{changesDM("bob") + lateLine}; !slices.Equal(got, want) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
	if r, _ := e.record(t); !slices.Equal(r.ChangesTold, []string{"bob"}) {
		t.Errorf("the author is recorded as told about %q, want bob alone", r.ChangesTold)
	}
}

// A late DM that is not sent leaves the late notice free, so that the
// redelivery, or another late DM, can be the one.
func TestALateDMThatFailsIsNotTheOne(t *testing.T) {
	for name, fail := range map[string]error{"tried again": chattest.ErrRetryable, "dropped": chattest.ErrPermanent} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.deliver(t, open())
			e.chat.Fail(fail)
			e.gh.set(approvedPR())
			err := e.engine.PullRequestChanged(ctx, target, Hint{LateFrom: missed})
			if (err != nil) != errors.Is(fail, chattest.ErrRetryable) {
				t.Fatalf("PullRequestChanged: %v", err)
			}
			if n := e.lateNotices(t); n != 0 {
				t.Fatalf("%d late notices after the failure, want 0", n)
			}
			e.chat.Fail(nil)
			e.checkLate(t, withChecks(requiredFailed), "aaa")
			if errors.Is(fail, chattest.ErrRetryable) {
				e.deliverLate(t, approvedPR())
			}
			if got := e.dms(); len(got) != 1 || !strings.HasPrefix(got[0], "Required checks failed") {
				t.Errorf("DMs = %q, want the late DM about the checks alone", got)
			}
		})
	}
}

// A check that fails in time on a commit whose late DM was left out has a DM,
// which lists them all.
func TestACheckThatFailsAfterALateOneIsTold(t *testing.T) {
	e := newEnv(t)
	e.choose(t, allChecks)
	e.deliver(t, open())
	if _, err := e.db.ClaimLateNotice(ctx, 42, missed, clock, clock.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.checkLate(t, withChecks(requiredFailed), "aaa")
	e.check(t, withChecks(requiredFailed, optionalFailed), failedOn("aaa"))
	got := e.dms()
	if len(got) != 1 || !strings.Contains(got[0], "optional: failed") || strings.HasSuffix(got[0], lateLine) {
		t.Errorf("DMs = %q, want one about both checks that does not say it is late", got)
	}
}

// A late check edits a DM sent before the outage as any check does, and a DM
// that says it is late goes on saying so when it is edited.
func TestEditsAndTheLateLine(t *testing.T) {
	for _, late := range []bool{false, true} {
		e := newEnv(t)
		e.choose(t, allChecks)
		e.deliver(t, open())
		first, second := failedOn("aaa"), failedOn("aaa")
		if late {
			first.LateFrom = missed
		} else {
			second.LateFrom = missed
		}
		e.check(t, withChecks(requiredFailed), first)
		e.check(t, withChecks(requiredFailed, optionalFailed), second)
		edits := e.edits()
		if len(e.dms()) != 1 || len(edits) != 1 {
			t.Fatalf("first late %v: DMs %q and edits %q, want one of each", late, e.dms(), edits)
		}
		if got := strings.HasSuffix(edits[0], lateLine); got != late {
			t.Errorf("first late %v: the edited DM says it is late: %v", late, got)
		}
		if got := e.lateNotices(t); got != map[bool]int{false: 0, true: 1}[late] {
			t.Errorf("first late %v: %d late notices", late, got)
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
	if n := e.lateNotices(t); n != 0 {
		t.Errorf("%d late notices, want none for an offer", n)
	}
}

func TestLateMessageLinksToThePullRequests(t *testing.T) {
	m := LateMessage(chat.Message{}, "https://github.example.com")
	if got, want := m.Lines[0][1], chat.Link("https://github.example.com/pulls", "your pull requests"); got != want {
		t.Errorf("link = %+v, want %+v", got, want)
	}
	if got := LateMessage(chat.Message{}, "").PlainText(); got != strings.TrimPrefix(lateLine, "\n") {
		t.Errorf("without a site = %q", got)
	}
}

// interrupt runs f once, when the late notice is about to be claimed, by which
// time the notification's own key has been.
type interrupt struct {
	store.Store
	f func()
}

func (s *interrupt) Create(ctx context.Context, r store.Record) (store.Version, error) {
	if f := s.f; f != nil && strings.HasPrefix(r.Key, "late/") {
		s.f = nil
		f()
	}
	return s.Store.Create(ctx, r)
}

// overlapping returns an engine whose author has had their late DM, and a
// function that runs late, and during it, before its DM is left out, starts
// inTime, which waits for late to finish. It gives the error of inTime.
func overlapping(t *testing.T) (e *env, run func(late, inTime func() error) error) {
	t.Helper()
	in := &interrupt{}
	e = newEnvOver(t, store.NewMemory(), func(s store.Store) store.Store { in.Store = s; return in })
	e.deliver(t, open())
	if _, err := e.db.ClaimLateNotice(ctx, 42, missed, clock, clock.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return e, func(late, inTime func() error) error {
		waiting, done, result := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		e.onWait = func() { close(waiting); <-done }
		in.f = func() {
			go func() { result <- inTime() }()
			<-waiting
		}
		if err := late(); err != nil {
			t.Fatal(err)
		}
		close(done)
		return <-result
	}
}

// A check that fails in time while a late DM about the same commit is being left
// out fails its webhook, so that it comes again and sends the DM.
func TestACheckInTimeMeetsALateOne(t *testing.T) {
	e, run := overlapping(t)
	e.gh.set(withChecks(requiredFailed))
	late := failedOn("aaa")
	late.LateFrom = missed
	check := func(c FinishedCheck) func() error {
		return func() error { return e.engine.CheckFinished(ctx, c) }
	}
	if err := run(check(late), check(failedOn("aaa"))); err == nil {
		t.Error("the check in time was handled, want an error so that it comes again")
	}
	e.onWait = nil
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	if got := e.dms(); len(got) != 1 {
		t.Errorf("DMs = %q, want one", got)
	}
}

func TestAWebhookMeetsALateDMBeingLeftOut(t *testing.T) {
	e, run := overlapping(t)
	e.gh.set(approvedPR())
	changed := func() error { return e.engine.PullRequestChanged(ctx, target, Hint{LateFrom: missed}) }
	if err := run(changed, changed); err != nil {
		t.Errorf("the second webhook failed: %v", err)
	}
	if got := e.dms(); len(got) != 0 {
		t.Errorf("DMs = %q, want none", got)
	}
}

// A late webhook that left out a DM and then failed saved no record. The next
// webhook does not record the author as told about the reviewer.
func TestALeftOutReviewerIsNotRecordedAsTold(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, labelled(rule(chan1, false), "backend"))
	e.deliver(t, open())
	if _, err := e.db.ClaimLateNotice(ctx, 42, missed, clock, clock.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	pr := labels(reviewed(changesReview("bob", "R1")), "backend")
	e.engine.sender = failingIn{e.chat, chan1}
	e.gh.set(pr)
	if err := e.engine.PullRequestChanged(ctx, target, Hint{LateFrom: missed}); err == nil {
		t.Fatal("the late webhook was handled, want the post's error")
	}
	e.engine.sender = e.chat
	e.deliver(t, pr)
	if r, _ := e.record(t); len(r.ChangesTold) != 0 {
		t.Errorf("the author is recorded as told about %q, want nobody", r.ChangesTold)
	}
	e.deliver(t, reviewed(changesReview("bob", "R2")))
	if got, want := e.dms(), []string{changesDM("bob")}; !slices.Equal(got, want) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
}

// timedOut fails a DM as when the webhook's time has run out.
type timedOut struct {
	chat.Sender
	cancel func()
}

func (s timedOut) DM(context.Context, chat.User, chat.Message) (chat.MessageRef, error) {
	s.cancel()
	return "", context.Canceled
}

// A send that uses up the webhook's time still gives up both claims.
func TestALateDMThatRunsOutOfTime(t *testing.T) {
	e := newEnvOver(t, store.NewMemory(), func(s store.Store) store.Store { return untilDone{s} })
	e.deliver(t, open())
	short, cancel := context.WithCancel(ctx)
	e.engine.sender = timedOut{e.chat, cancel}
	e.gh.set(approvedPR())
	if err := e.engine.PullRequestChanged(short, target, Hint{LateFrom: missed}); err == nil {
		t.Fatal("PullRequestChanged succeeded, want the send's error")
	}
	if got := append(e.keys(t, "late/"), e.keys(t, "sent/")...); len(got) != 0 {
		t.Errorf("claims left = %q, want none", got)
	}
}
