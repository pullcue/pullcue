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
	"github.com/pullcue/pullcue/internal/store"
	"github.com/pullcue/pullcue/internal/subscriptions"
)

const offerDM = "Subscribe to repository acme/api?\n" +
	"You recently created a PR in acme/api. Would you like to receive notifications when your PRs in this repository need attention?"

// offers returns the offers sent, by their text.
func (e *env) offers() []string {
	var out []string
	for _, c := range e.chat.CallsOf(chattest.OpDM) {
		if len(c.Message.Buttons) > 0 {
			out = append(out, c.Message.PlainText())
		}
	}
	return out
}

// sub reads the author's record for the repository.
func (e *env) sub(t *testing.T) (records.Subscription, bool) {
	t.Helper()
	s, found, err := e.db.Subscription(ctx, author, ref.Repository)
	if err != nil {
		t.Fatal(err)
	}
	return s, found
}

func TestOfferSentOnceForANewPR(t *testing.T) {
	e := newEnv(t)
	e.engine.githubWeb = "https://github.com"
	e.noSub(t)
	e.deliver(t, open())

	calls := e.chat.CallsOf(chattest.OpDM)
	if len(calls) != 1 || calls[0].User != author {
		t.Fatalf("DMs = %+v, want one offer to the author", calls)
	}
	if got := calls[0].Message.PlainText(); got != offerDM {
		t.Errorf("offer =\n%s\nwant\n%s", got, offerDM)
	}
	if got := len(calls[0].Message.Buttons); got != 2 {
		t.Errorf("%d buttons, want 2", got)
	}
	if c := calls[0].Message.Card; c == nil || c.Icon != chat.IconSubscribe ||
		c.Body[0][1] != chat.Link("https://github.com/acme/api", "acme/api") {
		t.Errorf("card %+v, want the subscribe icon and the repository linked to GitHub", c)
	}
	s, found := e.sub(t)
	if !found || s.State != records.SubscriptionOffered || s.Offer != calls[0].Ref ||
		s.RepositoryName != "acme/api" || !s.ChangedAt.Equal(clock) {
		t.Errorf("record = %+v, found %v; want offered, with the offer's reference", s, found)
	}

	// The same event again, and another event on the pull request.
	e.deliver(t, open())
	e.deliver(t, with(func(pr *githubapp.PullRequest) { pr.Labels = []string{"x"} }))
	if got := e.dms(); len(got) != 1 {
		t.Errorf("%d DMs, want the one offer", len(got))
	}
	if _, found := e.record(t); !found {
		t.Error("the pull request's record was not saved")
	}
}

func TestOffersAtOnceSendOne(t *testing.T) {
	e := newEnv(t)
	e.noSub(t)
	e.gh.set(open())

	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() { errs <- e.engine.PullRequestChanged(ctx, target, Hint{}) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil && !errors.Is(err, records.ErrConflict) {
			t.Errorf("PullRequestChanged: %v", err)
		}
	}
	if got := e.offers(); len(got) != 1 {
		t.Errorf("%d offers, want 1", len(got))
	}
}

func TestOfferThatFailsIsSentByTheNextDelivery(t *testing.T) {
	e := newEnv(t)
	e.noSub(t)
	e.gh.set(open())
	e.chat.Fail(chattest.ErrRetryable)
	if err := e.engine.PullRequestChanged(ctx, target, Hint{}); err == nil {
		t.Fatal("PullRequestChanged = nil, want the send's error")
	}
	if _, found := e.sub(t); found {
		t.Error("the record is left after the offer failed")
	}
	if _, found := e.record(t); found {
		t.Error("the pull request's record was saved after the offer failed")
	}

	e.chat.Fail(nil)
	e.deliver(t, open())
	e.deliver(t, open())
	if got := e.offers(); !slices.Equal(got, []string{offerDM}) {
		t.Errorf("offers = %q, want one", got)
	}
	if s, _ := e.sub(t); s.State != records.SubscriptionOffered || s.Offer == "" {
		t.Errorf("record = %+v, want offered with a reference", s)
	}
}

func TestOfferThatCannotBeSentKeepsItsRecord(t *testing.T) {
	e := newEnv(t)
	e.noSub(t)
	e.chat.Fail(chattest.ErrPermanent)
	e.deliver(t, open())
	s, found := e.sub(t)
	if !found || s.State != records.SubscriptionOffered || s.Offer != "" {
		t.Errorf("record = %+v, found %v; want offered with no reference", s, found)
	}
	e.chat.Fail(nil)
	e.deliver(t, open())
	if got := e.dms(); len(got) != 0 {
		t.Errorf("DMs = %q, want none: the offer counts as sent", got)
	}
}

func TestNoOffer(t *testing.T) {
	closed := with(func(pr *githubapp.PullRequest) { pr.State, pr.ClosedAt = githubapp.PRClosed, closedAt })
	for _, tc := range []struct {
		name  string
		state records.SubscriptionState // the record's state, or "" for none
		setup func(*testing.T, *env)
		pr    githubapp.PullRequest
	}{
		{"offered already", records.SubscriptionOffered, nil, open()},
		{"declined", records.SubscriptionDeclined, nil, open()},
		{"subscribed", records.SubscriptionSubscribed, nil, open()},
		{"a draft", "", nil, with(func(pr *githubapp.PullRequest) { pr.Draft = true })},
		{"closed", "", nil, closed},
		{"merged", "", nil, mergedPR()},
		{"author not linked", "", func(t *testing.T, e *env) {
			if err := e.db.DeleteLink(ctx, author, 42); err != nil {
				t.Fatal(err)
			}
		}, open()},
		{"author's account deleted", "", nil, with(func(pr *githubapp.PullRequest) { pr.Author = githubapp.Account{} })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			if tc.state == "" {
				e.noSub(t)
			} else {
				e.changeSub(t, func(s *records.Subscription) { s.State = tc.state })
			}
			if tc.setup != nil {
				tc.setup(t, e)
			}
			e.deliver(t, tc.pr)
			if got := e.offers(); len(got) != 0 {
				t.Errorf("offers = %q, want none", got)
			}
			s, found := e.sub(t)
			if tc.state == "" && found {
				t.Errorf("a record was made: %+v", s)
			}
			if tc.state != "" && s.State != tc.state {
				t.Errorf("the record's state is %q, want %q", s.State, tc.state)
			}
		})
	}
}

// Catch-up asks for a webhook again after a stop. The pull request has
// closed since, so it is read as closed, and no offer is sent.
func TestNoOfferWhenCaughtUpAfterTheClose(t *testing.T) {
	e := newEnv(t)
	e.noSub(t)
	if err := e.db.DeleteLink(ctx, author, 42); err != nil {
		t.Fatal(err)
	}
	e.deliver(t, open())
	if _, _, err := e.db.PutLink(ctx, records.Link{GitHubUserID: 42, GitHubLogin: "octocat", Chat: author, Source: records.SourceSelf, LinkedAt: clock}); err != nil {
		t.Fatal(err)
	}
	e.deliver(t, with(func(pr *githubapp.PullRequest) { pr.State, pr.ClosedAt = githubapp.PRClosed, closedAt }))
	if got := e.offers(); len(got) != 0 {
		t.Errorf("offers = %q, want none", got)
	}
}

func TestDraftOffersWhenMarkedReady(t *testing.T) {
	e := newEnv(t)
	e.noSub(t)
	e.deliver(t, with(func(pr *githubapp.PullRequest) { pr.Draft = true }))
	if got := e.offers(); len(got) != 0 {
		t.Fatalf("offers for the draft = %q, want none", got)
	}
	e.deliver(t, open())
	if got := e.offers(); !slices.Equal(got, []string{offerDM}) {
		t.Errorf("offers = %q, want one once ready", got)
	}
}

// The event that sends the offer sends no personal notification, since the
// author was not subscribed when it happened. A later change does, once
// they subscribe.
func TestOfferIsNotRetroactive(t *testing.T) {
	e := newEnv(t)
	e.noSub(t)
	e.deliver(t, approvedPR())
	if got := e.dms(); !slices.Equal(got, []string{offerDM}) {
		t.Errorf("DMs = %q, want only the offer", got)
	}
	if got := e.keys(t, "sent/"); len(got) != 0 {
		t.Errorf("sent records = %q, want none claimed", got)
	}

	e.changeSub(t, func(s *records.Subscription) {
		s.State, s.Settings = records.SubscriptionSubscribed, subscriptions.Defaults()
	})
	e.deliver(t, approvedPR())
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs after subscribing with nothing new, want still 1", got)
	}
	e.deliver(t, open())
	e.deliver(t, approvedPR())
	if got := e.dms(); len(got) != 2 || got[1] != approvedDM {
		t.Errorf("DMs = %q, want the offer and then reviews complete", got)
	}
}

// Check and workflow events never offer: an author with no record is
// skipped.
func TestCheckWithNoRecordSendsNoOffer(t *testing.T) {
	e := newEnv(t)
	e.noSub(t)
	if err := e.db.DeleteLink(ctx, author, 42); err != nil {
		t.Fatal(err)
	}
	e.deliver(t, open())
	if _, _, err := e.db.PutLink(ctx, records.Link{GitHubUserID: 42, GitHubLogin: "octocat", Chat: author, Source: records.SourceSelf, LinkedAt: clock}); err != nil {
		t.Fatal(err)
	}
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	if got := e.dms(); len(got) != 0 {
		t.Errorf("DMs = %q, want none", got)
	}
	if _, found := e.sub(t); found {
		t.Error("a check made a subscription record")
	}
	if _, checkReads := e.gh.counts(); checkReads != 0 {
		t.Errorf("%d reads of the checks, want none", checkReads)
	}
}

func TestStoredNameFollowsARename(t *testing.T) {
	e := newEnv(t)
	e.changeSub(t, func(s *records.Subscription) { s.RepositoryName = "acme/old-name" })
	e.deliver(t, open())
	if s, _ := e.sub(t); s.RepositoryName != "acme/api" || s.State != records.SubscriptionSubscribed {
		t.Errorf("record = %+v, want the new name and the state kept", s)
	}
}

// A check or a workflow run takes the repository's name from its webhook,
// not from the pull request's record, which keeps the name from when the
// pull request last changed. A name saved since is not put back to the old
// one.
func TestStoredNameIsNotTakenFromAnOldRecord(t *testing.T) {
	oldName := func(pr *githubapp.PullRequest) { pr.Repository = "acme/old-name" }
	renamed := func(e *env) {
		e.changeSub(t, func(s *records.Subscription) { s.RepositoryName = "acme/api" })
	}

	e := newEnv(t)
	e.deliver(t, with(oldName))
	renamed(e)
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	if s, _ := e.sub(t); s.RepositoryName != "acme/api" {
		t.Errorf("after a check, name = %q, want acme/api", s.RepositoryName)
	}

	e = newEnv(t)
	e.deliver(t, with(oldName))
	m := mergedPR()
	oldName(&m)
	e.deliver(t, m)
	renamed(e)
	e.run(t, failedRun(time.Minute))
	if s, _ := e.sub(t); s.RepositoryName != "acme/api" {
		t.Errorf("after a workflow run, name = %q, want acme/api", s.RepositoryName)
	}
}

// A conflict when the new name is written is ignored: whatever changed the
// record wins, and the event is handled as usual.
func TestStoredNameConflictIsIgnored(t *testing.T) {
	e := newEnvOver(t, store.NewMemory(), func(s store.Store) store.Store {
		return &declinedUnder{Store: s, key: "subscriptions/T1/U42/100"}
	})
	e.changeSub(t, func(s *records.Subscription) { s.RepositoryName = "acme/old-name" })
	e.deliver(t, approvedPR())
	s, _ := e.sub(t)
	if s.State != records.SubscriptionDeclined || s.RepositoryName != "acme/old-name" {
		t.Errorf("record = %+v, want the change that won", s)
	}
	if got := e.dms(); !slices.Equal(got, []string{approvedDM}) {
		t.Errorf("DMs = %q, want reviews complete, by the record as read", got)
	}
}

// declinedUnder declines the subscription under key just before the next
// versioned write of a new name to it, so that the write conflicts.
type declinedUnder struct {
	store.Store
	key  string
	done bool
}

func (d *declinedUnder) Put(ctx context.Context, rec store.Record) (store.Version, error) {
	if rec.Key == d.key && rec.Version != "" && !d.done && !strings.Contains(string(rec.Value), "old-name") {
		d.done = true
		cur, err := d.Get(ctx, rec.Key)
		if err != nil {
			return "", err
		}
		cur.Version = ""
		cur.Value = []byte(strings.Replace(string(cur.Value), `"state":"subscribed"`, `"state":"declined"`, 1))
		if _, err := d.Store.Put(ctx, cur); err != nil {
			return "", err
		}
	}
	return d.Store.Put(ctx, rec)
}
