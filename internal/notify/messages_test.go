// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// examplePR is the pull request of the examples in features.md.
var examplePR = records.PullRequest{
	Ref:        records.PRRef{Installation: 1, Repository: 2, Number: 1423},
	Repository: "acme/api",
	Title:      "Add rate limiting to /search",
	URL:        "https://github.com/acme/api/pull/1423",
	Approvers:  []string{"alice", "bob"},
}

// exampleReview is a review that requests changes on examplePR.
var exampleReview = records.ChangeRequest{Review: "PRR_1", Login: "carol",
	URL: "https://github.com/acme/api/pull/1423#pullrequestreview-1"}

func TestMessagesMatchTheExamples(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  chat.Message
		want string
		icon chat.Icon
	}{
		{
			"reviews complete",
			ReviewsCompleteMessage(examplePR, "https://github.com"),
			"PR 1423 is fully approved!\nacme/api\nAdd rate limiting to /search\nApproved by @alice, @bob",
			chat.IconApproved,
		},
		{
			"changes requested",
			ChangesRequestedMessage(examplePR, exampleReview, "https://github.com"),
			"Changes requested on PR 1423\nacme/api\nAdd rate limiting to /search\nRequested by @carol  ·  View review",
			chat.IconChangesRequested,
		},
		{
			"required checks failed",
			ChecksFailedMessage(examplePR, []githubapp.Check{
				{Name: "build", Result: "FAILURE", Required: true, URL: "https://github.com/acme/api/runs/1"},
				{Name: "test / integration", Result: "TIMED_OUT", URL: "https://github.com/acme/api/runs/2"},
			}),
			"Required checks failed on PR 1423\nacme/api\nAdd rate limiting to /search\nThe following checks failed:\n• build: failed\n• test / integration: timed out",
			chat.IconChecksFailed,
		},
		{
			"workflow failed",
			WorkflowFailedMessage(examplePR, githubapp.WorkflowRunEvent{
				Name: "deploy-staging", HeadBranch: "main",
				HeadSHA: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", URL: "https://github.com/acme/api/actions/runs/9",
			}),
			"A workflow failed after PR 1423 merged\nacme/api\nAdd rate limiting to /search\nThe deploy-staging workflow failed on main at a1b2c3d.",
			chat.IconWorkflowFailed,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.msg.PlainText(); got != tc.want {
				t.Errorf("text =\n%s\nwant\n%s", got, tc.want)
			}
			c := tc.msg.Card
			if c == nil {
				t.Fatal("no card")
			}
			if got := c.Title[1]; got.Kind != chat.SpanLink || got.URL != examplePR.URL || got.Text != "PR 1423" {
				t.Errorf("the title's pull request is %+v, want a link to it", got)
			}
			if got := c.Body[0][0]; got.Kind != chat.SpanText || !got.Strong || got.Text != examplePR.Title {
				t.Errorf("the body is %+v, want the title in bold", got)
			}
			if want := tc.icon; c.Icon != want {
				t.Errorf("icon = %q, want %q", c.Icon, want)
			}
		})
	}
}

func TestReviewsCompleteApprovers(t *testing.T) {
	m := ReviewsCompleteMessage(examplePR, "https://github.example.com")
	if got := m.Lines[0][1]; got.Kind != chat.SpanLink || got.URL != "https://github.example.com/alice" || got.Text != "@alice" {
		t.Errorf("first approver = %+v, want a link to the profile", got)
	}
	if got := ReviewsCompleteMessage(examplePR, "").Lines[0][1]; got.Kind != chat.SpanText || got.Text != "@alice" {
		t.Errorf("with no site, first approver = %+v, want text", got)
	}
	pr := examplePR
	pr.Approvers = []string{}
	if m := ReviewsCompleteMessage(pr, "https://github.com"); len(m.Lines) != 0 {
		t.Errorf("with no approvers, lines %q", m.PlainText())
	}
}

func TestChangesRequestedLinks(t *testing.T) {
	line := ChangesRequestedMessage(examplePR, exampleReview, "https://github.example.com").Lines[0]
	if got := line[1]; got != chat.Link("https://github.example.com/carol", "@carol") {
		t.Errorf("reviewer = %+v, want a link to the profile", got)
	}
	if got := line[len(line)-1]; got != chat.Link(exampleReview.URL, "View review") {
		t.Errorf("last span = %+v, want a link to the review", got)
	}
	if got := ChangesRequestedMessage(examplePR, exampleReview, "").Lines[0][1]; got != chat.Text("@carol") {
		t.Errorf("with no site, reviewer = %+v, want text", got)
	}

	ghost := exampleReview
	ghost.Login = ""
	if got := lineText(ChangesRequestedMessage(examplePR, ghost, "https://github.com").Lines[0]); got != "View review" {
		t.Errorf("with no reviewer, line %q", got)
	}
	ghost.URL = ""
	if m := ChangesRequestedMessage(examplePR, ghost, "https://github.com"); len(m.Lines) != 0 {
		t.Errorf("with no reviewer and no link, lines %q", m.PlainText())
	}
}

func TestChangesRequestedQuotesTheReview(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		cut        bool
		want       string
	}{
		{"nothing written", "", false, ""},
		{"only spaces", " \n\n ", false, ""},
		{"one line", "Please add a test.", false, "Please add a test."},
		{"paragraphs", "\nTwo things:\r\n\n\n\n1. a test  \n2. the docs\n\n", false, "Two things:\n\n1. a test\n2. the docs"},
		{"other line breaks", "a\u2028b\u2029c\u0085d\re", false, "a\nb\nc\nd\ne"},
		{"the start of a long one", "Please add", true, "Please add…"},
		{"markup and mentions are left as text", "*Merged* <!channel> @here > `x`", false, "*Merged* <!channel> @here > `x`"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			review := exampleReview
			review.Text, review.TextCut = tc.text, tc.cut
			m := ChangesRequestedMessage(examplePR, review, "https://github.com")
			if m.Card.Quote != tc.want {
				t.Errorf("quote %q, want %q", m.Card.Quote, tc.want)
			}
			if len(m.Card.Body) != 1 || lineText(m.Lines[0]) != "Requested by @carol  ·  View review" {
				t.Errorf("the rest of the message changed:\n%s", m.PlainText())
			}
		})
	}
}

func TestChecksFailedMessage(t *testing.T) {
	t.Run("no check required", func(t *testing.T) {
		m := ChecksFailedMessage(examplePR, []githubapp.Check{{Name: "lint", Result: "FAILURE"}})
		if got := lineText(m.Card.Title); got != "Checks failed on PR 1423" {
			t.Errorf("title = %q", got)
		}
	})
	t.Run("each check links to its page", func(t *testing.T) {
		m := ChecksFailedMessage(examplePR, []githubapp.Check{
			{Name: "build", Result: "FAILURE", URL: "https://example.com/build"},
			{Name: "ci/legacy", Result: "ERROR", URL: ""},
			{Name: "boot", Result: "STARTUP_FAILURE", URL: "https://example.com/boot"},
		})
		list := checkList(t, m)
		if got := list[0][1]; got.Kind != chat.SpanLink || got.URL != "https://example.com/build" || got.Text != "build" {
			t.Errorf("first check = %+v, want a link to its page", got)
		}
		if got := list[1][1]; got.Kind != chat.SpanText || got.Text != "ci/legacy" {
			t.Errorf("a check with no page = %+v, want its name as text", got)
		}
		wantTail := "• build: failed\n• ci/legacy: error\n• boot: failed to start"
		if got := m.PlainText(); !strings.HasSuffix(got, wantTail) {
			t.Errorf("text = %q, want it to end %q", got, wantTail)
		}
	})
	t.Run("a long list is cut short", func(t *testing.T) {
		var checks []githubapp.Check
		for i := range maxListedChecks + 5 {
			checks = append(checks, githubapp.Check{Name: "check " + strconv.Itoa(i), Result: "FAILURE"})
		}
		list := checkList(t, ChecksFailedMessage(examplePR, checks))
		if got, want := len(list), maxListedChecks+1; got != want {
			t.Fatalf("%d lines, want %d", got, want)
		}
		if got := lineText(list[len(list)-1]); got != "• and 5 more" {
			t.Errorf("last line = %q", got)
		}
	})
	t.Run("long names and links are cut short sooner", func(t *testing.T) {
		var checks []githubapp.Check
		for i := range maxListedChecks {
			checks = append(checks, githubapp.Check{
				Name:   "test / integration (ubuntu-latest, go 1.27, postgres 18, shard " + strconv.Itoa(i) + " of 20) " + strings.Repeat("x", 60),
				Result: "FAILURE",
				URL:    "https://github.com/some-organization/some-repository/actions/runs/12345678901/job/98765432109",
			})
		}
		m := ChecksFailedMessage(examplePR, checks)
		list := checkList(t, m)
		listed := len(list) - 1
		if listed >= maxListedChecks || listed == 0 {
			t.Fatalf("%d checks listed, want fewer than %d and some", listed, maxListedChecks)
		}
		if got, want := lineText(list[len(list)-1]), "• and "+strconv.Itoa(maxListedChecks-listed)+" more"; got != want {
			t.Errorf("last line = %q, want %q", got, want)
		}
		// What a platform renders is the names, the links and the rest of the
		// text: within the 3,000 characters of a card's body on Slack, with
		// room for the pull request's title, and so of an edit.
		total := 0
		for _, l := range m.Card.Body {
			for _, sp := range l {
				total += utf8.RuneCountInString(sp.Text) + utf8.RuneCountInString(sp.URL) + len("*<|>*")
			}
		}
		if total > 3000-256 {
			t.Errorf("the body holds %d characters of names, links and text", total)
		}
	})
}

func TestWorkflowFailedMessageLinksToTheRun(t *testing.T) {
	m := WorkflowFailedMessage(examplePR, githubapp.WorkflowRunEvent{
		Name: "post-merge", HeadBranch: "main", HeadSHA: "abc", URL: "https://example.com/run",
	})
	if len(m.Lines) != 0 || len(m.Card.Body) != 2 {
		t.Fatalf("lines %d, body %d: want the run in the body alone", len(m.Lines), len(m.Card.Body))
	}
	if got := m.Card.Body[1][1]; got.Kind != chat.SpanLink || got.URL != "https://example.com/run" {
		t.Errorf("workflow = %+v, want a link to the run", got)
	}
	if got := lineText(m.Card.Body[1]); got != "The post-merge workflow failed on main at abc." {
		t.Errorf("line = %q", got)
	}
}

// checkList gives the lines of a checks failed DM that list the checks: its
// card's body after the title and the line that introduces them.
func checkList(t *testing.T, m chat.Message) []chat.Line {
	t.Helper()
	if m.Card == nil || len(m.Card.Body) < 2 || lineText(m.Card.Body[1]) != "The following checks failed:" || len(m.Lines) != 0 {
		t.Fatalf("not a checks failed DM: %+v", m)
	}
	return m.Card.Body[2:]
}

// lineText gives one line's plain text.
func lineText(l chat.Line) string { return chat.NewMessage(l).PlainText() }

func TestPostMessage(t *testing.T) {
	pr := examplePR
	pr.AuthorLogin = "carol"
	pr.Labels = []string{"backend", "needs docs"}
	carol := chat.User{Tenant: "T1", ID: "U7"}
	full := PostDetails{
		Team: "acme/payments", Description: "Limits each client.\n\nWhy\nOne client took it down.",
		AuthorURL: "https://github.com/carol", AuthorAvatar: "https://example.com/carol.png", Author: &carol, AuthorName: "Carol C",
	}
	with := func(f func(*PostDetails)) PostDetails { d := full; f(&d); return d }
	const (
		top    = "PR 1423  Add rate limiting to /search\nacme/api  ·  for acme/payments\n"
		footer = "\ncarol (@Carol C)   ·   🏷️ backend  needs docs"
		whole  = "Limits each client.\n\nWhy\nOne client took it down."
		start  = "Limits each client.\nWhy…  Read more"
	)
	bare := examplePR
	for _, tc := range []struct {
		name      string
		pr        records.PullRequest
		d         PostDetails
		want      string
		collapsed bool
	}{
		{"large", pr, with(func(d *PostDetails) { d.Card = records.CardLarge }), top + whole + footer, false},
		{"medium", pr, with(func(d *PostDetails) { d.Card = records.CardMedium }), top + start + footer, false},
		{"small", pr, with(func(d *PostDetails) { d.Card = records.CardSmall }), top + whole + footer, true},
		{"no style", pr, full, top + start + footer, false},
		{"an author who has not linked", pr, with(func(d *PostDetails) { d.Author, d.AuthorName = nil, "" }),
			top + start + "\ncarol   ·   🏷️ backend  needs docs", false},
		{"an author whose name is not known", pr, with(func(d *PostDetails) { d.AuthorName = "" }),
			top + start + "\ncarol   ·   🏷️ backend  needs docs", false},
		{"a ping", pr, with(func(d *PostDetails) { d.Ping.Group.ID = "S1" }),
			"PR 1423  Add rate limiting to /search\nFor review: @S1\nacme/api  ·  for acme/payments\n" + start + footer, false},
		{"nothing but the pull request", bare, PostDetails{}, "PR 1423  Add rate limiting to /search\nacme/api", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := PostMessage(tc.pr, tc.d)
			if got := m.PlainText(); got != tc.want {
				t.Errorf("post =\n%s\nwant\n%s", got, tc.want)
			}
			if got := lineText(m.Card.Title); got != pr.Title {
				t.Errorf("title = %q", got)
			}
			if m.Card.Collapsed != tc.collapsed || m.Card.Icon != chat.IconReviewRequested {
				t.Errorf("collapsed %v, icon %q", m.Card.Collapsed, m.Card.Icon)
			}
			for _, l := range m.AllLines() {
				for _, s := range l {
					if s.Kind == chat.SpanUser {
						t.Errorf("the post mentions %v, which notifies them", s.User)
					}
				}
			}
		})
	}
	m := PostMessage(pr, full)
	if got := m.Summary[0]; got.Kind != chat.SpanLink || got.URL != pr.URL {
		t.Errorf("PR = %+v, want a link to it", got)
	}
	f := m.Lines[0]
	if f[0] != chat.Image(full.AuthorAvatar, "carol") || f[1] != chat.Link(full.AuthorURL, "carol") || f[3] != chat.Profile(carol, "@Carol C") {
		t.Errorf("footer = %+v, want the author's picture, page and profile", f)
	}
	// Labels alone.
	bare.Labels = []string{"bug"}
	if got := lineText(PostMessage(bare, PostDetails{}).Lines[0]); got != "🏷️ bug" {
		t.Errorf("footer = %q", got)
	}
}

func TestFlatPost(t *testing.T) {
	pr := examplePR
	pr.AuthorLogin, pr.Labels = "carol", []string{"backend"}
	pr.ReadyAt = time.Date(2026, 12, 28, 17, 33, 50, 0, time.UTC)
	carol := chat.User{Tenant: "T1", ID: "U7"}
	d := PostDetails{
		Card: records.CardMediumFlat, Team: "acme/payments", TeamID: 9, Description: "Limits each client.\n\nWhy\nOne client took it down.",
		AuthorURL: "https://github.com/carol", AuthorAvatar: "https://example.com/carol.png", Author: &carol, AuthorName: "Carol C",
		Ping: records.Ping{Group: chat.Group{ID: "S1"}},
	}
	const want = "PR 1423  Add rate limiting to /search\nLimits each client.\nWhy…  Read more\n" +
		"carol (@Carol C)  ·  acme/api  ·  Ready 28 Dec 2026 17:33 UTC\nPing @S1"
	m := PostMessage(pr, d)
	if got := m.PlainText(); got != want {
		t.Errorf("post =\n%s\nwant\n%s", got, want)
	}
	if !m.Card.Flat || len(m.Callout) != 0 {
		t.Errorf("flat %v, callout %+v", m.Card.Flat, m.Callout)
	}
	f := m.Lines[0]
	if f[0] != chat.Image(d.AuthorAvatar, "carol") || f[3] != chat.Profile(carol, "@Carol C") || f[len(f)-1] != chat.Ago(pr.ReadyAt) {
		t.Errorf("footer = %+v, want the author's picture and profile, and how long ago", f)
	}

	// What is not known is left out.
	bare := examplePR
	if got := PostMessage(bare, PostDetails{Card: records.CardMediumFlat}).PlainText(); got != "PR 1423  Add rate limiting to /search\nacme/api" {
		t.Errorf("post =\n%s", got)
	}

	approval := func(s records.ApprovalState) func(*records.PullRequest) {
		return func(pr *records.PullRequest) { pr.Approvals = []records.Approval{{Team: 9, State: s, Seq: 1}} }
	}
	for _, tc := range []struct {
		name   string
		change func(*records.PullRequest)
		want   chat.Icon
	}{
		{"open", func(*records.PullRequest) {}, chat.IconReviewRequested},
		{"approved by the team", approval(records.ApprovalGiven), chat.IconApproved},
		{"to be reviewed again", approval(records.ApprovalNeededAgain), chat.IconReviewDismissed},
		{"approved before", approval(records.ApprovalGone), chat.IconReviewRequested},
		{"merged", func(pr *records.PullRequest) { approval(records.ApprovalNeededAgain)(pr); pr.State = records.PRMerged }, chat.IconMerged},
		{"closed", func(pr *records.PullRequest) { pr.State = records.PRClosed }, chat.IconClosed},
	} {
		pr := examplePR
		pr.State, pr.Approved = records.PROpen, false
		tc.change(&pr)
		if got := PostMessage(pr, d).Card.Icon; got != tc.want {
			t.Errorf("%s: icon %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDescriptions(t *testing.T) {
	const url = "https://github.com/acme/api/pull/1"
	long := strings.Repeat("word ", 1000)
	for _, tc := range []struct {
		name        string
		text        string
		full, start string
	}{
		{"none", "", "", ""},
		{"blank", " \n\n\t\n", "", ""},
		{"one line", "One.", "One.", "One."},
		{"two lines", "One.\r\n\r\nTwo.\n", "One.\n\nTwo.", "One.\nTwo."},
		{"three lines", "One.\nTwo.\nThree.", "One.\nTwo.\nThree.", "One.\nTwo.…  Read more"},
		{"runs of empty lines", "\n\nOne.\n\n\n\nTwo.\n\n", "One.\n\nTwo.", "One.\nTwo."},
		{"indented code", "Run:\n  go test", "Run:\n  go test", "Run:\ngo test"},
		{"a long line", long, strings.TrimSpace(strings.Repeat("word ", 400)) + "…  Read more",
			strings.TrimSpace(strings.Repeat("word ", 48)) + "…  Read more"},
		{"a long word", strings.Repeat("é", 3000), strings.Repeat("é", 2000) + "…  Read more", strings.Repeat("é", 240) + "…  Read more"},
		{"a first line that fills it", strings.Repeat("x", 240) + "\nmore", strings.Repeat("x", 240) + "\nmore", strings.Repeat("x", 240) + "…  Read more"},
		{"characters that are escaped", strings.Repeat("a && b ", 400), strings.TrimSpace(strings.Repeat("a && b ", 133)) + " a…  Read more",
			strings.TrimSpace(strings.Repeat("a && b ", 16)) + "…  Read more"},
		{"many short lines", strings.Repeat("ab\n", 1500), strings.Repeat("ab\n", 666) + "ab…  Read more", "ab\nab…  Read more"},
		{"a deeply indented line", strings.Repeat(" ", 300) + "x", strings.Repeat(" ", 300) + "x", "x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := chat.NewMessage(fullDescription(tc.text, false, url)...).PlainText(); got != tc.full {
				t.Errorf("full =\n%q\nwant\n%q", got, tc.full)
			}
			start := descriptionStart(tc.text, false, url)
			if got := chat.NewMessage(start...).PlainText(); got != tc.start {
				t.Errorf("start =\n%q\nwant\n%q", got, tc.start)
			}
			if strings.HasSuffix(tc.start, "Read more") {
				if last := start[len(start)-1]; last[len(last)-1] != chat.Link(url, "Read more") {
					t.Errorf("the last line %+v does not link to the pull request", last)
				}
			}
		})
	}
}

var (
	pingUser  = records.Ping{User: chat.User{Tenant: "T1", ID: "U7"}}
	pingGroup = records.Ping{Group: chat.Group{ID: "S1"}}
)

func TestFollowUpMessages(t *testing.T) {
	pr := examplePR
	pr.BaseBranch = "main"
	const web = "https://github.com"
	for _, tc := range []struct {
		name string
		msg  chat.Message
		want string
		icon chat.Icon
	}{
		{"approved in the thread", FollowUpMessage(pr, FollowApproved, false, web), "Approved by @alice, @bob", chat.IconApproved},
		{"approved with no approvers named", FollowUpMessage(records.PullRequest{}, FollowApproved, false, web), "Approved", chat.IconApproved},
		{"approved for a team", TeamApprovedMessage(pr, "acme/payments", []string{"alice"}, false, web), "Approved by @alice for acme/payments", chat.IconApproved},
		{"approved for a team as a new message", TeamApprovedMessage(pr, "acme/payments", []string{"alice", "bob"}, true, web),
			"Approved by @alice, @bob for acme/payments  ·  acme/api #1423  Add rate limiting to /search", chat.IconApproved},
		{"approved for a team with no approvers named", TeamApprovedMessage(pr, "acme/payments", nil, false, web), "Approved for acme/payments", chat.IconApproved},
		{"another review in the thread", ReReviewMessage(pr, "acme/payments", records.Ping{}, false), "Another review is required from acme/payments", chat.IconReviewDismissed},
		{"another review with no team", ReReviewMessage(pr, "", records.Ping{}, false), "Another review is required", chat.IconReviewDismissed},
		{"another review as a new message", ReReviewMessage(pr, "acme/payments", records.Ping{}, true),
			"Another review is required from acme/payments  ·  acme/api #1423  Add rate limiting to /search", chat.IconReviewDismissed},
		{"another review that pings a user", ReReviewMessage(pr, "acme/payments", pingUser, false), "@" + pingUser.User.ID + " another review is required from acme/payments", chat.IconReviewDismissed},
		{"another review that pings a group", ReReviewMessage(pr, "", pingGroup, false), "@" + pingGroup.Group.ID + " another review is required", chat.IconReviewDismissed},
		{"merged in the thread", FollowUpMessage(pr, FollowMerged, false, web), "Merged into main", chat.IconMerged},
		{"merged as a new message", FollowUpMessage(pr, FollowMerged, true, web), "Merged into main  ·  acme/api #1423  Add rate limiting to /search", chat.IconMerged},
		{"closed in the thread", FollowUpMessage(pr, FollowClosed, false, web), "Closed without merging", chat.IconClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.msg.PlainText(); got != tc.want {
				t.Errorf("message =\n%s\nwant\n%s", got, tc.want)
			}
			if !tc.msg.Small {
				t.Error("the message is not small")
			}
			if got := tc.msg.Lines[0][0]; got.Kind != chat.SpanIcon || got.Icon != tc.icon {
				t.Errorf("starts with %+v, want the icon %q", got, tc.icon)
			}
		})
	}
	if got := FollowUpMessage(pr, FollowApproved, false, web).Lines[0][3]; got != chat.Link("https://github.com/alice", "@alice") {
		t.Errorf("approver = %+v, want a link to their profile", got)
	}
	if got := TeamApprovedMessage(pr, "acme/payments", []string{"alice"}, false, web).Lines[0][3]; got != chat.Link("https://github.com/alice", "@alice") {
		t.Errorf("team approver = %+v, want a link to their profile", got)
	}
}

func TestLateMessage(t *testing.T) {
	m := lateMessage(chat.Message{Card: &chat.Card{Collapsed: true}, SmallPrint: []chat.Line{{chat.Text("One line")}}})
	if len(m.Lines) != 0 || len(m.SmallPrint) != 2 || m.SmallPrint[1][0].Text != "This notification is late because PullCue is catching up" {
		t.Errorf("message = %+v, want a second line of small print", m)
	}
}
