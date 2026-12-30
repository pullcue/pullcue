// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/notify"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

var (
	ctx      = context.Background()
	author   = chat.User{Tenant: "T1", ID: "U42"}
	clock    = time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)
	closedAt = time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
	repoRef  = githubapp.RepoRef{ID: 100, Owner: "acme", Name: "api"}
	// aboutPR is a webhook about the pull request.
	aboutPR = githubapp.PullRequestEvent{InstallationID: 7, Repository: repoRef, Number: 5}
)

// guid is GitHub's ID of every webhook that the tests hand the passes.
const guid = "guid-1"

// authorDMs is the destination of the author's notifications.
const authorDMs = "T1/U42"

// fakeGitHub answers the passes' reads from a pull request it is given.
type fakeGitHub struct {
	mu    sync.Mutex
	pr    githubapp.PullRequest
	found bool
	err   error
	// before runs once, at the next read, before it answers.
	before func()
	// others are pull requests other than ref's, by number.
	others map[int]githubapp.PullRequest
	// reads counts the reads.
	reads int
	// covers is the installation that covers each repository, by their IDs, asked the
	// repositories that it was asked for, and coversErr its answer to every question.
	covers    map[int64]int64
	asked     []int64
	coversErr error
}

func (f *fakeGitHub) RepositoryInstallationByID(_ context.Context, id int64) (githubapp.Installation, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, id)
	inst, ok := f.covers[id]
	return githubapp.Installation{ID: inst}, ok && f.coversErr == nil, f.coversErr
}

func (f *fakeGitHub) set(pr githubapp.PullRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pr, f.found = pr, true
}

func (f *fakeGitHub) PullRequest(_ context.Context, inst int64, owner, name string, number int) (githubapp.PullRequest, bool, error) {
	f.mu.Lock()
	pr, found, err, before := f.pr, f.found, f.err, f.before
	other, isOther := f.others[number]
	f.before = nil
	f.reads++
	f.mu.Unlock()
	if before != nil {
		before()
	}
	if inst != int64(ref.Installation) || owner != "acme" || name != "api" {
		return githubapp.PullRequest{}, false, nil
	}
	if isOther {
		return other, true, nil
	}
	if number != ref.Number {
		return githubapp.PullRequest{}, false, nil
	}
	return pr, found, err
}

// counts returns the reads so far.
func (f *fakeGitHub) counts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// env is the passes, the queue and the chat platform's delivery over one store.
// The passes run on a clock that stands still. The worker runs only in settle, on
// a clock that goes on from there.
type env struct {
	t    *testing.T
	r    *Runner
	db   *records.DB
	mem  *store.Memory
	gh   *fakeGitHub
	chat *chattest.Fake

	// sender and dir are what the delivery uses, which are chat unless a test sets
	// others, and web is GitHub's site.
	sender chat.Sender
	dir    chat.Directory
	web    string
	log    *slog.Logger

	mu sync.Mutex
	// waits are the passes' waits, which return at once.
	waits []time.Duration
	// onWait, if set, runs during each wait.
	onWait func()
	// now is the time. newEnv sets it to clock. In settle, since is how long it has
	// been running.
	now   time.Time
	since func() time.Duration
}

// time is what the clock says.
func (e *env) time() time.Time {
	if e.since == nil {
		return e.now
	}
	return e.now.Add(e.since())
}

// wait stands in for the passes' timer, so that no test sleeps.
func (e *env) wait(_ context.Context, d time.Duration) error {
	e.mu.Lock()
	e.waits = append(e.waits, d)
	f := e.onWait
	e.mu.Unlock()
	if f != nil {
		f()
	}
	return nil
}

// newEnv returns passes over an empty store, with the author of open() linked to
// author.
func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvOver(t, store.NewMemory(), nil)
}

// newEnvOver is newEnv with the store wrapped by wrap, if it is not nil.
func newEnvOver(t *testing.T, mem *store.Memory, wrap func(store.Store) store.Store) *env {
	t.Helper()
	var s store.Store = mem
	if wrap != nil {
		s = wrap(mem)
	}
	e := &env{t: t, db: records.New(s), mem: mem, gh: &fakeGitHub{}, chat: &chattest.Fake{}, now: clock, log: slog.New(slog.DiscardHandler)}
	e.sender, e.dir = e.chat, e.chat
	e.r = e.runner()
	e.link(t)
	if _, err := e.db.CreatePersonRepo(ctx, records.PersonRepo{
		Person: 42, Repository: ref.Repository, RepositoryName: "acme/api",
		State: records.RepoOn, Filters: settings.DefaultFilters(), ChangedAt: clock,
	}); err != nil {
		t.Fatal(err)
	}
	return e
}

// unlink removes the link of the author of open() to author, and link makes it.
func (e *env) unlink(t *testing.T) {
	t.Helper()
	if err := e.db.DeleteLink(ctx, author, 42); err != nil {
		t.Fatal(err)
	}
}

func (e *env) link(t *testing.T) {
	t.Helper()
	if _, _, err := e.db.PutLink(ctx, records.Link{GitHubUserID: 42, GitHubLogin: "octocat", Chat: author, Source: records.SourceSelf, LinkedAt: clock}); err != nil {
		t.Fatal(err)
	}
}

func (e *env) runner() *Runner {
	return NewRunner(Deps{
		Records:    e.db,
		GitHub:     e.gh,
		Deliveries: []Delivery{nobody{}, e.delivery()},
		Settings:   testDeliveries(e.db),
		Channels:   desk,
		Wake:       func([]records.Entry) {},
		Now:        e.time,
		Wait:       e.wait,
		Log:        e.log,
	})
}

func (e *env) delivery() *notify.Delivery {
	return notify.NewDelivery(notify.DeliveryDeps{
		Name:      desk,
		Records:   e.db,
		Sender:    e.sender,
		Directory: e.dir,
		Reactions: notify.Reactions{
			Approved: []string{"white_check_mark"},
			ReReview: []string{"arrows_counterclockwise"},
			Merged:   []string{"tada", "merged"},
			Closed:   []string{"x"},
		},
		GitHubWeb: e.web,
		Diagnose:  func(context.Context) string { return "it is down" },
		Now:       e.time,
		Log:       e.log,
	})
}

// nobody is a delivery that nobody has connected.
type nobody struct{}

func (nobody) Name() records.DeliveryName { return pocket }

func (nobody) Destination(context.Context, records.GitHubUserID) (string, bool, error) {
	return "", false, nil
}

// desk is the delivery that the author and the channels are on, and pocket
// another, which nobody has connected.
const (
	desk   records.DeliveryName = "desk"
	pocket records.DeliveryName = "pocket"
)

// testDeliveries are the two. The desk is connected by a link, as Slack is,
// and starts with every box ticked.
func testDeliveries(db *records.DB) settings.Deliveries {
	first := records.Boxes{}
	for _, k := range settings.Kinds() {
		first[k] = true
	}
	return settings.Deliveries{First: first, All: []settings.Delivery{
		{Name: pocket, Connected: func(context.Context, records.GitHubUserID) (bool, error) { return false, nil }},
		{Name: desk, Connected: func(ctx context.Context, id records.GitHubUserID) (bool, error) {
			_, found, err := db.Link(ctx, id)
			return found, err
		}},
	}}
}

// work runs a new worker for a time.
func (e *env) work(d time.Duration) {
	e.t.Helper()
	// The clock belongs to the worker while it runs.
	synctest.Test(e.t, func(*testing.T) {
		begun := time.Now()
		e.since = func() time.Duration { return time.Since(begun) }
		defer func() { e.since = nil }()
		w := queue.NewWorker(queue.Deps{Records: e.db, Deliveries: []queue.Delivery{e.delivery()}, Name: "a", Now: e.time, Log: e.log})
		stopping, stop := context.WithCancel(ctx)
		stopped := make(chan struct{})
		go func() { w.Run(stopping); close(stopped) }()
		time.Sleep(d)
		stop()
		<-stopped
	})
}

// settle has the worker tell what is in the queue. It takes a minute, or a
// quarter of an hour if something is late, which is held for others to come. The
// clock goes on by that time if something is late or is left.
func (e *env) settle() {
	e.t.Helper()
	d := time.Minute
	for _, en := range e.queued() {
		if en.Queued.Sub(en.Happened) > 30*time.Minute {
			d = 15 * time.Minute
		}
	}
	e.work(d)
	if d > time.Minute || len(e.queued()) > 0 {
		e.now = e.now.Add(d)
	}
}

// queued are the entries in the queue.
func (e *env) queued() []records.Entry {
	e.t.Helper()
	entries, damaged, err := e.db.Entries(ctx)
	if err != nil || len(damaged) > 0 {
		e.t.Fatalf("reading the queue: %v, %v", damaged, err)
	}
	return entries
}

// handle hands the passes a webhook that takes place now, and leaves what is
// queued.
func (e *env) handle(ev githubapp.Event) error {
	return e.r.Handle(ctx, githubapp.Delivery{GUID: guid, Event: ev}, e.now)
}

// event hands the passes a webhook, and has the worker tell what follows. Nothing
// may be left in the queue.
func (e *env) event(ev githubapp.Event) {
	e.t.Helper()
	e.eventAt(ev, e.now)
}

func (e *env) eventAt(ev githubapp.Event, happened time.Time) {
	e.t.Helper()
	if err := e.r.Handle(ctx, githubapp.Delivery{GUID: guid, Event: ev}, happened); err != nil {
		e.t.Fatalf("Handle(%T): %v", ev, err)
	}
	e.settle()
	if left := e.queued(); len(left) > 0 {
		e.t.Fatalf("left in the queue: %+v", left)
	}
}

// atOnce hands the passes a webhook several times at once. One that loses every
// race fails, and GitHub delivers it again.
func (e *env) atOnce(n int, ev githubapp.Event) {
	e.t.Helper()
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			if err := e.handle(ev); err != nil && !errors.Is(err, errBusy) {
				e.t.Errorf("Handle(%T): %v", ev, err)
			}
		})
	}
	wg.Wait()
	e.event(ev)
}

// deliver hands the passes a webhook about the pull request as GitHub now has it.
func (e *env) deliver(t *testing.T, pr githubapp.PullRequest) {
	t.Helper()
	e.t = t
	e.gh.set(pr)
	e.event(aboutPR)
}

// deliverFailing is deliver while the platform fails in a way that can pass, so
// that what is not told stays in the queue.
func (e *env) deliverFailing(t *testing.T, pr githubapp.PullRequest) {
	t.Helper()
	e.t = t
	e.gh.set(pr)
	if err := e.handle(aboutPR); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	e.settle()
	if len(e.queued()) == 0 {
		t.Fatal("nothing is left in the queue, want what could not be sent")
	}
}

// catchUp has the worker tell what has waited, once the platform works again.
func (e *env) catchUp(t *testing.T) {
	t.Helper()
	e.t = t
	e.now = e.now.Add(15 * time.Minute)
	e.settle()
	if left := e.queued(); len(left) > 0 {
		t.Fatalf("left in the queue: %+v", left)
	}
}

func (e *env) dms() []string {
	var out []string
	for _, c := range e.chat.CallsOf(chattest.OpDM) {
		out = append(out, c.Message.PlainText())
	}
	return out
}

func (e *env) edits() []string {
	var out []string
	for _, c := range e.chat.CallsOf(chattest.OpEdit) {
		out = append(out, c.Message.PlainText())
	}
	return out
}

func (e *env) posts() []chattest.Call { return e.chat.CallsOf(chattest.OpPost) }

func (e *env) replies() []chattest.Call { return e.chat.CallsOf(chattest.OpReply) }

// byChannel sorts posts. The worker posts to several channels at once.
func byChannel(posts []chattest.Call) {
	slices.SortStableFunc(posts, func(a, b chattest.Call) int { return strings.Compare(a.Channel.ID, b.Channel.ID) })
}

// shownPost is what a channel has been shown of the pull request. Message is the
// post's reference, or empty if there is none.
type shownPost struct {
	records.Shown
	Message chat.MessageRef
}

// post reads the pull request's post in a channel.
func (e *env) post(t *testing.T, c chat.Channel) (p shownPost, found bool) {
	t.Helper()
	s, err := e.db.Shown(ctx, ref, desk, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	p = shownPost{s, chat.MessageRef(s.Notes["post"])}
	return p, p.Message != ""
}

// told are the event keys that a destination has been told about the pull
// request.
func (e *env) told(t *testing.T, destination string) []string {
	t.Helper()
	s, err := e.db.Shown(ctx, ref, desk, destination)
	if err != nil {
		t.Fatal(err)
	}
	return s.Told
}

// wantTold checks the event keys that the author has been told.
func (e *env) wantTold(t *testing.T, want ...string) {
	t.Helper()
	if got := e.told(t, authorDMs); !slices.Equal(got, want) {
		t.Errorf("the author has been told %q, want %q", got, want)
	}
}

func (e *env) record(t *testing.T) (records.PullRequest, bool) {
	t.Helper()
	pr, found, err := e.db.PR(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	return pr, found
}

func (e *env) keys(t *testing.T, prefix string) []string {
	t.Helper()
	recs, err := e.mem.List(ctx, prefix)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, r := range recs {
		out = append(out, r.Key)
	}
	return out
}

// choose changes the author's record for the repository, which newEnv turns on
// with the defaults.
func (e *env) choose(t *testing.T, f func(*records.PersonRepo)) {
	t.Helper()
	r, found, err := e.db.PersonRepo(ctx, 42, ref.Repository)
	if err != nil || !found {
		t.Fatalf("the author's repository: found %v, err %v", found, err)
	}
	f(&r)
	if _, err := e.db.PutPersonRepo(ctx, r); err != nil {
		t.Fatal(err)
	}
}

// setBox sets the box of a kind for a repository, on the desk.
func setBox(r *records.PersonRepo, k records.Kind, on bool) {
	if r.Boxes[desk] == nil {
		r.Boxes = map[records.DeliveryName]records.Boxes{desk: {}}
	}
	r.Boxes[desk][k] = on
}

// noRecord removes the author's record for the repository, so that nothing has
// been offered or decided.
func (e *env) noRecord(t *testing.T) {
	t.Helper()
	if err := e.db.DeletePersonRepo(ctx, 42, ref.Repository); err != nil {
		t.Fatal(err)
	}
}

func approvedPR() githubapp.PullRequest {
	pr := open()
	pr.ReviewDecision = githubapp.ReviewApproved
	pr.Reviews = []githubapp.Review{approveFor("alice", testers), approve("github-actions")}
	return pr
}

// lineText gives one line's plain text.
func lineText(l chat.Line) string { return chat.NewMessage(l).PlainText() }
