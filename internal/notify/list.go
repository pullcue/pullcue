// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"slices"
	"strconv"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
)

// A person or a channel that is told of several things late, as after an outage or
// when a repository has joined, is told of them in a list, which has a line for each
// pull request.

// listed is the line of one pull request in a list: the items that it tells, in
// their order.
type listed struct {
	pr    records.PullRequest
	items []queue.Item
}

// linesOf sorts the job's items at about by their pull requests, in the order the
// pull requests first come. several is whether they are in more than one
// repository.
func (h *handling) linesOf(about []int) (lines []listed, several bool) {
	for _, i := range about {
		it := h.job.Items[i]
		at := slices.IndexFunc(lines, func(l listed) bool { return l.pr.Ref == it.Entry.PR })
		if at < 0 {
			at = len(lines)
			lines = append(lines, listed{pr: it.PR})
		}
		lines[at].items = append(lines[at].items, it)
		several = several || it.PR.Ref.Repository != lines[0].pr.Ref.Repository
	}
	return lines, several
}

// name is a pull request in a line of a list: its number, linked to it, after its
// repository if withRepository is true, and its title.
func (l listed) name(withRepository bool) chat.Line {
	text := "PR " + strconv.Itoa(l.pr.Ref.Number)
	if withRepository {
		text = l.pr.Repository + " " + text
	}
	return chat.Line{chat.Link(l.pr.URL, text), chat.Text(" " + l.pr.Title)}
}

// personalList is the DM that tells a person the items at about, which say what
// happened to their pull requests.
func (h *handling) personalList(about []int) chat.Message {
	out := []chat.Line{{chat.Text("PullCue is catching up. Here is what happened to your pull requests:")}, {chat.Text("")}}
	lines, several := h.linesOf(about)
	for _, l := range lines {
		line := append(chat.Line{chat.Text("• ")}, l.name(several)...)
		var said []string
		for _, it := range l.items {
			what := happened(it, h.GitHubWeb)
			words := chat.NewMessage(what).PlainText()
			if slices.Contains(said, words) {
				// Another run of the same workflow failed too.
				continue
			}
			sep := ", "
			if len(said) == 0 {
				sep = ": "
			}
			line, said = append(append(line, chat.Text(sep)), what...), append(said, words)
		}
		out = append(out, line)
	}
	return chat.Message{Lines: out}
}

// happened says in a few words what a person's item tells, linked to where they can
// read more.
func happened(it queue.Item, githubWeb string) chat.Line {
	switch it.Entry.Event {
	case records.EventReviewsComplete:
		return chat.Line{chat.Text("approved")}
	case records.EventChangesRequested:
		r, _ := requestOf(it)
		line := chat.Line{linked(r.URL, "changes requested")}
		if r.Login != "" {
			line = append(append(line, chat.Text(" by ")), approverNames([]string{r.Login}, githubWeb)...)
		}
		return line
	case records.EventChecksFailed:
		return chat.Line{linked(it.PR.URL+"/checks", "checks failed")}
	case records.EventWorkflowFailed:
		r, _ := runOf(it)
		return chat.Line{chat.Text("the "), linked(r.URL, r.Name), chat.Text(" workflow failed after merge")}
	}
	return nil
}

// linked is a text that links to url, unless that is empty.
func linked(url, text string) chat.Span {
	if url == "" {
		return chat.Text(text)
	}
	return chat.Link(url, text)
}

// requestOf finds the review that an item about requested changes is about.
func requestOf(it queue.Item) (records.ChangeRequest, bool) {
	i := slices.IndexFunc(it.PR.Requests, func(r records.ChangeRequest) bool { return r.Reviewer() == it.Entry.Reviewer })
	if i < 0 {
		return records.ChangeRequest{}, false
	}
	return it.PR.Requests[i], true
}

// runOf finds the workflow run that an item is about.
func runOf(it queue.Item) (githubapp.WorkflowRunEvent, bool) {
	i := slices.IndexFunc(it.PR.Runs, func(r records.FailedRun) bool { return r.ID == it.Entry.Run })
	if i < 0 {
		return githubapp.WorkflowRunEvent{}, false
	}
	r := it.PR.Runs[i]
	return githubapp.WorkflowRunEvent{Name: r.Workflow, URL: r.URL, HeadBranch: r.Branch, HeadSHA: r.Commit}, true
}

// channelList is the message that tells a channel the items at left. The line of a
// pull request that the channel has not been shown says how it stands. Any other
// says what happened to it. The last line mentions whoever the rules ping about the
// pull requests in the list that need a review.
func (h *handling) channelList(left []int) chat.Message {
	out := []chat.Line{{chat.Text("PullCue is catching up, the following is a condensed list of updates:")}, {chat.Text("")}}
	lines, several := h.linesOf(left)
	var pings []records.Ping
	for _, l := range lines {
		states := l.states()
		text := "• ["
		for i, s := range states {
			if i > 0 {
				text += ", "
			}
			text += string(s)
		}
		out = append(out, append(chat.Line{chat.Text(text + "] ")}, l.name(several)...))
		it := l.items[0]
		asks := slices.Contains(states, listOpen) || slices.Contains(states, listReviewAgain)
		if ping := it.Rule.Ping; asks && it.State == records.PostOpen && ping != (records.Ping{}) && !slices.Contains(pings, ping) {
			pings = append(pings, ping)
		}
	}
	if len(pings) > 0 {
		review := chat.Line{chat.Text("For review:")}
		for _, p := range pings {
			review = append(append(review, chat.Text(" ")), mention(p)...)
		}
		out = append(out, chat.Line{chat.Text("")}, review)
	}
	return chat.Message{Lines: out}
}

// listState is a word for how a pull request stands, in a line of a channel's list.
type listState string

const (
	listOpen        listState = "Open"
	listApproved    listState = "Approved"
	listReviewAgain listState = "Another review required"
	listMerged      listState = "Merged"
	listClosed      listState = "Closed"
)

// listStates are the words for the events that are followed up.
var listStates = map[records.Event]listState{
	records.EventApproved:    listApproved,
	records.EventReviewAgain: listReviewAgain,
	records.EventMerged:      listMerged,
	records.EventClosed:      listClosed,
}

// states are the words of a line in a channel's list. A pull request that the
// channel has not been shown is open, and is said to be approved or to need another
// review if it does and its rule reports that.
func (l listed) states() []listState {
	first := slices.IndexFunc(l.items, func(it queue.Item) bool { return it.Entry.Event == records.EventNeedsReview })
	if first < 0 {
		var out []listState
		for _, it := range l.items {
			if s := listStates[it.Entry.Event]; !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
		return out
	}
	it := l.items[first]
	switch r := it.Rule; {
	case listsApproval(it):
		return []listState{listOpen, listApproved}
	case it.State != records.PostApproved && reports(r.OnReReview) && it.PR.Approval(r.TeamID()).State == records.ApprovalNeededAgain:
		return []listState{listOpen, listReviewAgain}
	}
	return []listState{listOpen}
}

// listsApproval says whether the line of a pull request that the channel has not
// been shown, for which it is the item of the first post, says that it is approved.
func listsApproval(it queue.Item) bool {
	return it.State == records.PostApproved && reports(it.Rule.OnApproval)
}
