package slackui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
)

func userGroup(id, handle, name string) chat.UserGroup {
	return chat.UserGroup{Group: chat.Group{ID: id}, Handle: handle, Name: name}
}

func disabledGroup(id, handle, name string) chat.UserGroup {
	g := userGroup(id, handle, name)
	g.Disabled = true
	return g
}

// theGroups are a workspace's groups, in the order Slack might give them.
var theGroups = []chat.UserGroup{
	userGroup("S1", "@payments-duty", "Payments on call"),
	userGroup("S2", "@backend", "Backend and payments platform"),
	disabledGroup("S3", "@pay-old", "Old payments"),
	userGroup("S4", "@Payments", "Payments team"),
	userGroup("S5", "@design", ""),
}

// lists has every workspace list the groups, or fail.
func lists(groups []chat.UserGroup, err error) func(context.Context, string) ([]chat.UserGroup, error) {
	return func(context.Context, string) ([]chat.UserGroup, error) { return groups, err }
}

// texts are the options' texts.
func texts(options []*slack.OptionBlockObject) []string {
	var out []string
	for _, o := range options {
		out = append(out, o.Text.Text)
	}
	return out
}

func TestSuggest(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	var asked []string
	f.views.groups = func(_ context.Context, workspace string) ([]chat.UserGroup, error) {
		asked = append(asked, workspace)
		return theGroups, nil
	}
	payments, duty := "@Payments · Payments team", "@payments-duty · Payments on call"
	backend := "@backend · Backend and payments platform"
	for _, tt := range []struct {
		query string
		want  []string
	}{
		{"", []string{backend, "@design", payments, duty}},
		{"pay", []string{payments, duty, backend}},
		{" @PAY ", []string{payments, duty}},
		{"duty", []string{duty}},
		{"team", []string{payments}},
		{"old", nil},
	} {
		got := f.ui.Suggest(ctx, slackapp.Suggestion{User: alice, Workspace: "T9", ActionID: "ping_group", Query: tt.query})
		if !slices.Equal(texts(got), tt.want) {
			t.Errorf("%q gave %q, want %q", tt.query, texts(got), tt.want)
		}
	}
	if got := f.ui.Suggest(ctx, slackapp.Suggestion{User: alice, Workspace: "T9", ActionID: "ping_group", Query: "duty"}); got[0].Value != "S1" {
		t.Errorf("the option's value is %q", got[0].Value)
	}
	if n := len(asked); n != 7 || asked[0] != "T9" {
		t.Errorf("asked about %q", asked)
	}
	if got := f.ui.Suggest(ctx, slackapp.Suggestion{User: alice, Workspace: "T9", ActionID: "org"}); got != nil || len(asked) != 7 {
		t.Errorf("another menu got %q", texts(got))
	}

	f.views.groups = lists(nil, errors.New("slack usergroups.list: internal_error"))
	if got := f.ui.Suggest(ctx, slackapp.Suggestion{User: alice, ActionID: "ping_group", Query: "VALUEMARKER"}); got != nil {
		t.Errorf("a failure gave %q", texts(got))
	}
	if s := f.log.String(); !strings.Contains(s, "could not list the user groups") || strings.Contains(s, "VALUEMARKER") {
		t.Errorf("the log is %s", s)
	}
}

// Slack takes 100 options of 75 characters.
func TestSuggestLimits(t *testing.T) {
	var many []chat.UserGroup
	for i := range 150 {
		many = append(many, userGroup(fmt.Sprintf("S%d", i), fmt.Sprintf("@group-%03d", i), strings.Repeat("ü", 100)))
	}
	got := texts(groupOptions(many, "group"))
	if len(got) != 100 || !strings.HasPrefix(got[99], "@group-099 · ü") || len([]rune(got[0])) != 75 {
		t.Errorf("%d options, the last %q", len(got), got[len(got)-1])
	}
	long := disabledGroup("S1", "@"+strings.Repeat("x", 100), "")
	if got := groupText(long); len([]rune(got)) != 75 || !strings.HasSuffix(got, "x… (disabled in Slack)") {
		t.Errorf("a long disabled group is %q", got)
	}
}

// pingFields are the labels of a form's fields for the ping, and the option that the
// menu of groups starts with.
func pingFields(v slack.ModalViewRequest) (labels []string, chosen *slack.OptionBlockObject) {
	for _, b := range v.Blocks.BlockSet {
		if in, ok := b.(*slack.InputBlock); ok && strings.HasPrefix(in.BlockID, "ping") {
			labels = append(labels, in.Label.Text)
			chosen = in.Element.(*slack.SelectBlockElement).InitialOption
		}
	}
	return labels, chosen
}

// The menu is in the form when the workspace has a group to choose, when the rule
// has one, and when Slack does not say.
func TestFormHasGroupMenu(t *testing.T) {
	alone, both := []string{"Ping"}, []string{"Ping a person", "Or ping a user group"}
	failed := errors.New("slack usergroups.list: internal_error")
	noScope := chat.NoAccess(errors.New("slack usergroups.list: missing_scope"))
	old := theGroups[2:3]
	for _, tt := range []struct {
		name   string
		groups []chat.UserGroup
		err    error
		pings  string
		want   []string
		chosen string
	}{
		{"none", nil, nil, "", alone, ""},
		{"only a disabled one", old, nil, "", alone, ""},
		{"no scope", nil, noScope, "", alone, ""},
		{"some", theGroups, nil, "", both, ""},
		{"a failure", nil, failed, "", both, ""},
		{"a rule with a group", theGroups, nil, "S1", both, "@payments-duty · Payments on call"},
		{"a rule with a disabled group", old, nil, "S3", both, "@pay-old (disabled in Slack)"},
		{"a rule with a group Slack does not list", theGroups, nil, "S9", both, "The user group chosen before"},
		{"a rule with a group, and a failure", nil, failed, "S1", both, "The user group chosen before"},
		{"a rule with a group, and no scope", nil, noScope, "S1", both, "The user group chosen before"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, store.NewMemory())
			f.link(t, alice, 101, "octocat")
			f.views.groups = lists(tt.groups, tt.err)
			r := sampleRules()[0]
			r.Ping = records.Ping{Group: chat.Group{ID: tt.pings}}
			f.seed(t, r)
			f.ui.Action(ctx, editAction(alice, "1"))
			labels, chosen := pingFields(f.loaded(t, "views.push", "T-ACT"))
			if !slices.Equal(labels, tt.want) {
				t.Errorf("fields %q, want %q", labels, tt.want)
			}
			if tt.pings == "" {
				if chosen != nil {
					t.Errorf("chosen %+v, want none", chosen)
				}
			} else if chosen == nil || chosen.Value != tt.pings || chosen.Text.Text != tt.chosen {
				t.Errorf("chosen %+v, want %s %q", chosen, tt.pings, tt.chosen)
			}
		})
	}
}

// The groups are asked for about the workspace the form is in, while GitHub is asked
// for the organisations.
func TestFormWithSlowGroups(t *testing.T) {
	timed(t, 5*time.Second, func(t *testing.T, f fixture, m *memViews) {
		var asked []string
		m.groups = func(ctx context.Context, workspace string) ([]chat.UserGroup, error) {
			asked = append(asked, workspace)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		c := inChannel(alice, "add", false)
		c.Workspace = "T8"
		f.command(c)
		a := listAction(alice, actionAdd, "")
		a.Workspace = "T9"
		f.ui.Action(ctx, a)
		if !slices.Equal(asked, []string{"T8", "T9"}) || len(m.updates) != 2 || m.updates[0].at != 5*time.Second || m.updates[1].at != 10*time.Second {
			t.Errorf("asked about %q, updates %+v", asked, m.updates)
		}
	})
	timed(t, 0, func(t *testing.T, f fixture, m *memViews) {
		m.groups = func(ctx context.Context, _ string) ([]chat.UserGroup, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		f.command(inChannel(alice, "add", false))
		if len(m.updates) != 1 || m.updates[0].at != 2*time.Second {
			t.Errorf("updates %+v", m.updates)
		}
		synctest.Wait()
	})
}

// A form that was refused comes back with the menu if it had it, and with the group
// that was chosen.
func TestRefusedFormWithGroups(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.views.groups = func(_ context.Context, workspace string) ([]chat.UserGroup, error) {
		if workspace != "T9" {
			t.Errorf("asked about the workspace %q", workspace)
		}
		return theGroups, nil
	}
	m := metadata{Channel: "C1"}
	submit := func(ping, group string) slack.ModalViewRequest {
		t.Helper()
		v := goodValues()
		v["ping"], v["ping_group"] = ping, group
		v["notify_on_merge"] = "shout"
		s := formSubmission(alice, m, v)
		s.Workspace = "T9"
		f.waits(t, s)
		return f.slack.expect(t, "views.update")[0].view(t)
	}

	v := submit("U7", "S1")
	if got := under(v)["ping_group"]; got != "Choose a person or a user group, not both." {
		t.Errorf("under the menu: %q", got)
	}
	if got := sections(v)[0]; got != `This notification was not saved. See the messages under "Or ping a user group" and "When merged".` {
		t.Errorf("the form starts with %q", got)
	}
	if labels, chosen := pingFields(v); len(labels) != 2 || chosen == nil || chosen.Value != "S1" || chosen.Text.Text != "@payments-duty · Payments on call" {
		t.Errorf("fields %q, chosen %+v", labels, chosen)
	}
	if !strings.Contains(mustJSON(t, v), `"initial_user":"U7"`) {
		t.Errorf("the person is gone: %s", mustJSON(t, v))
	}

	// With no group chosen, Slack need not be asked again.
	f.views.groups = nil
	if labels, chosen := pingFields(submit("U7", "")); len(labels) != 2 || chosen != nil {
		t.Errorf("fields %q, chosen %+v", labels, chosen)
	}
}

// Slack answers nothing. A rule that changed meanwhile is not saved, and its form is
// not drawn again, so the groups are not asked for, and there is time for the direct
// message. One whose form is drawn again has time for it too.
func TestRefusedFormWithSlowGroups(t *testing.T) {
	for _, changed := range []bool{false, true} {
		timed(t, 0, func(t *testing.T, f fixture, m *memViews) {
			r := f.seed(t, sampleRules()[2])[0]
			v := goodValues()
			v["ping_group"] = "S1"
			s := formSubmission(alice, metadata{Channel: "C1", List: "VLIST", Rule: r.Number, Version: r.Version}, v)
			if changed {
				if _, err := f.db.PutRule(ctx, r); err != nil {
					t.Fatal(err)
				}
			} else {
				v["ping"] = "U7"
			}
			m.stuck = true
			f.ui.sender = inTime{f.sender}
			asked := 0
			m.groups = func(ctx context.Context, _ string) ([]chat.UserGroup, error) {
				asked++
				<-ctx.Done()
				return nil, ctx.Err()
			}
			f.ui.Submission(ctx, s, func(slackapp.SubmissionReply) {})
			if took := time.Since(m.start); took > drawLimit || changed != (asked == 0) || len(f.sender.Calls()) != 1 {
				t.Errorf("changed %v: took %v, asked %d times, sent %d", changed, took, asked, len(f.sender.Calls()))
			}
		})
	}
}
