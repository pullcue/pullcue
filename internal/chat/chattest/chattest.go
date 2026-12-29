// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package chattest is a fake chat platform for tests. It records what is
// sent and can be told to fail.
package chattest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/pullcue/pullcue/internal/chat"
)

// Op names a Sender operation.
type Op string

// The operations a Fake records.
const (
	OpDM    Op = "dm"
	OpPost  Op = "post"
	OpReply Op = "reply"
	OpEdit  Op = "edit"
	OpReact Op = "react"
)

// Call is one Sender call that was carried out.
type Call struct {
	Op Op
	// User is a DM's recipient.
	User chat.User
	// Channel is a post's channel.
	Channel chat.Channel
	// Ref is the message replied to, edited or reacted to, or for a DM or a
	// post the reference it returned.
	Ref chat.MessageRef
	// Message is what was sent, or the new content of an edit.
	Message chat.Message
	// AlsoInChannel is a reply's setting.
	AlsoInChannel bool
	// Reaction is a reaction's name.
	Reaction string
}

// ErrRetryable is a failure that trying again could fix, for Fail.
var ErrRetryable = errors.New("chattest: the platform is unavailable")

// ErrPermanent is a failure that trying again cannot fix, for Fail.
var ErrPermanent = chat.Permanent(errors.New("chattest: the destination is gone"))

// Fake implements chat.Sender and chat.Directory in memory. It is safe for
// concurrent use. The zero value is ready.
type Fake struct {
	// Names are the display names DisplayName gives. A user not in it is
	// named by their ID.
	Names map[chat.User]string
	// Handles are what Handle gives. A user not in it has their ID as the
	// handle.
	Handles map[chat.User]string
	// HandleErr, if set, is the error Handle gives for every user.
	HandleErr error
	// AccountOf, if set, answers Account. Without it every user is known and
	// active.
	AccountOf func(chat.User) (a chat.Account, known bool, err error)
	// NoPost are the channels CanPost answers no for. Join takes a channel
	// out of it.
	NoPost map[chat.Channel]bool
	// CanPostErr, if set, is the error CanPost gives for every channel, as
	// when the platform cannot be asked.
	CanPostErr error
	// JoinErr, if set, is the error Join gives for every channel, as for a
	// private one.
	JoinErr error

	mu        sync.Mutex
	fail      error
	failOps   map[Op]error
	loseOps   map[Op]error
	tries     map[Op]int
	calls     []Call
	joins     []chat.Channel
	messages  map[chat.MessageRef]chat.Message
	reactions map[chat.MessageRef][]string
	next      int
}

var (
	_ chat.Sender    = (*Fake)(nil)
	_ chat.Directory = (*Fake)(nil)
)

// Fail makes every Sender call from now on fail with err and record
// nothing. Fail(nil) makes them succeed again.
func (f *Fake) Fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = err
}

// FailOp makes every call of one operation from now on fail with err and
// record nothing, and leaves the others as they are. FailOp(op, nil) makes
// them succeed again.
func (f *Fake) FailOp(op Op, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failOps == nil {
		f.failOps = make(map[Op]error)
	}
	f.failOps[op] = err
}

// LoseOp makes every call of one operation from now on be carried out and
// recorded, and give err all the same, as when the platform's answer is lost.
// LoseOp(op, nil) lets the answers through again.
func (f *Fake) LoseOp(op Op, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loseOps == nil {
		f.loseOps = make(map[Op]error)
	}
	f.loseOps[op] = err
}

// Tries counts the calls of one operation, those that failed included.
func (f *Fake) Tries(op Op) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tries[op]
}

// failure counts a call of op, and is the error it gives if it is to fail. The
// caller holds mu.
func (f *Fake) failure(op Op) error {
	if f.tries == nil {
		f.tries = make(map[Op]int)
	}
	f.tries[op]++
	if f.fail != nil {
		return f.fail
	}
	return f.failOps[op]
}

// Calls returns the Sender calls that were carried out, in order.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// CallsOf returns the calls of one operation that were carried out, in order.
func (f *Fake) CallsOf(op Op) []Call {
	var out []Call
	for _, c := range f.Calls() {
		if c.Op == op {
			out = append(out, c)
		}
	}
	return out
}

// Message returns a sent message's current content, after any edits.
func (f *Fake) Message(ref chat.MessageRef) (chat.Message, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.messages[ref]
	return m, ok
}

// Reactions returns the reactions on a message, each once, in the order
// they were first added.
func (f *Fake) Reactions(ref chat.MessageRef) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reactions[ref])
}

// send records a call that creates a message and returns its reference.
func (f *Fake) send(c Call, prefix string) (chat.MessageRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failure(c.Op); err != nil {
		return "", err
	}
	f.next++
	ref := chat.MessageRef(fmt.Sprintf("%s/%d", prefix, f.next))
	if f.messages == nil {
		f.messages = make(map[chat.MessageRef]chat.Message)
	}
	f.messages[ref] = c.Message
	if c.Op != OpReply {
		c.Ref = ref
	}
	f.calls = append(f.calls, c)
	if err := f.loseOps[c.Op]; err != nil {
		return "", err
	}
	return ref, nil
}

// DM records a direct message. Its reference names a conversation, not the
// user, as a real platform's does.
func (f *Fake) DM(_ context.Context, to chat.User, msg chat.Message) (chat.MessageRef, error) {
	return f.send(Call{Op: OpDM, User: to, Message: msg}, "dm-"+to.ID)
}

// Post records a post in a channel.
func (f *Fake) Post(_ context.Context, to chat.Channel, msg chat.Message) (chat.MessageRef, error) {
	return f.send(Call{Op: OpPost, Channel: to, Message: msg}, to.ID)
}

// Reply records a reply. Replying to a message the fake never sent is a
// permanent error.
func (f *Fake) Reply(_ context.Context, to chat.MessageRef, msg chat.Message, alsoInChannel bool) (chat.MessageRef, error) {
	if !f.known(to) {
		return "", chat.Permanent(fmt.Errorf("chattest: no message %q", to))
	}
	return f.send(Call{Op: OpReply, Ref: to, Message: msg, AlsoInChannel: alsoInChannel}, string(to)+"/reply")
}

func (f *Fake) known(ref chat.MessageRef) bool {
	_, ok := f.Message(ref)
	return ok
}

// Edit records an edit and replaces the message's content. Editing a
// message the fake never sent is a permanent error.
func (f *Fake) Edit(_ context.Context, ref chat.MessageRef, msg chat.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failure(OpEdit); err != nil {
		return err
	}
	if _, ok := f.messages[ref]; !ok {
		return chat.Permanent(fmt.Errorf("chattest: no message %q", ref))
	}
	f.messages[ref] = msg
	f.calls = append(f.calls, Call{Op: OpEdit, Ref: ref, Message: msg})
	return f.loseOps[OpEdit]
}

// React records a reaction. Adding one that is already there succeeds and
// is recorded as a call, but the message keeps it once.
func (f *Fake) React(_ context.Context, ref chat.MessageRef, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failure(OpReact); err != nil {
		return err
	}
	if _, ok := f.messages[ref]; !ok {
		return chat.Permanent(fmt.Errorf("chattest: no message %q", ref))
	}
	if f.reactions == nil {
		f.reactions = make(map[chat.MessageRef][]string)
	}
	if !slices.Contains(f.reactions[ref], name) {
		f.reactions[ref] = append(f.reactions[ref], name)
	}
	f.calls = append(f.calls, Call{Op: OpReact, Ref: ref, Reaction: name})
	return f.loseOps[OpReact]
}

// DisplayName gives the user's name from Names, or their ID.
func (f *Fake) DisplayName(_ context.Context, u chat.User) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name, ok := f.Names[u]; ok {
		return name, nil
	}
	return u.ID, nil
}

// Handle gives the user's handle from Handles, or their ID, or fails with
// HandleErr if it is set.
func (f *Fake) Handle(_ context.Context, u chat.User) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.HandleErr != nil {
		return "", f.HandleErr
	}
	if h, ok := f.Handles[u]; ok {
		return h, nil
	}
	return u.ID, nil
}

// Account gives what AccountOf says of the user, or else an active account with
// the user's handle from Handles, or their ID.
func (f *Fake) Account(ctx context.Context, u chat.User) (chat.Account, bool, error) {
	if f.AccountOf != nil {
		return f.AccountOf(u)
	}
	handle, err := f.Handle(ctx, u)
	return chat.Account{Handle: handle}, err == nil, err
}

// CanPost answers yes unless the channel is in NoPost, or fails with
// CanPostErr if it is set.
func (f *Fake) CanPost(_ context.Context, c chat.Channel) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.CanPostErr != nil {
		return false, f.CanPostErr
	}
	return !f.NoPost[c], nil
}

// Join records the channel and lets CanPost answer yes for it, or fails with
// JoinErr if it is set and records nothing.
func (f *Fake) Join(_ context.Context, c chat.Channel) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.JoinErr != nil {
		return f.JoinErr
	}
	delete(f.NoPost, c)
	f.joins = append(f.joins, c)
	return nil
}

// Joins returns the channels joined, in order, one for each successful Join.
func (f *Fake) Joins() []chat.Channel {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.joins)
}
