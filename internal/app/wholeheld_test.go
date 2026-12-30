// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/poll"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/store"
)

// gate is the store of a copy that is held just before one of its calls, until the
// gate is opened.
type gate struct {
	store.Store
	mu sync.Mutex
	// shut is whether the calls count, and left how many are made before the one
	// that is held.
	shut bool
	left int
	// at is the call that is held, once held is closed.
	at         string
	held, open chan struct{}
}

func newGate(st store.Store, left int) *gate {
	return &gate{Store: st, left: left, held: make(chan struct{}), open: make(chan struct{})}
}

// close has the calls count from now on.
func (g *gate) close() { g.mu.Lock(); defer g.mu.Unlock(); g.shut = true }

// wait counts a call, and holds it if it is the one to hold.
func (g *gate) wait(call string) {
	g.mu.Lock()
	hold := g.shut && g.left == 0
	if g.shut {
		g.left--
	}
	if hold {
		g.at = call
	}
	g.mu.Unlock()
	if hold {
		close(g.held)
		<-g.open
	}
}

func (g *gate) Get(ctx context.Context, key string) (store.Record, error) {
	g.wait("get " + key)
	return g.Store.Get(ctx, key)
}

func (g *gate) List(ctx context.Context, prefix string) ([]store.Record, error) {
	g.wait("list " + prefix)
	return g.Store.List(ctx, prefix)
}

func (g *gate) Put(ctx context.Context, r store.Record) (store.Version, error) {
	g.wait("put " + r.Key)
	return g.Store.Put(ctx, r)
}

func (g *gate) Create(ctx context.Context, r store.Record) (store.Version, error) {
	g.wait("create " + r.Key)
	return g.Store.Create(ctx, r)
}

func (g *gate) Delete(ctx context.Context, key string) error {
	g.wait("delete " + key)
	return g.Store.Delete(ctx, key)
}

// duel is two webhooks, and the changes they report of #7 or of the pull request
// that the webhook has the number of. The pass of the first is held while the second
// is handled.
type duel struct {
	name string
	// before and after are what happens before the two and after them.
	before        []step
	first, second step
	after         []step
	// round is whether the next round has its turn before anything is judged. It tells of a
	// run whose webhook came before the merge was recorded and called for nothing.
	round bool
	// once are the messages that are sent, whenever the first was held. Others that
	// are sent describe what was so for a moment.
	once []string
	// post is the state that the channel's post about #7 shows in the end.
	post records.PostState
}

const (
	otherHead    = "1111111111111111111111111111111111111111"
	postLine     = "C1 post as review-requested: PR 7  Add events"
	requiredLine = "DM: Required checks failed on PR 7"
	workflowLine = "DM: A workflow failed after PR 7 merged"
)

// push gives the pull request a head commit, on which no check has finished.
func push(sha string) func(*githubapp.PullRequest) {
	return func(pr *githubapp.PullRequest) { pr.HeadSHA, pr.Checks = sha, nil }
}

// pushFailing is a push of a commit on which a check has failed by the time that
// anything is read.
func pushFailing(sha string) func(*githubapp.PullRequest) {
	return func(pr *githubapp.PullRequest) { push(sha)(pr); failCheck("required", true)(pr) }
}

// reopenFailing is a reopening after which a check fails on the head commit.
func reopenFailing(pr *githubapp.PullRequest) { reopen(pr); failCheck("required", true)(pr) }

var (
	approveNow = setReviews(githubapp.ReviewApproved, wholeReview("alice", "R1", githubapp.ReviewApproved))
	// pushed is the webhook of any other change of the pull request.
	pushed = opened
	// checkFailsOn8 is checkFails when the commit is the head of #8. A real webhook
	// does not say so.
	checkFailsOn8 = hook{file: checkFails.file, set: map[string]any{"number": 8}}
)

var duels = []duel{
	{name: "opened, and a check that failed", first: step{change: failCheck("required", true), hook: opened}, second: step{hook: checkFails},
		once: []string{postLine, requiredLine}, post: records.PostOpen},
	{name: "a check that failed, and opened", first: step{change: failCheck("required", true), hook: checkFails}, second: step{hook: opened},
		once: []string{postLine, requiredLine}, post: records.PostOpen},
	{name: "merged, and a run that failed", before: []step{{hook: opened}}, first: step{change: mergeNow, hook: merging}, second: step{hook: runFails},
		round: true, once: []string{"C1 reply: Merged into main", workflowLine}, post: records.PostMerged},
	{name: "a run that failed, and merged", before: []step{{hook: opened}}, first: step{change: mergeNow, hook: runFails}, second: step{hook: merging},
		round: true, once: []string{"C1 reply: Merged into main", workflowLine}, post: records.PostMerged},
	{name: "first seen merged, and a run that failed", first: step{change: mergeNow, hook: merging}, second: step{hook: runFails}, round: true, once: []string{workflowLine}},
	{name: "a run that failed, and first seen merged", first: step{change: mergeNow, hook: runFails}, second: step{hook: merging}, round: true, once: []string{workflowLine}},
	{name: "approved, and merged", before: []step{{hook: opened}}, first: step{change: approveNow, hook: reviewed}, second: step{change: mergeNow, hook: merging},
		once: []string{"C1 reply: Merged into main"}, post: records.PostMerged},
	{name: "approved, and dismissed", before: []step{{hook: opened}}, first: step{change: approveNow, hook: reviewed},
		second: step{change: setReviews(githubapp.ReviewRequired), hook: dismissed}, post: records.PostOpen},
	{name: "closed, and reopened", before: []step{{hook: opened}}, first: step{change: closeNow, hook: closing}, second: step{change: reopen, hook: reopening},
		post: records.PostOpen},
	{name: "a check that failed, and reopened", before: []step{{hook: opened}, {change: closeNow, hook: closing}},
		first: step{change: reopenFailing, hook: checkFails}, second: step{hook: reopening}, once: []string{requiredLine}, post: records.PostOpen},
	{name: "reopened, and a check that failed", before: []step{{hook: opened}, {change: closeNow, hook: closing}},
		first: step{change: reopenFailing, hook: reopening}, second: step{hook: checkFails}, once: []string{requiredLine}, post: records.PostOpen},
	{name: "pushed away, and back", before: []step{{hook: opened}}, first: step{change: push(otherHead), hook: pushed}, second: step{change: push(wholeHead), hook: pushed},
		after: []step{{change: failCheck("required", true), hook: checkFails}}, once: []string{requiredLine}, post: records.PostOpen},
	{name: "pushed, and a check that failed", before: []step{{change: push(otherHead), hook: opened}}, first: step{change: pushFailing(wholeHead), hook: pushed},
		second: step{hook: checkFails}, once: []string{requiredLine}, post: records.PostOpen},
	{name: "a check that failed, and pushed", before: []step{{change: push(otherHead), hook: opened}}, first: step{change: pushFailing(wholeHead), hook: checkFails},
		second: step{hook: pushed}, once: []string{requiredLine}, post: records.PostOpen},
	{name: "a check that failed, and pushed back", before: []step{{hook: opened}, {change: push(otherHead), hook: pushed}},
		first: step{change: pushFailing(wholeHead), hook: checkFails}, second: step{hook: pushed}, once: []string{requiredLine}, post: records.PostOpen},
	{name: "two checks that failed", before: []step{{hook: opened}}, first: step{change: failCheck("required", true), hook: checkFails},
		second: step{change: failCheck("test/status", true), hook: statusBad}, once: []string{requiredLine}, post: records.PostOpen},
	{name: "a check on a commit of another pull request, and opened", before: []step{{hook: opened}, {change: push(otherHead), hook: pushed}},
		first: step{change: pushFailing(wholeHead), hook: checkFailsOn8}, second: step{hook: about("pull_request.opened", 8)},
		once: []string{"DM: Required checks failed on PR 8"}, post: records.PostOpen},
	{name: "a check on a commit of a closed pull request, and opened", before: []step{{hook: opened}, {change: closeNow, hook: closing}},
		first: step{change: pushFailing(wholeHead), hook: checkFailsOn8}, second: step{hook: about("pull_request.opened", 8)},
		once: []string{"DM: Required checks failed on PR 8"}, post: records.PostClosed},
	{name: "a run on a merge commit that was a head, and merged", before: []step{{change: push(wholeMerge), hook: opened}, {change: push(wholeHead), hook: pushed}},
		first: step{change: mergeNow, hook: runFails}, second: step{hook: merging}, round: true, once: []string{"C1 reply: Merged into main", workflowLine}, post: records.PostMerged},
	{name: "a run on a merge commit that is the head, and merged", before: []step{{change: push(wholeMerge), hook: opened}},
		first: step{change: mergeNow, hook: runFails}, second: step{hook: merging}, round: true, once: []string{"C1 reply: Merged into main", workflowLine}, post: records.PostMerged},
}

// The pass of one webhook is held just before a call to the store, for each call it
// makes, while another copy handles a second webhook from start to end. In the end
// the record says what GitHub says, and everyone has been told, once.
func TestWholeWithAPassHeldAtEachCall(t *testing.T) {
	for _, d := range duels {
		t.Run(d.name, func(t *testing.T) {
			holds := 0
			for held := true; held; holds++ {
				synctest.Test(t, func(t *testing.T) { held = d.run(t, holds) })
			}
			if holds < 3 {
				t.Errorf("the pass was held at %d calls, want each that it makes", holds-1)
			}
		})
	}
}

// run holds the first pass once it has made n calls. It reports whether the pass
// made as many.
func (d duel) run(t *testing.T, n int) (held bool) {
	s := newSite(t, store.NewMemory())
	if _, err := s.db.AddRule(t.Context(), wholeRule("C1", false, records.ModeThread, records.ModeThread, records.ModeThread, records.ModeThread)); err != nil {
		t.Fatal(err)
	}
	g := newGate(s.st, n)
	a, b := s.start("a", parts{passes: g, noTimer: true}), s.start("b", parts{})
	defer a.stop()
	defer b.stop()
	time.Sleep(25 * time.Minute)

	// send hands a copy a webhook until it takes it.
	send := func(to http.Handler, x step) {
		number := wholeNumber
		if n, ok := x.hook.set["number"].(int); ok {
			number = n
		}
		s.hub.change(number, x.change)
		s.hub.mu.Lock()
		s.hub.to = to
		s.hub.mu.Unlock()
		guid, code := s.hub.send(x.hook)
		for code != http.StatusOK {
			time.Sleep(time.Second)
			code = s.hub.deliver(guid)
		}
	}
	for _, x := range d.before {
		send(b.handler, x)
		time.Sleep(time.Minute)
	}
	if lines := s.newLines(); len(d.before) > 0 && (len(lines) == 0 || lines[0] != postLine) {
		t.Errorf("before: %q, want the post first", lines)
	}

	g.close()
	var first sync.WaitGroup
	first.Go(func() { send(a.handler, d.first) })
	synctest.Wait()
	select {
	case <-g.held:
		held = true
	default:
	}
	send(b.handler, d.second)
	time.Sleep(2 * time.Second)
	if held {
		close(g.open)
	}
	first.Wait()
	time.Sleep(time.Minute)
	for _, x := range d.after {
		send(b.handler, x)
		time.Sleep(time.Minute)
	}
	if d.round {
		time.Sleep(poll.Interval)
	}

	lines := s.newLines()
	fail := func(format string, args ...any) {
		t.Helper()
		t.Errorf("held at call %d, %s: %s\n%s", n, g.at, fmt.Sprintf(format, args...), strings.Join(lines, "\n"))
	}
	times := map[string]int{}
	for _, l := range lines {
		if times[l]++; times[l] > 1 && !strings.Contains(l, " edit ") {
			fail("told twice: %s", l)
		}
	}
	for _, l := range d.once {
		if times[l] != 1 {
			fail("%q was sent %d times", l, times[l])
		}
	}
	if got := s.post("C1").State; got != d.post {
		fail("the post shows %q, want %q", got, d.post)
	}
	pr, _, err := s.db.PR(t.Context(), wholeRef)
	if err != nil {
		t.Fatal(err)
	}
	now := s.hub.prs[wholeNumber]
	if string(pr.State) != strings.ToLower(string(now.State)) || pr.HeadSHA != now.HeadSHA || pr.Approved != router.ReviewsComplete(now) {
		fail("the record says %s at %s, approved %v; GitHub says %s at %s", pr.State, pr.HeadSHA, pr.Approved, now.State, now.HeadSHA)
	}
	if refs, err := s.db.PRsWithHead(t.Context(), wholeInstallation, wholeRepository, now.HeadSHA); err != nil || !slices.Contains(refs, wholeRef) {
		fail("the head commit leads to %v, %v", refs, err)
	}
	s.wantDone()
	return held
}
