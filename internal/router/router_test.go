// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package router

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

const slack = records.DeliveryName("slack")

var start = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

// bench runs passes over one pull request, a minute apart. Each reads the record
// that the one before saved, from a store, so that what a record holds is what
// its stored form holds.
type bench struct {
	t  *testing.T
	db *records.DB
	// in is what every pass is given beside what GitHub says.
	in Input
	// stuck is whether the queue is not worked, so that no channel is told
	// anything. Otherwise each is, after every pass.
	stuck bool
	// passes counts the passes.
	passes int
	// last is what the last pass decided.
	last Decision
}

// newBench has an author who is linked and has every kind ticked for the
// repository, and no rules.
func newBench(t *testing.T) *bench {
	ticked := records.Boxes{}
	for _, k := range settings.Kinds() {
		ticked[k] = true
	}
	return &bench{t: t, db: records.New(store.NewMemory()), in: Input{
		Ref:      ref,
		Delivery: slack,
		Author: Author{
			Destinations: []Destination{{slack, "U1"}},
			Person:       records.Person{ID: 42, Deliveries: map[records.DeliveryName]records.PersonDelivery{slack: {Defaults: ticked}}},
			Repo:         records.PersonRepo{Person: 42, Repository: 100, State: records.RepoOn},
			RepoFound:    true,
		},
		Happened: start.Add(-time.Second),
		Now:      start,
	}}
}

// rule adds a rule for a channel. team is zero for one that names none.
func (b *bench) rule(channel string, team records.TeamID, change func(*records.Rule)) {
	r := records.Rule{Number: len(b.in.Rules) + 1, Channel: chat.Channel{ID: channel},
		Repositories: []records.RuleRepository{{ID: 100, Name: "acme/api"}}}
	if team != 0 {
		r.Team = &records.RuleTeam{ID: team, Name: "acme/team"}
	}
	if change != nil {
		change(&r)
	}
	b.in.Rules = append(b.in.Rules, r)
}

// record reads the pull request's record, or gives nil.
func (b *bench) record() *records.PullRequest {
	b.t.Helper()
	pr, found, err := b.db.PR(context.Background(), ref)
	if err != nil {
		b.t.Fatal(err)
	}
	if !found {
		return nil
	}
	return &pr
}

// pass runs a pass with what GitHub says, or for a workflow run with nil. It
// saves the record as the pass's caller does, and returns the entries in short.
func (b *bench) pass(gh *githubapp.PullRequest, change func(*Input)) []string {
	b.t.Helper()
	in := b.in
	b.passes++
	in.Old, in.GitHub, in.Life = b.record(), gh, "life"+strconv.Itoa(b.passes)
	if change != nil {
		change(&in)
	}
	b.in.Now = in.Now.Add(time.Minute)
	b.last = Decide(in)
	if got := b.last.Record.Life; got != "life1" {
		b.t.Errorf("the record has the life %q, want that of its first pass", got)
	}
	if !b.last.Save {
		if len(b.last.Record.Owed) > 0 {
			b.t.Errorf("a record that is not saved owes %d entries", len(b.last.Record.Owed))
		}
		return nil
	}
	saved, err := b.db.SavePR(context.Background(), b.last.Record)
	if err != nil {
		b.t.Fatal(err)
	}
	if got := b.record(); !reflect.DeepEqual(got.Owed, b.last.Record.Owed) {
		b.t.Errorf("the store gave back other entries:\n got %+v\nwant %+v", got.Owed, b.last.Record.Owed)
	}
	saved.Owed = nil
	if _, err := b.db.SavePR(context.Background(), saved); err != nil {
		b.t.Fatal(err)
	}
	if !b.stuck {
		b.work(b.last.Record)
	}
	return short(b.last.Record.Owed)
}

// work tells the channels what the record owes, as a worker would.
func (b *bench) work(pr records.PullRequest) {
	for _, e := range pr.Owed {
		if e.Rule == 0 {
			continue
		}
		i := slices.IndexFunc(b.in.Shown, func(s records.Shown) bool { return s.Destination == e.Destination })
		if i < 0 {
			i = len(b.in.Shown)
			b.in.Shown = append(b.in.Shown, records.Shown{PR: pr.Ref, Delivery: e.Delivery, Destination: e.Destination, Life: pr.Life})
		}
		s := &b.in.Shown[i]
		if e.Event != records.EventNeedsReview && !s.HasTold(records.PostKey) {
			continue
		}
		r, _ := ruleNumbered(b.in.Rules, e.Rule)
		s.State = StateFor(pr, r.TeamID())
		if e.Event == records.EventNeedsReview && !s.HasTold(records.PostKey) {
			s.Rule = e.Rule
		}
		if e.Key != "" && !s.HasTold(e.Key) {
			s.Told = append(slices.Clone(s.Told), e.Key)
		}
	}
}

// short gives each entry as its destination, its event and what names its
// occurrence.
func short(es []records.Entry) []string {
	var out []string
	for _, e := range es {
		s := e.Destination + " " + string(e.Event)
		for _, part := range []string{e.Key, e.Reviewer, e.Head} {
			if part != "" {
				s += " " + part
			}
		}
		out = append(out, s)
	}
	return out
}

// step is one pass of a sequence.
type step struct {
	name string
	gh   githubapp.PullRequest
	want []string
	// change changes what the pass is given.
	change func(*Input)
}

func (b *bench) steps(steps []step) {
	b.t.Helper()
	for _, s := range steps {
		if got := b.pass(&s.gh, s.change); !slices.Equal(got, s.want) {
			b.t.Errorf("%s: queued %q, want %q", s.name, got, s.want)
		}
	}
}

func refused(reviews ...githubapp.Review) githubapp.PullRequest {
	pr := waiting(reviews...)
	pr.ReviewDecision = githubapp.ReviewChangesRequested
	return pr
}

func mergedPR(pr githubapp.PullRequest) githubapp.PullRequest {
	pr.State, pr.MergeSHA, pr.MergedAt, pr.ClosedAt = githubapp.PRMerged, "mmm", closedAt, closedAt
	return pr
}

func labelled(pr githubapp.PullRequest, labels ...string) githubapp.PullRequest {
	pr.Labels = labels
	return pr
}

func requested(pr githubapp.PullRequest, teams ...githubapp.Team) githubapp.PullRequest {
	pr.RequestedTeams, pr.ReviewRequests = teams, len(teams)
	return pr
}

// checked is a pull request read with its checks. Each is a name, with ! before
// it if it is not required, and = and a result after it if that is not FAILURE.
func checked(pr githubapp.PullRequest, checks ...string) githubapp.PullRequest {
	pr.Checks = []githubapp.Check{}
	for _, c := range checks {
		name, result, found := strings.Cut(c, "=")
		if !found {
			result = "FAILURE"
		}
		bare := strings.TrimPrefix(name, "!")
		pr.Checks = append(pr.Checks, githubapp.Check{Name: bare, Result: result, Required: bare == name, URL: "https://ci/" + bare})
	}
	return pr
}

func TestTheFirstSightOfAPullRequest(t *testing.T) {
	b := newBench(t)
	b.rule("C1", 9, nil)
	b.rule("C2", 0, nil)
	b.in.Now = start.Add(1500 * time.Microsecond)
	gh := requested(waiting(), testers)
	gh.Description, gh.AuthorURL, gh.AuthorAvatar = "Limits each client.", "https://github.com/octocat", "https://avatars/42"
	gh.ReadyAt, gh.UpdatedAt = start.Add(-time.Minute), start.Add(-time.Second)
	b.pass(&gh, nil)

	saved := start.Add(time.Millisecond)
	entry := func(channel string, rule int) records.Entry {
		return records.Entry{
			QueuePlace: records.QueuePlace{Delivery: slack, Destination: channel, Saved: saved, PR: ref},
			Event:      records.EventNeedsReview, Key: "post", Life: "life1", Rule: rule,
			Queued: saved, Happened: start.Add(-time.Second),
		}
	}
	want := *recorded(nil)
	want.ReviewRequests, want.Teams, want.ApprovingReviews = 1, []records.TeamID{9}, []string{}
	want.Life, want.Saved, want.Checks = "life1", saved, records.HeadChecks{Head: "aaa", Failed: []records.FailedCheck{}}
	want.Description, want.AuthorURL, want.AuthorAvatar = gh.Description, gh.AuthorURL, gh.AuthorAvatar
	want.ReadyAt, want.UpdatedAt = gh.ReadyAt, gh.UpdatedAt
	want.Channels = []records.PRChannel{
		{Delivery: slack, Channel: "C1", Rule: 1, Matched: true, Queued: saved},
		{Delivery: slack, Channel: "C2", Rule: 2, Matched: true, Queued: saved},
	}
	want.Owed = []records.Entry{entry("C1", 1), entry("C2", 2)}
	if !reflect.DeepEqual(b.last.Record, want) {
		t.Errorf("record\n got %+v\nwant %+v", b.last.Record, want)
	}
	if d := b.last; !d.Save || d.Head != "aaa" || d.Merge != "" || d.Wait != nil {
		t.Errorf("decision %+v, want a save and a head pointer", d)
	}
}

func TestARepeatedWebhookChangesNothing(t *testing.T) {
	b := newBench(t)
	b.rule("C1", 0, nil)
	for _, gh := range []githubapp.PullRequest{
		waiting(),
		complete(approval("alice", "R1", testers)),
		refused(requestChanges("bob"), approval("alice", "R1", testers)),
		checked(waiting(), "lint", "!docs"),
		mergedPR(complete(approval("alice", "R1", testers))),
	} {
		b.pass(&gh, nil)
		before := b.record()
		// It is saved all the same. A pass that read GitHub before this one, and has
		// not saved yet, then loses its save.
		if got := b.pass(&gh, nil); len(got) != 0 || !b.last.Save {
			t.Errorf("the same again: queued %q, save %v", got, b.last.Save)
		}
		after := b.record()
		if !after.Saved.After(before.Saved) {
			t.Errorf("saved at %v, and the same again at %v", before.Saved, after.Saved)
		}
		if after.Saved = before.Saved; !after.Same(*before) {
			t.Errorf("the same again changed the record:\n got %+v\nwant %+v", after, before)
		}
	}
	// So is a round's pass, which reads the checks as well.
	gh := checked(waiting(), "lint")
	round := func(in *Input) { in.FromRound = true }
	b = newBench(t)
	b.pass(&gh, round)
	if got := b.pass(&gh, round); len(got) != 0 || !b.last.Save {
		t.Errorf("the same in the next round: queued %q, save %v", got, b.last.Save)
	}
	// The pass of a check saves only what changed.
	about := func(in *Input) { in.AboutCheck = true }
	b = newBench(t)
	if b.pass(&gh, about); !b.last.Save {
		t.Error("a check that failed was not saved")
	}
	if b.pass(&gh, about); b.last.Save {
		t.Error("the check was saved again")
	}
	// GitHub's update time alone is saved too, once for all the checks that finish then.
	for _, updated := range []time.Time{start, start.Add(time.Minute)} {
		gh.UpdatedAt = updated
		if got := b.pass(&gh, about); len(got) != 0 || !b.last.Save || !b.record().UpdatedAt.Equal(updated) {
			t.Errorf("updated at %v: queued %q, save %v, the record has %v", updated, got, b.last.Save, b.record().UpdatedAt)
		}
		if b.pass(&gh, about); b.last.Save {
			t.Errorf("updated at %v: saved for the next check as well", updated)
		}
	}

	// So does that of a workflow run.
	gh = mergedPR(waiting())
	b.pass(&gh, nil)
	run := func(in *Input) {
		in.Run = &records.FailedRun{ID: 77, Commit: "mmm", Branch: "main", StartedAt: closedAt}
	}
	b.pass(nil, run)
	if !b.last.Save {
		t.Error("a workflow run that failed was not saved")
	}
	for name, change := range map[string]func(*Input){
		"a run after which nobody is told": func(in *Input) { run(in); in.Author = Author{} },
		"a run that is not the merge's":    func(in *Input) { run(in); in.Run.Commit = "nnn" },
	} {
		if b.pass(nil, change); b.last.Save {
			t.Errorf("%s was saved", name)
		}
	}
}

func TestReviewsCompleteForTheAuthor(t *testing.T) {
	alice := approval("alice", "R1", testers)
	b := newBench(t)
	b.steps([]step{
		{name: "opened", gh: waiting()},
		{name: "approved", gh: complete(alice), want: []string{"U1 reviews_complete complete/1"}},
		{name: "a second approval", gh: complete(alice, approve("bob"))},
		{name: "a push dismisses them", gh: pushed("bbb", waiting())},
		{name: "approved again", gh: pushed("bbb", complete(alice)), want: []string{"U1 reviews_complete complete/2"}},
		{name: "a draft", gh: pushed("bbb", draft(complete(alice)))},
		{name: "ready", gh: pushed("bbb", complete(alice)), want: []string{"U1 reviews_complete complete/3"}},
		{name: "approved and merged at once", gh: mergedPR(waiting())},
	})
}

func TestChangesRequestedForTheAuthor(t *testing.T) {
	bob, bob2, carol := changesReview("bob", "R1"), changesReview("bob", "R2"), changesReview("carol", "R3")
	bob.Text, bob2.Text, carol.Text = "Add a test.", " Add two.\n", strings.Repeat("é", maxReviewText+1)
	b := newBench(t)
	b.steps([]step{
		{name: "opened as a draft", gh: draft(waiting())},
		{name: "one asks", gh: draft(refused(bob)), want: []string{"U1 changes_requested 12"}},
		// The entries have one event key once they are handled, so the author
		// is told once, about the later review.
		{name: "asks again in the round", gh: draft(refused(bob2)), want: []string{"U1 changes_requested 12"}},
		{name: "another asks", gh: refused(bob2, carol), want: []string{"U1 changes_requested 13"}},
	})
	pr := b.record()
	if pr.Round != 1 {
		t.Errorf("round %d, want 1", pr.Round)
	}
	want := []records.ChangeRequest{{ReviewerID: 12, Login: "bob", Review: "R2", URL: bob2.URL, Text: "Add two."},
		{ReviewerID: 13, Login: "carol", Review: "R3", URL: carol.URL, Text: strings.Repeat("é", maxReviewText), TextCut: true}}
	if !reflect.DeepEqual(pr.Requests, want) {
		t.Errorf("requests %+v, want %+v", pr.Requests, want)
	}

	b.steps([]step{
		{name: "a push", gh: pushed("bbb", refused(bob2, carol))},
		{name: "asks after the push", gh: pushed("bbb", refused(changesReview("bob", "R4"), carol)), want: []string{"U1 changes_requested 12"}},
	})
	if got := b.record().Round; got != 2 {
		t.Errorf("round %d after a push, want 2", got)
	}
	b.steps([]step{
		{name: "all dealt with", gh: pushed("bbb", complete(approve("bob"), approve("carol"))), want: []string{"U1 reviews_complete complete/1"}},
		{name: "asks with none outstanding", gh: pushed("bbb", refused(changesReview("bob", "R5"))), want: []string{"U1 changes_requested 12"}},
	})
	if pr := b.record(); pr.Round != 3 || len(pr.Requests) != 1 {
		t.Errorf("round %d with %d requests, want 3 with 1", pr.Round, len(pr.Requests))
	}
	b.steps([]step{
		{name: "two at once, one by a deleted account", gh: pushed("ccc", refused(changesReview("", "R6"), changesReview("dave", "R7"))),
			want: []string{"U1 changes_requested R6", "U1 changes_requested 14"}},
		{name: "asks as it closes", gh: closedPR(pushed("ccc", refused(changesReview("dave", "R8"))), closedAt)},
	})
}

func TestChecksFailedForTheAuthor(t *testing.T) {
	b := newBench(t)
	b.in.Author.Repo.Filters = records.RepoFilters{RequiredChecksOnly: true, IgnoreChecks: []string{"flaky*"}}
	b.steps([]step{
		{name: "opened", gh: waiting()},
		{name: "one fails", gh: checked(waiting(), "lint", "test=IN_PROGRESS"), want: []string{"U1 checks_failed aaa"}},
		{name: "a webhook about something else", gh: labelled(checked(waiting(), "lint"), "x")},
		{name: "an optional one and an ignored one fail", gh: checked(waiting(), "lint", "!docs", "flaky-e2e")},
		{name: "another fails", gh: checked(waiting(), "lint", "test=TIMED_OUT"), want: []string{"U1 checks_failed aaa"}},
		{name: "one passes on a re-run", gh: checked(waiting(), "lint=SUCCESS", "test=TIMED_OUT")},
	})
	// The fifth pass was the last that queued an entry, four minutes after the first.
	want := records.HeadChecks{Head: "aaa", Queued: start.Add(4 * time.Minute),
		Failed: []records.FailedCheck{{Name: "test", Result: "TIMED_OUT", Required: true, URL: "https://ci/test"}}}
	if got := b.record().Checks; !reflect.DeepEqual(got, want) {
		t.Errorf("checks %+v, want %+v", got, want)
	}
	b.steps([]step{
		{name: "and fails again", gh: checked(waiting(), "lint", "test=TIMED_OUT"), want: []string{"U1 checks_failed aaa"}},
		{name: "a push", gh: pushed("bbb", waiting())},
	})
	if got := b.record().Checks; got.Head != "bbb" || len(got.Failed) != 0 || !got.Queued.IsZero() {
		t.Errorf("checks %+v after a push, want none failed on the new head", got)
	}
	b.steps([]step{
		{name: "the same check on the new head", gh: pushed("bbb", checked(draft(waiting()), "lint")), want: []string{"U1 checks_failed bbb"}},
		{name: "closed", gh: closedPR(pushed("bbb", checked(waiting(), "lint", "test")), closedAt)},
	})
}

// A check that has failed is told at any later pass to whoever has not been told of
// it. The record having it as failed does not say that anyone was.
func TestAFailedCheckThatSomeoneWasNotToldOf(t *testing.T) {
	const told, untold = "U1 checks_failed aaa", "U2 checks_failed aaa"
	b := newBench(t)
	b.in.Author.Destinations = append(b.in.Author.Destinations, Destination{slack, "U2"})
	b.in.Author.Repo.Filters = records.RepoFilters{RequiredChecksOnly: true, IgnoreChecks: []string{"flaky*"}, RequireLabels: []string{"ready"}}
	ready := labelled(waiting(), "ready")
	// at is a pass for what happened at a time after now.
	at := func(after time.Duration) func(*Input) {
		return func(in *Input) { in.Happened = in.Now.Add(after) }
	}
	unignored := func(in *Input) {
		at(0)(in)
		in.Author.Repo.Filters.IgnoreChecks = nil
	}
	b.steps([]step{
		{name: "opened", gh: waiting()},
		{name: "one fails that the labels rule out", gh: checked(waiting(), "lint"), change: at(0)},
		{name: "the label is added", gh: checked(ready, "lint"), change: at(0), want: []string{told, untold}},
		{name: "what happened before that entry", gh: checked(ready, "lint"), change: at(-2 * time.Minute)},
		{name: "another change before anyone is told", gh: checked(ready, "lint"), change: at(0), want: []string{told, untold}},
	})
	shown := func(to string) records.Shown {
		return records.Shown{PR: ref, Delivery: slack, Destination: to, Life: "life1", Told: []string{records.CheckFailedKey("aaa", "lint")}}
	}
	b.in.Shown = []records.Shown{shown("U1")}
	b.steps([]step{{name: "with one told", gh: checked(ready, "lint"), change: at(0), want: []string{untold}}})
	b.in.Shown = append(b.in.Shown, shown("U2"))
	b.steps([]step{
		{name: "with both told", gh: checked(ready, "lint"), change: at(0)},
		{name: "an optional one", gh: checked(ready, "lint", "!docs"), change: at(0)},
		{name: "one that is ignored", gh: checked(ready, "lint", "flaky-e2e"), change: at(0)},
		{name: "ignored no more", gh: checked(ready, "lint", "flaky-e2e"), change: unignored, want: []string{told, untold}},
		{name: "one that has passed since", gh: checked(ready, "flaky-e2e=SUCCESS"), change: unignored},
		{name: "one that fails as the pull request closes", gh: closedPR(checked(ready, "flaky-e2e"), closedAt), change: unignored},
	})
}

// Every kind goes by the author's settings for each delivery.
func TestTheAuthorsSettings(t *testing.T) {
	phone := records.DeliveryName("phone")
	asked := refused(requestChanges("bob"))
	for _, tc := range []struct {
		name   string
		change func(*Author)
		labels []string
		want   []string
		why    string
	}{
		{name: "ticked", want: []string{"U1 changes_requested 12"}},
		{name: "not linked", change: func(a *Author) { *a = Author{} }},
		{name: "not subscribed", change: func(a *Author) { a.Repo.State = records.RepoIgnored }, why: settings.WhyNotOn},
		{name: "not ticked", change: func(a *Author) {
			a.Repo.Boxes = map[records.DeliveryName]records.Boxes{slack: {settings.ChangesRequested: false}}
		}, why: settings.WhyNotTicked},
		{name: "silenced", change: func(a *Author) { a.Repo.Silenced = []records.DeliveryName{slack} }, why: settings.WhySilenced},
		{name: "a label that is left out", change: func(a *Author) { a.Repo.Filters.ExcludeLabels = []string{"WIP"} }, labels: []string{"wip"}, why: settings.WhyLabels},
		{name: "ticked on two deliveries", change: func(a *Author) {
			a.Destinations = append(a.Destinations, Destination{phone, "P1"})
			a.Person.Deliveries[phone] = a.Person.Deliveries[slack]
		}, want: []string{"U1 changes_requested 12", "P1 changes_requested 12"}},
		{name: "ticked on one of two", change: func(a *Author) {
			a.Destinations = append(a.Destinations, Destination{phone, "P1"})
		}, want: []string{"U1 changes_requested 12"}, why: settings.WhyNotTicked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBench(t)
			if tc.change != nil {
				tc.change(&b.in.Author)
			}
			b.steps([]step{{name: "asked", gh: labelled(asked, tc.labels...), want: tc.want}})
			var why string
			for _, s := range b.last.Skipped {
				if s.Event != records.EventChangesRequested {
					t.Errorf("skipped %+v", s)
				}
				why = s.Why
			}
			if why != tc.why {
				t.Errorf("skipped because %q, want %q", why, tc.why)
			}
			for _, e := range b.last.Record.Owed {
				if e.Account != 42 {
					t.Errorf("the entry is for the account %d, want 42", e.Account)
				}
			}
		})
	}

	t.Run("a deleted account", func(t *testing.T) {
		b := newBench(t)
		asked := asked
		asked.Author = githubapp.Account{}
		b.steps([]step{{name: "asked", gh: asked}})
	})
}

func TestTheOffer(t *testing.T) {
	const offer = "U1 offer"
	offered := func(age time.Duration, message chat.MessageRef) func(*Author) {
		return func(a *Author) {
			a.Repo = records.PersonRepo{State: records.RepoOffered, ChangedAt: start.Add(-age), Offer: message}
		}
	}
	none := func(a *Author) { a.Repo, a.RepoFound = records.PersonRepo{}, false }
	for _, tc := range []struct {
		name   string
		author func(*Author)
		gh     githubapp.PullRequest
		want   []string
	}{
		{"nothing decided", none, waiting(), []string{offer}},
		{"and no notification beside it", none, complete(approve("alice")), []string{offer}},
		{"a draft", none, draft(waiting()), nil},
		{"closed", none, closedPR(waiting(), closedAt), nil},
		{"not linked", func(a *Author) { *a = Author{} }, waiting(), nil},
		{"turned down", func(a *Author) { a.Repo.State = records.RepoIgnored }, waiting(), nil},
		{"offered and sent", offered(48*time.Hour, "D1/1"), waiting(), nil},
		{"offered and not sent yet", offered(24*time.Hour, ""), waiting(), nil},
		{"offered a day ago and never sent", offered(24*time.Hour+time.Second, ""), waiting(), []string{offer}},
		{"offered in one place", func(a *Author) {
			none(a)
			a.Destinations = append(a.Destinations, Destination{"phone", "P1"})
		}, waiting(), []string{offer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBench(t)
			tc.author(&b.in.Author)
			b.steps([]step{{name: "seen", gh: tc.gh, want: tc.want}})
		})
	}

	b := newBench(t)
	none(&b.in.Author)
	gh := draft(waiting())
	b.pass(&gh, nil)
	b.steps([]step{{name: "a draft marked ready", gh: waiting(), want: []string{offer}}})
}

func TestTheOffersRecord(t *testing.T) {
	entry := records.Entry{QueuePlace: records.QueuePlace{PR: ref}, Event: records.EventOffer, Account: 42, Queued: start}
	fresh := records.PersonRepo{Person: 42, Repository: 100, RepositoryName: "acme/api", State: records.RepoOffered,
		Filters: settings.DefaultFilters(), ChangedAt: start}
	got, write := OfferRecord(entry, "acme/api", records.PersonRepo{}, false)
	if !write || !reflect.DeepEqual(got, fresh) {
		t.Errorf("with no record: %+v, write %v; want %+v written", got, write, fresh)
	}

	old := fresh
	old.ChangedAt, old.Version = start.Add(-25*time.Hour), "7"
	want := fresh
	want.Version = "7"
	if got, write := OfferRecord(entry, "acme/api", old, true); !write || !reflect.DeepEqual(got, want) {
		t.Errorf("with an old one: %+v, write %v; want %+v written", got, write, want)
	}

	on := old
	on.State = records.RepoOn
	sent := old
	sent.Offer = "D1/1"
	for name, r := range map[string]records.PersonRepo{"its own": fresh, "decided since": on, "sent": sent} {
		if got, write := OfferRecord(entry, "acme/api", r, true); write || !reflect.DeepEqual(got, r) {
			t.Errorf("%s: %+v, write %v; want it left alone", name, got, write)
		}
	}
}

func TestAWorkflowRunAfterTheMerge(t *testing.T) {
	run := records.FailedRun{ID: 77, Workflow: "Deploy", Branch: "main", Commit: "mmm", URL: "https://ci/77", StartedAt: closedAt.Add(time.Minute)}
	kept := run
	kept.StartedAt = time.Time{}
	told := []string{"U1 workflow_failed run/77"}
	for _, tc := range []struct {
		name    string
		run     func(*records.FailedRun)
		filters records.RepoFilters
		want    []string
		runs    []records.FailedRun
		why     string
	}{
		{name: "failed", want: told, runs: []records.FailedRun{kept}},
		{name: "at the end of the window", run: func(r *records.FailedRun) { r.StartedAt = closedAt.Add(PostMergeWindow) }, want: told, runs: []records.FailedRun{kept}},
		{name: "after the window", run: func(r *records.FailedRun) { r.StartedAt = closedAt.Add(PostMergeWindow + time.Second) }, why: "the workflow started too long after the merge"},
		{name: "by a clock that is a minute behind", run: func(r *records.FailedRun) { r.StartedAt = closedAt.Add(-time.Minute) }, want: told, runs: []records.FailedRun{kept}},
		{name: "before the merge", run: func(r *records.FailedRun) { r.StartedAt = closedAt.Add(-time.Minute - time.Second) }, why: "the workflow started before the merge"},
		{name: "on another branch", run: func(r *records.FailedRun) { r.Branch = "dev" }, why: "the workflow did not run on the base branch"},
		{name: "on another commit", run: func(r *records.FailedRun) { r.Commit = "aaa" }, why: "the workflow did not run on the merge commit"},
		{name: "ignored", filters: records.RepoFilters{IgnoreWorkflows: []string{"dep*"}}, runs: []records.FailedRun{kept}, why: "the author ignores this workflow"},
		{name: "a label it lacks", filters: records.RepoFilters{RequireLabels: []string{"x"}}, runs: []records.FailedRun{kept}, why: settings.WhyLabels},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBench(t)
			gh := mergedPR(waiting())
			b.pass(&gh, nil)
			b.in.Author.Repo.Filters = tc.filters
			r := run
			if tc.run != nil {
				tc.run(&r)
			}
			report := func(in *Input) { in.Run = &r }
			if got := b.pass(nil, report); !slices.Equal(got, tc.want) {
				t.Errorf("queued %q, want %q", got, tc.want)
			}
			if got := b.record().Runs; !reflect.DeepEqual(got, tc.runs) {
				t.Errorf("runs %+v, want %+v", got, tc.runs)
			}
			var why string
			if len(b.last.Skipped) > 0 {
				why = b.last.Skipped[0].Why
			}
			if why != tc.why {
				t.Errorf("skipped because %q, want %q", why, tc.why)
			}
			// A second attempt queues again, and is one run in the record.
			if got := b.pass(nil, report); !slices.Equal(got, tc.want) {
				t.Errorf("the run again: queued %q, want %q", got, tc.want)
			}
			if got := b.record().Runs; !reflect.DeepEqual(got, tc.runs) {
				t.Errorf("the run again: runs %+v, want %+v", got, tc.runs)
			}
			if len(tc.runs) == 0 {
				return
			}
			r.Workflow, r.URL = "Deploy again", "https://ci/77/attempts/3"
			b.pass(nil, report)
			latest := kept
			latest.Workflow, latest.URL = r.Workflow, r.URL
			if got, want := b.record().Runs, []records.FailedRun{latest}; !reflect.DeepEqual(got, want) {
				t.Errorf("a later attempt: runs %+v, want %+v", got, want)
			}
		})
	}
}

func TestNothingToDecideFrom(t *testing.T) {
	if got := Decide(Input{Ref: ref, Run: &records.FailedRun{ID: 77}, Now: start}); !reflect.DeepEqual(got, Decision{}) {
		t.Errorf("decision %+v, want none", got)
	}
}

// A review names the teams it was made for. In a round's pass they count as teams
// that were requested, beside those on record and those requested now.
func TestTheTeamsOfReviewsInARound(t *testing.T) {
	const onRecord, approving, refusing, gone, named = 1, 2, 3, 4, 5
	gh := requested(waiting(approval("alice", "R1"), approval("bob", "R2")), githubapp.Team{ID: onRecord})
	gh.Reviews[0].Teams = []int64{approving, onRecord}
	gh.Reviews[1].State, gh.Reviews[1].Teams = githubapp.ReviewChangesRequested, []int64{refusing}
	gh.Dismissed = []githubapp.Review{{ID: "R3", State: githubapp.ReviewDismissed, Teams: []int64{gone}}}
	first := waiting()
	first.RequestedTeams = []githubapp.Team{{ID: onRecord}}

	for _, tc := range []struct {
		name string
		in   func(*Input)
		want []records.TeamID
	}{
		{"a webhook", nil, []records.TeamID{onRecord}},
		{"a webhook that names a team", func(in *Input) { in.RequestedTeam = named }, []records.TeamID{onRecord, named}},
		{"a round", func(in *Input) { in.FromRound = true }, []records.TeamID{onRecord, approving, refusing, gone}},
	} {
		b := newBench(t)
		b.pass(&first, nil)
		b.pass(&gh, tc.in)
		if got := b.record().Teams; !slices.Equal(got, tc.want) {
			t.Errorf("%s: teams %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A check that the record has as failed is told to whoever has not been told of it, in
// the pass of a webhook or of a round.
func TestAFailedCheckOnRecord(t *testing.T) {
	const first, second = "U1 checks_failed aaa", "U2 checks_failed aaa"
	told := func(destination, life, head string, checks ...string) records.Shown {
		s := records.Shown{PR: ref, Delivery: slack, Destination: destination, Life: life}
		for _, c := range checks {
			s.Told = append(s.Told, records.CheckFailedKey(head, c))
		}
		return s
	}
	for _, tc := range []struct {
		name  string
		shown []records.Shown
		// gh is what the pass reads, or if it is nil the pull request as it was.
		gh     *githubapp.PullRequest
		change func(*Input)
		want   []string
	}{
		{name: "nobody was told", want: []string{first, second}},
		{name: "both were told", shown: []records.Shown{told("U1", "life1", "aaa", "lint"), told("U2", "life1", "aaa", "lint")}},
		{name: "one was told", shown: []records.Shown{told("U1", "life1", "aaa", "lint")}, want: []string{second}},
		{name: "one was told of another check", shown: []records.Shown{told("U1", "life1", "aaa", "test"), told("U2", "life1", "aaa", "lint")}, want: []string{first}},
		{name: "one was told on another commit", shown: []records.Shown{told("U1", "life1", "bbb", "lint"), told("U2", "life1", "aaa", "lint")}, want: []string{first}},
		{name: "one was told for an earlier record", shown: []records.Shown{told("U1", "life0", "aaa", "lint"), told("U2", "life1", "aaa", "lint")}, want: []string{first}},
		{name: "the check has passed since", gh: ptr(checked(waiting(), "lint=SUCCESS"))},
		{name: "the check is ignored", change: func(in *Input) { in.Author.Repo.Filters.IgnoreChecks = []string{"lint"} }},
		{name: "the repository is off", change: func(in *Input) { in.Author.Repo.State = records.RepoIgnored }},
		{name: "merged since", gh: ptr(mergedPR(checked(waiting(), "lint")))},
		{name: "on another head commit", shown: []records.Shown{told("U1", "life1", "aaa", "lint"), told("U2", "life1", "aaa", "lint")}, gh: ptr(pushed("bbb", checked(waiting(), "lint"))), want: []string{"U1 checks_failed bbb", "U2 checks_failed bbb"}},
		{name: "on another head commit, where it has passed", gh: ptr(pushed("bbb", checked(waiting(), "lint=SUCCESS")))},
		{name: "an entry was queued since the time of the pass", change: func(in *Input) { in.Happened = start.Add(-time.Hour) }},
		{name: "in a round's pass", change: func(in *Input) { in.FromRound = true }, want: []string{first, second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBench(t)
			b.in.Author.Destinations = append(b.in.Author.Destinations, Destination{slack, "U2"})
			gh := checked(waiting(), "lint")
			b.pass(&gh, nil)
			b.in.Shown = tc.shown
			if tc.gh != nil {
				gh = *tc.gh
			}
			got := b.pass(&gh, func(in *Input) {
				in.Happened = in.Now
				if tc.change != nil {
					tc.change(in)
				}
			})
			if !slices.Equal(got, tc.want) {
				t.Errorf("queued %q, want %q", got, tc.want)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// saved only goes forward, whatever the clock says, and what a pass queues is in
// that order.
func TestSavedOnlyGoesForward(t *testing.T) {
	b := newBench(t)
	b.rule("C1", 0, nil)
	var last time.Time
	for i, back := range []time.Duration{0, 0, time.Hour, time.Hour, 0} {
		gh := waiting()
		if i%2 == 1 {
			gh = complete(approve("alice"))
		}
		b.pass(&gh, func(in *Input) { in.Now = start.Add(-back) })
		pr := b.record()
		if i > 0 && pr.Saved.Before(last.Add(time.Millisecond)) {
			t.Errorf("save %d is at %v, not a millisecond after %v", i, pr.Saved, last)
		}
		last = pr.Saved
		for _, e := range b.last.Record.Owed {
			if !e.Saved.Equal(pr.Saved) {
				t.Errorf("save %d: an entry has the time %v, want %v", i, e.Saved, pr.Saved)
			}
			// An entry expires by the clock.
			if want := start.Add(-back); !e.Queued.Equal(want) {
				t.Errorf("save %d: an entry was queued at %v, want %v", i, e.Queued, want)
			}
		}
	}
}

// What an old record owes was queued before the pass, so the new one owes only
// what the pass decided, and is saved for that alone.
func TestARecordThatOwes(t *testing.T) {
	b := newBench(t)
	gh := waiting()
	b.pass(&gh, nil)
	old := *b.record()
	old.Owed = []records.Entry{{QueuePlace: records.QueuePlace{Delivery: slack, Destination: "C1", PR: ref, Saved: old.Saved}, Event: records.EventMerged, Key: "merged"}}
	in := b.in
	in.Old, in.GitHub = &old, &gh
	if d := Decide(in); !d.Save || len(d.Record.Owed) != 0 {
		t.Errorf("save %v, owing %d entries; want a save that owes none", d.Save, len(d.Record.Owed))
	}
	if len(old.Owed) != 1 {
		t.Error("the old record was changed")
	}
}

func TestEntriesForOneDestinationAreNumbered(t *testing.T) {
	b := newBench(t)
	b.rule("C1", 0, nil)
	gh := complete(approve("alice"), changesReview("bob", "R1"), changesReview("carol", "R2"))
	b.pass(&gh, nil)
	var got []string
	for _, e := range b.last.Record.Owed {
		got = append(got, e.Destination+" "+strconv.Itoa(e.N)+" "+string(e.Event))
	}
	want := []string{"U1 0 reviews_complete", "U1 1 changes_requested", "U1 2 changes_requested", "C1 0 needs_review", "C1 1 approved"}
	if !slices.Equal(got, want) {
		t.Errorf("queued %q, want %q", got, want)
	}
}

func TestTheRecordsExpiryAndPointers(t *testing.T) {
	b := newBench(t)
	check := func(name string, gh githubapp.PullRequest, expires time.Time, head, merge string) {
		t.Helper()
		b.pass(&gh, nil)
		if got := b.record().Expires(); !got.Equal(expires) {
			t.Errorf("%s: expires %v, want %v", name, got, expires)
		}
		if d := b.last; d.Head != head || d.Merge != merge {
			t.Errorf("%s: pointers %q and %q, want %q and %q", name, d.Head, d.Merge, head, merge)
		}
	}
	check("opened", waiting(), time.Time{}, "aaa", "")
	check("pushed", pushed("bbb", waiting()), time.Time{}, "bbb", "")
	check("closed", closedPR(pushed("bbb", waiting()), closedAt), closedAt.Add(Retention), "", "")
	check("reopened", pushed("bbb", waiting()), time.Time{}, "", "")
	merged := mergedPR(pushed("bbb", waiting()))
	early := merged
	early.MergeSHA = ""
	check("merged, with no commit named yet", early, closedAt.Add(Retention), "", "")
	check("merged", merged, closedAt.Add(Retention), "", "mmm")
	check("merged still", merged, closedAt.Add(Retention), "", "")
}

func TestTheDescriptionIsCut(t *testing.T) {
	word := strings.Repeat("é", 9) + " "
	for _, tc := range []struct {
		name, text, want string
		cut              bool
	}{
		{"empty", "  \n", "", false},
		{"short", "\nLimits each client.\n\nBy a minute.\n", "Limits each client.\n\nBy a minute.", false},
		{"as long as it may be", strings.Repeat("é", 2000), strings.Repeat("é", 2000), false},
		{"long", strings.Repeat(word, 300), strings.TrimSpace(strings.Repeat(word, 200)), true},
		{"cut within a word", "a " + strings.Repeat(word, 300), "a " + strings.TrimSpace(strings.Repeat(word, 199)), true},
		{"a long word after a short one", "a " + strings.Repeat("é", 2000), "a " + strings.Repeat("é", 1998), true},
		{"one long word", strings.Repeat("é", 2001), strings.Repeat("é", 2000), true},
	} {
		if got, cut := cutText(tc.text, maxDescription); got != tc.want || cut != tc.cut {
			t.Errorf("%s: %d characters, cut %v; want %d, cut %v", tc.name, len([]rune(got)), cut, len([]rune(tc.want)), tc.cut)
		}
	}
}
