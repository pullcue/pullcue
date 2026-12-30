// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

// The people, the places and the repository of the tests.
const (
	inst    records.InstallationID = 7
	repo    records.RepositoryID   = 100
	sarah   records.GitHubUserID   = 42
	team    records.TeamID         = 9
	channel                        = "C1"
	dm                             = "T1/U42"
	fake    records.DeliveryName   = "fake"
)

// told is one job as a recorder was handed it, and when.
type told struct {
	at  time.Time
	job Job
}

// events gives the job's entries as "<level> <PR number> <event key>", with an
// exclamation mark for one that is only an update.
func (j told) events() string {
	var out []string
	for _, it := range j.job.Items {
		s := fmt.Sprintf("%d:%s", it.Entry.PR.Number, it.key)
		if it.key == "" {
			s = fmt.Sprintf("%d:%s", it.Entry.PR.Number, it.Entry.Event)
		}
		if it.Level != Tell {
			s += "!"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

// recorder is a Delivery that records what it is given. It takes everything
// unless answer says otherwise.
type recorder struct {
	name records.DeliveryName
	db   *records.DB

	mu sync.Mutex
	// answer changes the result of a job, if it is set. It is called without the
	// lock.
	answer    answer
	reach     map[records.GitHubUserID]string
	jobs      []told
	diagnosed []time.Time
	refs      int
	// thinks is how long it takes to say what is wrong.
	thinks time.Duration
}

type answer func(ctx context.Context, job Job, res Result) Result

// answers sets what the recorder makes of the jobs from here on.
func (r *recorder) answers(a answer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = a
}

func newRecorder(db *records.DB, name records.DeliveryName) *recorder {
	return &recorder{name: name, db: db, reach: map[records.GitHubUserID]string{sarah: dm}}
}

// reaches has the recorder send an account's notifications to a destination.
func (r *recorder) reaches(id records.GitHubUserID, to string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reach[id] = to
}

// asked is when the recorder was asked what is wrong.
func (r *recorder) asked() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.diagnosed)
}

func (r *recorder) Name() records.DeliveryName { return r.name }

func (r *recorder) Destination(_ context.Context, id records.GitHubUserID) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	to, ok := r.reach[id]
	return to, ok, nil
}

func (r *recorder) Diagnose(context.Context) string {
	time.Sleep(r.thinks)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.diagnosed = append(r.diagnosed, time.Now())
	return "it is down"
}

func (r *recorder) Handle(ctx context.Context, job Job) Result {
	r.mu.Lock()
	r.jobs = append(r.jobs, told{at: time.Now(), job: job})
	r.refs++
	ref, change := fmt.Sprintf("m%d", r.refs), r.answer
	r.mu.Unlock()
	res := takeAll(job, ref)
	if change != nil {
		res = change(ctx, job, res)
	}
	for i, it := range job.Items {
		if it.Entry.Event == records.EventOffer && !res.Again && res.Items[i].Outcome == Told {
			if err := noteOffer(ctx, r.db, it.Entry, ref); err != nil {
				return failAll(job, err.Error())
			}
		}
	}
	return res
}

// takeAll is the result of a job that a service took whole, as the message ref.
func takeAll(job Job, ref string) Result {
	var res Result
	for _, it := range job.Items {
		r := ItemResult{Notes: it.Notes, State: it.Shows}
		if it.Shows != "" && it.Shows != it.State {
			r.State = it.State
			res.Reached = true
		}
		if it.Level == Tell {
			r.Outcome, res.Reached, res.Sent = Told, true, true
			if it.Entry.Event == records.EventNeedsReview {
				r.State = it.State
				r.Notes = map[string]string{"post": ref}
			}
		}
		res.Items = append(res.Items, r)
	}
	return res
}

// noteOffer writes an offer's message to the person's record for the repository.
func noteOffer(ctx context.Context, db *records.DB, e records.Entry, ref string) error {
	pr, _, err := db.PersonRepo(ctx, e.Account, e.PR.Repository)
	if err != nil {
		return err
	}
	pr.Offer = chat.MessageRef(ref)
	_, err = db.PutPersonRepo(ctx, pr)
	return err
}

// unchanged is a result in which nothing was done.
func unchanged(job Job) Result {
	var res Result
	for _, it := range job.Items {
		res.Items = append(res.Items, ItemResult{Notes: it.Notes, State: it.Shows})
	}
	return res
}

// failAll is the result of a job that the service did not take.
func failAll(job Job, why string) Result {
	res := unchanged(job)
	res.Again, res.Why = true, why
	return res
}

// refuseAll is the result of a job that the service refused.
func refuseAll(job Job, why string) Result {
	res := unchanged(job)
	for i := range res.Items {
		res.Items[i].Outcome, res.Items[i].Why = Refused, why
	}
	return res
}

// fixture is a store with a recorder and any number of workers, in a synctest
// bubble.
type fixture struct {
	t   *testing.T
	s   store.Store
	db  *records.DB
	rec *recorder
	// saved is the last time an entry was given, which only goes forward.
	saved time.Time
	// behind is what the workers ask whether PullCue is behind. If it is nil they do not.
	behind func(before time.Time) (bool, error)
}

func newFixture(t *testing.T, s store.Store) *fixture {
	db := records.New(s)
	return &fixture{t: t, s: s, db: db, rec: newRecorder(db, fake)}
}

// scenario runs a test in a bubble with a fixture.
func scenario(t *testing.T, s store.Store, f func(fx *fixture)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { f(newFixture(t, s)) })
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// worker makes a copy's worker over the fixture's store. Waits have no random
// part.
func (fx *fixture) worker(name string, more ...Delivery) *Worker {
	d := Deps{Records: fx.db, Deliveries: append([]Delivery{fx.rec}, more...), Name: name, Now: time.Now, Log: slog.New(slog.DiscardHandler)}
	if fx.behind != nil {
		d.Behind = func(_ context.Context, before time.Time) (bool, error) { return fx.behind(before) }
	}
	w := NewWorker(d)
	w.extra = func(time.Duration) time.Duration { return 0 }
	return w
}

// start runs a worker until the test ends or stop is called, which waits for it.
func (fx *fixture) start(w *Worker) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	stop = func() { cancel(); <-done }
	fx.t.Cleanup(stop)
	return stop
}

// wait lets time pass, and then everything that is due happen.
func (fx *fixture) wait(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func ref(n int) records.PRRef { return records.PRRef{Installation: inst, Repository: repo, Number: n} }

// pr saves the record of an open pull request of sarah's, changed by change.
func (fx *fixture) pr(n int, change func(*records.PullRequest)) records.PullRequest {
	fx.t.Helper()
	pr, found, err := fx.db.PR(context.Background(), ref(n))
	must(fx.t, err)
	if !found {
		pr = records.PullRequest{Ref: ref(n), Repository: "acme/api", Title: fmt.Sprintf("PR %d", n), State: records.PROpen, AuthorID: sarah,
			AuthorLogin: "sarah", HeadSHA: "aaa", Life: "life1", Saved: time.Now()}
	}
	if change != nil {
		change(&pr)
	}
	pr, err = fx.db.SavePR(context.Background(), pr)
	must(fx.t, err)
	return pr
}

// rule adds a rule for the channel, and returns its number.
func (fx *fixture) rule(change func(*records.Rule)) int {
	fx.t.Helper()
	r := records.Rule{Repositories: []records.RuleRepository{{ID: repo, Name: "acme/api"}}, Channel: chat.Channel{ID: channel}}
	if change != nil {
		change(&r)
	}
	r, err := fx.db.AddRule(context.Background(), r)
	must(fx.t, err)
	return r.Number
}

// subscribe gives sarah every notification about the repository on a delivery.
func (fx *fixture) subscribe(names ...records.DeliveryName) {
	fx.t.Helper()
	p := records.Person{ID: sarah, Login: "sarah", Deliveries: map[records.DeliveryName]records.PersonDelivery{}}
	for _, name := range names {
		boxes := records.Boxes{}
		for _, k := range settings.Kinds() {
			boxes[k] = true
		}
		p.Deliveries[name] = records.PersonDelivery{Defaults: boxes}
	}
	_, err := fx.db.CreatePerson(context.Background(), p)
	must(fx.t, err)
	_, err = fx.db.CreatePersonRepo(context.Background(), records.PersonRepo{Person: sarah, Repository: repo, State: records.RepoOn})
	must(fx.t, err)
}

func (fx *fixture) changeRepo(change func(*records.PersonRepo)) {
	fx.t.Helper()
	r, _, err := fx.db.PersonRepo(context.Background(), sarah, repo)
	must(fx.t, err)
	change(&r)
	_, err = fx.db.PutPersonRepo(context.Background(), r)
	must(fx.t, err)
}

// place gives an entry its place and its times, in the order it is called. The
// event took place now, and age ago if it is given.
func (fx *fixture) place(e records.Entry, d records.DeliveryName, to string, pr int, age ...time.Duration) records.Entry {
	now := time.Now().UTC().Truncate(time.Millisecond)
	if !now.After(fx.saved) {
		now = fx.saved.Add(time.Millisecond)
	}
	fx.saved = now
	e.QueuePlace = records.QueuePlace{Delivery: d, Destination: to, Saved: now, PR: ref(pr)}
	e.Queued, e.Happened = time.Now().UTC(), time.Now().UTC()
	if len(age) > 0 {
		e.Happened = e.Happened.Add(-age[0])
	}
	if e.Life == "" {
		e.Life = "life1"
	}
	return e
}

// forChannel is an entry for the channel, and forSarah one for sarah's DMs.
func (fx *fixture) forChannel(pr int, ev records.Event, key string, rule int, age ...time.Duration) records.Entry {
	return fx.place(records.Entry{Event: ev, Key: key, Rule: rule}, fake, channel, pr, age...)
}

func (fx *fixture) forSarah(pr int, e records.Entry, age ...time.Duration) records.Entry {
	e.Account = sarah
	return fx.place(e, fake, dm, pr, age...)
}

// run is an entry for a workflow run that failed, which stays true.
func run(id int64) records.Entry {
	return records.Entry{Event: records.EventWorkflowFailed, Key: records.WorkflowFailedKey(id), Run: id}
}

func (fx *fixture) queue(entries ...records.Entry) {
	fx.t.Helper()
	for _, e := range entries {
		must(fx.t, fx.db.Queue(context.Background(), e))
	}
}

// jobs gives the jobs that the recorder was handed since the last call of told.
func (fx *fixture) jobs() []told {
	fx.rec.mu.Lock()
	defer fx.rec.mu.Unlock()
	return slices.Clone(fx.rec.jobs)
}

// told gives the jobs that the recorder was handed since the last call.
func (fx *fixture) told() []string { return fx.rec.take() }

func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []string{}
	for _, j := range r.jobs {
		out = append(out, j.events())
	}
	r.jobs = nil
	return out
}

// want checks what was told since the last check, one text for each job.
func (fx *fixture) want(what string, jobs ...string) {
	fx.t.Helper()
	if got := fx.told(); !slices.Equal(got, jobs) {
		fx.t.Errorf("%s: told %q, want %q", what, got, jobs)
	}
}

// left checks how many entries are in the queue.
func (fx *fixture) left(n int) {
	fx.t.Helper()
	got, _, err := fx.db.Entries(context.Background())
	must(fx.t, err)
	if len(got) != n {
		fx.t.Errorf("%d entries left in the queue, want %d: %+v", len(got), n, got)
	}
}

func (fx *fixture) shown(pr int, d records.DeliveryName, to string) records.Shown {
	fx.t.Helper()
	s, err := fx.db.Shown(context.Background(), ref(pr), d, to)
	must(fx.t, err)
	return s
}

// setDest changes a destination's record.
func (fx *fixture) setDest(to string, change func(d *records.Dest)) {
	fx.t.Helper()
	d := fx.dest(to)
	change(&d)
	_, err := fx.db.SaveDest(context.Background(), d, time.Now().Add(destLife))
	must(fx.t, err)
}

func (fx *fixture) dest(to string) records.Dest {
	fx.t.Helper()
	d, err := fx.db.Dest(context.Background(), fake, to)
	must(fx.t, err)
	return d
}
