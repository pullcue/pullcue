package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
)

// line is a delivery with a worker that runs over the same store, in a synctest
// bubble.
type line struct {
	*rig
	w     *queue.Worker
	saved time.Time
}

// inLine runs a test in a bubble. octocat has every notification about the
// repository on.
func inLine(t *testing.T, f func(l *line)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, nil)
		g.d.Now = time.Now
		boxes := records.Boxes{}
		for _, k := range settings.Kinds() {
			boxes[k] = true
		}
		_, err := g.db.CreatePerson(t.Context(), records.Person{ID: octocat, Login: "octocat", Deliveries: map[records.DeliveryName]records.PersonDelivery{"desk": {Defaults: boxes}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.db.CreatePersonRepo(t.Context(), records.PersonRepo{Person: octocat, Repository: 100, State: records.RepoOn}); err != nil {
			t.Fatal(err)
		}
		l := &line{rig: g, w: queue.NewWorker(queue.Deps{Records: g.db, Deliveries: []queue.Delivery{g.d}, Name: "a", Now: time.Now, Log: slog.New(slog.DiscardHandler)})}
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() { l.w.Run(ctx); close(stopped) }()
		defer func() { cancel(); <-stopped }()
		synctest.Wait()
		f(l)
	})
}

func (l *line) wait(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// rule adds a rule and returns its number.
func (l *line) rule(f func(*records.Rule)) int {
	l.t.Helper()
	r, err := l.db.AddRule(l.t.Context(), roomRule(f))
	if err != nil {
		l.t.Fatal(err)
	}
	return r.Number
}

// save saves a pull request's record, with the rule matching it for a channel.
func (l *line) save(n int, f func(*records.PullRequest), rules ...int) {
	l.t.Helper()
	ref := change(n, nil).Ref
	pr, found, err := l.db.PR(l.t.Context(), ref)
	if err != nil {
		l.t.Fatal(err)
	}
	if !found {
		pr = change(n, nil)
	}
	for _, r := range rules {
		rule, _, err := l.db.Rule(l.t.Context(), r)
		if err != nil {
			l.t.Fatal(err)
		}
		pr.Channels = append(pr.Channels, records.PRChannel{Delivery: "desk", Channel: rule.Channel.ID, Rule: r, Matched: true})
	}
	if f != nil {
		f(&pr)
	}
	pr.Saved = l.place()
	if _, err := l.db.SavePR(l.t.Context(), pr); err != nil {
		l.t.Fatal(err)
	}
}

// place gives the next time of a save.
func (l *line) place() time.Time {
	now := time.Now().UTC().Truncate(time.Millisecond)
	if !now.After(l.saved) {
		now = l.saved.Add(time.Millisecond)
	}
	l.saved = now
	return now
}

// queue queues an entry about a pull request and wakes the worker. It is for the
// destination to, or for octocat if that is empty.
func (l *line) queue(n int, to string, e records.Entry) {
	l.t.Helper()
	if to == "" {
		to, e.Account = octocatDMs, octocat
	}
	e.QueuePlace = records.QueuePlace{Delivery: "desk", Destination: to, Saved: l.place(), PR: change(n, nil).Ref}
	e.Life, e.Queued = "life1", time.Now().UTC()
	if e.Happened.IsZero() {
		e.Happened = e.Queued
	}
	if err := l.db.Queue(l.t.Context(), e); err != nil {
		l.t.Fatal(err)
	}
	l.w.Wake([]records.Entry{e})
}

func (l *line) left() int {
	l.t.Helper()
	entries, _, err := l.db.Entries(l.t.Context())
	if err != nil {
		l.t.Fatal(err)
	}
	return len(entries)
}

func (l *line) shown(n int, to string) records.Shown {
	l.t.Helper()
	s, err := l.db.Shown(l.t.Context(), change(n, nil).Ref, "desk", to)
	if err != nil {
		l.t.Fatal(err)
	}
	return s
}

func (l *line) service() queue.Service { return l.w.Snapshot().Services[0] }

var (
	needsReview = records.Entry{Event: records.EventNeedsReview, Key: records.PostKey}
	hasMerged   = records.Entry{Event: records.EventMerged, Key: records.MergedKey}
	asChanged   = records.Entry{Event: records.EventChanged}
)

func ran(id int64) records.Entry {
	return records.Entry{Event: records.EventWorkflowFailed, Key: records.WorkflowFailedKey(id), Run: id}
}

func deployed(id int64) func(*records.PullRequest) {
	return func(pr *records.PullRequest) {
		pr.State = records.PRMerged
		pr.Runs = append(pr.Runs, records.FailedRun{ID: id, Workflow: "Deploy", Branch: "main", Commit: "abc"})
	}
}

func isMerged(pr *records.PullRequest) { pr.State = records.PRMerged }

// under is an entry of the rule with a number.
func under(e records.Entry, rule int) records.Entry { e.Rule = rule; return e }

// A pull request goes through its life in a channel. Each entry finds what the
// one before noted.
func TestLifeInAChannel(t *testing.T) {
	inLine(t, func(l *line) {
		n := l.rule(allModes(records.ModeThread))
		l.save(5, nil, n)
		l.queue(5, room, under(needsReview, n))
		l.wait(5 * time.Second)
		l.want("the first post", "post C1 "+roomPost)

		l.save(5, func(pr *records.PullRequest) {
			pr.Approvals = []records.Approval{{Team: teamID, State: records.ApprovalGiven, Seq: 1}}
		})
		l.queue(5, room, under(records.Entry{Event: records.EventApproved, Key: records.ApprovedKey(teamID, 1)}, n))
		l.wait(5 * time.Second)
		l.want("the approval", "edit C1/1 "+roomPost, "reply C1/1 Approved for acme/testers")

		l.queue(5, room, under(needsReview, n))
		l.wait(5 * time.Second)
		l.want("the same post again")

		l.save(5, isMerged)
		l.queue(5, room, under(asChanged, n))
		l.queue(5, room, under(hasMerged, n))
		l.wait(5 * time.Second)
		l.want("the merge", "edit C1/1 "+roomPost, "reply C1/1 Merged into main")
		if s := l.shown(5, room); s.State != records.PostMerged || len(s.Told) != 3 || s.Notes[notePost] != "C1/1" {
			t.Errorf("recorded %+v", s)
		}
		if l.left() != 0 {
			t.Error("entries are left")
		}
	})
}

// The post is edited and the reply times out. The next try sends the reply alone.
func TestReplyTimesOutAfterTheEdit(t *testing.T) {
	inLine(t, func(l *line) {
		n := l.rule(allModes(records.ModeThread))
		l.save(5, nil, n)
		l.queue(5, room, under(needsReview, n))
		l.wait(5 * time.Second)
		l.want("the first post", "post C1 "+roomPost)

		l.fake.FailOp(chattest.OpReply, context.DeadlineExceeded)
		l.save(5, isMerged)
		l.queue(5, room, under(hasMerged, n))
		l.wait(5 * time.Second)
		l.want("the first try", "edit C1/1 "+roomPost)
		if s := l.shown(5, room); s.State != records.PostMerged || s.HasTold(records.MergedKey) || l.left() != 1 {
			t.Errorf("recorded %+v, with %d entries left", s, l.left())
		}
		l.fake.FailOp(chattest.OpReply, nil)
		l.wait(time.Minute)
		l.want("the next try", "reply C1/1 Merged into main")
		if s := l.shown(5, room); !s.HasTold(records.MergedKey) || l.left() != 0 || l.fake.Tries(chattest.OpEdit) != 1 {
			t.Errorf("recorded %+v after %d edits", s, l.fake.Tries(chattest.OpEdit))
		}
	})
}

// An edit whose answer is lost leaves the state unknown, so the post is edited
// again although the pull request is as it was before.
func TestEditIsLost(t *testing.T) {
	for name, answer := range map[string]error{"no answer": chattest.ErrRetryable, "internal_error": chat.Unclear(errors.New("internal_error"))} {
		t.Run(name, func(t *testing.T) {
			inLine(t, func(l *line) {
				n := l.rule(nil)
				l.save(5, nil, n)
				l.queue(5, room, under(needsReview, n))
				l.wait(5 * time.Second)
				l.done()
				l.fake.LoseOp(chattest.OpEdit, answer)
				l.save(5, func(pr *records.PullRequest) { pr.Approved = true })
				l.queue(5, room, under(asChanged, n))
				l.wait(time.Second)
				if s := l.shown(5, room); s.State != records.PostUnknown || len(l.done()) != 1 {
					t.Errorf("recorded %+v", s)
				}
				l.fake.LoseOp(chattest.OpEdit, nil)
				l.save(5, func(pr *records.PullRequest) { pr.Approved = false })
				l.queue(5, room, under(asChanged, n))
				l.wait(time.Minute)
				m, _ := l.fake.Message("C1/1")
				if s := l.shown(5, room); s.State != records.PostOpen || m.Card.Icon != chat.IconReviewRequested || l.left() != 0 {
					t.Errorf("recorded %+v, and the post shows %q", s, m.Card.Icon)
				}
			})
		})
	}
}

// Only a lost answer repeats a message. An answer that is a fault does not.
func TestWhatRepeatsAMessage(t *testing.T) {
	inLine(t, func(l *line) {
		l.save(5, deployed(1))
		l.fake.LoseOp(chattest.OpDM, context.DeadlineExceeded)
		l.queue(5, "", ran(1))
		l.wait(time.Second)
		l.fake.LoseOp(chattest.OpDM, nil)
		l.wait(time.Minute)
		if got := l.done(); len(got) != 2 || got[0] != got[1] || l.left() != 0 {
			t.Errorf("a lost answer: sent %q", got)
		}

		l.save(5, deployed(2))
		l.fake.LoseOp(chattest.OpDM, chat.Unclear(errors.New("fatal_error")))
		l.queue(5, "", ran(2))
		l.wait(time.Hour)
		if got := l.done(); len(got) != 1 || l.left() != 0 || l.service().Refused != 1 {
			t.Errorf("a fault: sent %q, and the service is %+v", got, l.service())
		}
		if s := l.shown(5, octocatDMs); s.HasTold(records.WorkflowFailedKey(2)) {
			t.Errorf("recorded %+v", s)
		}
	})
}

// chat.postMessage fails for two hours while auth.test succeeds. Nothing is
// deleted, and everything is told once it works again.
func TestTwoHoursOfNoMessages(t *testing.T) {
	inLine(t, func(l *line) {
		const rooms = 6
		var ns []int
		for i := range rooms {
			ns = append(ns, l.rule(func(r *records.Rule) { r.Channel.ID = fmt.Sprintf("R%d", i) }))
		}
		l.save(5, nil, ns...)
		l.save(6, deployed(1))
		for _, op := range []chattest.Op{chattest.OpDM, chattest.OpPost, chattest.OpReply} {
			l.fake.FailOp(op, errors.New("HTTP 503"))
		}
		for i, n := range ns {
			l.queue(5, fmt.Sprintf("R%d", i), under(needsReview, n))
		}
		l.queue(6, "", ran(1))
		for range 8 {
			l.wait(15 * time.Minute)
			if l.left() != rooms+1 {
				t.Fatalf("%d entries left", l.left())
			}
		}
		l.want("nothing gets through")
		if s := l.service(); s.Failing.IsZero() || s.Diagnosis != "it takes no messages" || s.Answer != "HTTP 503" || s.Refused != 0 || s.Expired != 0 {
			t.Errorf("the service is %+v", s)
		}
		if n := l.fake.Tries(chattest.OpPost) + l.fake.Tries(chattest.OpDM); n > 80 {
			t.Errorf("%d messages tried in two hours", n)
		}

		for _, op := range []chattest.Op{chattest.OpDM, chattest.OpPost, chattest.OpReply} {
			l.fake.FailOp(op, nil)
		}
		// A destination can have its next try 18 minutes after its last.
		l.wait(20 * time.Minute)
		want := []string{"dm T1/U42 A workflow failed after PR 6 merged" + dmCard + "\nThe Deploy workflow failed on main at abc." + lateDMLine}
		for i := range rooms {
			want = append(want, fmt.Sprintf("post R%d %s%s", i, roomPost, lateRoomLine))
		}
		got := l.done()
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("sent\n%q\nwant\n%q", got, want)
		}
		if l.left() != 0 || !l.service().Failing.IsZero() {
			t.Errorf("%d entries left, and the service is %+v", l.left(), l.service())
		}
		for i := range rooms {
			if s := l.shown(5, fmt.Sprintf("R%d", i)); !s.HasTold(records.PostKey) || s.Notes[noteLate] == "" {
				t.Errorf("recorded %+v", s)
			}
		}
		if s := l.shown(6, octocatDMs); !s.HasTold(records.WorkflowFailedKey(1)) {
			t.Errorf("recorded %+v", s)
		}
	})
}

// A run of late entries is told in one message. What is not told is not recorded
// as told.
func TestLateRunInTheQueue(t *testing.T) {
	inLine(t, func(l *line) {
		old := func(e records.Entry) records.Entry { e.Happened = time.Now().Add(-time.Hour); return e }
		l.save(5, deployed(1))
		l.save(6, deployed(2))
		l.queue(5, "", old(ran(1)))
		l.queue(6, "", old(ran(2)))
		l.wait(5 * time.Minute)
		if got := l.done(); len(got) != 1 || !strings.Contains(got[0], "PR 5") || !strings.HasSuffix(got[0], lateDMLine) || l.left() != 0 {
			t.Errorf("sent %q", got)
		}
		if !l.shown(5, octocatDMs).HasTold("run/1") || l.shown(6, octocatDMs).HasTold("run/2") {
			t.Error("the wrong run is recorded as told")
		}
	})
}

// The wait that the platform asks for with one destination holds the others, and
// is no failure of the service.
func TestRateLimitInTheQueue(t *testing.T) {
	inLine(t, func(l *line) {
		n := l.rule(nil)
		l.save(5, deployed(1))
		l.save(6, nil, n)
		l.fake.FailOp(chattest.OpDM, chat.RateLimited(errors.New("ratelimited"), 40*time.Second))
		l.queue(5, "", ran(1))
		l.wait(time.Second)
		l.fake.FailOp(chattest.OpDM, nil)
		l.queue(6, room, under(needsReview, n))
		l.wait(38 * time.Second)
		l.want("during the wait")
		if l.fake.Tries(chattest.OpDM) != 1 || l.fake.Tries(chattest.OpPost) != 0 || !l.service().Failing.IsZero() {
			t.Errorf("%d DMs and %d posts tried, and the service is %+v", l.fake.Tries(chattest.OpDM), l.fake.Tries(chattest.OpPost), l.service())
		}
		l.wait(20 * time.Second)
		if got := l.done(); len(got) != 2 || l.left() != 0 {
			t.Errorf("after the wait: sent %q", got)
		}
	})
}

// Two pull requests of one author each queue the offer of the repository. It is
// sent once.
func TestOfferInTheQueue(t *testing.T) {
	inLine(t, func(l *line) {
		r, _, err := l.db.PersonRepo(t.Context(), octocat, 100)
		if err != nil {
			t.Fatal(err)
		}
		r.State = records.RepoOffered
		if _, err := l.db.PutPersonRepo(t.Context(), r); err != nil {
			t.Fatal(err)
		}
		l.save(5, nil)
		l.save(6, nil)
		l.queue(5, "", records.Entry{Event: records.EventOffer})
		l.queue(6, "", records.Entry{Event: records.EventOffer})
		l.wait(time.Minute)
		if got := l.done(); len(got) != 1 || !strings.Contains(got[0], "Subscribe to repository") || l.left() != 0 {
			t.Errorf("sent %q", got)
		}
	})
}

// A second check that fails on the commit edits the DM, and one on a new commit
// has a DM of its own.
func TestChecksInTheQueue(t *testing.T) {
	inLine(t, func(l *line) {
		fails := func(head string, names ...string) {
			l.save(5, func(pr *records.PullRequest) {
				pr.HeadSHA, pr.Checks = head, records.HeadChecks{Head: head}
				for _, name := range names {
					pr.Checks.Failed = append(pr.Checks.Failed, records.FailedCheck{Name: name, Result: "FAILURE", Required: true})
				}
			})
			l.queue(5, "", records.Entry{Event: records.EventChecksFailed, Head: head})
			l.wait(5 * time.Second)
		}
		dm := "Required checks failed on PR 5" + checksCard
		fails("aaa", "build")
		l.want("the first check", "dm T1/U42 "+dm+"\n• build: failed")
		fails("aaa", "build", "lint")
		l.want("the second", "edit dm-U42/1 "+dm+"\n• build: failed\n• lint: failed")
		fails("aaa", "build", "lint")
		l.want("nothing new")
		fails("bbb", "build")
		l.want("a new commit", "dm T1/U42 "+dm+"\n• build: failed")
	})
}
