// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/githubapp/githubtest"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/rules"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
)

// slackCall is one request the fake Slack received: the method and the JSON
// body slack-go sends for the views methods.
type slackCall struct {
	Method  string
	Trigger string `json:"trigger_id"`
	// ViewID is the view that is updated. For one named by an external ID, which
	// is kept too, it is the view of the submission that gave it that ID.
	ViewID     string `json:"view_id"`
	ExternalID string `json:"external_id"`
	View       json.RawMessage
}

// submittedIn is the view whose submission was answered with a waiting view that
// has the external ID.
func submittedIn(externalID string) string {
	id, _, _ := strings.Cut(externalID, "-")
	return id
}

// view decodes the call's view.
func (c slackCall) view(t *testing.T) slack.ModalViewRequest {
	t.Helper()
	var v slack.ModalViewRequest
	if err := json.Unmarshal(c.View, &v); err != nil {
		t.Fatalf("%s sent a view that does not decode: %v", c.Method, err)
	}
	return v
}

// fakeSlack stands in for Slack's Web API. Every method answers ok, unless
// it is told to fail.
type fakeSlack struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls []slackCall
	fail  map[string]string
}

func newFakeSlack(t *testing.T) *fakeSlack {
	f := &fakeSlack{fail: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, _ := strings.CutPrefix(r.URL.Path, "/api/")
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("%s: %v", method, err)
		}
		c := slackCall{Method: method}
		var req struct {
			Trigger    string          `json:"trigger_id"`
			ViewID     string          `json:"view_id"`
			ExternalID string          `json:"external_id"`
			View       json.RawMessage `json:"view"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("%s: the body is not JSON: %v", method, err)
		}
		c.Trigger, c.ViewID, c.ExternalID, c.View = req.Trigger, req.ViewID, req.ExternalID, req.View
		if c.ExternalID != "" {
			if c.ViewID != "" {
				t.Errorf("%s names a view by both of its IDs", method)
			}
			c.ViewID = submittedIn(c.ExternalID)
		}
		if r.Header.Get("Authorization") != "Bearer xoxb-test-token" {
			t.Errorf("%s was not sent the bot token", method)
		}
		f.mu.Lock()
		f.calls = append(f.calls, c)
		code := f.fail[method]
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if code != "" {
			_, _ = fmt.Fprintf(w, `{"ok":false,"error":%q}`, code)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"view":{"id":"VNEW"}}`)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// failWith makes method answer with Slack's error code.
func (f *fakeSlack) failWith(method, code string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[method] = code
}

// take returns the calls received since the last take.
func (f *fakeSlack) take() []slackCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

// peek returns the calls received since the last take, and keeps them.
func (f *fakeSlack) peek() []slackCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// expect checks that the calls since the last take went to these methods,
// in this order, and returns them.
func (f *fakeSlack) expect(t *testing.T, methods ...string) []slackCall {
	t.Helper()
	calls := f.take()
	var got []string
	for _, c := range calls {
		got = append(got, c.Method)
	}
	if !slices.Equal(got, methods) {
		t.Fatalf("Slack calls = %v, want %v", got, methods)
	}
	return calls
}

// fakeGitHub answers the rules service from maps keyed by lower-case names.
type fakeGitHub struct {
	*githubtest.Accounts
	mu       sync.Mutex
	installs map[string]int64
	repos    map[string]githubapp.Repository
	// perms is by "owner/name login". A pair not in it is not found.
	perms map[string]string
	teams map[string]githubapp.Team
	// insts are the app's installations, and instsErr fails listing them.
	insts    []githubapp.Installation
	instsErr error
	// instErr fails finding a repository's installation.
	instErr error
	// wait is how long each call takes. Below 0, none is ever answered.
	wait time.Duration
}

// pause takes the time of one call.
func (f *fakeGitHub) pause(ctx context.Context) error {
	switch {
	case f.wait < 0:
		<-ctx.Done()
		return ctx.Err()
	case f.wait > 0:
		select {
		case <-time.After(f.wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func newFakeGitHub() *fakeGitHub {
	org := githubapp.Account{ID: 50, Login: "acme", Type: "Organization"}
	return &fakeGitHub{
		Accounts: githubtest.NewAccounts(map[string]int64{"octocat": 101, "octocat-work": 102, "hubber": 103}),
		installs: map[string]int64{"acme/api": 7, "acme/web": 7, "acme/secret": 7},
		repos: map[string]githubapp.Repository{
			"acme/api":    {ID: 100, FullName: "acme/api", Owner: org},
			"acme/web":    {ID: 101, FullName: "acme/web", Owner: org},
			"acme/secret": {ID: 102, FullName: "acme/secret", Private: true, Owner: org},
		},
		perms: map[string]string{
			"acme/api octocat":    githubapp.PermissionWrite,
			"acme/web octocat":    githubapp.PermissionRead,
			"acme/secret octocat": githubapp.PermissionNone,
		},
		teams: map[string]githubapp.Team{"acme/payments": {ID: 9, Slug: "payments", Org: "acme", OrgID: 50}},
		insts: []githubapp.Installation{{ID: 7, Account: org}},
	}
}

func (f *fakeGitHub) Installations(ctx context.Context) ([]githubapp.Installation, error) {
	if err := f.pause(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.insts, f.instsErr
}

func (f *fakeGitHub) RepositoryInstallation(ctx context.Context, owner, name string) (githubapp.Installation, bool, error) {
	if err := f.pause(ctx); err != nil {
		return githubapp.Installation{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.installs[strings.ToLower(owner+"/"+name)]
	return githubapp.Installation{ID: id}, ok, f.instErr
}

func (f *fakeGitHub) Repository(ctx context.Context, _ int64, owner, name string) (githubapp.Repository, bool, error) {
	if err := f.pause(ctx); err != nil {
		return githubapp.Repository{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.repos[strings.ToLower(owner+"/"+name)]
	return r, ok, nil
}

// byID gives the name a repository is under, by its ID.
func (f *fakeGitHub) byID(id int64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for key, r := range f.repos {
		if r.ID == id {
			return key
		}
	}
	return "-/-"
}

func (f *fakeGitHub) RepositoryInstallationByID(ctx context.Context, id int64) (githubapp.Installation, bool, error) {
	owner, name, _ := strings.Cut(f.byID(id), "/")
	return f.RepositoryInstallation(ctx, owner, name)
}

func (f *fakeGitHub) RepositoryByID(ctx context.Context, inst, id int64) (githubapp.Repository, bool, error) {
	owner, name, _ := strings.Cut(f.byID(id), "/")
	return f.Repository(ctx, inst, owner, name)
}

func (f *fakeGitHub) Permission(ctx context.Context, _ int64, owner, name, login string) (string, int64, error) {
	if err := f.pause(ctx); err != nil {
		return "", 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.perms[strings.ToLower(owner+"/"+name)+" "+login]
	if !ok {
		return "", 0, githubtest.NotFound()
	}
	id, err := f.ID(login)
	return p, id, err
}

func (f *fakeGitHub) Membership(context.Context, int64, string, string) (bool, int64, error) {
	return false, 0, githubtest.NotFound()
}

func (f *fakeGitHub) Team(ctx context.Context, _ int64, org, slug string) (githubapp.Team, bool, error) {
	if err := f.pause(ctx); err != nil {
		return githubapp.Team{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.teams[strings.ToLower(org+"/"+slug)]
	return t, ok, nil
}

func (f *fakeGitHub) TeamByID(_ context.Context, _, org, id int64) (githubapp.Team, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.teams {
		if t.ID == id && t.OrgID == org {
			return t, true, nil
		}
	}
	return githubapp.Team{}, false, nil
}

func (f *fakeGitHub) TeamMember(context.Context, int64, string, string, string) (bool, error) {
	return false, nil
}

// web is the GitHub site the rule views link to.
const web = "https://github.com"

var (
	devChannel = chat.Channel{ID: "C1"}
	otherChan  = chat.Channel{ID: "C2"}
)

// sampleRules are three rules as stored, for the list.
func sampleRules() []records.Rule {
	return []records.Rule{
		{
			Number:       1,
			Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}, {ID: 101, Name: "acme/web"}},
			Team:         &records.RuleTeam{ID: 9, Name: "acme/payments"},
			Card:         records.CardSmall,
			Ping:         records.Ping{User: chat.User{Tenant: "T1", ID: "U7"}},
			OnApproval:   records.ModeThread, OnReReview: records.ModeMessage, OnMerge: records.ModeThreadChannel, OnClose: records.ModeEmoji,
			Channel: devChannel,
			Version: "11",
		},
		{
			Number:        2,
			Repositories:  []records.RuleRepository{{ID: 100, Name: "acme/api"}},
			RequireLabels: []string{"frontend", "needs review"},
			ExcludeLabels: []string{"wip"},
			Ping:          records.Ping{Group: chat.Group{ID: "S7"}},
			OnApproval:    records.ModeMessage, OnReReview: records.ModeNone, OnMerge: records.ModeNone, OnClose: records.ModeNone,
			Channel: devChannel,
			Version: "12",
		},
		{
			Number:       5,
			Repositories: []records.RuleRepository{{ID: 101, Name: "acme/web"}},
			Channel:      devChannel,
			Version:      "15",
		},
	}
}

// golden compares v, as indented JSON, with a file in testdata.
func golden(t *testing.T, file string, v any) {
	t.Helper()
	got, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Errorf("%s: got\n%s\nwant\n%s", file, got, want)
	}
}

// An alert block holds 200 characters, so a longer error goes on in another, cut
// between words.
func TestErrorAlert(t *testing.T) {
	word := strings.Repeat("é", 49)
	five := strings.Join([]string{word, word, word, word, word}, " ")
	for _, tt := range []struct {
		msg  string
		want []string
	}{
		{"Short.", []string{"Short."}},
		{five, []string{strings.Join([]string{word, word, word, word}, " "), word}},
		{strings.Repeat("a", 401), []string{strings.Repeat("a", 200), strings.Repeat("a", 200), "a"}},
		{strings.Repeat("a", 5000), []string{strings.Repeat("a", 200), strings.Repeat("a", 200), strings.Repeat("a", 200),
			strings.Repeat("a", 200), strings.Repeat("a", 199) + "…"}},
	} {
		var got []string
		for i, b := range errorAlert("id", tt.msg) {
			a := b.(*slack.AlertBlock)
			got = append(got, a.Text.Text)
			if a.Level != slack.AlertLevelError || (a.BlockID == "id") != (i == 0) {
				t.Errorf("block %d is %+v", i, a)
			}
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%q was cut into %q", tt.msg, got)
		}
	}
}

func TestListView(t *testing.T) {
	golden(t, "list.none.json", ListView(RuleList{GitHubWeb: web, Channel: devChannel}))
	golden(t, "list.one.json", ListView(RuleList{GitHubWeb: web, Channel: devChannel, Rules: sampleRules()[:1]}))
	golden(t, "list.many.json", ListView(RuleList{GitHubWeb: web, Channel: devChannel, Rules: sampleRules(),
		Notice: "You cannot delete this notification, because PullCue cannot find acme/secret, which it names, or you cannot read it on GitHub."}))
	golden(t, "delete.json", DeleteView(sampleRules()[1], "VLIST", web))
	golden(t, "waiting.json", WaitingView("Saving notification…", "PullCue is checking the repositories with GitHub.", "try again."))
	golden(t, "result.json", DoneView("Notification saved", ruleBlocks(sampleRules()[1], web, "", nil)...))
}

// TestListViewEscapes checks that names PullCue did not write cannot add
// markup to the list, that names link to GitHub, and that a field too long
// for Slack leaves whole values out.
func TestListViewEscapes(t *testing.T) {
	r := sampleRules()[0]
	r.Repositories = append(r.Repositories, records.RuleRepository{ID: 102, Name: "other/a&b"})
	r.RequireLabels = []string{"<!channel>", "a&b"}
	r.ExcludeLabels = nil
	for i := range 100 {
		r.ExcludeLabels = append(r.ExcludeLabels, fmt.Sprintf("label-%02d-%s", i, strings.Repeat("x", 30)))
	}
	matches := func(web string) []string {
		v := ListView(RuleList{GitHubWeb: web, Channel: devChannel, Rules: []records.Rule{r}})
		return strings.Split(v.Blocks.BlockSet[2].(*slack.SectionBlock).Text.Text, "\n")
	}
	got := matches(web)
	want := []string{
		"*<https://github.com/acme/api|acme/api>*, *<https://github.com/acme/web|acme/web>* and " +
			"*<https://github.com/other/a&amp;b|other/a&amp;b>*",
		"Team requested: <https://github.com/orgs/acme/teams/payments|payments>",
		"Must have the labels: &lt;!channel&gt; and a&amp;b",
	}
	if len(got) != 4 || !slices.Equal(got[:3], want) {
		t.Fatalf("lines\n%q\nwant\n%q", got, want)
	}
	skip := strings.TrimPrefix(got[3], "Skip if labelled: label-00-")
	if n := len([]rune(got[3])); skip == got[3] || n > maxLabels+len("Skip if labelled: ") || n < maxLabels-50 || !strings.HasSuffix(skip, "x, …") {
		t.Errorf("the skipped labels are %d characters: %q", n, got[3])
	}

	// With no site, the names are not links.
	if got := matches("")[0]; got != "*acme/api*, *acme/web* and *other/a&amp;b*" {
		t.Errorf("without a site: %q", got)
	}
}

// actions gives the rows of each section of fields in a view, as "left: right".
func actions(v slack.ModalViewRequest) [][]string {
	var out [][]string
	for _, b := range v.Blocks.BlockSet {
		if sec, ok := b.(*slack.SectionBlock); ok && len(sec.Fields) > 0 {
			var rows []string
			for pair := range slices.Chunk(sec.Fields, 2) {
				rows = append(rows, pair[0].Text+": "+pair[1].Text)
			}
			out = append(out, rows)
		}
	}
	return out
}

func TestRuleActions(t *testing.T) {
	want := [][]string{
		{"*👀 Needs a review*: Small card, pings <@U7>", "*✅ Approved*: Reply in thread",
			"*🔄 Another review required*: Post a new message", "*🎉 Merged*: Reply in thread, also in channel", "*❌ Closed*: Add a reaction"},
		{"*👀 Needs a review*: Medium card, pings <!subteam^S7>", "*✅ Approved*: Post a new message",
			"*🔄 Another review required*: Do nothing", "*🎉 Merged*: Do nothing", "*❌ Closed*: Do nothing"},
		{"*👀 Needs a review*: Medium card", "*✅ Approved*: Do nothing",
			"*🔄 Another review required*: Do nothing", "*🎉 Merged*: Do nothing", "*❌ Closed*: Do nothing"},
	}
	got := actions(ListView(RuleList{GitHubWeb: web, Channel: devChannel, Rules: sampleRules()}))
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
}

func TestFormView(t *testing.T) {
	golden(t, "form.new.json", FormView(RuleForm{Edit: rules.Edit{Channel: devChannel}, Organizations: []string{"acme", "solo"}}))
	golden(t, "form.edit.json", FormView(RuleForm{Edit: rules.EditOf(sampleRules()[1]), ListView: "VLIST", Organizations: []string{"acme", "solo"}}))
	golden(t, "form.refused.json", FormView(RuleForm{Edit: rules.EditOf(sampleRules()[1]), ListView: "VLIST", Organizations: []string{"acme", "solo"},
		Notice: "This notification was not saved.", Messages: map[rules.Field]string{
			rules.FieldNone:         "PullCue is not in this channel, so it cannot post here.",
			rules.FieldRepositories: "PullCue cannot find acme/checkuot, or you cannot read it on GitHub.",
			rules.FieldOnClose:      "Choose one of the options.",
		}}))
	golden(t, "connect.json", ConnectView("Run /pullcue connect, then open the list again."))
	// In a workspace with user groups, the form has a menu of them.
	golden(t, "form.groups.json", FormView(RuleForm{Edit: rules.EditOf(sampleRules()[1]), ListView: "VLIST", Organizations: []string{"acme", "solo"},
		Groups:   GroupMenu{Shown: true, Chosen: groupOption(userGroup("S7", "@payments-duty", "Payments on call"))},
		Messages: map[rules.Field]string{rules.FieldPingGroup: "Choose a person or a user group, not both."}}))
}

func TestFormViewFromRule(t *testing.T) {
	v := FormView(RuleForm{Edit: rules.EditOf(sampleRules()[0]), ListView: "VLIST"})
	got, selected := map[string]string{}, map[string][]string{}
	for _, b := range v.Blocks.BlockSet {
		switch b := b.(type) {
		case *slack.InputBlock:
			switch e := b.Element.(type) {
			case *slack.PlainTextInputBlockElement:
				got[b.BlockID] = e.InitialValue
			case *slack.SelectBlockElement:
				got[b.BlockID] = e.InitialOption.Value
			}
		case *slack.SectionBlock:
			switch a := b.Accessory; {
			case a == nil:
			case a.SelectElement != nil:
				got[b.BlockID] = a.SelectElement.InitialOption.Value
			case a.MultiSelectElement != nil:
				selected[b.BlockID] = a.MultiSelectElement.InitialUsers
			}
		}
	}
	want := map[string]string{
		"org": "acme", "repositories": "api, web", "team": "payments", "require_labels": "", "exclude_labels": "", "card_style": "small",
		"notify_on_approval": "thread", "notify_on_re_review": "message", "notify_on_merge": "thread_channel", "notify_on_close": "emoji",
	}
	if !maps.Equal(got, want) {
		t.Errorf("inputs = %v, want %v", got, want)
	}
	// What the form shows, submitted unchanged, is the rule again.
	if p := readPing(selected, "T1"); p != sampleRules()[0].Ping {
		t.Errorf("the ping is read back as %+v", p)
	}
	e := ReadForm(got)
	if w := rules.EditOf(sampleRules()[0]); e.Org != w.Org || e.Repositories != w.Repositories || e.Team != w.Team || e.Card != w.Card ||
		e.OnApproval != w.OnApproval || e.OnReReview != w.OnReReview || e.OnMerge != w.OnMerge || e.OnClose != w.OnClose {
		t.Errorf("read back as %+v", e)
	}
	if v.Title.Text != "Edit notification" {
		t.Errorf("title %q", v.Title.Text)
	}
}

// TestViewsShowNoRuleNumber checks that a rule's number appears in no text a
// user sees, only in button values, block IDs and private metadata.
func TestViewsShowNoRuleNumber(t *testing.T) {
	r := sampleRules()[0]
	r.Number = 4242
	shown := func(v slack.ModalViewRequest) []string {
		texts := []string{v.Title.Text}
		for _, b := range v.Blocks.BlockSet {
			switch b := b.(type) {
			case *slack.SectionBlock:
				if b.Text != nil {
					texts = append(texts, b.Text.Text)
				}
				for _, f := range b.Fields {
					texts = append(texts, f.Text)
				}
				if b.Accessory != nil && b.Accessory.OverflowElement != nil {
					for _, o := range b.Accessory.OverflowElement.Options {
						texts = append(texts, o.Text.Text)
					}
				}
			case *slack.ActionBlock:
				for _, e := range b.Elements.ElementSet {
					if btn := e.(*slack.ButtonBlockElement); btn.Confirm != nil {
						texts = append(texts, btn.Text.Text, btn.Confirm.Title.Text, btn.Confirm.Text.Text)
					}
				}
			}
		}
		return texts
	}
	for name, v := range map[string]slack.ModalViewRequest{
		"list":   ListView(RuleList{GitHubWeb: web, Channel: devChannel, Rules: []records.Rule{r}}),
		"form":   FormView(RuleForm{Edit: rules.EditOf(r), ListView: "VLIST"}),
		"delete": DeleteView(r, "VLIST", web),
	} {
		for _, text := range shown(v) {
			if strings.Contains(text, "4242") {
				t.Errorf("%s shows the number: %q", name, text)
			}
		}
		if !strings.Contains(mustJSON(t, v), "4242") {
			t.Errorf("%s does not carry the number", name)
		}
	}
}

func TestListViewMoreThanFit(t *testing.T) {
	var many []records.Rule
	for i := 1; i <= 60; i++ {
		many = append(many, records.Rule{Number: i, Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}}, Channel: devChannel})
	}
	v := ListView(RuleList{GitHubWeb: web, Channel: devChannel, Rules: many, Notice: "A notice."})
	if got, _ := listed(t, v); len(got) != maxListed {
		t.Errorf("%d rules listed, want %d", len(got), maxListed)
	}
	var more string
	for _, b := range v.Blocks.BlockSet {
		if c, ok := b.(*slack.ContextBlock); ok && c.BlockID == "more" {
			more = c.ContextElements.Elements[0].(*slack.TextBlockObject).Text
		}
	}
	if want := "This channel has 60 notifications set up, and the list shows the first 30. Delete one to see more."; more != want {
		t.Errorf("more = %q, want %q", more, want)
	}
	if v := ListView(RuleList{GitHubWeb: web, Channel: devChannel, Rules: many[:maxListed]}); strings.Contains(mustJSON(t, v), "list shows the first") {
		t.Error("a list that fits says it does not")
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// checkSelect checks a select against Slack's limits, with a check that takes what
// it is, its text and the most characters allowed.
func checkSelect(t *testing.T, check func(what, s string, max int), e *slack.SelectBlockElement) {
	t.Helper()
	check("placeholder", e.Placeholder.Text, 150)
	if len(e.Options) > 100 {
		t.Errorf("%d options, Slack allows 100", len(e.Options))
	}
	for _, o := range e.Options {
		check("option", o.Text.Text, 75)
		check("option value", o.Value, 150)
	}
}

// TestRuleViewLimits checks the views against Slack's documented limits for
// a modal and its blocks, with far more and longer values than a real rule
// has.
func TestRuleViewLimits(t *testing.T) {
	long := func(prefix string, n int) string { return prefix + strings.Repeat("x", n-len(prefix)) }
	// A form takes at most 3,000 characters in a text input, so a rule saved
	// from one names at most about 20 repositories with names this long.
	var repos []records.RuleRepository
	var names []string
	for i := range 20 {
		n := long(fmt.Sprintf("org%d/", i), 140)
		repos = append(repos, records.RuleRepository{ID: records.RepositoryID(i + 1), Name: n})
		names = append(names, n)
	}
	var labels []string
	for i := range 50 {
		labels = append(labels, long(fmt.Sprintf("l%d", i), 50))
	}
	var many []records.Rule
	for i := 1; i <= 500; i++ {
		many = append(many, records.Rule{
			Number: 1_000_000 + i, Repositories: repos, Team: &records.RuleTeam{ID: 1, Name: long("org/", 259)},
			RequireLabels: labels, ExcludeLabels: labels, Ping: records.Ping{User: chat.User{ID: long("U", 20)}},
			OnApproval: records.ModeThreadChannel, OnReReview: records.ModeThreadChannel,
			OnMerge: records.ModeThreadChannel, OnClose: records.ModeThreadChannel, Channel: devChannel,
			Version: records.Version(strings.Repeat("9", 20)),
		})
	}
	// Nothing limits the length of one label but the text input it was typed in.
	longLabel := many[0]
	longLabel.RequireLabels = []string{long("l", 2990)}
	longLabel.ExcludeLabels = longLabel.RequireLabels
	edit := rules.EditOf(many[0])
	edit.Repositories = strings.Join(names, ", ")
	wrong := map[rules.Field]string{}
	for _, f := range rules.Fields {
		wrong[f] = long("w", 5000)
	}
	views := map[string]slack.ModalViewRequest{
		"list":                     ListView(RuleList{GitHubWeb: web, Channel: chat.Channel{ID: long("C", 20)}, Rules: many, Notice: long("n", 5000)}),
		"list with a long label":   ListView(RuleList{GitHubWeb: web, Channel: devChannel, Rules: []records.Rule{longLabel}}),
		"empty list":               ListView(RuleList{GitHubWeb: web, Channel: devChannel}),
		"new form":                 FormView(RuleForm{Edit: rules.Edit{Channel: chat.Channel{ID: long("C", 20)}}}),
		"edit form":                FormView(RuleForm{Edit: edit, ListView: long("V", 30)}),
		"refused form":             FormView(RuleForm{Edit: edit, ListView: long("V", 30), Notice: "Not saved.", Messages: wrong}),
		"refused form with groups": FormView(RuleForm{Edit: edit, ListView: long("V", 30), Notice: "Not saved.", Messages: wrong, Groups: GroupMenu{Shown: true}}),
		"delete":                   DeleteView(many[0], long("V", 30), web),
		"connect":                  ConnectView("Run /pullcue connect, then open the list again."),
	}
	for name, v := range views {
		t.Run(name, func(t *testing.T) {
			check := func(what string, s string, max int) {
				t.Helper()
				if s == "" || len([]rune(s)) > max {
					t.Errorf("%s is %d characters, Slack allows 1 to %d", what, len([]rune(s)), max)
				}
			}
			check("title", v.Title.Text, 24)
			if v.Close == nil && v.Submit == nil {
				t.Error("no button closes it")
			}
			if v.Close != nil {
				check("close", v.Close.Text, 24)
			}
			if v.Submit != nil {
				check("submit", v.Submit.Text, 24)
			}
			if len(v.PrivateMetadata) > 3000 {
				t.Errorf("private metadata is %d characters, Slack allows 3000", len(v.PrivateMetadata))
			}
			if n := len(v.Blocks.BlockSet); n > 100 {
				t.Errorf("%d blocks, Slack allows 100", n)
			}
			ids := map[string]bool{}
			for _, b := range v.Blocks.BlockSet {
				if id := b.ID(); id != "" {
					if ids[id] {
						t.Errorf("block ID %q is used twice", id)
					}
					ids[id] = true
					check("block ID", id, 255)
				}
				switch b := b.(type) {
				case *slack.SectionBlock:
					if b.Text != nil {
						check("section", b.Text.Text, 3000)
					} else if len(b.Fields) == 0 {
						t.Error("a section has neither text nor fields")
					}
					if len(b.Fields) > 10 {
						t.Errorf("%d fields in a section, Slack allows 10", len(b.Fields))
					}
					for _, f := range b.Fields {
						check("field", f.Text, 2000)
					}
					switch a := b.Accessory; {
					case a == nil:
					case a.SelectElement != nil:
						checkSelect(t, check, a.SelectElement)
					case a.MultiSelectElement != nil:
						check("placeholder", a.MultiSelectElement.Placeholder.Text, 150)
						for _, o := range a.MultiSelectElement.InitialOptions {
							check("option", o.Text.Text, 75)
						}
					case a.OverflowElement != nil:
						o := a.OverflowElement
						check("action ID", o.ActionID, 255)
						if len(o.Options) < 2 || len(o.Options) > 5 {
							t.Errorf("%d options in an overflow menu, Slack allows 2 to 5", len(o.Options))
						}
						for _, opt := range o.Options {
							check("option", opt.Text.Text, 75)
							check("option value", opt.Value, 150)
						}
					default:
						t.Fatalf("unexpected accessory %+v", a)
					}
				case *slack.HeaderBlock:
					check("header", b.Text.Text, 150)
				case *slack.ContextBlock:
					for _, e := range b.ContextElements.Elements {
						check("context", e.(*slack.TextBlockObject).Text, 3000)
					}
				case *slack.ActionBlock:
					if n := len(b.Elements.ElementSet); n > 25 {
						t.Errorf("%d elements in an actions block, Slack allows 25", n)
					}
					for _, e := range b.Elements.ElementSet {
						btn := e.(*slack.ButtonBlockElement)
						check("button", btn.Text.Text, 75)
						check("action ID", btn.ActionID, 255)
						if btn.Value != "" {
							check("button value", btn.Value, 2000)
						}
						if btn.Confirm != nil {
							check("confirm title", btn.Confirm.Title.Text, 100)
							check("confirm text", btn.Confirm.Text.Text, 300)
							check("confirm button", btn.Confirm.Confirm.Text, 30)
							check("deny button", btn.Confirm.Deny.Text, 30)
						}
					}
				case *slack.InputBlock:
					check("label", b.Label.Text, 2000)
					if b.Hint != nil {
						check("hint", b.Hint.Text, 2000)
					}
					switch e := b.Element.(type) {
					case *slack.PlainTextInputBlockElement:
						check("placeholder", e.Placeholder.Text, 150)
						if len([]rune(e.InitialValue)) > 3000 {
							t.Errorf("initial value is %d characters, Slack allows 3000", len([]rune(e.InitialValue)))
						}
					case *slack.SelectBlockElement:
						checkSelect(t, check, e)
					default:
						t.Errorf("unexpected input %T", e)
					}
				case *slack.AlertBlock:
					check("alert", b.Text.Text, 200)
				case *slack.DividerBlock:
				default:
					t.Errorf("unexpected block %T", b)
				}
			}
		})
	}
}

func TestReadForm(t *testing.T) {
	tests := []struct {
		name   string
		values map[string]string
		want   rules.Edit
	}{
		{"full", map[string]string{
			"repositories": "acme/api, acme/web", "team": "acme/payments",
			"require_labels": "frontend", "exclude_labels": "wip, draft",
			"card_style": "large", "notify_on_approval": "thread", "notify_on_re_review": "message", "notify_on_merge": "thread_channel", "notify_on_close": "emoji",
		}, rules.Edit{
			Repositories: "acme/api, acme/web", Team: "acme/payments", RequireLabels: "frontend", ExcludeLabels: "wip, draft",
			Card: records.CardLarge, OnApproval: records.ModeThread, OnReReview: records.ModeMessage, OnMerge: records.ModeThreadChannel, OnClose: records.ModeEmoji,
		}},
		{"minimal", map[string]string{
			"repositories": "acme/api", "team": "", "require_labels": "", "exclude_labels": "",
			"notify_on_approval": "none", "notify_on_merge": "none", "notify_on_close": "none",
		}, rules.Edit{Repositories: "acme/api", OnApproval: records.ModeNone, OnMerge: records.ModeNone, OnClose: records.ModeNone}},
		{"untidy", map[string]string{
			"repositories": "  acme/api ,acme/web,  ", "team": " acme/payments\t",
			"require_labels": " , frontend,,", "notify_on_merge": " message ", "unknown": "x",
		}, rules.Edit{
			Repositories: "acme/api ,acme/web,", Team: "acme/payments", RequireLabels: ", frontend,,",
			OnMerge: records.ModeMessage,
		}},
		{"nothing", nil, rules.Edit{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ReadForm(tt.values); got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestSubmitPing saves a rule with a ping, changes it, and takes it away.
func TestSubmitPing(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	m := metadata{Channel: "C1"}
	v := goodValues()
	for _, step := range []struct {
		person, group string
		want          records.Ping
	}{
		{"U7", "", records.Ping{User: chat.User{Tenant: alice.Tenant, ID: "U7"}}},
		{"U8", "", records.Ping{User: chat.User{Tenant: alice.Tenant, ID: "U8"}}},
		{"", "S7", records.Ping{Group: chat.Group{ID: "S7"}}},
		{"", "", records.Ping{}},
	} {
		v["ping"], v["ping_group"] = step.person, step.group
		if r := f.submit(formSubmission(alice, m, v)); r.Errors != nil {
			t.Fatalf("%+v was refused: %v", step, r.Errors)
		}
		saved, found, err := f.db.Rule(ctx, 1)
		if err != nil || !found || saved.Ping != step.want {
			t.Errorf("%+v saved as %+v (found %v, err %v)", step, saved.Ping, found, err)
		}
		m.Rule, m.Version = 1, saved.Version
	}
}

func TestMetadata(t *testing.T) {
	for _, m := range []metadata{
		{Channel: "C1"},
		{Channel: "C1", List: "V1"},
		{Channel: "C1", List: "V1", Rule: 12, Version: "345"},
		{Channel: "C1", Rule: 3, Version: "7"},
	} {
		got, err := readMetadata(m.encode())
		if err != nil || got != m {
			t.Errorf("%+v came back as %+v, %v", m, got, err)
		}
	}
	for _, bad := range []string{"", "{}", "not json", `{"list":"V1"}`, `{"channel":3}`} {
		if _, err := readMetadata(bad); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
	// The views carry it.
	if got, _ := readMetadata(ListView(RuleList{GitHubWeb: web, Channel: devChannel}).PrivateMetadata); got != (metadata{Channel: "C1"}) {
		t.Errorf("list metadata %+v", got)
	}
	e := rules.EditOf(sampleRules()[1])
	if got, _ := readMetadata(FormView(RuleForm{Edit: e, ListView: "VLIST"}).PrivateMetadata); got != (metadata{Channel: "C1", List: "VLIST", Rule: 2, Version: "12"}) {
		t.Errorf("form metadata %+v", got)
	}
}

// listed returns the rule numbers a list view shows, and its notice.
func listed(t *testing.T, v slack.ModalViewRequest) (numbers []string, notice string) {
	t.Helper()
	if v.CallbackID != callbackList {
		t.Fatalf("view %q, want the list", v.CallbackID)
	}
	for _, b := range v.Blocks.BlockSet {
		switch b := b.(type) {
		case *slack.SectionBlock:
			if n, ok := strings.CutPrefix(b.BlockID, "rule_"); ok {
				numbers = append(numbers, n)
			}
		case *slack.AlertBlock:
			notice = strings.TrimSpace(notice + " " + b.Text.Text)
		}
	}
	return numbers, notice
}

// seed saves rules straight to the store and returns them as stored.
func (f fixture) seed(t *testing.T, rs ...records.Rule) []records.Rule {
	t.Helper()
	var out []records.Rule
	for _, r := range rs {
		r.Version = ""
		saved, err := f.db.AddRule(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, saved)
	}
	return out
}

func (f fixture) ruleNumbers(t *testing.T) []int {
	t.Helper()
	all, err := f.db.Rules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, r := range all {
		out = append(out, r.Number)
	}
	return out
}

func inChannel(user chat.User, text string, direct bool) slackapp.Command {
	return slackapp.Command{User: user, Channel: devChannel, Direct: direct, Name: "/pullcue", Text: text, Trigger: "T-CMD"}
}

func listAction(user chat.User, actionID, value string) slackapp.Action {
	return slackapp.Action{User: user, ViewID: "VLIST", PrivateMetadata: metadata{Channel: "C1"}.encode(),
		ActionID: actionID, Value: value, Trigger: "T-ACT"}
}

// editAction chooses Edit in the menu of rule number n.
func editAction(user chat.User, n string) slackapp.Action {
	return listAction(user, actionRule, menuEdit+":"+n)
}

// deleteAction chooses Delete in the menu of a rule as the list showed it.
func deleteAction(user chat.User, r records.Rule) slackapp.Action {
	return listAction(user, actionRule, menuDelete+":"+strconv.Itoa(r.Number)+":"+string(r.Version))
}

// deleteSubmission confirms the delete of a rule as the delete view showed
// it, pushed onto the list.
func deleteSubmission(user chat.User, r records.Rule) slackapp.Submission {
	return slackapp.Submission{User: user, ViewID: "VDEL", CallbackID: callbackDelete,
		PrivateMetadata: metadata{Channel: "C1", List: "VLIST", Rule: r.Number, Version: r.Version}.encode(), Trigger: "T-SUB"}
}

func TestListCommand(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.seed(t, sampleRules()[0], records.Rule{Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}}, Channel: otherChan}, sampleRules()[1])

	// Unlinked users can list.
	if msg := f.command(inChannel(bob, "list", false)); len(msg.Lines) != 0 {
		t.Errorf("replied %q, want nothing", msg.PlainText())
	}
	c := f.slack.expect(t, "views.open")[0]
	if c.Trigger != "T-CMD" {
		t.Errorf("trigger %q", c.Trigger)
	}
	if got, _ := listed(t, c.view(t)); !slices.Equal(got, []string{"1", "3"}) {
		t.Errorf("listed %v, want rules 1 and 3, not rule 2 of another channel", got)
	}

	f.slack.failWith("views.open", "expired_trigger_id")
	if got := f.command(inChannel(bob, "list", false)).PlainText(); got != "Something went wrong. Try again in a minute." {
		t.Errorf("a failed open replied %q", got)
	}
	f.slack.expect(t, "views.open")
	if !strings.Contains(f.log.String(), "expired_trigger_id") {
		t.Errorf("the failure was not logged: %s", f.log)
	}
}

func TestRuleCommandsInDirectMessage(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	for text, want := range map[string]string{
		"list": "Run /pullcue list in a channel to see its notifications.",
		"add":  "Run /pullcue add in the channel where you want the notifications.",
	} {
		if got := f.command(inChannel(alice, text, true)).PlainText(); got != want {
			t.Errorf("%s: %q, want %q", text, got, want)
		}
	}
	f.slack.expect(t)
}

func TestAddCommand(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	want := "To add a channel notification, link your GitHub account first: run /pullcue connect. " +
		"PullCue needs it to check that you can read the notification's repositories."
	if got := f.command(inChannel(alice, "add", false)).PlainText(); got != want {
		t.Errorf("unlinked: %q, want %q", got, want)
	}
	f.slack.expect(t)

	f.link(t, alice, 101, "octocat")
	if msg := f.command(inChannel(alice, " ADD ", false)); len(msg.Lines) != 0 {
		t.Errorf("replied %q, want nothing", msg.PlainText())
	}
	v := f.loaded(t, "views.open", "T-CMD")
	if v.CallbackID != callbackForm || v.Title.Text != "Add a notification" {
		t.Errorf("showed %q %q", v.CallbackID, v.Title.Text)
	}
	if m, _ := readMetadata(v.PrivateMetadata); m != (metadata{Channel: "C1"}) {
		t.Errorf("metadata %+v", m)
	}
}

// TestAddWithoutOrganizations covers a form that has no organisation to list:
// PullCue is installed nowhere, or GitHub fails.
func TestAddWithoutOrganizations(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	both := func(want slack.ModalViewRequest) {
		t.Helper()
		if got := f.command(inChannel(alice, "add", false)); len(got.Lines) != 0 {
			t.Errorf("replied %q", got.PlainText())
		}
		if v := f.loaded(t, "views.open", "T-CMD"); mustJSON(t, v) != mustJSON(t, want) {
			t.Errorf("the command showed %s", mustJSON(t, v))
		}
		f.ui.Action(ctx, listAction(alice, actionAdd, ""))
		if v := f.loaded(t, "views.push", "T-ACT"); mustJSON(t, v) != mustJSON(t, want) {
			t.Errorf("the button showed %s", mustJSON(t, v))
		}
	}
	f.github.insts = nil
	both(NoOrgsView())
	f.github.instsErr = errors.New("GitHub GET /app/installations: 502 Bad Gateway")
	both(ResultView("Form not loaded", "Close",
		errorAlert("", "PullCue could not reach GitHub to list your organisations. Close this and try again in a minute.")...))
	if n := strings.Count(f.log.String(), "could not list the organisations PullCue is installed on"); n != 2 {
		t.Errorf("logged %d failures: %s", n, f.log)
	}
}

// TestAddToFullChannel covers a channel with as many rules as it can have: no
// form opens, and the list says why in place of its button.
func TestAddToFullChannel(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	add := func(n int) {
		for range n {
			f.seed(t, sampleRules()[2])
		}
	}
	add(rules.Limit - 1)
	f.command(inChannel(alice, "list", false))
	if c := f.slack.expect(t, "views.open")[0]; !strings.Contains(string(c.View), actionAdd) {
		t.Errorf("no button with a rule to spare: %s", c.View)
	}
	for _, tt := range []struct {
		more int
		want string
	}{
		{1, "This channel has 5 notifications set up, the most PullCue allows. Delete one to add another."},
		{2, "This channel has 7 notifications set up, and PullCue allows 5. Delete 3 to add another."},
	} {
		add(tt.more)
		if got := f.command(inChannel(alice, "add", false)).PlainText(); got != tt.want {
			t.Errorf("add replied %q, want %q", got, tt.want)
		}
		f.slack.expect(t)
		f.command(inChannel(alice, "list", false))
		opened := f.slack.expect(t, "views.open")[0].view(t)
		// A list from before still has the button. Pressing it redraws the list.
		f.ui.Action(ctx, listAction(alice, actionAdd, ""))
		c := f.slack.expect(t, "views.update")[0]
		if c.ViewID != "VLIST" {
			t.Errorf("updated %q", c.ViewID)
		}
		for _, v := range []slack.ModalViewRequest{opened, c.view(t)} {
			if got := sections(v); got[len(got)-1] != tt.want || strings.Contains(mustJSON(t, v), actionAdd) {
				t.Errorf("the list ends with %q, want %q and no button", got[len(got)-1], tt.want)
			}
		}
	}
	// A rule can still be changed.
	f.ui.Action(ctx, editAction(alice, "1"))
	if v := f.loaded(t, "views.push", "T-ACT"); v.CallbackID != callbackForm {
		t.Errorf("Edit showed %q", v.CallbackID)
	}
}

// Someone who closes the form while it loads is told nothing, and it is no error.
func TestCloseWhileLoading(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.slack.failWith("views.update", "not_found")
	f.command(inChannel(alice, "add", false))
	f.slack.expect(t, "views.open", "views.update")
	if log := f.log.String(); strings.Contains(log, "ERROR") || strings.Contains(log, "WARN") {
		t.Errorf("log %s", log)
	}
	if calls := f.sender.Calls(); len(calls) != 0 {
		t.Errorf("sent %+v", calls)
	}
}

// GitHub takes 5 seconds to list the organisations, or never does. The loading
// view opens at once, and the command is answered then.
func TestLoadWithSlowGitHub(t *testing.T) {
	for _, tt := range []struct {
		wait, took time.Duration
		callback   string
	}{
		{5 * time.Second, 5 * time.Second, callbackForm},
		{-1, rules.CheckLimit, callbackResult},
	} {
		timed(t, tt.wait, func(t *testing.T, f fixture, m *memViews) {
			answered := time.Duration(-1)
			f.ui.Command(ctx, inChannel(alice, "add", false), func(chat.Message) { answered = time.Since(m.start) })
			f.ui.Action(ctx, listAction(alice, actionAdd, ""))
			if answered != 0 {
				t.Errorf("the command was answered after %v", answered)
			}
			if len(m.opened) != 2 || m.opened[0].at != 0 || m.opened[1].at != tt.took {
				t.Errorf("opened %+v", m.opened)
			}
			if len(m.updates) != 2 {
				t.Fatalf("updates %+v", m.updates)
			}
			for i, u := range m.updates {
				if u.at != time.Duration(i+1)*tt.took || u.id != "VMEM" || u.view.CallbackID != tt.callback {
					t.Errorf("update %d after %v: %s", i, u.at, mustJSON(t, u.view))
				}
			}
		})
	}
}

// The store takes a second to read a channel's rules, or never answers, and Slack
// does not open the view. The command is still answered within 3 seconds.
func TestOpenIsGivenUp(t *testing.T) {
	for _, wait := range []time.Duration{0, time.Second, -1} {
		st := &slowList{Store: store.NewMemory()}
		f := newFixture(t, st)
		f.link(t, alice, 101, "octocat")
		st.wait = wait
		synctest.Test(t, func(t *testing.T) {
			m := &memViews{start: time.Now(), stuck: true}
			f.ui.views = m
			for word, want := range map[string]string{"add": failed().PlainText(), "list": failed().PlainText(), "": helpMessage} {
				start := time.Now()
				got := f.command(inChannel(alice, word, false)).PlainText()
				if took := time.Since(start); took != openLimit || got != want {
					t.Errorf("%q with a store that takes %v: after %v replied %q", word, wait, took, got)
				}
			}
			start := time.Now()
			f.ui.Action(ctx, listAction(alice, actionAdd, ""))
			if took := time.Since(start); took != openLimit {
				t.Errorf("the button gave up after %v", took)
			}
			if len(m.updates) != 0 {
				t.Errorf("updates %+v", m.updates)
			}
		})
	}
}

// Slack tells of each choice in the form's rows, and PullCue waits for the form to
// be submitted.
func TestChoicesInFormAreIgnored(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	for _, field := range rules.Fields[1:] {
		a := listAction(alice, string(field), "thread")
		a.ViewID = "VFORM"
		f.ui.Action(ctx, a)
	}
	f.slack.expect(t)
	if calls := f.sender.Calls(); len(calls) != 0 {
		t.Errorf("sent %+v", calls)
	}
}

func TestOrgSelect(t *testing.T) {
	options := func(in *slack.InputBlock) (values []string, initial string) {
		e := in.Element.(*slack.SelectBlockElement)
		for _, o := range e.Options {
			values = append(values, o.Value)
		}
		if e.InitialOption != nil {
			initial = e.InitialOption.Value
		}
		return values, initial
	}
	tests := []struct {
		name    string
		chosen  string
		orgs    []string
		values  []string
		initial string
	}{
		{"none chosen", "", []string{"acme", "solo"}, []string{"acme", "solo"}, ""},
		{"the only one", "", []string{"acme"}, []string{"acme"}, "acme"},
		{"chosen, in another case", "ACME", []string{"acme", "solo"}, []string{"acme", "solo"}, "acme"},
		{"chosen and no longer installed", "gone", []string{"acme"}, []string{"gone", "acme"}, "gone"},
	}
	for _, tt := range tests {
		values, initial := options(orgSelect(tt.chosen, tt.orgs))
		if !slices.Equal(values, tt.values) || initial != tt.initial {
			t.Errorf("%s: options %v with %q, want %v with %q", tt.name, values, initial, tt.values, tt.initial)
		}
	}

	var many []string
	for i := range 150 {
		many = append(many, fmt.Sprintf("org%03d", i))
	}
	in := orgSelect("", many)
	values, initial := options(in)
	if len(values) != maxOrgs || values[0] != "org000" || values[maxOrgs-1] != "org099" || initial != "" {
		t.Errorf("%d options from %s, initial %q", len(values), values[0], initial)
	}
	// A rule's organisation past the first 100 is still shown, first.
	values, initial = options(orgSelect("ORG140", many))
	if len(values) != maxOrgs || values[0] != "org140" || values[1] != "org000" || initial != "org140" {
		t.Errorf("chosen past 100: %d options from %s, initial %q", len(values), values[0], initial)
	}
	values, _ = options(orgSelect("org050", many))
	if values[0] != "org000" || values[50] != "org050" {
		t.Error("a chosen one within the first 100 was moved")
	}
	if want := "PullCue is installed on 150 organisations and accounts, and only the first 100 can be listed here."; in.Hint.Text != want {
		t.Errorf("hint %q", in.Hint.Text)
	}
}

func TestRuleCommandStoreFailure(t *testing.T) {
	f := newFixture(t, failingStore{store.NewMemory()})
	for _, text := range []string{"list", "add"} {
		if got := f.command(inChannel(alice, text, false)).PlainText(); got != "Something went wrong. Try again in a minute." {
			t.Errorf("%s: %q", text, got)
		}
	}
	f.slack.expect(t)
}

func TestAddAndEditButtons(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	stored := f.seed(t, sampleRules()[1], records.Rule{Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}}, Channel: devChannel})

	t.Run("unlinked", func(t *testing.T) {
		for _, a := range []slackapp.Action{listAction(bob, actionAdd, ""), editAction(bob, "1"), deleteAction(bob, stored[0])} {
			f.ui.Action(ctx, a)
			c := f.slack.expect(t, "views.push")[0]
			if v := c.view(t); c.Trigger != "T-ACT" || v.CallbackID != callbackConnect {
				t.Errorf("%s %s pushed %q with %q, want the view that says to link", a.ActionID, a.Value, v.CallbackID, c.Trigger)
			} else if !strings.Contains(mustJSON(t, v), "Run /pullcue connect, then open the list again.") {
				t.Errorf("the view does not name the command: %s", c.View)
			}
		}
	})

	f.link(t, alice, 101, "octocat")
	t.Run("add", func(t *testing.T) {
		f.ui.Action(ctx, listAction(alice, actionAdd, ""))
		v := f.loaded(t, "views.push", "T-ACT")
		if v.CallbackID != callbackForm || v.Title.Text != "Add a notification" {
			t.Errorf("pushed %q %q", v.CallbackID, v.Title.Text)
		}
		if m, _ := readMetadata(v.PrivateMetadata); m != (metadata{Channel: "C1", List: "VLIST"}) {
			t.Errorf("metadata %+v", m)
		}
	})
	t.Run("edit", func(t *testing.T) {
		f.ui.Action(ctx, editAction(alice, "1"))
		v := f.loaded(t, "views.push", "T-ACT")
		if v.Title.Text != "Edit notification" {
			t.Errorf("title %q", v.Title.Text)
		}
		want := metadata{Channel: "C1", List: "VLIST", Rule: 1, Version: stored[0].Version}
		if m, _ := readMetadata(v.PrivateMetadata); m != want {
			t.Errorf("metadata %+v, want %+v", m, want)
		}
		if !strings.Contains(mustJSON(t, v), `"initial_value":"frontend, needs review"`) {
			t.Error("the form is not filled from the rule")
		}
	})
	t.Run("edit a rule that is gone", func(t *testing.T) {
		// Rule 2 has been deleted since the list was drawn, and rule 9 never
		// existed.
		if err := f.db.DeleteRule(ctx, 2); err != nil {
			t.Fatal(err)
		}
		for _, a := range []slackapp.Action{editAction(alice, "2"), editAction(alice, "9"), deleteAction(alice, stored[1])} {
			f.ui.Action(ctx, a)
			c := f.slack.expect(t, "views.update")[0]
			got, notice := listed(t, c.view(t))
			if c.ViewID != "VLIST" || !slices.Equal(got, []string{"1"}) || notice != "That notification has been deleted since you opened the list." {
				t.Errorf("updated %q to list %v with %q", c.ViewID, got, notice)
			}
		}
	})
	t.Run("a bad menu", func(t *testing.T) {
		for _, value := range []string{"edit:one", "edit:0", "rename:1", "1", ""} {
			f.ui.Action(ctx, listAction(alice, actionRule, value))
		}
		a := listAction(alice, actionAdd, "")
		a.PrivateMetadata = "{}"
		f.ui.Action(ctx, a)
		f.slack.expect(t)
	})
	t.Run("push fails", func(t *testing.T) {
		f.slack.failWith("views.push", "expired_trigger_id")
		f.ui.Action(ctx, listAction(alice, actionAdd, ""))
		f.slack.expect(t, "views.push")
		if !strings.Contains(f.log.String(), "expired_trigger_id") {
			t.Errorf("not logged: %s", f.log)
		}
	})
}

func TestDeleteMenu(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	seeded := f.seed(t,
		records.Rule{Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}}, Channel: devChannel},
		records.Rule{Repositories: []records.RuleRepository{{ID: 102, Name: "acme/secret"}}, Channel: devChannel},
	)
	// confirm submits the delete view, and expects it to say that it is deleting,
	// then the list beneath to be redrawn with these rules, and then why the rule
	// was not deleted, or that it was if why is empty.
	confirm := func(name string, r records.Rule, rules []string, why string) {
		t.Helper()
		f.waits(t, deleteSubmission(alice, r))
		calls := f.slack.expect(t, "views.update", "views.update")
		got, notice := listed(t, calls[0].view(t))
		if calls[0].ViewID != "VLIST" || !slices.Equal(got, rules) || notice != "" {
			t.Errorf("%s: updated %q to list %v with %q", name, calls[0].ViewID, got, notice)
		}
		want := []string{"Notification deleted", "PullCue does not use it for new pull requests any more."}
		if why != "" {
			want = []string{"Notification not deleted", red + why}
		}
		if v := calls[1].view(t); calls[1].ViewID != "VDEL" || v.CallbackID != callbackResult ||
			(why == "") != closesAll(v) || (why != "") != backs(v) || !slices.Equal(titled(v), want) {
			t.Errorf("%s: updated %q to %s, want %q", name, calls[1].ViewID, calls[1].View, want)
		}
		if dms := f.sender.Calls(); len(dms) != 0 {
			t.Errorf("%s: sent %+v", name, dms)
		}
	}

	f.link(t, alice, 101, "octocat")
	t.Run("the menu asks to confirm", func(t *testing.T) {
		f.ui.Action(ctx, deleteAction(alice, seeded[0]))
		c := f.slack.expect(t, "views.push")[0]
		v := c.view(t)
		want := metadata{Channel: "C1", List: "VLIST", Rule: seeded[0].Number, Version: seeded[0].Version}
		if m, _ := readMetadata(v.PrivateMetadata); c.Trigger != "T-ACT" || v.CallbackID != callbackDelete || m != want {
			t.Errorf("pushed %q with %q and metadata %+v", v.CallbackID, c.Trigger, m)
		}
		if !strings.Contains(mustJSON(t, v), `github.com/acme/api|acme/api`) {
			t.Errorf("the view does not show the rule: %s", c.View)
		}
		if got := f.ruleNumbers(t); !slices.Equal(got, []int{1, 2}) {
			t.Errorf("rules left %v before the confirm", got)
		}
	})

	t.Run("refused", func(t *testing.T) {
		confirm("refused", seeded[1], []string{"1", "2"},
			"You cannot delete this notification, because PullCue cannot find acme/secret, which it names, or you cannot read it on GitHub.")
	})

	// A rule changed since the list was drawn is not deleted: the menu
	// redraws the list instead of asking, and a delete view already open
	// does not delete it.
	t.Run("changed", func(t *testing.T) {
		changed := seeded[0]
		changed.ExcludeLabels = []string{"wip"}
		if _, err := f.db.PutRule(ctx, changed); err != nil {
			t.Fatal(err)
		}
		f.ui.Action(ctx, deleteAction(alice, seeded[0]))
		got, notice := listed(t, f.slack.expect(t, "views.update")[0].view(t))
		if !slices.Equal(got, []string{"1", "2"}) || notice != msgChangedSinceList {
			t.Errorf("menu: list %v with %q", got, notice)
		}
		confirm("confirmed", seeded[0], []string{"1", "2"}, "The notification was changed after you opened the list.")
	})

	current, _, _ := f.db.Rule(ctx, 1)
	t.Run("deleted", func(t *testing.T) {
		confirm("deleted", current, []string{"2"}, "")
		if got := f.ruleNumbers(t); !slices.Equal(got, []int{2}) {
			t.Errorf("rules left %v", got)
		}
	})

	// A rule already deleted redraws the list. A rule added since takes a
	// new number, so the old view does not delete it either.
	t.Run("deleted again", func(t *testing.T) {
		added := f.seed(t, records.Rule{Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}}, Channel: devChannel})[0]
		if added.Number == current.Number {
			t.Fatalf("the new rule took the deleted rule's number %d", added.Number)
		}
		confirm("deleted again", current, []string{"2", "3"}, "")
		if got := f.ruleNumbers(t); !slices.Equal(got, []int{2, 3}) {
			t.Errorf("rules left %v, want 2 and 3", got)
		}
	})

	// The link removed while the view was open: the refusal says to link.
	t.Run("unlinked since", func(t *testing.T) {
		if err := f.db.DeleteLink(ctx, alice, 101); err != nil {
			t.Fatal(err)
		}
		r, _, _ := f.db.Rule(ctx, 2)
		confirm("unlinked", r, []string{"2", "3"}, "Link your GitHub account first: run /pullcue connect, then try again. "+
			"PullCue needs it to check that you can read the notification's repositories.")
	})

	// The views cannot be drawn: the delete is done, and the user is told nothing
	// more. TestDrawInAClosedView covers a user who closed them.
	t.Run("deleted and not drawn", func(t *testing.T) {
		f.link(t, alice, 101, "octocat")
		f.slack.failWith("views.update", "internal_error")
		r, _, _ := f.db.Rule(ctx, 3)
		f.submit(deleteSubmission(alice, r))
		f.slack.expect(t, "views.update", "views.update")
		if got := f.ruleNumbers(t); !slices.Equal(got, []int{2}) {
			t.Errorf("rules left %v", got)
		}
		if dms := f.sender.Calls(); len(dms) != 0 {
			t.Errorf("sent %+v", dms)
		}
	})
	t.Run("refused and not drawn", func(t *testing.T) {
		f.submit(deleteSubmission(alice, seeded[1]))
		f.slack.expect(t, "views.update", "views.update")
		f.expectDM(t, alice, "Your channel notification for #C1 was not deleted.\n"+
			"You cannot delete this notification, because PullCue cannot find acme/secret, which it names, or you cannot read it on GitHub.\n"+
			"Run /pullcue list in the channel to see its notifications.")
	})

	t.Run("bad metadata", func(t *testing.T) {
		s := deleteSubmission(alice, records.Rule{Number: 2})
		for _, m := range []string{"garbage", metadata{Channel: "C1", List: "VLIST"}.encode()} {
			s.PrivateMetadata = m
			reply := f.submit(s)
			if reply.View == nil || reply.Errors != nil || reply.View.CallbackID != callbackResult ||
				!slices.Equal(sections(*reply.View), []string{"Something went wrong, and the notification was not deleted. Close this and try again."}) {
				t.Errorf("%s: answered %+v", m, reply)
			}
		}
		f.slack.expect(t)
		if got := f.ruleNumbers(t); !slices.Equal(got, []int{2}) {
			t.Errorf("rules left %v", got)
		}
	})
}

// TestRulesWherePullCueIsNotIn covers a channel PullCue is not in: list and
// add reply how to invite it and open nothing. A list opened before PullCue
// was removed still pushes the form and deletes; saving is refused.
func TestRulesWherePullCueIsNotIn(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	seeded := f.seed(t,
		records.Rule{Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}}, Channel: devChannel},
		records.Rule{Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}}, Channel: devChannel},
	)
	f.link(t, alice, 101, "octocat")
	f.dir.NoPost = map[chat.Channel]bool{devChannel: true}

	for _, action := range []string{"list", "add"} {
		t.Run(action, func(t *testing.T) {
			want := "PullCue is not in this channel, so it cannot post here. " +
				"Run /invite @PullCue to invite it, then run /pullcue " + action + " again."
			if got := f.command(inChannel(alice, action, false)).PlainText(); got != want {
				t.Errorf("replied %q, want %q", got, want)
			}
			f.slack.expect(t)
		})
	}
	t.Run("a list already open", func(t *testing.T) {
		for _, a := range []slackapp.Action{listAction(alice, actionAdd, ""), editAction(alice, "1")} {
			f.ui.Action(ctx, a)
			if v := f.slack.expect(t, "views.push", "views.update")[1].view(t); v.CallbackID != callbackForm {
				t.Errorf("%s pushed %q, want the form", a.ActionID, v.CallbackID)
			}
		}
		f.submit(formSubmission(alice, metadata{Channel: devChannel.ID, List: "VLIST"}, goodValues()))
		if got := sections(f.slack.expect(t, "views.update")[0].view(t)); got[0] != "This notification was not saved." ||
			!strings.HasPrefix(got[1], "PullCue is not in this channel") {
			t.Errorf("the save showed %q", got)
		}
		f.ui.Action(ctx, deleteAction(alice, seeded[0]))
		if v := f.slack.expect(t, "views.push")[0].view(t); v.CallbackID != callbackDelete {
			t.Errorf("Delete pushed %q, want the delete view", v.CallbackID)
		}
		f.submit(deleteSubmission(alice, seeded[0]))
		v := f.slack.expect(t, "views.update", "views.update")[0].view(t)
		if got, notice := listed(t, v); !slices.Equal(got, []string{"2"}) || notice != "" {
			t.Errorf("after the delete: listed %v with %q", got, notice)
		}
		if got := f.ruleNumbers(t); !slices.Equal(got, []int{2}) {
			t.Errorf("rules left %v", got)
		}
	})
}

// TestRulesWhenTheChannelCannotBeChecked covers a platform that cannot say
// whether PullCue is in the channel, as when the app lacks a scope: the list
// and the form open, a rule is saved, and each failure is logged.
func TestRulesWhenTheChannelCannotBeChecked(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.dir.CanPostErr = errors.New("slack conversations.info: missing_scope: the Slack App needs the bot scopes channels:read and groups:read")

	f.command(inChannel(alice, "list", false))
	if v := f.slack.expect(t, "views.open")[0].view(t); v.CallbackID != callbackList {
		t.Errorf("list opened %q, want the list", v.CallbackID)
	}
	f.command(inChannel(alice, "add", false))
	if v := f.loaded(t, "views.open", "T-CMD"); v.CallbackID != callbackForm {
		t.Errorf("add opened %q, want the form", v.CallbackID)
	}
	f.submit(formSubmission(alice, metadata{Channel: "C1"}, goodValues()))
	if got := f.ruleNumbers(t); len(got) != 1 {
		t.Errorf("rules %v, want the one saved", got)
	}
	if log := f.log.String(); strings.Count(log, "could not check that PullCue is in a channel") != 3 ||
		!strings.Contains(log, "channels:read and groups:read") {
		t.Errorf("log %s", log)
	}
}

// closesAll says that the view has a green button that closes everything.
func closesAll(v slack.ModalViewRequest) bool {
	return v.Submit != nil && v.Submit.Text == "Close"
}

// backs says that the view's only button goes back to the list.
func backs(v slack.ModalViewRequest) bool {
	return v.Submit == nil && v.Close != nil && v.Close.Text == "Back to the list"
}

// The green Close button of the list, and of what follows a save or a delete, closes
// every view.
func TestCloseButtons(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	for _, v := range []slack.ModalViewRequest{
		ListView(RuleList{GitHubWeb: web, Channel: devChannel, Rules: sampleRules()}),
		DoneView("Notification saved"),
	} {
		if !closesAll(v) {
			t.Errorf("%s has the buttons %+v and %+v", v.Title.Text, v.Submit, v.Close)
		}
		r := f.submit(slackapp.Submission{User: alice, ViewID: "V", CallbackID: v.CallbackID, PrivateMetadata: v.PrivateMetadata})
		if !r.CloseAll || r.View != nil || r.Errors != nil {
			t.Errorf("%s is answered %+v", v.Title.Text, r)
		}
	}
	f.slack.expect(t)
}

// formSubmission is a submitted form with the given metadata.
func formSubmission(user chat.User, m metadata, values map[string]string) slackapp.Submission {
	// The ping is read from what the multi-selects have selected.
	values, selected := maps.Clone(values), map[string][]string{}
	for _, f := range []string{"ping", "ping_group"} {
		if id, shown := values[f]; shown {
			selected[f] = strings.Fields(id)
			delete(values, f)
		}
	}
	return slackapp.Submission{User: user, ViewID: "VFORM", CallbackID: callbackForm,
		PrivateMetadata: m.encode(), Values: values, Selected: selected, Trigger: "T-SUB",
		Options: map[string][]string{"org": {"acme", "solo"}, "card_style": {"small"}}}
}

// waits submits a form, and checks that it is answered once, with a waiting view
// that says what PullCue is doing.
func (f fixture) waits(t *testing.T, s slackapp.Submission) {
	t.Helper()
	says := map[string][2]string{
		callbackForm:         {"Saving notification…", "PullCue is checking the repositories with GitHub."},
		callbackDelete:       {"Deleting notification…", "PullCue is checking with GitHub that you can delete this notification."},
		callbackSubscription: {"Saving subscription…", "PullCue is checking the repository with GitHub."},
	}[s.CallbackID]
	title, doing := says[0], says[1]
	var got []slackapp.SubmissionReply
	before := len(f.slack.peek())
	f.ui.Submission(ctx, s, func(r slackapp.SubmissionReply) {
		if n := len(f.slack.peek()); n != before {
			t.Errorf("%d calls to Slack before the answer", n-before)
		}
		got = append(got, r)
	})
	if len(got) != 1 || got[0].Errors != nil || got[0].View == nil {
		t.Fatalf("answered %+v, want one waiting view", got)
	}
	v := *got[0].View
	// The result is drawn by the ID of the waiting view, which the form never had.
	calls := f.slack.peek()
	if last := calls[len(calls)-1]; v.ExternalID == "" || last.ExternalID != v.ExternalID || submittedIn(v.ExternalID) != s.ViewID {
		t.Errorf("answered with the view %q, and drew the result in %q", v.ExternalID, last.ExternalID)
	}
	if v.Title.Text != title || v.CallbackID != callbackWaiting || v.Submit != nil || !slices.Equal(sections(v), []string{doing}) {
		t.Errorf("answered with %s", mustJSON(t, v))
	}
	where := "run /pullcue list"
	if s.CallbackID == callbackSubscription {
		where = "look at the Home tab"
	}
	if got := under(v)[""]; got != "This usually takes a few seconds. If nothing changes after a minute, close this and "+
		where+" to see whether your change was made." {
		t.Errorf("the small text is %q", got)
	}
	// Slack drops an answer of 20 KB or more.
	if n := len(mustJSON(t, v)); n > 1000 {
		t.Errorf("the answer is %d bytes", n)
	}
}

// sections are the texts of a view's sections that have one, and of its errors
// that are not under an input.
func sections(v slack.ModalViewRequest) []string {
	var out []string
	afterInput := false
	for _, b := range v.Blocks.BlockSet {
		switch b := b.(type) {
		case *slack.SectionBlock:
			if b.Text != nil {
				out = append(out, b.Text.Text)
			}
		case *slack.AlertBlock:
			if afterInput {
				// The rest of a long error is still under the input.
				continue
			}
			out = append(out, b.Text.Text)
		}
		field, _ := fieldIn(b)
		afterInput = field != rules.FieldNone
	}
	return out
}

// red marks an error in what titled gives.
const red = "red: "

// titled is a view's title, then its sections that have a text and its errors.
func titled(v slack.ModalViewRequest) []string {
	out := []string{v.Title.Text}
	for _, b := range v.Blocks.BlockSet {
		switch b := b.(type) {
		case *slack.SectionBlock:
			if b.Text != nil {
				out = append(out, b.Text.Text)
			}
		case *slack.AlertBlock:
			if b.Level == slack.AlertLevelError {
				out = append(out, red+b.Text.Text)
			}
		}
	}
	return out
}

// under gives the errors of a form, by the block ID of the input or row that each is
// straight after, and a waiting view's small text, under "".
func under(v slack.ModalViewRequest) map[string]string {
	out, last := map[string]string{}, ""
	for _, b := range v.Blocks.BlockSet {
		switch b := b.(type) {
		case *slack.InputBlock:
			last = b.BlockID
		case *slack.SectionBlock:
			if b.Accessory != nil {
				last = b.BlockID
			}
		case *slack.ContextBlock:
			out[last] = b.ContextElements.Elements[0].(*slack.TextBlockObject).Text
		case *slack.AlertBlock:
			if last != "" && b.Level == slack.AlertLevelError {
				out[last] = strings.TrimSpace(out[last] + " " + b.Text.Text)
			}
		}
	}
	return out
}

// expectDM checks that the last thing sent is a direct message to the user, with
// the text.
func (f fixture) expectDM(t *testing.T, user chat.User, want string) {
	t.Helper()
	calls := f.sender.Calls()
	if len(calls) == 0 {
		t.Fatalf("sent nothing, want %q", want)
	}
	if c := calls[len(calls)-1]; c.Op != chattest.OpDM || c.User != user || c.Message.PlainText() != want {
		t.Errorf("sent %s to %v: %q, want %q", c.Op, c.User, c.Message.PlainText(), want)
	}
}

// loaded checks that a view was opened or pushed as a loading view, and that the
// view was then replaced, and returns what replaced it. method is views.open or
// views.push.
func (f fixture) loaded(t *testing.T, method, trigger string) slack.ModalViewRequest {
	t.Helper()
	c := f.slack.expect(t, method, "views.update")
	if v := c[0].view(t); c[0].Trigger != trigger || v.CallbackID != callbackWaiting || v.Title.Text != "Loading form…" || !slices.Equal(sections(v), []string{"PullCue is asking GitHub which organisations it is installed on."}) ||
		under(v)[""] != "This usually takes a few seconds. If nothing changes after a minute, close this and try again." {
		t.Errorf("%s with %q: %s", method, c[0].Trigger, c[0].View)
	}
	if c[1].ViewID != "VNEW" {
		t.Errorf("updated %q, want the view that was opened", c[1].ViewID)
	}
	return c[1].view(t)
}

func goodValues() map[string]string {
	return map[string]string{
		"org": "acme", "repositories": "api", "team": "payments", "require_labels": "frontend", "exclude_labels": "", "card_style": "small",
		"notify_on_approval": "thread", "notify_on_merge": "thread_channel", "notify_on_close": "none",
	}
}

func TestSubmitFromList(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.waits(t, formSubmission(alice, metadata{Channel: "C1", List: "VLIST"}, goodValues()))
	// The list beneath is redrawn, and then the view above it shows the rule.
	c := f.slack.expect(t, "views.update", "views.update")
	if got, _ := listed(t, c[0].view(t)); c[0].ViewID != "VLIST" || !slices.Equal(got, []string{"1"}) {
		t.Errorf("updated %q to list %v", c[0].ViewID, got)
	}
	if v := c[1].view(t); c[1].ViewID != "VFORM" || v.CallbackID != callbackResult ||
		!closesAll(v) || v.Close.Text != "Back to the list" || !slices.Equal(titled(v), []string{"Notification saved",
		"*<https://github.com/acme/api|acme/api>*\nTeam requested: <https://github.com/orgs/acme/teams/payments|payments>\nMust have the label: frontend"}) {
		t.Errorf("updated %q to %s", c[1].ViewID, c[1].View)
	}
	saved, found, _ := f.db.Rule(ctx, 1)
	if !found || saved.Channel != devChannel || saved.Team == nil || saved.Card != records.CardSmall || saved.OnMerge != records.ModeThreadChannel ||
		!slices.Equal(saved.RequireLabels, []string{"frontend"}) {
		t.Errorf("saved %+v", saved)
	}

	// Edit it from the list.
	v := goodValues()
	v["notify_on_close"] = "emoji"
	f.waits(t, formSubmission(alice, metadata{Channel: "C1", List: "VLIST", Rule: 1, Version: saved.Version}, v))
	f.slack.expect(t, "views.update", "views.update")
	changed, _, _ := f.db.Rule(ctx, 1)
	if changed.OnClose != records.ModeEmoji || changed.Version == saved.Version {
		t.Errorf("changed to %+v", changed)
	}

	// The same form again holds the old version. Saving it again cannot help, so
	// the form does not come back.
	f.submit(formSubmission(alice, metadata{Channel: "C1", List: "VLIST", Rule: 1, Version: saved.Version}, v))
	c = f.slack.expect(t, "views.update", "views.update")
	if got, _ := listed(t, c[0].view(t)); c[0].ViewID != "VLIST" || !slices.Equal(got, []string{"1"}) {
		t.Errorf("stale: updated %q to list %v", c[0].ViewID, got)
	}
	want := []string{"Notification not saved", red + "The notification was changed or deleted after you opened it."}
	if v := c[1].view(t); v.CallbackID != callbackResult || !backs(v) || !slices.Equal(titled(v), want) {
		t.Errorf("stale: %s", c[1].View)
	}

	// The views cannot be drawn. The rule is saved, and
	// the note in the channel says so, so they get no direct message.
	f.slack.failWith("views.update", "internal_error")
	f.submit(formSubmission(alice, metadata{Channel: "C1", List: "VLIST"}, goodValues()))
	f.slack.expect(t, "views.update", "views.update")
	if got := f.ruleNumbers(t); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("rules %v", got)
	}
	if calls := f.sender.Calls(); len(calls) != 0 {
		t.Errorf("sent %+v", calls)
	}
	f.submit(formSubmission(alice, metadata{Channel: "C1", List: "VLIST", Rule: 1, Version: saved.Version}, v))
	f.expectDM(t, alice, "Your channel notification for #C1 was not saved.\nThe notification was changed or deleted after you opened it.\nRun /pullcue list in the channel to see its notifications.")
}

func TestSubmitFromCommand(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.seed(t, sampleRules()[2])
	f.waits(t, formSubmission(alice, metadata{Channel: "C1"}, goodValues()))
	c := f.slack.expect(t, "views.update")[0]
	v := c.view(t)
	if got, _ := listed(t, v); c.ViewID != "VFORM" || !slices.Equal(got, []string{"1", "2"}) {
		t.Errorf("updated %q to list %v", c.ViewID, got)
	}
	if m, _ := readMetadata(v.PrivateMetadata); m != (metadata{Channel: "C1"}) {
		t.Errorf("the list's metadata %+v", m)
	}
}

func TestSubmitRefused(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	bad := map[string]string{
		"org": "acme", "repositories": "api, secret", "team": "nobody",
		"require_labels": "wip", "exclude_labels": "WIP",
		"notify_on_approval": "shout", "notify_on_merge": "none", "notify_on_close": "none",
	}
	m := metadata{Channel: "C1", List: "VLIST"}

	// Saving again cannot help someone with no link, so the form does not come
	// back.
	f.waits(t, formSubmission(alice, m, bad))
	c := f.slack.expect(t, "views.update", "views.update")[1]
	want := []string{"Notification not saved", red + "Link your GitHub account first: run /pullcue connect, then try again. " +
		"PullCue needs it to check that you can read the notification's repositories."}
	if v := c.view(t); v.CallbackID != callbackResult || !slices.Equal(titled(v), want) {
		t.Errorf("unlinked: %s", c.View)
	}

	// The form comes back with what was typed, and each message straight under
	// its field.
	f.link(t, alice, 101, "octocat")
	f.waits(t, formSubmission(alice, m, bad))
	c = f.slack.expect(t, "views.update")[0]
	v := c.view(t)
	if got, _ := readMetadata(v.PrivateMetadata); c.ViewID != "VFORM" || v.CallbackID != callbackForm || v.Submit == nil || got != m {
		t.Errorf("updated %q to %s", c.ViewID, c.View)
	}
	if got := sections(v)[0]; got != `This notification was not saved. See the messages under "Repositories", "Skip if labelled" and "✅ Approved".` {
		t.Errorf("the form starts with %q", got)
	}
	msgs := under(v)
	for _, field := range []string{"repositories", "exclude_labels", "notify_on_approval"} {
		if msgs[field] == "" {
			t.Errorf("no message under %s: %v", field, msgs)
		}
	}
	if !strings.Contains(msgs["repositories"], "acme/secret") {
		t.Errorf("repositories: %q", msgs["repositories"])
	}
	for _, typed := range []string{`"initial_value":"api, secret"`, `"initial_value":"nobody"`, `"initial_value":"WIP"`, `"value":"solo"`} {
		if !strings.Contains(string(c.View), typed) {
			t.Errorf("the form lacks %s: %s", typed, c.View)
		}
	}

	// A refusal about the rule as a whole goes above the fields. The messages of
	// the time before are gone.
	f.dir.NoPost = map[chat.Channel]bool{devChannel: true}
	again := goodValues()
	again["repositories"] = "acme api"
	f.submit(formSubmission(alice, m, again))
	v = f.slack.expect(t, "views.update")[0].view(t)
	if got := sections(v); got[0] != `This notification was not saved. See the message under "Repositories".` || !strings.HasPrefix(got[1], "PullCue is not in this channel, so it cannot post here.") {
		t.Errorf("the form starts with %q", got[:2])
	}
	if got := under(v); len(got) != 1 || !strings.Contains(got["repositories"], `"acme api" is not a repository name.`) {
		t.Errorf("messages %v", got)
	}

	// If the view cannot be drawn, a direct message says all of it.
	f.slack.failWith("views.update", "internal_error")
	f.submit(formSubmission(alice, m, again))
	f.slack.expect(t, "views.update")
	f.expectDM(t, alice, "Your channel notification for #C1 was not saved.\n"+sections(v)[1]+"\n"+under(v)["repositories"]+
		"\nRun /pullcue add in the channel to open the form again.")

	if got := f.ruleNumbers(t); len(got) != 0 {
		t.Errorf("rules saved: %v", got)
	}
}

// TestSubmitToFullChannel covers a channel with as many rules as it can have.
func TestSubmitToFullChannel(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	for range rules.Limit {
		f.seed(t, sampleRules()[2])
	}
	why := "This channel has 5 notifications set up, the most PullCue allows. Delete one to add another."
	f.submit(formSubmission(alice, metadata{Channel: "C1", List: "VLIST"}, goodValues()))
	v := f.slack.expect(t, "views.update", "views.update")[1].view(t)
	if v.CallbackID != callbackResult || !slices.Equal(titled(v), []string{"Notification not saved", red + why}) {
		t.Errorf("showed %q", sections(v))
	}
	f.slack.failWith("views.update", "internal_error")
	f.submit(formSubmission(alice, metadata{Channel: "C1"}, goodValues()))
	f.expectDM(t, alice, "Your channel notification for #C1 was not saved.\n"+why+"\nRun /pullcue list in the channel to see its notifications.")
}

// memViews takes modal views in memory, for the tests of time, which a real
// connection would hold up. Each update is recorded with when it was made.
type memViews struct {
	fakeViews
	start   time.Time
	opened  []memUpdate
	updates []memUpdate
	// stuck makes every call wait until it is given up.
	stuck bool
	// unknown is how many times an external ID is not found before it is, or below
	// 0 that it never is. missed is when each of those tries was made.
	unknown int
	missed  []time.Duration
	// external are the external IDs of the updates that named one.
	external []string
}

func (m *memViews) OpenView(ctx context.Context, trigger string, v slack.ModalViewRequest) (string, error) {
	m.opened = append(m.opened, memUpdate{time.Since(m.start), trigger, v})
	if m.stuck {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return "VMEM", nil
}

func (m *memViews) PushView(ctx context.Context, trigger string, v slack.ModalViewRequest) (string, error) {
	return m.OpenView(ctx, trigger, v)
}

type memUpdate struct {
	at   time.Duration
	id   string
	view slack.ModalViewRequest
}

func (m *memViews) UpdateView(ctx context.Context, id string, v slack.ModalViewRequest) error {
	m.updates = append(m.updates, memUpdate{time.Since(m.start), id, v})
	if m.stuck {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (m *memViews) UpdateExternalView(ctx context.Context, id string, v slack.ModalViewRequest) error {
	if m.unknown != 0 {
		m.unknown--
		m.missed = append(m.missed, time.Since(m.start))
		return errViewGone
	}
	m.external = append(m.external, id)
	return m.UpdateView(ctx, submittedIn(id), v)
}

// errViewGone is what slackapp.Client gives for a view that Slack does not know.
var errViewGone = fmt.Errorf("slack views.update: %w", slack.SlackErrorResponse{Err: "not_found"})

// timed runs a test in fake time, with GitHub taking wait for each call, or never
// answering below 0. The user alice is linked.
func timed(t *testing.T, wait time.Duration, test func(t *testing.T, f fixture, m *memViews)) {
	t.Helper()
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.github.wait = wait
	synctest.Test(t, func(t *testing.T) {
		m := &memViews{start: time.Now()}
		f.ui.views = m
		test(t, f, m)
	})
}

// answeredAt submits a form and returns how long after the start it was answered
// and how long it all took.
func (f fixture) answeredAt(s slackapp.Submission) (answered, took time.Duration) {
	start := time.Now()
	f.ui.Submission(ctx, s, func(slackapp.SubmissionReply) { answered = time.Since(start) })
	return answered, time.Since(start)
}

// Each call to GitHub takes 5 seconds. The form is answered at once, and the rule
// is saved and then deleted.
func TestRuleWithSlowGitHub(t *testing.T) {
	timed(t, 5*time.Second, func(t *testing.T, f fixture, m *memViews) {
		answered, took := f.answeredAt(formSubmission(alice, metadata{Channel: "C1", List: "VLIST"}, goodValues()))
		if answered != 0 || took != 20*time.Second {
			t.Errorf("answered after %v and done after %v", answered, took)
		}
		if len(m.updates) != 2 || m.updates[1].id != "VFORM" || titled(m.updates[1].view)[0] != "Notification saved" {
			t.Errorf("updates %+v", m.updates)
		}
		r, found, _ := f.db.Rule(ctx, 1)
		if !found {
			t.Fatal("no rule saved")
		}
		answered, took = f.answeredAt(deleteSubmission(alice, r))
		if answered != 0 || took != 15*time.Second {
			t.Errorf("delete: answered after %v and done after %v", answered, took)
		}
		if got := f.ruleNumbers(t); len(got) != 0 {
			t.Errorf("rules left %v", got)
		}
	})
}

// GitHub never answers. After the check limit the form comes back, or the delete
// says that it was not done.
func TestRuleWhenGitHubNeverAnswers(t *testing.T) {
	timed(t, -1, func(t *testing.T, f fixture, m *memViews) {
		answered, took := f.answeredAt(formSubmission(alice, metadata{Channel: "C1", List: "VLIST"}, goodValues()))
		if answered != 0 || took != rules.CheckLimit {
			t.Errorf("answered after %v and done after %v", answered, took)
		}
		if len(m.updates) != 1 {
			t.Fatalf("updates %+v", m.updates)
		}
		v := m.updates[0].view
		if got := sections(v)[0]; v.CallbackID != callbackForm || len(under(v)) != 0 ||
			got != "GitHub did not answer in time, so the notification could not be checked and was not saved. Save again in a minute." {
			t.Errorf("the form starts with %q, and has %v", got, under(v))
		}
		r := f.seed(t, sampleRules()[2])[0]
		m.stuck = true
		f.submit(formSubmission(alice, metadata{Channel: "C1"}, goodValues()))
		f.expectDM(t, alice, "Your channel notification for #C1 was not saved.\nGitHub did not answer in time.\nRun /pullcue add in the channel to open the form again.")
		f.submit(formSubmission(alice, metadata{Channel: "C1", Rule: r.Number, Version: r.Version}, goodValues()))
		f.expectDM(t, alice, "Your channel notification for #C1 was not saved.\nGitHub did not answer in time.\nRun /pullcue list in the channel and choose Edit to open the form again.")
		m.stuck, m.updates = false, nil
		f.submit(deleteSubmission(alice, r))
		want := []string{"Notification not deleted", red + "GitHub did not answer in time, so PullCue could not check that you can delete the notification. Try again in a minute."}
		if len(m.updates) != 2 || !slices.Equal(titled(m.updates[1].view), want) {
			t.Errorf("delete: updates %+v", m.updates)
		}
	})
}

// Slack does not know the waiting view until it has taken the answer, so the
// result is tried again until it does.
func TestDrawBeforeSlackHasTheAnswer(t *testing.T) {
	timed(t, 0, func(t *testing.T, f fixture, m *memViews) {
		m.unknown = 3
		s := formSubmission(alice, metadata{Channel: "C1"}, goodValues())
		f.submit(s)
		want := []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond}
		if !slices.Equal(m.missed, want) || len(m.updates) != 1 || m.updates[0].at != 700*time.Millisecond || m.updates[0].id != "VFORM" {
			t.Errorf("tried at %v, updates %+v", m.missed, m.updates)
		}
		// The same form, submitted again in the same view, gets another ID.
		f.submit(s)
		if len(m.external) != 2 || m.external[0] == m.external[1] {
			t.Errorf("external IDs %q", m.external)
		}
	})
}

// A view that the user closed looks as one whose answer Slack has not taken yet.
// The drawing is given up in time for the direct message, which only someone whose
// form was not saved gets.
func TestDrawInAClosedView(t *testing.T) {
	timed(t, 0, func(t *testing.T, f fixture, m *memViews) {
		m.unknown = -1
		submit := func(s slackapp.Submission) {
			t.Helper()
			f.log.Reset()
			if _, took := f.answeredAt(s); took != drawCallLimit {
				t.Errorf("drawing took %v", took)
			}
			if log := f.log.String(); !strings.Contains(log, "view_closed=true") {
				t.Errorf("log %s", log)
			}
		}
		submit(formSubmission(alice, metadata{Channel: "C1"}, goodValues()))
		if calls := f.sender.Calls(); len(calls) != 0 {
			t.Errorf("sent %+v", calls)
		}
		bad := goodValues()
		bad["repositories"] = "secret"
		submit(formSubmission(alice, metadata{Channel: "C1"}, bad))
		if calls := f.sender.Calls(); len(calls) != 1 || !strings.HasPrefix(calls[0].Message.PlainText(), "Your channel notification for #C1 was not saved.") {
			t.Errorf("sent %+v", calls)
		}
		// The last try is cut off by the time limit. The view is still logged as
		// closed.
		m.unknown, m.stuck = 2, true
		submit(formSubmission(alice, metadata{Channel: "C1"}, goodValues()))
	})
}

// GitHub never answers and then Slack does not either. The handler gives up on
// the drawing, sends the direct message, and ends within its 30 seconds.
func TestRuleWhenNothingAnswers(t *testing.T) {
	timed(t, -1, func(t *testing.T, f fixture, m *memViews) {
		m.stuck = true
		r := f.seed(t, sampleRules()[2])[0]
		if _, took := f.answeredAt(deleteSubmission(alice, r)); took != rules.CheckLimit+2*drawCallLimit {
			t.Errorf("done after %v", took)
		}
		f.expectDM(t, alice, "Your channel notification for #C1 was not deleted.\n"+
			"GitHub did not answer in time, so PullCue could not check that you can delete the notification. Try again in a minute.\n"+
			"Run /pullcue list in the channel to see its notifications.")
	})
}

// slowList is a store that takes a time to list the rules. Below 0, it never
// answers.
type slowList struct {
	store.Store
	wait time.Duration
}

func (s *slowList) List(ctx context.Context, prefix string) ([]store.Record, error) {
	if prefix == "rules/" {
		if err := pause(ctx, s.wait); err != nil {
			return nil, err
		}
	}
	return s.Store.List(ctx, prefix)
}

// slowStore is a store that takes a time for each read after from. Below 0, it
// never answers.
type slowStore struct {
	store.Store
	wait time.Duration
	from time.Time
}

func (s *slowStore) pause(ctx context.Context) error {
	if time.Now().Before(s.from) {
		return nil
	}
	return pause(ctx, s.wait)
}

func (s *slowStore) Get(ctx context.Context, key string) (store.Record, error) {
	if err := s.pause(ctx); err != nil {
		return store.Record{}, err
	}
	return s.Store.Get(ctx, key)
}

func (s *slowStore) List(ctx context.Context, prefix string) ([]store.Record, error) {
	if err := s.pause(ctx); err != nil {
		return nil, err
	}
	return s.Store.List(ctx, prefix)
}

// pause waits for a time, or below 0 until ctx ends.
func pause(ctx context.Context, wait time.Duration) error {
	if wait == 0 {
		return nil
	}
	var after <-chan time.Time
	if wait > 0 {
		after = time.After(wait)
	}
	select {
	case <-after:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Edit and Delete read the link and the rule before they open a view, and are
// given up with the trigger.
func TestRuleMenuWithSlowStore(t *testing.T) {
	st := &slowStore{Store: store.NewMemory()}
	f := newFixture(t, st)
	f.link(t, alice, 101, "octocat")
	r := f.seed(t, sampleRules()[2])[0]
	// At 1 second a read, the link, which takes two, is read in time and the
	// rule is not.
	for _, wait := range []time.Duration{time.Second, -1} {
		for _, a := range []slackapp.Action{editAction(alice, strconv.Itoa(r.Number)), deleteAction(alice, r)} {
			st.wait = wait
			synctest.Test(t, func(t *testing.T) {
				m := &memViews{start: time.Now()}
				f.ui.views = m
				f.ui.Action(ctx, a)
				if took := time.Since(m.start); took != openLimit || len(m.opened) != 0 {
					t.Errorf("%s with reads of %v: gave up after %v, opened %+v", a.Value, wait, took, m.opened)
				}
			})
		}
	}
}

// inTime sends a direct message only if there is time left to send it.
type inTime struct{ *chattest.Fake }

func (s inTime) DM(ctx context.Context, to chat.User, msg chat.Message) (chat.MessageRef, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return s.Fake.DM(ctx, to, msg)
}

// sampleEdit is a submitted form that changes rule 2, which seed has added, and
// that no list is beneath.
func (f fixture) sampleEdit(t *testing.T) slackapp.Submission {
	t.Helper()
	r, found, err := f.db.Rule(ctx, 2)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	return formSubmission(alice, metadata{Channel: "C1", Rule: 2, Version: r.Version}, goodValues())
}

// The store does not answer when the list beneath is to be redrawn, and then
// Slack does not either. The result is still drawn, or else the direct message
// is still sent, even if the handler's own time has run out.
func TestDrawWithSlowStore(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		st := &slowList{Store: store.NewMemory()}
		f := newFixture(t, st)
		f.link(t, alice, 101, "octocat")
		r := f.seed(t, records.Rule{Repositories: []records.RuleRepository{{ID: 102, Name: "acme/secret"}}, Channel: devChannel}, sampleRules()[2])[0]
		st.wait = -1
		synctest.Test(t, func(t *testing.T) {
			m := &memViews{start: time.Now(), stuck: stuck}
			f.ui.views, f.ui.sender = m, inTime{f.sender}
			ctx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			f.ui.Submission(ctx, deleteSubmission(alice, r), func(slackapp.SubmissionReply) {})
			if took := time.Since(m.start); took > drawLimit {
				t.Errorf("drawing took %v", took)
			}
			if len(m.updates) != 1 || m.updates[0].id != "VDEL" || titled(m.updates[0].view)[0] != "Notification not deleted" {
				t.Errorf("stuck %v: updates %+v", stuck, m.updates)
			}
			if sent := len(f.sender.Calls()); (sent == 1) != stuck {
				t.Errorf("stuck %v: sent %d", stuck, sent)
			}
			if log := f.log.String(); stuck != strings.Contains(log, "direct_message=sent") || !strings.Contains(log, "duration=0s") {
				t.Errorf("stuck %v: log %s", stuck, log)
			}

			// An edit with no list beneath, so that the store is slow only when
			// the list is to replace the form.
			r := f.sampleEdit(t)
			m.updates = nil
			f.log.Reset()
			f.ui.Submission(context.WithoutCancel(ctx), r, func(slackapp.SubmissionReply) {})
			if len(m.updates) != 1 || titled(m.updates[0].view)[0] != "Notification saved" || !strings.Contains(f.log.String(), "duration=0s") {
				t.Errorf("stuck %v: a save drew %+v, log %s", stuck, m.updates, f.log)
			}
		})
	}
}

// A failure that is neither a refusal nor a lack of time brings the form back
// too.
func TestSubmitFails(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	f.github.instErr = errors.New("GitHub GET /repos/acme/api/installation: 502 Bad Gateway")
	f.submit(formSubmission(alice, metadata{Channel: "C1"}, goodValues()))
	v := f.slack.expect(t, "views.update")[0].view(t)
	if got := sections(v)[0]; v.CallbackID != callbackForm || got != "Something went wrong, and the notification was not saved. Save again in a minute." {
		t.Errorf("showed %q", got)
	}
	f.slack.failWith("views.update", "internal_error")
	f.submit(formSubmission(alice, metadata{Channel: "C1"}, goodValues()))
	f.expectDM(t, alice, "Your channel notification for #C1 was not saved.\nSomething went wrong.\nRun /pullcue add in the channel to open the form again.")
	f.sender.Fail(chattest.ErrPermanent)
	f.submit(formSubmission(alice, metadata{Channel: "C1"}, goodValues()))
	if log := f.log.String(); !strings.Contains(log, "502 Bad Gateway") || !strings.Contains(log, "direct_message=sent") ||
		!strings.Contains(log, "direct_message=failed") {
		t.Errorf("log %s", log)
	}
}

func TestSubmitOtherForms(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	r := f.submit(slackapp.Submission{User: alice, CallbackID: "something_else", Values: goodValues()})
	if r.Errors != nil || r.View != nil {
		t.Errorf("answered %+v", r)
	}
	s := formSubmission(alice, metadata{}, goodValues())
	s.PrivateMetadata = "garbage"
	if r := f.submit(s); r.Errors["repositories"] != "Something went wrong. Close the form and open it again." {
		t.Errorf("bad metadata: %v", r.Errors)
	}
	f.slack.expect(t)
	if got := f.ruleNumbers(t); len(got) != 0 {
		t.Errorf("rules saved: %v", got)
	}
}

func TestRuleFlowsLogNoValues(t *testing.T) {
	f := newFixture(t, store.NewMemory())
	f.link(t, alice, 101, "octocat")
	m := metadata{Channel: "C1", List: "VSECRETLIST"}
	v := goodValues()
	v["require_labels"] = "secret-label"
	f.command(inChannel(alice, "list", false))
	f.command(inChannel(alice, "add", false))
	f.ui.Action(ctx, listAction(alice, actionAdd, ""))
	f.submit(formSubmission(alice, m, v))
	v["notify_on_approval"] = "secret-mode"
	f.submit(formSubmission(alice, m, v))
	saved, _, _ := f.db.Rule(ctx, 1)
	f.ui.Action(ctx, deleteAction(alice, saved))
	f.submit(deleteSubmission(alice, saved))
	s := f.log.String()
	for _, secret := range []string{"T-CMD", "T-ACT", "T-SUB", "VSECRETLIST", "secret-label", "secret-mode", `"channel"`} {
		if strings.Contains(s, secret) {
			t.Errorf("the log holds %q: %s", secret, s)
		}
	}
	if !strings.Contains(s, "channel notification rule saved") || !strings.Contains(s, "channel notification rule not saved") || !strings.Contains(s, "channel notification rule deleted") {
		t.Errorf("the log lacks a save, a refusal or a delete: %s", s)
	}
}
