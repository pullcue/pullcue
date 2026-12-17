package notify

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// A checks failed DM is edited when more checks fail, and an edit takes less
// text than a new message (Slack's takes 4,000 characters), so the list is
// kept short enough for one. It names at most maxListedChecks checks, and
// stops sooner if their names and links together would pass
// maxListedLength characters.
const (
	maxListedChecks = 20
	maxListedLength = 3000
)

// prLine names a pull request: its repository and number, linked to it, and
// its title.
func prLine(pr records.PullRequest) chat.Line {
	return chat.Line{
		chat.Link(pr.URL, pr.Repository+" #"+strconv.Itoa(pr.Ref.Number)),
		chat.Text("  " + pr.Title),
	}
}

// ReviewsCompleteMessage is the DM telling an author that their pull request
// has every review it needs.
func ReviewsCompleteMessage(pr records.PullRequest) chat.Message {
	m := chat.NewMessage(chat.Line{chat.Text("Your PR is fully approved")}, prLine(pr))
	if len(pr.Approvers) > 0 {
		m.Lines = append(m.Lines, chat.Line{chat.Text("Approved by " + strings.Join(pr.Approvers, ", "))})
	}
	return m
}

// ChecksFailedMessage is the DM telling an author that checks failed on
// their pull request's head commit. The heading says required when any of
// the checks is required. Each check links to its page.
func ChecksFailedMessage(pr records.PullRequest, failed []githubapp.Check) chat.Message {
	heading := "Checks failed"
	for _, c := range failed {
		if c.Required {
			heading = "Required checks failed"
			break
		}
	}
	m := chat.NewMessage(chat.Line{chat.Text(heading)}, prLine(pr))
	length := 0
	for i, c := range failed {
		length += utf8.RuneCountInString(c.Name) + utf8.RuneCountInString(c.URL) + len("- : timed out")
		if i == maxListedChecks || length > maxListedLength {
			m.Lines = append(m.Lines, chat.Line{chat.Text("- and " + strconv.Itoa(len(failed)-i) + " more")})
			break
		}
		name := chat.Text(c.Name)
		if c.URL != "" {
			name = chat.Link(c.URL, c.Name)
		}
		m.Lines = append(m.Lines, chat.Line{chat.Text("- "), name, chat.Text(": " + resultWords(c.Result))})
	}
	return m
}

// resultWords says how a failed check ended.
func resultWords(result string) string {
	switch result {
	case "TIMED_OUT":
		return "timed out"
	case "STARTUP_FAILURE":
		return "failed to start"
	case "ERROR":
		return "error"
	}
	return "failed"
}

// WorkflowFailedMessage is the DM telling an author that a workflow run
// failed on their pull request's merge commit. The workflow links to the
// run.
func WorkflowFailedMessage(pr records.PullRequest, run githubapp.WorkflowRunEvent) chat.Message {
	name := chat.Text(run.Name)
	if run.URL != "" {
		name = chat.Link(run.URL, run.Name)
	}
	return chat.NewMessage(
		chat.Line{chat.Text("A workflow failed after your PR merged")},
		prLine(pr),
		chat.Line{name, chat.Text(" failed on " + run.HeadBranch + " at " + shortSHA(run.HeadSHA))},
	)
}

// shortSHA gives a commit's first seven characters, as GitHub shows it.
func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
