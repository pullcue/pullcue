// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// The people and places of the delivery's tests.
const (
	octocat    records.GitHubUserID = 42
	octocatDMs                      = "T1/U42"
	room                            = "C1"
	teamID     records.TeamID       = 9
	web                             = "https://github.com"
)

// rig is a delivery over a fake platform and a store.
type rig struct {
	t     *testing.T
	d     *Delivery
	store store.Store
	db    *records.DB
	fake  *chattest.Fake
	log   *bytes.Buffer

	mu  sync.Mutex
	now time.Time
	// seen is how many of the fake's calls were looked at.
	seen int
}

// newRig returns a rig in which octocat is linked. s may be nil.
func newRig(t *testing.T, s store.Store) *rig {
	t.Helper()
	if s == nil {
		s = store.NewMemory()
	}
	g := &rig{t: t, store: s, db: records.New(s), log: &bytes.Buffer{}, now: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC),
		fake: &chattest.Fake{Names: map[chat.User]string{{Tenant: "T1", ID: "U42"}: "Octo"}}}
	g.d = NewDelivery(DeliveryDeps{
		Name: "desk", Records: g.db, Sender: g.fake, Directory: g.fake, GitHubWeb: web,
		Reactions: Reactions{Approved: []string{"white_check_mark"}, ReReview: []string{"arrows_counterclockwise"}, Merged: []string{"tada", "merged"}, Closed: []string{"x"}},
		Diagnose:  func(context.Context) string { return "it takes no messages" },
		Now:       func() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.now },
		Log:       slog.New(slog.NewTextHandler(g.log, nil)),
	})
	if _, _, err := g.db.PutLink(context.Background(), records.Link{GitHubUserID: octocat, GitHubLogin: "octocat", Chat: chat.User{Tenant: "T1", ID: "U42"}, Source: records.SourceSelf}); err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *rig) pass(d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.now = g.now.Add(d)
}

// posted has the channel show a post, and returns its reference.
func (g *rig) posted() string {
	g.t.Helper()
	ref, err := g.fake.Post(context.Background(), chat.Channel{ID: room}, chat.NewMessage())
	if err != nil {
		g.t.Fatal(err)
	}
	g.seen++
	return string(ref)
}

// done gives the calls that were carried out since it was last asked, each as
// "<op> <where> <text>".
func (g *rig) done() []string {
	calls := g.fake.Calls()
	out := []string{}
	for _, c := range calls[g.seen:] {
		where, text := string(c.Ref), c.Message.PlainText()
		switch {
		case c.Op == chattest.OpDM:
			where = c.User.Tenant + "/" + c.User.ID
		case c.Op == chattest.OpPost:
			where = c.Channel.ID
		case c.Op == chattest.OpReact:
			text = c.Reaction
		case c.AlsoInChannel:
			where += "+channel"
		}
		out = append(out, fmt.Sprintf("%s %s %s", c.Op, where, text))
	}
	g.seen = len(calls)
	return out
}

func (g *rig) want(what string, calls ...string) {
	g.t.Helper()
	if got := g.done(); !slices.Equal(got, calls) {
		g.t.Errorf("%s: made the calls\n%q\nwant\n%q", what, got, calls)
	}
}

// change is a pull request's record that is ready for review, changed by f.
func change(n int, f func(*records.PullRequest)) records.PullRequest {
	pr := records.PullRequest{
		Ref:        records.PRRef{Installation: 7, Repository: 100, Number: n},
		Repository: "acme/api", Title: "Add rate limiting", URL: fmt.Sprintf("https://github.com/acme/api/pull/%d", n), BaseBranch: "main",
		AuthorID: octocat, AuthorLogin: "octocat", State: records.PROpen, HeadSHA: "aaa", Life: "life1",
		Description: "Limits each client.",
	}
	if f != nil {
		f(&pr)
	}
	return pr
}

// roomRule is a rule for the room that names a team.
func roomRule(f func(*records.Rule)) records.Rule {
	r := records.Rule{Number: 3, Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}}, Team: &records.RuleTeam{ID: teamID, Name: "acme/testers"},
		Channel: chat.Channel{ID: room}, OnApproval: records.ModeNone, OnReReview: records.ModeNone, OnMerge: records.ModeNone, OnClose: records.ModeNone}
	if f != nil {
		f(&r)
	}
	return r
}

// allModes gives a rule one mode for every follow-up.
func allModes(m records.Mode) func(*records.Rule) {
	return func(r *records.Rule) { r.OnApproval, r.OnReReview, r.OnMerge, r.OnClose = m, m, m, m }
}

// forPerson is an item for octocat.
func forPerson(pr records.PullRequest, e records.Entry, notes map[string]string) queue.Item {
	e.PR, e.Account = pr.Ref, octocat
	return queue.Item{Entry: e, Level: queue.Tell, PR: pr, Notes: notes}
}

// forRoom is an item for the room, whose post is at ref and shows a state. An
// empty ref is no post.
func forRoom(pr records.PullRequest, e records.Entry, r records.Rule, ref string, shows, state records.PostState) queue.Item {
	e.PR = pr.Ref
	it := queue.Item{Entry: e, Level: queue.Tell, PR: pr, Rule: r, State: state}
	if ref != "" {
		it.Shows, it.Notes = shows, map[string]string{notePost: ref}
	}
	return it
}

func late(it queue.Item) queue.Item { it.Late = true; return it }

func updateOnly(it queue.Item) queue.Item { it.Level = queue.UpdateOnly; return it }

// handle hands the delivery a job, whose items are all late if isLate is true.
func (g *rig) handle(isLate bool, items ...queue.Item) queue.Result {
	g.t.Helper()
	items = slices.Clone(items)
	for i := range items {
		items[i].Late = isLate
	}
	to := room
	if items[0].Entry.Account != 0 {
		to = octocatDMs
	}
	res := g.d.Handle(context.Background(), queue.Job{Destination: to, Late: isLate, Items: items})
	if len(res.Items) != len(items) {
		g.t.Fatalf("%d results for %d items", len(res.Items), len(items))
	}
	if res.Err != nil {
		g.t.Errorf("the delivery failed: %v", res.Err)
	}
	return res
}

// outcomes gives a result's outcomes, one letter for each item: t for told, r for
// refused and - for nothing to tell.
func outcomes(res queue.Result) string {
	var b strings.Builder
	for _, it := range res.Items {
		b.WriteString(map[queue.Outcome]string{queue.Told: "t", queue.Refused: "r", queue.NothingToTell: "-"}[it.Outcome])
	}
	return b.String()
}

// The texts of the messages.
const (
	dmCard       = "\nacme/api\nAdd rate limiting"
	roomPost     = "PR 5  Add rate limiting\nacme/api  ·  for acme/testers\nLimits each client.\noctocat (@Octo)"
	roomPostPing = "PR 5  Add rate limiting\nFor review: @U7\nacme/api  ·  for acme/testers\nLimits each client.\noctocat (@Octo)"
	lateLine     = "\n\nLate notification due to an outage"
	listDM       = "dm T1/U42 PullCue missed a few updates due to an outage. Here is what happened to your pull requests:\n"
	listPost     = "post C1 PullCue missed a few updates due to an outage, the following is a condensed list of updates:\n"
	checksCard   = dmCard + "\nThe following checks failed:"
)

// TestPersonEvents has every event of a person that is told on time.
func TestPersonEvents(t *testing.T) {
	checks := []records.FailedCheck{{Name: "build", Result: "FAILURE", Required: true}, {Name: "lint", Result: "TIMED_OUT"}}
	failed := records.Entry{Event: records.EventChecksFailed, Head: "aaa"}
	tests := []struct {
		name  string
		pr    records.PullRequest
		e     records.Entry
		notes map[string]string
		// sent is the DM, and edited what the DM of the notes says after.
		sent, edited string
		after        map[string]string
	}{
		{name: "reviews complete", pr: change(5, func(pr *records.PullRequest) { pr.Approved, pr.Approvers = true, []string{"alice", "bob"} }),
			e: records.Entry{Event: records.EventReviewsComplete}, sent: "PR 5 is fully approved!" + dmCard + "\nApproved by @alice, @bob"},
		{name: "changes requested", pr: change(5, func(pr *records.PullRequest) {
			pr.Requests = []records.ChangeRequest{{ReviewerID: 11, Login: "alice", Review: "R1", Text: "Not this one."}, {ReviewerID: 12, Login: "bob", Review: "R2", URL: "https://github.com/r2", Text: "Please add a test.\n\nAnd docs."}}
		}), e: records.Entry{Event: records.EventChangesRequested, Reviewer: "12"}, sent: "Changes requested on PR 5" + dmCard + "\n> Please add a test.\n>\n> And docs.\nRequested by @bob  ·  View review"},
		{name: "changes requested by a deleted account", pr: change(5, func(pr *records.PullRequest) {
			pr.Requests = []records.ChangeRequest{{Review: "R2", Text: "Not this one."}, {Review: "R3", URL: "https://github.com/r3", Text: "Please add a test."}}
		}), e: records.Entry{Event: records.EventChangesRequested, Reviewer: "R3"}, sent: "Changes requested on PR 5" + dmCard + "\n> Please add a test.\nView review"},
		{name: "a workflow failed", pr: change(5, func(pr *records.PullRequest) {
			pr.State, pr.Runs = records.PRMerged, []records.FailedRun{{ID: 1, Workflow: "CI"}, {ID: 2, Workflow: "Deploy", Branch: "main", Commit: "0123456789"}}
		}), e: records.Entry{Event: records.EventWorkflowFailed, Run: 2}, sent: "A workflow failed after PR 5 merged" + dmCard + "\nThe Deploy workflow failed on main at 0123456."},
		{name: "checks failed", pr: change(5, nil), e: failed,
			sent: "Required checks failed on PR 5" + checksCard + "\n• build: failed\n• lint: timed out", after: map[string]string{noteChecks: "dm-U42/2", noteHead: "aaa"}},
		{name: "checks failed on a new head commit", pr: change(5, nil), e: failed, notes: map[string]string{noteChecks: "dm-U42/1", noteHead: "older", noteLate: "yes"},
			sent: "Required checks failed on PR 5" + checksCard + "\n• build: failed\n• lint: timed out", after: map[string]string{noteChecks: "dm-U42/2", noteHead: "aaa"}},
		{name: "more checks failed", pr: change(5, nil), e: failed, notes: map[string]string{noteChecks: "dm-U42/1", noteHead: "aaa"},
			edited: "Required checks failed on PR 5" + checksCard + "\n• build: failed\n• lint: timed out", after: map[string]string{noteChecks: "dm-U42/1", noteHead: "aaa"}},
		{name: "more checks failed after a late DM", pr: change(5, nil), e: failed, notes: map[string]string{noteChecks: "dm-U42/1", noteHead: "aaa", noteLate: "yes"},
			edited: "Required checks failed on PR 5" + checksCard + "\n• build: failed\n• lint: timed out" + lateLine, after: map[string]string{noteChecks: "dm-U42/1", noteHead: "aaa", noteLate: "yes"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := newRig(t, nil)
			if _, err := g.fake.DM(context.Background(), chat.User{Tenant: "T1", ID: "U42"}, chat.NewMessage()); err != nil {
				t.Fatal(err)
			}
			g.done()
			it := forPerson(tt.pr, tt.e, tt.notes)
			if tt.e.Event == records.EventChecksFailed {
				it.Checks = checks
			}
			res := g.handle(false, it)
			if tt.sent != "" {
				g.want("a DM", "dm T1/U42 "+tt.sent)
			} else {
				g.want("an edit", "edit dm-U42/1 "+tt.edited)
			}
			if outcomes(res) != "t" || res.Again || !res.Reached || res.Sent != (tt.sent != "") {
				t.Errorf("the result is %+v", res)
			}
			if !maps.Equal(res.Items[0].Notes, tt.after) || res.Items[0].State != "" {
				t.Errorf("noted %v, state %q", res.Items[0].Notes, res.Items[0].State)
			}
		})
	}
}

// An entry that the record no longer has what it takes to tell is refused, and
// nothing is sent.
func TestPersonCannotBeBuilt(t *testing.T) {
	g := newRig(t, nil)
	for _, e := range []records.Entry{
		{Event: records.EventWorkflowFailed, Run: 9},
		{Event: records.EventChangesRequested, Reviewer: "nobody"},
		{Event: "something_new"},
	} {
		res := g.handle(false, forPerson(change(5, nil), e, nil))
		if outcomes(res) != "r" || res.Items[0].Why == "" || res.Again || res.Reached || res.Sent {
			t.Errorf("%s: %+v", e.Event, res)
		}
	}
	it := forPerson(change(5, nil), records.Entry{Event: records.EventReviewsComplete}, nil)
	if res := g.d.Handle(context.Background(), queue.Job{Destination: "nobody", Items: []queue.Item{it}}); outcomes(res) != "r" {
		t.Errorf("a destination that is no user: %+v", res)
	}
	g.want("nothing can be built")
}

func TestOffer(t *testing.T) {
	ctx := context.Background()
	offer := forPerson(change(5, nil), records.Entry{Event: records.EventOffer}, nil)
	offered := records.PersonRepo{Person: octocat, Repository: 100, RepositoryName: "acme/api", State: records.RepoOffered}
	text := "dm T1/U42 Subscribe to repository acme/api?\nYou recently created a PR in acme/api. Would you like to receive notifications when your PRs in this repository need attention?"

	t.Run("sent", func(t *testing.T) {
		g := newRig(t, nil)
		if _, err := g.db.CreatePersonRepo(ctx, offered); err != nil {
			t.Fatal(err)
		}
		if res := g.handle(false, offer); outcomes(res) != "t" || !res.Sent {
			t.Errorf("the result is %+v", res)
		}
		if b := g.fake.CallsOf(chattest.OpDM)[0].Message.Buttons; len(b) != 2 {
			t.Errorf("the buttons are %+v", b)
		}
		g.want("the offer", text)
		if r, _, _ := g.db.PersonRepo(ctx, octocat, 100); r.Offer != "dm-U42/1" {
			t.Errorf("recorded %+v", r)
		}
	})

	t.Run("the job's time ends with the message", func(t *testing.T) {
		g := newRig(t, nil)
		if _, err := g.db.CreatePersonRepo(ctx, offered); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(ctx)
		g.d.Records = records.New(strict{g.store})
		g.d.Sender = answeredAtOnce{g.fake, cancel}
		if res := g.d.Handle(ctx, queue.Job{Destination: octocatDMs, Items: []queue.Item{offer}}); outcomes(res) != "t" || res.Again || res.Err != nil {
			t.Errorf("the result is %+v", res)
		}
		if r, _, _ := g.db.PersonRepo(context.Background(), octocat, 100); r.Offer != "dm-U42/1" {
			t.Errorf("recorded %+v", r)
		}
	})

	t.Run("answered before it is noted", func(t *testing.T) {
		g := newRig(t, nil)
		r, err := g.db.CreatePersonRepo(ctx, offered)
		if err != nil {
			t.Fatal(err)
		}
		g.d.Sender = answeredAtOnce{g.fake, func() {
			r.State = records.RepoOn
			if _, err := g.db.PutPersonRepo(ctx, r); err != nil {
				t.Error(err)
			}
		}}
		if res := g.handle(false, offer); outcomes(res) != "t" {
			t.Errorf("the result is %+v", res)
		}
		if r, _, _ := g.db.PersonRepo(ctx, octocat, 100); r.State != records.RepoOn || r.Offer != "" {
			t.Errorf("recorded %+v", r)
		}
	})

	t.Run("the record changes while it is noted", func(t *testing.T) {
		s := &stubborn{Store: store.NewMemory()}
		g := newRig(t, s)
		if _, err := g.db.CreatePersonRepo(ctx, offered); err != nil {
			t.Fatal(err)
		}
		s.conflicts = 2
		g.handle(false, offer)
		if r, _, _ := g.db.PersonRepo(ctx, octocat, 100); r.Offer != "dm-U42/1" {
			t.Errorf("recorded %+v", r)
		}
	})

	// The message has gone, so the entry is told, or it would be sent again.
	t.Run("the store fails", func(t *testing.T) {
		s := &stubborn{Store: store.NewMemory()}
		g := newRig(t, s)
		s.fails = "people_repos/"
		if res := g.handle(false, offer); outcomes(res) != "t" || res.Again || !strings.Contains(g.log.String(), "could not record an offer's message") {
			t.Errorf("the result is %+v, and the log %s", res, g.log)
		}
	})
}

// answeredAtOnce has the person answer a DM before the call that sent it returns.
type answeredAtOnce struct {
	chat.Sender
	answer func()
}

func (s answeredAtOnce) DM(ctx context.Context, to chat.User, m chat.Message) (chat.MessageRef, error) {
	defer s.answer()
	return s.Sender.DM(ctx, to, m)
}

// strict is a store that does nothing once the time is up, as one over a network
// does.
type strict struct{ store.Store }

func (s strict) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return s.Store.Put(ctx, r)
}

func (s strict) Get(ctx context.Context, key string) (store.Record, error) {
	if err := ctx.Err(); err != nil {
		return store.Record{}, err
	}
	return s.Store.Get(ctx, key)
}

// stubborn is a store that reports conflicts, or fails to read the records under
// a prefix.
type stubborn struct {
	store.Store
	conflicts int
	fails     string
}

func (s *stubborn) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if s.conflicts > 0 {
		s.conflicts--
		return "", store.ErrConflict
	}
	return s.Store.Put(ctx, r)
}

func (s *stubborn) Get(ctx context.Context, key string) (store.Record, error) {
	if s.fails != "" && strings.HasPrefix(key, s.fails) {
		return store.Record{}, errors.New("the disk is gone")
	}
	return s.Store.Get(ctx, key)
}

// TestFirstPost has the post of a pull request in a channel: whom it mentions and
// what is noted.
func TestFirstPost(t *testing.T) {
	user := func(r *records.Rule) { r.Ping.User = chat.User{Tenant: "T1", ID: "U7"} }
	group := func(r *records.Rule) { r.Ping.Group = chat.Group{ID: "S7"} }
	tests := []struct {
		name     string
		rule     func(*records.Rule)
		state    records.PostState
		text     string
		mentions string
	}{
		{"with nobody to ping", nil, records.PostOpen, roomPost, ""},
		{"with a ping", user, records.PostOpen, roomPostPing, "user/T1/U7"},
		{"with a ping of a group", group, records.PostOpen, strings.Replace(roomPostPing, "@U7", "@S7", 1), "group/S7"},
		{"approved already", user, records.PostApproved, roomPost, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := newRig(t, nil)
			pr := change(5, func(pr *records.PullRequest) { pr.Approved = tt.state == records.PostApproved })
			res := g.handle(false, forRoom(pr, records.Entry{Event: records.EventNeedsReview, Key: records.PostKey}, roomRule(tt.rule), "", "", tt.state))
			g.want("the post", "post C1 "+tt.text)
			want := map[string]string{notePost: "C1/1"}
			if tt.mentions != "" {
				want[noteMentions] = tt.mentions
			}
			if outcomes(res) != "t" || !res.Sent || !maps.Equal(res.Items[0].Notes, want) || res.Items[0].State != tt.state {
				t.Errorf("the result is %+v", res)
			}
			icon := map[records.PostState]chat.Icon{records.PostOpen: chat.IconReviewRequested, records.PostApproved: chat.IconApproved}[tt.state]
			if m, _ := g.fake.Message("C1/1"); m.Card.Icon != icon {
				t.Errorf("the icon is %q", m.Card.Icon)
			}
		})
	}

	// The record holds only the start of a long description.
	g := newRig(t, nil)
	pr := change(5, func(pr *records.PullRequest) { pr.DescriptionCut, pr.AuthorID = true, 0 })
	for _, card := range []records.CardStyle{records.CardLarge, records.CardMedium} {
		g.handle(false, forRoom(pr, records.Entry{Event: records.EventNeedsReview}, roomRule(func(r *records.Rule) { r.Card = card }), "", "", records.PostOpen))
		g.want("a cut description", "post C1 PR 5  Add rate limiting\nacme/api  ·  for acme/testers\nLimits each client.…  Read more\noctocat")
	}
}

// TestFollowUps has every follow-up under every mode, on a post that shows
// another state.
func TestFollowUps(t *testing.T) {
	at := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	approval := func(s records.ApprovalState, logins ...string) func(*records.PullRequest) {
		return func(pr *records.PullRequest) {
			var approvers []records.Approver
			for i, login := range logins {
				approvers = append(approvers, records.Approver{ID: records.GitHubUserID(11 + i), Login: login})
			}
			pr.Approvals = []records.Approval{{Team: teamID, State: s, Seq: 2, Approvers: approvers}}
		}
	}
	events := []struct {
		name  string
		pr    records.PullRequest
		e     records.Entry
		shows records.PostState
		state records.PostState
		// text is a reply's, and emoji the reactions.
		text  string
		emoji []string
	}{
		{"approved by the team", change(5, approval(records.ApprovalGiven, "alice", "bob")), records.Entry{Event: records.EventApproved, Key: records.ApprovedKey(teamID, 2)},
			records.PostOpen, records.PostApproved, "Approved by @alice, @bob for acme/testers", []string{"white_check_mark"}},
		{"approved by the team, with nobody to name", change(5, approval(records.ApprovalGiven)), records.Entry{Event: records.EventApproved, Key: records.ApprovedKey(teamID, 2)},
			records.PostOpen, records.PostApproved, "Approved for acme/testers", []string{"white_check_mark"}},
		{"approved as a whole", change(5, func(pr *records.PullRequest) {
			pr.Approved, pr.ApprovalSeq, pr.Approvers = true, 1, []string{"carol"}
		}),
			records.Entry{Event: records.EventApproved, Key: records.ApprovedKey(0, 1)}, records.PostUnknown, records.PostApproved, "Approved by @carol", []string{"white_check_mark"}},
		{"another review is required", change(5, approval(records.ApprovalNeededAgain)), records.Entry{Event: records.EventReviewAgain, Key: records.ReviewAgainKey(teamID, 2)},
			records.PostApproved, records.PostOpen, "@U7 another review is required from acme/testers", []string{"arrows_counterclockwise"}},
		{"merged", change(5, func(pr *records.PullRequest) { pr.State = records.PRMerged }), records.Entry{Event: records.EventMerged, Key: records.MergedKey},
			records.PostApproved, records.PostMerged, "Merged into main", []string{"tada", "merged"}},
		{"closed", change(5, func(pr *records.PullRequest) { pr.State, pr.ClosedAt = records.PRClosed, at }), records.Entry{Event: records.EventClosed, Key: records.ClosedKey(at)},
			records.PostOpen, records.PostClosed, "Closed without merging", []string{"x"}},
	}
	for _, ev := range events {
		for _, mode := range []records.Mode{records.ModeNone, records.ModeEmoji, records.ModeThread, records.ModeThreadChannel, records.ModeMessage} {
			t.Run(ev.name+", "+string(mode), func(t *testing.T) {
				g := newRig(t, nil)
				ref := g.posted()
				r := roomRule(allModes(mode))
				r.Ping.User = chat.User{Tenant: "T1", ID: "U7"}
				it := forRoom(ev.pr, ev.e, r, ref, ev.shows, ev.state)
				it.Notes[noteMentions] = "user/T1/U8"
				res := g.handle(false, it)
				// The post goes on mentioning whom it did.
				calls := []string{"edit " + ref + " " + strings.Replace(roomPostPing, "@U7", "@U8", 1)}
				switch mode {
				case records.ModeNone:
				case records.ModeEmoji:
					for _, name := range ev.emoji {
						calls = append(calls, "react "+ref+" "+name)
					}
				case records.ModeThread:
					calls = append(calls, "reply "+ref+" "+ev.text)
				case records.ModeThreadChannel:
					calls = append(calls, "reply "+ref+"+channel "+ev.text)
				case records.ModeMessage:
					calls = append(calls, "post C1 "+ev.text+"  ·  acme/api #5  Add rate limiting")
				}
				g.want("the follow-up", calls...)
				words := mode != records.ModeNone && mode != records.ModeEmoji
				if outcomes(res) != "t" || res.Again || !res.Reached || res.Sent != words || res.Items[0].State != ev.state || !maps.Equal(res.Items[0].Notes, it.Notes) {
					t.Errorf("the result is %+v", res)
				}

				// A post that shows the state is not edited.
				it.Shows = ev.state
				g.handle(false, it)
				g.want("the same with the state shown", calls[1:]...)

				// An entry that has been told or is not so any more only edits.
				it.Shows = ev.shows
				if res = g.handle(false, updateOnly(it)); outcomes(res) != "-" || res.Sent || res.Items[0].State != ev.state {
					t.Errorf("the result of an update is %+v", res)
				}
				g.want("an update", calls[0])

				// There is nothing to follow up without a post.
				it.Notes, it.Shows = nil, ""
				if res = g.handle(false, it); outcomes(res) != "-" || res.Reached || res.Items[0].State != "" {
					t.Errorf("the result with no post is %+v", res)
				}
				g.want("no post")
			})
		}
	}
}

// A job that is not late can bring several posts up to date before the one entry
// that it tells. Each post is edited once.
func TestUpdatesBeforeTheMessage(t *testing.T) {
	g := newRig(t, nil)
	first, second := g.posted(), g.posted()
	merged := func(pr *records.PullRequest) { pr.State = records.PRMerged }
	changed := func(n int, ref string) queue.Item {
		return updateOnly(forRoom(change(n, merged), records.Entry{Event: records.EventChanged}, roomRule(nil), ref, records.PostOpen, records.PostMerged))
	}
	tell := forRoom(change(5, merged), records.Entry{Event: records.EventMerged, Key: records.MergedKey}, roomRule(allModes(records.ModeThread)), first, records.PostOpen, records.PostMerged)
	res := g.handle(false, changed(5, first), changed(6, second), tell)
	g.want("the job", "edit "+first+" "+roomPost, "edit "+second+" "+strings.Replace(roomPost, "PR 5", "PR 6", 1), "reply "+first+" Merged into main")
	if outcomes(res) != "--t" || res.Items[0].State != records.PostMerged || res.Items[1].State != records.PostMerged {
		t.Errorf("the result is %+v", res)
	}
}

// TestAnswers has every kind of answer to each kind of call, and what becomes of
// the entry, the post's state and the job.
func TestAnswers(t *testing.T) {
	gone := chat.Permanent(errors.New("message_not_found"))
	fault := chat.Unclear(errors.New("internal_error"))
	limit := chat.RateLimited(errors.New("ratelimited"), 30*time.Second)
	bare := chat.RateLimited(errors.New("ratelimited"), 0)
	scope := chat.NoAccess(errors.New("missing_scope: the Slack App needs the bot scope reactions:write"))
	out := chattest.ErrRetryable
	const shown, now, unknown = records.PostOpen, records.PostMerged, records.PostUnknown
	tests := []struct {
		name string
		mode records.Mode
		op   chattest.Op
		err  error
		// what is expected
		outcome string
		again   bool
		wait    time.Duration
		state   records.PostState
		// calls are the operations carried out.
		calls string
	}{
		{"an edit refused, before a reply", records.ModeThread, chattest.OpEdit, gone, "t", false, 0, shown, "reply"},
		{"an edit unclear, before a reply", records.ModeThread, chattest.OpEdit, fault, "t", false, 0, unknown, "reply"},
		{"an edit refused, before a reaction", records.ModeEmoji, chattest.OpEdit, gone, "t", false, 0, shown, "react react"},
		{"an edit refused alone", records.ModeNone, chattest.OpEdit, gone, "r", false, 0, shown, ""},
		{"an edit unclear alone", records.ModeNone, chattest.OpEdit, fault, "r", false, 0, unknown, ""},
		{"too many edits", records.ModeThread, chattest.OpEdit, limit, "-", true, 30 * time.Second, shown, ""},
		{"an edit that fails", records.ModeThread, chattest.OpEdit, out, "-", true, 0, unknown, ""},
		{"an edit that lacks an access", records.ModeThread, chattest.OpEdit, scope, "-", true, 0, unknown, ""},

		{"a reaction refused", records.ModeEmoji, chattest.OpReact, gone, "r", false, 0, now, "edit"},
		{"a reaction unclear", records.ModeEmoji, chattest.OpReact, fault, "r", false, 0, now, "edit"},
		{"a reaction without its scope", records.ModeEmoji, chattest.OpReact, scope, "r", false, 0, now, "edit"},
		{"too many reactions", records.ModeEmoji, chattest.OpReact, limit, "-", true, 30 * time.Second, now, "edit"},
		{"a reaction that fails", records.ModeEmoji, chattest.OpReact, out, "-", true, 0, now, "edit"},

		{"a reply refused", records.ModeThread, chattest.OpReply, gone, "r", false, 0, now, "edit"},
		{"a reply unclear", records.ModeThread, chattest.OpReply, fault, "r", false, 0, now, "edit"},
		{"too many messages", records.ModeThread, chattest.OpReply, limit, "-", true, 30 * time.Second, now, "edit"},
		{"too many messages, with no wait", records.ModeThread, chattest.OpReply, bare, "-", true, 0, now, "edit"},
		{"a reply that fails", records.ModeThread, chattest.OpReply, out, "-", true, 0, now, "edit"},
		{"a reply that lacks an access", records.ModeThread, chattest.OpReply, scope, "-", true, 0, now, "edit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := newRig(t, nil)
			ref := g.posted()
			g.fake.FailOp(tt.op, tt.err)
			it := forRoom(change(5, func(pr *records.PullRequest) { pr.State = records.PRMerged }), records.Entry{Event: records.EventMerged, Key: records.MergedKey},
				roomRule(allModes(tt.mode)), ref, shown, now)
			res := g.handle(false, it)
			var ops []string
			for _, c := range g.done() {
				op, _, _ := strings.Cut(c, " ")
				ops = append(ops, op)
			}
			if got := strings.Join(ops, " "); got != tt.calls {
				t.Errorf("made the calls %q, want %q", got, tt.calls)
			}
			if tt.again {
				// What an item came to means nothing yet.
				tt.outcome = outcomes(res)
			}
			if outcomes(res) != tt.outcome || res.Again != tt.again || res.Wait != tt.wait || res.Items[0].State != tt.state || res.Items[0].Notes[notePost] != ref {
				t.Errorf("the result is %+v", res)
			}
			if res.Reached != (tt.calls != "") || res.Sent != (tt.calls == "reply") {
				t.Errorf("reached %v, sent %v", res.Reached, res.Sent)
			}
			if tt.again && res.Why != tt.err.Error() || tt.outcome == "r" && !strings.Contains(res.Items[0].Why, tt.err.Error()) {
				t.Errorf("the reason is %q, and of the item %q", res.Why, res.Items[0].Why)
			}
			if alone := tt.op == chattest.OpEdit && tt.outcome == "r"; res.Items[0].EditOnly != alone {
				t.Errorf("only an edit was refused: %v, want %v", res.Items[0].EditOnly, alone)
			}
			if refusedEdit := tt.op == chattest.OpEdit && tt.outcome == "t"; strings.Contains(g.log.String(), "outcome=edit_refused") != refusedEdit {
				t.Errorf("the log is %s", g.log)
			}
		})
	}
}

// An update whose edit is refused counts as refused, or a service that refuses
// everything would look as if it worked.
func TestAnUpdateIsRefused(t *testing.T) {
	g := newRig(t, nil)
	ref := g.posted()
	g.fake.FailOp(chattest.OpEdit, chattest.ErrPermanent)
	it := updateOnly(forRoom(change(5, nil), records.Entry{Event: records.EventChanged}, roomRule(nil), ref, records.PostUnknown, records.PostOpen))
	if res := g.handle(false, it); outcomes(res) != "r" || res.Items[0].Why == "" || res.Items[0].State != records.PostUnknown || res.Reached {
		t.Errorf("the result is %+v", res)
	}
}

// A reaction that is refused does not keep the others from the post.
func TestOneReactionIsRefused(t *testing.T) {
	g := newRig(t, nil)
	ref := g.posted()
	g.d.Sender = pickyReactions{g.fake, "tada"}
	merged := change(5, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	res := g.handle(false, forRoom(merged, records.Entry{Event: records.EventMerged}, roomRule(allModes(records.ModeEmoji)), ref, records.PostMerged, records.PostMerged))
	g.want("the reactions", "react "+ref+" merged")
	if outcomes(res) != "t" || !strings.Contains(g.log.String(), "the reaction tada: invalid_name") {
		t.Errorf("the result is %+v, and the log %s", res, g.log)
	}
	g.d.Reactions.Merged = nil
	if res := g.handle(false, forRoom(merged, records.Entry{Event: records.EventMerged}, roomRule(allModes(records.ModeEmoji)), ref, records.PostMerged, records.PostMerged)); outcomes(res) != "t" {
		t.Errorf("with no reactions configured: %+v", res)
	}
}

// The next try of a job makes only the calls that had no answer, and comes to what
// one try would have. What was noted for another job does not count.
func TestNextTry(t *testing.T) {
	g := newRig(t, nil)
	ref := g.posted()
	g.d.Reactions.Merged = []string{"tada", "merged", "ship"}
	merged := change(5, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	it := forRoom(merged, records.Entry{Event: records.EventMerged, Key: records.MergedKey}, roomRule(allModes(records.ModeEmoji)), ref, records.PostOpen, records.PostMerged)
	g.d.Sender = &nthReaction{Sender: pickyReactions{g.fake, "tada"}, fail: 3, err: errors.New("HTTP 503")}
	g.fake.FailOp(chattest.OpEdit, chattest.ErrPermanent)

	res := g.handle(false, it)
	g.want("the first try", "react "+ref+" merged")
	if !res.Again || !res.Reached || res.Items[0].Notes[noteTry] == "" || res.Items[0].Notes[notePost] != ref {
		t.Fatalf("the result is %+v", res)
	}
	again := it
	again.Notes = res.Items[0].Notes
	res = g.handle(false, again)
	g.want("the next", "react "+ref+" ship")
	if outcomes(res) != "t" || !maps.Equal(res.Items[0].Notes, it.Notes) || res.Items[0].State != records.PostOpen || g.fake.Tries(chattest.OpEdit) != 1 {
		t.Errorf("the result is %+v after %d edits", res, g.fake.Tries(chattest.OpEdit))
	}
	if log := g.log.String(); !strings.Contains(log, "the reaction tada: invalid_name") || !strings.Contains(log, "outcome=edit_refused") {
		t.Errorf("the log is %s", log)
	}

	// Another entry about the pull request makes every call.
	again.Entry.N = 1
	g.handle(false, again)
	g.want("another entry", "react "+ref+" merged", "react "+ref+" ship")
	if g.fake.Tries(chattest.OpEdit) != 2 {
		t.Error("the post was not edited for another entry")
	}
}

// A pull request changes between the tries of a job, and changes back. What an
// edit came to says nothing once another has been tried.
func TestChangesBetweenTries(t *testing.T) {
	down := errors.New("HTTP 503")
	try := func(g *rig, late, again bool, items ...queue.Item) queue.Result {
		t.Helper()
		res := g.handle(late, items...)
		if res.Again != again {
			t.Fatalf("the result is %+v", res)
		}
		return res
	}

	t.Run("a post", func(t *testing.T) {
		g := newRig(t, nil)
		ref := g.posted()
		it := forRoom(change(5, nil), records.Entry{Event: records.EventMerged, Key: records.MergedKey}, roomRule(allModes(records.ModeEmoji)), ref, records.PostOpen, records.PostMerged)
		g.fake.FailOp(chattest.OpReact, down)
		g.fake.FailOp(chattest.OpEdit, chattest.ErrPermanent)
		edits := func(what string, state records.PostState, again bool, want int) {
			t.Helper()
			it.State = state
			res := try(g, false, again, it)
			it.Notes, it.Shows = res.Items[0].Notes, res.Items[0].State
			if n := g.fake.Tries(chattest.OpEdit); n != want {
				t.Errorf("%s: %d edits, want %d", what, n, want)
			}
		}
		edits("refused", records.PostMerged, true, 1)
		edits("the same", records.PostMerged, true, 1)
		g.fake.FailOp(chattest.OpEdit, nil)
		edits("another state", records.PostClosed, true, 2)
		g.fake.FailOp(chattest.OpReact, nil)
		edits("the first state again", records.PostMerged, false, 3)
		if it.Shows != records.PostMerged || strings.Contains(g.log.String(), "outcome=edit_refused") {
			t.Errorf("the post shows %s, and the log is %s", it.Shows, g.log)
		}
	})

	// checks is an item whose DM is there, and beside is told in the job's message.
	checks := func(name string) queue.Item {
		it := forPerson(change(5, nil), records.Entry{Event: records.EventChecksFailed, Head: "aaa"}, map[string]string{noteChecks: "C1/1", noteHead: "aaa"})
		it.Checks = []records.FailedCheck{{Name: name, Result: "FAILURE"}}
		return it
	}
	beside := forPerson(change(6, nil), records.Entry{Event: records.EventReviewsComplete}, nil)

	t.Run("a DM whose next edit is lost", func(t *testing.T) {
		g := newRig(t, nil)
		g.posted()
		g.fake.FailOp(chattest.OpDM, down)
		first, second := checks("build"), checks("lint")
		second.Notes = try(g, true, true, first, beside).Items[0].Notes
		g.fake.LoseOp(chattest.OpEdit, down)
		first.Notes = try(g, true, true, second, beside).Items[0].Notes
		g.fake.LoseOp(chattest.OpEdit, nil)
		g.fake.FailOp(chattest.OpDM, nil)
		res := try(g, true, false, first, beside)
		if m, _ := g.fake.Message("C1/1"); outcomes(res) != "tt" || !strings.Contains(m.PlainText(), "build") {
			t.Errorf("the result is %+v, and the DM says %q", res, m.PlainText())
		}
	})

	t.Run("a DM whose first edit was refused", func(t *testing.T) {
		g := newRig(t, nil)
		g.posted()
		g.fake.FailOp(chattest.OpDM, down)
		g.fake.FailOp(chattest.OpEdit, chattest.ErrPermanent)
		first, second := checks("build"), checks("lint")
		second.Notes = try(g, true, true, first, beside).Items[0].Notes
		g.fake.FailOp(chattest.OpDM, nil)
		g.fake.FailOp(chattest.OpEdit, nil)
		if res := try(g, true, false, second, beside); outcomes(res) != "tt" {
			t.Errorf("the result is %+v", res)
		}
	})
}

// nthReaction gives an error for one reaction, by its number from 1.
type nthReaction struct {
	chat.Sender
	n, fail int
	err     error
}

func (s *nthReaction) React(ctx context.Context, ref chat.MessageRef, name string) error {
	if s.n++; s.n == s.fail {
		return s.err
	}
	return s.Sender.React(ctx, ref, name)
}

// Several entries about one pull request call for one edit of its post, or of its
// DM, also if that is refused.
func TestOneEditForAPullRequest(t *testing.T) {
	merged := change(5, func(pr *records.PullRequest) { pr.State = records.PRMerged })
	for _, err := range []error{nil, chattest.ErrPermanent, chat.Unclear(errors.New("internal_error"))} {
		g := newRig(t, nil)
		ref := g.posted()
		g.fake.FailOp(chattest.OpEdit, err)
		post := updateOnly(forRoom(merged, records.Entry{Event: records.EventChanged}, roomRule(nil), ref, records.PostOpen, records.PostMerged))
		dm := forPerson(change(5, nil), records.Entry{Event: records.EventChecksFailed, Head: "aaa"}, map[string]string{noteChecks: ref, noteHead: "aaa"})
		dm.Checks = []records.FailedCheck{{Name: "build", Result: "FAILURE"}}
		want := "rr"
		if err == nil {
			want = "tt"
		}
		if res := g.handle(true, dm, dm); g.fake.Tries(chattest.OpEdit) != 1 || outcomes(res) != want {
			t.Errorf("after %v: %d edits of the DM, and the result %+v", err, g.fake.Tries(chattest.OpEdit), res)
		}
		if res := g.handle(false, post, post); g.fake.Tries(chattest.OpEdit) != 2 || outcomes(res) != strings.ReplaceAll(want, "t", "-") {
			t.Errorf("after %v: %d edits of the post, and the result %+v", err, g.fake.Tries(chattest.OpEdit)-1, res)
		}
	}
}

type pickyReactions struct {
	chat.Sender
	not string
}

func (p pickyReactions) React(ctx context.Context, ref chat.MessageRef, name string) error {
	if name == p.not {
		return chat.Permanent(errors.New("invalid_name"))
	}
	return p.Sender.React(ctx, ref, name)
}

// A wait that the platform asks for keeps this copy from calling the same method
// for any destination, and no other method.
func TestHeldMethod(t *testing.T) {
	g := newRig(t, nil)
	ref := g.posted()
	dm := forPerson(change(5, nil), records.Entry{Event: records.EventReviewsComplete}, nil)
	post := forRoom(change(6, nil), records.Entry{Event: records.EventNeedsReview}, roomRule(nil), "", "", records.PostOpen)
	merged := func(m records.Mode) queue.Item {
		return forRoom(change(5, func(pr *records.PullRequest) { pr.State = records.PRMerged }), records.Entry{Event: records.EventMerged}, roomRule(allModes(m)), ref, records.PostOpen, records.PostMerged)
	}
	g.fake.FailOp(chattest.OpDM, chat.RateLimited(errors.New("ratelimited"), time.Minute))
	if res := g.handle(false, dm); !res.Again || res.Wait != time.Minute {
		t.Errorf("the result is %+v", res)
	}
	g.fake.FailOp(chattest.OpDM, nil)
	g.pass(20 * time.Second)
	for name, it := range map[string]queue.Item{"a DM": dm, "a post": post, "a reply": merged(records.ModeThread)} {
		if res := g.handle(false, it); !res.Again || res.Wait != 40*time.Second || res.Why == "" || res.Sent {
			t.Errorf("%s: the result is %+v", name, res)
		}
	}
	if n := g.fake.Tries(chattest.OpDM) + g.fake.Tries(chattest.OpReply) + g.fake.Tries(chattest.OpPost); n != 2 {
		t.Errorf("%d new messages were tried, want the first DM and the post of the test's own", n)
	}
	g.done()
	if res := g.handle(false, merged(records.ModeEmoji)); outcomes(res) != "t" || res.Again {
		t.Errorf("an edit and reactions: %+v", res)
	}
	g.pass(40 * time.Second)
	if res := g.handle(false, dm); outcomes(res) != "t" {
		t.Errorf("once the wait is over: %+v", res)
	}
}

// A shorter wait, from a call that was made at the same time, does not end a longer
// one early.
func TestShorterWait(t *testing.T) {
	g := newRig(t, nil)
	g.d.hold(callEdit, time.Minute)
	g.d.hold(callEdit, time.Second)
	if wait := g.d.heldFor(callEdit); wait != time.Minute {
		t.Errorf("held for %v", wait)
	}
}

// TestLatePerson has the runs of a person. One DM goes, whatever waited.
func TestLatePerson(t *testing.T) {
	complete := func(n int) queue.Item {
		return forPerson(change(n, func(pr *records.PullRequest) { pr.Approved = true }), records.Entry{Event: records.EventReviewsComplete}, nil)
	}
	checks := func(n int, notes map[string]string) queue.Item {
		it := forPerson(change(n, nil), records.Entry{Event: records.EventChecksFailed, Head: "aaa"}, notes)
		it.Checks = []records.FailedCheck{{Name: "build", Result: "FAILURE"}}
		return it
	}
	requested := func(n int, reviewer string) queue.Item {
		return forPerson(change(n, func(pr *records.PullRequest) {
			pr.Requests = []records.ChangeRequest{{ReviewerID: 11, Login: "alice", URL: "https://github.com/r1"}, {ReviewerID: 12, Login: "bob"}, {Review: "R3"}}
		}), records.Entry{Event: records.EventChangesRequested, Reviewer: reviewer}, nil)
	}
	deploy := forPerson(change(7, func(pr *records.PullRequest) {
		pr.Repository, pr.Ref.Repository = "acme/web", 101
		pr.State, pr.Runs = records.PRMerged, []records.FailedRun{{ID: 2, Workflow: "Deploy", URL: "https://github.com/run/2"}}
	}), records.Entry{Event: records.EventWorkflowFailed, Run: 2}, nil)
	rerun := func(id int64) queue.Item {
		return forPerson(change(7, func(pr *records.PullRequest) {
			pr.State = records.PRMerged
			pr.Runs = []records.FailedRun{{ID: 1, Workflow: "Deploy", URL: "https://github.com/run/1"}, {ID: 2, Workflow: "Deploy", URL: "https://github.com/run/2"}}
		}), records.Entry{Event: records.EventWorkflowFailed, Run: id}, nil)
	}
	unbuilt := forPerson(change(5, nil), records.Entry{Event: records.EventWorkflowFailed}, nil)
	dmNote := map[string]string{noteChecks: "dm-U42/1", noteHead: "aaa"}
	approved := func(n int) string { return fmt.Sprintf("dm T1/U42 PR %d is fully approved!%s", n, dmCard) }
	edited := "edit dm-U42/1 Checks failed on PR 5" + checksCard + "\n• build: failed"
	tests := []struct {
		name  string
		items []queue.Item
		calls []string
		want  string
	}{
		{"one entry", []queue.Item{complete(5)}, []string{approved(5) + lateLine}, "t"},
		{"several entries", []queue.Item{complete(6), requested(5, "11"), checks(7, nil), requested(5, "R3"), checks(5, nil)},
			[]string{listDM + "\n• PR 6 Add rate limiting: approved\n• PR 5 Add rate limiting: changes requested by @alice, changes requested, checks failed\n• PR 7 Add rate limiting: checks failed"}, "ttttt"},
		{"several repositories", []queue.Item{complete(6), deploy},
			[]string{listDM + "\n• acme/api PR 6 Add rate limiting: approved\n• acme/web PR 7 Add rate limiting: the Deploy workflow failed after merge"}, "tt"},
		{"two runs of a workflow", []queue.Item{rerun(1), rerun(2)},
			[]string{listDM + "\n• PR 7 Add rate limiting: the Deploy workflow failed after merge"}, "tt"},
		{"an edit goes beside the DM, and first", []queue.Item{complete(6), checks(5, dmNote)}, []string{edited, approved(6) + lateLine}, "tt"},
		{"an edit alone", []queue.Item{checks(5, dmNote)}, []string{edited}, "t"},
		{"checks with no DM yet", []queue.Item{checks(5, nil)}, []string{"dm T1/U42 Checks failed on PR 5" + checksCard + "\n• build: failed" + lateLine}, "t"},
		{"one with no message to build is passed over", []queue.Item{unbuilt, complete(6)}, []string{approved(6) + lateLine}, "rt"},
		{"none with a message to build", []queue.Item{unbuilt, unbuilt}, nil, "rr"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := newRig(t, nil)
			if _, err := g.fake.DM(context.Background(), chat.User{Tenant: "T1", ID: "U42"}, chat.NewMessage()); err != nil {
				t.Fatal(err)
			}
			g.done()
			res := g.handle(true, tt.items...)
			g.want("the run", tt.calls...)
			if outcomes(res) != tt.want || res.Again {
				t.Errorf("the result is %+v", res)
			}
		})
	}

	// The DM says that it is late, and the notes that it does.
	g := newRig(t, nil)
	if res := g.handle(true, checks(5, nil)); res.Items[0].Notes[noteLate] == "" {
		t.Errorf("noted %v", res.Items[0].Notes)
	}
	// A list is no DM that another failed check could be added to.
	older := map[string]string{noteChecks: "dm-U42/1", noteHead: "older"}
	if res := g.handle(true, checks(5, older), complete(6)); len(res.Items[0].Notes) != 0 {
		t.Errorf("noted %v", res.Items[0].Notes)
	}
	m := g.fake.Calls()[len(g.fake.Calls())-1].Message
	if name, checks := m.Lines[2][1], m.Lines[2][4]; name.URL != "https://github.com/acme/api/pull/5" || checks.URL != "https://github.com/acme/api/pull/5/checks" {
		t.Errorf("the line links to %s and %s", name.URL, checks.URL)
	}
	g.done()
	// The one DM of a run whose late entries only edit something is on time.
	onTime := complete(6)
	res := g.d.Handle(context.Background(), queue.Job{Destination: octocatDMs, Late: true, Items: []queue.Item{late(checks(5, dmNote)), onTime}})
	g.want("on time beside an edit", edited, approved(6))
	if outcomes(res) != "tt" {
		t.Errorf("the result is %+v", res)
	}

	// A list that is refused is the run's one message all the same, and one that
	// fails is tried again.
	g.fake.Fail(chattest.ErrPermanent)
	tries := g.fake.Tries(chattest.OpDM)
	if res := g.handle(true, complete(5), complete(6)); outcomes(res) != "rr" || g.fake.Tries(chattest.OpDM) != tries+1 {
		t.Errorf("the result is %+v", res)
	}
	g.fake.Fail(chattest.ErrRetryable)
	if res := g.handle(true, checks(5, older), complete(6)); outcomes(res) != "--" || !res.Again || !maps.Equal(res.Items[0].Notes, older) {
		t.Errorf("the result is %+v", res)
	}
}

// happens is an item for the room about something that happened to a pull request,
// under a rule with one mode for every follow-up. ref is its post, if it has one,
// which shows it as open.
func happens(n int, ev records.Event, ref string, mode records.Mode) queue.Item {
	state := map[records.Event]records.PostState{records.EventApproved: records.PostApproved, records.EventReviewAgain: records.PostOpen, records.EventMerged: records.PostMerged, records.EventClosed: records.PostClosed}[ev]
	pr := change(n, func(pr *records.PullRequest) {
		switch ev {
		case records.EventReviewAgain:
			pr.Approvals = []records.Approval{{Team: teamID, State: records.ApprovalNeededAgain, Seq: 1}}
		case records.EventApproved:
			pr.Approved = true
		case records.EventMerged:
			pr.State = records.PRMerged
		case records.EventClosed:
			pr.State = records.PRClosed
		}
	})
	return forRoom(pr, records.Entry{Event: ev, Key: string(ev)}, roomRule(allModes(mode)), ref, records.PostOpen, state)
}

// pinged has an item's rule ping a user.
func pinged(it queue.Item, id string) queue.Item {
	it.Rule.Ping.User = chat.User{Tenant: "T1", ID: id}
	return it
}

// asks is an item for the first post of a pull request that stands as it does.
func asks(it queue.Item) queue.Item {
	it.Entry.Event, it.Entry.Key, it.Shows, it.Notes = records.EventNeedsReview, records.PostKey, "", nil
	return it
}

// inList has an item's pull request shown to the room in the list at ref.
func inList(it queue.Item, ref string) queue.Item {
	it.Shows, it.Notes = "", map[string]string{notePost: ref, noteList: "yes"}
	return it
}

// openPR is an item for the first post of an open pull request.
func openPR(n int, mode records.Mode) queue.Item {
	return forRoom(change(n, nil), records.Entry{Event: records.EventNeedsReview, Key: records.PostKey}, roomRule(allModes(mode)), "", "", records.PostOpen)
}

// TestLateChannel has a run of a channel: every post is brought up to date and has
// its reactions, and what is left is told in a list.
func TestLateChannel(t *testing.T) {
	g := newRig(t, nil)
	first, second, third := g.posted(), g.posted(), g.posted()
	post := func(n int) string { return strings.Replace(roomPost, "PR 5", fmt.Sprintf("PR %d", n), 1) }
	res := g.handle(true,
		happens(1, records.EventMerged, first, records.ModeThread),
		pinged(openPR(5, records.ModeThread), "U7"),
		happens(2, records.EventMerged, second, records.ModeEmoji),
		pinged(openPR(6, records.ModeThread), "U7"),
		happens(3, records.EventMerged, third, records.ModeNone),
		pinged(asks(happens(7, records.EventApproved, "", records.ModeThread)), "U8"),
		happens(7, records.EventApproved, "", records.ModeThread))
	g.want("the run", "edit "+first+" "+post(1), "edit "+second+" "+post(2), "edit "+third+" "+post(3), "react "+second+" tada", "react "+second+" merged",
		listPost+"\n• [Merged] PR 1 Add rate limiting\n• [Open] PR 5 Add rate limiting\n• [Open] PR 6 Add rate limiting\n• [Open, Approved] PR 7 Add rate limiting\n\nFor review: @U7")
	if outcomes(res) != "ttttttt" || !res.Sent {
		t.Errorf("the result is %+v", res)
	}
	for _, i := range []int{1, 3, 5} {
		if it := res.Items[i]; !maps.Equal(it.Notes, map[string]string{notePost: "C1/4", noteList: "yes"}) || it.State != "" {
			t.Errorf("the result of item %d is %+v", i, it)
		}
	}
	if it := res.Items[0]; !maps.Equal(it.Notes, map[string]string{notePost: first}) || it.State != records.PostMerged {
		t.Errorf("the result of a pull request with a post is %+v", it)
	}
}

// TestLateLines has the lines of a channel's list.
func TestLateLines(t *testing.T) {
	elsewhere := func(it queue.Item) queue.Item {
		it.PR.Repository, it.PR.Ref.Repository = "acme/web", 101
		it.Entry.PR = it.PR.Ref
		return it
	}
	other := openPR(9, records.ModeNone)
	const otherLine = "\n• [Open] PR 9 Add rate limiting"
	for _, tt := range []struct {
		name  string
		items []queue.Item
		lines string
	}{
		{"approved, under a rule that does not report it", []queue.Item{asks(happens(5, records.EventApproved, "", records.ModeNone))}, "\n• [Open] PR 5 Add rate limiting"},
		{"approved, under a rule that adds a reaction", []queue.Item{asks(happens(5, records.EventApproved, "", records.ModeEmoji))}, "\n• [Open, Approved] PR 5 Add rate limiting"},
		{"another review", []queue.Item{pinged(asks(happens(5, records.EventReviewAgain, "", records.ModeThread)), "U7")}, "\n• [Open, Another review required] PR 5 Add rate limiting\n\nFor review: @U7"},
		{"another review, under a rule that does not report it", []queue.Item{asks(happens(5, records.EventReviewAgain, "", records.ModeNone))}, "\n• [Open] PR 5 Add rate limiting"},
		{"another review of a posted one", []queue.Item{pinged(happens(5, records.EventReviewAgain, "C1/1", records.ModeThread), "U7")}, "\n• [Another review required] PR 5 Add rate limiting\n\nFor review: @U7"},
		{"two events of a posted one", []queue.Item{pinged(happens(5, records.EventApproved, "C1/1", records.ModeThread), "U7"), pinged(happens(5, records.EventClosed, "C1/1", records.ModeMessage), "U7")}, "\n• [Approved, Closed] PR 5 Add rate limiting"},
		{"one in an earlier list", []queue.Item{inList(happens(5, records.EventMerged, "", records.ModeEmoji), "C1/1")}, "\n• [Merged] PR 5 Add rate limiting"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := newRig(t, nil)
			g.posted()
			res := g.handle(true, append([]queue.Item{other}, tt.items...)...)
			calls := g.done()
			lines, review, _ := strings.Cut(tt.lines, "\n\n")
			want := listPost + otherLine + lines
			if review != "" {
				want += "\n\n" + review
			}
			if got := calls[len(calls)-1]; got != want || strings.Trim(outcomes(res), "t") != "" {
				t.Errorf("sent %q\nwant %q\nwith the result %+v", got, want, res)
			}
		})
	}

	g := newRig(t, nil)
	g.handle(true, openPR(5, records.ModeNone), elsewhere(openPR(5, records.ModeNone)))
	g.want("two repositories", listPost+"\n• [Open] acme/api PR 5 Add rate limiting\n• [Open] acme/web PR 5 Add rate limiting")
}

// TestLateChannelAlone has the runs that leave a channel one thing to be told. It
// is told as on any day, with a line that says it is late.
func TestLateChannelAlone(t *testing.T) {
	g := newRig(t, nil)
	res := g.handle(true, pinged(openPR(5, records.ModeThread), "U7"))
	g.want("a first post", "post C1 "+roomPostPing+lateLine)
	notes := map[string]string{notePost: "C1/1", noteMentions: "user/T1/U7", noteLate: "yes"}
	if !maps.Equal(res.Items[0].Notes, notes) || res.Items[0].State != records.PostOpen || outcomes(res) != "t" {
		t.Errorf("the result is %+v", res)
	}

	// An edit keeps the line and the mention.
	it := happens(5, records.EventMerged, "C1/1", records.ModeThread)
	it.Entry.Event, it.Notes = records.EventChanged, notes
	g.handle(false, updateOnly(it))
	g.want("an edit of a late post", "edit C1/1 "+roomPostPing+lateLine)

	res = g.handle(true, asks(happens(5, records.EventApproved, "", records.ModeThread)), happens(5, records.EventApproved, "", records.ModeThread))
	g.want("a first post of one that is approved", "post C1 "+roomPost+lateLine)
	if outcomes(res) != "tt" || res.Items[1].State != records.PostApproved {
		t.Errorf("the result is %+v", res)
	}

	edit := "edit C1/1 " + roomPost
	for mode, sent := range map[records.Mode]string{
		records.ModeThread:        "reply C1/1 Merged into main" + lateLine,
		records.ModeThreadChannel: "reply C1/1+channel Merged into main" + lateLine,
		records.ModeMessage:       "post C1 Merged into main  ·  acme/api #5  Add rate limiting" + lateLine,
	} {
		if res := g.handle(true, happens(5, records.EventMerged, "C1/1", mode)); outcomes(res) != "t" || !res.Sent {
			t.Errorf("a late follow-up, %s: %+v", mode, res)
		}
		g.want("a late follow-up", edit, sent)
	}
	if res := g.handle(true, happens(5, records.EventMerged, "C1/1", records.ModeNone)); outcomes(res) != "t" {
		t.Errorf("a late follow-up that is an edit alone: %+v", res)
	}
	g.want("an edit alone", edit)
	if res := g.handle(true, happens(5, records.EventMerged, "", records.ModeThread)); outcomes(res) != "-" {
		t.Errorf("a follow-up with no post: %+v", res)
	}
	g.want("nothing to follow up")
}

// TestShownInAList has what follows for a pull request that a channel was shown in
// a list. The list stays as it is, and what happens is said in its thread.
func TestShownInAList(t *testing.T) {
	const pr = "  ·  acme/api #5  Add rate limiting"
	for mode, sent := range map[records.Mode]string{
		records.ModeThread:        "reply C1/1 Merged into main" + pr,
		records.ModeThreadChannel: "reply C1/1+channel Merged into main" + pr,
		records.ModeEmoji:         "reply C1/1 Merged into main" + pr,
		records.ModeMessage:       "post C1 Merged into main" + pr,
		records.ModeNone:          "",
	} {
		for _, isLate := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, late %v", mode, isLate), func(t *testing.T) {
				g := newRig(t, nil)
				it := inList(happens(5, records.EventMerged, "", mode), g.posted())
				res := g.handle(isLate, it)
				switch {
				case sent == "":
					g.want("the rule reports nothing")
				case isLate:
					g.want("the follow-up", sent+lateLine)
				default:
					g.want("the follow-up", sent)
				}
				if outcomes(res) != "t" || !maps.Equal(res.Items[0].Notes, it.Notes) || res.Items[0].State != "" {
					t.Errorf("the result is %+v", res)
				}
				if g.handle(false, updateOnly(it)); len(g.done()) != 0 {
					t.Error("the list was changed")
				}
			})
		}
	}
}

// A list that Slack does not take leaves everything as it was.
func TestAChannelsListFails(t *testing.T) {
	g := newRig(t, nil)
	g.fake.FailOp(chattest.OpPost, chattest.ErrPermanent)
	if res := g.handle(true, openPR(5, records.ModeThread), openPR(6, records.ModeThread)); outcomes(res) != "rr" || len(res.Items[0].Notes) != 0 {
		t.Errorf("refused: %+v", res)
	}
	g.fake.FailOp(chattest.OpPost, chattest.ErrRetryable)
	if res := g.handle(true, openPR(5, records.ModeThread), openPR(6, records.ModeThread)); outcomes(res) != "--" || !res.Again || len(res.Items[0].Notes) != 0 {
		t.Errorf("failed: %+v", res)
	}
}

// TestAuthorName has what a post says of its author when the name or the link
// cannot be read. Only a store that fails keeps the post back.
func TestAuthorName(t *testing.T) {
	first := func(n int) queue.Item {
		return forRoom(change(n, nil), records.Entry{Event: records.EventNeedsReview}, roomRule(nil), "", "", records.PostOpen)
	}
	nameless := strings.Replace(roomPost, " (@Octo)", "", 1)

	g := newRig(t, nil)
	dir := &names{Directory: g.fake, err: chat.RateLimited(errors.New("ratelimited"), time.Minute)}
	g.d.Directory = dir
	for range 2 {
		if res := g.handle(false, first(5)); outcomes(res) != "t" {
			t.Errorf("the result is %+v", res)
		}
		g.want("without the name", "post C1 "+nameless)
	}
	if dir.asked != 1 {
		t.Errorf("asked %d times within the wait", dir.asked)
	}

	// A job asks no more once asking failed.
	g = newRig(t, nil)
	dir = &names{Directory: g.fake, err: errors.New("timeout")}
	g.d.Directory = dir
	var items []queue.Item
	for n := range 3 {
		_, _, err := g.db.PutLink(context.Background(), records.Link{GitHubUserID: records.GitHubUserID(50 + n), Chat: chat.User{Tenant: "T1", ID: fmt.Sprintf("U%d", n)}, Source: records.SourceSelf})
		if err != nil {
			t.Fatal(err)
		}
		pr := change(n+1, func(pr *records.PullRequest) { pr.AuthorID = records.GitHubUserID(50 + n) })
		items = append(items, updateOnly(forRoom(pr, records.Entry{Event: records.EventChanged}, roomRule(nil), g.posted(), records.PostUnknown, records.PostOpen)))
	}
	g.handle(false, items...)
	if len(g.done()) != 3 || dir.asked != 1 {
		t.Errorf("asked %d times", dir.asked)
	}

	// A user that the platform does not know says nothing of the next.
	dir.err, dir.asked = chat.Permanent(errors.New("user_not_found")), 0
	g.handle(false, items...)
	if g.done(); dir.asked != 3 {
		t.Errorf("asked %d times, want once for each author", dir.asked)
	}
	// An author's name is read once for a job.
	dir.err, dir.asked = nil, 0
	for i := range items {
		items[i].PR.AuthorID = octocat
	}
	g.handle(false, items...)
	if g.done(); dir.asked != 1 {
		t.Errorf("asked %d times for one author", dir.asked)
	}

	s := &stubborn{Store: store.NewMemory()}
	g = newRig(t, s)
	s.fails = "links/"
	res := g.d.Handle(context.Background(), queue.Job{Destination: room, Items: []queue.Item{first(5)}})
	if res.Err == nil || res.Again || res.Reached {
		t.Errorf("the store fails: %+v", res)
	}
	g.want("the store fails")
}

// A damaged link leaves the author's name out of a post, and does not keep it back.
func TestDamagedLinkBesideAPost(t *testing.T) {
	s := store.NewMemory()
	g := newRig(t, s)
	if _, err := s.Put(context.Background(), store.Record{Key: "links/42", Value: []byte(`"damaged"`)}); err != nil {
		t.Fatal(err)
	}
	res := g.handle(true, forRoom(change(5, nil), records.Entry{Event: records.EventNeedsReview}, roomRule(nil), "", "", records.PostOpen))
	g.want("the post", "post C1 "+strings.Replace(roomPost, " (@Octo)", "", 1)+lateLine)
	if outcomes(res) != "t" {
		t.Errorf("the result is %+v", res)
	}
}

// TestChecksEditAnswers has the answers to the edit of a checks failed DM. The DM
// stays the one to edit.
func TestChecksEditAnswers(t *testing.T) {
	notes := map[string]string{noteChecks: "dm-U42/1", noteHead: "aaa"}
	for _, tt := range []struct {
		name  string
		err   error
		again bool
	}{
		{"refused", chattest.ErrPermanent, false},
		{"unclear", chat.Unclear(errors.New("internal_error")), false},
		{"failed", chattest.ErrRetryable, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := newRig(t, nil)
			g.fake.FailOp(chattest.OpEdit, tt.err)
			it := forPerson(change(5, nil), records.Entry{Event: records.EventChecksFailed, Head: "aaa"}, notes)
			res := g.handle(false, it)
			g.want("nothing else is sent")
			if res.Again != tt.again || !tt.again && outcomes(res) != "r" || !maps.Equal(res.Items[0].Notes, notes) {
				t.Errorf("the result is %+v", res)
			}
		})
	}
}

type names struct {
	chat.Directory
	err   error
	asked int
}

func (n *names) DisplayName(context.Context, chat.User) (string, error) { n.asked++; return "", n.err }

// A job whose time is up makes no further call.
func TestTimeIsUp(t *testing.T) {
	g := newRig(t, nil)
	ref := g.posted()
	ctx, cancel := context.WithCancel(context.Background())
	g.d.Sender = cutOff{g.fake, cancel}
	it := forRoom(change(5, func(pr *records.PullRequest) { pr.State = records.PRMerged }), records.Entry{Event: records.EventMerged}, roomRule(allModes(records.ModeThread)), ref, records.PostOpen, records.PostMerged)
	res := g.d.Handle(ctx, queue.Job{Destination: room, Items: []queue.Item{it}})
	if res.Err == nil || res.Again || !res.Reached || res.Items[0].State != records.PostMerged {
		t.Errorf("the result is %+v", res)
	}
	g.want("the edit alone", "edit "+ref+" "+roomPost)
}

// A platform that takes nothing for as long as the job lasts is blamed.
func TestNoAnswerUntilTimeIsUp(t *testing.T) {
	g := newRig(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	g.d.Sender = silent{g.fake, cancel}
	it := forPerson(change(5, nil), records.Entry{Event: records.EventReviewsComplete}, nil)
	if res := g.d.Handle(ctx, queue.Job{Destination: octocatDMs, Items: []queue.Item{it}}); !res.Again || res.Err != nil || res.Why == "" {
		t.Errorf("the result is %+v", res)
	}
}

// silent answers no DM before a job's time is up.
type silent struct {
	chat.Sender
	cancel func()
}

func (s silent) DM(context.Context, chat.User, chat.Message) (chat.MessageRef, error) {
	s.cancel()
	return "", context.DeadlineExceeded
}

// cutOff ends a job's time once it has edited a post.
type cutOff struct {
	chat.Sender
	cancel func()
}

func (c cutOff) Edit(ctx context.Context, ref chat.MessageRef, m chat.Message) error {
	defer c.cancel()
	return c.Sender.Edit(ctx, ref, m)
}

func TestDestination(t *testing.T) {
	g := newRig(t, nil)
	to, ok, err := g.d.Destination(context.Background(), octocat)
	if to != octocatDMs || !ok || err != nil {
		t.Errorf("%q, %v, %v", to, ok, err)
	}
	if to, ok, err := g.d.Destination(context.Background(), 43); to != "" || ok || err != nil {
		t.Errorf("with no link: %q, %v, %v", to, ok, err)
	}
	for _, u := range []chat.User{{Tenant: "T1", ID: "U1"}, {ID: "U1"}, {Tenant: "a/b %2F", ID: "c/d"}} {
		if got, err := parseUser(userName(u)); got != u || err != nil {
			t.Errorf("%+v comes back as %+v, %v", u, got, err)
		}
	}
	for _, s := range []string{"", "T1", "T1/", "T1/%zz"} {
		if u, err := parseUser(s); err == nil {
			t.Errorf("%q names %+v", s, u)
		}
	}
	if g.d.Name() != "desk" || g.d.Diagnose(context.Background()) != "it takes no messages" {
		t.Errorf("%q, %q", g.d.Name(), g.d.Diagnose(context.Background()))
	}
}

func TestMentionNote(t *testing.T) {
	for _, p := range []records.Ping{{}, {User: chat.User{Tenant: "T1", ID: "U1"}}, {Group: chat.Group{ID: "S1"}}} {
		if got := parseMentionNote(mentionNote(p)); got != p {
			t.Errorf("%+v comes back as %+v", p, got)
		}
	}
	if got := parseMentionNote("U1"); got != (records.Ping{}) {
		t.Errorf("a note of another kind is %+v", got)
	}
}
