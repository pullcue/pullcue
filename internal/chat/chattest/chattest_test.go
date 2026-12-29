// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package chattest

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/pullcue/pullcue/internal/chat"
)

func TestFake(t *testing.T) {
	ctx := context.Background()
	var f Fake
	user := chat.User{Tenant: "T1", ID: "U1"}
	channel := chat.Channel{ID: "C1"}
	msg := chat.NewMessage(chat.Line{chat.Text("hello")})

	dm, err := f.DM(ctx, user, msg)
	if err != nil || dm == "" {
		t.Fatalf("DM: %q, %v", dm, err)
	}
	edited := chat.NewMessage(chat.Line{chat.Text("edited")})
	if err := f.Edit(ctx, dm, edited); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Message(dm); got.PlainText() != "edited" {
		t.Errorf("after the edit: %q", got.PlainText())
	}

	post, err := f.Post(ctx, channel, msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Reply(ctx, post, msg, true); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := f.React(ctx, post, "tada"); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.Reactions(post); !slices.Equal(got, []string{"tada"}) {
		t.Errorf("reactions %v", got)
	}
	var ops []Op
	for _, c := range f.Calls() {
		ops = append(ops, c.Op)
	}
	if want := []Op{OpDM, OpEdit, OpPost, OpReply, OpReact, OpReact}; !slices.Equal(ops, want) {
		t.Errorf("ops %v, want %v", ops, want)
	}
	if r := f.CallsOf(OpReply); len(r) != 1 || r[0].Ref != post || !r[0].AlsoInChannel {
		t.Errorf("replies %+v", r)
	}

	if _, err := f.Reply(ctx, "nothing", msg, false); !chat.IsPermanent(err) {
		t.Errorf("a reply to an unknown message: %v", err)
	}

	f.Fail(ErrRetryable)
	if _, err := f.Post(ctx, channel, msg); !errors.Is(err, ErrRetryable) || chat.IsPermanent(err) {
		t.Errorf("a retryable failure: %v", err)
	}
	f.Fail(ErrPermanent)
	if err := f.Edit(ctx, dm, msg); !chat.IsPermanent(err) {
		t.Errorf("a permanent failure: %v", err)
	}
	f.Fail(nil)
	if n := len(f.Calls()); n != 6 {
		t.Errorf("%d calls recorded, want the 6 that succeeded", n)
	}

	f.Names = map[chat.User]string{user: "Dev"}
	f.NoPost = map[chat.Channel]bool{{ID: "C2"}: true}
	if name, _ := f.DisplayName(ctx, user); name != "Dev" {
		t.Errorf("name %q", name)
	}
	if h, _ := f.Handle(ctx, user); h != user.ID {
		t.Errorf("handle %q, want the ID", h)
	}
	f.Handles = map[chat.User]string{user: "@dev"}
	if h, _ := f.Handle(ctx, user); h != "@dev" {
		t.Errorf("handle %q", h)
	}
	f.HandleErr = ErrRetryable
	if _, err := f.Handle(ctx, user); !errors.Is(err, ErrRetryable) {
		t.Errorf("Handle with HandleErr set: %v", err)
	}
	if ok, _ := f.CanPost(ctx, channel); !ok {
		t.Error("cannot post in C1")
	}
	if ok, _ := f.CanPost(ctx, chat.Channel{ID: "C2"}); ok {
		t.Error("can post in C2")
	}
	f.CanPostErr = ErrRetryable
	if ok, err := f.CanPost(ctx, channel); ok || !errors.Is(err, ErrRetryable) {
		t.Errorf("CanPost with CanPostErr set: %v, %v", ok, err)
	}
	f.CanPostErr = nil

	other := chat.Channel{ID: "C2"}
	f.JoinErr = ErrPermanent
	if err := f.Join(ctx, other); !chat.IsPermanent(err) {
		t.Errorf("Join with JoinErr set: %v", err)
	}
	if ok, _ := f.CanPost(ctx, other); ok || len(f.Joins()) != 0 {
		t.Errorf("after a failed join: can post %v, joins %v", ok, f.Joins())
	}
	f.JoinErr = nil
	for range 2 {
		if err := f.Join(ctx, other); err != nil {
			t.Fatal(err)
		}
	}
	if ok, _ := f.CanPost(ctx, other); !ok || !slices.Equal(f.Joins(), []chat.Channel{other, other}) {
		t.Errorf("after two joins: can post %v, joins %v", ok, f.Joins())
	}
}

// A call whose answer is lost is carried out all the same.
func TestLoseOp(t *testing.T) {
	ctx := context.Background()
	var f Fake
	msg := chat.NewMessage(chat.Line{chat.Text("hello")})
	post, err := f.Post(ctx, chat.Channel{ID: "C1"}, msg)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []Op{OpPost, OpEdit, OpReact} {
		f.LoseOp(op, ErrRetryable)
	}
	_, perr := f.Post(ctx, chat.Channel{ID: "C1"}, msg)
	eerr, rerr := f.Edit(ctx, post, chat.NewMessage()), f.React(ctx, post, "tada")
	for _, err := range []error{perr, eerr, rerr} {
		if !errors.Is(err, ErrRetryable) {
			t.Errorf("a lost answer gives %v", err)
		}
	}
	if len(f.CallsOf(OpPost)) != 2 || len(f.CallsOf(OpEdit)) != 1 || !slices.Equal(f.Reactions(post), []string{"tada"}) {
		t.Errorf("calls %+v", f.Calls())
	}
	f.LoseOp(OpPost, nil)
	f.FailOp(OpPost, ErrRetryable)
	if _, err := f.Post(ctx, chat.Channel{ID: "C1"}, msg); err == nil {
		t.Error("the post did not fail")
	}
	if n := f.Tries(OpPost); n != 3 {
		t.Errorf("%d posts tried, want 3", n)
	}
}
