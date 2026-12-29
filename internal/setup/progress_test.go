// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// fakeProgress stands in for the record in the data store. It keeps the
// document, so that what it gives shares nothing with what it was given.
type fakeProgress struct {
	mu    sync.Mutex
	doc   []byte
	at    time.Time
	saves int
	// readErr and saveErr are the errors to answer with instead.
	readErr, saveErr error
	// hold, if it is set, is called before each write, however long the write
	// may take. writing is how many writes are under way.
	hold    func()
	writing int
}

func (f *fakeProgress) SetupProgress(ctx context.Context, _ time.Time) (p records.SetupProgress, found bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := errors.Join(f.readErr, bounded(ctx)); err != nil || f.doc == nil {
		return p, false, err
	}
	err = json.Unmarshal(f.doc, &p)
	return p, true, err
}

func (f *fakeProgress) PutSetupProgress(ctx context.Context, p records.SetupProgress, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writing++; f.writing > 1 {
		return errors.New("two writes at once")
	}
	defer func() { f.writing-- }()
	if hold := f.hold; hold != nil {
		f.mu.Unlock()
		hold()
		f.mu.Lock()
	}
	if err := errors.Join(f.saveErr, bounded(ctx)); err != nil {
		return err
	}
	doc, err := json.Marshal(p)
	f.doc, f.at = doc, now
	f.saves++
	return err
}

// bounded is an error unless ctx has a time limit and has not ended.
func bounded(ctx context.Context) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("a call to the store with no time limit")
	}
	return ctx.Err()
}

func (f *fakeProgress) set(do func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	do()
}

// store is a data store that is open and holds f.
func (f *fakeProgress) store() Store {
	return Store{Name: testFile, Open: func(context.Context) (Progress, error) { return f, nil }}
}

// holding is a record that holds p.
func holding(t *testing.T, p records.SetupProgress) *fakeProgress {
	t.Helper()
	doc, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeProgress{doc: doc}
}

// kept is what the record holds.
func (f *fakeProgress) kept(t *testing.T) (p records.SetupProgress) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := json.Unmarshal(f.doc, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// holds checks that the record holds want, written at the time at.
func (f *fakeProgress) holds(t *testing.T, after string, want records.SetupProgress, at time.Time) {
	t.Helper()
	got := f.kept(t)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("after %s, the record is\n%s\nwant\n%s", after, asJSON(t, got), asJSON(t, want))
	}
	if !f.at.Equal(at) {
		t.Errorf("after %s, the record was last written at %v, want %v", after, f.at, at)
	}
}

func asJSON(t *testing.T, p records.SetupProgress) string {
	t.Helper()
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// keptWizard is a wizard, signed in, with neither half set up, against the
// stand-ins for GitHub and Slack and with the data store.
func keptWizard(t *testing.T, gh *fakeGitHub, sl *fakeSlack, st Store) (*Wizard, *clock, *syncBuffer, *http.Cookie) {
	t.Helper()
	d := flowDeps(gh)
	d.SlackAPI, d.SlackSpec, d.Store = sl.srv.URL+"/api/", slackapp.CurrentSpec(), st
	w, clk, logs := newWizard(t, d)
	return w, clk, logs, signIn(t, w)
}

// slackKept is a Slack half as an earlier run left it, and gitHubKept a
// GitHub half.
var (
	earlier   = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	slackKept = records.SetupProgress{SlackApp: &records.SetupSlackApp{ID: "A9", Workspace: "earlier", CreatedAt: earlier}}
	nine      = 9

	gitHubKept = records.SetupProgress{
		GitHubApp: &records.SetupGitHubApp{ID: 99, Name: "PullCue earlier", Slug: "pullcue-earlier", Owner: "acme", CreatedAt: earlier,
			Installs: []records.SetupInstall{{Login: "acme", Repositories: &nine}}, CheckedAt: earlier},
		UncheckedInstallAt: earlier.Add(time.Hour),
	}
)

// Each thing done in the GitHub half changes the record as it should, at the
// wizard's time, and leaves the Slack half as it was read.
func TestProgressOfGitHub(t *testing.T) {
	gh, rec := newFakeGitHub(t), holding(t, slackKept)
	w, clk, logs, c := keptWizard(t, gh, newFakeSlack(t), rec.store())
	want := slackKept
	step := func(after string, do func()) {
		t.Helper()
		// A time of the wizard's own, in another zone than the one kept.
		clk.t = clk.t.Add(time.Minute).In(time.FixedZone("", 5*3600))
		do()
		rec.holds(t, after, want, clk.t)
	}

	step("an installation that cannot be checked", func() {
		want.UncheckedInstallAt = clk.t.UTC()
		installedGet(w, c)
	})
	step("creating the app", func() {
		want.GitHubApp = &records.SetupGitHubApp{ID: 101, Name: "PullCue acme", Slug: "pullcue-acme", Owner: "acme", CreatedAt: clk.t.UTC()}
		want.UncheckedInstallAt = time.Time{}
		created(w, "code-1", stateOf(t, w, c), nil)
	})
	step("a check that finds it installed nowhere", func() {
		want.GitHubApp.CheckedAt = clk.t.UTC()
		installedGet(w, c)
	})
	step("saving its secrets", func() {
		want.GitHubApp.SavedAt = clk.t.UTC()
		saved(w, c, testOrigin)
	})
	three := 3
	step("installing it", func() {
		gh.set(func() { gh.installations["acme"] = 3 })
		want.GitHubApp.Installs, want.GitHubApp.CheckedAt = []records.SetupInstall{{Login: "acme", Repositories: &three}}, clk.t.UTC()
		installedGet(w, c)
	})
	step("the home's check, which cannot count the repositories", func() {
		gh.set(func() { gh.reposStatus["acme"] = http.StatusBadGateway })
		want.GitHubApp.Installs, want.GitHubApp.CheckedAt = []records.SetupInstall{{Login: "acme"}}, clk.t.UTC()
		get(w, c)
	})
	step("a check that finds it suspended", func() {
		gh.set(func() { gh.suspended["acme"] = true })
		want.GitHubApp.Installs, want.GitHubApp.CheckedAt = []records.SetupInstall{{Login: "acme", Suspended: true}}, clk.t.UTC()
		get(w, c)
	})
	step("deleting it on GitHub", func() {
		gh.set(func() { gh.appStatus, gh.installationsStatus = http.StatusNotFound, http.StatusNotFound })
		want.GitHubApp.Deleted = true
		get(w, c)
	})
	step("a check that finds it again", func() {
		gh.set(func() { gh.appStatus, gh.installationsStatus = 0, 0 })
		want.GitHubApp.Deleted, want.GitHubApp.CheckedAt = false, clk.t.UTC()
		get(w, c)
	})
	step("the installed screen when it is deleted", func() {
		gh.set(func() { gh.installationsStatus = http.StatusNotFound })
		want.GitHubApp.Deleted = true
		installedGet(w, c)
	})
	step("creating another", func() {
		want.GitHubApp = &records.SetupGitHubApp{ID: 102, Name: "PullCue acme", Slug: "pullcue-acme-2", Owner: "acme", CreatedAt: clk.t.UTC()}
		created(w, "code-2", stateOf(t, w, c), nil)
	})

	// The old app's page, a check that fails, and the hour passing change
	// nothing.
	last, saves := clk.t, rec.saves
	gh.set(func() { gh.appStatus, gh.installationsStatus = http.StatusBadGateway, http.StatusBadGateway })
	savedFor(w, c, testOrigin, "101")
	get(w, c)
	clk.t = clk.t.Add(heldFor)
	get(w, c)
	installedGet(w, c)
	rec.holds(t, "what changes nothing", want, last)
	if rec.saves != saves {
		t.Errorf("%d saves, want %d", rec.saves, saves)
	}
	if strings.Contains(logs.String(), "setup progress could") {
		t.Errorf("the log has a failure:\n%s", logs)
	}
}

// As TestProgressOfGitHub, for a Slack App created from a configuration
// token and for a check of two tokens typed in by hand.
func TestProgressOfSlack(t *testing.T) {
	sl, rec := newFakeSlack(t), holding(t, gitHubKept)
	w, clk, _, c := keptWizard(t, newFakeGitHub(t), sl, rec.store())
	want := gitHubKept
	step := func(after string, do func()) {
		t.Helper()
		clk.t = clk.t.Add(time.Minute).In(time.FixedZone("", 5*3600))
		do()
		rec.holds(t, after, want, clk.t)
	}
	install := func() {
		t.Helper()
		if rec := slackBack(w, c, url.Values{"code": {slackCode}, "state": {slackState(t, w, c)}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("install: %d\n%s", rec.Code, rec.Body)
		}
	}
	example := records.SetupConnection{Name: "Example", Bot: "PullCue"}

	step("a check by hand", func() {
		want.SlackCheck = &records.SetupSlackCheck{PassedAt: clk.t.UTC(), Connection: example, AppID: "A1"}
		checkTokens(w, c, testOrigin, goodBot, goodApp)
	})
	step("creating the Slack App", func() {
		want.SlackApp = &records.SetupSlackApp{ID: "A1", Workspace: "example", CreatedAt: clk.t.UTC()}
		want.SlackCheck = nil
		postConfig(w, c, testOrigin, goodConfig)
	})
	step("another check by hand", func() {
		want.SlackCheck = &records.SetupSlackCheck{PassedAt: clk.t.UTC(), Connection: example, AppID: "A1"}
		checkTokens(w, c, testOrigin, goodBot, goodApp)
	})
	step("installing it", func() {
		want.SlackApp.InstalledAt, want.SlackApp.TokenCheck, want.SlackApp.Connection = clk.t.UTC(), records.SetupTokensPassed, &example
		want.SlackCheck = nil
		install()
	})
	step("saving its secrets", func() {
		want.SlackApp.SavedAt = clk.t.UTC()
		slackSaved(w, c, testOrigin)
	})

	// A check that does not pass, another Slack App's page and a page drawn
	// change nothing.
	last, saves := clk.t, rec.saves
	clk.t = clk.t.Add(heldFor)
	checkTokens(w, c, testOrigin, "xoxb-wrong", goodApp)
	slackSavedFor(w, c, testOrigin, "A2")
	get(w, c)
	rec.holds(t, "what changes nothing", want, last)
	if rec.saves != saves {
		t.Errorf("%d saves, want %d", rec.saves, saves)
	}

	step("creating one whose check finds a problem", func() {
		sl.set(func() { sl.create, sl.scopes = createAnswer("A2", goodApp), "chat:write" })
		want.SlackApp = &records.SetupSlackApp{ID: "A2", Workspace: "example", CreatedAt: clk.t.UTC()}
		postConfig(w, c, testOrigin, goodConfig)
	})
	step("installing that one", func() {
		want.SlackApp.InstalledAt, want.SlackApp.TokenCheck = clk.t.UTC(), records.SetupTokensProblem
		install()
	})
	step("creating one whose tokens cannot be checked", func() {
		sl.set(func() {
			sl.create, sl.down = createAnswer("A3", goodApp), map[string]bool{"auth.test": true, "apps.connections.open": true}
		})
		want.SlackApp = &records.SetupSlackApp{ID: "A3", Workspace: "example", CreatedAt: clk.t.UTC()}
		postConfig(w, c, testOrigin, goodConfig)
	})
	step("installing that one", func() {
		want.SlackApp.InstalledAt, want.SlackApp.TokenCheck = clk.t.UTC(), records.SetupTokensNotChecked
		install()
	})
	step("a check by hand for an organisation", func() {
		sl.set(func() {
			sl.down, sl.scopes = nil, strings.Join(slackapp.CurrentSpec().Scopes, ",")
			sl.auth[goodBot] = `{"ok":true,"team":"Acme Grid","user":"pull_cue","team_id":"E1","enterprise_id":"E1","user_id":"U0BOT","bot_id":"B1","is_enterprise_install":true}`
		})
		want.SlackCheck = &records.SetupSlackCheck{PassedAt: clk.t.UTC(), AppID: "A1",
			Connection: records.SetupConnection{Name: "Acme Grid", Organization: true, Bot: "PullCue"}}
		checkTokens(w, c, testOrigin, goodBot, goodApp)
	})
}

// A wizard over the store another one used, as after a restart, has what the
// other one kept, and says in the log that it read it. Drawing its pages
// writes nothing.
func TestProgressAfterARestart(t *testing.T) {
	gh, sl, rec := newFakeGitHub(t), newFakeSlack(t), &fakeProgress{}
	w, _, logs, c := keptWizard(t, gh, sl, rec.store())
	if get(w, c); rec.saves != 0 {
		t.Error("the home wrote a record with nothing done")
	}
	created(w, "code-1", stateOf(t, w, c), nil)
	postConfig(w, c, testOrigin, goodConfig)
	if strings.Contains(logs.String(), "setup progress") {
		t.Errorf("with no record, the log has:\n%s", logs)
	}

	after, _, logs, c := keptWizard(t, gh, sl, rec.store())
	if after.progress.GitHubApp == nil || after.progress.SlackApp == nil || !reflect.DeepEqual(after.progress, w.progress) {
		t.Errorf("the second wizard has\n%s\nand the first\n%s", asJSON(t, after.progress), asJSON(t, w.progress))
	}
	if !strings.Contains(logs.String(), `level=INFO msg="read the setup progress that is kept in the data store" github_kept=true slack_kept=true`) {
		t.Errorf("the log does not say what was read:\n%s", logs)
	}
	saves := rec.saves
	for _, draw := range []func(*Wizard, *http.Cookie){
		func(w *Wizard, c *http.Cookie) { get(w, c) }, func(w *Wizard, c *http.Cookie) { githubGet(w, c) },
		func(w *Wizard, c *http.Cookie) { secretsGet(w, c) }, func(w *Wizard, c *http.Cookie) { installGet(w, c) },
		func(w *Wizard, c *http.Cookie) { slackGet(w, c) }, func(w *Wizard, c *http.Cookie) { slackManualGet(w, c) },
	} {
		draw(after, c)
	}
	if rec.saves != saves {
		t.Errorf("drawing the pages wrote the record %d times", rec.saves-saves)
	}

	for _, tt := range []struct {
		kept records.SetupProgress
		want string
	}{
		{gitHubKept, "github_kept=true slack_kept=false"},
		{records.SetupProgress{UncheckedInstallAt: earlier}, "github_kept=true slack_kept=false"},
		{slackKept, "github_kept=false slack_kept=true"},
		{records.SetupProgress{SlackCheck: &records.SetupSlackCheck{PassedAt: earlier}}, "github_kept=false slack_kept=true"},
	} {
		if _, _, logs, _ := keptWizard(t, gh, sl, holding(t, tt.kept).store()); !strings.Contains(logs.String(), tt.want) {
			t.Errorf("the log lacks %q:\n%s", tt.want, logs)
		}
	}
}

// A store that opens late is read then. What this run has done stands, even
// where it left nothing, the record decides the rest, and the result is
// saved.
func TestProgressWhenTheStoreOpensLate(t *testing.T) {
	everything := records.SetupProgress{GitHubApp: gitHubKept.GitHubApp, UncheckedInstallAt: gitHubKept.UncheckedInstallAt,
		SlackApp: slackKept.SlackApp, SlackCheck: &records.SetupSlackCheck{PassedAt: earlier, AppID: "A9"}}
	tests := []struct {
		name string
		do   func(t *testing.T, w *Wizard, c *http.Cookie)
		want func(p *records.SetupProgress, now time.Time)
	}{
		{"nothing", func(*testing.T, *Wizard, *http.Cookie) {}, nil},
		{"a GitHub App", func(t *testing.T, w *Wizard, c *http.Cookie) { created(w, "code-1", stateOf(t, w, c), nil) },
			func(p *records.SetupProgress, now time.Time) {
				// The app of before is replaced, and still exists.
				a := p.GitHubApp
				p.EarlierGitHubApps = []records.SetupEarlierApp{{ID: a.ID, Name: a.Name, Slug: a.Slug, Owner: a.Owner, CreatedAt: a.CreatedAt}}
				p.GitHubApp = &records.SetupGitHubApp{ID: 101, Name: "PullCue acme", Slug: "pullcue-acme", Owner: "acme", CreatedAt: now, CheckedAt: now}
				p.UncheckedInstallAt = time.Time{}
			}},
		{"an installation it cannot check", func(_ *testing.T, w *Wizard, c *http.Cookie) { installedGet(w, c) },
			func(p *records.SetupProgress, now time.Time) { p.UncheckedInstallAt = now }},
		{"a Slack App", func(_ *testing.T, w *Wizard, c *http.Cookie) { postConfig(w, c, testOrigin, goodConfig) },
			func(p *records.SetupProgress, now time.Time) {
				p.SlackApp, p.SlackCheck = &records.SetupSlackApp{ID: "A1", Workspace: "example", CreatedAt: now}, nil
			}},
		{"a check by hand", func(_ *testing.T, w *Wizard, c *http.Cookie) { checkTokens(w, c, testOrigin, goodBot, goodApp) },
			func(p *records.SetupProgress, now time.Time) {
				p.SlackCheck = &records.SetupSlackCheck{PassedAt: now, AppID: "A1", Connection: records.SetupConnection{Name: "Example", Bot: "PullCue"}}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, open := holding(t, everything), false
			lost := errors.New("held by another process")
			w, clk, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), Store{Name: testFile, Err: lost,
				Open: func(context.Context) (Progress, error) {
					if !open {
						return nil, lost
					}
					return rec, nil
				}})
			tt.do(t, w, c)
			get(w, c)
			if rec.saves != 0 {
				t.Fatal("a store that is not open was written to")
			}
			open = true
			get(w, c)
			want := everything
			if tt.want == nil {
				if rec.saves != 0 {
					t.Error("the record was written with nothing done")
				}
				rec.holds(t, "opening the store", want, time.Time{})
			} else {
				tt.want(&want, clk.t)
				rec.holds(t, "opening the store", want, clk.t)
			}
			if !reflect.DeepEqual(w.progress, want) {
				t.Errorf("the wizard has\n%s\nwant\n%s", asJSON(t, w.progress), asJSON(t, want))
			}
		})
	}
}

// A save that fails is a warning: the flow goes on, and the next page saves
// what is missing.
func TestProgressCannotBeSaved(t *testing.T) {
	rec := &fakeProgress{saveErr: errors.New("the disk is full")}
	w, clk, logs, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), rec.store())
	if a := postConfig(w, c, testOrigin, goodConfig); a.Code != http.StatusSeeOther || a.Header().Get("Location") != SlackInstallPath {
		t.Errorf("creating the Slack App: %d to %q", a.Code, a.Header().Get("Location"))
	}
	if !strings.Contains(logs.String(), `level=WARN msg="setup progress could not be saved" err="the disk is full"`) {
		t.Errorf("the log does not say so:\n%s", logs)
	}
	if card := slackSection(t, get(w, c).Body.String()); !strings.Contains(card, "In progress") {
		t.Errorf("the card:\n%s", card)
	}
	rec.set(func() { rec.saveErr = nil })
	get(w, c)
	rec.holds(t, "the next page", records.SetupProgress{SlackApp: &records.SetupSlackApp{ID: "A1", Workspace: "example", CreatedAt: clk.t}}, clk.t)
}

// A store that cannot be read is a warning too. Nothing is written over what
// it may hold until it has been read.
func TestProgressCannotBeRead(t *testing.T) {
	rec := holding(t, gitHubKept)
	rec.readErr = errors.New("the network is gone")
	w, clk, logs, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), rec.store())
	if !strings.Contains(logs.String(), `level=WARN msg="setup progress could not be read" err="the network is gone"`) {
		t.Errorf("the log does not say so:\n%s", logs)
	}
	if a := postConfig(w, c, testOrigin, goodConfig); a.Code != http.StatusSeeOther {
		t.Errorf("creating the Slack App: %d", a.Code)
	}
	if rec.saves != 0 {
		t.Error("the record was replaced unread")
	}
	rec.set(func() { rec.readErr = nil })
	get(w, c)
	want := gitHubKept
	want.SlackApp = &records.SetupSlackApp{ID: "A1", Workspace: "example", CreatedAt: clk.t}
	rec.holds(t, "the next page", want, clk.t)
}

// A record that cannot be decoded counts as none, and the next change
// replaces it.
func TestProgressUnreadable(t *testing.T) {
	rec := &fakeProgress{readErr: fmt.Errorf("%w: a number where a name should be", records.ErrSetupProgressUnreadable)}
	w, clk, logs, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), rec.store())
	if !strings.Contains(logs.String(), "setup progress could not be read") {
		t.Errorf("the log does not say so:\n%s", logs)
	}
	if get(w, c); rec.saves != 0 {
		t.Error("drawing the home replaced the record")
	}
	rec.set(func() { rec.readErr = nil })
	postConfig(w, c, testOrigin, goodConfig)
	rec.holds(t, "a change", records.SetupProgress{SlackApp: &records.SetupSlackApp{ID: "A1", Workspace: "example", CreatedAt: clk.t}}, clk.t)
}

// What was done is kept even if the browser stops waiting.
func TestProgressKeptWithoutTheBrowser(t *testing.T) {
	rec := &fakeProgress{}
	w, clk, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), rec.store())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, InstallationsPath, nil)
	r.AddCookie(c)
	w.InstallationsPage(httptest.NewRecorder(), r)
	// The page did not wait for the save. This does.
	w.keepProgress(context.Background())
	if got := rec.kept(t).UncheckedInstallAt; !got.Equal(clk.t) {
		t.Errorf("the record has %v, want %v", got, clk.t)
	}
}

// A store that stops answering holds up no page for longer than
// progressWait, however many pages wait, and what they changed is in the
// record once it answers. Only one write is made at a time, so the newest
// picture is the last one written.
func TestProgressStoreHangs(t *testing.T) {
	wait := progressWait
	progressWait = 50 * time.Millisecond
	t.Cleanup(func() { progressWait = wait })
	rec, release := &fakeProgress{}, make(chan struct{})
	w, _, logs, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), rec.store())
	rec.set(func() { rec.hold = func() { <-release } })

	// None of these returns before the release unless it stops waiting.
	created(w, "code-1", stateOf(t, w, c), nil)
	for range 3 {
		get(w, c)
	}
	postConfig(w, c, testOrigin, goodConfig)
	if a := saved(w, c, testOrigin); a.Code != http.StatusSeeOther || a.Header().Get("Location") != InstallPath {
		t.Errorf("saved: %d to %q", a.Code, a.Header().Get("Location"))
	}
	w.mu.Lock()
	done := w.saving.done
	w.mu.Unlock()
	close(release)
	<-done
	if got := rec.kept(t); !reflect.DeepEqual(got, w.progress) || got.SlackApp == nil || got.GitHubApp.SavedAt.IsZero() {
		t.Errorf("the record is\n%s\nand the wizard has\n%s", asJSON(t, got), asJSON(t, w.progress))
	}
	if strings.Contains(logs.String(), "could not be saved") {
		t.Errorf("the log has a failure:\n%s", logs)
	}
}

// Changes made at once are all in the record in the end.
func TestProgressConcurrently(t *testing.T) {
	rec := &fakeProgress{}
	w, _, _, c := keptWizard(t, newFakeGitHub(t), newFakeSlack(t), rec.store())
	created(w, "code-1", stateOf(t, w, c), nil)
	postConfig(w, c, testOrigin, goodConfig)
	state := slackState(t, w, c)
	var all sync.WaitGroup
	for _, do := range []func(){
		func() { saved(w, c, testOrigin) },
		func() { slackBack(w, c, url.Values{"code": {slackCode}, "state": {state}}) },
		func() { installedGet(w, c) },
		func() { get(w, c) },
		func() { get(w, c) },
	} {
		all.Go(do)
	}
	all.Wait()
	got := rec.kept(t)
	if got.GitHubApp.SavedAt.IsZero() || got.GitHubApp.CheckedAt.IsZero() || got.SlackApp.InstalledAt.IsZero() {
		t.Errorf("the record lacks a change:\n%s", asJSON(t, got))
	}
	if !reflect.DeepEqual(got, w.progress) {
		t.Errorf("the record is\n%s\nand the wizard has\n%s", asJSON(t, got), asJSON(t, w.progress))
	}
}
