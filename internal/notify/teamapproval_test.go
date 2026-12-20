package notify

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// TestTeamApprovals runs pull requests through a series of states, each diffed
// against the record the one before left, and checks which teams' approvals
// are new.
func TestTeamApprovals(t *testing.T) {
	const (
		tst = records.TeamID(9)
		pay = records.TeamID(4)
	)
	alice, bob := approval("alice", "R1", testers), approval("bob", "R9", payments)
	type step struct {
		name     string
		current  githubapp.PullRequest
		approved []records.TeamID
	}
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"two teams one at a time", []step{
			{"open", waiting(), nil},
			{"one team approves", waiting(alice), []records.TeamID{tst}},
			{"the same again", waiting(alice), nil},
			{"the other approves", complete(alice, bob), []records.TeamID{pay}},
			{"pushed", waiting(), nil},
			{"one approves again", waiting(bob), []records.TeamID{pay}},
		}},
		{"two teams at once", []step{
			{"both approve", complete(alice, bob), []records.TeamID{pay, tst}},
		}},
		{"a second approver of the same team", []step{
			{"one approves", waiting(alice), []records.TeamID{tst}},
			{"another approves", waiting(alice, approval("carol", "R2", testers)), nil},
		}},
		{"the team is named a webhook late", []step{
			{"approved, no team named", waiting(unnamed(alice)), nil},
			{"named", waiting(alice), []records.TeamID{tst}},
		}},
		{"a draft and back", []step{
			{"approved", waiting(alice), []records.TeamID{tst}},
			{"a draft", draft(waiting(alice)), nil},
			{"ready", waiting(alice), []records.TeamID{tst}},
		}},
		{"approved while a draft", []step{
			{"approved", draft(waiting(alice)), nil},
			{"ready", waiting(alice), []records.TeamID{tst}},
		}},
		{"reopened", []step{
			{"approved", waiting(alice), []records.TeamID{tst}},
			{"closed", closedPR(waiting(alice), closedAt), nil},
			{"reopened", waiting(alice), []records.TeamID{tst}},
		}},
		{"merged as it is approved", []step{
			{"open", waiting(), nil},
			{"merged", with(func(pr *githubapp.PullRequest) {
				pr.State, pr.MergedAt, pr.Reviews = githubapp.PRMerged, mergedAt, []githubapp.Review{alice}
			}), nil},
		}},
		{"an approval that names no team", []step{
			{"approved", complete(approve("dave")), nil},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rec records.PullRequest
			old := (*records.PullRequest)(nil)
			for _, s := range tc.steps {
				next, _ := Diff(ref, old, s.current, Hint{})
				if got := teamApprovals(rec, next); !slices.Equal(got, s.approved) {
					t.Errorf("%s: approved by %v, want %v; record %+v", s.name, got, s.approved, next.Approvals)
				}
				rec = next
				old = &rec
			}
		})
	}
}

func TestTeamApprovers(t *testing.T) {
	reviews := []githubapp.Review{approval("alice", "R1", testers), approval("bob", "R2", payments),
		approval("carol", "R3", testers, payments), approve("dave")}
	next, _ := Diff(ref, nil, complete(reviews...), Hint{})
	got := teamApprovers(next, []records.TeamID{9, 4, 5}, reviews)
	want := map[records.TeamID][]string{9: {"alice", "carol"}, 4: {"bob", "carol"}, 5: nil}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("approvers %q, want %q", got, want)
	}

	// Carol reviewed for testers before, and approves for payments alone now.
	// Erin reviewed for testers before, and approves with no team named yet,
	// which counts for the teams she reviewed for.
	old, _ := Diff(ref, nil, waiting(approval("carol", "R1", testers), approval("erin", "R0", testers)), Hint{})
	reviews = []githubapp.Review{approval("carol", "R2", payments), approval("alice", "R3", testers), unnamed(approval("erin", "R4"))}
	next, _ = Diff(ref, &old, waiting(reviews...), Hint{})
	if got, want := teamApprovers(next, []records.TeamID{9}, reviews)[9], []string{"alice", "erin"}; !slices.Equal(got, want) {
		t.Errorf("testers' approvers %q, want %q", got, want)
	}
}

// paymentsRule is a rule in c that names the payments team, with its approval
// follow-up in mode.
func paymentsRule(c chat.Channel, mode records.Mode) records.Rule {
	r := modes(rule(c, false), mode, records.ModeNone, records.ModeNone)
	r.Team = &records.RuleTeam{ID: records.TeamID(payments.ID), Name: "acme/payments"}
	return r
}

// bothTeams is pr with the testers and payments teams requested.
func bothTeams(pr githubapp.PullRequest) githubapp.PullRequest {
	pr.RequestedTeams, pr.ReviewRequests = []githubapp.Team{testers, payments}, 2
	return pr
}

// repliesIn gives the text of the replies to the post in a channel.
func (e *env) repliesIn(t *testing.T, c chat.Channel) []string {
	t.Helper()
	p, _ := e.post(t, c)
	var out []string
	for _, r := range e.replies() {
		if r.Ref == p.Ref {
			out = append(out, r.Message.PlainText())
		}
	}
	return out
}

// Each team's channel is told when one of its own people approves, and its
// card turns green, whether or not the pull request has every review it needs.
func TestATeamIsToldOfItsOwnApproval(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone))
	e.addRule(t, paymentsRule(chan2, records.ModeThread))
	e.deliver(t, bothTeams(waiting()))
	alice, bob := approval("alice", "R1", testers), approval("bob", "R2", payments)

	e.deliver(t, bothTeams(waiting(alice)))
	if got, want := e.repliesIn(t, chan1), []string{"Approved by @alice for acme/testers"}; !slices.Equal(got, want) {
		t.Errorf("replies in C1 = %q, want %q", got, want)
	}
	if got := e.repliesIn(t, chan2); len(got) != 0 {
		t.Errorf("replies in C2 = %q, want none", got)
	}
	e.shows(t, chan1, records.PostApproved, chat.IconApproved)
	e.shows(t, chan2, records.PostOpen, chat.IconReviewRequested)

	e.deliver(t, complete(alice, bob))
	if got, want := e.repliesIn(t, chan2), []string{"Approved by @bob for acme/payments"}; !slices.Equal(got, want) {
		t.Errorf("replies in C2 = %q, want %q", got, want)
	}
	if got := len(e.repliesIn(t, chan1)); got != 1 {
		t.Errorf("%d replies in C1, want 1: the whole pull request's approval is not the team's", got)
	}
	e.shows(t, chan2, records.PostApproved, chat.IconApproved)

	e.deliver(t, pushed("bbb", waiting()))
	e.shows(t, chan1, records.PostOpen, chat.IconReviewRequested)
	e.shows(t, chan2, records.PostOpen, chat.IconReviewRequested)

	e.deliver(t, pushed("bbb", waiting(approval("alice", "R3", testers))))
	if got := len(e.repliesIn(t, chan1)); got != 2 {
		t.Errorf("%d replies in C1 after approving again, want 2", got)
	}
	if got := len(e.repliesIn(t, chan2)); got != 1 {
		t.Errorf("%d replies in C2, want 1", got)
	}
	if got := len(e.posts()); got != 2 {
		t.Errorf("%d posts, want the two posts", got)
	}
}

// A team's approval follow-up goes in the rule's mode, and the reaction once.
func TestATeamsApprovalInEachMode(t *testing.T) {
	for _, mode := range records.Modes {
		t.Run(string(mode), func(t *testing.T) {
			e := newEnv(t)
			e.addRule(t, modes(rule(chan1, true), mode, records.ModeNone, records.ModeNone))
			e.deliver(t, teamed(waiting()))
			post := e.posts()[0].Ref
			e.deliver(t, waiting(approveFor("alice", testers)))
			e.deliver(t, waiting(approveFor("alice", testers)))
			const text = "Approved by @alice for acme/testers"
			replies, posts := e.replies(), e.posts()[1:]
			switch mode {
			case records.ModeNone:
				if len(replies)+len(posts) != 0 || len(e.chat.Reactions(post)) != 0 {
					t.Errorf("replies %+v, posts %+v; want none", replies, posts)
				}
			case records.ModeMessage:
				if len(posts) != 1 || posts[0].Message.PlainText() != text+"  ·  "+prLineText {
					t.Errorf("posts = %+v, want one new message", posts)
				}
			case records.ModeThread, records.ModeThreadChannel:
				if len(replies) != 1 || replies[0].Message.PlainText() != text || replies[0].AlsoInChannel != (mode == records.ModeThreadChannel) {
					t.Errorf("replies = %+v, want one", replies)
				}
			case records.ModeEmoji:
				if got := e.chat.Reactions(post); !slices.Equal(got, []string{"white_check_mark"}) {
					t.Errorf("reactions = %q, want one", got)
				}
			}
		})
	}
}

// A rule with no team follows up the approval of the pull request as a whole,
// naming every approver, and not a team's approval.
func TestARuleWithNoTeamFollowsTheWholePullRequest(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, false), records.ModeThread, records.ModeNone, records.ModeNone))
	e.deliver(t, teamed(waiting()))
	e.deliver(t, teamed(waiting(approveFor("alice", testers))))
	if got := e.replies(); len(got) != 0 {
		t.Errorf("replies = %+v, want none before every review is in", got)
	}
	e.shows(t, chan1, records.PostOpen, chat.IconReviewRequested)
	e.deliver(t, teamed(approvedPR()))
	if got, want := e.repliesIn(t, chan1), []string{"Approved by @alice, @github-actions"}; !slices.Equal(got, want) {
		t.Errorf("replies = %q, want %q", got, want)
	}
	e.shows(t, chan1, records.PostApproved, chat.IconApproved)
}

// A pull request that has every review it needs though the team has not
// approved is told to the team's channel as the whole pull request's approval,
// and its card is green.
func TestATeamsChannelIsToldOfAnApprovalWithoutTheTeam(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone))
	e.deliver(t, teamed(waiting()))
	e.deliver(t, teamed(complete(approveFor("bob", payments))))
	e.shows(t, chan1, records.PostApproved, chat.IconApproved)
	if got, want := e.repliesIn(t, chan1), []string{"Approved by @bob"}; !slices.Equal(got, want) {
		t.Errorf("replies = %q, want %q", got, want)
	}
	// The team approving later is told too.
	e.deliver(t, teamed(complete(approveFor("bob", payments), approval("alice", "R2", testers))))
	if got, want := e.repliesIn(t, chan1), []string{"Approved by @bob", "Approved by @alice for acme/testers"}; !slices.Equal(got, want) {
		t.Errorf("replies = %q, want %q", got, want)
	}
}

// Someone who approved for the team before and approves for another team now
// is not named as the team's approver.
func TestTheReplyNamesOnlyTheTeamsApprovers(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone))
	e.deliver(t, bothTeams(waiting()))
	e.deliver(t, bothTeams(waiting(approval("carol", "R1", testers))))
	e.deliver(t, bothTeams(pushed("bbb", waiting())))
	e.deliver(t, bothTeams(pushed("bbb", waiting(approval("carol", "R2", payments), approval("alice", "R3", testers)))))
	if got, want := e.repliesIn(t, chan1), []string{"Approved by @carol for acme/testers", "Approved by @alice for acme/testers"}; !slices.Equal(got, want) {
		t.Errorf("replies = %q, want %q", got, want)
	}
}

// A draft shows no approval, and marking it ready again tells nobody twice.
func TestATeamsApprovalAcrossADraft(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone))
	e.deliver(t, teamed(waiting()))
	e.deliver(t, waiting(approveFor("alice", testers)))
	e.deliver(t, draft(waiting(approveFor("alice", testers))))
	e.shows(t, chan1, records.PostOpen, chat.IconReviewRequested)
	e.deliver(t, waiting(approveFor("alice", testers)))
	e.shows(t, chan1, records.PostApproved, chat.IconApproved)
	if got := len(e.replies()); got != 1 {
		t.Errorf("%d replies, want 1", got)
	}
}

// A post made after the team approved shows it, pings nobody and is followed
// up as the whole pull request's approval would be.
func TestAPostMadeAfterTheTeamApproved(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, pinging(modes(labelled(rule(chan1, true), "bug"), records.ModeThread, records.ModeNone, records.ModeNone), pingUser))
	e.deliver(t, teamed(waiting()))
	e.deliver(t, waiting(approveFor("alice", testers)))
	e.deliver(t, labels(waiting(approveFor("alice", testers)), "bug"))
	posts := e.posts()
	if len(posts) != 1 {
		t.Fatalf("%d posts, want 1", len(posts))
	}
	wantMentions(t, "the post", posts[0].Message, records.Ping{})
	e.shows(t, chan1, records.PostApproved, chat.IconApproved)
	if got := len(e.replies()); got != 0 {
		t.Errorf("%d replies, want none: the approval came before the post", got)
	}
}

// GitHub names a review's teams a moment after the review. The engine waits
// and reads the pull request again, so that the approval's own webhook tells
// the team.
func TestTheWaitForGitHubToNameTheTeam(t *testing.T) {
	named := teamed(waiting(approval("alice", "R1", testers)))
	early := teamed(waiting(unnamed(approval("alice", "R1", testers))))
	for _, tc := range []struct {
		name string
		// namedAfter is the wait after which GitHub names the team; 0 is never.
		namedAfter int
		waits      []time.Duration
		replies    int
	}{
		{"named after the first wait", 1, []time.Duration{2 * time.Second}, 1},
		{"named after the second", 2, []time.Duration{2 * time.Second, 3 * time.Second}, 1},
		{"never named", 0, []time.Duration{2 * time.Second, 3 * time.Second}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone))
			e.deliver(t, teamed(waiting()))
			n := 0
			e.onWait = func() {
				if n++; n == tc.namedAfter {
					e.gh.set(named)
				}
			}
			reads, _ := e.gh.counts()
			e.deliver(t, early)
			if !slices.Equal(e.waits, tc.waits) {
				t.Errorf("waits = %v, want %v", e.waits, tc.waits)
			}
			if got, _ := e.gh.counts(); got-reads != 1+len(tc.waits) {
				t.Errorf("%d reads, want %d", got-reads, 1+len(tc.waits))
			}
			if got := len(e.replies()); got != tc.replies {
				t.Errorf("%d replies, want %d", got, tc.replies)
			}
			// The next webhook does not wait for the same review again, and
			// tells the team if GitHub has named it by then.
			e.waits = nil
			e.deliver(t, named)
			if len(e.waits) != 0 {
				t.Errorf("waits = %v on the next webhook, want none", e.waits)
			}
			if got := len(e.replies()); got != 1 {
				t.Errorf("%d replies after the next webhook, want 1", got)
			}
		})
	}
}

// The engine waits only for an approval that may yet be named for a team that
// has not approved and that a post's rule names.
func TestNoWaitForGitHubToNameTheTeam(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rule   *records.Rule
		before githubapp.PullRequest
		pr     githubapp.PullRequest
	}{
		{"no rule", nil, teamed(waiting()), teamed(waiting(approval("alice", "R1")))},
		{"the post's rule names no team", ptr(rule(chan1, false)), teamed(waiting()), teamed(waiting(approval("alice", "R1")))},
		{"the post's rule names another team", ptr(paymentsRule(chan1, records.ModeNone)), bothTeams(waiting(approveFor("bob", payments))), bothTeams(waiting(approveFor("bob", payments), approval("alice", "R1")))},
		{"the approval names its team", nil, teamed(waiting()), teamed(waiting(approveFor("alice", testers)))},
		{"no team is requested", nil, waiting(), waiting(approve("alice"))},
		{"the team has approved already", nil, teamed(waiting(approveFor("alice", testers))), teamed(waiting(approveFor("alice", testers), approval("dave", "R2")))},
		{"another approval names the team", nil, teamed(waiting()), teamed(waiting(approveFor("alice", testers), approval("dave", "R2")))},
		{"a draft", nil, teamed(draft(waiting())), teamed(draft(waiting(approval("alice", "R1"))))},
		{"closed", nil, teamed(waiting()), closedPR(teamed(waiting(approval("alice", "R1"))), closedAt)},
		{"a request for changes", nil, teamed(waiting()), teamed(waiting(requestChanges("alice")))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			r := rule(chan1, true)
			if tc.rule != nil {
				r = *tc.rule
			}
			if tc.name != "no rule" {
				e.addRule(t, r)
			}
			e.deliver(t, tc.before)
			e.deliver(t, tc.pr)
			if len(e.waits) != 0 {
				t.Errorf("waits = %v, want none", e.waits)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// A read again that fails leaves the webhook with the first read.
func TestAReadAgainThatFails(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone))
	e.deliver(t, teamed(waiting()))
	e.onWait = func() {
		e.gh.mu.Lock()
		e.gh.err = errors.New("GitHub is down")
		e.gh.mu.Unlock()
	}
	e.deliver(t, teamed(waiting(approval("alice", "R1"))))
	if len(e.waits) != 1 {
		t.Errorf("waits = %v, want one", e.waits)
	}
	if pr, _ := e.record(t); !slices.Equal(pr.ApprovingReviews, []string{"R1"}) {
		t.Errorf("the record holds %q, want the approval of the first read", pr.ApprovingReviews)
	}
}

// The pull request read again after the wait is gone: there is nothing to do.
func TestThePullRequestGoneDuringTheWait(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone))
	e.deliver(t, teamed(waiting()))
	e.onWait = func() {
		e.gh.mu.Lock()
		e.gh.found = false
		e.gh.mu.Unlock()
	}
	e.deliver(t, teamed(waiting(approval("alice", "R1"))))
	if pr, _ := e.record(t); len(pr.ApprovingReviews) != 0 {
		t.Errorf("the record was saved with %q, want it left as it was", pr.ApprovingReviews)
	}
}

// Another webhook saves the record during the wait, so the pass starts again.
// The second pass does not wait again, so that the webhook stays within
// GitHub's time.
func TestOnlyTheFirstPassWaits(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone))
	e.deliver(t, teamed(waiting()))
	saved := false
	e.onWait = func() {
		if saved {
			return
		}
		saved = true
		pr, _ := e.record(t)
		pr.Title = "Saved by another webhook"
		if _, err := e.db.SavePR(ctx, pr); err != nil {
			t.Error(err)
		}
	}
	e.deliver(t, teamed(waiting(approval("alice", "R1"))))
	if !slices.Equal(e.waits, teamWaits) {
		t.Errorf("waits = %v, want the first pass's %v alone", e.waits, teamWaits)
	}
	if pr, _ := e.record(t); !slices.Equal(pr.ApprovingReviews, []string{"R1"}) {
		t.Errorf("the record holds %q, want the approval", pr.ApprovingReviews)
	}
}
