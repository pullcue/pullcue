// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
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
		want := []string{"dm T1/U42 A workflow failed after PR 6 merged" + dmCard + "\nThe Deploy workflow failed on main at abc." + lateLine}
		for i := range rooms {
			want = append(want, fmt.Sprintf("post R%d %s%s", i, roomPost, lateLine))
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

// A run of late entries is told in one message, and each is recorded as told.
func TestLateRunInTheQueue(t *testing.T) {
	inLine(t, func(l *line) {
		old := func(e records.Entry) records.Entry { e.Happened = time.Now().Add(-time.Hour); return e }
		l.save(5, deployed(1))
		l.save(6, deployed(2))
		l.queue(5, "", old(ran(1)))
		l.queue(6, "", old(ran(2)))
		l.wait(5 * time.Minute)
		l.want("the list", listDM+"\n• PR 5 Add rate limiting: the Deploy workflow failed after merge\n• PR 6 Add rate limiting: the Deploy workflow failed after merge")
		if !l.shown(5, octocatDMs).HasTold("run/1") || !l.shown(6, octocatDMs).HasTold("run/2") || l.left() != 0 {
			t.Error("a run is not recorded as told")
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

// limited is a platform that takes a number of calls of each kind in a minute,
// and takes a while for each.
type limited struct {
	chat.Sender
	most  int
	takes time.Duration

	mu     sync.Mutex
	begun  map[chattest.Op]time.Time
	calls  map[chattest.Op]int
	tried  int
	answer error
}

func (s *limited) take(ctx context.Context, op chattest.Op) error {
	select {
	case <-time.After(s.takes):
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.begun == nil {
		s.begun, s.calls = map[chattest.Op]time.Time{}, map[chattest.Op]int{}
	}
	s.tried++
	if time.Since(s.begun[op]) >= time.Minute {
		s.begun[op], s.calls[op] = time.Now(), 0
	}
	if s.calls[op]++; s.calls[op] > s.most {
		return chat.RateLimited(errors.New("ratelimited"), time.Until(s.begun[op].Add(time.Minute)))
	}
	return s.answer
}

func (s *limited) React(ctx context.Context, ref chat.MessageRef, name string) error {
	if err := s.take(ctx, chattest.OpReact); err != nil {
		return err
	}
	return s.Sender.React(ctx, ref, name)
}

func (s *limited) Edit(ctx context.Context, ref chat.MessageRef, m chat.Message) error {
	if err := s.take(ctx, chattest.OpEdit); err != nil {
		return err
	}
	return s.Sender.Edit(ctx, ref, m)
}

// A long run needs more calls than the platform takes in a minute, or than there
// is time for. Each try begins where the last one ended, so the run is told soon,
// and the platform is not blamed.
func TestLongRunIsFinished(t *testing.T) {
	const prs = 30
	old := func(e records.Entry) records.Entry { e.Happened = time.Now().Add(-time.Hour); return e }
	notesOf := func(l *line, n int, to string, notes map[string]string, state records.PostState, told ...string) {
		s := records.Shown{PR: change(n, nil).Ref, Delivery: "desk", Destination: to, Life: "life1", Told: told, State: state, Notes: notes}
		if to == room {
			s.Rule = 1
		}
		if _, err := l.db.SaveShown(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
	// merges has a channel in which every pull request has a post and merged.
	merges := func(mode records.Mode) func(l *line) {
		return func(l *line) {
			n := l.rule(allModes(mode))
			for i := 1; i <= prs; i++ {
				l.save(i, isMerged, n)
				notesOf(l, i, room, map[string]string{notePost: l.posted()}, records.PostOpen, records.PostKey)
				l.queue(i, room, old(under(hasMerged, n)))
			}
		}
	}
	// checks has a person with a checks failed DM for every pull request, and
	// another check that failed on each.
	checks := func(l *line) {
		for i := 1; i <= prs; i++ {
			l.save(i, func(pr *records.PullRequest) {
				pr.Checks = records.HeadChecks{Head: "aaa", Failed: []records.FailedCheck{{Name: "build", Result: "FAILURE"}, {Name: "lint", Result: "FAILURE"}}}
			})
			notesOf(l, i, octocatDMs, map[string]string{noteChecks: l.posted(), noteHead: "aaa"}, "", records.CheckFailedKey("aaa", "build"))
			l.queue(i, "", old(records.Entry{Event: records.EventChecksFailed, Head: "aaa"}))
		}
	}
	for _, tt := range []struct {
		name  string
		p     *limited
		setUp func(l *line)
		// calls is how many calls the run needs, and more how many it may need
		// beside them, which are those that the platform did not take.
		calls, more int
		refused     int
	}{
		{"more reactions than are taken in a minute", &limited{most: 50}, merges(records.ModeEmoji), 90, 1, 0},
		{"few reactions at a time", &limited{most: 7}, merges(records.ModeEmoji), 90, 13, 0},
		{"one at a time", &limited{most: 1}, merges(records.ModeEmoji), 90, 90, 0},
		{"more reactions than there is time for", &limited{most: 100, takes: 1100 * time.Millisecond}, merges(records.ModeEmoji), 90, 2, 0},
		{"edits that are refused", &limited{most: 20, answer: chattest.ErrPermanent}, merges(records.ModeNone), 30, 1, prs},
		{"edits that are unclear", &limited{most: 20, answer: chat.Unclear(errors.New("internal_error"))}, merges(records.ModeNone), 30, 1, prs},
		{"edits and reactions that are refused", &limited{most: 20, answer: chattest.ErrPermanent}, merges(records.ModeEmoji), 90, 4, prs},
		{"edits of a person's DMs", &limited{most: 20}, checks, 30, 1, 0},
		{"edits of a person's DMs that are slow", &limited{most: 100, takes: 7 * time.Second}, checks, 30, 4, 0},
		{"edits of a person's DMs that are refused", &limited{most: 20, answer: chattest.ErrPermanent}, checks, 30, 1, prs},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inLine(t, func(l *line) {
				tt.p.Sender = l.fake
				l.d.Sender = tt.p
				tt.setUp(l)
				failing := false
				for range 200 * 4 {
					l.wait(15 * time.Second)
					failing = failing || !l.service().Failing.IsZero()
				}
				if l.left() != 0 || failing || l.service().Refused != tt.refused || l.service().Expired != 0 {
					t.Errorf("%d entries left, and the service, which failed: %v, is %+v", l.left(), failing, l.service())
				}
				if tt.p.tried < tt.calls || tt.p.tried > tt.calls+tt.more {
					t.Errorf("made %d calls, want %d and %d more at most", tt.p.tried, tt.calls, tt.more)
				}
				for i := 1; i <= prs; i++ {
					for _, to := range []string{room, octocatDMs} {
						if s := l.shown(i, to); s.Notes[noteTry] != "" {
							t.Errorf("a note of the tries is left: %+v", s)
						}
					}
				}
			})
		})
	}
}

// What came on time goes out as on any day once the late entries are told. What
// stands between two late ones is told with them.
func TestOnTimeBehindLate(t *testing.T) {
	old := func(e records.Entry) records.Entry { e.Happened = time.Now().Add(-31 * time.Minute); return e }
	inLine(t, func(l *line) {
		n := l.rule(allModes(records.ModeThread))
		for _, i := range []int{1, 2} {
			l.save(i, nil, n)
			l.queue(i, room, under(needsReview, n))
		}
		l.wait(10 * time.Second)
		l.done()
		l.save(1, isMerged)
		l.queue(1, room, old(under(hasMerged, n)))
		l.save(2, isMerged)
		l.queue(2, room, under(hasMerged, n))
		for _, i := range []int{7, 8} {
			l.save(i, nil, n)
			l.queue(i, room, under(needsReview, n))
		}
		l.save(9, nil, n)
		l.queue(9, room, old(under(needsReview, n)))
		l.save(10, nil, n)
		l.queue(10, room, under(needsReview, n))
		post := func(n int) string { return strings.Replace(roomPost, "PR 5", fmt.Sprintf("PR %d", n), 1) }
		l.wait(5 * time.Minute)
		l.want("the channel", "edit C1/1 "+post(1), "edit C1/2 "+post(2), listPost+"\n• [Merged] PR 1 Add rate limiting\n• [Merged] PR 2 Add rate limiting\n• [Open] PR 7 Add rate limiting\n• [Open] PR 8 Add rate limiting\n• [Open] PR 9 Add rate limiting",
			"post C1 "+post(10))
		// What happens to one that is in the list is said in the list's thread.
		l.save(7, isMerged)
		l.queue(7, room, under(hasMerged, n))
		l.wait(5 * time.Second)
		l.want("after the list", "reply C1/3 Merged into main  ·  acme/api #7  Add rate limiting")
		if s := l.shown(7, room); !s.HasTold(records.MergedKey) || s.State != "" {
			t.Errorf("recorded %+v", s)
		}

		l.save(5, func(pr *records.PullRequest) { deployed(1)(pr); deployed(2)(pr); deployed(3)(pr) })
		l.queue(5, "", old(ran(1)))
		l.queue(5, "", ran(2))
		l.queue(5, "", ran(3))
		l.wait(5 * time.Minute)
		dm := "dm T1/U42 A workflow failed after PR 5 merged" + dmCard + "\nThe Deploy workflow failed on main at abc."
		l.want("the person", dm+lateLine, dm, dm)
		if l.left() != 0 {
			t.Errorf("%d entries left", l.left())
		}
	})
}

// An approval that the line of a list says is not told again, whether its own entry
// is late or not. A later one is.
func TestApprovalInAList(t *testing.T) {
	old := func(e records.Entry) records.Entry { e.Happened = time.Now().Add(-time.Hour); return e }
	approved := func(rule, seq int) records.Entry {
		return under(records.Entry{Event: records.EventApproved, Key: records.ApprovedKey(0, seq)}, rule)
	}
	for _, late := range []bool{true, false} {
		for _, mode := range []records.Mode{records.ModeThread, records.ModeNone} {
			t.Run(fmt.Sprintf("late %v, %s", late, mode), func(t *testing.T) {
				inLine(t, func(l *line) {
					n := l.rule(allModes(mode))
					for _, i := range []int{1, 2} {
						l.save(i, nil, n)
						l.queue(i, room, old(under(needsReview, n)))
					}
					l.wait(30 * time.Second)
					l.save(1, func(pr *records.PullRequest) { pr.Approved, pr.ApprovalSeq = true, 1 })
					e := approved(n, 1)
					if late {
						e = old(e)
					}
					l.queue(1, room, e)
					l.wait(15 * time.Minute)
					state := "Open, Approved"
					if mode == records.ModeNone {
						state = "Open"
					}
					l.want("the channel", listPost+"\n• ["+state+"] PR 1 Add rate limiting\n• [Open] PR 2 Add rate limiting")
					if s := l.shown(1, room); !s.HasTold(records.ApprovedKey(0, 1)) || l.left() != 0 {
						t.Errorf("recorded %+v, %d entries left", s, l.left())
					}
					if mode == records.ModeNone {
						return
					}
					l.save(1, func(pr *records.PullRequest) { pr.ApprovalSeq = 2 })
					l.queue(1, room, approved(n, 2))
					l.wait(5 * time.Second)
					if calls := l.done(); len(calls) != 1 || !strings.HasPrefix(calls[0], "reply C1/1 Approved") {
						t.Errorf("a later approval gave %q", calls)
					}
				})
			})
		}
	}
}

// atSecondPost is a sender that runs a function while its second post is on its
// way. Only the worker uses it.
type atSecondPost struct {
	chat.Sender
	posts int
	f     func()
}

func (s *atSecondPost) Post(ctx context.Context, to chat.Channel, m chat.Message) (chat.MessageRef, error) {
	if s.posts++; s.posts == 2 {
		defer s.f()
	}
	return s.Sender.Post(ctx, to, m)
}

// If what a list told of one pull request cannot be recorded, the others in it are
// not told again.
func TestAListIsRecordedForTheOthers(t *testing.T) {
	old := func(e records.Entry) records.Entry { e.Happened = time.Now().Add(-time.Hour); return e }
	inLine(t, func(l *line) {
		// The sender is in place before the worker has anything to do.
		l.d.Sender = &atSecondPost{Sender: l.fake, f: func() {
			if err := l.db.DeleteShown(t.Context(), l.shown(1, room)); err != nil {
				t.Error(err)
			}
		}}
		n := l.rule(allModes(records.ModeThread))
		l.save(1, nil, n)
		l.queue(1, room, under(needsReview, n))
		l.wait(10 * time.Second)
		l.done()
		l.save(1, isMerged)
		l.queue(1, room, old(under(hasMerged, n)))
		for _, i := range []int{2, 3} {
			l.save(i, nil, n)
			l.queue(i, room, old(under(needsReview, n)))
		}
		l.wait(20 * time.Minute)
		posts := slices.DeleteFunc(l.done(), func(c string) bool { return !strings.HasPrefix(c, listPost) })
		if len(posts) != 1 || l.left() != 0 {
			t.Errorf("posted %q, with %d entries left", posts, l.left())
		}
	})
}

// unlinked is a store that cannot read the account links while it is down.
type unlinked struct {
	store.Store
	down atomic.Bool
}

func (s *unlinked) Get(ctx context.Context, key string) (store.Record, error) {
	if s.down.Load() && strings.HasPrefix(key, "links/") {
		return store.Record{}, errors.New("the disk is gone")
	}
	return s.Store.Get(ctx, key)
}

// A data store that fails while a post is built keeps the entry, and the platform
// is not blamed.
func TestStoreFailsInTheQueue(t *testing.T) {
	inLine(t, func(l *line) {
		n := l.rule(nil)
		l.save(5, nil, n)
		s := &unlinked{Store: l.store}
		s.down.Store(true)
		l.d.Records = records.New(s)
		l.queue(5, room, under(needsReview, n))
		l.wait(5 * time.Minute)
		l.want("while the store fails")
		if l.left() != 1 || !l.service().Failing.IsZero() || l.service().Refused != 0 {
			t.Errorf("%d entries left, and the service is %+v", l.left(), l.service())
		}
		s.down.Store(false)
		l.wait(6 * time.Minute)
		l.want("once it works", "post C1 "+roomPost)
		if l.left() != 0 {
			t.Error("the entry is left")
		}
	})
}
