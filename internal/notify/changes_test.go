package notify

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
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
	s, found, err := e.db.Sent(ctx, records.ChangesDM(ref, "R1"))
	if err != nil || !found || s.Ref != calls[0].Ref {
		t.Errorf("sent record = %+v, found %v, err %v; want the DM's ref", s, found, err)
	}
	if got, want := e.keys(t, "sent/"), []string{"sent/7/100/5/dm/changes/R1"}; !slices.Equal(got, want) {
		t.Errorf("sent records = %q, want %q", got, want)
	}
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

	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() { errs <- e.engine.PullRequestChanged(ctx, target, Hint{}) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		// As in TestEventsAtOnceSendOnce, a webhook may fail and be sent
		// again.
		if err != nil && !errors.Is(err, records.ErrConflict) && !strings.Contains(err.Error(), "still being sent") {
			t.Errorf("PullRequestChanged: %v", err)
		}
	}
	e.deliver(t, pr)
	got := e.dms()
	slices.Sort(got)
	if want := []string{changesDM("bob"), changesDM("carol")}; !slices.Equal(got, want) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
}

func TestChangesRequestedAfterAFailedSend(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	pr := reviewed(changesReview("bob", "R1"))
	e.gh.set(pr)
	e.chat.Fail(chattest.ErrRetryable)
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("PullRequestChanged = %v, want the send's error", err)
	}
	if r, _ := e.record(t); len(r.ChangeRequests) != 0 {
		t.Errorf("recorded %q after a failed send", r.ChangeRequests)
	}
	e.chat.Fail(nil)
	e.deliver(t, pr)
	e.deliver(t, pr)
	if got, want := e.dms(), []string{changesDM("bob")}; !slices.Equal(got, want) {
		t.Errorf("DMs after the redelivery = %q, want %q", got, want)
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

// When one of two DMs fails, the redelivery sends that one and not the other
// again.
func TestChangesRequestedByTwoWhenOneSendFails(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	pr := reviewed(changesReview("bob", "R1"), changesReview("carol", "R2"))
	e.gh.set(pr)
	e.engine.sender = &failingDM{Sender: e.chat, n: 2}
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); !errors.Is(err, chattest.ErrRetryable) {
		t.Fatalf("PullRequestChanged = %v, want the send's error", err)
	}
	e.deliver(t, pr)
	if got, want := e.dms(), []string{changesDM("bob"), changesDM("carol")}; !slices.Equal(got, want) {
		t.Errorf("DMs = %q, want %q", got, want)
	}
}

// A push between a DM and the save of the pull request's record does not send
// the DM again, whether the webhook that sent it failed or is still working.
func TestChangesRequestedThenAPushBeforeTheSave(t *testing.T) {
	bob, carol := changesReview("bob", "R1"), changesReview("carol", "R2")
	pushed := func(reviews ...githubapp.Review) githubapp.PullRequest {
		pr := reviewed(reviews...)
		pr.HeadSHA = "bbb"
		return pr
	}

	t.Run("after a failure", func(t *testing.T) {
		e := newEnv(t)
		e.deliver(t, open())
		e.gh.set(reviewed(bob, carol))
		e.engine.sender = &failingDM{Sender: e.chat, n: 2}
		if err := e.engine.PullRequestChanged(ctx, target, Hint{}); !errors.Is(err, chattest.ErrRetryable) {
			t.Fatalf("PullRequestChanged = %v, want the send's error", err)
		}
		// Bob, whose DM has gone, asks again after the push.
		e.deliver(t, pushed(changesReview("bob", "R3"), carol))
		if got, want := e.dms(), []string{changesDM("bob"), changesDM("bob"), changesDM("carol")}; !slices.Equal(got, want) {
			t.Errorf("DMs = %q, want %q", got, want)
		}
	})

	t.Run("after a failure, with no new review", func(t *testing.T) {
		e := newEnv(t)
		e.deliver(t, open())
		e.gh.set(reviewed(bob, carol))
		e.engine.sender = &failingDM{Sender: e.chat, n: 2}
		if err := e.engine.PullRequestChanged(ctx, target, Hint{}); !errors.Is(err, chattest.ErrRetryable) {
			t.Fatalf("PullRequestChanged = %v, want the send's error", err)
		}
		e.deliver(t, pushed(bob, carol))
		if got, want := e.dms(), []string{changesDM("bob"), changesDM("carol")}; !slices.Equal(got, want) {
			t.Errorf("DMs = %q, want %q", got, want)
		}
	})

	t.Run("while another webhook works", func(t *testing.T) {
		e := newEnv(t)
		e.deliver(t, reviewed(bob))
		e.gh.set(reviewed(bob, carol))
		// The push's webhook is handled between carol's DM and the save.
		e.engine.sender = &pushingDM{Sender: e.chat, push: func() {
			second := *e.engine
			second.sender = e.chat
			e.gh.set(pushed(bob, carol))
			if err := second.PullRequestChanged(ctx, target, Hint{}); err != nil && !strings.Contains(err.Error(), "still being sent") {
				t.Errorf("the push's webhook: %v", err)
			}
		}}
		if err := e.engine.PullRequestChanged(ctx, target, Hint{}); err != nil {
			t.Fatal(err)
		}
		e.deliver(t, pushed(bob, carol))
		if got, want := e.dms(), []string{changesDM("bob"), changesDM("carol")}; !slices.Equal(got, want) {
			t.Errorf("DMs = %q, want %q", got, want)
		}
	})
}

// pushingDM is a sender that calls push after its first DM has gone and before
// the engine hears that it has.
type pushingDM struct {
	chat.Sender
	push func()
}

func (s *pushingDM) DM(ctx context.Context, to chat.User, m chat.Message) (chat.MessageRef, error) {
	ref, err := s.Sender.DM(ctx, to, m)
	if push := s.push; push != nil {
		s.push = nil
		push()
	}
	return ref, err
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
			if got := e.keys(t, "sent/"); len(got) != 0 {
				t.Errorf("sent records = %q, want none claimed", got)
			}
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
