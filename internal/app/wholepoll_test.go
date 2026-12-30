// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/poll"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// cover puts the repository into the installation, or takes it out, with no webhook.
func (h *hub) cover(covered bool) { h.mu.Lock(); defer h.mu.Unlock(); h.takenOut = !covered }

func (h *hub) searched() int { h.mu.Lock(); defer h.mu.Unlock(); return h.searches }

// beforeRound sleeps until a while before the next round. began is when the copy
// started, or any later round.
func beforeRound(began time.Time, d time.Duration) {
	since := time.Since(began)
	time.Sleep(since.Truncate(poll.Interval) + poll.Interval - since - d)
}

// PullCue refuses a webhook, or never gets it. The next round tells what it would have
// told, as on time, and the webhook tells nothing more when it is delivered later.
func TestWholeRefusedWebhook(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		c := s.start("a", parts{})
		defer c.stop()
		began := time.Now()
		s.hub.to = c.handler
		s.hub.change(wholeNumber, nil)
		s.hub.send(opened)
		time.Sleep(6 * time.Minute)
		s.wantLines("before")

		s.hub.to = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
		s.hub.change(wholeNumber, setReviews(githubapp.ReviewChangesRequested, wholeReview("bob", "R1", githubapp.ReviewChangesRequested)))
		guid, code := s.hub.send(reviewed)
		if code != http.StatusInternalServerError {
			t.Fatalf("the webhook was answered %d", code)
		}
		beforeRound(began, time.Second)
		s.wantLines("before the next round")
		time.Sleep(30 * time.Second)
		s.wantLines("after the next round", "DM: Changes requested on PR 7")

		s.hub.to = c.handler
		if code := s.hub.deliver(guid); code != http.StatusOK {
			t.Errorf("the webhook was answered %d the second time", code)
		}
		time.Sleep(time.Hour)
		s.wantLines("once the webhook has come")
		s.wantDone()
	})
}

// A check fails 45 minutes after its push, and its webhook never comes. The next round
// tells of it, as on time. The checks that fail before the round after that are added to
// the message, and one whose webhook comes later adds nothing.
func TestWholeCheckThatFailsLongAfterItsPush(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		c := s.start("a", parts{})
		defer c.stop()
		began := time.Now()
		time.Sleep(time.Minute)
		s.hub.to = c.handler
		s.hub.change(wholeNumber, nil)
		s.hub.send(opened)
		time.Sleep(45 * time.Minute)
		s.wantLines("before the check fails")

		s.hub.change(wholeNumber, failCheck("required", true))
		beforeRound(began, time.Second)
		s.wantLines("before the next round")
		time.Sleep(30 * time.Second)
		s.wantLines("after the next round", requiredLine)

		s.hub.change(wholeNumber, failCheck("test/status", true))
		s.hub.change(wholeNumber, failCheck("test/other", true))
		beforeRound(began, time.Second)
		s.wantLines("before the round after that")
		time.Sleep(30 * time.Second)
		s.wantLines("after the round after that", "DM edit: Required checks failed on PR 7")

		s.hub.send(checkFails)
		time.Sleep(2 * time.Hour)
		s.wantLines("afterwards")
		s.wantDone()
	})
}

// A pull request is opened on a commit whose checks have failed, and no webhook comes.
// The next round tells of all of them in one message.
func TestWholeOpenedOnAFailedCommit(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		c := s.start("a", parts{})
		defer c.stop()
		time.Sleep(6 * time.Minute)
		s.hub.change(wholeNumber, func(pr *githubapp.PullRequest) {
			failCheck("required", true)(pr)
			failCheck("test/status", true)(pr)
		})
		time.Sleep(5 * time.Minute)
		s.wantLines("after the next round", requiredLine)
		time.Sleep(2 * time.Hour)
		s.wantLines("afterwards")
		s.wantDone()
	})
}

// GitHub cannot give the pull request's checks for a while, in which a check fails, an
// approval comes and the author pushes. The approval is told at once, and the check that
// has failed on the new commit by the next round after that.
func TestWholeChecksThatCannotBeRead(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		c := s.start("a", parts{})
		defer c.stop()
		time.Sleep(time.Minute)
		s.hub.to = c.handler
		s.hub.change(wholeNumber, push(otherHead))
		s.hub.send(opened)

		serve := func(err error) { s.hub.mu.Lock(); defer s.hub.mu.Unlock(); s.hub.checksErr = err }
		serve(errors.New("GitHub GraphQL: Something went wrong"))
		s.hub.change(wholeNumber, pushFailing(wholeHead))
		s.hub.send(pushed)
		if _, code := s.hub.send(checkFails); code != http.StatusInternalServerError {
			t.Errorf("the check's webhook was answered %d", code)
		}
		s.hub.change(wholeNumber, setReviews(githubapp.ReviewApproved, wholeReview("alice", "R1", githubapp.ReviewApproved)))
		if _, code := s.hub.send(reviewed); code != http.StatusOK {
			t.Errorf("the approval's webhook was answered %d", code)
		}
		time.Sleep(20 * time.Second)
		s.wantLines("the approval", approvedLine)
		time.Sleep(20 * time.Minute)
		s.wantLines("while the checks cannot be read")

		serve(nil)
		time.Sleep(5 * time.Minute)
		s.wantLines("once they can", requiredLine)
		time.Sleep(2 * time.Hour)
		s.wantLines("afterwards")
		s.wantDone()
	})
}

// Slack takes no messages while a check has failed. Every pass meanwhile finds that the
// author was not told of it, and they are told once.
func TestWholeFailedCheckWhileSlackFails(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		c := s.start("a", parts{})
		defer c.stop()
		s.hub.to = c.handler
		s.hub.change(wholeNumber, nil)
		s.hub.send(opened)
		time.Sleep(6 * time.Minute)
		s.chat.Fail(chattest.ErrRetryable)
		s.hub.change(wholeNumber, failCheck("required", true))
		s.hub.send(checkFails)
		for n := range 4 {
			s.hub.change(wholeNumber, func(pr *githubapp.PullRequest) { pr.Labels = []string{fmt.Sprint(n)} })
			time.Sleep(6 * time.Minute)
		}
		s.newLines()
		s.chat.Fail(nil)
		time.Sleep(2 * time.Hour)
		if got := s.newLines(); len(got) != 1 || !strings.HasPrefix(got[0], requiredLine) {
			t.Errorf("told %q once Slack worked, want one message about the check", got)
		}
		s.wantDone()
	})
}

// In every step of every story a round begins about when the webhook comes, on two
// copies whose reads take a random time. Everyone is told as without the round, once.
func TestWholeRoundBesideAWebhook(t *testing.T) {
	const times = 20
	for _, y := range stories {
		t.Run(y.name, func(t *testing.T) {
			for seed := range uint64(times) {
				synctest.Test(t, func(t *testing.T) {
					d := &dice{rng: rand.New(rand.NewPCG(seed, 2))}
					s := newSite(t, store.NewMemory())
					s.hub.pause = func() { time.Sleep(d.below(time.Second)) }
					a, b := s.start("a", parts{}), s.start("b", parts{})
					defer a.stop()
					defer b.stop()
					began := time.Now()
					s.hub.to = a.handler
					y.begin(t, s)
					for i, x := range y.steps {
						beforeRound(began, d.below(2*time.Second))
						before := s.hub.searched()
						s.hub.change(wholeNumber, x.change)
						time.Sleep(d.below(2 * time.Second))
						if _, code := s.hub.send(x.hook); code != http.StatusOK {
							t.Errorf("schedule %d, step %d: answered %d", seed, i, code)
						}
						time.Sleep(settled)
						if got := s.hub.searched() - before; got != 1 {
							t.Errorf("schedule %d, step %d: %d rounds, want one", seed, i, got)
						}
						s.wantLines(fmt.Sprintf("schedule %d, step %d, %s", seed, i, x.hook.file), x.want...)
					}
					s.wantDone()
				})
			}
		})
	}
}

// A repository joins the installation. The channel that has a notification for it gets
// one list of what has been open there, and an author who has not chosen anything for it
// gets one offer. A pull request that changed a minute ago is posted by itself.
func TestWholeRepositoryThatJoins(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		if err := s.db.DeletePersonRepo(t.Context(), wholeAuthor, wholeRepository); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.AddRule(t.Context(), wholeRule("C1", false, records.ModeThread, records.ModeThread, records.ModeThread, records.ModeThread)); err != nil {
			t.Fatal(err)
		}
		s.hub.cover(false)
		c := s.start("a", parts{})
		defer c.stop()
		began := time.Now()
		time.Sleep(time.Minute)
		for n := 10; n < 13; n++ {
			s.hub.change(n, nil)
		}
		time.Sleep(3 * time.Hour)
		s.wantLines("while the repository is not covered")

		beforeRound(began, time.Minute)
		s.hub.change(20, nil)
		s.hub.cover(true)
		time.Sleep(20 * time.Minute)
		got := s.newLines()
		slices.Sort(got)
		want := []string{"C1 post as review-requested: PR 20  Add events", "C1 post: " + channelList, "DM: Subscribe to repository pullcue/sandbox?"}
		if !slices.Equal(got, want) {
			t.Errorf("told\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		s.wantDone()
	})
}
