// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
)

const twoGroups = `{"ok":true,"usergroups":[
	{"id":"S1","team_id":"T1","is_usergroup":true,"name":"Payments on call","handle":"payments-duty","date_delete":0},
	{"id":"S2","team_id":"T1","is_usergroup":true,"name":"Old team","handle":"old-team","date_delete":1700000000}]}`

var wantTwoGroups = []chat.UserGroup{
	{Group: chat.Group{ID: "S1"}, Handle: "@payments-duty", Name: "Payments on call"},
	{Group: chat.Group{ID: "S2"}, Handle: "@old-team", Name: "Old team", Disabled: true},
}

func TestUserGroups(t *testing.T) {
	for _, tt := range []struct {
		name   string
		answer string
		want   []chat.UserGroup
		err    []string
		lacks  bool
	}{
		{"two", twoGroups, wantTwoGroups, nil, false},
		{"none", `{"ok":true,"usergroups":[]}`, nil, nil, false},
		{"a plan without them", `{"ok":false,"error":"plan_upgrade_required"}`, nil, nil, false},
		{"a missing scope", `{"ok":false,"error":"missing_scope","needed":"usergroups:read","provided":"commands"}`, nil,
			[]string{"usergroups.list", "missing_scope", "the bot scope usergroups:read", "reinstalled"}, true},
		{"another failure", `{"ok":false,"error":"internal_error"}`, nil, []string{"usergroups.list", "internal_error"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			f.answerJSON("usergroups.list", tt.answer)
			got, err := f.client().UserGroups(context.Background(), "T1")
			f.expect("usergroups.list", map[string]string{"include_disabled": "true", "team_id": "", "include_users": ""})
			if len(got) != len(tt.want) || len(got) > 0 && !reflect.DeepEqual(got, tt.want) {
				t.Errorf("groups %+v, want %+v", got, tt.want)
			}
			if (err != nil) != (tt.err != nil) || chat.LacksAccess(err) != tt.lacks {
				t.Fatalf("error %v, lacking an access %v", err, chat.LacksAccess(err))
			}
			for _, s := range tt.err {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("%q does not say %q", err, s)
				}
			}
		})
	}
}

// An org-level install names the workspace, and keeps an answer for each.
func TestUserGroupsOfAnOrganisation(t *testing.T) {
	f := newFakeSlack(t)
	f.answerJSON("auth.test", `{"ok":true,"user_id":"U0BOT","bot_id":"B1","enterprise_id":"E1","is_enterprise_install":true}`)
	f.answer("usergroups.list", func(v url.Values) (int, string) {
		return http.StatusOK, `{"ok":true,"usergroups":[{"id":"S-` + v.Get("team_id") + `","handle":"dev","name":"Dev"}]}`
	})
	c := f.client()
	if _, err := c.CheckInstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.take()
	for range 2 {
		for _, workspace := range []string{"T1", "T2"} {
			got, err := c.UserGroups(context.Background(), workspace)
			if err != nil || len(got) != 1 || got[0].Group.ID != "S-"+workspace {
				t.Errorf("%s: %+v, %v", workspace, got, err)
			}
		}
	}
	if calls := f.take(); len(calls) != 2 {
		t.Errorf("%d calls, want one for each workspace", len(calls))
	}
}

// An answer is kept for a minute, and a failure for 5 seconds.
func TestUserGroupsAreKept(t *testing.T) {
	for _, tt := range []struct {
		name   string
		answer string
		keep   time.Duration
	}{
		{"an answer", twoGroups, time.Minute},
		{"a plan without them", `{"ok":false,"error":"plan_upgrade_required"}`, time.Minute},
		{"a failure", `{"ok":false,"error":"internal_error"}`, 5 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSlack(t)
			f.answerJSON("usergroups.list", tt.answer)
			c := f.client()
			var mu sync.Mutex
			now := time.Now()
			c.groups.now = func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return now
			}
			ask := func(after time.Duration, calls int) {
				t.Helper()
				mu.Lock()
				now = now.Add(after)
				mu.Unlock()
				_, _ = c.UserGroups(context.Background(), "")
				if n := len(f.take()); n != calls {
					t.Errorf("%d calls, want %d", n, calls)
				}
			}
			ask(0, 1)
			ask(tt.keep-time.Millisecond, 0)
			ask(time.Millisecond, 1)
		})
	}
}

// Someone who stops waiting does not stop the call, and those who ask while it is
// made wait for the same answer.
func TestUserGroupsAskedTogether(t *testing.T) {
	f := newFakeSlack(t)
	asked, release := make(chan struct{}), make(chan struct{})
	f.answer("usergroups.list", func(url.Values) (int, string) {
		close(asked)
		<-release
		return http.StatusOK, twoGroups
	})
	c := f.client()
	ctx, cancel := context.WithCancel(context.Background())
	gaveUp := make(chan error, 1)
	go func() {
		_, err := c.UserGroups(ctx, "")
		gaveUp <- err
	}()
	<-asked
	cancel()
	if err := <-gaveUp; !errors.Is(err, context.Canceled) {
		t.Errorf("the one who gave up: %v", err)
	}

	var waiting sync.WaitGroup
	for range 3 {
		waiting.Go(func() {
			if got, err := c.UserGroups(context.Background(), ""); err != nil || !reflect.DeepEqual(got, wantTwoGroups) {
				t.Errorf("one who waited: %+v, %v", got, err)
			}
		})
	}
	close(release)
	waiting.Wait()
	if n := len(f.take()); n != 1 {
		t.Errorf("%d calls, want 1", n)
	}
}
