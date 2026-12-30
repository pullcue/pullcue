// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/alerts"
	"github.com/pullcue/pullcue/internal/catchup"
	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/poll"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/status"
	"github.com/pullcue/pullcue/internal/store"
)

// goodFacts are facts with nothing wrong: a webhook was accepted, and a
// catch-up pass finished at the given time.
func goodFacts(finished time.Time) status.Facts {
	return status.Facts{
		Installations: status.Installations{List: []status.Installation{{Account: "acme"}}},
		Webhooks:      status.Webhooks{Sent: 1, Accepted: 1, Proven: true},
		CatchUp:       status.CatchUp{Found: true, FinishedAt: finished},
	}
}

// alerts does not use status, so the one key it knows is held to it here.
func TestSocketKey(t *testing.T) {
	if alerts.SocketKey != status.KeySocket {
		t.Errorf("alerts calls it %q, status %q", alerts.SocketKey, status.KeySocket)
	}
}

// A reading is whole, so that another copy may skip its own, unless another
// copy might learn more.
func TestReading(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	old, young := now.Add(-2*time.Hour), now.Add(-time.Minute)
	down := errors.New("down")
	tests := []struct {
		name    string
		spoil   func(*status.Facts)
		started time.Time
		present []string
		unknown []string
		whole   bool
	}{
		{"nothing wrong", func(*status.Facts) {}, old, nil, nil, true},
		{"nothing wrong, for a young copy", func(*status.Facts) {}, young, nil, nil, true},
		{"a problem", func(f *status.Facts) { f.Installations.List = nil }, old, []string{status.KeyGitHubInstallations}, nil, true},
		{"the registration unread", func(f *status.Facts) { f.App.Err = down }, old,
			nil, []string{status.KeyGitHubPublic, status.KeyGitHubCredentials, status.KeyGitHubRegistration}, false},
		{"the credentials refused", func(f *status.Facts) { f.App.Err, f.App.Refused = down, true }, old,
			[]string{status.KeyGitHubCredentials}, []string{status.KeyGitHubPublic, status.KeyGitHubRegistration}, false},
		{"not known whether it is public", func(f *status.Facts) { f.App.PublicErr = down }, old, nil, []string{status.KeyGitHubPublic}, false},
		{"the installations unread", func(f *status.Facts) { f.Installations = status.Installations{Err: down} }, old,
			nil, []string{status.KeyGitHubInstallations, status.KeyGitHubSuspended, status.KeyGitHubIgnored}, false},
		{"the delivery log unread", func(f *status.Facts) { f.Webhooks.Err = down }, old, nil, []string{status.KeyWebhooks}, false},
		{"failing webhooks, not yet lasting", func(f *status.Facts) { f.Webhooks.Failing = 1 }, old, nil, []string{status.KeyWebhooks}, true},
		{"failing webhooks, lasting", func(f *status.Facts) { f.Webhooks.Failing, f.Webhooks.Lasting = 1, true }, old, []string{status.KeyWebhooks}, nil, true},
		{"no webhook in the log", func(f *status.Facts) { f.Webhooks = status.Webhooks{} }, old, nil, []string{status.KeyWebhooks}, true},
		{"Slack unread", func(f *status.Facts) { f.Slack.Err = down }, old, nil, []string{status.KeySlackInstall, status.KeySlackWorkspaces}, false},
		{"the workspaces unread", func(f *status.Facts) { f.Slack.OrgLevel, f.Slack.WorkspacesErr = true, down }, old,
			nil, []string{status.KeySlackWorkspaces}, false},
		{"the repositories to look at unread", func(f *status.Facts) { f.Looks = status.Looks{Err: down} }, old, nil, []string{status.KeyCatchUp}, false},
		{"a repository to look at for long", func(f *status.Facts) { f.Looks = status.Looks{Waiting: 1, Oldest: old} }, old, []string{status.KeyCatchUp}, nil, true},
		{"a repository to look at for long, for a young copy", func(f *status.Facts) { f.Looks = status.Looks{Waiting: 1, Oldest: old} }, young, nil, []string{status.KeyCatchUp}, false},
		{"the catch-up record unread", func(f *status.Facts) { f.CatchUp = status.CatchUp{Err: down} }, old, nil, []string{status.KeyCatchUp}, false},
		{"no pass for long", func(f *status.Facts) { f.CatchUp = status.CatchUp{} }, old, []string{status.KeyCatchUp}, nil, true},
		{"no pass for long, for a young copy", func(f *status.Facts) { f.CatchUp = status.CatchUp{} }, young, nil, []string{status.KeyCatchUp}, false},
		{"a young copy, and webhooks not yet lasting", func(f *status.Facts) { f.CatchUp, f.Webhooks.Failing = status.CatchUp{}, 1 }, young,
			nil, []string{status.KeyWebhooks, status.KeyCatchUp}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := goodFacts(now)
			tt.spoil(&f)
			r := reading(f, tt.started, now)
			var present []string
			for _, p := range r.Present {
				present = append(present, p.Key)
			}
			if !slices.Equal(present, tt.present) || !slices.Equal(r.Unknown, tt.unknown) || r.Whole != tt.whole {
				t.Errorf("present %v, unknown %v, whole %v; want %v, %v, %v", present, r.Unknown, r.Whole, tt.present, tt.unknown, tt.whole)
			}
		})
	}

	a := status.Alert{Key: "k", Level: status.LevelWarning, Title: "T", Lines: []string{"One.", "Two."}, Wait: time.Minute}
	if got, want := problem(a), (alerts.Problem{Key: "k", Level: "Warning", Title: "T", Lines: a.Lines, Wait: time.Minute}); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// alertSlack is a Slack that the bot can join a channel of and post in.
type alertSlack struct {
	mu sync.Mutex
	// member is whether the bot is in the channel, and private whether only
	// a member can bring it in.
	member, private bool
	// user is the answer to users.info, if there is one of its own.
	user string
	// calls are the calls about channels and messages, in order, each with
	// the channel it names and the text it sends.
	calls []string
	// posted gets a value for each message sent.
	posted chan struct{}
}

func newAlertSlack() *alertSlack { return &alertSlack{posted: make(chan struct{}, 100)} }

func (s *alertSlack) answer(w http.ResponseWriter, r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	method := strings.TrimPrefix(r.URL.Path, "/api/")
	if method == "users.info" && s.user != "" {
		_, _ = io.WriteString(w, s.user)
		return true
	}
	if !strings.HasPrefix(method, "conversations.") && !strings.HasPrefix(method, "chat.") {
		return false
	}
	to := r.FormValue("channel")
	s.calls = append(s.calls, strings.TrimSpace(method+" "+to+" "+r.FormValue("text")))
	body := `{"ok":true,"channel":{"id":"C1","is_member":true}}`
	switch {
	case method == "conversations.info" && s.private && !s.member:
		body = `{"ok":false,"error":"channel_not_found"}`
	case method == "conversations.info":
		body = fmt.Sprintf(`{"ok":true,"channel":{"id":"C1","is_member":%v}}`, s.member)
	case method == "conversations.join" && s.private:
		body = `{"ok":false,"error":"method_not_supported_for_channel_type"}`
	case method == "conversations.join":
		s.member = true
	case method == "chat.postMessage" && strings.HasPrefix(to, "C") && !s.member:
		body = `{"ok":false,"error":"not_in_channel"}`
	case method == "chat.postMessage":
		body = fmt.Sprintf(`{"ok":true,"channel":%q,"ts":"1700000000.%06d"}`, to, len(s.calls))
		s.posted <- struct{}{}
	}
	_, _ = io.WriteString(w, body)
	return true
}

// taken returns the calls so far and forgets them.
func (s *alertSlack) taken() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := s.calls
	s.calls = nil
	return calls
}

func (s *alertSlack) invite() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.member = true
}

// wantCalls checks that each call begins with what is wanted of it.
func wantCalls(t *testing.T, when string, got []string, want ...string) {
	t.Helper()
	if !slices.EqualFunc(got, want, strings.HasPrefix) {
		t.Errorf("%s: calls %q, want ones that begin %q", when, got, want)
	}
}

const helloPost = "PullCue will post here when something needs the attention of whoever runs it. PullCue 1.2.3-test at pullcue.example.com."

// Someone has made the GitHub App public. PullCue starts, joins the channel
// and says so, with nobody having done anything in Slack. With alerts off,
// the same start does nothing that PullCue did not do before.
func TestStartWithAlerts(t *testing.T) {
	for _, on := range []bool{true, false} {
		t.Run(fmt.Sprintf("on %v", on), func(t *testing.T) {
			slack := newAlertSlack()
			var mu sync.Mutex
			askedPublic := 0
			gh := ownedAppOn(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/apps/pullcue":
					mu.Lock()
					askedPublic++
					mu.Unlock()
					fallthrough
				case "/app":
					_, _ = io.WriteString(w, strings.Replace(fullRegistration, `{"login":"pullcue"}`, orgOwner, 1))
				case "/app/installations":
					// A check does not count the repositories of one: that
					// would be a call this stand-in does not know. The page
					// does, and is drawn with alerts off.
					list := `[]`
					if on {
						list = `[{"id":7,"account":` + orgOwner + `}]`
					}
					_, _ = io.WriteString(w, list)
				case "/app/installations/7/access_tokens":
					_, _ = io.WriteString(w, `{"token":"t","expires_at":"2099-01-01T00:00:00Z"}`)
				case "/app/hook/deliveries", "/orgs/pullcue/members":
					_, _ = io.WriteString(w, `[]`)
				default:
					t.Errorf("GitHub: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			cfg := fullConfig(t)
			cfg.GitHub.WebURL = "https://github.com"
			cfg.StoreURL = "file:" + filepath.Join(t.TempDir(), "pullcue.db")
			if on {
				cfg.AlertsTo.ChannelID = "C1"
			}
			client := slackStandIn(t, slack.answer)

			logs := newWaitLog("expired records deleted from the data store")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- start(ctx, slog.New(slog.NewTextHandler(logs, nil)), "1.2.3-test", cfg, gh, client) }()
			await := func(what string, c <-chan struct{}) {
				t.Helper()
				select {
				case <-c:
				case err := <-done:
					t.Fatalf("stopped before %s: %v\n%s", what, err, logs)
				case <-time.After(30 * time.Second):
					t.Fatalf("no %s after 30 seconds:\n%s", what, logs)
				}
			}
			await("the sweep", logs.seen)
			if on {
				await("the first message", slack.posted)
				await("the alert", slack.posted)
			}
			cancel()
			if err := <-done; err != nil {
				t.Errorf("stopped with %v", err)
			}

			calls := slack.taken()
			a, err := buildOver(t, cfg, quietLog(), "1.2.3-test", gh, client)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = a.Close() }()
			stored := keys(t, a.Store, "alert")
			if !on {
				asked := askedPublic
				if body := getStatus(t, a); !strings.Contains(body, "Alerts are off.") {
					t.Errorf("the status page does not say that alerts are off:\n%s", body)
				}
				wantCalls(t, "off", append(calls, slack.taken()...))
				if len(stored) > 0 || strings.Contains(logs.String(), "alert") || asked != 1 {
					t.Errorf("off: records %v, asked %d times whether the app is public, log:\n%s", stored, asked, logs)
				}
				return
			}
			wantCalls(t, "on", calls, "conversations.info C1", "conversations.join C1",
				"chat.postMessage C1 "+helloPost, "chat.postMessage C1 🚨 *Error:* The GitHub App is public\n\nThe GitHub App pullcue is public, so anyone on GitHub can install it. ")
			if !strings.Contains(calls[len(calls)-1], "\n*Server:* PullCue 1.2.3-test at pullcue.example.com\n") {
				t.Errorf("the alert does not say which PullCue sent it: %q", calls[len(calls)-1])
			}
			if want := []string{"alert_check", "alert_hello/C1", "alerts/github-public"}; !slices.Equal(stored, want) {
				t.Errorf("records %v, want %v", stored, want)
			}
			for _, line := range []string{`msg="alerts are on and go to this channel" component=alerts channel=C1 joined=true`, `msg="alert raised" component=alerts alert=github-public`} {
				if strings.Count(logs.String(), line) != 1 {
					t.Errorf("the log does not have %q once:\n%s", line, logs)
				}
			}

			// Started again, it says nothing again.
			if err := a.Alerts.Check(t.Context()); err != nil {
				t.Error(err)
			}
			wantCalls(t, "started again", slack.taken(), "conversations.info C1")
		})
	}
}

// deadlineStore keeps how long a read had when it began.
type deadlineStore struct {
	store.Store
	left time.Duration
}

func (s *deadlineStore) Get(ctx context.Context, key string) (store.Record, error) {
	if d, ok := ctx.Deadline(); ok {
		s.left = time.Until(d)
	}
	return s.Store.Get(ctx, key)
}

// A check reads the delivery log, Slack and the catch-up record as well as
// the GitHub App, each with a limit, and judges them from when the copy
// started.
func TestACheckReadsEveryFact(t *testing.T) {
	gh := ownedAppOn(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app":
			_, _ = io.WriteString(w, fullRegistration)
		case "/app/installations":
			_, _ = io.WriteString(w, `[{"id":7,"account":{"login":"pullcue"}}]`)
		case "/app/hook/deliveries":
			_, _ = io.WriteString(w, `[
				{"id":2,"guid":"g1","delivered_at":"2026-12-17T09:58:07Z","redelivery":true,"status":"Bad Gateway","status_code":502,"event":"pull_request","action":"opened"},
				{"id":1,"guid":"g1","delivered_at":"2026-12-17T09:43:00Z","status":"Bad Gateway","status_code":502,"event":"pull_request","action":"opened"}]`)
		default:
			t.Errorf("GitHub: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	slack := slackStandIn(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/auth.test" {
			return false
		}
		w.Header().Set("X-OAuth-Scopes", "commands,chat:write")
		_, _ = io.WriteString(w, workspaceAuth)
		return true
	})
	cfg := fullConfig(t)
	cfg.AlertsTo.ChannelID = "C1"
	a, err := buildOver(t, cfg, quietLog(), "dev", gh, slack)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	reads := &deadlineStore{Store: a.Store}
	a.Records = records.New(reads)
	started := a.Status.ThisCopy().Started
	if err := a.Records.PutCatchUp(t.Context(), records.CatchUp{ReadTo: started.Add(-time.Hour), FinishedAt: started.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Records.AddMissed(t.Context(), 7, 1, []time.Time{started}, started); err != nil {
		t.Fatal(err)
	}
	// A copy that had just started could not tell about catch-up.
	a.now = func() time.Time { return started.Add(status.CatchUpStale + time.Minute) }

	r := a.Alerts.Deployment(t.Context())
	var present []string
	for _, p := range r.Present {
		present = append(present, p.Key)
	}
	if want := []string{status.KeyWebhooks, status.KeySlackInstall, status.KeyCatchUp}; !slices.Equal(present, want) || len(r.Unknown) > 0 || !r.Whole {
		t.Errorf("present %v, unknown %v, whole %v; want %v, none and true", present, r.Unknown, r.Whole, want)
	}
	if n := len(r.Present); n == 0 || !strings.Contains(strings.Join(r.Present[n-1].Lines, "\n"), "PullCue missed webhooks from 1 repository,") {
		t.Errorf("the last problem does not name the repository that waits: %+v", r.Present)
	}
	if reads.left <= 0 || reads.left > 5*time.Second {
		t.Errorf("a fact may take %v to read, want at most 5 seconds", reads.left)
	}
}

// alertApp builds PullCue with alerts to the destination, and a healthy
// GitHub App.
func alertApp(t *testing.T, to config.AlertsTo, slack *alertSlack, log *slog.Logger) *App {
	t.Helper()
	cfg := fullConfig(t)
	cfg.AlertsTo = to
	gh, _ := statusStandIns(t, workspaceAuth, http.StatusOK)
	a, err := buildOver(t, cfg, log, "1.2.3-test", gh, slackStandIn(t, slack.answer))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// The status page shows that PullCue could not join a private channel, until
// someone invites it.
func TestStatusPageAlerts(t *testing.T) {
	slack := newAlertSlack()
	slack.private = true
	a := alertApp(t, config.AlertsTo{ChannelID: "C1"}, slack, quietLog())
	check := func(when string, want, not []string) {
		t.Helper()
		if err := a.Alerts.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		body := getStatus(t, a)
		for _, s := range want {
			if !strings.Contains(body, s) {
				t.Errorf("%s: the page lacks %q:\n%s", when, s, body)
			}
		}
		for _, s := range not {
			if strings.Contains(body, s) {
				t.Errorf("%s: the page says %q:\n%s", when, s, body)
			}
		}
	}
	const posted = "PullCue reports problems in the Slack channel <code>C1</code>."
	failures := []string{"PullCue is not in that channel, so it cannot post there.", "The last alert could not be posted, at "}
	check("not invited", append([]string{posted, "PullCue could not join the alerts channel C1: "}, failures...), nil)
	slack.invite()
	check("invited", []string{posted}, failures)

	// A user needs no channel, and is sent direct messages.
	slack = newAlertSlack()
	const (
		dana        = "PullCue reports problems to the Slack user <code>@dana</code> (<code>U1</code>), in a direct message."
		deactivated = "That user&#39;s Slack account has been deactivated"
		unchecked   = "PullCue could not check that user: "
		unknown     = "Slack does not show PullCue a user with that ID"
	)
	slack.user = `{"ok":true,"user":{"id":"U1","name":"dana"}}`
	a = alertApp(t, config.AlertsTo{UserID: "U1"}, slack, quietLog())
	check("a user", []string{dana}, append([]string{deactivated, unchecked, unknown}, failures...))
	wantCalls(t, "a user", slack.taken(), "chat.postMessage U1 "+helloPost)
	slack.user = `{"ok":true,"user":{"id":"U1","name":"dana","deleted":true}}`
	check("a deactivated user", []string{dana, deactivated}, []string{unchecked, unknown})
	slack.user = `{"ok":false,"error":"user_not_found"}`
	check("an unknown user", []string{"the Slack user <code>U1</code>, in", unknown}, []string{deactivated, unchecked})
	slack.user = `{"ok":false,"error":"internal_error"}`
	check("no answer", []string{"the Slack user <code>U1</code>, in", unchecked}, []string{deactivated, unknown})
}

// The check for alerts is on a timer only while alerts are on. The first run
// is the check at startup, and the others are not.
func TestAlertsTimer(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	if a := alertApp(t, config.AlertsTo{}, newAlertSlack(), log); a.Alerts != nil || len(a.timers()) != 8 {
		t.Errorf("off: %d timers, %v", len(a.timers()), a.Alerts)
	}
	ts := alertApp(t, config.AlertsTo{ChannelID: "C1"}, newAlertSlack(), log).timers()
	if len(ts) != 9 || ts[8].interval != alerts.Interval {
		t.Fatalf("on: timers %+v", ts)
	}
	for i, run := range []func(context.Context) error{ts[8].first, ts[8].next} {
		logs.Reset()
		if err := run(t.Context()); err != nil {
			t.Error(err)
		}
		if got := strings.Contains(logs.String(), `msg="alerts are on and go to this channel"`); got != (i == 0) {
			t.Errorf("run %d: the check at startup %v:\n%s", i, got, logs.String())
		}
	}
}

// A copy whose socket stays down tells of it by its name.
func TestAlertForTheSocket(t *testing.T) {
	slack := newAlertSlack()
	a := alertApp(t, config.AlertsTo{UserID: "U1"}, slack, quietLog())
	now := a.Status.ThisCopy().Started
	a.now = func() time.Time { return now }
	a.Alerts = a.newAlerts("1.2.3-test")
	if err := a.Alerts.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantCalls(t, "at the start", slack.taken(), "chat.postMessage U1 "+helloPost)
	now = now.Add(status.SocketDownFor)
	if err := a.Alerts.TimedCheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantCalls(t, "after 10 minutes", slack.taken(),
		"chat.postMessage U1 🚨 *Error:* A copy of PullCue is not connected to Slack\n\nThe copy of PullCue on "+copyName()+" has not been connected to Slack since ")
}

// factsRunner is a copy that started at the given time, whose checks judge
// the facts at the time now gives.
func factsRunner(db *records.DB, platform *chattest.Fake, facts func() status.Facts, started time.Time, now func() time.Time) *alerts.Runner {
	return alerts.NewRunner(alerts.Deps{
		Records: db, Sender: platform, Directory: platform, To: alerts.Destination{Channel: chat.Channel{ID: "C1"}},
		Deployment: func(context.Context) alerts.Reading { return reading(facts(), started, now()) },
		Socket:     func() (alerts.Problem, bool) { return alerts.Problem{}, false },
		Name:       "a", Started: started, Version: "1.0.0", Host: "pullcue.example.com",
		Now: now, Log: slog.New(slog.DiscardHandler),
	})
}

// wantAlerts fails t unless the first lines of the alerts posted, as they
// now read, are these.
func wantAlerts(t *testing.T, platform *chattest.Fake, when string, want ...string) {
	t.Helper()
	got := []string{}
	for _, c := range platform.CallsOf(chattest.OpPost) {
		m, _ := platform.Message(c.Ref)
		if first, _, _ := strings.Cut(m.PlainText(), "\n"); !strings.HasPrefix(first, "PullCue will post") {
			got = append(got, first)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s: alerts %q, want %q", when, got, want)
	}
}

// On a quiet deployment that stays broken, catch-up gives up after a day, and
// GitHub drops the last attempt 3 days after that. The alert stays open until
// a webhook is accepted, and there is no second one.
func TestWebhooksAlertOutlivesTheLog(t *testing.T) {
	var (
		start    = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
		now      = start
		log      []githubapp.Attempt // oldest first
		platform = &chattest.Fake{}
	)
	at := func(after time.Duration, guid, event string, code int) {
		outcome := "OK"
		if code != http.StatusOK {
			outcome = http.StatusText(code)
		}
		redelivery := slices.ContainsFunc(log, func(a githubapp.Attempt) bool { return a.GUID == guid })
		log = append(log, githubapp.Attempt{GUID: guid, DeliveredAt: start.Add(after), Redelivery: redelivery,
			Status: outcome, StatusCode: code, Event: event})
	}
	// page is the first page of the log as GitHub has it now.
	page := func() (attempts []githubapp.Attempt, next string) {
		for _, a := range slices.Backward(log) {
			if a.DeliveredAt.After(now) || now.Sub(a.DeliveredAt) > 3*24*time.Hour {
				continue
			}
			if len(attempts) == 100 {
				return attempts, "more"
			}
			attempts = append(attempts, a)
		}
		return attempts, ""
	}
	r := factsRunner(records.New(store.NewMemory()), platform, func() status.Facts {
		f := goodFacts(now)
		attempts, next := page()
		f.Webhooks = webhookFacts(attempts, next, nil)
		return f
	}, start, func() time.Time { return now })
	runTo := func(after time.Duration) {
		t.Helper()
		for now.Before(start.Add(after)) {
			now = now.Add(alerts.Interval)
			if err := r.TimedCheck(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}

	const (
		hour = time.Hour
		day  = 24 * hour
		open = "🚨 Error: Webhooks are failing"
	)
	at(0, "ok", "pull_request", http.StatusOK)
	for d := time.Duration(0); d <= day; d += catchup.Interval {
		at(hour+d, "a", "pull_request", http.StatusBadGateway)
	}
	if err := r.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	runTo(hour)
	wantAlerts(t, platform, "before the failure")
	runTo(2 * hour)
	wantAlerts(t, platform, "an hour after it", open)
	runTo(5 * day)
	if attempts, _ := page(); len(attempts) > 0 {
		t.Fatalf("the log still has %d attempts", len(attempts))
	}
	wantAlerts(t, platform, "once the log is empty", open)

	at(5*day+hour, "p", "ping", http.StatusOK)
	runTo(5*day + 2*hour)
	wantAlerts(t, platform, "after an accepted ping", open)

	at(5*day+3*hour, "b", "pull_request", http.StatusBadGateway)
	at(5*day+3*hour+catchup.Interval, "b", "pull_request", http.StatusBadGateway)
	runTo(5*day + 5*hour)
	wantAlerts(t, platform, "after another failure", open)
	if n := len(platform.CallsOf(chattest.OpEdit)); n != 0 {
		t.Errorf("%d edits of an open alert", n)
	}

	at(5*day+5*hour, "c", "pull_request", http.StatusOK)
	runTo(5*day + 6*hour)
	wantAlerts(t, platform, "after an accepted webhook", "✅ Resolved: Webhooks are failing")
}

// Catch-up that is not finishing is judged partly from when a copy started,
// so a copy that has just started cannot tell. Restarts neither end its alert
// nor repeat it.
func TestCatchUpAlertOverRestarts(t *testing.T) {
	var (
		now      = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
		finished = now
		db       = records.New(store.NewMemory())
		platform = &chattest.Fake{}
	)
	// run runs a copy for a while. It starts at the time it is.
	run := func(d time.Duration) {
		t.Helper()
		r := factsRunner(db, platform, func() status.Facts { return goodFacts(finished) }, now, func() time.Time { return now })
		if err := r.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		for end := now.Add(d); now.Before(end); {
			now = now.Add(alerts.Interval)
			if err := r.TimedCheck(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := func(when string, messages ...string) {
		t.Helper()
		wantAlerts(t, platform, when, messages...)
	}

	const open = "⚠️ Warning: PullCue has not caught up on missed webhooks"
	run(2 * time.Hour)
	want("after two hours with no pass", open)
	for range 4 {
		now = now.Add(time.Minute)
		run(50 * time.Minute)
		want("after a restart", open)
	}
	now = now.Add(time.Minute)
	run(3 * time.Hour)
	want("after a long run", open)
	if n := len(platform.CallsOf(chattest.OpEdit)); n != 0 {
		t.Errorf("%d edits of an open alert", n)
	}

	now = now.Add(catchup.Interval)
	finished = now
	run(15 * time.Minute)
	want("after a pass", "✅ Resolved: PullCue has not caught up on missed webhooks")
}

// The alert comes an hour after a repository began to wait for its look. It stays
// while the looks fail, over an addition and over a restart, and ends when the look is
// given up.
func TestAlertForARepositoryToLookAt(t *testing.T) {
	var (
		start    = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
		now      = start
		db       = records.New(store.NewMemory())
		platform = &chattest.Fake{}
		a        = &App{Records: db, Looker: catchup.NewLooker(catchup.LookerDeps{Records: db, Allowances: poll.NewAllowances(), Now: func() time.Time { return now }})}
	)
	// copyOf is a copy that starts at the time it is.
	copyOf := func() *alerts.Runner {
		return factsRunner(db, platform, func() status.Facts {
			f := goodFacts(now)
			f.Looks = a.lookFacts(t.Context())
			return f
		}, now, func() time.Time { return now })
	}
	r := copyOf()
	// claimed gives the record that waits, claimed by a copy that looks.
	claimed := func() records.Look {
		t.Helper()
		looks, _, err := db.Looks(t.Context())
		if err != nil || len(looks) != 1 {
			t.Fatalf("%d repositories wait, %v; want one", len(looks), err)
		}
		l, ok, err := db.ClaimLook(t.Context(), looks[0], "a", now)
		if err != nil || !ok {
			t.Fatalf("not claimed: %v", err)
		}
		return l
	}
	missed := func() {
		t.Helper()
		if _, err := db.AddMissed(t.Context(), 7, 1, []time.Time{now.Add(-2 * time.Minute)}, now); err != nil {
			t.Fatal(err)
		}
	}
	runTo := func(after time.Duration, each func()) {
		t.Helper()
		for now.Before(start.Add(after)) {
			now = now.Add(alerts.Interval)
			if each != nil {
				each()
			}
			if err := r.TimedCheck(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	fails := func() {
		if err := db.FailLook(t.Context(), claimed(), 0, now); err != nil {
			t.Fatal(err)
		}
	}

	const title = "PullCue has not caught up on missed webhooks"
	missed()
	runTo(time.Hour, fails)
	wantAlerts(t, platform, "after an hour")
	runTo(time.Hour+alerts.Interval, fails)
	wantAlerts(t, platform, "after more than an hour", "⚠️ Warning: "+title)
	missed()
	runTo(10*time.Hour, fails)
	wantAlerts(t, platform, "while the looks fail", "⚠️ Warning: "+title)
	if n := len(platform.CallsOf(chattest.OpEdit)); n != 0 {
		t.Errorf("%d edits of an open alert", n)
	}

	// PullCue is restarted. The alert stays, and there is no second one.
	start = now
	r = copyOf()
	check := func() {
		t.Helper()
		if err := r.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	check()
	runTo(50*time.Minute, fails)
	wantAlerts(t, platform, "after a restart", "⚠️ Warning: "+title)
	if n := len(platform.CallsOf(chattest.OpEdit)); n != 0 {
		t.Errorf("%d edits of an open alert after a restart", n)
	}
	if ended, err := db.EndLook(t.Context(), claimed()); err != nil || !ended {
		t.Fatalf("ended %v, %v", ended, err)
	}
	runTo(65*time.Minute, nil)
	wantAlerts(t, platform, "once the look is given up", "✅ Resolved: "+title)

	// PullCue is stopped for five hours in the middle of a catch-up. The next copy has an
	// hour before it says so.
	missed()
	now = now.Add(5 * time.Hour)
	start = now
	r = copyOf()
	check()
	runTo(time.Hour, fails)
	wantAlerts(t, platform, "an hour after a stop", "✅ Resolved: "+title)
	runTo(time.Hour+alerts.Interval, fails)
	wantAlerts(t, platform, "more than an hour after a stop", "✅ Resolved: "+title, "⚠️ Warning: "+title)
}
