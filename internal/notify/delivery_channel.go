// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
)

// channel does a job for a channel. It brings the posts up to date, adds the
// reactions to them, and then tells what is left, which needs a new message.
func (h *handling) channel(ctx context.Context) error {
	for _, it := range h.job.Items {
		if err := h.bringUpToDate(ctx, it); err != nil {
			return err
		}
	}
	first := map[records.PRRef]bool{}
	for _, it := range h.job.Items {
		if it.Level == queue.Tell && it.Entry.Event == records.EventNeedsReview {
			first[it.Entry.PR] = true
		}
	}
	// left are the items that a message of their own could tell, and with those that
	// the first post of their pull request tells.
	var left []int
	with := map[records.PRRef][]int{}
	for i, it := range h.job.Items {
		s := h.prs[it.Entry.PR]
		switch {
		case it.Level != queue.Tell:
			continue
		case it.Entry.Event == records.EventNeedsReview:
			left = append(left, i)
			continue
		case first[it.Entry.PR]:
			with[it.Entry.PR] = append(with[it.Entry.PR], i)
			continue
		case s.notes[notePost] == "":
			// There is nothing to follow up.
			continue
		}
		switch f := h.followUpFor(it); {
		case f.mode == records.ModeEmoji && s.notes[noteList] == "":
			if err := h.react(ctx, i, f.reactions); err != nil {
				return err
			}
		case reports(f.mode):
			left = append(left, i)
		default:
			// Bringing the post up to date was all there was to do.
			if s.refused == "" {
				h.told(i)
			}
		}
	}
	if err := h.tellChannel(ctx, left, with); err != nil {
		return err
	}
	h.settleEdits()
	return nil
}

// reports says whether a rule in a mode tells the channel of an event at all.
func reports(m records.Mode) bool {
	switch m {
	case records.ModeMessage, records.ModeThread, records.ModeThreadChannel, records.ModeEmoji:
		return true
	}
	return false
}

// tellChannel sends the new message for the items at left: the usual one if there
// is one item, and a list if there are several. with are the items that a pull
// request's first post, or its line in the list, tells as well.
func (h *handling) tellChannel(ctx context.Context, left []int, with map[records.PRRef][]int) error {
	switch len(left) {
	case 0:
		return nil
	case 1:
		i := left[0]
		if it := h.job.Items[i]; it.Entry.Event == records.EventNeedsReview {
			return h.post(ctx, i, with[it.Entry.PR])
		}
		return h.followUp(ctx, i)
	}
	about := slices.Clone(left)
	for _, i := range left {
		if it := h.job.Items[i]; it.Entry.Event == records.EventNeedsReview {
			about = append(about, with[it.Entry.PR]...)
		}
	}
	ref, sent, err := h.send(ctx, about, func() (chat.MessageRef, error) {
		return h.Sender.Post(ctx, chat.Channel{ID: h.job.Destination}, h.channelList(left))
	})
	if err != nil || !sent {
		return err
	}
	for _, i := range left {
		if it := h.job.Items[i]; it.Entry.Event == records.EventNeedsReview {
			s := h.prs[it.Entry.PR]
			s.notes, s.state = map[string]string{notePost: string(ref), noteList: "yes"}, ""
			h.res.Items[i].Approved = listsApproval(it)
		}
	}
	return nil
}

// settleEdits says of the edits that were refused. An item for which nothing else
// was done is refused with its edit.
func (h *handling) settleEdits() {
	for i, it := range h.job.Items {
		s := h.prs[it.Entry.PR]
		switch {
		case s.refused == "":
		case h.res.Items[i].Outcome == queue.NothingToTell:
			h.refuse(i, s.refused)
			h.res.Items[i].EditOnly = true
		default:
			h.logRefused(it, queue.LogEditRefused, s.refused)
		}
	}
}

// bringUpToDate edits the post of an item's pull request, if there is one and it
// shows another state than it has to. An edit that was refused is not made again
// for the job, neither for another item nor by its next try. The post goes on
// mentioning whoever it mentioned when it was posted, so that an edit never
// mentions anyone new, and one that says it is late goes on saying so.
func (h *handling) bringUpToDate(ctx context.Context, it queue.Item) error {
	s := h.prs[it.Entry.PR]
	ref := chat.MessageRef(s.notes[notePost])
	if ref == "" || s.notes[noteList] != "" {
		// There is no post that could show a state. A list shows none.
		s.state = ""
		return nil
	}
	if s.state == it.State {
		return nil
	}
	if s.attempt.Edited == string(it.State) && s.attempt.Refused != "" {
		// The job has that answer already.
		s.refused = s.attempt.Refused
		return nil
	}
	m, err := h.postMessage(ctx, it, parseMentionNote(s.notes[noteMentions]))
	if err != nil {
		return err
	}
	if s.notes[noteLate] != "" {
		m = lateMessage(m)
	}
	s.attempt.Edited, s.attempt.Refused = "", ""
	got, err := h.call(ctx, callEdit, func() error { return h.Sender.Edit(ctx, ref, m) })
	switch got {
	case answerTaken:
		s.state = it.State
		return nil
	case answerUnclear, answerLost:
		s.state = records.PostUnknown
	case answerRefused, answerWait:
		// The post shows what it did.
	}
	if errors.Is(err, errAgain) {
		return err
	}
	s.refused = err.Error()
	s.attempt.Edited, s.attempt.Refused = string(it.State), s.refused
	return nil
}

// followUpOf is how an event is followed up under a rule.
type followUpOf struct {
	event FollowUp
	mode  records.Mode
	// reactions are those that ModeEmoji adds.
	reactions []string
	// approvers are those of the rule's team, for FollowTeamApproved.
	approvers []string
}

// followUpFor says how the item's event is followed up under its rule. It is the
// zero value for an event that has no follow-up.
func (h *handling) followUpFor(it queue.Item) followUpOf {
	r := it.Rule
	switch it.Entry.Event {
	case records.EventApproved:
		f := followUpOf{event: FollowApproved, mode: r.OnApproval, reactions: h.Reactions.Approved}
		if a := it.PR.Approval(r.TeamID()); r.Team != nil && it.Entry.Key == records.ApprovedKey(a.Team, a.Seq) {
			f.event, f.approvers = FollowTeamApproved, a.ApproverLogins()
		}
		return f
	case records.EventReviewAgain:
		return followUpOf{event: FollowReReview, mode: r.OnReReview, reactions: h.Reactions.ReReview}
	case records.EventMerged:
		return followUpOf{event: FollowMerged, mode: r.OnMerge, reactions: h.Reactions.Merged}
	case records.EventClosed:
		return followUpOf{event: FollowClosed, mode: r.OnClose, reactions: h.Reactions.Closed}
	}
	return followUpOf{}
}

// react adds the reactions to the post of an item's pull request, apart from
// those that got an answer at an earlier try of the job. One that is refused is
// logged and left out. If all are, so is the item.
func (h *handling) react(ctx context.Context, i int, names []string) error {
	it := h.job.Items[i]
	s := h.prs[it.Entry.PR]
	ref := chat.MessageRef(s.notes[notePost])
	var refused []string
	for _, name := range names {
		why, answered := s.attempt.Reactions[it.Entry.Key][name]
		if !answered {
			_, err := h.call(ctx, callReact, func() error { return h.Sender.React(ctx, ref, name) })
			if errors.Is(err, errAgain) {
				return err
			}
			if err != nil {
				why = err.Error()
			}
			s.attempt.reacted(it.Entry.Key, name, why)
		}
		if why != "" {
			refused = append(refused, fmt.Sprintf("the reaction %s: %s", name, why))
		}
	}
	if len(refused) > 0 && len(refused) == len(names) {
		h.refuse(i, strings.Join(refused, "; "))
		return nil
	}
	for _, why := range refused {
		h.logRefused(it, queue.LogReactionRefused, why)
	}
	h.told(i)
	return nil
}

// followUp sends the follow-up in words for an item. One about a pull request that
// the channel was shown in a list goes in the list's thread, unless the rule asks
// for a new message, and names the pull request.
func (h *handling) followUp(ctx context.Context, i int) error {
	it := h.job.Items[i]
	notes := h.prs[it.Entry.PR].notes
	f := h.followUpFor(it)
	alone := f.mode == records.ModeMessage
	m := followUpMessage(it.PR, it.Rule, f.event, f.approvers, alone || notes[noteList] != "", h.GitHubWeb)
	if it.Late {
		m = lateMessage(m)
	}
	_, _, err := h.send(ctx, []int{i}, func() (chat.MessageRef, error) {
		if alone {
			return h.Sender.Post(ctx, chat.Channel{ID: h.job.Destination}, m)
		}
		return h.Sender.Reply(ctx, chat.MessageRef(notes[notePost]), m, f.mode == records.ModeThreadChannel)
	})
	return err
}

// post makes the first post of an item's pull request, which shows what the items
// at with tell. The ping asks for a review, so a pull request that needs none is
// posted without one.
func (h *handling) post(ctx context.Context, i int, with []int) error {
	it := h.job.Items[i]
	var ping records.Ping
	if it.State == records.PostOpen {
		ping = it.Rule.Ping
	}
	m, err := h.postMessage(ctx, it, ping)
	if err != nil {
		return err
	}
	if it.Late {
		m = lateMessage(m)
	}
	ref, sent, err := h.send(ctx, append([]int{i}, with...), func() (chat.MessageRef, error) {
		return h.Sender.Post(ctx, chat.Channel{ID: h.job.Destination}, m)
	})
	if err != nil || !sent {
		return err
	}
	notes := map[string]string{notePost: string(ref)}
	if who := mentionNote(ping); who != "" {
		notes[noteMentions] = who
	}
	if it.Late {
		notes[noteLate] = "yes"
	}
	s := h.prs[it.Entry.PR]
	s.notes, s.state = notes, it.State
	return nil
}

// postMessage builds the post of an item's pull request under its rule, which
// mentions whoever ping names. The error is that of the data store.
func (h *handling) postMessage(ctx context.Context, it queue.Item, ping records.Ping) (chat.Message, error) {
	pr := it.PR
	d := PostDetails{Description: pr.Description, DescriptionCut: pr.DescriptionCut, AuthorURL: pr.AuthorURL, AuthorAvatar: pr.AuthorAvatar, Ping: ping}
	d = d.under(it.Rule)
	if pr.AuthorID > 0 {
		link, linked, err := h.Records.Link(ctx, pr.AuthorID)
		if damaged(err) {
			h.Log.Warn("could not read the author's link, so the post leaves out their name in the chat app", queue.PRAttr(pr.Ref, pr.Repository), "err", err)
		} else if err != nil {
			return chat.Message{}, err
		}
		if linked {
			d.Author, d.AuthorName = &link.Chat, h.nameOf(ctx, pr, link.Chat)
		}
	}
	return PostMessage(pr, d), nil
}

func damaged(err error) bool {
	_, ok := errors.AsType[*records.DamagedError](err)
	return ok
}

// nameOf gives a chat user's name, or nothing if it cannot be read: a post
// without the name is better than none. Once reading one has failed in a way that
// the next would too, no other is read for the job, so that the time it has goes
// to its posts.
func (h *handling) nameOf(ctx context.Context, pr records.PullRequest, u chat.User) string {
	name, known := h.names[u]
	if known || h.noNames || h.heldFor(callName) > 0 {
		return name
	}
	name, err := h.Directory.DisplayName(ctx, u)
	if err != nil {
		h.Log.Warn("could not read the author's name in the chat app, so the post leaves it out", queue.PRAttr(pr.Ref, pr.Repository), "chat_user", u.ID, "err", err)
		if wait, limited := chat.IsRateLimited(err); limited {
			h.hold(callName, wait)
		}
		h.noNames = !chat.IsPermanent(err)
		name = ""
	}
	h.names[u] = name
	return name
}

// A mention is noted as "user/<tenant>/<ID>" or "group/<ID>".
const (
	mentionsUser  = "user/"
	mentionsGroup = "group/"
)

// mentionNote is the note of whom a post mentions, or empty if that is nobody.
func mentionNote(p records.Ping) string {
	switch {
	case p.Group != chat.Group{}:
		return mentionsGroup + p.Group.ID
	case p.User != chat.User{}:
		return mentionsUser + userName(p.User)
	}
	return ""
}

// parseMentionNote reads back a note that mentionNote gave. Any other is nobody.
func parseMentionNote(note string) records.Ping {
	if id, ok := strings.CutPrefix(note, mentionsGroup); ok {
		return records.Ping{Group: chat.Group{ID: id}}
	}
	if name, ok := strings.CutPrefix(note, mentionsUser); ok {
		if u, err := parseUser(name); err == nil {
			return records.Ping{User: u}
		}
	}
	return records.Ping{}
}
