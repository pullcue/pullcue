// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
)

// groupsScope is the bot scope UserGroups needs. No other call needs it.
const groupsScope = "usergroups:read"

// The times that an answer to usergroups.list is kept. Slack takes about 20 of
// these calls a minute, and a menu may ask for the groups at each character that
// is typed in it.
const (
	keepGroups       = time.Minute
	keepGroupsFailed = 5 * time.Second
)

// groupLists keeps the last answer to usergroups.list for each workspace. The
// zero value is ready to use.
type groupLists struct {
	mu sync.Mutex
	// lists is by workspace ID. The one workspace of a workspace install has an
	// empty ID.
	lists map[string]*groupList
	// now is the clock. Nil is the real one.
	now func() time.Time
}

// groupList is one workspace's answer. Its other fields are set before done is
// closed, and are not read until then.
type groupList struct {
	done   chan struct{}
	at     time.Time
	groups []chat.UserGroup
	err    error
}

// UserGroups lists the user groups of a workspace with usergroups.list, the
// disabled ones too. workspace is needed for an org-level install, and any other
// install lists its own whatever it says. A workspace on a plan without user
// groups has none. When the token lacks the scope, the error is marked as lacking
// an access and names the scope, as React's does.
//
// An answer is kept for a minute, and a failure for 5 seconds, for whoever asks
// meanwhile. The call goes on when ctx is done, so that the next to ask finds its
// answer.
func (c *Client) UserGroups(ctx context.Context, workspace string) ([]chat.UserGroup, error) {
	if !c.Install().OrgLevel {
		workspace = ""
	}
	l := c.groups.get(workspace, func() ([]chat.UserGroup, error) {
		return c.listGroups(context.WithoutCancel(ctx), workspace)
	})
	select {
	case <-l.done:
		return slices.Clone(l.groups), l.err
	case <-ctx.Done():
		return nil, wrap("usergroups.list", ctx.Err())
	}
}

// get returns the workspace's list, which may not have its answer yet. If there is
// none, or it is too old, it is a new one, and list is called to fill it.
func (g *groupLists) get(workspace string, list func() ([]chat.UserGroup, error)) *groupList {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now
	if now == nil {
		now = time.Now
	}
	if l := g.lists[workspace]; l != nil && l.fresh(now()) {
		return l
	}
	l := &groupList{done: make(chan struct{})}
	if g.lists == nil {
		g.lists = make(map[string]*groupList)
	}
	g.lists[workspace] = l
	go func() {
		defer close(l.done)
		l.groups, l.err = list()
		l.at = now()
	}()
	return l
}

// fresh reports whether the list can still be used: it is waiting for its answer,
// or got it a short time ago.
func (l *groupList) fresh(now time.Time) bool {
	select {
	case <-l.done:
	default:
		return true
	}
	keep := keepGroups
	if l.err != nil {
		keep = keepGroupsFailed
	}
	return now.Sub(l.at) < keep
}

// listGroups makes the call. An empty workspace names none.
func (c *Client) listGroups(ctx context.Context, workspace string) ([]chat.UserGroup, error) {
	opts := []slack.GetUserGroupsOption{slack.GetUserGroupsOptionIncludeDisabled(true)}
	if workspace != "" {
		opts = append(opts, slack.GetUserGroupsOptionTeamID(workspace))
	}
	list, err := c.api.GetUserGroupsContext(ctx, opts...)
	switch errorCode(err) {
	case "plan_upgrade_required":
		return nil, nil
	case "missing_scope":
		return nil, chat.NoAccess(fmt.Errorf("%w: the Slack App needs the bot scope %s, and must be reinstalled after it is added",
			wrap("usergroups.list", err), groupsScope))
	}
	if err != nil {
		return nil, wrap("usergroups.list", err)
	}
	out := make([]chat.UserGroup, len(list))
	for i, g := range list {
		out[i] = chat.UserGroup{Group: chat.Group{ID: g.ID}, Handle: "@" + g.Handle, Name: g.Name, Disabled: g.DateDelete != 0}
	}
	return out, nil
}
