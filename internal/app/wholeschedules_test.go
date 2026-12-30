// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// The test in this file runs PullCue as a whole in random schedules. A pull
// request goes through its life while two copies of PullCue handle its webhooks,
// and every read, write and message takes a random time, so that the steps of the
// passes and the workers fall between each other in every order. In some schedules
// the passes stop part way, in some the platform takes no messages for a time or
// loses an answer, and in some a copy stops with its worker. A webhook that fails
// is delivered again.
//
// Each sort of trouble has a set of schedules. Only where an answer is lost or a
// worker stops may anything be told twice.
var (
	wholeSchedules     = flag.Int("whole-schedules", 200, "how many random schedules of the whole to run")
	firstWholeSchedule = flag.Uint64("first-whole-schedule", 1, "the number of the first of them")
)

// dice gives random numbers to the goroutines of one schedule.
type dice struct {
	mu  sync.Mutex
	rng *rand.Rand
}

func (d *dice) below(n time.Duration) time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	return time.Duration(d.rng.Int64N(int64(n)))
}

func (d *dice) chance(p float64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.rng.Float64() < p
}

// slowStore is a copy's store. Each call takes a random time, and none has any
// effect once the copy has stopped.
type slowStore struct {
	store.Store
	dice    *dice
	stopped *flagged
}

// flagged is a flag that is set once.
type flagged struct {
	mu sync.Mutex
	on bool
}

func (f *flagged) set() { f.mu.Lock(); defer f.mu.Unlock(); f.on = true }

func (f *flagged) isSet() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.on }

// step waits a random time before a call, and once more after it. Either way a copy
// that has stopped learns nothing.
func (s slowStore) step(f func() error) error {
	time.Sleep(s.dice.below(200 * time.Millisecond))
	if s.stopped.isSet() {
		return errStopped
	}
	err := f()
	time.Sleep(s.dice.below(200 * time.Millisecond))
	if s.stopped.isSet() {
		return errStopped
	}
	return err
}

func (s slowStore) Get(ctx context.Context, key string) (r store.Record, err error) {
	err = s.step(func() error { r, err = s.Store.Get(ctx, key); return err })
	return r, err
}

func (s slowStore) List(ctx context.Context, prefix string) (rs []store.Record, err error) {
	err = s.step(func() error { rs, err = s.Store.List(ctx, prefix); return err })
	return rs, err
}

func (s slowStore) Put(ctx context.Context, r store.Record) (v store.Version, err error) {
	err = s.step(func() error { v, err = s.Store.Put(ctx, r); return err })
	return v, err
}

func (s slowStore) Create(ctx context.Context, r store.Record) (v store.Version, err error) {
	err = s.step(func() error { v, err = s.Store.Create(ctx, r); return err })
	return v, err
}

func (s slowStore) Delete(ctx context.Context, key string) error {
	return s.step(func() error { return s.Store.Delete(ctx, key) })
}

// slowSender sends a copy's messages. Each takes a random time, and its answer can
// be lost.
type slowSender struct {
	chat.Sender
	dice    *dice
	stopped *flagged
	lose    float64
	// lost counts the answers that were lost, and none is once over is set.
	lost *atomic.Int32
	over *flagged
}

func (s slowSender) step(f func() error) error {
	time.Sleep(s.dice.below(500 * time.Millisecond))
	if s.stopped.isSet() {
		return errStopped
	}
	err := f()
	time.Sleep(s.dice.below(500 * time.Millisecond))
	if s.stopped.isSet() {
		return errStopped
	}
	if err == nil && s.lose > 0 && !s.over.isSet() && s.dice.chance(s.lose) {
		s.lost.Add(1)
		return errors.New("the answer was lost")
	}
	return err
}

func (s slowSender) DM(ctx context.Context, to chat.User, m chat.Message) (ref chat.MessageRef, err error) {
	err = s.step(func() error { ref, err = s.Sender.DM(ctx, to, m); return err })
	return ref, err
}

func (s slowSender) Post(ctx context.Context, to chat.Channel, m chat.Message) (ref chat.MessageRef, err error) {
	err = s.step(func() error { ref, err = s.Sender.Post(ctx, to, m); return err })
	return ref, err
}

func (s slowSender) Reply(ctx context.Context, to chat.MessageRef, m chat.Message, also bool) (ref chat.MessageRef, err error) {
	err = s.step(func() error { ref, err = s.Sender.Reply(ctx, to, m, also); return err })
	return ref, err
}

func (s slowSender) Edit(ctx context.Context, ref chat.MessageRef, m chat.Message) error {
	return s.step(func() error { return s.Sender.Edit(ctx, ref, m) })
}

func (s slowSender) React(ctx context.Context, ref chat.MessageRef, name string) error {
	return s.step(func() error { return s.Sender.React(ctx, ref, name) })
}

// trouble is what goes wrong in a schedule.
type trouble string

const (
	noTrouble    trouble = "nothing"
	passesStop   trouble = "passes stop"
	platformDown trouble = "the platform takes nothing for a time"
	answersLost  trouble = "answers are lost"
	copiesStop   trouble = "copies stop"
)

var troubles = []trouble{noTrouble, passesStop, platformDown, answersLost, copiesStop}

// life is what happens on GitHub in every schedule.
var life = []step{
	{hook: opened},
	{change: askTeam, hook: teamAsked},
	{change: setReviews(githubapp.ReviewChangesRequested, wholeReview("bob", "R1", githubapp.ReviewChangesRequested)), hook: reviewed},
	{change: failCheck("required", true), hook: checkFails},
	{change: failCheck("test/status", true), hook: statusBad},
	{change: setReviews(githubapp.ReviewRequired, wholeReview("alice", "R2", githubapp.ReviewApproved, wholeTesters)), hook: reviewed},
	{change: func(pr *githubapp.PullRequest) {
		pr.Reviews, pr.Dismissed = nil, []githubapp.Review{wholeReview("alice", "R2", githubapp.ReviewDismissed, wholeTesters)}
	}, hook: dismissed},
	{change: setReviews(githubapp.ReviewApproved, wholeReview("carol", "R3", githubapp.ReviewApproved, wholeTesters)), hook: reviewed},
	{change: mergeNow, hook: merging},
	{hook: runFails},
}

func TestWholeSchedules(t *testing.T) {
	var mu sync.Mutex
	messages, repeats := map[trouble]int{}, map[trouble]int{}
	t.Run("run", func(t *testing.T) {
		for i := range *wholeSchedules {
			seed := *firstWholeSchedule + uint64(i)
			x := troubles[seed%uint64(len(troubles))]
			t.Run(fmt.Sprintf("%d, %s", seed, x), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					sent, twice := wholeSchedule(t, seed, x)
					mu.Lock()
					defer mu.Unlock()
					messages[x] += sent
					repeats[x] += twice
				})
			})
		}
	})
	for _, x := range troubles {
		t.Logf("%s: %d messages, %d of them repeats", x, messages[x], repeats[x])
	}
	if *wholeSchedules >= 200 && repeats[answersLost] == 0 {
		t.Error("nothing was told twice where answers are lost, so the schedules leave out what they are for")
	}
}

// wholeSchedule runs one schedule, checks it, and counts the messages and those
// that were sent more than once.
func wholeSchedule(t *testing.T, seed uint64, x trouble) (sent, repeats int) {
	d := &dice{rng: rand.New(rand.NewPCG(seed, 1))}
	s := newSite(t, store.NewMemory())
	s.hub.pause = func() { time.Sleep(d.below(time.Second)) }
	if _, err := s.db.AddRule(t.Context(), wholeRule("C1", true, records.ModeThread, records.ModeThread, records.ModeThread, records.ModeThread)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.AddRule(t.Context(), wholeRule("C2", false, records.ModeEmoji, records.ModeEmoji, records.ModeEmoji, records.ModeEmoji)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(25 * time.Minute)

	// live are the two copies that run. Each has its passes and its worker stopped
	// together or, if only passes stop, the passes alone.
	type running struct {
		*replica
		passes, worker *flagged
	}
	var mu sync.Mutex
	live := make([]running, 2)
	var all []*replica
	// unsure is at most how many messages PullCue cannot know the fate of. A worker
	// that stops can be sending one to each of the three destinations.
	var unsure atomic.Int32
	noMoreLost := &flagged{}
	begin := func(i int) {
		r := running{passes: &flagged{}, worker: &flagged{}}
		p := parts{passes: slowStore{s.st, d, r.passes}, worker: slowStore{s.st, d, r.worker}, sender: slowSender{Sender: s.chat, dice: d, stopped: r.worker}}
		if x == answersLost {
			p.sender = slowSender{Sender: s.chat, dice: d, stopped: r.worker, lose: 0.2, lost: &unsure, over: noMoreLost}
		}
		mu.Lock()
		defer mu.Unlock()
		r.replica = s.start(fmt.Sprintf("%d-%d", i, len(all)), p)
		live[i] = r
		all = append(all, r.replica)
	}
	begin(0)
	begin(1)
	s.hub.to = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		i := 0
		if d.chance(0.5) {
			i = 1
		}
		to := live[i].handler
		mu.Unlock()
		to.ServeHTTP(w, r)
	})

	over := make(chan struct{})
	var trouble sync.WaitGroup
	trouble.Go(func() {
		for {
			select {
			case <-over:
				return
			case <-time.After(time.Second + d.below(6*time.Second)):
			}
			switch x {
			case passesStop, copiesStop:
				i := 0
				if d.chance(0.5) {
					i = 1
				}
				live[i].passes.set()
				if x == copiesStop {
					live[i].worker.set()
					unsure.Add(3)
				} else {
					// The worker of a copy whose passes have stopped is stopped as at a
					// shutdown, which loses nothing.
					live[i].stop()
				}
				begin(i)
			case platformDown:
				s.chat.Fail(chattest.ErrRetryable)
				time.Sleep(d.below(8 * time.Second))
				s.chat.Fail(nil)
			}
		}
	})

	var webhooks sync.WaitGroup
	for _, step := range life {
		// The run takes longer than the webhook of the merge. One that fails before the
		// merge is recorded calls for nothing.
		for step.hook.file == runFails.file {
			if pr, _, err := s.db.PR(t.Context(), wholeRef); err != nil || pr.State == records.PRMerged {
				break
			}
			time.Sleep(time.Second)
		}
		s.hub.change(wholeNumber, step.change)
		webhooks.Go(func() {
			time.Sleep(d.below(2 * time.Second))
			guid, code := s.hub.send(step.hook)
			again := d.chance(0.2)
			for code != http.StatusOK || again {
				if code == http.StatusOK {
					// GitHub delivers a webhook that was handled again now and then.
					again = false
				}
				time.Sleep(time.Second + d.below(20*time.Second))
				code = s.hub.deliver(guid)
			}
		})
		time.Sleep(d.below(15 * time.Second))
	}
	webhooks.Wait()
	close(over)
	trouble.Wait()
	// A job whose answer is lost seven times in a row would wait for its next try
	// beyond the end of the schedule.
	time.Sleep(5 * time.Minute)
	noMoreLost.set()
	time.Sleep(15 * time.Minute)
	for _, r := range all {
		r.stop()
	}

	s.wantDone()
	lines := s.newLines()
	times := map[string]int{}
	for _, l := range lines {
		if strings.Contains(l, " edit") || strings.Contains(l, " reaction") {
			// An edit and a reaction can be made again without telling anyone twice.
			continue
		}
		what, _, _ := strings.Cut(l, " as ") // A post can be made again in another state.
		if times[what]++; times[what] > 1 {
			repeats++
		}
		sent++
	}
	fail := func(format string, args ...any) {
		t.Helper()
		t.Errorf("schedule %d, %s: %s\n%s", seed, x, fmt.Sprintf(format, args...), strings.Join(lines, "\n"))
	}
	if n := int(unsure.Load()); repeats > n {
		fail("%d messages were sent again, and the fate of at most %d was not known", repeats, n)
	}
	if times["DM: A workflow failed after PR 7 merged"] == 0 {
		fail("the author was not told of the workflow")
	}
	for channel, told := range map[string]func(chat.MessageRef) bool{
		"C1": func(chat.MessageRef) bool { return times["C1 reply: Merged into main"] > 0 },
		"C2": func(ref chat.MessageRef) bool { return slices.Contains(s.chat.Reactions(ref), "tada") },
	} {
		if times[channel+" post"] == 0 {
			if x == noTrouble {
				fail("nothing was posted in %s", channel)
			}
			continue
		}
		p := s.post(channel)
		ref := chat.MessageRef(p.Notes["post"])
		if ref == "" && unsure.Load() > 0 {
			// PullCue does not know of the post, and the pull request merged before it
			// could be posted again.
			continue
		}
		m, _ := s.chat.Message(ref)
		if p.State != records.PostMerged || m.Card == nil || m.Card.Icon != chat.IconMerged {
			fail("the post in %s is recorded as %q and is %+v, want it merged", channel, p.State, m)
		}
		if !told(ref) {
			fail("%s was not told of the merge", channel)
		}
	}
	return sent, repeats
}
