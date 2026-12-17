package notify

import (
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// A checks failed DM is edited when more checks fail, and an edit takes less
// text than a new message (Slack's takes 4,000 characters), so the list is
// kept short enough for one, and for the card's body that holds it (Slack's
// holds 3,000, with the pull request's title). It names at most
// maxListedChecks checks, and stops sooner if their names and links together
// would pass maxListedLength characters.
const (
	maxListedChecks = 20
	maxListedLength = 2500
)

// prLine names a pull request: its repository and number, linked to it, and
// its title.
func prLine(pr records.PullRequest) chat.Line {
	return chat.Line{
		chat.Link(pr.URL, pr.Repository+" #"+strconv.Itoa(pr.Ref.Number)),
		chat.Text("  " + pr.Title),
	}
}

// prCard presents a pull request in a DM: the title says what happened to
// it, with "PR <number>" linked to it, the subtitle names its repository, and
// the body starts with its title in bold, followed by body.
func prCard(pr records.PullRequest, before, after string, icon chat.Icon, body ...chat.Line) *chat.Card {
	return &chat.Card{
		Title:    chat.Line{chat.Text(before), chat.Link(pr.URL, "PR "+strconv.Itoa(pr.Ref.Number)), chat.Text(after)},
		Subtitle: chat.Line{chat.Text(pr.Repository)},
		Body:     append([]chat.Line{{chat.Strong(pr.Title)}}, body...),
		Icon:     icon,
	}
}

// ReviewsCompleteMessage is the DM telling an author that their pull request
// has every review it needs. The approvers link to their GitHub profiles on
// githubWeb, unless it is empty.
func ReviewsCompleteMessage(pr records.PullRequest, githubWeb string) chat.Message {
	m := chat.Message{Card: prCard(pr, "", " is fully approved!", chat.IconApproved)}
	if len(pr.Approvers) > 0 {
		line := chat.Line{chat.Text("Approved by ")}
		for i, login := range pr.Approvers {
			if i > 0 {
				line = append(line, chat.Text(", "))
			}
			if githubWeb == "" {
				line = append(line, chat.Text("@"+login))
			} else {
				line = append(line, chat.Link(githubWeb+"/"+url.PathEscape(login), "@"+login))
			}
		}
		m.Lines = append(m.Lines, line)
	}
	return m
}

// ChecksFailedMessage is the DM telling an author that checks failed on
// their pull request's head commit, listing them in the card's body. The
// title says required when any of the checks is required. Each check links
// to its page.
func ChecksFailedMessage(pr records.PullRequest, failed []githubapp.Check) chat.Message {
	heading := "Checks failed on "
	for _, c := range failed {
		if c.Required {
			heading = "Required checks failed on "
			break
		}
	}
	list := []chat.Line{{chat.Text("The following checks failed:")}}
	length := 0
	for i, c := range failed {
		length += utf8.RuneCountInString(c.Name) + utf8.RuneCountInString(c.URL) + len("• : timed out")
		if i == maxListedChecks || length > maxListedLength {
			list = append(list, chat.Line{chat.Text("• and " + strconv.Itoa(len(failed)-i) + " more")})
			break
		}
		name := chat.Text(c.Name)
		if c.URL != "" {
			name = chat.Link(c.URL, c.Name)
		}
		list = append(list, chat.Line{chat.Text("• "), name, chat.Text(": " + resultWords(c.Result))})
	}
	return chat.Message{Card: prCard(pr, heading, "", chat.IconChecksFailed, list...)}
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
// failed on their pull request's merge commit, saying which in the card's
// body. The workflow links to the run.
func WorkflowFailedMessage(pr records.PullRequest, run githubapp.WorkflowRunEvent) chat.Message {
	name := chat.Text(run.Name)
	if run.URL != "" {
		name = chat.Link(run.URL, run.Name)
	}
	failed := chat.Line{chat.Text("The "), name, chat.Text(" workflow failed on " + run.HeadBranch + " at " + shortSHA(run.HeadSHA) + ".")}
	return chat.Message{Card: prCard(pr, "A workflow failed after ", " merged", chat.IconWorkflowFailed, failed)}
}

// PostMessage is a pull request's original message in a rule's channel. It
// names the team the rule matched on, if it names one, and the author by
// GitHub login, with a mention of their chat user if they have linked, and
// shows the labels. An author GitHub no longer names, a deleted account, is
// left out.
func PostMessage(pr records.PullRequest, team string, author *chat.User) chat.Message {
	heading := "New PR"
	if team != "" {
		heading = "Review requested from " + team
	}
	m := chat.NewMessage(chat.Line{chat.Text(heading)}, prLine(pr))
	if pr.AuthorLogin != "" {
		by := chat.Line{chat.Text("By " + pr.AuthorLogin)}
		if author != nil {
			by = append(by, chat.Text(" ("), chat.MentionUser(*author), chat.Text(")"))
		}
		m.Lines = append(m.Lines, by)
	}
	if len(pr.Labels) > 0 {
		m.Lines = append(m.Lines, chat.Line{chat.Text("Labels: " + strings.Join(pr.Labels, ", "))})
	}
	return m
}

// FollowUp is an event a channel post is followed up on.
type FollowUp string

// The follow-up events.
const (
	FollowApproved FollowUp = "approved"
	FollowMerged   FollowUp = "merged"
	FollowClosed   FollowUp = "closed"
)

// FollowUpMessage says what happened to a posted pull request. A reply in
// the post's thread says only that. A new message in the channel, withPR,
// names and links the pull request too, since it is not attached to the
// post.
func FollowUpMessage(pr records.PullRequest, event FollowUp, withPR bool) chat.Message {
	var what string
	switch event {
	case FollowApproved:
		what = "Approved"
		if len(pr.Approvers) > 0 {
			what += " by " + strings.Join(pr.Approvers, ", ")
		}
	case FollowMerged:
		what = "Merged"
	case FollowClosed:
		what = "Closed without merging"
	}
	m := chat.NewMessage(chat.Line{chat.Text(what)})
	if withPR {
		m.Lines = append(m.Lines, prLine(pr))
	}
	return m
}

// shortSHA gives a commit's first seven characters, as GitHub shows it.
func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
