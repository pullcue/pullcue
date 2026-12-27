package slackui

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/peopleleft"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/rules"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/signed"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
)

var (
	ctx   = context.Background()
	now   = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	alice = chat.User{Tenant: "T1", ID: "U1"}
	bob   = chat.User{Tenant: "T1", ID: "U2"}
)

const (
	testSecret  = "test-client-secret"
	authorize   = "https://github.example/login/oauth/authorize?"
	helpMessage = "PullCue tells you in Slack when a pull request needs your attention. Commands:\n" +
		"/pullcue connect: link your GitHub account\n" +
		"/pullcue disconnect: remove your links to GitHub\n" +
		"/pullcue list: show the rules that post to this channel\n" +
		"/pullcue add: add a rule that posts to this channel"
)

// failingStore fails every List, so reading a user's links fails.
type failingStore struct{ store.Store }

func (failingStore) List(context.Context, string) ([]store.Record, error) {
	return nil, errors.New("the store is down")
}

type fixture struct {
	ui     *UI
	db     *records.DB
	signer *signed.Signer
	views  *fakeViews
	slack  *fakeSlack
	github *fakeGitHub
	dir    *chattest.Fake
	// sender is where the settings service edits offers, and where a direct
	// message about a form that failed goes.
	sender *chattest.Fake
	// notes is where the rules service posts.
	notes *notePoster
	log   *bytes.Buffer
}

// notePoster is a chat platform that tells of each post in a channel, which the
// rules service makes apart from the change.
type notePoster struct {
	chattest.Fake
	posted chan chat.Message
}

func (p *notePoster) Post(ctx context.Context, c chat.Channel, m chat.Message) (chat.MessageRef, error) {
	defer func() { p.posted <- m }()
	return p.Fake.Post(ctx, c, m)
}

func newFixture(t *testing.T, st store.Store) fixture {
	t.Helper()
	signer, err := linking.NewSigner(testSecret)
	if err != nil {
		t.Fatal(err)
	}
	db := records.New(st)
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	linker := linking.NewLinker(linking.Deps{
		Records: db,
		OAuth: githubapp.NewOAuth("client-id", testSecret, "https://github.example",
			"https://api.github.example", "https://pullcue.example/github/callback"),
		Signer:    signer,
		Sender:    &chattest.Fake{},
		Directory: &chattest.Fake{},
		Now:       func() time.Time { return now },
		Log:       log,
		Platform:  "Slack",
	})
	sl := newFakeSlack(t)
	views := &fakeViews{modals: slackapp.NewClient("xoxb-test-token", sl.srv.URL+"/api/")}
	gh := newFakeGitHub()
	dir := &chattest.Fake{}
	notes := &notePoster{posted: make(chan chat.Message, 100)}
	svc := rules.NewService(rules.Deps{Records: db, GitHub: gh, Directory: dir, Sender: notes, Now: func() time.Time { return now }, Log: log, Platform: "Slack"})
	left := peopleleft.NewRunner(peopleleft.Deps{Records: db, Linker: linker, Rules: svc, AlertsTo: bob, Platform: "Slack", Log: log})
	sender := &chattest.Fake{}
	places := settings.Deliveries{First: ticks(true, true, true, true), All: []settings.Delivery{{Name: slackDelivery,
		Connected: func(ctx context.Context, id records.GitHubUserID) (bool, error) {
			_, found, err := db.Link(ctx, id)
			return found, err
		}}}}
	choices := settings.NewService(settings.Deps{Records: db, GitHub: gh, Sender: sender, Deliveries: places,
		Now: func() time.Time { return now }, Log: log, GitHubWeb: "https://github.com"})
	return fixture{
		ui: New(Deps{Linker: linker, Records: db, Rules: svc, Settings: choices, Delivery: slackDelivery, PeopleLeft: left, Views: views, Sender: sender, Log: log,
			GitHubWeb: "https://github.com"}),
		db:     db,
		signer: signer,
		views:  views,
		slack:  sl,
		github: gh,
		dir:    dir,
		sender: sender,
		notes:  notes,
		log:    &buf,
	}
}

// command runs a slash command and returns the first message it is answered
// with, which is the one that Slack gets.
func (f fixture) command(c slackapp.Command) chat.Message {
	var got []chat.Message
	f.ui.Command(ctx, c, func(m chat.Message) { got = append(got, m) })
	if len(got) == 0 {
		return chat.Message{}
	}
	return got[0]
}

// submit submits a form and returns the first answer.
func (f fixture) submit(s slackapp.Submission) slackapp.SubmissionReply {
	var got []slackapp.SubmissionReply
	f.ui.Submission(ctx, s, func(r slackapp.SubmissionReply) { got = append(got, r) })
	if len(got) == 0 {
		return slackapp.SubmissionReply{}
	}
	return got[0]
}

func (f fixture) link(t *testing.T, user chat.User, id records.GitHubUserID, login string) {
	t.Helper()
	_, _, err := f.db.PutLink(ctx, records.Link{GitHubUserID: id, GitHubLogin: login, Chat: user, Source: records.SourceSelf, LinkedAt: now})
	if err != nil {
		t.Fatal(err)
	}
}

func (f fixture) logins(t *testing.T, user chat.User) []string {
	t.Helper()
	links, err := f.db.LinksFor(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range links {
		out = append(out, l.GitHubLogin)
	}
	return out
}

func command(user chat.User, text string) slackapp.Command {
	return slackapp.Command{User: user, Channel: chat.Channel{ID: "C1"}, Name: "/pullcue", Text: text, Trigger: "trigger"}
}

// connectLink checks that the message's one link is GitHub's authorisation page
// with a state that names user, and returns the message's text without it.
func (f fixture) connectLink(t *testing.T, msg chat.Message, user chat.User) string {
	t.Helper()
	var links []chat.Span
	for _, line := range msg.Lines {
		for _, s := range line {
			if s.Kind == chat.SpanLink {
				links = append(links, s)
			}
		}
	}
	if len(links) != 1 {
		t.Fatalf("links = %d, want 1", len(links))
	}
	l := links[0]
	if l.Text != "Connect GitHub" || !strings.HasPrefix(l.URL, authorize) {
		t.Fatalf("link = %q to %q", l.Text, l.URL)
	}
	q, err := url.ParseQuery(strings.TrimPrefix(l.URL, authorize))
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		User chat.User `json:"user"`
		ID   string    `json:"id"`
	}
	if err := f.signer.Verify(linking.KindState, q.Get("state"), now, &state); err != nil {
		t.Fatalf("state: %v", err)
	}
	if state.User != user || state.ID == "" {
		t.Errorf("state = %+v, want user %v and an ID", state, user)
	}
	return msg.PlainText()
}

func TestHelp(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	for _, text := range []string{"", "   ", "help", "conect", "list-rules", "rules", "connectx", "?"} {
		got := f.command(command(alice, text)).PlainText()
		if got != helpMessage {
			t.Errorf("%q gave %q", text, got)
		}
	}
}

func TestConnect(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	want := "To link your GitHub account to PullCue, open this link and authorise on GitHub: Connect GitHub\n" +
		"It works once and expires in 10 minutes.\n" +
		"If GitHub says the page is not found, you may be signed in to the wrong GitHub account, or not be a member of the organisation."
	for _, text := range []string{"connect", "  Connect  ", "CONNECT now", "\tconnect"} {
		msg := f.command(command(alice, text))
		if got := f.connectLink(t, msg, alice); got != want {
			t.Errorf("%q gave %q, want %q", text, got, want)
		}
	}
	if got := f.logins(t, alice); len(got) != 0 {
		t.Errorf("connect wrote links %v", got)
	}
}

func TestConnectNamesLinks(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	want := "Your Slack account is already linked to GitHub @octocat.\n" +
		"To link another GitHub account, open this link and authorise on GitHub as that account: Connect GitHub\n" +
		"It works once and expires in 10 minutes.\n" +
		"If GitHub says the page is not found, you may be signed in to the wrong GitHub account, or not be a member of the organisation."
	if got := f.connectLink(t, f.command(command(alice, "connect")), alice); got != want {
		t.Errorf("one link: %q, want %q", got, want)
	}

	f.link(t, alice, 102, "octocat-work")
	f.link(t, bob, 103, "hubber")
	want = strings.Replace(want, "@octocat.", "@octocat and @octocat-work.", 1)
	if got := f.connectLink(t, f.command(command(alice, "connect")), alice); got != want {
		t.Errorf("two links: %q, want %q", got, want)
	}
}

func TestDisconnect(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	none := "Your Slack account is not linked to any GitHub account. Run /pullcue connect to link one."
	if got := f.command(command(alice, "disconnect")).PlainText(); got != none {
		t.Errorf("no links: %q, want %q", got, none)
	}

	f.link(t, alice, 101, "octocat")
	want := "Your Slack account is no longer linked to GitHub @octocat. Run /pullcue connect to link again."
	if got := f.command(command(alice, " Disconnect ")).PlainText(); got != want {
		t.Errorf("one link: %q, want %q", got, want)
	}

	f.link(t, alice, 101, "octocat")
	f.link(t, alice, 102, "octocat-work")
	f.link(t, bob, 103, "hubber")
	want = "Your Slack account is no longer linked to GitHub @octocat and @octocat-work. Run /pullcue connect to link again."
	if got := f.command(command(alice, "DISCONNECT all")).PlainText(); got != want {
		t.Errorf("two links: %q, want %q", got, want)
	}
	if got := f.logins(t, alice); len(got) != 0 {
		t.Errorf("alice still has %v", got)
	}
	if got := f.logins(t, bob); len(got) != 1 {
		t.Errorf("bob has %v, want his one link kept", got)
	}
	if got := f.command(command(alice, "disconnect")).PlainText(); got != none {
		t.Errorf("again: %q, want %q", got, none)
	}
}

func TestStoreFailure(t *testing.T) {
	f := newFixture(t, failingStore{store.NewMemory()})
	want := "Something went wrong. Try again in a minute."
	for _, text := range []string{"connect", "disconnect"} {
		if got := f.command(command(alice, text)).PlainText(); got != want {
			t.Errorf("%s: %q, want %q", text, got, want)
		}
	}
	if !strings.Contains(f.log.String(), "the store is down") {
		t.Errorf("the failure was not logged: %s", f.log)
	}
}

func TestCommandTextNotLogged(t *testing.T) {
	for _, st := range []store.Store{store.NewMemory(), failingStore{store.NewMemory()}} {
		f := newFixture(t, st)
		f.link(t, alice, 101, "octocat")
		f.command(command(alice, "connect secret-words"))
		f.command(command(alice, "disconnect secret-words"))
		f.command(command(alice, "secret-words"))
		if s := f.log.String(); strings.Contains(s, "secret-words") || strings.Contains(s, "github.example") {
			t.Errorf("the log holds the command's text or a link: %s", s)
		}
	}
}

func TestUserDeactivated(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.link(t, alice, 102, "octocat-work")
	f.link(t, bob, 103, "hubber")

	f.ui.UserChanged(ctx, slackapp.UserChange{User: alice})
	if got := f.logins(t, alice); len(got) != 2 {
		t.Fatalf("an ordinary change left %v, want both links", got)
	}

	f.choose(t, customRepo())
	before := f.repo(t, apiRepo)
	f.ui.UserChanged(ctx, slackapp.UserChange{User: alice, Deactivated: true})
	if got := f.logins(t, alice); len(got) != 0 {
		t.Errorf("deactivated user still has %v", got)
	}
	// The settings are the GitHub account's, so they stay.
	if got := f.repo(t, apiRepo); !reflect.DeepEqual(got, before) {
		t.Errorf("deactivated user's settings = %+v, want %+v", got, before)
	}
	if got := f.logins(t, bob); len(got) != 1 {
		t.Errorf("bob has %v, want his one link kept", got)
	}
}

// The event takes the ping off a rule too, and tells the channel. It finds the user
// whatever tenant it gives them.
func TestUserDeactivatedWhoIsPinged(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	r, err := f.db.AddRule(ctx, records.Rule{Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}},
		Channel: chat.Channel{ID: "C1"}, Ping: records.Ping{User: alice}, SavedBy: bob, SavedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	event := slackapp.UserChange{User: chat.User{Tenant: "E9", ID: alice.ID}, Handle: "@alice"}
	f.ui.UserChanged(ctx, event)
	if stored, _, _ := f.db.Rule(ctx, r.Number); stored.Version != r.Version {
		t.Error("an ordinary change of the user changed the rule")
	}

	event.Deactivated = true
	f.ui.UserChanged(ctx, event)
	const note = "PullCue removed the ping from rule 1 (acme/api), because @U1's Slack account has been deactivated."
	if m := <-f.notes.posted; m.PlainText() != note || !m.Small {
		t.Errorf("note %q, small %v", m.PlainText(), m.Small)
	}
	if stored, _, err := f.db.Rule(ctx, r.Number); err != nil || stored.Ping != (records.Ping{}) || stored.SavedBy != bob {
		t.Errorf("stored %+v, %v", stored, err)
	}
	if got := f.logins(t, alice); len(got) != 0 {
		t.Errorf("alice still has %v", got)
	}
	// Slack sends the event again when the profile of a deactivated user changes.
	f.ui.UserChanged(ctx, event)
	if n := len(f.notes.CallsOf(chattest.OpPost)); n != 1 {
		t.Errorf("%d notes, want 1", n)
	}
	if strings.Contains(f.log.String(), "PULLCUE_ALERTS_TO") {
		t.Errorf("the log warns of a user that alerts do not go to: %s", f.log)
	}
}

func TestDeactivatedUserThatAlertsGoTo(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.ui.UserChanged(ctx, slackapp.UserChange{User: bob, Handle: "@bob", Deactivated: true})
	const want = `level=WARN msg="the Slack user that PULLCUE_ALERTS_TO names has been deactivated, so alerts reach nobody" name=@bob chat_user=U2`
	if n := strings.Count(f.log.String(), want); n != 1 {
		t.Errorf("warned %d times, want once: %s", n, f.log)
	}
}

func TestUserDeactivatedFails(t *testing.T) {
	f := newFixture(t, failingStore{store.NewMemory()})
	f.ui.UserChanged(ctx, slackapp.UserChange{User: alice, Deactivated: true})
	if !strings.Contains(f.log.String(), `level=ERROR msg="could not remove everything stored about a deactivated chat user" chat_user=U1`) {
		t.Errorf("log: %s", f.log)
	}
}

func TestNamed(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{"a"}, "@a"},
		{[]string{"a", "b"}, "@a and @b"},
		{[]string{"a", "b", "c"}, "@a, @b and @c"},
	} {
		if got := named(c.in); got != c.want {
			t.Errorf("named(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}
