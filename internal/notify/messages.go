// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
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
		line := append(chat.Line{chat.Text("Approved by ")}, approverNames(pr.Approvers, githubWeb)...)
		m.Lines = append(m.Lines, line)
	}
	return m
}

// approverNames lists logins, separated by commas, each linked to its profile
// on githubWeb, unless that is empty.
func approverNames(logins []string, githubWeb string) chat.Line {
	var line chat.Line
	for i, login := range logins {
		if i > 0 {
			line = append(line, chat.Text(", "))
		}
		if githubWeb == "" {
			line = append(line, chat.Text("@"+login))
		} else {
			line = append(line, chat.Link(githubWeb+"/"+url.PathEscape(login), "@"+login))
		}
	}
	return line
}

// ChangesRequestedMessage is the DM telling an author that a reviewer
// requested changes on their pull request. It names the reviewer, linked to
// their GitHub profile on githubWeb unless that is empty, and links to the
// review. What the reviewer wrote in the review is quoted, if they wrote
// anything there, and ends with an ellipsis if the record has only its start. A
// reviewer GitHub no longer names, a deleted account, is left out.
func ChangesRequestedMessage(pr records.PullRequest, review records.ChangeRequest, githubWeb string) chat.Message {
	var line chat.Line
	if review.Login != "" {
		line = append(chat.Line{chat.Text("Requested by ")}, approverNames([]string{review.Login}, githubWeb)...)
	}
	if review.URL != "" {
		if len(line) > 0 {
			line = append(line, chat.Text("  ·  "))
		}
		line = append(line, chat.Link(review.URL, "View review"))
	}
	m := chat.Message{Card: prCard(pr, "Changes requested on ", "", chat.IconChangesRequested)}
	if m.Card.Quote = strings.Join(paragraphs(review.Text), "\n"); m.Card.Quote != "" && review.TextCut {
		m.Card.Quote += "…"
	}
	if len(line) > 0 {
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

// lateMessage adds small print to a message, which says that it is late. It is
// outside the card, so that a collapsed card does not hide it.
func lateMessage(m chat.Message) chat.Message {
	m.SmallPrint = append(slices.Clone(m.SmallPrint), chat.Line{chat.Text("This notification is late because PullCue is catching up")})
	return m
}

// postIcons are the icons of a post's card.
var postIcons = map[records.PostState]chat.Icon{
	records.PostOpen:     chat.IconReviewRequested,
	records.PostApproved: chat.IconApproved,
	records.PostMerged:   chat.IconMerged,
	records.PostClosed:   chat.IconClosed,
}

// PostDetails is what a channel post shows beside the pull request's record.
type PostDetails struct {
	// Card is the style of the rule that posts. Empty means the default.
	Card records.CardStyle
	// Team is the team the rule matched on, or empty if it names none, and
	// TeamID is its ID, or zero.
	Team   string
	TeamID records.TeamID
	// Description is the pull request's description, as plain text, and
	// DescriptionCut whether there is more of it than that.
	Description    string
	DescriptionCut bool
	// AuthorURL and AuthorAvatar are the author's page and picture on GitHub.
	// Either may be empty.
	AuthorURL    string
	AuthorAvatar string
	// Author is the author's chat user and AuthorName their name there. Author
	// is nil if they have not linked, and AuthorName empty if it is not known.
	Author     *chat.User
	AuthorName string
	// Ping is who the post mentions. Zero means nobody.
	Ping records.Ping
}

// under gives the details with what the rule that posts decides: the card's
// style, and the team it names.
func (d PostDetails) under(r records.Rule) PostDetails {
	d.Card = r.Card
	if r.Team != nil {
		d.Team, d.TeamID = r.Team.Name, r.Team.ID
	}
	return d
}

// PostMessage is a pull request's original message in a rule's channel: a line
// with its number and title, which replies to the post are shown with, a line
// that mentions whoever the rule pings, if anyone, and a card with its title,
// its repository, the team the rule matched on, as much of its description as
// the rule's card style shows, and its author and labels. The card's icon says
// whether the pull request is open, approved, merged or closed. The author's
// chat user is named without a mention, so that a post does not notify them.
// An author GitHub no longer names, a deleted account, is left out. The flat
// style is laid out as flatPost says.
func PostMessage(pr records.PullRequest, d PostDetails) chat.Message {
	if d.Card == records.CardMediumFlat {
		return flatPost(pr, d)
	}
	number := chat.Link(pr.URL, "PR "+strconv.Itoa(pr.Ref.Number))
	number.Strong = true
	subtitle := pr.Repository
	if d.Team != "" {
		subtitle += "  ·  for " + d.Team
	}
	card := &chat.Card{
		Title:    chat.Line{chat.Strong(pr.Title)},
		Subtitle: chat.Line{chat.Text(subtitle)},
		Icon:     postIcons[router.PostState(pr, d.TeamID)],
	}
	switch d.Card {
	case records.CardLarge:
		card.Body = fullDescription(d.Description, d.DescriptionCut, pr.URL)
	case records.CardSmall:
		card.Body = fullDescription(d.Description, d.DescriptionCut, pr.URL)
		card.Collapsed = true
	default:
		card.Body = descriptionStart(d.Description, d.DescriptionCut, pr.URL)
	}
	m := chat.Message{Summary: chat.Line{number, chat.Text("  " + pr.Title)}, Card: card}
	if who := mention(d.Ping); len(who) > 0 {
		m.Callout = append(chat.Line{chat.Text("For review: ")}, who...)
	}
	if line := postFooter(pr, d); len(line) > 0 {
		m.Lines = append(m.Lines, line)
	}
	return m
}

// flatPost is PostMessage in the flat style, which takes less room: a line with the
// pull request's number and title, after the icon for its state, the start of its
// description, and below them in small print a line with its author, its
// repository and how long it has been ready for review, and one that mentions
// whoever the rule pings. The icon also tells a pull request that needs another
// review from one that has had none.
func flatPost(pr records.PullRequest, d PostDetails) chat.Message {
	state := router.PostState(pr, d.TeamID)
	icon := postIcons[state]
	if state == records.PostOpen && pr.Approval(d.TeamID).State == records.ApprovalNeededAgain {
		icon = chat.IconReviewDismissed
	}
	m := chat.Message{
		Summary: chat.Line{chat.Link(pr.URL, "PR "+strconv.Itoa(pr.Ref.Number)), chat.Text("  "), chat.Strong(pr.Title)},
		Card: &chat.Card{
			Title: chat.Line{chat.Strong(pr.Title)},
			Body:  descriptionStart(d.Description, d.DescriptionCut, pr.URL),
			Icon:  icon,
			Flat:  true,
		},
	}
	footer := postAuthor(pr, d)
	if len(footer) > 0 {
		footer = append(footer, chat.Text("  ·  "))
	}
	footer = append(footer, chat.Text(pr.Repository))
	if !pr.ReadyAt.IsZero() {
		footer = append(footer, chat.Text("  ·  Ready "), chat.Ago(pr.ReadyAt))
	}
	m.Lines = append(m.Lines, footer)
	if who := mention(d.Ping); len(who) > 0 {
		m.Lines = append(m.Lines, append(chat.Line{chat.Text("Ping ")}, who...))
	}
	return m
}

// mention mentions whoever is pinged. It is empty if that is nobody.
func mention(p records.Ping) chat.Line {
	switch {
	case p.Group != chat.Group{}:
		return chat.Line{chat.MentionGroup(p.Group)}
	case p.User != chat.User{}:
		return chat.Line{chat.MentionUser(p.User)}
	}
	return nil
}

// postAuthor names a post's author: their picture and name on GitHub, and
// their name in the chat app if it is known. It is empty if GitHub no longer
// names them.
func postAuthor(pr records.PullRequest, d PostDetails) chat.Line {
	var line chat.Line
	if pr.AuthorLogin != "" {
		if d.AuthorAvatar != "" {
			line = append(line, chat.Image(d.AuthorAvatar, pr.AuthorLogin))
		}
		if d.AuthorURL != "" {
			line = append(line, chat.Link(d.AuthorURL, pr.AuthorLogin))
		} else {
			line = append(line, chat.Text(pr.AuthorLogin))
		}
		if d.Author != nil && d.AuthorName != "" {
			line = append(line, chat.Text(" ("), chat.Profile(*d.Author, "@"+d.AuthorName), chat.Text(")"))
		}
	}
	return line
}

// postFooter is the last line of a post's card: the author, then the labels.
// It is empty if there are neither.
func postFooter(pr records.PullRequest, d PostDetails) chat.Line {
	line := postAuthor(pr, d)
	for i, l := range pr.Labels {
		switch {
		case i > 0:
			line = append(line, chat.Text("  "))
		case len(line) > 0:
			line = append(line, chat.Text("   ·   🏷️ "))
		default:
			line = append(line, chat.Text("🏷️ "))
		}
		line = append(line, chat.Code(l))
	}
	return line
}

// FollowUp is an event a channel post is followed up on.
type FollowUp string

// The follow-up events.
const (
	FollowApproved FollowUp = "approved"
	// FollowTeamApproved is the approval of a rule's own team.
	FollowTeamApproved FollowUp = "team_approved"
	FollowReReview     FollowUp = "re_review"
	FollowMerged       FollowUp = "merged"
	FollowClosed       FollowUp = "closed"
)

// FollowUpMessage says in one small line what happened to a posted pull
// request, after the icon for it. The approvers link to their GitHub profiles
// on githubWeb, unless it is empty. A reply in the post's thread says only
// that. A new message in the channel, withPR, names and links the pull request
// too, since it is not attached to the post. ReReviewMessage is the message for
// FollowReReview.
func FollowUpMessage(pr records.PullRequest, event FollowUp, withPR bool, githubWeb string) chat.Message {
	var line chat.Line
	switch event {
	case FollowApproved:
		line = chat.Line{chat.IconImage(chat.IconApproved), chat.Strong("Approved")}
		if len(pr.Approvers) > 0 {
			line = append(line, chat.Text(" by "))
			line = append(line, approverNames(pr.Approvers, githubWeb)...)
		}
	case FollowMerged:
		line = chat.Line{chat.IconImage(chat.IconMerged), chat.Strong("Merged")}
		if pr.BaseBranch != "" {
			line = append(line, chat.Text(" into "), chat.Code(pr.BaseBranch))
		}
	case FollowClosed:
		line = chat.Line{chat.IconImage(chat.IconClosed), chat.Strong("Closed"), chat.Text(" without merging")}
	}
	return followUpLine(pr, line, withPR)
}

// TeamApprovedMessage says, as FollowUpMessage does, that the team has approved
// a posted pull request, and names the approvers, each linked to their GitHub
// profile on githubWeb unless that is empty.
func TeamApprovedMessage(pr records.PullRequest, team string, approvers []string, withPR bool, githubWeb string) chat.Message {
	line := chat.Line{chat.IconImage(chat.IconApproved), chat.Strong("Approved")}
	if len(approvers) > 0 {
		line = append(line, chat.Text(" by "))
		line = append(line, approverNames(approvers, githubWeb)...)
	}
	if team != "" {
		line = append(line, chat.Text(" for "+team))
	}
	return followUpLine(pr, line, withPR)
}

// ReReviewMessage says, as FollowUpMessage does, that a posted pull request
// needs another review, from the team unless that is empty. It begins with a
// mention of whoever is pinged, if anyone.
func ReReviewMessage(pr records.PullRequest, team string, ping records.Ping, withPR bool) chat.Message {
	line := chat.Line{chat.IconImage(chat.IconReviewDismissed)}
	if who := mention(ping); len(who) > 0 {
		line = append(append(line, who...), chat.Text(" "), chat.Strong("another review is required"))
	} else {
		line = append(line, chat.Strong("Another review is required"))
	}
	if team != "" {
		line = append(line, chat.Text(" from "+team))
	}
	return followUpLine(pr, line, withPR)
}

// followUpMessage builds a rule's follow-up. One that asks for another review
// names the rule's team and mentions whoever the rule pings. The team's
// approval names the team and the approvers. Any other mentions nobody. withPR
// is as FollowUpMessage has it.
func followUpMessage(pr records.PullRequest, r records.Rule, ev FollowUp, approvers []string, withPR bool, githubWeb string) chat.Message {
	team := ""
	if r.Team != nil {
		team = r.Team.Name
	}
	switch ev {
	case FollowReReview:
		return ReReviewMessage(pr, team, r.Ping, withPR)
	case FollowTeamApproved:
		return TeamApprovedMessage(pr, team, approvers, withPR, githubWeb)
	}
	return FollowUpMessage(pr, ev, withPR, githubWeb)
}

// followUpLine is a follow-up of one small line, which goes on to name and link
// the pull request if withPR is true.
func followUpLine(pr records.PullRequest, line chat.Line, withPR bool) chat.Message {
	if withPR {
		line = append(line, chat.Text("  ·  "))
		line = append(line, prLine(pr)...)
	}
	return chat.Message{Lines: []chat.Line{line}, Small: true}
}

// shortSHA gives a commit's first seven characters, as GitHub shows it.
func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
