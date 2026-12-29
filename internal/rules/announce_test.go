// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package rules

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// notes gives the notes posted so far, after waiting for any still being
// posted.
func (fx fixture) notes(t *testing.T) []chattest.Call {
	t.Helper()
	fx.svc.waitForNotes()
	return fx.dir.CallsOf(chattest.OpPost)
}

// checkNote checks that a note is one small line in the channel that
// mentions user and then says text.
func checkNote(t *testing.T, c chattest.Call, user chat.User, text string) {
	t.Helper()
	if c.Channel != channel {
		t.Errorf("note in %v, want %v", c.Channel, channel)
	}
	want := chat.Message{Lines: []chat.Line{{chat.MentionUser(user), chat.Text(text)}}, Small: true}
	if got := c.Message.PlainText(); got != want.PlainText() || !c.Message.Small || len(c.Message.Lines) != 1 || c.Message.Lines[0][0] != chat.MentionUser(user) {
		t.Errorf("note %+v\nwant %q, small", c.Message, want.PlainText())
	}
}

func TestAddChangeAndDeleteAreAnnounced(t *testing.T) {
	fx := newFixture(t)
	e := goodEdit()
	e.RequireLabels = "frontend, urgent"
	e.ExcludeLabels = "wip, draft"
	added, err := fx.svc.Add(ctx, dev, e)
	if err != nil {
		t.Fatal(err)
	}
	notes := fx.notes(t)
	if len(notes) != 1 {
		t.Fatalf("%d notes after an add, want 1", len(notes))
	}
	checkNote(t, notes[0], dev,
		" added a channel notification: acme/api, acme/web (team acme/payments, must have frontend and urgent, skip if labelled wip or draft).")

	e = EditOf(added)
	e.Team = ""
	e.RequireLabels, e.ExcludeLabels = "", ""
	e.Repositories = "api"
	changed, err := fx.svc.Change(ctx, other, e)
	if err != nil {
		t.Fatal(err)
	}
	notes = fx.notes(t)
	if len(notes) != 2 {
		t.Fatalf("%d notes after a change, want 2", len(notes))
	}
	checkNote(t, notes[1], other, " changed the channel notification for acme/api, acme/web "+
		"(team acme/payments, must have frontend and urgent, skip if labelled wip or draft). It is now for acme/api.")

	if err := fx.svc.Delete(ctx, dev, changed.Number, changed.Version); err != nil {
		t.Fatal(err)
	}
	notes = fx.notes(t)
	if len(notes) != 3 {
		t.Fatalf("%d notes after a delete, want 3", len(notes))
	}
	checkNote(t, notes[2], dev, " deleted the channel notification for acme/api.")

	// Deleting a rule that is not there changes nothing, and says nothing.
	if err := fx.svc.Delete(ctx, dev, changed.Number, changed.Version); err != nil {
		t.Fatal(err)
	}
	if n := len(fx.notes(t)); n != 3 {
		t.Errorf("%d notes after deleting a deleted rule, want 3", n)
	}
}

// TestNotesSumUpANotification checks that the team and the labels stay apart
// from the sentence around them, and that a change that the summary does not
// show is not told as one that it does.
func TestNotesSumUpANotification(t *testing.T) {
	const all = "acme/api, acme/web (team acme/payments, must have frontend)"
	fx := newFixture(t)
	fx.svc.platform = "Slack"
	e := goodEdit()
	e.RequireLabels, e.ExcludeLabels = "frontend", ""
	added, err := fx.svc.Add(ctx, dev, e)
	if err != nil {
		t.Fatal(err)
	}
	// Notes are sent in the background, so each is waited for before the next.
	fx.notes(t)
	// Only the person it pings changes.
	e = EditOf(added)
	e.Ping = pingsDana
	changed, err := fx.svc.Change(ctx, dev, e)
	if err != nil {
		t.Fatal(err)
	}
	fx.notes(t)
	removePings(t, fx.svc, 1)
	fx.notes(t)
	now, found, err := fx.db.Rule(ctx, changed.Number)
	if err != nil || !found {
		t.Fatalf("the rule: found %v, %v", found, err)
	}
	if err := fx.svc.Delete(ctx, dev, now.Number, now.Version); err != nil {
		t.Fatal(err)
	}

	want := []chat.Line{
		{chat.MentionUser(dev), chat.Text(" added a channel notification: " + all + ".")},
		{chat.MentionUser(dev), chat.Text(" changed the channel notification for " + all + ".")},
		{chat.Text("PullCue removed the ping from the channel notification for " + all + ", because "), chat.MentionUser(dana), chat.Text("'s Slack account has been deactivated.")},
		{chat.MentionUser(dev), chat.Text(" deleted the channel notification for " + all + ".")},
	}
	notes := fx.notes(t)
	if len(notes) != len(want) {
		t.Fatalf("%d notes, want %d", len(notes), len(want))
	}
	for i, n := range notes {
		if got, want := n.Message.PlainText(), (chat.Message{Lines: want[i : i+1]}).PlainText(); got != want {
			t.Errorf("note %d is %q\nwant %q", i, got, want)
		}
	}
}

func TestARefusalIsNotAnnounced(t *testing.T) {
	fx := newFixture(t)
	fx.gh.perms["acme/secret hubot"] = githubapp.PermissionRead
	added, err := fx.svc.Add(ctx, other, Edit{Channel: channel, Org: "acme", Repositories: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	before := len(fx.notes(t))

	// octocat cannot read acme/secret, so cannot add, change or delete it.
	if _, err := fx.svc.Add(ctx, dev, Edit{Channel: channel, Org: "acme", Repositories: "secret"}); err == nil {
		t.Error("the add was not refused")
	}
	e := EditOf(added)
	e.RequireLabels = "nothing-has-this"
	if _, err := fx.svc.Change(ctx, dev, e); err == nil {
		t.Error("the change was not refused")
	}
	if err := fx.svc.Delete(ctx, dev, added.Number, added.Version); err == nil {
		t.Error("the delete was not refused")
	}
	// A change of a version that is no longer the rule's is refused too.
	stale := EditOf(added)
	if _, err := fx.svc.Change(ctx, other, stale); err != nil {
		t.Fatal(err)
	}
	before++
	if _, err := fx.svc.Change(ctx, other, stale); err == nil {
		t.Error("the stale change was not refused")
	}
	// Someone with no linked account is refused.
	if err := fx.svc.Delete(ctx, nobody, added.Number, added.Version); err == nil {
		t.Error("the unlinked delete was not refused")
	}
	if n := len(fx.notes(t)); n != before {
		t.Errorf("%d notes, want %d", n, before)
	}
}

func TestAFailedNoteLeavesTheChangeInPlace(t *testing.T) {
	fx := newFixture(t)
	var buf strings.Builder
	svc := NewService(Deps{Records: fx.db, GitHub: fx.gh, Directory: fx.dir, Sender: fx.dir, Now: func() time.Time { return now },
		Log: slog.New(slog.NewTextHandler(&buf, nil))})
	fx.dir.Fail(chattest.ErrRetryable)

	added, err := svc.Add(ctx, dev, goodEdit())
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	e := EditOf(added)
	e.OnClose = records.ModeNone
	changed, err := svc.Change(ctx, dev, e)
	if err != nil {
		t.Fatalf("change: %v", err)
	}
	if stored, _, _ := fx.db.Rule(ctx, added.Number); stored.Version != changed.Version || stored.OnClose != records.ModeNone {
		t.Errorf("stored %+v", stored)
	}
	if err := svc.Delete(ctx, dev, changed.Number, changed.Version); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if n := fx.ruleNumbers(t); len(n) != 0 {
		t.Errorf("rules %v", n)
	}
	svc.waitForNotes()
	log := buf.String()
	if strings.Count(log, "level=WARN") != 3 || strings.Count(log, "rule=1 channel=C1") != 3 {
		t.Errorf("log %s", log)
	}
}

// heldSender hands over each post's context, and holds the post until it
// is released.
type heldSender struct {
	chattest.Fake
	posts   chan context.Context
	release chan struct{}
}

func (s *heldSender) Post(ctx context.Context, _ chat.Channel, _ chat.Message) (chat.MessageRef, error) {
	s.posts <- ctx
	<-s.release
	return "", nil
}

// A slow platform does not hold up the answer to the form, and a note
// outlives the request that started it, up to a limit of its own.
func TestANoteIsPostedApartFromTheSave(t *testing.T) {
	fx := newFixture(t)
	sender := &heldSender{posts: make(chan context.Context, 1), release: make(chan struct{})}
	svc := NewService(Deps{Records: fx.db, GitHub: fx.gh, Directory: fx.dir, Sender: sender, Now: func() time.Time { return now }})
	defer svc.waitForNotes()
	defer close(sender.release)
	reqCtx, cancel := context.WithCancel(ctx)
	start := time.Now()
	if _, err := svc.Add(reqCtx, dev, goodEdit()); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case noteCtx := <-sender.posts:
		if err := noteCtx.Err(); err != nil {
			t.Errorf("the note's context ended with the request's: %v", err)
		}
		d, ok := noteCtx.Deadline()
		if !ok || d.Before(start.Add(announceLimit)) || d.After(time.Now().Add(announceLimit)) {
			t.Errorf("deadline %v after the start, want %v", d.Sub(start), announceLimit)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no note was posted")
	}
}

// A service with no Sender saves and posts nothing.
func TestNoSenderNoNotes(t *testing.T) {
	fx := newFixture(t)
	svc := NewService(Deps{Records: fx.db, GitHub: fx.gh, Directory: fx.dir, Now: func() time.Time { return now }})
	if _, err := svc.Add(ctx, dev, goodEdit()); err != nil {
		t.Fatal(err)
	}
	svc.waitForNotes()
	if calls := fx.dir.Calls(); len(calls) != 0 {
		t.Errorf("calls %+v", calls)
	}
}

// writeHook runs a function before a rule is written, once.
type writeHook struct {
	store.Store
	before func()
}

func (h *writeHook) Put(ctx context.Context, r store.Record) (store.Version, error) {
	if f := h.before; f != nil && strings.HasPrefix(r.Key, "rules/") {
		h.before = nil
		f()
	}
	return h.Store.Put(ctx, r)
}

var (
	dana      = chat.User{Tenant: "T1", ID: "U4"}
	pingsDana = records.Ping{User: dana}
)

// pinging stores a rule, and gives it as stored.
func (fx fixture) pinging(t *testing.T, p records.Ping, repos ...string) records.Rule {
	t.Helper()
	r := records.Rule{Channel: channel, Ping: p, OnMerge: records.ModeThread, SavedBy: other, SavedAt: now.Add(-time.Hour)}
	for i, name := range repos {
		r.Repositories = append(r.Repositories, records.RuleRepository{ID: records.RepositoryID(100 + i), Name: name})
	}
	r, err := fx.db.AddRule(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	r, _, err = fx.db.Rule(ctx, r.Number)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// removePings removes dana's pings, and checks how many there were.
func removePings(t *testing.T, svc *Service, want int) {
	t.Helper()
	if n, err := svc.RemovePings(ctx, dana.ID); n != want || err != nil {
		t.Errorf("RemovePings = %d, %v; want %d", n, err, want)
	}
}

func TestRemovePings(t *testing.T) { synctest.Test(t, testRemovePings) }

func testRemovePings(t *testing.T) {
	fx := newFixture(t)
	fx.svc.platform = "Slack"
	one := fx.pinging(t, pingsDana, "acme/api")
	// The tenant is that of whoever saved the rule.
	elsewhere := chat.User{Tenant: "E9", ID: dana.ID}
	several := fx.pinging(t, records.Ping{User: elsewhere}, "acme/api", "acme/web")
	var kept []records.Rule
	for _, p := range []records.Ping{{User: other}, {Group: chat.Group{ID: dana.ID}}, {}} {
		kept = append(kept, fx.pinging(t, p, "acme/api"))
	}
	removePings(t, fx.svc, 2)

	notes := fx.notes(t)
	want := []chat.Line{
		{chat.Text("PullCue removed the ping from the channel notification for acme/api, because "), chat.MentionUser(dana), chat.Text("'s Slack account has been deactivated.")},
		{chat.Text("PullCue removed the ping from the channel notification for acme/api, acme/web, because "), chat.MentionUser(elsewhere), chat.Text("'s Slack account has been deactivated.")},
	}
	if len(notes) != len(want) {
		t.Fatalf("%d notes, want %d", len(notes), len(want))
	}
	for i, n := range notes {
		if m := (chat.Message{Lines: want[i : i+1], Small: true}); n.Channel != channel || !reflect.DeepEqual(n.Message, m) {
			t.Errorf("note in %v: %+v\nwant %+v", n.Channel, n.Message, m)
		}
	}
	// Nothing else of the rules has changed, who saved them included.
	for _, r := range []records.Rule{one, several} {
		stored, _, err := fx.db.Rule(ctx, r.Number)
		if err != nil || stored.Version == r.Version {
			t.Fatalf("rule %d: %+v, %v", r.Number, stored, err)
		}
		if r.Ping, r.Version = (records.Ping{}), stored.Version; !reflect.DeepEqual(stored, r) {
			t.Errorf("stored\n%+v\nwant\n%+v", stored, r)
		}
	}
	for _, r := range kept {
		if stored, _, _ := fx.db.Rule(ctx, r.Number); stored.Version != r.Version {
			t.Errorf("rule %d was written: %+v", r.Number, stored)
		}
	}

	removePings(t, fx.svc, 0)
	if n := len(fx.notes(t)); n != 2 {
		t.Errorf("%d notes after a second call, want 2", n)
	}
	// Nobody is no user, so that a group is not taken off.
	if n, err := fx.svc.RemovePings(ctx, ""); n != 0 || err == nil {
		t.Errorf("RemovePings of nobody = %d, %v", n, err)
	}
}

// The handle of a group that was disabled is plain text in the note, not a mention.
func TestRemoveGroupPings(t *testing.T) {
	fx := newFixture(t)
	fx.svc.platform = "Slack"
	duty := chat.Group{ID: "S1"}
	r := fx.pinging(t, records.Ping{Group: duty}, "acme/api")
	kept := []records.Rule{fx.pinging(t, records.Ping{Group: chat.Group{ID: "S2"}}, "acme/api"),
		fx.pinging(t, records.Ping{User: chat.User{ID: duty.ID}}, "acme/api"), fx.pinging(t, records.Ping{}, "acme/api")}
	g := chat.UserGroup{Group: duty, Handle: "@payments-duty", Name: "Payments on call", Disabled: true}
	if n, err := fx.svc.RemoveGroupPings(ctx, g); n != 1 || err != nil {
		t.Errorf("RemoveGroupPings = %d, %v; want 1", n, err)
	}
	notes := fx.notes(t)
	want := chat.Message{Small: true, Lines: []chat.Line{{chat.Text("PullCue removed the ping from the channel notification for acme/api, because "),
		chat.Text("the user group @payments-duty has been disabled in Slack.")}}}
	if len(notes) != 1 || notes[0].Channel != channel || !reflect.DeepEqual(notes[0].Message, want) {
		t.Errorf("notes %+v\nwant %+v", notes, want)
	}
	stored, _, err := fx.db.Rule(ctx, r.Number)
	if r.Ping, r.Version = (records.Ping{}), stored.Version; err != nil || !reflect.DeepEqual(stored, r) {
		t.Errorf("stored\n%+v, %v\nwant\n%+v", stored, err, r)
	}
	for _, r := range kept {
		if stored, _, _ := fx.db.Rule(ctx, r.Number); stored.Version != r.Version {
			t.Errorf("rule %d was written: %+v", r.Number, stored)
		}
	}
	if n, err := fx.svc.RemoveGroupPings(ctx, chat.UserGroup{}); n != 0 || err == nil {
		t.Errorf("RemoveGroupPings of no group = %d, %v", n, err)
	}
}

// noteTimes records when each note is posted and how long it may take, and never
// posts the first.
type noteTimes struct {
	chattest.Fake
	at, limits []time.Duration
	start      time.Time
}

func (n *noteTimes) Post(ctx context.Context, c chat.Channel, m chat.Message) (chat.MessageRef, error) {
	d, _ := ctx.Deadline()
	n.at, n.limits = append(n.at, time.Since(n.start)), append(n.limits, time.Until(d))
	if len(n.at) == 1 {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return n.Fake.Post(ctx, c, m)
}

// The notes of one call are a second apart, each with the whole limit, whatever
// became of the one before. The caller does not wait for them.
func TestTheNotesOfRemovedPingsArePostedInTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := newFixture(t)
		for range 3 {
			fx.pinging(t, pingsDana, "acme/api")
		}
		sender := &noteTimes{start: time.Now()}
		svc := NewService(Deps{Records: fx.db, Sender: sender})
		removePings(t, svc, 3)
		if took := time.Since(sender.start); took != 0 {
			t.Errorf("RemovePings took %v", took)
		}
		svc.waitForNotes()
		if want := []time.Duration{0, announceLimit + announceEvery, announceLimit + 2*announceEvery}; !slices.Equal(sender.at, want) {
			t.Errorf("posted at %v, want %v", sender.at, want)
		}
		if want := slices.Repeat([]time.Duration{announceLimit}, 3); !slices.Equal(sender.limits, want) {
			t.Errorf("limits %v, want %v", sender.limits, want)
		}
	})
}

// Someone changes the rule, or deletes it, between the reading and the write.
func TestRemovePingsOfARuleThatChanges(t *testing.T) {
	for name, tt := range map[string]struct {
		change  func(*records.Rule)
		removed int
		ping    records.Ping
	}{
		"still pinging them":     {func(r *records.Rule) { r.OnMerge = records.ModeEmoji }, 1, records.Ping{}},
		"pinging someone else":   {func(r *records.Rule) { r.OnMerge, r.Ping.User = records.ModeEmoji, dev }, 0, records.Ping{User: dev}},
		"pinging nobody already": {func(r *records.Rule) { r.OnMerge, r.Ping = records.ModeEmoji, records.Ping{} }, 0, records.Ping{}},
		"deleted":                {nil, 0, records.Ping{}},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(t)
			r := fx.pinging(t, pingsDana, "acme/api")
			hook := &writeHook{Store: fx.st}
			hook.before = func() {
				if tt.change == nil {
					if err := fx.db.DeleteRule(ctx, r.Number); err != nil {
						t.Error(err)
					}
					return
				}
				changed := r
				tt.change(&changed)
				changed.SavedBy = dev
				if _, err := fx.db.PutRule(ctx, changed); err != nil {
					t.Error(err)
				}
			}
			svc := NewService(Deps{Records: records.New(hook), Sender: fx.dir, Platform: "Slack"})
			removePings(t, svc, tt.removed)
			svc.waitForNotes()
			if n := len(fx.dir.CallsOf(chattest.OpPost)); n != tt.removed {
				t.Errorf("%d notes, want %d", n, tt.removed)
			}
			stored, found, err := fx.db.Rule(ctx, r.Number)
			if err != nil || found == (tt.change == nil) || stored.Ping != tt.ping {
				t.Errorf("stored %+v, %v, %v", stored, found, err)
			}
			if found && (stored.OnMerge != records.ModeEmoji || stored.SavedBy != dev) {
				t.Errorf("the change was lost: %+v", stored)
			}
		})
	}
}

// Another copy of PullCue removes the ping between the reading and the write. One
// note is posted.
func TestRemovePingsByTwoCopies(t *testing.T) {
	fx := newFixture(t)
	fx.pinging(t, pingsDana, "acme/api")
	hook := &writeHook{Store: fx.st}
	hook.before = func() { removePings(t, fx.svc, 1) }
	other := NewService(Deps{Records: records.New(hook), Sender: fx.dir})
	removePings(t, other, 0)
	other.waitForNotes()
	if n := len(fx.notes(t)); n != 1 {
		t.Errorf("%d notes, want 1", n)
	}
}

// A note that cannot be posted is logged, and the ping stays removed.
func TestAFailedNoteLeavesThePingRemoved(t *testing.T) {
	fx := newFixture(t)
	fx.pinging(t, pingsDana, "acme/api")
	fx.dir.Fail(chattest.ErrRetryable)
	var buf strings.Builder
	svc := NewService(Deps{Records: fx.db, Sender: fx.dir, Log: slog.New(slog.NewTextHandler(&buf, nil))})
	removePings(t, svc, 1)
	svc.waitForNotes()
	if r, _, _ := fx.db.Rule(ctx, 1); r.Ping != (records.Ping{}) {
		t.Errorf("ping %+v", r.Ping)
	}
	if !strings.Contains(buf.String(), `level=WARN msg="could not tell a channel that its rule changed" rule=1 channel=C1`) {
		t.Errorf("log %s", buf.String())
	}
}
