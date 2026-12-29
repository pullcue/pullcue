// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

import (
	"context"
	"slices"
	"testing"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
)

// reviewed is an open pull request with the reviews, as GitHub gives it on a
// branch that requires an approval.
func reviewed(reviews ...githubapp.Review) githubapp.PullRequest {
	return with(func(pr *githubapp.PullRequest) {
		pr.Reviews = reviews
		if slices.ContainsFunc(reviews, func(r githubapp.Review) bool { return r.State == githubapp.ReviewChangesRequested }) {
			pr.ReviewDecision = githubapp.ReviewChangesRequested
		}
	})
}

// changesDM is the DM about changes the login requested.
func changesDM(login string) string {
	return "Changes requested on PR 5" + prCardText + "\nRequested by @" + login + "  ·  View review"
}

func TestChangesRequestedSendsOneDM(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.deliver(t, reviewed(changesReview("bob", "R1")))
	e.deliver(t, reviewed(changesReview("bob", "R1")))

	calls := e.chat.CallsOf(chattest.OpDM)
	if len(calls) != 1 || calls[0].User != author {
		t.Fatalf("DMs = %+v, want one to the author", calls)
	}
	if got, want := calls[0].Message.PlainText(), changesDM("bob"); got != want {
		t.Errorf("DM =\n%s\nwant\n%s", got, want)
	}
	e.wantTold(t, records.ChangesRequestedKey("12", 1))
}

// After a DM about a reviewer's request, another request from them sends
// nothing until the author has pushed or every request has been cleared.
// Another reviewer's request sends a DM of its own.
func TestChangesRequestedAgain(t *testing.T) {
	first := reviewed(changesReview("bob", "R1"))
	onPush := func(pr githubapp.PullRequest) githubapp.PullRequest {
		pr.HeadSHA = "bbb"
		return pr
	}
	for _, tc := range []struct {
		name string
		then []githubapp.PullRequest
		want []string
	}{
		{"by another reviewer, nothing fixed", []githubapp.PullRequest{
			reviewed(changesReview("bob", "R1"), changesReview("carol", "R2")),
		}, []string{changesDM("carol")}},
		{"by each of two twice, nothing fixed", []githubapp.PullRequest{
			reviewed(changesReview("bob", "R1"), changesReview("carol", "R2")),
			reviewed(changesReview("bob", "R3"), changesReview("carol", "R2")),
			reviewed(changesReview("bob", "R3"), changesReview("carol", "R4")),
		}, []string{changesDM("carol")}},
		{"by the same reviewer, nothing fixed", []githubapp.PullRequest{reviewed(changesReview("bob", "R2"))}, nil},
		{"a push alone", []githubapp.PullRequest{onPush(first)}, nil},
		{"by the same reviewer after a push", []githubapp.PullRequest{
			onPush(first), onPush(reviewed(changesReview("bob", "R2"))),
		}, []string{changesDM("bob")}},
		{"by each of two after a push", []githubapp.PullRequest{
			onPush(first), onPush(reviewed(changesReview("bob", "R1"), changesReview("carol", "R2"))),
			onPush(reviewed(changesReview("bob", "R3"), changesReview("carol", "R2"))),
		}, []string{changesDM("carol"), changesDM("bob")}},
		{"by the same reviewer after they approved", []githubapp.PullRequest{
			reviewed(approve("bob")), reviewed(changesReview("bob", "R2")),
		}, []string{changesDM("bob")}},
		{"by the same reviewer after their review was dismissed", []githubapp.PullRequest{
			reviewed(), reviewed(changesReview("bob", "R2")),
		}, []string{changesDM("bob")}},
		{"by another after the reviewer approved", []githubapp.PullRequest{
			reviewed(approve("bob")), reviewed(approve("bob"), changesReview("carol", "R2")),
		}, []string{changesDM("carol")}},
		{"after one of two approved", []githubapp.PullRequest{
			reviewed(changesReview("bob", "R1"), changesReview("carol", "R2")),
			reviewed(approve("bob"), changesReview("carol", "R2")),
			reviewed(changesReview("bob", "R3"), changesReview("carol", "R2")),
		}, []string{changesDM("carol")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.deliver(t, first)
			for _, pr := range tc.then {
				e.deliver(t, pr)
				e.deliver(t, pr)
			}
			if got, want := e.dms(), append([]string{changesDM("bob")}, tc.want...); !slices.Equal(got, want) {
				t.Errorf("DMs = %q, want %q", got, want)
			}
		})
	}
}

func TestChangesRequestedByTwoAtOnceSendsEachADM(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.deliver(t, reviewed(changesReview("bob", "R1"), changesReview("carol", "R2")))
	if got, want := e.dms(), []string{changesDM("bob"), changesDM("carol")}; !slices.Equal(got, want) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
}

// Deleted accounts have no login, so one is not taken for another.
func TestChangesRequestedByTwoDeletedAccounts(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, reviewed(changesReview("", "R1")))
	e.deliver(t, reviewed(changesReview("", "R1"), changesReview("", "R2")))
	if got := e.dms(); len(got) != 2 {
		t.Errorf("DMs = %q, want two", got)
	}
}

func TestChangesRequestedBesideAnApproval(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.deliver(t, reviewed(approve("alice"), changesReview("bob", "R1")))
	if got, want := e.dms(), []string{changesDM("bob")}; !slices.Equal(got, want) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
}

func TestChangesRequestedThenApproved(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, reviewed(changesReview("bob", "R1")))
	e.deliver(t, approvedPR())
	if got, want := e.dms(), []string{changesDM("bob"), approvedDM}; !slices.Equal(got, want) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
}

func TestChangesRequestedOnADraft(t *testing.T) {
	e := newEnv(t)
	draft := reviewed(changesReview("bob", "R1"))
	draft.Draft = true
	e.deliver(t, draft)
	e.deliver(t, reviewed(changesReview("bob", "R1")))
	if got, want := e.dms(), []string{changesDM("bob")}; !slices.Equal(got, want) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
}

func TestChangesRequestedAtOnceSendsOnce(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	pr := reviewed(changesReview("bob", "R1"), changesReview("carol", "R2"))
	e.gh.set(pr)
	e.atOnce(8, aboutPR)
	got := e.dms()
	slices.Sort(got)
	if want := []string{changesDM("bob"), changesDM("carol")}; !slices.Equal(got, want) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
}

func TestChangesRequestedWhileThePlatformFails(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	pr := reviewed(changesReview("bob", "R1"))
	e.chat.Fail(chattest.ErrRetryable)
	e.deliverFailing(t, pr)
	e.deliverFailing(t, pr)
	e.chat.Fail(nil)
	e.catchUp(t)
	e.deliver(t, pr)
	if got, want := e.dms(), []string{changesDM("bob")}; !slices.Equal(got, want) {
		t.Errorf("DMs once the platform works = %q, want %q", got, want)
	}
}

// failingDM is a sender whose nth DM fails in a way that trying again fixes.
type failingDM struct {
	chat.Sender
	n, sent int
}

func (s *failingDM) DM(ctx context.Context, to chat.User, m chat.Message) (chat.MessageRef, error) {
	s.sent++
	if s.sent == s.n {
		return "", chattest.ErrRetryable
	}
	return s.Sender.DM(ctx, to, m)
}

// When one of two DMs fails, the next try sends that one and not the other again.
func TestChangesRequestedByTwoWhenOneSendFails(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.sender = &failingDM{Sender: e.chat, n: 2}
	e.deliver(t, reviewed(changesReview("bob", "R1"), changesReview("carol", "R2")))
	if got, want := e.dms(), []string{changesDM("bob"), changesDM("carol")}; !slices.Equal(got, want) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
}

// A push while the DMs wait does not send one again, and starts a new round.
func TestChangesRequestedThenAPushWhileTheDMsWait(t *testing.T) {
	bob, carol := changesReview("bob", "R1"), changesReview("carol", "R2")
	waiting := func(t *testing.T) *env {
		e := newEnv(t)
		e.deliver(t, open())
		e.chat.Fail(chattest.ErrRetryable)
		e.deliverFailing(t, reviewed(bob, carol))
		return e
	}
	t.Run("and a new review", func(t *testing.T) {
		e := waiting(t)
		e.deliverFailing(t, pushed("bbb", reviewed(changesReview("bob", "R3"), carol)))
		e.chat.Fail(nil)
		e.catchUp(t)
		// Bob has asked twice, before the push and after it, and his DM shows the
		// later one.
		if got, want := e.dms(), []string{changesDM("bob"), changesDM("carol")}; !slices.Equal(got, want) {
			t.Errorf("DMs = %q, want %q", got, want)
		}
	})
	t.Run("and no new review", func(t *testing.T) {
		e := waiting(t)
		e.deliverFailing(t, pushed("bbb", reviewed(bob, carol)))
		e.chat.Fail(nil)
		e.catchUp(t)
		if got, want := e.dms(), []string{changesDM("bob"), changesDM("carol")}; !slices.Equal(got, want) {
			t.Errorf("DMs = %q, want %q", got, want)
		}
	})
}

func TestNoChangesRequestedDM(t *testing.T) {
	asked := reviewed(changesReview("bob", "R1"))
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, e *env)
		pr    func(*githubapp.PullRequest)
	}{
		{"switched off", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { setBox(r, settings.ChangesRequested, false) })
		}, nil},
		{"author declined", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.State = records.RepoIgnored })
		}, nil},
		{"a required label missing", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.Filters.RequireLabels = []string{"frontend"} })
		}, nil},
		{"author not linked", func(t *testing.T, e *env) {
			if err := e.db.DeleteLink(ctx, author, 42); err != nil {
				t.Fatal(err)
			}
		}, nil},
		{"closed before the webhook", nil, func(pr *githubapp.PullRequest) { pr.State, pr.ClosedAt = githubapp.PRClosed, closedAt }},
		{"approved since", nil, func(pr *githubapp.PullRequest) {
			pr.ReviewDecision, pr.Reviews = githubapp.ReviewRequired, []githubapp.Review{approve("bob")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			if tc.setup != nil {
				tc.setup(t, e)
			}
			e.deliver(t, open())
			pr := asked
			if tc.pr != nil {
				tc.pr(&pr)
			}
			e.deliver(t, pr)
			if got := e.dms(); len(got) != 0 {
				t.Errorf("DMs = %q, want none", got)
			}
			e.wantTold(t)
		})
	}
}

// A review the author was not subscribed for is not sent once they are.
func TestChangesRequestedIsNotRetroactive(t *testing.T) {
	e := newEnv(t)
	e.choose(t, func(r *records.PersonRepo) { setBox(r, settings.ChangesRequested, false) })
	e.deliver(t, reviewed(changesReview("bob", "R1")))
	e.choose(t, func(r *records.PersonRepo) { setBox(r, settings.ChangesRequested, true) })
	e.deliver(t, reviewed(changesReview("bob", "R1")))
	if got := e.dms(); len(got) != 0 {
		t.Errorf("DMs = %q, want none", got)
	}
	// Another reviewer's is sent, and so is the first's if they ask again,
	// because the author has not been told about them.
	e.deliver(t, reviewed(changesReview("bob", "R1"), changesReview("carol", "R2")))
	e.deliver(t, reviewed(changesReview("bob", "R3"), changesReview("carol", "R2")))
	if got, want := e.dms(), []string{changesDM("carol"), changesDM("bob")}; !slices.Equal(got, want) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
}

// A reviewer who renames their account and asks again in the same round is the
// same reviewer. Someone who has taken the old login is another.
func TestChangesRequestedByARenamedReviewer(t *testing.T) {
	e := newEnv(t)
	again, taker := changesReview("bob", "R2"), changesReview("bob", "R3")
	again.Login = "robert"
	taker.ReviewerID = 99
	e.deliver(t, reviewed(changesReview("bob", "R1")))
	e.deliver(t, reviewed(again))
	if got, want := e.dms(), []string{changesDM("bob")}; !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
	e.deliver(t, reviewed(again, taker))
	if got, want := e.dms(), []string{changesDM("bob"), changesDM("bob")}; !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
}
