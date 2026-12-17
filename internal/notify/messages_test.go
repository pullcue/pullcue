package notify

import (
	"strconv"
	"strings"
	"testing"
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

func TestChannelMessages(t *testing.T) {
	pr := examplePR
	pr.AuthorLogin = "carol"
	pr.Labels = []string{"backend", "frontend"}
	carol := chat.User{Tenant: "T1", ID: "U7"}
	for _, tc := range []struct {
		name string
		msg  chat.Message
		want string
	}{
		{"post with a team and a linked author", PostMessage(pr, "acme/payments", &carol),
			"Review requested from acme/payments\nacme/api #1423  Add rate limiting to /search\nBy carol (@U7)\nLabels: backend, frontend"},
		{"post with no team, no labels and no author", PostMessage(examplePR, "", nil),
			"New PR\nacme/api #1423  Add rate limiting to /search"},
		{"approved in the thread", FollowUpMessage(pr, FollowApproved, false), "Approved by alice, bob"},
		{"approved with no approvers named", FollowUpMessage(records.PullRequest{}, FollowApproved, false), "Approved"},
		{"merged as a new message", FollowUpMessage(pr, FollowMerged, true), "Merged\nacme/api #1423  Add rate limiting to /search"},
		{"closed in the thread", FollowUpMessage(pr, FollowClosed, false), "Closed without merging"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.msg.PlainText(); got != tc.want {
				t.Errorf("message =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
	m := PostMessage(pr, "", &carol)
	if got := m.Lines[1][0]; got.Kind != chat.SpanLink || got.URL != pr.URL {
		t.Errorf("PR = %+v, want a link to it", got)
	}
	if got := m.Lines[2][2]; got.Kind != chat.SpanUser || got.User != carol {
		t.Errorf("author = %+v, want a mention of their chat user", got)
	}
}
