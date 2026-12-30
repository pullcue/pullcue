// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/catchup"
	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/notify"
	"github.com/pullcue/pullcue/internal/pass"
	"github.com/pullcue/pullcue/internal/poll"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

// The tests in this file run PullCue as a whole, from the request that GitHub
// sends to what the chat platform is asked to do: the webhooks' HTTP handler, the
// pass, the router, the queue, its worker and the Slack delivery, over one data
// store. GitHub and the chat platform are fakes. The webhooks are real payloads,
// from internal/githubapp/testdata, with the fields that a story needs changed.
// The clock is a synctest bubble's.

// The installation, the repository, the author and the head commit of the
// payloads, and the pull request that the stories are about.
const (
	wholeInstallation = 193863221
	wholeRepository   = 1499947447
	wholeAuthor       = 365590094
	wholeHead         = "535bde1a6333b05fea59e73f4a63ddc7ebe48472"
	wholeMerge        = "c0ffee0000111122223333444455556666777788"
	wholeNumber       = 7
)

var (
	wholeRef      = records.PRRef{Installation: wholeInstallation, Repository: wholeRepository, Number: wholeNumber}
	wholeTesters  = githubapp.Team{ID: 21222860, Slug: "testers", Org: "pullcue"}
	wholePayments = githubapp.Team{ID: 4, Slug: "payments", Org: "pullcue"}
)

// hook is a webhook: a payload in testdata/webhooks by its name without .json,
// and the fields to set in it, by their paths.
type hook struct {
	file string
	set  map[string]any
}

// event is the webhook's event.
func (h hook) event() string { event, _, _ := strings.Cut(h.file, "."); return event }

// ended gives the webhook of a workflow run the present as the run's start and its end.
func (h hook) ended() hook {
	if h.event() == "workflow_run" {
		h.set = maps.Clone(h.set)
		h.set["workflow_run.run_started_at"], h.set["workflow_run.updated_at"] = time.Now().UTC(), time.Now().UTC()
	}
	return h
}

func (h hook) body(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "githubapp", "testdata", "webhooks", h.file+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for path, value := range h.set {
		at := doc
		keys := strings.Split(path, ".")
		for _, k := range keys[:len(keys)-1] {
			at = at[k].(map[string]any)
		}
		at[keys[len(keys)-1]] = value
	}
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// about is a pull_request webhook about a pull request.
func about(file string, number int) hook {
	return hook{file, map[string]any{"number": number, "pull_request.number": number}}
}

// hub is GitHub: the pull requests that a pass reads, and the webhooks, with the
// log of their deliveries that catch-up reads.
type hub struct {
	t  *testing.T
	mu sync.Mutex
	// prs are the pull requests by number, updated when each last changed, and reads
	// how often each was read.
	prs     map[int]githubapp.PullRequest
	updated map[int]time.Time
	reads   map[int]int
	// to takes the webhooks. It is nil while PullCue is down.
	to       http.Handler
	attempts []githubapp.Attempt
	hooks    map[string]hook
	// pause is how long a read takes.
	pause func()
	// takenOut is whether the repository has been taken out of the installation, and
	// asked how often anything but a round asked GitHub. The repository is public, so the
	// installation can read it all the same.
	takenOut bool
	asked    int
	// searches is how often GitHub was asked what changed, and behind whether its search
	// index is so far behind that it finds nothing.
	searches int
	behind   bool
	// checksErr is why GitHub does not give the checks of any pull request, or nil if it
	// does.
	checksErr error
	// runs are the workflow runs that have finished, each from when its webhook was first
	// sent.
	runs []githubapp.WorkflowRunEvent
}

// roundsHub is GitHub for the rounds, whose questions about who covers the repository
// asked does not count.
type roundsHub struct{ *hub }

func (h roundsHub) RepositoryInstallationByID(ctx context.Context, id int64) (githubapp.Installation, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.covers(ctx, id)
}

func (h *hub) RepositoryInstallationByID(ctx context.Context, id int64) (githubapp.Installation, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked++
	return h.covers(ctx, id)
}

func (h *hub) covers(ctx context.Context, id int64) (githubapp.Installation, bool, error) {
	if id != wholeRepository || h.takenOut {
		return githubapp.Installation{}, false, ctx.Err()
	}
	return githubapp.Installation{ID: wholeInstallation}, true, ctx.Err()
}

func (h *hub) PullRequest(ctx context.Context, inst int64, owner, name string, number int) (githubapp.PullRequest, bool, error) {
	if h.pause != nil {
		h.pause()
	}
	if err := ctx.Err(); err != nil {
		return githubapp.PullRequest{}, false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.reads == nil {
		h.reads = map[int]int{}
	}
	h.reads[number]++
	pr, ok := h.prs[number]
	if !ok || inst != wholeInstallation || owner != "pullcue" || name != "sandbox" {
		return githubapp.PullRequest{}, false, nil
	}
	pr.UpdatedAt = h.updatedAt(number)
	if h.checksErr != nil {
		pr.Checks, pr.ChecksErr = nil, h.checksErr
	}
	return pr, true, nil
}

// updatedAt is when a pull request last changed, in whole seconds as GitHub gives it.
func (h *hub) updatedAt(number int) time.Time { return h.updated[number].Truncate(time.Second) }

func (h *hub) Installations(ctx context.Context) ([]githubapp.Installation, error) {
	return []githubapp.Installation{{ID: wholeInstallation, Account: githubapp.Account{ID: 370073078, Login: "pullcue", Type: "Organization"}, RepositorySelection: "selected"}}, ctx.Err()
}

func (h *hub) Repositories(ctx context.Context, _ int64) ([]githubapp.Repository, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.takenOut {
		return nil, ctx.Err()
	}
	return []githubapp.Repository{{ID: wholeRepository, FullName: "pullcue/sandbox"}}, ctx.Err()
}

func (h *hub) EveryRepository(ctx context.Context, inst int64) ([]githubapp.Repository, error) {
	return h.Repositories(ctx, inst)
}

func (h *hub) InstallationExists(ctx context.Context, id int64) (bool, error) {
	return id == wholeInstallation, ctx.Err()
}

// SearchPullRequests finds the repository's pull requests also while it is taken out,
// because it is public.
func (h *hub) SearchPullRequests(ctx context.Context, _ int64, _ string, since time.Time) (s githubapp.PullRequestSearch, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.searches++
	for number, pr := range h.prs {
		if at := h.updatedAt(number); !h.behind && !at.Before(since) {
			failed := 0
			for _, c := range pr.Checks {
				if c.Failed() && h.checksErr == nil {
					failed++
				}
			}
			s.PullRequests = append(s.PullRequests, githubapp.FoundPullRequest{RepositoryID: wholeRepository, Owner: "pullcue", Name: "sandbox", Number: number,
				State: pr.State, UpdatedAt: at, MergedAt: pr.MergedAt, ClosedAt: pr.ClosedAt, BaseBranch: pr.BaseBranch, HeadSHA: pr.HeadSHA, FailedChecks: failed, ChecksErr: h.checksErr})
		}
	}
	return s, ctx.Err()
}

// change changes a pull request, which it makes if it is not there. A change of its
// checks alone leaves its update time as it was, as on GitHub.
func (h *hub) change(number int, f func(*githubapp.PullRequest)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	pr, ok := h.prs[number]
	if !ok {
		pr = githubapp.PullRequest{
			RepositoryID: wholeRepository, Repository: "pullcue/sandbox", Number: number, Title: "Add events",
			URL:   "https://github.com/pullcue/sandbox/pull/" + strconv.Itoa(number),
			State: githubapp.PROpen, Author: githubapp.Account{ID: wholeAuthor, Login: "vibesquirrel", Type: "User"},
			BaseBranch: "main", HeadSHA: wholeHead, ReviewDecision: githubapp.ReviewRequired,
		}
		if number != wholeNumber {
			pr.HeadSHA = fmt.Sprintf("%040d", number)
		}
	}
	before := pr
	if f != nil {
		f(&pr)
	}
	if h.prs == nil {
		h.prs, h.updated = map[int]githubapp.PullRequest{}, map[int]time.Time{}
	}
	h.prs[number] = pr
	checks := !reflect.DeepEqual(pr.Checks, before.Checks)
	before.Checks = pr.Checks
	if !ok || !checks || !reflect.DeepEqual(pr, before) {
		h.updated[number] = time.Now()
	}
}

func (h *hub) RepositoryByID(ctx context.Context, inst, id int64) (githubapp.Repository, bool, error) {
	if inst != wholeInstallation || id != wholeRepository {
		return githubapp.Repository{}, false, ctx.Err()
	}
	return githubapp.Repository{ID: id, FullName: "pullcue/sandbox"}, true, ctx.Err()
}

func (h *hub) PullRequestsUpdatedSince(ctx context.Context, _ int64, _, _ string, since time.Time) (githubapp.UpdatedPullRequests, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := githubapp.UpdatedPullRequests{RepositoryID: wholeRepository}
	for number, at := range h.updated {
		if !at.Before(since) {
			list.PullRequests = append(list.PullRequests, githubapp.UpdatedPullRequest{Number: number, UpdatedAt: at, State: h.prs[number].State, ClosedAt: h.prs[number].ClosedAt})
		}
	}
	return list, true, ctx.Err()
}

// FinishedRuns gives the runs on a commit. An ETag holds for the 55 minutes of a token.
func (h *hub) FinishedRuns(ctx context.Context, _ int64, _, _, sha, etag string) (githubapp.FinishedRuns, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var a githubapp.FinishedRuns
	for _, run := range h.runs {
		if run.HeadSHA == sha {
			a.Runs = append(a.Runs, run)
		}
	}
	if a.ETag = fmt.Sprint(time.Now().Unix()/(55*60), a.Runs); a.ETag == etag {
		a.NotModified, a.Runs = true, nil
	}
	return a, true, ctx.Err()
}

// send delivers a webhook for the first time, and returns its GUID and the
// status it was answered with.
func (h *hub) send(k hook) (guid string, code int) {
	h.mu.Lock()
	if h.hooks == nil {
		h.hooks = map[string]hook{}
	}
	guid = "guid-" + strconv.Itoa(len(h.hooks)+1)
	k = k.ended()
	h.hooks[guid] = k
	if k.event() == "workflow_run" {
		e, err := githubapp.ParseEvent(k.event(), k.body(h.t))
		if err != nil {
			h.t.Error(err)
		}
		h.runs = append(h.runs, e.(githubapp.WorkflowRunEvent))
	}
	h.mu.Unlock()
	return guid, h.deliver(guid)
}

// deliver delivers a webhook that has been sent, and logs the attempt.
func (h *hub) deliver(guid string) int {
	h.mu.Lock()
	k, to := h.hooks[guid], h.to
	at := time.Now()
	h.mu.Unlock()
	code, status := http.StatusBadGateway, "502 Bad Gateway"
	body := k.body(h.t)
	if to != nil {
		r := webhookRequest(k.event(), body)
		r.Header.Set("X-GitHub-Delivery", guid)
		w := httptest.NewRecorder()
		to.ServeHTTP(w, r)
		if code, status = w.Code, http.StatusText(w.Code); code == http.StatusOK {
			status = "OK"
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var about struct {
		Action                   string
		Installation, Repository struct{ ID int64 }
	}
	if err := json.Unmarshal(body, &about); err != nil {
		h.t.Error(err)
	}
	h.attempts = append(h.attempts, githubapp.Attempt{ID: int64(len(h.attempts) + 1), GUID: guid, DeliveredAt: at,
		Redelivery: slices.ContainsFunc(h.attempts, func(a githubapp.Attempt) bool { return a.GUID == guid }),
		Status:     status, StatusCode: code, Event: k.event(), Action: about.Action, InstallationID: about.Installation.ID, RepositoryID: about.Repository.ID})
	return code
}

// log gives the attempts, oldest first.
func (h *hub) log() []githubapp.Attempt {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.attempts)
}

// Deliveries is the log, newest first, in one page.
func (h *hub) Deliveries(context.Context, string) ([]githubapp.Attempt, string, error) {
	out := h.log()
	slices.Reverse(out)
	return out, "", nil
}

// Redeliver delivers the webhook of an attempt again a little later, as GitHub
// does.
func (h *hub) Redeliver(_ context.Context, id int64) error {
	h.mu.Lock()
	guid := h.attempts[id-1].GUID
	h.mu.Unlock()
	go func() {
		time.Sleep(2 * time.Second)
		h.deliver(guid)
	}()
	return nil
}

// site is what every copy of PullCue shares: the data store, GitHub and the chat
// platform.
type site struct {
	t    *testing.T
	st   store.Store
	db   *records.DB
	hub  *hub
	chat *chattest.Fake
	// seen is how many of the platform's calls newLines has given.
	seen int
}

// newSite is a site whose author has linked and has turned the repository on.
func newSite(t *testing.T, st store.Store) *site {
	t.Helper()
	s := &site{t: t, st: st, db: records.New(st), hub: &hub{t: t}, chat: &chattest.Fake{}}
	if err := s.db.OpenFormat(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.db.PutLink(t.Context(), records.Link{GitHubUserID: wholeAuthor, GitHubLogin: "vibesquirrel",
		Chat: chat.User{Tenant: "T1", ID: "U42"}, Source: records.SourceSelf}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.CreatePersonRepo(t.Context(), records.PersonRepo{Person: wholeAuthor, Repository: wholeRepository,
		RepositoryName: "pullcue/sandbox", State: records.RepoOn, Filters: settings.DefaultFilters()}); err != nil {
		t.Fatal(err)
	}
	return s
}

// replica is one running copy of PullCue.
type replica struct {
	handler http.Handler
	catchUp *catchup.Runner
	looker  *catchup.Looker
	// stop stops the worker and the timers, and waits until they have.
	stop func()
}

// parts are what a copy uses in the place of the site's own, for a test to
// put something in between. The zero value changes nothing.
type parts struct {
	passes, worker store.Store
	sender         chat.Sender
	// noWorker is a copy whose worker does not run, and noTimer one that does not end
	// waits for labels, does not look at repositories and makes no rounds.
	noWorker, noTimer bool
}

// start starts a copy, wired as build does it.
func (s *site) start(name string, p parts) *replica {
	log := slog.New(slog.DiscardHandler)
	passDB, workerDB, sender := s.db, s.db, chat.Sender(s.chat)
	if p.passes != nil {
		passDB = records.New(p.passes)
	}
	if p.worker != nil {
		workerDB = records.New(p.worker)
	}
	if p.sender != nil {
		sender = p.sender
	}
	delivery := func(db *records.DB) *notify.Delivery {
		return notify.NewDelivery(notify.DeliveryDeps{Name: SlackDelivery, Records: db, Sender: sender, Directory: s.chat,
			Reactions: notify.Reactions{Approved: []string{"white_check_mark"}, ReReview: []string{"arrows_counterclockwise"}, Merged: []string{"tada"}, Closed: []string{"x"}},
			GitHubWeb: "https://github.com", Diagnose: func(context.Context) string { return "Slack answers and takes no messages" }, Now: time.Now, Log: log})
	}
	worker := queue.NewWorker(queue.Deps{Records: workerDB, Deliveries: []queue.Delivery{delivery(workerDB)}, Name: name, Now: time.Now, Log: log})
	passes := pass.NewRunner(pass.Deps{Records: passDB, GitHub: s.hub, Deliveries: []pass.Delivery{delivery(passDB)}, Settings: deliveries(passDB),
		Channels: SlackDelivery, Wake: worker.Wake, Now: time.Now, Log: log})
	allowances := poll.NewAllowances()
	looker := catchup.NewLooker(catchup.LookerDeps{Records: s.db, GitHub: s.hub, Passes: passes, Allowances: allowances, Now: time.Now, Log: log})
	poller := poll.NewPoller(poll.Deps{Records: s.db, GitHub: roundsHub{s.hub}, Passes: passes, Allowances: allowances, App: 1, Now: time.Now, Log: log})
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	if !p.noWorker {
		running.Go(func() { worker.Run(ctx) })
	}
	if !p.noTimer {
		running.Go(func() {
			for ctx.Err() == nil {
				_ = passes.WaitsOver(ctx)
				select {
				case <-ctx.Done():
				case <-time.After(pass.WaitInterval):
				}
			}
		})
		running.Go(startTimers(ctx, log, realTicker, []timer{{what: "look", interval: catchup.LookInterval, woken: looker.Woken(), first: looker.Run, next: looker.Run},
			{what: "poll", interval: poll.Interval, first: poller.Run, next: poller.Run}}))
	}
	return &replica{
		handler: githubapp.NewWebhooks(testSecret, receive(log, passDB, handleEvent(log, nil, passes), time.Now), log),
		catchUp: catchup.NewRunner(catchup.Deps{Records: passDB, GitHub: s.hub, Now: time.Now, Log: log, Wake: looker.Wake}),
		looker:  looker,
		stop:    func() { cancel(); running.Wait() },
	}
}

// newLines writes down what the platform was asked to do since the last time,
// for each destination in its order: the destination, what was done, and the first
// line that says what the message is about.
func (s *site) newLines() []string {
	calls := s.chat.Calls()
	var out []string
	for _, c := range calls[s.seen:] {
		to := "DM"
		if c.Op != chattest.OpDM && !strings.HasPrefix(string(c.Ref), "dm-") {
			to = c.Channel.ID
			if to == "" {
				to, _, _ = strings.Cut(string(c.Ref), "/")
			}
		}
		text, _, _ := strings.Cut(c.Message.PlainText(), "\n")
		switch c.Op {
		case chattest.OpDM:
			out = append(out, to+": "+text)
		case chattest.OpEdit, chattest.OpPost:
			what := string(c.Op)
			if card := c.Message.Card; card != nil && to != "DM" {
				what += " as " + string(card.Icon)
			}
			out = append(out, to+" "+what+": "+text)
		case chattest.OpReact:
			out = append(out, to+" reaction: "+c.Reaction)
		default:
			out = append(out, to+" "+string(c.Op)+": "+text)
		}
		if strings.Contains(c.Message.PlainText(), "This notification is late") {
			out[len(out)-1] += " (late)"
		}
	}
	s.seen = len(calls)
	slices.SortStableFunc(out, func(a, b string) int { return strings.Compare(destinationOf(a), destinationOf(b)) })
	return out
}

func destinationOf(line string) string { return line[:2] }

func (s *site) wantLines(when string, want ...string) {
	s.t.Helper()
	if got := s.newLines(); !slices.Equal(got, want) {
		s.t.Errorf("%s:\n%s\nwant:\n%s", when, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// wantDone checks that nothing is left to do: the queue is empty and no record owes
// an entry.
func (s *site) wantDone() {
	s.t.Helper()
	entries, damaged, err := s.db.Entries(s.t.Context())
	if err != nil || len(entries)+len(damaged) > 0 {
		s.t.Errorf("left in the queue: %+v, %v, %v", entries, damaged, err)
	}
	for number := range s.hub.prs {
		ref := wholeRef
		ref.Number = number
		if pr, _, err := s.db.PR(s.t.Context(), ref); err != nil || len(pr.Owed) > 0 {
			s.t.Errorf("the record of #%d owes %+v, %v", number, pr.Owed, err)
		}
	}
}

// post is what is recorded of the pull request's post in a channel.
func (s *site) post(channel string) records.Shown {
	s.t.Helper()
	shown, err := s.db.Shown(s.t.Context(), wholeRef, SlackDelivery, channel)
	if err != nil {
		s.t.Fatal(err)
	}
	return shown
}

// step is one thing that happens on GitHub: a change of the pull request, the
// webhook that reports it, and what PullCue then does.
type step struct {
	change func(*githubapp.PullRequest)
	hook   hook
	want   []string
}

// story is a pull request's, or what of it leads to some notifications.
type story struct {
	name string
	// rules are the channel rules, and setUp what else there is before it.
	rules []records.Rule
	setUp func(*testing.T, *site)
	steps []step
}

func wholeRule(channel string, team bool, approval, reReview, merge, closing records.Mode) records.Rule {
	r := records.Rule{Repositories: []records.RuleRepository{{ID: wholeRepository, Name: "pullcue/sandbox"}}, Channel: chat.Channel{ID: channel},
		OnApproval: approval, OnReReview: reReview, OnMerge: merge, OnClose: closing}
	if team {
		r.Team = &records.RuleTeam{ID: records.TeamID(wholeTesters.ID), Name: "pullcue/testers"}
	}
	return r
}

// skipping is a rule that also skips pull requests with a label.
func skipping(label string, r records.Rule) records.Rule {
	r.ExcludeLabels = []string{label}
	return r
}

// wholeReviewers are the IDs of the reviewers' accounts.
var wholeReviewers = map[string]int64{"alice": 11, "bob": 12, "carol": 13}

func wholeReview(login, id, state string, teams ...githubapp.Team) githubapp.Review {
	r := githubapp.Review{ID: id, ReviewerID: wholeReviewers[login], Login: login, State: state, URL: "https://github.com/pullcue/sandbox/pull/7#" + id}
	for _, t := range teams {
		r.Teams = append(r.Teams, t.ID)
	}
	return r
}

func setReviews(decision string, reviews ...githubapp.Review) func(*githubapp.PullRequest) {
	return func(pr *githubapp.PullRequest) { pr.ReviewDecision, pr.Reviews = decision, reviews }
}

func askTeam(pr *githubapp.PullRequest) {
	pr.RequestedTeams, pr.ReviewRequests = []githubapp.Team{wholeTesters}, 1
}

func mergeNow(pr *githubapp.PullRequest) {
	pr.State, pr.MergeSHA, pr.MergedAt, pr.ClosedAt = githubapp.PRMerged, wholeMerge, time.Now(), time.Now()
}

func closeNow(pr *githubapp.PullRequest) { pr.State, pr.ClosedAt = githubapp.PRClosed, time.Now() }

func reopen(pr *githubapp.PullRequest) { pr.State, pr.ClosedAt = githubapp.PROpen, time.Time{} }

func failCheck(name string, required bool) func(*githubapp.PullRequest) {
	return func(pr *githubapp.PullRequest) {
		pr.Checks = append(slices.Clone(pr.Checks), githubapp.Check{Name: name, Result: "FAILURE", Required: required})
	}
}

// The webhooks that more than one story has.
var (
	opened     = about("pull_request.opened", wholeNumber)
	teamAsked  = about("pull_request.review_requested.team", wholeNumber)
	reviewed   = hook{file: "pull_request_review.submitted"}
	dismissed  = hook{file: "pull_request_review.dismissed"}
	closing    = about("pull_request.closed", wholeNumber)
	merging    = about("pull_request.closed.merged", wholeNumber)
	reopening  = about("pull_request.reopened", wholeNumber)
	checkFails = hook{file: "check_run.completed.failure"}
	statusBad  = hook{"status", map[string]any{"sha": wholeHead}}
)

// runFails is the webhook of a workflow run on the merge commit that failed. It gets
// its times when it is sent.
var runFails = hook{"workflow_run.completed.failure", map[string]any{"workflow_run.head_sha": wholeMerge, "workflow_run.head_branch": "main",
	"workflow_run.name": "deploy"}}

const (
	approvedLine = "DM: PR 7 is fully approved!"
	allChecks    = "DM: Checks failed on PR 7"
)

// stories have every notification that docs/features.md describes.
var stories = []story{
	{name: "reviews complete", steps: []step{
		{nil, opened, nil},
		{setReviews(githubapp.ReviewApproved, wholeReview("alice", "R1", githubapp.ReviewApproved)), reviewed, []string{approvedLine}},
	}},
	{name: "changes requested", steps: []step{
		{nil, opened, nil},
		{setReviews(githubapp.ReviewChangesRequested, wholeReview("bob", "R1", githubapp.ReviewChangesRequested)), reviewed, []string{"DM: Changes requested on PR 7"}},
		{setReviews(githubapp.ReviewChangesRequested, wholeReview("bob", "R1", githubapp.ReviewChangesRequested), wholeReview("carol", "R2", githubapp.ReviewChangesRequested)),
			reviewed, []string{"DM: Changes requested on PR 7"}},
	}},
	{name: "checks failed", steps: []step{
		{nil, opened, nil},
		{failCheck("optional", false), checkFails, []string{allChecks}},
		{failCheck("test/status", false), statusBad, []string{"DM edit: Checks failed on PR 7"}},
	}, setUp: func(t *testing.T, s *site) {
		r, _, err := s.db.PersonRepo(t.Context(), wholeAuthor, wholeRepository)
		if err != nil {
			t.Fatal(err)
		}
		r.Filters.RequiredChecksOnly = false
		if _, err := s.db.PutPersonRepo(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "workflow failed after the merge", steps: []step{
		{nil, opened, nil},
		{mergeNow, merging, nil},
		{nil, runFails, []string{"DM: A workflow failed after PR 7 merged"}},
	}},
	{name: "the offer", steps: []step{
		{nil, opened, []string{"DM: Subscribe to repository pullcue/sandbox?"}},
		{setReviews(githubapp.ReviewApproved, wholeReview("alice", "R1", githubapp.ReviewApproved)), reviewed, nil},
	}, setUp: func(t *testing.T, s *site) {
		if err := s.db.DeletePersonRepo(t.Context(), wholeAuthor, wholeRepository); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "a channel told in replies", rules: []records.Rule{
		wholeRule("C1", true, records.ModeThread, records.ModeThread, records.ModeThread, records.ModeThread),
	}, steps: []step{
		{nil, opened, nil},
		{askTeam, teamAsked, []string{"C1 post as review-requested: PR 7  Add events"}},
		{setReviews(githubapp.ReviewRequired, wholeReview("alice", "R1", githubapp.ReviewApproved, wholeTesters)), reviewed,
			[]string{"C1 edit as approved: PR 7  Add events", "C1 reply: Approved by @alice for pullcue/testers"}},
		{func(pr *githubapp.PullRequest) {
			pr.Reviews, pr.Dismissed = nil, []githubapp.Review{wholeReview("alice", "R1", githubapp.ReviewDismissed, wholeTesters)}
		}, dismissed, []string{"C1 edit as review-requested: PR 7  Add events", "C1 reply: Another review is required from pullcue/testers"}},
		{setReviews(githubapp.ReviewApproved, wholeReview("carol", "R2", githubapp.ReviewApproved, wholeTesters, wholePayments)), reviewed,
			[]string{"C1 edit as approved: PR 7  Add events", "C1 reply: Approved by @carol for pullcue/testers", approvedLine}},
		{mergeNow, merging, []string{"C1 edit as merged: PR 7  Add events", "C1 reply: Merged into main"}},
	}},
	{name: "channels told by messages and reactions", rules: []records.Rule{
		wholeRule("C1", false, records.ModeMessage, records.ModeMessage, records.ModeMessage, records.ModeMessage),
		wholeRule("C2", false, records.ModeEmoji, records.ModeEmoji, records.ModeEmoji, records.ModeEmoji),
	}, steps: []step{
		{nil, opened, []string{"C1 post as review-requested: PR 7  Add events", "C2 post as review-requested: PR 7  Add events"}},
		{closeNow, closing, []string{"C1 edit as closed: PR 7  Add events", "C1 post: Closed without merging  ·  pullcue/sandbox #7  Add events",
			"C2 edit as closed: PR 7  Add events", "C2 reaction: x"}},
		{reopen, reopening, []string{"C1 edit as review-requested: PR 7  Add events", "C2 edit as review-requested: PR 7  Add events"}},
		{setReviews(githubapp.ReviewApproved, wholeReview("alice", "R1", githubapp.ReviewApproved)), reviewed,
			[]string{"C1 edit as approved: PR 7  Add events", "C1 post: Approved by @alice  ·  pullcue/sandbox #7  Add events",
				"C2 edit as approved: PR 7  Add events", "C2 reaction: white_check_mark", approvedLine}},
		{mergeNow, merging, []string{"C1 edit as merged: PR 7  Add events", "C1 post: Merged into main  ·  pullcue/sandbox #7  Add events",
			"C2 edit as merged: PR 7  Add events", "C2 reaction: tada"}},
	}},
	{name: "a channel whose rule skips labels", rules: []records.Rule{skipping("wip",
		wholeRule("C1", false, records.ModeThread, records.ModeThread, records.ModeThread, records.ModeThread))}, steps: []step{
		{func(pr *githubapp.PullRequest) { pr.ReadyAt = time.Now() }, opened, []string{"C1 post as review-requested: PR 7  Add events"}},
		{mergeNow, merging, []string{"C1 edit as merged: PR 7  Add events", "C1 reply: Merged into main"}},
	}},
	// A round would find the pull request before its webhook comes.
	{name: "a check that fails before the pull request", setUp: func(_ *testing.T, s *site) { s.hub.behind = true }, steps: []step{
		{failCheck("required", true), checkFails, nil},
		{nil, opened, []string{"DM: Required checks failed on PR 7"}},
	}},
}

// settled is how long after a webhook everyone has been told, a channel whose post
// waits for labels included.
const settled = router.LabelsWait + 3*pass.WaitInterval

// begin gives the site what the story has before it, and lets some rounds go by.
func (y story) begin(t *testing.T, s *site) {
	t.Helper()
	for _, r := range y.rules {
		if _, err := s.db.AddRule(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	if y.setUp != nil {
		y.setUp(t, s)
	}
	time.Sleep(25 * time.Minute)
}

// onEachStore runs a test in a bubble, on the in-memory store and on a bbolt file.
func onEachStore(t *testing.T, f func(t *testing.T, st store.Store)) {
	t.Helper()
	for name, url := range map[string]string{"memory": "mem:", "bbolt": "file:" + filepath.Join(t.TempDir(), "pullcue.db")} {
		t.Run(name, func(t *testing.T) {
			st, err := store.Open(t.Context(), url, store.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close() }()
			synctest.Test(t, func(t *testing.T) { f(t, st) })
		})
	}
}

// Every notification is sent once for its webhook, and nothing more when GitHub
// delivers the webhook again.
func TestWholeStories(t *testing.T) {
	for _, y := range stories {
		t.Run(y.name, func(t *testing.T) {
			onEachStore(t, func(t *testing.T, st store.Store) {
				s := newSite(t, st)
				c := s.start("a", parts{})
				defer c.stop()
				s.hub.to = c.handler
				y.begin(t, s)
				for i, x := range y.steps {
					s.hub.change(wholeNumber, x.change)
					guid, code := s.hub.send(x.hook)
					if code != http.StatusOK {
						t.Fatalf("step %d: answered %d", i, code)
					}
					time.Sleep(settled)
					s.wantLines(fmt.Sprintf("step %d, %s", i, x.hook.file), x.want...)
					s.hub.deliver(guid)
					time.Sleep(settled)
					s.wantLines(fmt.Sprintf("step %d again", i))
				}
				s.wantDone()
			})
		})
	}
}

// Each webhook reaches two copies of PullCue at the same moment, twice each. One
// that loses every race is answered 500, and is delivered again.
func TestWholeAtOnce(t *testing.T) {
	for _, y := range stories {
		t.Run(y.name, func(t *testing.T) {
			onEachStore(t, func(t *testing.T, st store.Store) {
				s := newSite(t, st)
				a, b := s.start("a", parts{}), s.start("b", parts{})
				defer a.stop()
				defer b.stop()
				y.begin(t, s)
				for i, x := range y.steps {
					s.hub.change(wholeNumber, x.change)
					body := x.hook.ended().body(t)
					var sent sync.WaitGroup
					for n := range 4 {
						to := []http.Handler{a.handler, b.handler}[n%2]
						sent.Go(func() {
							for {
								r := webhookRequest(x.hook.event(), body)
								r.Header.Set("X-GitHub-Delivery", fmt.Sprintf("guid-%d-%d", i, n))
								w := httptest.NewRecorder()
								if to.ServeHTTP(w, r); w.Code == http.StatusOK {
									return
								}
							}
						})
					}
					sent.Wait()
					time.Sleep(settled)
					s.wantLines(fmt.Sprintf("step %d, %s", i, x.hook.file), x.want...)
				}
				s.wantDone()
			})
		})
	}
}

var errStopped = errors.New("PullCue has stopped")

// mortal is the store of a copy that stops for good at one of its writes. The
// write is made first, or not.
type mortal struct {
	store.Store
	mu sync.Mutex
	// left is how many writes are made before the one that it stops at, and after
	// whether that one is made.
	left    int
	after   bool
	stopped bool
}

// write makes a write, or stops.
func (s *mortal) write(f func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return errStopped
	}
	if s.left > 0 {
		s.left--
		return f()
	}
	s.stopped = true
	if s.after {
		_ = f()
	}
	return errStopped
}

func (s *mortal) isStopped() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.stopped }

func (s *mortal) Put(ctx context.Context, r store.Record) (v store.Version, err error) {
	err = s.write(func() error { v, err = s.Store.Put(ctx, r); return err })
	return v, err
}

func (s *mortal) Create(ctx context.Context, r store.Record) (v store.Version, err error) {
	err = s.write(func() error { v, err = s.Store.Create(ctx, r); return err })
	return v, err
}

func (s *mortal) Delete(ctx context.Context, key string) error {
	return s.write(func() error { return s.Store.Delete(ctx, key) })
}

func (s *mortal) Get(ctx context.Context, key string) (store.Record, error) {
	if s.isStopped() {
		return store.Record{}, errStopped
	}
	return s.Store.Get(ctx, key)
}

func (s *mortal) List(ctx context.Context, prefix string) ([]store.Record, error) {
	if s.isStopped() {
		return nil, errStopped
	}
	return s.Store.List(ctx, prefix)
}

// A copy of PullCue stops at a write of a pass, for each write that the passes of
// each story make, before the write and after it. Another copy, whose worker runs
// all the time, handles the webhook when GitHub delivers it again. People are told
// what they would have been told without the stop.
func TestWholeStopAtEachWrite(t *testing.T) {
	stops := 0
	for _, y := range stories {
		t.Run(y.name, func(t *testing.T) {
			for _, after := range []bool{false, true} {
				for n := 0; ; n++ {
					dying := &mortal{left: n, after: after}
					synctest.Test(t, func(t *testing.T) {
						s := newSite(t, store.NewMemory())
						dying.Store = s.st
						a, b := s.start("a", parts{passes: dying, noWorker: true}), s.start("b", parts{})
						defer a.stop()
						defer b.stop()
						s.hub.to = a.handler
						y.begin(t, s)
						for i, x := range y.steps {
							when := fmt.Sprintf("stopped after %d writes, that one made %v: step %d, %s", n, after, i, x.hook.file)
							s.hub.change(wholeNumber, x.change)
							guid, code := s.hub.send(x.hook)
							if code != http.StatusOK {
								if !dying.isStopped() {
									t.Errorf("%s: answered %d", when, code)
								}
								s.hub.to = b.handler
								time.Sleep(20 * time.Second)
								if code := s.hub.deliver(guid); code != http.StatusOK {
									t.Errorf("%s: answered %d the second time", when, code)
								}
							}
							time.Sleep(settled)
							s.wantLines(when, x.want...)
						}
						s.wantDone()
					})
					if !dying.isStopped() {
						break
					}
					stops++
				}
			}
		})
	}
	t.Logf("%d stops", stops)
	if stops < 100 {
		t.Errorf("only %d stops, want one for each write of each story", stops)
	}
}

// While Slack takes no messages GitHub is answered 200. Once Slack does, each
// destination is told what is still true, in order and once.
func TestWholeWhileSlackFails(t *testing.T) {
	for _, tt := range []struct {
		story string
		// during is how many of the story's steps come while Slack fails.
		during int
		want   []string
	}{
		{"reviews complete", 2, []string{approvedLine}},
		{"changes requested", 3, []string{"DM: Changes requested on PR 7", "DM: Changes requested on PR 7"}},
		// Both checks are in the one DM.
		{"checks failed", 3, []string{allChecks}},
		{"workflow failed after the merge", 3, []string{"DM: A workflow failed after PR 7 merged"}},
		{"the offer", 2, []string{"DM: Subscribe to repository pullcue/sandbox?"}},
		// The post shows the pull request as it is. The team's first approval and the
		// dismissal are no longer true.
		{"a channel told in replies", 5, []string{"C1 post as approved: PR 7  Add events", "C1 reply: Approved by @carol for pullcue/testers", approvedLine}},
		// A pull request that has merged by then is not posted.
		{"a channel told in replies", 6, nil},
		{"channels told by messages and reactions", 1, []string{"C1 post as review-requested: PR 7  Add events", "C2 post as review-requested: PR 7  Add events"}},
		{"a check that fails before the pull request", 2, []string{"DM: Required checks failed on PR 7"}},
	} {
		y := stories[slices.IndexFunc(stories, func(y story) bool { return y.name == tt.story })]
		t.Run(fmt.Sprintf("%s, %d steps", y.name, tt.during), func(t *testing.T) {
			onEachStore(t, func(t *testing.T, st store.Store) {
				s := newSite(t, st)
				c := s.start("a", parts{})
				defer c.stop()
				s.hub.to = c.handler
				y.begin(t, s)
				s.chat.Fail(chattest.ErrRetryable)
				for i, x := range y.steps {
					if i == tt.during {
						s.wantLines("while Slack fails")
						s.chat.Fail(nil)
						time.Sleep(15 * time.Minute)
						s.wantLines("once Slack works", tt.want...)
					}
					s.hub.change(wholeNumber, x.change)
					if _, code := s.hub.send(x.hook); code != http.StatusOK {
						t.Errorf("step %d: answered %d while Slack fails", i, code)
					}
					time.Sleep(time.Minute)
					if i >= tt.during {
						s.wantLines(fmt.Sprintf("step %d, with Slack working", i), x.want...)
					}
				}
				if tt.during == len(y.steps) {
					s.wantLines("while Slack fails")
					s.chat.Fail(nil)
					time.Sleep(15 * time.Minute)
					s.wantLines("once Slack works", tt.want...)
				}
				s.wantDone()
			})
		})
	}
}

// happening is what happens on GitHub while PullCue is down: a change of a pull
// request, by its number, and its webhook. The number is 0 if it is not about one.
type happening struct {
	number int
	change func(*githubapp.PullRequest)
	hook   hook
}

// goDown posts pull request 7 in both channels, and stops PullCue for a time.
func goDown(t *testing.T, s *site, down time.Duration, during []happening) {
	t.Helper()
	for _, channel := range []string{"C1", "C2"} {
		if _, err := s.db.AddRule(t.Context(), wholeRule(channel, false, records.ModeThread, records.ModeThread, records.ModeThread, records.ModeThread)); err != nil {
			t.Fatal(err)
		}
	}
	c := s.start("a", parts{})
	if err := c.catchUp.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.hub.to = c.handler
	s.hub.change(wholeNumber, nil)
	s.hub.send(opened)
	time.Sleep(time.Minute)
	s.wantLines("before the outage", "C1 post as review-requested: PR 7  Add events", "C2 post as review-requested: PR 7  Add events")

	s.hub.to = nil
	c.stop()
	for _, x := range during {
		if x.number != 0 {
			s.hub.change(x.number, x.change)
		}
		if _, code := s.hub.send(x.hook); code == http.StatusOK {
			t.Error("a webhook was taken during the outage")
		}
		time.Sleep(time.Minute)
	}
	time.Sleep(down)
}

// runOutage has PullCue go down for a time, and starts it again. Catch-up has the
// repository looked at, the one webhook that it asks for arrives, and a quarter of an
// hour goes by. It returns the copy that runs.
func runOutage(t *testing.T, s *site, down time.Duration, during []happening) (c *replica) {
	t.Helper()
	goDown(t, s, down, during)
	c = s.start("b", parts{})
	s.hub.to = c.handler
	before := len(s.hub.log())
	if err := c.catchUp.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(15 * time.Minute)
	s.wantLooked("after the outage")
	if again := s.hub.log()[before:]; len(again) != 1 || !again[0].Redelivery || !again[0].OK() {
		t.Errorf("GitHub sent %+v again, want one webhook, which proves the endpoint", again)
	}
	return c
}

// duringOutage is a pull request that is approved and merges, and two that open.
var duringOutage = []happening{
	{wholeNumber, setReviews(githubapp.ReviewApproved, wholeReview("alice", "R1", githubapp.ReviewApproved)), reviewed},
	{8, nil, about("pull_request.opened", 8)},
	{9, nil, about("pull_request.opened", 9)},
	{8, setReviews(githubapp.ReviewChangesRequested, wholeReview("bob", "R2", githubapp.ReviewChangesRequested)),
		hook{"pull_request_review.submitted", map[string]any{"pull_request.number": 8}}},
	{wholeNumber, mergeNow, merging},
}

// Branches whose builds fail, and pull requests that are opened on them 40 minutes
// later, with nothing wrong. The author is told of each at once, and of no outage.
func TestWholeFailuresFromBefore(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		c := s.start("a", parts{})
		defer c.stop()
		s.hub.to = c.handler
		for n := 8; n < 10; n++ {
			s.hub.send(hook{checkFails.file, map[string]any{"check_run.head_sha": fmt.Sprintf("%040d", n)}})
		}
		time.Sleep(40 * time.Minute)
		s.wantLines("with no pull request")
		for n := 8; n < 10; n++ {
			s.hub.change(n, failCheck("required", true))
			s.hub.send(about("pull_request.opened", n))
		}
		time.Sleep(10 * time.Second)
		s.wantLines("once they are opened", "DM: Required checks failed on PR 8", "DM: Required checks failed on PR 9")
		s.wantDone()
	})
}

// channelList is the first line of a channel's list.
const channelList = "PullCue is catching up, the following is a condensed list of updates:"

// sortedLines gives texts with the lines of each in order. The pull requests of a
// list come in the order in which their webhooks were handled.
func sortedLines(texts []string) []string {
	var out []string
	for _, text := range texts {
		lines := strings.Split(text, "\n")
		slices.Sort(lines)
		out = append(out, strings.Join(lines, "\n"))
	}
	return out
}

// wantLists checks that everyone was told once of what happened during duringOutage, if
// PullCue was down for more than 30 minutes, and of nothing else.
func (s *site) wantLists() {
	s.t.Helper()
	s.wantLines("after the outage",
		"C1 edit as merged: PR 7  Add events", "C1 post: "+channelList,
		"C2 edit as merged: PR 7  Add events", "C2 post: "+channelList,
		"DM: Changes requested on PR 8 (late)")
	var lists []string
	for _, c := range s.chat.CallsOf(chattest.OpPost) {
		if text := c.Message.PlainText(); strings.HasPrefix(text, channelList) {
			lists = append(lists, strings.TrimPrefix(text, channelList))
		}
	}
	if want := "\n\n• [Merged] PR 7 Add events\n• [Open] PR 8 Add events\n• [Open] PR 9 Add events"; !slices.Equal(sortedLines(lists), sortedLines([]string{want, want})) {
		s.t.Errorf("the lists are %q", lists)
	}
}

// After an outage of more than 30 minutes, everyone who missed something gets one
// message about all of it. The posts that are there are brought up to date. What
// happens afterwards is told as ever, for a pull request that is only in a list in
// the list's thread.
func TestWholeLongOutage(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		c := runOutage(t, s, time.Hour, duringOutage)
		defer c.stop()
		s.wantLists()
		if left := keys(t, st, "retries/"); len(left) != 0 {
			t.Errorf("the records of webhooks that have come are left: %v", left)
		}
		s.wantDone()

		s.hub.change(9, setReviews(githubapp.ReviewApproved, wholeReview("alice", "R3", githubapp.ReviewApproved)))
		s.hub.send(hook{"pull_request_review.submitted", map[string]any{"pull_request.number": 9}})
		s.hub.change(10, nil)
		s.hub.send(about("pull_request.opened", 10))
		time.Sleep(time.Minute)
		// Pull request 9 is only in the lists.
		got := s.newLines()
		slices.Sort(got)
		reply := " reply: Approved by @alice  ·  pullcue/sandbox #9  Add events"
		if want := []string{"C1 post as review-requested: PR 10  Add events", "C1" + reply, "C2 post as review-requested: PR 10  Add events", "C2" + reply, "DM: PR 9 is fully approved!"}; !slices.Equal(got, want) {
			t.Errorf("in time:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		s.wantDone()
	})
}

// After an outage in which the repository was taken out of the installation and given back,
// two copies that start at once both ask for the webhook of the removal. It arrives twice,
// and the second time there is no record that it was asked for.
func TestWholeRemovalThatArrivesTwice(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		goDown(t, s, time.Hour, slices.Concat([]happening{takenOut, givenBack}, duringOutage))
		missed := s.hub.log()
		c := s.start("b", parts{})
		defer c.stop()
		s.hub.to = c.handler
		if err := c.catchUp.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		// The other copy's request, a moment later.
		time.Sleep(time.Second)
		for _, a := range missed {
			if a.Action == "removed" {
				if err := s.hub.Redeliver(t.Context(), a.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
		time.Sleep(15 * time.Minute)
		s.wantLooked("after the outage")
		if n := s.hub.removalsAgain(); n != 2 {
			t.Errorf("the removal arrived %d times, want twice", n)
		}
		s.wantLists()
		s.wantQuietPush()
	})
}

// The outage ends in other ways than with one start of PullCue that GitHub reaches. The
// same is told, once.
func TestWholeOtherEndsOfAnOutage(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, s *site) (stop func()){
		"two copies start at once": func(t *testing.T, s *site) func() {
			b, c := s.start("b", parts{}), s.start("c", parts{})
			s.hub.to = b.handler
			var passes sync.WaitGroup
			for _, x := range []*replica{b, c} {
				passes.Go(func() {
					if err := x.catchUp.Pass(t.Context()); err != nil {
						t.Error(err)
					}
				})
			}
			passes.Wait()
			return func() { b.stop(); c.stop() }
		},
		// PullCue can ask GitHub, and what GitHub sends does not arrive.
		"GitHub does not reach PullCue": func(t *testing.T, s *site) func() {
			c := s.start("b", parts{})
			if err := c.catchUp.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			return c.stop
		},
		// The build before asked for every webhook, and was stopped for the upgrade.
		"an upgrade in the middle of a catch-up": func(t *testing.T, s *site) func() {
			now := time.Now()
			for _, a := range s.hub.log() {
				if a.OK() {
					continue
				}
				if _, err := s.db.FirstRetry(t.Context(), a.GUID, a.DeliveredAt, now, now.Add(catchup.RetryRecordLife)); err != nil {
					t.Fatal(err)
				}
				if err := s.hub.Redeliver(t.Context(), a.ID); err != nil {
					t.Fatal(err)
				}
			}
			c := s.start("b", parts{})
			s.hub.to = c.handler
			if err := c.catchUp.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			return c.stop
		},
	} {
		t.Run(name, func(t *testing.T) {
			onEachStore(t, func(t *testing.T, st store.Store) {
				s := newSite(t, st)
				goDown(t, s, time.Hour, duringOutage)
				defer end(t, s)()
				time.Sleep(15 * time.Minute)
				s.wantLooked("after the outage")
				s.wantLists()
				time.Sleep(time.Hour)
				s.wantLines("an hour later")
				s.wantDone()
			})
		})
	}
}

// wantEach checks that everyone was told once of what happened during duringOutage, if
// PullCue was down for less than 30 minutes, and of nothing else.
func (s *site) wantEach() {
	s.t.Helper()
	channel := func(id string) []string {
		return []string{id + " edit as merged: PR 7  Add events", id + " post as review-requested: PR 8  Add events",
			id + " post as review-requested: PR 9  Add events", id + " reply: Merged into main"}
	}
	s.wantAll("after the outage", slices.Concat(channel("C1"), channel("C2"), []string{"DM: Changes requested on PR 8"}))
}

// After a shorter outage, everything that is still true is told as ever.
func TestWholeShortOutage(t *testing.T) {
	onEachStore(t, func(t *testing.T, st store.Store) {
		s := newSite(t, st)
		c := runOutage(t, s, 15*time.Minute, duringOutage)
		defer c.stop()
		s.wantEach()
		s.wantDone()
	})
}

// takenOut and givenBack are a removal of the repository from the installation, and its
// return.
var (
	takenOut  = happening{hook: hook{removal, nil}}
	givenBack = happening{hook: hook{removal, map[string]any{"action": "added", "repositories_added": []any{map[string]any{"id": wholeRepository}}, "repositories_removed": []any{}}}}
)

const removal = "installation_repositories.removed.unverified"

// removalsAgain counts the webhooks of removals that GitHub sent again and PullCue took.
func (h *hub) removalsAgain() (n int) {
	for _, a := range h.log() {
		if a.Redelivery && a.OK() && a.Action == "removed" {
			n++
		}
	}
	return n
}

// wantQuietPush checks that a push to the pull requests that opened during duringOutage
// leads to nothing.
func (s *site) wantQuietPush() {
	s.t.Helper()
	for _, number := range []int{8, 9} {
		s.hub.change(number, func(pr *githubapp.PullRequest) { pr.HeadSHA = fmt.Sprintf("%040d", 100+number) })
		s.hub.send(about("pull_request.synchronize", number))
	}
	time.Sleep(15 * time.Minute)
	s.wantLines("after the next push")
	s.wantDone()
}

// The repository is taken out of the installation and given back while PullCue is down,
// in either order. The webhook of the removal arrives in the middle of the look or after
// it.
func TestWholeRemovalDuringAnOutage(t *testing.T) {
	for _, tt := range []struct {
		name   string
		during []happening
		// removals is how many webhooks say that the repository was taken out.
		removals int
		gone     bool
	}{
		{"given back before anything happens", slices.Concat([]happening{takenOut, givenBack}, duringOutage), 1, false},
		{"given back at the end", slices.Concat(duringOutage, []happening{takenOut, givenBack}), 1, false},
		{"gone", slices.Concat(duringOutage, []happening{takenOut}), 1, true},
		{"given back, and then gone", slices.Concat([]happening{takenOut, givenBack}, duringOutage, []happening{takenOut}), 2, true},
	} {
		for down, wantTold := range map[time.Duration]func(*site){time.Hour: (*site).wantLists, 15 * time.Minute: (*site).wantEach} {
			for what, read := range map[string]time.Duration{"fast": 0, "slow": 10 * time.Second} {
				t.Run(fmt.Sprintf("%s, down for %v, a %s look", tt.name, down, what), func(t *testing.T) {
					onEachStore(t, func(t *testing.T, st store.Store) {
						s := newSite(t, st)
						goDown(t, s, down, tt.during)
						s.hub.takenOut = tt.gone
						s.hub.pause = func() { time.Sleep(read) }
						c := s.start("b", parts{})
						defer c.stop()
						s.hub.to = c.handler
						if err := c.catchUp.Pass(t.Context()); err != nil {
							t.Fatal(err)
						}
						time.Sleep(3 * time.Second)
						if _, waits := lookOf(t, s.db); waits != (read > 0 && !tt.gone) {
							t.Errorf("once the removal has arrived the look goes on: %v", waits)
						}
						time.Sleep(15 * time.Minute)
						s.wantLooked("after the outage")
						again := s.hub.removalsAgain()
						// The look asks, and so does the first removal. A second one that comes
						// after it finds no record, and does not.
						if again != tt.removals || s.hub.asked < 2 || s.hub.asked > 1+tt.removals {
							t.Errorf("%d removals arrived, want %d, and GitHub was asked %d times who covers the repository", again, tt.removals, s.hub.asked)
						}

						if tt.gone {
							s.wantLines("after the outage")
							for _, prefix := range []string{"prs/", "shown/", "heads/", "looks/"} {
								if left := keys(t, st, prefix); len(left) != 0 {
									t.Errorf("left of the repository: %v", left)
								}
							}
							s.wantDone()
							return
						}
						wantTold(s)
						s.wantQuietPush()
					})
				})
			}
		}
	}
}
