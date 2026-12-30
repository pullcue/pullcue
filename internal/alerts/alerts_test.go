// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package alerts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

var (
	channel = Destination{Channel: chat.Channel{ID: "C1"}}
	public  = Problem{Key: "github-public", Level: "Error", Title: "The GitHub App is public", Lines: []string{"Danger."}}
	failing = Problem{Key: "webhooks", Level: "Error", Title: "Webhooks are failing", Lines: []string{"One.", "Two."}, Wait: 7*time.Minute + 30*time.Second}
	offline = Problem{Key: SocketKey, Level: "Error", Title: "A copy of PullCue is not connected to Slack", Lines: []string{"Down."}}
)

// gate sees every call one copy makes to the store and the chat platform.
type gate struct {
	// before and after run around a call, which op names. An error from
	// before stops the call. One from after is what the call returns, though
	// it was made.
	before, after func(op string) error
}

// do makes a call. If ctx is cancelled while it is made, the call takes
// effect and its answer is lost.
func (g *gate) do(ctx context.Context, op string, call func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if g.before != nil {
		if err := g.before(op); err != nil {
			return err
		}
	}
	err := call()
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	if g.after != nil {
		if aerr := g.after(op); aerr != nil {
			return aerr
		}
	}
	return err
}

// gatedStore is a store behind a gate. It names the writes of an alert by
// what they do.
type gatedStore struct {
	store.Store
	g *gate
}

func (s gatedStore) Get(ctx context.Context, key string) (r store.Record, err error) {
	err = s.g.do(ctx, "get "+key, func() (err error) { r, err = s.Store.Get(ctx, key); return })
	return r, err
}

func (s gatedStore) List(ctx context.Context, prefix string) (rs []store.Record, err error) {
	err = s.g.do(ctx, "list "+prefix, func() (err error) { rs, err = s.Store.List(ctx, prefix); return })
	return rs, err
}

func (s gatedStore) Create(ctx context.Context, r store.Record) (v store.Version, err error) {
	err = s.g.do(ctx, "create "+r.Key, func() (err error) { v, err = s.Store.Create(ctx, r); return })
	return v, err
}

func (s gatedStore) Delete(ctx context.Context, key string) error {
	return s.g.do(ctx, "delete "+key, func() error { return s.Store.Delete(ctx, key) })
}

func (s gatedStore) Put(ctx context.Context, r store.Record) (v store.Version, err error) {
	op := "put " + r.Key
	has := func(field string) bool { return strings.Contains(string(r.Value), `"`+field+`"`) }
	if strings.HasPrefix(r.Key, "alerts/") {
		switch {
		case has("resolution"):
			op = "put resolution"
		case has("message_ref") && !has("gone_since"):
			op = "put ref"
		case has("claimed_at") && !has("message_ref"):
			op = "put claim"
		}
	}
	err = s.g.do(ctx, op, func() (err error) { v, err = s.Store.Put(ctx, r); return })
	return v, err
}

// gatedChat is the fake platform behind a gate.
type gatedChat struct {
	*chattest.Fake
	g *gate
}

func (c gatedChat) DM(ctx context.Context, to chat.User, m chat.Message) (ref chat.MessageRef, err error) {
	err = c.g.do(ctx, "dm", func() (err error) { ref, err = c.Fake.DM(ctx, to, m); return })
	return ref, err
}

func (c gatedChat) Post(ctx context.Context, to chat.Channel, m chat.Message) (ref chat.MessageRef, err error) {
	op := "post"
	if strings.HasPrefix(m.PlainText(), "PullCue will post") {
		op = "post hello"
	}
	err = c.g.do(ctx, op, func() (err error) { ref, err = c.Fake.Post(ctx, to, m); return })
	return ref, err
}

func (c gatedChat) Edit(ctx context.Context, ref chat.MessageRef, m chat.Message) error {
	return c.g.do(ctx, "edit", func() error { return c.Fake.Edit(ctx, ref, m) })
}

func (c gatedChat) CanPost(ctx context.Context, ch chat.Channel) (ok bool, err error) {
	err = c.g.do(ctx, "can post", func() (err error) { ok, err = c.Fake.CanPost(ctx, ch); return })
	return ok, err
}

func (c gatedChat) Join(ctx context.Context, ch chat.Channel) error {
	return c.g.do(ctx, "join", func() error { return c.Fake.Join(ctx, ch) })
}

// world is what every copy of PullCue shares: the store, the platform, the
// clock and what is wrong with the deployment.
type world struct {
	t     *testing.T
	store *store.Memory
	chat  *chattest.Fake
	to    Destination
	log   *bytes.Buffer

	mu      sync.Mutex
	now     time.Time
	present []Problem
	unknown []string
}

func newWorld(t *testing.T) *world {
	return &world{t: t, store: store.NewMemory(), chat: &chattest.Fake{}, to: channel, log: &bytes.Buffer{}, now: t0}
}

func (w *world) clock() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.now
}

func (w *world) pass(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.now = w.now.Add(d)
}

// set says what is wrong from now on.
func (w *world) set(present ...Problem) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.present = present
}

func (w *world) deployment(context.Context) Reading {
	w.mu.Lock()
	defer w.mu.Unlock()
	return Reading{Present: w.present, Unknown: w.unknown, Whole: true}
}

// copyOf is one running copy of PullCue.
type copyOf struct {
	*Runner
	w *world
	g *gate
	// down is whether its socket is.
	down  bool
	reads int
}

// start starts a copy, at the time it is.
func (w *world) start(name string) *copyOf {
	c := &copyOf{w: w, g: &gate{}}
	platform := gatedChat{w.chat, c.g}
	c.Runner = NewRunner(Deps{
		Records: records.New(gatedStore{w.store, c.g}), Sender: platform, Directory: platform, To: w.to,
		Deployment: func(ctx context.Context) Reading { c.reads++; return w.deployment(ctx) },
		Socket:     func() (Problem, bool) { return offline, c.down },
		Name:       name, Started: w.clock(), Version: "1.0.0", Host: "pullcue.example.com",
		Now: w.clock, Log: slog.New(slog.NewTextHandler(w.log, nil)),
	})
	return c
}

func (c *copyOf) first() *copyOf {
	c.w.t.Helper()
	if err := c.Check(context.Background()); err != nil {
		c.w.t.Fatal(err)
	}
	return c
}

// ticksNow runs a timed check.
func (c *copyOf) ticksNow() {
	c.w.t.Helper()
	if err := c.TimedCheck(context.Background()); err != nil {
		c.w.t.Fatal(err)
	}
}

// ticks lets an interval pass and runs a timed check, n times.
func (c *copyOf) ticks(n int) {
	c.w.t.Helper()
	for range n {
		c.w.pass(Interval)
		c.ticksNow()
	}
}

// messages are the messages sent, as they are now, by their first lines, but
// for the first message.
func (w *world) messages() []string {
	out := []string{}
	for _, c := range w.chat.Calls() {
		if c.Op != chattest.OpPost && c.Op != chattest.OpDM {
			continue
		}
		m, _ := w.chat.Message(c.Ref)
		if line, _, _ := strings.Cut(m.PlainText(), "\n"); !strings.HasPrefix(line, "PullCue will post") {
			out = append(out, line)
		}
	}
	return out
}

func (w *world) hellos() int {
	n := 0
	for _, c := range w.chat.Calls() {
		if strings.HasPrefix(c.Message.PlainText(), "PullCue will post") {
			n++
		}
	}
	return n
}

func (w *world) want(when string, messages ...string) {
	w.t.Helper()
	if got := w.messages(); !slices.Equal(got, messages) {
		w.t.Fatalf("%s: messages %q, want %q", when, got, messages)
	}
}

func (w *world) alerts() []records.Alert {
	w.t.Helper()
	as, err := records.New(w.store).Alerts(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	return as
}

const (
	openWebhooks     = "🚨 Error: Webhooks are failing"
	resolvedWebhooks = "✅ Resolved: Webhooks are failing"
)

func TestAnAlertFromStartToEnd(t *testing.T) {
	w := newWorld(t)
	c := w.start("a").first()
	w.set(failing)
	c.ticks(2)
	w.want("5 minutes after it was found")
	c.ticks(1)
	w.want("10 minutes after it was found", openWebhooks)

	// Its lines change, which is no reason to edit it.
	more := failing
	more.Lines = []string{"Three."}
	w.set(more)
	c.ticks(3)
	// It is not judged for a while, which changes nothing.
	w.set()
	w.unknown = []string{"webhooks"}
	c.ticks(3)
	if n := len(w.chat.CallsOf(chattest.OpEdit)); n != 0 {
		t.Errorf("%d edits of an open alert", n)
	}
	w.want("while it is open", openWebhooks)

	w.unknown = nil
	c.ticks(2)
	w.want("5 minutes after it was gone", openWebhooks)
	c.ticks(1)
	w.want("10 minutes after it was gone", resolvedWebhooks)
	edits := w.chat.CallsOf(chattest.OpEdit)
	if len(edits) != 1 {
		t.Fatalf("%d edits, want 1", len(edits))
	}
	want := resolvedWebhooks + "\n\nOne.\nTwo.\n\nPriority: Error\nServer: PullCue 1.0.0 at pullcue.example.com\nStatus: Resolved at 2026-12-18 11:00 UTC, after 45 minutes."
	if got := edits[0].Message.PlainText(); got != want {
		t.Errorf("resolved: %q\nwant %q", got, want)
	}
	if as := w.alerts(); len(as) != 0 {
		t.Errorf("records left: %+v", as)
	}

	// The same problem later is a new one.
	w.set(failing)
	c.ticks(3)
	w.want("the next time", resolvedWebhooks, openWebhooks)
	for _, line := range []string{
		`level=INFO msg="alerts are on and go to this channel" channel=C1 joined=true`,
		`level=INFO msg="alert raised" alert=webhooks`,
		`level=INFO msg="alert resolved" alert=webhooks`,
	} {
		if !strings.Contains(w.log.String(), line) {
			t.Errorf("the log has no %s:\n%s", line, w.log)
		}
	}
	if n := strings.Count(w.log.String(), "alerts are on"); n != 1 {
		t.Errorf("alerts are on logged %d times", n)
	}
}

func TestRaisedAtOnceWithItsLevel(t *testing.T) {
	w := newWorld(t)
	warning := public
	warning.Key, warning.Level, warning.Title = "other", "Warning", "Something"
	w.set(public, warning)
	w.start("a").first()
	w.want("after the first check", "🚨 Error: The GitHub App is public", "⚠️ Warning: Something")
	// The first message comes before them.
	if first := w.chat.Calls()[0].Message.PlainText(); !strings.HasPrefix(first, "PullCue will post here") {
		t.Errorf("the first message is %q", first)
	}
}

func TestAFlickerIsNotTold(t *testing.T) {
	w := newWorld(t)
	c := w.start("a").first()
	for range 5 {
		w.set(failing)
		c.ticks(2)
		w.set()
		c.ticks(1)
	}
	w.want("after five flickers")

	// One that is gone for one check is not resolved.
	w.set(failing)
	c.ticks(3)
	for range 5 {
		w.set()
		c.ticks(2)
		w.set(failing)
		c.ticks(1)
	}
	w.want("after five gaps", openWebhooks)
	if n := len(w.chat.CallsOf(chattest.OpEdit)); n != 0 {
		t.Errorf("%d edits", n)
	}
}

func TestARestartRepeatsNothing(t *testing.T) {
	w := newWorld(t)
	w.set(failing, public)
	w.start("a").first().ticks(3)
	want := []string{"🚨 Error: The GitHub App is public", openWebhooks}
	w.want("before", want...)
	for range 3 {
		w.pass(time.Hour)
		w.start("a").first().ticks(3)
	}
	w.want("after three restarts", want...)
	if n := w.hellos(); n != 1 {
		t.Errorf("%d first messages, want 1", n)
	}
}

// What was seen before a stop has to last again, whichever check first finds
// it after the stop, and in whichever copy.
func TestAStopStartsTheWaitAgain(t *testing.T) {
	for _, how := range []string{"found at the start", "found later", "the first check fails", "found by the second copy to start"} {
		w := newWorld(t)
		w.set(failing)
		w.start("a").first()
		w.pass(3 * time.Hour)
		c := w.start("a")
		switch how {
		case "found at the start":
			c.first()
		case "the first check fails":
			c.g.before = func(string) error { return errors.New("the store is broken") }
			if err := c.Check(context.Background()); err == nil {
				t.Fatal("Check worked")
			}
			c.g.before = nil
			c.ticks(1)
		default:
			w.set()
			w.unknown = []string{"webhooks"}
			c.first()
			if how == "found by the second copy to start" {
				w.pass(time.Second)
				c = w.start("b").first()
			}
			w.unknown = nil
			w.set(failing)
			c.ticks(1)
		}
		c.ticks(1)
		w.want(how + ": 5 minutes after it was seen again")
		c.ticks(1)
		w.want(how+": 10 minutes after it was seen again", openWebhooks)
	}
}

func TestPutRightDuringAStop(t *testing.T) {
	w := newWorld(t)
	w.set(failing)
	w.start("a").first().ticks(1)
	w.pass(time.Hour)
	// The log still shows the failures until GitHub has sent another webhook.
	c := w.start("a").first()
	c.ticks(1)
	w.set()
	c.ticks(5)
	w.want("after the stop")
	if as := w.alerts(); len(as) != 0 {
		t.Errorf("records left: %+v", as)
	}
}

// A copy that keeps crashing does not keep a healthy one from telling, however
// long before the healthy one's checks it starts, and does not tell by itself
// what it has only just started to look at.
func TestACrashingCopyBesideAHealthyOne(t *testing.T) {
	for _, every := range []time.Duration{Interval, Interval + 10*time.Second} {
		for _, before := range []time.Duration{time.Second, time.Minute, Recent - time.Second, Recent, 4 * time.Minute, Interval - time.Second} {
			w := newWorld(t)
			a := w.start("a").first()
			w.set(failing)
			// The crashing copy starts that long before the healthy one's
			// first timed check, and again each time. It gets to a timed
			// check of its own only if it lives for an interval.
			var b *copyOf
			for at := time.Second; at <= time.Hour; at += time.Second {
				w.pass(time.Second)
				switch since := at - (Interval - before); {
				case since >= 0 && since%every == 0:
					b = w.start("b").first()
				case since > 0 && since%every == Interval:
					b.ticksNow()
				}
				if at%Interval == 0 {
					a.ticksNow()
				}
				if at == 15*time.Minute {
					w.want(fmt.Sprintf("restarts every %v, %v before: 15 minutes in", every, before), openWebhooks)
				}
			}
			w.want(fmt.Sprintf("restarts every %v, %v before: an hour in", every, before), openWebhooks)
		}
	}

	w := newWorld(t)
	w.set(failing)
	for range 5 {
		w.start("b").first()
		w.pass(Interval)
	}
	w.want("by first checks alone")
}

// A copy that ran all along has not stopped, though it could not check while
// the store was down. What was seen before that has lasted, also if it was seen
// before this copy took over from another.
func TestAStoreThatWasDownIsNoStop(t *testing.T) {
	w := newWorld(t)
	w.set(failing)
	w.start("a").first()
	w.pass(time.Minute)
	c := w.start("b").first()
	c.g.before = func(op string) error {
		if op == "get alert_check" {
			return errors.New("the store is down")
		}
		return nil
	}
	for range 4 {
		w.pass(Interval)
		if err := c.TimedCheck(context.Background()); err == nil {
			t.Fatal("a check worked while the store was down")
		}
	}
	w.want("while the store is down")
	c.g.before = nil
	c.ticks(1)
	w.want("the first check after it", openWebhooks)
}

func TestAUserGetsADM(t *testing.T) {
	w := newWorld(t)
	user := chat.User{Tenant: "T1", ID: "U1"}
	w.to = Destination{User: user}
	w.set(public)
	c := w.start("a")
	c.g.before = func(op string) error {
		if op == "can post" || op == "join" {
			t.Errorf("a user as the destination: %s", op)
		}
		return nil
	}
	c.first()
	if dms := w.chat.CallsOf(chattest.OpDM); len(dms) != 2 || dms[0].User != user || dms[1].User != user {
		t.Errorf("DMs %+v, want two to the user", dms)
	}
	if strings.Contains(w.log.String(), "joined") {
		t.Errorf("the log says joined:\n%s", w.log)
	}
	w.set()
	c.ticks(3)
	w.want("once resolved", "✅ Resolved: The GitHub App is public")
}

// The log line at startup names a user whom alerts go to, or gives the ID alone.
func TestTheLogNamesTheUser(t *testing.T) {
	user := chat.User{ID: "U1"}
	tests := []struct {
		name string
		chat func(*chattest.Fake)
		want string
	}{
		{"a name", func(f *chattest.Fake) { f.Handles = map[chat.User]string{user: "@dana"} }, `msg="alerts are on and go to this person" chat_user=U1 name=@dana` + "\n"},
		{"no name", func(*chattest.Fake) {}, `msg="alerts are on and go to this person" chat_user=U1` + "\n"},
		{"no answer", func(f *chattest.Fake) { f.HandleErr = errors.New("ratelimited") }, `msg="alerts are on and go to this person" chat_user=U1` + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.to = Destination{User: user}
			tt.chat(w.chat)
			w.start("a").first()
			if !strings.Contains(w.log.String(), tt.want) {
				t.Errorf("the log has no %q:\n%s", tt.want, w.log)
			}
		})
	}
}

func TestJoin(t *testing.T) {
	w := newWorld(t)
	w.chat.NoPost = map[chat.Channel]bool{w.to.Channel: true}
	c := w.start("a").first()
	c.ticks(2)
	if got := w.chat.Joins(); len(got) != 1 || w.hellos() != 1 {
		t.Errorf("joins %v and %d first messages, want one of each", got, w.hellos())
	}
	if !strings.Contains(w.log.String(), `"alerts are on and go to this channel" channel=C1 joined=true`) {
		t.Errorf("log:\n%s", w.log)
	}

	// It is in the channel already.
	w = newWorld(t)
	w.start("a").first()
	if got := w.chat.Joins(); len(got) != 0 {
		t.Errorf("joined a channel it is in: %v", got)
	}
}

func TestAPrivateChannelUntilSomeoneInvitesIt(t *testing.T) {
	w := newWorld(t)
	w.chat.NoPost = map[chat.Channel]bool{w.to.Channel: true}
	w.chat.JoinErr = chat.Permanent(errors.New("slack conversations.join: channel_not_found"))
	w.chat.Fail(chattest.ErrPermanent)
	w.set(public)
	c := w.start("a").first()
	c.ticks(2)
	f, failed := c.LastFailure()
	want := Failure{At: w.clock(), Reason: "PullCue could not join the alerts channel C1: slack conversations.join: channel_not_found"}
	if !failed || f != want {
		t.Errorf("LastFailure = %+v, %v; want %+v", f, failed, want)
	}
	for _, line := range []string{`level=WARN msg="could not join the alerts channel" channel=C1 err=`, `"alerts are on and go to this channel" channel=C1 joined=false`} {
		if !strings.Contains(w.log.String(), line) {
			t.Errorf("the log has no %s:\n%s", line, w.log)
		}
	}

	w.chat.Fail(nil)
	w.chat.NoPost = nil
	c.ticks(2)
	w.want("once invited", "🚨 Error: The GitHub App is public")
	if w.hellos() != 1 {
		t.Errorf("%d first messages, want 1", w.hellos())
	}
	if f, failed := c.LastFailure(); failed {
		t.Errorf("LastFailure after a post = %+v", f)
	}
}

// What is wrong with the channel is over once PullCue is in it, even with
// nothing to post, and once a post has worked.
func TestAFailedJoinIsForgotten(t *testing.T) {
	refused := chat.Permanent(errors.New("refused"))
	w := newWorld(t)
	w.start("a").first()
	w.chat.NoPost = map[chat.Channel]bool{w.to.Channel: true}
	w.chat.JoinErr = refused
	c := w.start("a").first()
	if _, failed := c.LastFailure(); !failed {
		t.Fatal("no LastFailure after a join that failed")
	}
	w.chat.NoPost = nil
	c.ticks(1)
	if f, failed := c.LastFailure(); failed {
		t.Errorf("LastFailure once it is in the channel = %+v", f)
	}

	w.chat.NoPost = map[chat.Channel]bool{w.to.Channel: true}
	c = w.start("a").first()
	w.set(public)
	c.ticks(1)
	w.want("a post that works", "🚨 Error: The GitHub App is public")
	if f, failed := c.LastFailure(); failed {
		t.Errorf("LastFailure after a post that worked = %+v", f)
	}
}

// Once a copy knows that the first message was sent, it does not ask again.
func TestTheFirstMessageIsClaimedOncePerCopy(t *testing.T) {
	w := newWorld(t)
	w.start("a").first()
	c, claims := w.start("a"), 0
	c.g.before = func(op string) error {
		if op == "create alert_hello/C1" {
			claims++
		}
		return nil
	}
	c.first().ticks(3)
	if claims != 1 || w.hellos() != 1 {
		t.Errorf("claimed %d times and sent %d, want 1 each", claims, w.hellos())
	}
}

// The bot is removed from the channel while PullCue runs.
func TestJoinsAgainAfterBeingRemoved(t *testing.T) {
	w := newWorld(t)
	c := w.start("a").first()
	w.chat.NoPost = map[chat.Channel]bool{w.to.Channel: true}
	w.chat.Fail(chattest.ErrPermanent)
	w.set(public)
	c.ticks(1)
	w.chat.Fail(nil)
	c.ticks(1)
	if got := w.chat.Joins(); len(got) != 1 {
		t.Errorf("joins %v, want one", got)
	}
	w.want("after joining again", "🚨 Error: The GitHub App is public")
}

func TestThePlatformCannotTellWhetherItIsInTheChannel(t *testing.T) {
	w := newWorld(t)
	w.chat.CanPostErr = chattest.ErrRetryable
	w.set(public)
	c := w.start("a").first()
	w.want("after the first check", "🚨 Error: The GitHub App is public")
	if got := w.chat.Joins(); len(got) != 0 {
		t.Errorf("joined %v", got)
	}
	w.chat.CanPostErr = nil
	w.chat.NoPost = map[chat.Channel]bool{w.to.Channel: true}
	c.ticks(1)
	if got := w.chat.Joins(); len(got) != 1 {
		t.Errorf("did not ask again: joins %v", got)
	}
}

func TestAFailedPostIsTriedAgain(t *testing.T) {
	for _, fail := range []error{chattest.ErrRetryable, chattest.ErrPermanent} {
		w := newWorld(t)
		c := w.start("a").first()
		w.set(public)
		w.chat.Fail(fail)
		c.ticks(2)
		w.want("while it fails")
		if f, failed := c.LastFailure(); !failed || f.Reason != fail.Error() || !f.At.Equal(w.clock()) {
			t.Errorf("LastFailure = %+v, %v", f, failed)
		}
		if want := `level=WARN msg="could not send an alert" alert=github-public err=`; strings.Count(w.log.String(), want) != 2 {
			t.Errorf("the log does not have %s twice:\n%s", want, w.log)
		}
		w.chat.Fail(nil)
		c.ticks(3)
		w.want("after it works", "🚨 Error: The GitHub App is public")
		if _, failed := c.LastFailure(); failed {
			t.Error("LastFailure after a success")
		}
	}
}

func TestAFailedEdit(t *testing.T) {
	for _, permanent := range []bool{false, true} {
		w := newWorld(t)
		w.set(public)
		c := w.start("a").first()
		w.set()
		c.ticks(2)
		line := "could not mark an alert as resolved in its message; trying again"
		w.chat.Fail(chattest.ErrRetryable)
		if permanent {
			line = "alert resolved, but its message could not be changed to say so"
			w.chat.Fail(chattest.ErrPermanent)
		}
		c.ticks(1)
		if !strings.Contains(w.log.String(), `level=WARN msg="`+line+`" alert=github-public err=`) {
			t.Errorf("log:\n%s", w.log)
		}
		if as := w.alerts(); permanent != (len(as) == 0) {
			t.Errorf("permanent %v: records %+v", permanent, as)
		}
		settledAt := w.clock()
		w.chat.Fail(nil)
		c.ticks(2)
		if permanent {
			w.want("after a failure for good", "🚨 Error: The GitHub App is public")
			continue
		}
		w.want("after it works", "✅ Resolved: The GitHub App is public")
		edits := w.chat.CallsOf(chattest.OpEdit)
		if len(edits) != 1 || !strings.Contains(edits[0].Message.PlainText(), settledAt.Format("15:04")+" UTC") {
			t.Errorf("edits %+v, want one that gives the time it was settled", edits)
		}
		if len(w.alerts()) != 0 {
			t.Errorf("records left: %+v", w.alerts())
		}
	}
}

func TestTheStoreFails(t *testing.T) {
	broken := errors.New("the store is broken")
	for _, op := range []string{"list alerts/", "get alert_check", "put alert_check"} {
		w := newWorld(t)
		c := w.start("a").first()
		w.set(public)
		c.g.before = func(o string) error {
			if o == op {
				return broken
			}
			return nil
		}
		w.pass(Interval)
		if err := c.TimedCheck(context.Background()); !errors.Is(err, broken) {
			t.Errorf("%s fails: %v", op, err)
		}
		w.want(op + " fails")
	}

	// One alert that cannot be written does not hold up the others, nor
	// does the first message.
	w := newWorld(t)
	other := public
	other.Key, other.Title = "other", "Other"
	w.set(public, other)
	c := w.start("a")
	c.g.before = func(o string) error {
		if o == "create alerts/github-public" || o == "create alert_hello/C1" {
			return broken
		}
		return nil
	}
	if err := c.Check(context.Background()); !errors.Is(err, broken) {
		t.Errorf("Check: %v", err)
	}
	w.want("one fails", "🚨 Error: Other")
	c.g.before = nil
	c.ticks(1)
	w.want("both work", "🚨 Error: Other", "🚨 Error: The GitHub App is public")
	if w.hellos() != 1 {
		t.Errorf("%d first messages", w.hellos())
	}
}

func TestATimedCheckLeavesTheReadingToAnotherCopy(t *testing.T) {
	w := newWorld(t)
	a, b := w.start("a").first(), w.start("b").first()
	if a.reads != 1 || b.reads != 1 {
		t.Fatalf("the checks at startup read %d and %d times, want 1 each", a.reads, b.reads)
	}
	w.set(public)
	a.ticks(1)
	w.set()
	w.pass(Recent - 1)
	if err := b.TimedCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b.reads != 1 || !w.alerts()[0].GoneSince.IsZero() {
		t.Errorf("read %d times; alerts %+v", b.reads, w.alerts())
	}
	w.pass(1)
	if err := b.TimedCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b.reads != 2 || w.alerts()[0].GoneSince.IsZero() {
		t.Errorf("read %d times; alerts %+v", b.reads, w.alerts())
	}

	// The check at startup reads, however lately another copy did.
	if c := w.start("c").first(); c.reads != 1 {
		t.Errorf("a copy that has just started read %d times, want 1", c.reads)
	}

	// One that could not read everything leaves the reading to the others,
	// and its own not knowing changes nothing.
	a.Deployment = func(context.Context) Reading { return Reading{Unknown: []string{"github-public"}} }
	a.ticks(1)
	w.pass(time.Second)
	if err := b.TimedCheck(context.Background()); err != nil || b.reads != 3 {
		t.Errorf("after a reading that was not whole: read %d times, %v", b.reads, err)
	}

	// A time ahead of the clock, as another copy's may be, stops nothing.
	if err := records.New(w.store).PutAlertCheck(context.Background(), records.AlertCheck{FinishedAt: w.clock().Add(time.Hour), Complete: true}); err != nil {
		t.Fatal(err)
	}
	if err := b.TimedCheck(context.Background()); err != nil || b.reads != 4 {
		t.Errorf("read %d times, %v", b.reads, err)
	}
}

// A shutdown in the middle of a message neither strands its claim, nor sends
// it twice, nor begins another. The message goes, and an answer that a
// cancelled context would lose still arrives.
func TestAShutdownWhileSending(t *testing.T) {
	// stopAt returns a context that is cancelled during the first call op
	// names, which fails with err unless that is nil.
	stopAt := func(c *copyOf, name string, err error) context.Context {
		ctx, stop := context.WithCancel(context.Background())
		c.g.before = func(op string) error {
			if op != name {
				return nil
			}
			stop()
			return err
		}
		return ctx
	}
	stopped := func(err error) {
		t.Helper()
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the check ended with %v, want that it was cancelled", err)
		}
	}
	const open = "🚨 Error: The GitHub App is public"
	other := public
	other.Key = "other"

	for _, fail := range []error{nil, chattest.ErrRetryable} {
		w := newWorld(t)
		w.set(public, other)
		c := w.start("a")
		stopped(c.Check(stopAt(c, "post", fail)))
		as := w.alerts()
		if len(as) != 1 || as[0].ClaimedAt.IsZero() != (fail != nil) || (as[0].Ref == "") != (fail != nil) {
			t.Errorf("failure %v: alerts %+v", fail, as)
		}
		w.start("a").first()
		w.want("after a restart", open, open)
	}

	// One whose record is there already is not begun either.
	w := newWorld(t)
	w.set(public, other)
	w.chat.Fail(chattest.ErrRetryable)
	c := w.start("a").first()
	w.chat.Fail(nil)
	w.pass(Interval)
	stopped(c.TimedCheck(stopAt(c, "post", nil)))
	w.want("after the shutdown", open)

	// The first message.
	for _, fail := range []error{nil, chattest.ErrRetryable} {
		w = newWorld(t)
		c = w.start("a")
		stopped(c.Check(stopAt(c, "post hello", fail)))
		w.start("a").first()
		if w.hellos() != 1 {
			t.Errorf("failure %v: %d first messages after a restart, want 1", fail, w.hellos())
		}
	}
	// It is not begun after a shutdown.
	w = newWorld(t)
	c = w.start("a")
	stopped(c.Check(stopAt(c, "can post", nil)))
	if w.hellos() != 0 {
		t.Error("the first message was sent after the shutdown")
	}

	// An edit, after which the alert is cleared.
	w = newWorld(t)
	w.set(public)
	c = w.start("a").first()
	w.set()
	c.ticks(2)
	w.pass(Interval)
	if err := c.TimedCheck(stopAt(c, "edit", nil)); err != nil {
		t.Error(err)
	}
	w.want("after a shutdown during the edit", "✅ Resolved: The GitHub App is public")
	if as := w.alerts(); len(as) != 0 {
		t.Errorf("records left: %+v", as)
	}
}

// hung is a platform that never answers a message.
type hung struct{ *chattest.Fake }

func (hung) Post(ctx context.Context, _ chat.Channel, _ chat.Message) (chat.MessageRef, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// A platform that does not answer takes all of sendLimit, and the claim is
// still given up.
func TestAPlatformThatDoesNotAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.set(public)
		c := w.start("a")
		c.Sender = hung{w.chat}
		c.Now = time.Now
		start := time.Now()
		c.first()
		if took := time.Since(start); took != 2*sendLimit {
			t.Errorf("two messages took %v, want %v", took, 2*sendLimit)
		}
		if as := w.alerts(); len(as) != 1 || !as[0].ClaimedAt.IsZero() {
			t.Errorf("alerts %+v, want one that is not claimed", as)
		}
		c.Sender = w.chat
		c.first()
		w.want("once it answers", "🚨 Error: The GitHub App is public")
		if w.hellos() != 1 {
			t.Errorf("%d first messages, want 1", w.hellos())
		}
	})
	if sendLimit+recordLimit >= ClaimPending {
		t.Error("a claim is given up on before the copy that made it is done")
	}
}

// slowEdit is a platform that takes nearly all of sendLimit to edit.
type slowEdit struct{ *chattest.Fake }

func (p slowEdit) Edit(ctx context.Context, ref chat.MessageRef, m chat.Message) error {
	time.Sleep(sendLimit - time.Second)
	return p.Fake.Edit(ctx, ref, m)
}

// Clearing an alert has its own time, however long the edit took.
func TestASlowEdit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.set(public)
		c := w.start("a").first()
		w.set()
		c.ticks(2)
		c.Sender = slowEdit{w.chat}
		c.g.before = func(op string) error {
			if op == "put alerts/github-public" {
				time.Sleep(2 * time.Second)
			}
			return nil
		}
		c.ticks(1)
		w.want("after the edit", "✅ Resolved: The GitHub App is public")
		if as := w.alerts(); len(as) != 0 {
			t.Errorf("records left: %+v", as)
		}
	})
}

// silent is a platform that never says whether the bot is in a channel.
type silent struct{ *chattest.Fake }

func (silent) CanPost(ctx context.Context, _ chat.Channel) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

func TestAPlatformThatNeverSaysWhetherItIsInTheChannel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.set(public)
		c := w.start("a")
		c.Directory = silent{w.chat}
		start := time.Now()
		c.first()
		if took := time.Since(start); took != sendLimit {
			t.Errorf("the check took %v, want %v", took, sendLimit)
		}
		w.want("after it", "🚨 Error: The GitHub App is public")
	})
}

func TestAReferenceThatCannotBeStored(t *testing.T) {
	w := newWorld(t)
	w.set(public)
	c := w.start("a")
	c.g.before = func(op string) error {
		if op == "put ref" {
			return errors.New("the store is broken")
		}
		return nil
	}
	c.first()
	c.g.before = nil
	c.ticks(3)
	w.want("it is not sent again", "🚨 Error: The GitHub App is public")
	if !strings.Contains(w.log.String(), "level=ERROR") {
		t.Errorf("log:\n%s", w.log)
	}
	w.set()
	c.ticks(1)
	w.set(public)
	c.ticks(1)
	w.want("the next time", "🚨 Error: The GitHub App is public", "🚨 Error: The GitHub App is public")
}

func TestTheSocket(t *testing.T) {
	const open, resolved = "🚨 Error: A copy of PullCue is not connected to Slack", "✅ Resolved: A copy of PullCue is not connected to Slack"
	last := func(w *world) string {
		edits := w.chat.CallsOf(chattest.OpEdit)
		return edits[len(edits)-1].Message.PlainText()
	}
	both := func(a, b *copyOf, n int) {
		for range n {
			a.ticks(1)
			if err := b.TimedCheck(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Two copies make one message, and the one that did not stays out of it.
	w := newWorld(t)
	a, b := w.start("a").first(), w.start("b").first()
	a.down, b.down = true, true
	both(a, b, 10)
	w.want("both down", open)
	// Its owner recovers, and the other is still down: a new message.
	a.down = false
	both(a, b, 3)
	w.want("one recovered", resolved, open)
	if strings.Contains(last(w), "has stopped") {
		t.Errorf("a copy that runs is said to have stopped: %q", last(w))
	}
	b.down = false
	both(a, b, 5)
	w.want("both recovered", resolved, resolved)
	if strings.Contains(last(w), "has stopped") {
		t.Errorf("a copy that runs is said to have stopped: %q", last(w))
	}

	// The owner stops, and a copy whose socket is well ends its alert.
	w = newWorld(t)
	a, b = w.start("a").first(), w.start("b").first()
	a.down = true
	a.ticks(1)
	b.ticks(4)
	w.want("not yet", open)
	b.ticks(1)
	w.want("ended", resolved)
	if !strings.HasSuffix(last(w), ". The copy that reported this has stopped.") {
		t.Errorf("resolved: %q", last(w))
	}

	// An alert of the same copy's last run is another's.
	w = newWorld(t)
	a = w.start("a").first()
	a.down = true
	a.ticks(1)
	w.pass(time.Minute)
	w.start("a").first().ticks(5)
	w.want("after a restart", resolved)
}

// phase is a stretch of time with a problem or without it.
type phase struct {
	present bool
	ticks   int
}

// life is a problem that comes, goes and comes back.
var life = []phase{{true, 8}, {false, 8}, {true, 8}}

// A copy is killed just before or just after any one of its calls, and
// starts again. No message is sent twice. One is lost only if the copy was
// killed between its claim and its sending, and left unresolved only if
// between its sending and the write of its reference.
func TestACrashAtAnyCall(t *testing.T) {
	killed := errors.New("killed")
	for _, p := range []Problem{public, failing} {
		for _, after := range []bool{false, true} {
			for n, done := 1, false; !done; n++ {
				w := newWorld(t)
				var c *copyOf
				calls, diedAt, died := 0, "", -1
				current := 0
				start := func() {
					c = w.start("a")
					dead := false
					c.g.before = func(op string) error {
						if dead {
							return killed
						}
						calls++
						if calls == n && !after {
							dead, diedAt, died = true, op, current
							return killed
						}
						return nil
					}
					c.g.after = func(op string) error {
						if calls == n && after && !dead {
							dead, diedAt, died = true, op, current
							return killed
						}
						return nil
					}
				}
				run := func(check func(context.Context) error) {
					was := died
					_ = check(context.Background())
					if died != was {
						w.pass(10 * time.Second)
						start()
						if err := c.Check(context.Background()); err != nil {
							t.Fatal(err)
						}
					}
				}
				start()
				run(c.Check)
				var open, total int
				for i, ph := range life {
					current = i
					w.set()
					if ph.present {
						w.set(p)
					}
					for range ph.ticks {
						w.pass(Interval)
						run(c.TimedCheck)
					}
					at := fmt.Sprintf("%s, killed at call %d (%s, after %v, phase %d), phase %d", p.Key, n, diedAt, after, died, i)
					messages := w.messages()
					stillOpen := 0
					for _, m := range messages {
						if strings.HasPrefix(m, "🚨 Error: ") {
							stillOpen++
						}
					}
					lost := died == i && (diedAt == "post" && !after || diedAt == "put claim" && after)
					if ph.present {
						want := total + 1
						if lost {
							want = total
						}
						if len(messages) != want {
							t.Fatalf("%s: messages %q, want %d", at, messages, want)
						}
						if !lost && stillOpen != open+1 {
							t.Fatalf("%s: messages %q, want %d open", at, messages, open+1)
						}
						total = len(messages)
						continue
					}
					if len(messages) != total {
						t.Fatalf("%s: messages %q, want %d", at, messages, total)
					}
					mayStay := died == 0 && (diedAt == "post" && after || diedAt == "put ref" && !after)
					if stillOpen != 0 && !mayStay {
						t.Fatalf("%s: messages %q are still open", at, messages)
					}
					open = stillOpen
				}
				helloLost := diedAt == "post hello" && !after || diedAt == "create alert_hello/C1" && after
				if h := w.hellos(); h > 1 || h == 0 && !helloLost {
					t.Fatalf("killed at call %d (%s, after %v): %d first messages", n, diedAt, after, h)
				}
				done = died < 0
			}
		}
	}
}

// stale is a store that says the last reading of the deployment's problems was
// not complete, so that every check reads them.
type stale struct{ store.Store }

func (s stale) Get(ctx context.Context, key string) (store.Record, error) {
	r, err := s.Store.Get(ctx, key)
	if key == "alert_check" {
		r.Value = bytes.Replace(r.Value, []byte(`"complete":true`), []byte(`"complete":false`), 1)
	}
	return r, err
}

// Another copy runs a whole check just before any one call of the first. It
// sees the same, or the opposite, as when a problem comes or goes at that
// moment. Each time the problem comes there is one message, and an open
// problem is never left with a message that says it is over.
func TestASecondCopyAtAnyCall(t *testing.T) {
	for _, p := range []Problem{public, failing} {
		for _, opposite := range []bool{false, true} {
			for _, fresh := range []bool{false, true} {
				for n, done := 1, false; !done; n++ {
					w := newWorld(t)
					a, b := w.start("a"), w.start("b")
					b.Records = records.New(stale{w.store})
					calls, ran, isPresent := 0, "", false
					interrupt := func(op string) error {
						if calls++; calls != n {
							return nil
						}
						ran = op
						if opposite == isPresent {
							w.set()
						} else {
							w.set(p)
						}
						check := b.TimedCheck
						if fresh {
							check = b.Check
						}
						if err := check(context.Background()); err != nil {
							t.Fatal(err)
						}
						w.set()
						if isPresent {
							w.set(p)
						}
						return nil
					}
					a.g.before = interrupt
					a.first()
					for i, ph := range life {
						w.set()
						if isPresent = ph.present; isPresent {
							w.set(p)
						}
						a.g.before = interrupt
						a.ticks(ph.ticks)
						// What it did near the end gets the time to play out.
						a.g.before = nil
						a.ticks(4)
						at := fmt.Sprintf("%s, opposite %v, fresh %v, before call %d (%s), phase %d", p.Key, opposite, fresh, n, ran, i)
						messages := w.messages()
						open := 0
						for _, m := range messages {
							if strings.HasPrefix(m, "🚨 Error: ") {
								open++
							}
						}
						wantOpen := 0
						if ph.present {
							wantOpen = 1
						}
						if open != wantOpen {
							t.Fatalf("%s: messages %q, want %d open", at, messages, wantOpen)
						}
						// Seeing the opposite for a moment is a change of
						// state of its own only for a problem told at once.
						most := i/2 + 1
						if opposite && p.Wait == 0 {
							most++
						}
						if len(messages) > most {
							t.Fatalf("%s: messages %q, want at most %d", at, messages, most)
						}
					}
					if w.hellos() != 1 {
						t.Fatalf("before call %d (%s): %d first messages", n, ran, w.hellos())
					}
					done = ran == ""
				}
			}
		}
	}
}

// The problem comes back, and stays, at any one call of the check that
// resolves its alert: either another copy sees it there at that moment, or
// the copy is killed just before or just after the call and sees it when it
// starts again. There must be one message that says it is open.
func TestAProblemThatComesBackWhileItIsResolved(t *testing.T) {
	killed := errors.New("killed")
	for _, p := range []Problem{public, failing} {
		for _, how := range []string{"another copy", "killed before", "killed after"} {
			for n, done := 1, false; !done; n++ {
				w := newWorld(t)
				w.set(p)
				a, b := w.start("a").first(), w.start("b").first()
				b.Records = records.New(stale{w.store})
				a.ticks(3)
				w.set()
				a.ticks(2)

				calls, at, dead := 0, "", false
				a.g.before = func(op string) error {
					if dead {
						return killed
					}
					if calls++; calls != n {
						return nil
					}
					at = op
					switch how {
					case "another copy":
						w.set(p)
						if err := b.TimedCheck(context.Background()); err != nil {
							t.Fatal(err)
						}
					case "killed before":
						dead = true
						return killed
					}
					return nil
				}
				a.g.after = func(string) error {
					if calls == n && how == "killed after" {
						dead = true
						return killed
					}
					return nil
				}
				w.pass(Interval)
				if err := a.TimedCheck(context.Background()); err != nil && !dead {
					t.Fatal(err)
				}
				w.set(p)
				w.pass(10 * time.Second)
				w.start("a").first().ticks(6)

				open := 0
				for _, m := range w.messages() {
					if strings.HasPrefix(m, "🚨 Error: ") {
						open++
					}
				}
				if got := w.messages(); open != 1 || len(got) > 2 {
					t.Errorf("%s, %s call %d (%s): messages %q, want one open and at most one other", p.Key, how, n, at, got)
				}
				done = at == ""
			}
		}
	}
}

// Two copies check at the same moment, over and over.
func TestTwoCopiesAtOnce(t *testing.T) {
	for range 100 {
		w := newWorld(t)
		w.set(public, failing)
		copies := []*copyOf{w.start("a"), w.start("b")}
		quiet := slog.New(slog.DiscardHandler)
		together := func(first bool) {
			var wg sync.WaitGroup
			for _, c := range copies {
				c.Log = quiet
				c.Records = records.New(stale{w.store})
				wg.Go(func() {
					if err := c.check(context.Background(), first); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
		}
		together(true)
		for range 4 {
			w.pass(Interval)
			together(false)
		}
		got := w.messages()
		slices.Sort(got)
		if want := []string{"🚨 Error: The GitHub App is public", openWebhooks}; !slices.Equal(got, want) {
			t.Fatalf("messages %q, want %q", got, want)
		}
		w.set()
		for range 4 {
			w.pass(Interval)
			together(false)
		}
		got = w.messages()
		slices.Sort(got)
		if want := []string{"✅ Resolved: The GitHub App is public", resolvedWebhooks}; !slices.Equal(got, want) {
			t.Fatalf("messages %q, want %q", got, want)
		}
		forms := map[chat.MessageRef]string{}
		for _, e := range w.chat.CallsOf(chattest.OpEdit) {
			text := e.Message.PlainText()
			if was, ok := forms[e.Ref]; ok && was != text {
				t.Fatalf("two resolved forms: %q and %q", was, text)
			}
			forms[e.Ref] = text
		}
		if w.hellos() != 1 || len(w.alerts()) != 0 {
			t.Fatalf("%d first messages, records %+v", w.hellos(), w.alerts())
		}
	}
}
