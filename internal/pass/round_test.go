// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/settings"
)

// roundPass makes a round's pass over the pull request as GitHub now has it, dated long
// ago, and leaves what is queued.
func (e *env) roundPass(t *testing.T, pr githubapp.PullRequest) (mergeSHA string) {
	t.Helper()
	e.t = t
	e.gh.set(pr)
	mergeSHA, err := e.r.RoundPass(ctx, ref, "acme", "api", missed)
	if err != nil {
		t.Fatalf("RoundPass: %v", err)
	}
	return mergeSHA
}

func (e *env) wantDMs(t *testing.T, when string, want ...string) {
	t.Helper()
	if got := e.dms(); !slices.Equal(got, want) {
		t.Errorf("%s: DMs = %q, want %q", when, got, want)
	}
}

func TestARoundTellsOfAFailedCheckOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		// setup runs after the pull request has been seen open.
		setup func(*testing.T, *env)
		pr    githubapp.PullRequest
		want  []string
	}{
		{"new to the record", nil, withChecks(requiredFailed), []string{requiredDM + lateLine}},
		{"on a commit pushed since", nil, pushed("bbb", withChecks(requiredFailed)), []string{requiredDM + lateLine}},
		{"passed since", nil, withChecks(buildPassed), nil},
		{"told before the outage", func(t *testing.T, e *env) {
			e.check(t, withChecks(requiredFailed), failedOn("aaa"))
		}, withChecks(requiredFailed), []string{requiredDM}},
		{"told on the commit before", func(t *testing.T, e *env) {
			e.check(t, withChecks(requiredFailed), failedOn("aaa"))
		}, pushed("bbb", withChecks(requiredFailed)), []string{requiredDM, requiredDM + lateLine}},
		{"not a required one", nil, withChecks(optionalFailed), nil},
		{"checks failed off", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { setBox(r, settings.ChecksFailed, false) })
		}, withChecks(requiredFailed), nil},
		{"merged since", nil, func() githubapp.PullRequest {
			pr := mergedPR()
			pr.Checks = []githubapp.Check{requiredFailed}
			return pr
		}(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.deliver(t, open())
			if tc.setup != nil {
				tc.setup(t, e)
			}
			e.roundPass(t, tc.pr)
			e.settle()
			e.wantDMs(t, "after the round", tc.want...)

			// A later round can make the pass again, and the webhook can still come.
			e.roundPass(t, tc.pr)
			e.settle()
			e.event(failedOn(tc.pr.HeadSHA))
			e.event(aboutPR)
			e.wantDMs(t, "after another round and the webhooks", tc.want...)
			if got := e.edits(); len(got) != 0 {
				t.Errorf("edits = %q, want none", got)
			}
		})
	}
}

// A late notification waits for others before it is sent. The webhook of the same
// check can come meanwhile.
func TestACheckFailsWhileTheRoundsEntryWaits(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.roundPass(t, withChecks(requiredFailed))
	for range 2 {
		e.now = e.now.Add(time.Second)
		if err := e.handle(failedOn("aaa")); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(e.queued()); got < 2 {
		t.Fatalf("%d entries wait, want the round's and the webhook's", got)
	}
	e.settle()
	e.wantDMs(t, "after both", requiredDM+lateLine)
	if got := e.queued(); len(got) != 0 {
		t.Errorf("left in the queue: %+v", got)
	}
}

// What a round finds is dated at the time that its caller gives, so that it is not
// late after a short outage.
func TestARoundAfterAShortOutage(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	e.gh.set(withChecks(requiredFailed))
	happened := e.now.Add(-2 * time.Minute)
	if _, err := e.r.RoundPass(ctx, ref, "acme", "api", happened); err != nil {
		t.Fatal(err)
	}
	if got := e.queued(); len(got) != 1 || !got[0].Happened.Equal(happened) {
		t.Errorf("queued %+v, want one entry that happened at %s", got, happened)
	}
	e.settle()
	e.wantDMs(t, "after the round", requiredDM)
}

// The pass that saves the record second starts again, and finds the failure there.
func TestARoundAndACheckAtTheSameTime(t *testing.T) {
	round := func(e *env) error { _, err := e.r.RoundPass(ctx, ref, "acme", "api", missed); return err }
	webhook := func(e *env) error { return e.handle(failedOn("aaa")) }
	for _, tc := range []struct {
		name          string
		first, second func(*env) error
		want          string
	}{
		{"the webhook saves first", webhook, round, requiredDM},
		{"the round saves first", round, webhook, requiredDM + lateLine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.deliver(t, open())
			e.gh.set(withChecks(requiredFailed))
			reads := e.gh.counts()
			// The first runs whole while the second reads GitHub.
			e.gh.before = func() {
				if err := tc.first(e); err != nil {
					t.Error(err)
				}
			}
			if err := tc.second(e); err != nil {
				t.Fatal(err)
			}
			if after := e.gh.counts(); after-reads < 2 {
				t.Errorf("%d reads, want one by each", after-reads)
			}
			e.settle()
			e.wantDMs(t, "after both", tc.want)
		})
	}
}

// The record has a check as failed whether or not the author was told. A round finds
// that they were not, if nothing stands in the way by then.
func TestARoundTellsOfACheckOnRecordThatNobodyWasToldOf(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first func(t *testing.T, e *env)
	}{
		{"refused", func(t *testing.T, e *env) {
			e.chat.Fail(chattest.ErrPermanent)
			e.check(t, withChecks(requiredFailed), failedOn("aaa"))
			e.chat.Fail(nil)
		}},
		{"ruled out by a label", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.Filters.RequireLabels = []string{"frontend"} })
			e.check(t, withChecks(requiredFailed), failedOn("aaa"))
			e.choose(t, func(r *records.PersonRepo) { r.Filters.RequireLabels = nil })
		}},
		{"ignored", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.Filters.IgnoreChecks = []string{"required"} })
			e.check(t, withChecks(requiredFailed), failedOn("aaa"))
			e.choose(t, func(r *records.PersonRepo) { r.Filters.IgnoreChecks = nil })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.deliver(t, open())
			tc.first(t, e)
			before := len(e.dms())
			e.now = missed.Add(2 * time.Hour)
			for range 2 {
				if _, err := e.r.RoundPass(ctx, ref, "acme", "api", e.now.Add(-40*time.Minute)); err != nil {
					t.Fatal(err)
				}
				e.settle()
			}
			if got := e.dms()[before:]; !slices.Equal(got, []string{requiredDM + lateLine}) {
				t.Errorf("DMs of the round = %q, want one", got)
			}
		})
	}
}

// A round's pass and another over the same pull request, of which the one named runs
// whole while the other reads GitHub.
func TestARoundBesideAnotherPass(t *testing.T) {
	round := func(e *env) error { _, err := e.r.RoundPass(ctx, ref, "acme", "api", missed); return err }
	for _, tc := range []struct {
		name string
		rule records.Rule
		// before is the pull request as last seen, and after what both read.
		before, after githubapp.PullRequest
		other         func(*env) error
		replies       []string
	}{
		{
			name:   "the webhook of a review",
			rule:   modes(rule(chan1, true), records.ModeThread, records.ModeNone, records.ModeNone),
			before: teamed(waiting()),
			after:  waiting(approveFor("alice", testers)),
			other: func(e *env) error {
				return e.handle(githubapp.PullRequestReviewEvent{InstallationID: 7, Repository: repoRef, Number: 5, Action: "submitted"})
			},
			replies: []string{"Approved by @alice for acme/testers"},
		},
		{
			name:   "the end of a wait for labels",
			rule:   skipping(rule(chan1, true), "wip"),
			before: created(teamed(open()), clock),
			// The label has the round test the rules as well.
			after: created(teamed(labels(open(), "backend")), clock),
			other: func(e *env) error { return e.r.WaitsOver(ctx) },
		},
	} {
		for _, roundFirst := range []bool{true, false} {
			t.Run(tc.name+", the round first "+strconv.FormatBool(roundFirst), func(t *testing.T) {
				e := newEnv(t)
				e.addRule(t, tc.rule)
				e.deliver(t, tc.before)
				e.now = e.now.Add(time.Minute)
				e.gh.set(tc.after)
				first, second := tc.other, round
				if roundFirst {
					first, second = round, tc.other
				}
				raced := false
				e.gh.before = func() {
					raced = true
					if err := first(e); err != nil {
						t.Error(err)
					}
				}
				if err := second(e); err != nil || !raced {
					t.Fatalf("the second pass: %v, and the first ran %v", err, raced)
				}
				e.settle()
				e.wantPosts(t, "after both", 1)
				want := slices.Clone(tc.replies)
				if roundFirst {
					// The one that saves first dates what both find.
					for i := range want {
						want[i] += lateLine
					}
				}
				if got := e.repliesIn(t, chan1); !slices.Equal(got, want) {
					t.Errorf("replies = %q, want %q", got, want)
				}
				if got := e.queued(); len(got) != 0 {
					t.Errorf("left in the queue: %+v", got)
				}
				e.wantNoWaits(t)
			})
		}
	}
}

func TestARoundAtAPullRequestNeverSeen(t *testing.T) {
	failing := func(pr githubapp.PullRequest) githubapp.PullRequest {
		pr.Checks = []githubapp.Check{requiredFailed}
		return teamed(pr)
	}
	for _, tc := range []struct {
		name     string
		pr       githubapp.PullRequest
		state    records.PRState
		mergeSHA string
		dms      []string
		posts    int
	}{
		{"open", failing(open()), records.PROpen, "", []string{requiredDM + lateLine}, 1},
		{"closed", failing(closedPR(open(), closedAt)), records.PRClosed, "", nil, 0},
		{"merged", failing(mergedPR()), records.PRMerged, mergeSHA, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.addRule(t, everyMode(rule(chan1, true), records.ModeThread))
			if got := e.roundPass(t, tc.pr); got != tc.mergeSHA {
				t.Errorf("merge commit %q, want %q", got, tc.mergeSHA)
			}
			e.settle()
			e.wantDMs(t, "after the round", tc.dms...)
			e.wantPosts(t, "after the round", tc.posts)
			pr, found := e.record(t)
			if !found || pr.State != tc.state {
				t.Errorf("record %+v, found %v; want one that is %s", pr, found, tc.state)
			}
			if got, want := pr.Expires(), closedAt.Add(router.Retention); tc.state != records.PROpen && !got.Equal(want) {
				t.Errorf("the record expires at %s, want %s", got, want)
			}
		})
	}
}

// An entry names the webhook that led to it, also if a wait for labels came in between.
// One that a round led to names none, and that is how what a round found is counted.
func TestAnEntryNamesItsWebhook(t *testing.T) {
	handle := func(e *env, ev githubapp.Event, guid string) {
		if err := e.r.Handle(ctx, githubapp.Delivery{GUID: guid, Event: ev}, e.now); err != nil {
			e.t.Fatal(err)
		}
	}
	webhook := func(e *env, pr githubapp.PullRequest) { e.gh.set(pr); handle(e, aboutPR, guid) }
	round := func(e *env, pr githubapp.PullRequest) { e.roundPass(e.t, pr) }
	for _, by := range []struct {
		name string
		pass func(*env, githubapp.PullRequest)
		guid string
	}{{"a webhook", webhook, guid}, {"a round", round, ""}} {
		for what, find := range map[string]func(e *env){
			"a post and a failed check": func(e *env) {
				e.addRule(e.t, rule(chan1, false))
				by.pass(e, withChecks(requiredFailed))
			},
			"a post that waited": func(e *env) {
				e.addRule(e.t, skipping(rule(chan1, false), "wip"))
				by.pass(e, created(open(), e.now))
				if n := len(e.queued()); n > 0 {
					e.t.Fatalf("%d entries before the wait is over, want none", n)
				}
				e.now = e.now.Add(2 * time.Minute)
				if err := e.r.WaitsOver(ctx); err != nil {
					e.t.Fatal(err)
				}
			},
			// A round hands a run over as it does here.
			"a workflow run": func(e *env) {
				by.pass(e, mergedPR())
				handle(e, failedRun(time.Minute), by.guid)
			},
		} {
			t.Run(by.name+" and "+what, func(t *testing.T) {
				e := newEnv(t)
				e.t = t
				find(e)
				entries := e.queued()
				if len(entries) == 0 {
					t.Fatal("nothing is queued")
				}
				for _, en := range entries {
					if en.GitHubDelivery != by.guid {
						t.Errorf("%s names the webhook %q, want %q", en.Event, en.GitHubDelivery, by.guid)
					}
				}
			})
		}
	}
}

// The caller asks for the workflow runs on the merge commit, also if the pull
// request had merged before the round.
func TestTheMergeCommitThatARoundGives(t *testing.T) {
	e := newEnv(t)
	if got := e.roundPass(t, open()); got != "" {
		t.Errorf("merge commit %q of an open pull request, want none", got)
	}
	for range 2 {
		if got := e.roundPass(t, mergedPR()); got != mergeSHA {
			t.Errorf("merge commit %q, want %q", got, mergeSHA)
		}
	}
	// A failed run handled then finds the pull request by the commit.
	e.eventAt(failedRun(time.Minute), missed)
	e.wantDMs(t, "after the run", workflowDM+lateLine)
}

// A team that was asked during the outage, and whose member has reviewed since, is
// known from the review in a round's pass alone.
func TestARoundTakesTeamsFromReviews(t *testing.T) {
	refused := requestChanges("alice")
	refused.Teams = []int64{testers.ID}
	dismissed := waiting()
	dismissed.Dismissed = []githubapp.Review{approveFor("alice", testers)}
	dismissed.Dismissed[0].State = githubapp.ReviewDismissed
	for _, tc := range []struct {
		name string
		seen bool
		pr   githubapp.PullRequest
	}{
		{"approved, first seen", false, waiting(approveFor("alice", testers))},
		{"approved, seen before", true, waiting(approveFor("alice", testers))},
		{"changes requested", false, waiting(refused)},
		{"dismissed", false, dismissed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.addRule(t, rule(chan1, true))
			if tc.seen {
				e.deliver(t, waiting())
			}
			e.deliver(t, tc.pr)
			e.wantPosts(t, "a webhook's pass", 0)

			e.roundPass(t, tc.pr)
			e.settle()
			e.wantPosts(t, "a round's pass", 1)
			if pr, _ := e.record(t); !slices.Equal(pr.Teams, []records.TeamID{records.TeamID(testers.ID)}) {
				t.Errorf("the record has the teams %v, want the testers", pr.Teams)
			}
			// The team stays on record when the webhook's pass comes.
			e.deliver(t, tc.pr)
			e.wantPosts(t, "a webhook after it", 1)
		})
	}
}

func TestARoundDoesNotWaitForAReviewsTeams(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, rule(chan1, true))
	e.deliver(t, teamed(waiting()))
	reads := e.gh.counts()
	e.roundPass(t, teamed(waiting(approval("alice", "R1"))))
	if after := e.gh.counts(); len(e.waits) != 0 || after-reads != 1 {
		t.Errorf("waits = %v and %d reads, want one read and no wait", e.waits, after-reads)
	}
}

// A pull request opened in the last minute waits for its labels in a round's pass
// too, and is then posted in time.
func TestARoundWaitsForLabels(t *testing.T) {
	e := newEnv(t)
	log := e.logged()
	e.addRule(t, skipping(rule(chan1, true), "wip"))
	e.roundPass(t, created(teamed(open()), clock))
	wantLines(t, "the round", log, `"a post waits for the labels that a workflow may add" installation=7 repository=acme/api repository_id=100 pr=5 until=2026-12-17T15:01:00.000Z`)
	e.waitsOver(t, time.Minute)
	e.wantPosts(t, "after the wait", 1)
	if got := e.posts()[0].Message.PlainText(); got != postText {
		t.Errorf("post = %q, want %q", got, postText)
	}
	e.wantNoWaits(t)
}

func TestARoundThatFindsNothing(t *testing.T) {
	e := newEnv(t)
	log := e.logged()
	for _, r := range []records.PRRef{{}, {Installation: 7, Repository: 100}, {Installation: 7, Repository: 100, Number: 6}} {
		if got, err := e.r.RoundPass(ctx, r, "acme", "api", missed); got != "" || err != nil {
			t.Errorf("RoundPass(%+v) = %q, %v; want nothing", r, got, err)
		}
	}
	wantLines(t, "no such pull request", log, `"pull request not found, so nothing to do" installation=7 repository=acme/api repository_id=100 pr=6`)

	down := errors.New("GitHub is down")
	e.gh.err = down
	if _, err := e.r.RoundPass(ctx, ref, "acme", "api", missed); !errors.Is(err, down) {
		t.Errorf("RoundPass: %v, want %v", err, down)
	}
}

// A round finds another number of failed checks than the record has. The pass is made if
// the author can be told, and otherwise ends before it asks GitHub.
func TestAPassAboutTheNumberOfFailedChecks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *env)
		asked bool
		want  []string
	}{
		{"the author is told of checks", nil, true, []string{requiredDM}},
		{"checks failed off", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { setBox(r, settings.ChecksFailed, false) })
		}, false, nil},
		{"declined", func(t *testing.T, e *env) {
			e.choose(t, func(r *records.PersonRepo) { r.State = records.RepoIgnored })
		}, false, nil},
		{"not linked", func(t *testing.T, e *env) { e.unlink(t) }, false, nil},
		{"closed meanwhile", func(t *testing.T, e *env) {
			pr := open()
			pr.State, pr.ClosedAt = githubapp.PRClosed, closedAt
			e.deliver(t, pr)
		}, false, nil},
		{"a push meanwhile", func(t *testing.T, e *env) { e.deliver(t, pushedTo("bbb")) }, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.deliver(t, open())
			if tc.setup != nil {
				tc.setup(t, e)
			}
			e.gh.set(withChecks(requiredFailed))
			reads := e.gh.counts()
			for range 2 {
				asked, err := e.r.RoundChecksPass(ctx, ref, "acme", "api", "aaa", e.now)
				if err != nil || asked != tc.asked {
					t.Errorf("RoundChecksPass: asked %v, %v; want %v", asked, err, tc.asked)
				}
				e.settle()
			}
			e.wantDMs(t, "after two passes", tc.want...)
			if got := e.gh.counts() - reads; (got > 0) != tc.asked {
				t.Errorf("%d reads of GitHub, want some: %v", got, tc.asked)
			}
			if pr, _ := e.record(t); (len(pr.Checks.Failed) > 0) != tc.asked {
				t.Errorf("the record has %+v as failed", pr.Checks.Failed)
			}
		})
	}
}

// Every pass reads the checks. So one about something else tells of failures that no
// webhook of a check came for, all of them in one message.
func TestAWebhookAboutSomethingElseTellsOfFailedChecks(t *testing.T) {
	e := newEnv(t)
	e.choose(t, allChecks)
	e.deliver(t, open())
	for range 2 {
		e.deliver(t, withChecks(requiredFailed, optionalFailed))
	}
	e.wantDMs(t, "after a change of something else", bothDM)
	if got := e.edits(); len(got) != 0 {
		t.Errorf("edits = %q, want none", got)
	}
}

// An author who links after a check failed is told of it at the next pass, whether or not
// the record has the check already.
func TestAnAuthorWhoLinksAfterACheckFailed(t *testing.T) {
	e := newEnv(t)
	e.unlink(t)
	for range 2 {
		e.deliver(t, withChecks(requiredFailed))
	}
	e.wantDMs(t, "before the link")
	e.link(t)
	e.now = e.now.Add(3 * time.Hour)
	for range 2 {
		e.deliver(t, withChecks(requiredFailed))
	}
	e.wantDMs(t, "after the link", requiredDM)
}

// unread is a pull request of which GitHub does not give the checks.
func unread(pr githubapp.PullRequest) githubapp.PullRequest {
	pr.Checks, pr.ChecksErr = []githubapp.Check{}, errNoChecks
	return pr
}

var errNoChecks = errors.New("no checks")

// While GitHub does not give the checks, a pass tells of everything else, and the record
// keeps what it has of the head commit.
func TestAPassThatCannotReadTheChecks(t *testing.T) {
	const about = " installation=7 repository=acme/api repository_id=100 pr=5 "
	e := newEnv(t)
	e.check(t, open(), aboutPR)
	e.check(t, withChecks(requiredFailed), failedOn("aaa"))
	before, _ := e.record(t)
	log := e.logged()
	e.gh.set(unread(approvedPR()))
	if err := e.handle(aboutPR); err != nil {
		t.Fatal(err)
	}
	wantLines(t, "the pass", log,
		`"GitHub did not give a pull request's checks, so a check that failed is told later; anything else is told as usual"`+about+`github_delivery=guid-1 err="no checks"`,
		`"notification queued" key=complete/1`+about+"delivery=desk to=T1/U42 github_delivery=guid-1 outcome=queued")
	e.settle()
	e.wantDMs(t, "an approval", requiredDM, approvedDM)
	if pr, _ := e.record(t); len(pr.Checks.Failed) != 1 || !reflect.DeepEqual(pr.Checks, before.Checks) {
		t.Errorf("the record has the checks %+v, want %+v", pr.Checks, before.Checks)
	}

	// Nothing is known of the checks on another commit.
	e.deliver(t, unread(pushed("bbb", approvedPR())))
	if pr, _ := e.record(t); pr.HeadSHA != "bbb" || len(pr.Checks.Failed) != 0 {
		t.Errorf("the record is at %s with the checks %+v, want none at bbb", pr.HeadSHA, pr.Checks)
	}
	e.wantDMs(t, "a push", requiredDM, approvedDM)

	pr := pushed("bbb", approvedPR())
	pr.Checks = []githubapp.Check{requiredFailed}
	e.deliver(t, pr)
	if got := e.dms(); len(got) != 3 || !strings.HasPrefix(got[2], "Required checks failed on PR 5") {
		t.Errorf("DMs = %q, want one more, about the check", got)
	}
}

// A failure on record that the author was not told of waits until the checks are known,
// because it can have passed since.
func TestAnUntoldFailureWhileTheChecksCannotBeRead(t *testing.T) {
	e := newEnv(t)
	e.unlink(t)
	e.deliver(t, withChecks(requiredFailed))
	e.link(t)
	e.now = e.now.Add(time.Minute)
	e.deliver(t, unread(open()))
	e.wantDMs(t, "while they are not known")
	e.deliver(t, withChecks(requiredFailed))
	e.wantDMs(t, "once they are", requiredDM)
}

// A pass that is about the checks has nothing to go by without them.
func TestAPassAboutChecksThatCannotBeRead(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	before, _ := e.record(t)
	e.gh.set(unread(approvedPR()))
	if err := e.handle(failedOn("aaa")); !errors.Is(err, errNoChecks) || !errors.Is(err, githubapp.ErrChecksUnknown) {
		t.Errorf("a check's webhook: %v, want %v", err, errNoChecks)
	}
	if asked, err := e.r.RoundChecksPass(ctx, ref, "acme", "api", "aaa", e.now); !asked || !errors.Is(err, errNoChecks) || !errors.Is(err, githubapp.ErrChecksUnknown) {
		t.Errorf("RoundChecksPass: asked %v, %v, want %v", asked, err, errNoChecks)
	}
	if pr, _ := e.record(t); !reflect.DeepEqual(pr, before) || len(e.queued()) != 0 {
		t.Errorf("the record is %+v with %d entries queued, want it as it was and none", pr, len(e.queued()))
	}
}

// The pass about the number of failed checks is a round's, so it takes a team from the
// review of its member, and does not wait for GitHub to name the teams of one.
func TestAPassAboutTheNumberOfFailedChecksIsARounds(t *testing.T) {
	for _, tc := range []struct {
		name string
		pr   githubapp.PullRequest
	}{
		{"a review that names its team", waiting(approveFor("alice", testers))},
		{"a review that names none yet", teamed(waiting(approval("alice", "R1")))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.addRule(t, rule(chan1, true))
			before := waiting()
			before.RequestedTeams, before.ReviewRequests = tc.pr.RequestedTeams, tc.pr.ReviewRequests
			e.deliver(t, before)
			tc.pr.Checks = []githubapp.Check{requiredFailed}
			e.gh.set(tc.pr)
			reads := e.gh.counts()
			if _, err := e.r.RoundChecksPass(ctx, ref, "acme", "api", "aaa", e.now); err != nil {
				t.Fatal(err)
			}
			e.settle()
			e.wantPosts(t, "the pass", 1)
			if got := e.gh.counts() - reads; len(e.waits) != 0 || got != 1 {
				t.Errorf("waits = %v and %d reads, want one read and no wait", e.waits, got)
			}
		})
	}
}
