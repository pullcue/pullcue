// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

import (
	"errors"
	"slices"
	"testing"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/records"
)

// A DM that fails does not hold up the pull request's channels, and the other way
// round: the author and each channel are destinations of their own.
func TestAFailedDMDoesNotHoldUpTheChannels(t *testing.T) {
	for name, fail := range map[string]error{"tried again": chattest.ErrRetryable, "refused": chattest.ErrPermanent} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.addRule(t, modes(rule(chan1, false), records.ModeThread, records.ModeThread, records.ModeThread))
			e.deliver(t, open())
			e.wantPosts(t, "opened", 1)

			e.chat.FailOp(chattest.OpDM, fail)
			want := 0
			if errors.Is(fail, chattest.ErrRetryable) {
				want = 1
				e.deliverFailing(t, approvedPR())
				e.deliverFailing(t, approvedPR())
			} else {
				e.deliver(t, approvedPR())
				e.deliver(t, approvedPR())
			}
			if got := len(e.replies()); got != 1 {
				t.Fatalf("%d replies while the DM fails, want 1", got)
			}
			e.shows(t, chan1, records.PostApproved, chat.IconApproved)

			e.chat.FailOp(chattest.OpDM, nil)
			e.catchUp(t)
			e.deliver(t, approvedPR())
			if got := len(e.dms()); got != want {
				t.Errorf("%d DMs in the end, want %d", got, want)
			}
			if got := len(e.replies()); got != 1 {
				t.Errorf("%d replies in the end, want 1", got)
			}
		})
	}
}

// An offer that fails does not hold up the channel post.
func TestAFailedOfferDoesNotHoldUpThePost(t *testing.T) {
	e := newEnv(t)
	e.noRecord(t)
	e.addRule(t, rule(chan1, false))
	e.chat.FailOp(chattest.OpDM, chattest.ErrRetryable)
	e.deliverFailing(t, open())
	e.wantPosts(t, "the offer failed", 1)

	e.chat.FailOp(chattest.OpDM, nil)
	e.catchUp(t)
	e.wantPosts(t, "the offer was sent", 1)
	if got := e.offers(); !slices.Equal(got, []string{offerDM}) {
		t.Errorf("offers = %q, want one", got)
	}
}

// A reaction the platform refuses holds up nothing.
func TestARefusedReactionIsDropped(t *testing.T) {
	e := newEnv(t)
	e.addRule(t, modes(rule(chan1, false), records.ModeEmoji, records.ModeEmoji, records.ModeEmoji))
	e.deliver(t, open())
	e.chat.FailOp(chattest.OpReact, chattest.ErrPermanent)
	e.deliver(t, approvedPR())
	if got := len(e.dms()); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}
	e.shows(t, chan1, records.PostApproved, chat.IconApproved)
}
