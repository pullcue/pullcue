// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package chat

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestPlainText(t *testing.T) {
	tests := []struct {
		name string
		msg  Message
		want string
	}{
		{"empty", Message{}, ""},
		{"text", NewMessage(Line{Text("Your PR is fully approved")}), "Your PR is fully approved"},
		{"lines", NewMessage(Line{Text("one")}, Line{}, Line{Text("three")}), "one\n\nthree"},
		{
			"spans",
			NewMessage(
				Line{Text("Required checks failed")},
				Line{Link("https://github.com/acme/api/pull/1423", "acme/api #1423"), Text("  Add <rate> & limiting")},
				Line{Text("by "), MentionUser(User{Tenant: "T1", ID: "U1"}), Text(" in "), MentionChannel(Channel{ID: "C1"})},
				Line{Link("https://example.com/x", "")},
			),
			"Required checks failed\nacme/api #1423  Add <rate> & limiting\nby @U1 in #C1\nhttps://example.com/x",
		},
		{"settings link", NewMessage(Line{Text("Change this in "), SettingsLink("App Home")}), "Change this in App Home"},
		{
			"a card, then lines",
			Message{
				Card: &Card{
					Title: Line{Link("https://github.com/acme/api/pull/1423", "PR 1423"), Text(" is fully approved")},
					Body:  []Line{{Strong("Add rate limiting")}},
				},
				Lines: []Line{{Text("Approved by alice")}},
			},
			"PR 1423 is fully approved\nAdd rate limiting\nApproved by alice",
		},
		{
			"a summary in place of the card's title",
			Message{
				Summary: Line{Link("https://github.com/acme/api/pull/1423", "PR 1423"), Text("  Add rate limiting")},
				Card:    &Card{Title: Line{Strong("Add rate limiting")}, Subtitle: Line{Text("acme/api")}},
				Lines:   []Line{{Text("carol")}},
			},
			"PR 1423  Add rate limiting\nacme/api\ncarol",
		},
		{
			"a profile and code, and no images",
			NewMessage(Line{IconImage(IconMerged), Image("https://example.com/a.png", "carol"), Text("by "),
				Profile(User{ID: "U1"}, "@carol"), Text(" into "), Code("main")}),
			"by @carol into main",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.msg.PlainText(); got != tt.want {
				t.Errorf("PlainText() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPermanent(t *testing.T) {
	base := errors.New("channel_not_found")
	if Permanent(nil) != nil {
		t.Error("Permanent(nil) is not nil")
	}
	p := Permanent(base)
	if !IsPermanent(p) || p.Error() != "channel_not_found" || !errors.Is(p, base) {
		t.Errorf("Permanent: %v, permanent %v, is base %v", p, IsPermanent(p), errors.Is(p, base))
	}
	wrapped := fmt.Errorf("posting: %w", p)
	if !IsPermanent(wrapped) {
		t.Error("a wrapped permanent error is not permanent")
	}
	if IsPermanent(base) || IsPermanent(nil) || IsPermanent(fmt.Errorf("x: %w", base)) {
		t.Error("an unmarked error is permanent")
	}
}

// The marks of an error that may be tried again say more of it, survive wrapping,
// and are none of each other.
func TestMarks(t *testing.T) {
	base := errors.New("the platform's answer")
	limited := func(err error) bool { _, ok := IsRateLimited(err); return ok }
	marks := map[string]struct {
		mark func(error) error
		is   func(error) bool
	}{
		"permanent":    {Permanent, IsPermanent},
		"rate limited": {func(err error) error { return RateLimited(err, time.Minute) }, limited},
		"unclear":      {Unclear, IsUnclear},
		"no access":    {NoAccess, LacksAccess},
	}
	for name, m := range marks {
		if m.mark(nil) != nil {
			t.Errorf("%s: a nil error is marked", name)
		}
		err := fmt.Errorf("posting: %w", m.mark(base))
		if !m.is(err) || !errors.Is(err, base) || err.Error() != "posting: the platform's answer" {
			t.Errorf("%s: %v", name, err)
		}
		for other, o := range marks {
			if other != name && o.is(err) {
				t.Errorf("an error marked %s is %s too", name, other)
			}
		}
		if m.is(base) || m.is(nil) {
			t.Errorf("%s: an unmarked error is marked", name)
		}
	}
	if wait, _ := IsRateLimited(RateLimited(base, time.Minute)); wait != time.Minute {
		t.Errorf("the wait is %v", wait)
	}
	if wait, ok := IsRateLimited(RateLimited(base, -time.Minute)); wait != 0 || !ok {
		t.Errorf("a wait that is negative is %v", wait)
	}
}

// Small print is read last, after an empty line.
func TestPlainTextOfSmallPrint(t *testing.T) {
	m := Message{Lines: []Line{{Text("One")}}, SmallPrint: []Line{{Text("Two")}, {Text("Three")}}}
	if got, want := m.PlainText(), "One\n\nTwo\nThree"; got != want {
		t.Errorf("PlainText() = %q, want %q", got, want)
	}
	m.Lines = nil
	if got, want := m.PlainText(), "Two\nThree"; got != want {
		t.Errorf("small print alone: PlainText() = %q, want %q", got, want)
	}
}

// A callout is read after the summary and before the card's subtitle.
func TestPlainTextOfACallout(t *testing.T) {
	m := Message{
		Summary: Line{Text("PR 7")},
		Callout: Line{Text("For review: "), MentionGroup(Group{ID: "S1"})},
		Card:    &Card{Title: Line{Text("Title")}, Subtitle: Line{Text("acme/api")}},
	}
	if got, want := m.PlainText(), "PR 7\nFor review: @S1\nacme/api"; got != want {
		t.Errorf("PlainText() = %q, want %q", got, want)
	}
}
