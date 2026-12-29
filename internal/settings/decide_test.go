// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package settings

import (
	"reflect"
	"testing"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// Two made-up deliveries. A deployment has one so far, and the second is here
// to test every rule about several.
const (
	desk   records.DeliveryName = "desk"
	pocket records.DeliveryName = "pocket"
)

// boxes are the four kinds' boxes, in order.
func boxes(reviews, changes, checks, workflow bool) records.Boxes {
	return records.Boxes{ReviewsComplete: reviews, ChangesRequested: changes, ChecksFailed: checks, WorkflowFailed: workflow}
}

func TestDecide(t *testing.T) {
	// On the desk everything is ticked. In the pocket only reviews complete
	// is, and the person has never seen the box for a failed workflow.
	person := records.Person{ID: 42, Deliveries: map[records.DeliveryName]records.PersonDelivery{
		desk:   {Defaults: boxes(true, true, true, true)},
		pocket: {Defaults: records.Boxes{ReviewsComplete: true, ChangesRequested: false, ChecksFailed: false}},
	}}
	repo := func(changes ...func(*records.PersonRepo)) records.PersonRepo {
		r := records.PersonRepo{Person: 42, Repository: 100, State: records.RepoOn, Boxes: map[records.DeliveryName]records.Boxes{}}
		for _, f := range changes {
			f(&r)
		}
		return r
	}
	state := func(s records.RepoState) func(*records.PersonRepo) {
		return func(r *records.PersonRepo) { r.State = s }
	}
	silenced := func(ds ...records.DeliveryName) func(*records.PersonRepo) {
		return func(r *records.PersonRepo) { r.Silenced = ds }
	}
	set := func(d records.DeliveryName, b records.Boxes) func(*records.PersonRepo) {
		return func(r *records.PersonRepo) { r.Boxes[d] = b }
	}
	labels := func(require, exclude []string) func(*records.PersonRepo) {
		return func(r *records.PersonRepo) { r.Filters.RequireLabels, r.Filters.ExcludeLabels = require, exclude }
	}
	// Each case says why nothing is sent on the desk and in the pocket. Empty
	// means it is sent.
	tests := []struct {
		name         string
		repo         records.PersonRepo
		kind         records.Kind
		labels       []string
		desk, pocket string
	}{
		{"following the defaults, ticked on both", repo(), ReviewsComplete, nil, "", ""},
		{"changes requested, ticked on one", repo(), ChangesRequested, nil, "", WhyNotTicked},
		{"checks failed, ticked on one", repo(), ChecksFailed, nil, "", WhyNotTicked},
		{"a kind one delivery's defaults lack", repo(), WorkflowFailed, nil, "", WhyNotTicked},
		{"a kind neither has", repo(), "other", nil, WhyNotTicked, WhyNotTicked},

		{"no record", records.PersonRepo{}, ReviewsComplete, nil, WhyNotOn, WhyNotOn},
		{"offered", repo(state(records.RepoOffered)), ReviewsComplete, nil, WhyNotOn, WhyNotOn},
		{"ignored", repo(state(records.RepoIgnored)), ReviewsComplete, nil, WhyNotOn, WhyNotOn},
		{"ignored, with a box set", repo(state(records.RepoIgnored), set(desk, boxes(true, true, true, true))), ReviewsComplete, nil, WhyNotOn, WhyNotOn},

		{"silenced on one", repo(silenced(desk)), ReviewsComplete, nil, WhySilenced, ""},
		{"silenced on both", repo(silenced(pocket, desk)), ReviewsComplete, nil, WhySilenced, WhySilenced},
		{"silenced with its box set", repo(silenced(pocket), set(pocket, boxes(true, true, true, true))), ChecksFailed, nil, "", WhySilenced},

		{"a box set on for one delivery", repo(set(pocket, records.Boxes{ChecksFailed: true})), ChecksFailed, nil, "", ""},
		{"a box set off for one delivery", repo(set(desk, records.Boxes{ChecksFailed: false})), ChecksFailed, nil, WhyNotTicked, WhyNotTicked},
		{"a box set to what the default is", repo(set(desk, records.Boxes{ChecksFailed: true})), ChecksFailed, nil, "", WhyNotTicked},
		{"another kind's box set", repo(set(desk, records.Boxes{WorkflowFailed: false})), ChecksFailed, nil, "", WhyNotTicked},
		{"a new kind set for the repository", repo(set(pocket, records.Boxes{WorkflowFailed: true})), WorkflowFailed, nil, "", ""},

		{"required label on", repo(labels([]string{"backend"}, nil)), ReviewsComplete, []string{"backend"}, "", ""},
		{"required label in another case", repo(labels([]string{"Backend"}, nil)), ReviewsComplete, []string{"BACKEND"}, "", ""},
		{"required label missing", repo(labels([]string{"backend"}, nil)), ReviewsComplete, []string{"frontend"}, WhyLabels, WhyLabels},
		{"one of two required labels", repo(labels([]string{"backend", "urgent"}, nil)), ReviewsComplete, []string{"backend"}, WhyLabels, WhyLabels},
		{"skip label absent", repo(labels(nil, []string{"wip"})), ReviewsComplete, []string{"backend"}, "", ""},
		{"skip label present", repo(labels(nil, []string{"WIP"})), ReviewsComplete, []string{"backend", "wip"}, WhyLabels, WhyLabels},

		// The first question that says no is the one given.
		{"not on before silenced", repo(state(records.RepoOffered), silenced(desk)), ReviewsComplete, nil, WhyNotOn, WhyNotOn},
		{"silenced before the labels", repo(silenced(desk), labels(nil, []string{"wip"})), ReviewsComplete, []string{"wip"}, WhySilenced, WhyLabels},
		{"the labels before the box", repo(labels(nil, []string{"wip"})), ChecksFailed, []string{"wip"}, WhyLabels, WhyLabels},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pr := records.PullRequest{Ref: records.PRRef{Installation: 7, Repository: 100, Number: 5}, Labels: tt.labels}
			for d, want := range map[records.DeliveryName]string{desk: tt.desk, pocket: tt.pocket} {
				send, why := Decide(person, tt.repo, d, tt.kind, pr)
				if why != want || send != (want == "") {
					t.Errorf("on the %s: Decide = %v, %q, want %q", d, send, why, want)
				}
			}
			// A delivery the person has never had gets nothing.
			if send, why := Decide(person, tt.repo, "watch", tt.kind, pr); send {
				t.Errorf("on an unknown delivery: Decide = %v, %q", send, why)
			}
		})
	}
}

func TestBoxes(t *testing.T) {
	person := func(deskDefaults, pocketDefaults records.Boxes) records.Person {
		return records.Person{ID: 42, Deliveries: map[records.DeliveryName]records.PersonDelivery{
			desk: {Defaults: deskDefaults}, pocket: {Defaults: pocketDefaults},
		}}
	}
	repo := records.PersonRepo{Person: 42, Repository: 100, State: records.RepoOn, Boxes: map[records.DeliveryName]records.Boxes{
		desk: {ChecksFailed: true, ReviewsComplete: false},
	}}
	before := person(boxes(true, true, true, true), records.Boxes{ReviewsComplete: true, ChangesRequested: false})
	// The same person after clearing three boxes on the desk.
	after := person(boxes(true, false, false, false), records.Boxes{ReviewsComplete: true, ChangesRequested: false})

	tests := []struct {
		name     string
		person   records.Person
		repo     records.PersonRepo
		delivery records.DeliveryName
		want     []Box
	}{
		{"the defaults", before, records.PersonRepo{}, desk, []Box{
			{Kind: ReviewsComplete, On: true}, {Kind: ChangesRequested, On: true}, {Kind: ChecksFailed, On: true}, {Kind: WorkflowFailed, On: true}}},
		{"defaults that lack kinds", before, records.PersonRepo{}, pocket, []Box{
			{Kind: ReviewsComplete, On: true}, {Kind: ChangesRequested}, {Kind: ChecksFailed, New: true}, {Kind: WorkflowFailed, New: true}}},
		{"a repository with boxes set, one to the default's value", before, repo, desk, []Box{
			{Kind: ReviewsComplete, Set: true}, {Kind: ChangesRequested, On: true}, {Kind: ChecksFailed, On: true, Set: true}, {Kind: WorkflowFailed, On: true}}},
		{"after the defaults change, only the boxes not set follow", after, repo, desk, []Box{
			{Kind: ReviewsComplete, Set: true}, {Kind: ChangesRequested}, {Kind: ChecksFailed, On: true, Set: true}, {Kind: WorkflowFailed}}},
		{"the other delivery is untouched", after, repo, pocket, []Box{
			{Kind: ReviewsComplete, On: true}, {Kind: ChangesRequested}, {Kind: ChecksFailed, New: true}, {Kind: WorkflowFailed, New: true}}},
		{"a delivery the person has never had", before, repo, "watch", []Box{
			{Kind: ReviewsComplete, New: true}, {Kind: ChangesRequested, New: true}, {Kind: ChecksFailed, New: true}, {Kind: WorkflowFailed, New: true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Boxes(tt.person, tt.repo, tt.delivery)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Boxes =\n%+v\nwant\n%+v", got, tt.want)
			}
			// For a repository that is on, they are what Decide answers.
			if tt.repo.State != records.RepoOn {
				return
			}
			for _, b := range got {
				if send, _ := Decide(tt.person, tt.repo, tt.delivery, b.Kind, records.PullRequest{}); send != b.On {
					t.Errorf("%s: the box is %v, and Decide says %v", b.Kind, b.On, send)
				}
			}
		})
	}
}

func TestNameMatches(t *testing.T) {
	tests := []struct {
		pattern, name string
		want          bool
	}{
		{"test (*)", "test (ubuntu-latest, 1.27)", true},
		{"test (*)", "test ()", true},
		{"test (*)", "test", false},
		{"test (*)", "lint (ubuntu-latest)", false},
		{"build", "build", true},
		{"build", "build-docs", false},
		{"build", "prebuild", false},
		{"Build", "BUILD", true},
		{"test / *", "TEST / Integration", true},
		{"ci/circleci: build", "ci/circleci: build", true},
		{"*", "anything at all", true},
		{"*", "", true},
		{"**", "x", true},
		{"", "", false},
		{"", "build", false},
		{"req*", "required", true},
		{"req*", "optional", false},
		{"*ed", "required", true},
		{"*ed", "requires", false},
		{"*quir*", "required", true},
		{"r*q*d", "required", true},
		{"r*x*d", "required", false},
		{"a*a", "a", false},
		{"a*a", "aa", true},
		{"a*b*a", "aba", true},
		{"a*b*a", "aab", false},
		{"[abc]", "[abc]", true},
		{"[abc]", "a", false},
		{"test?", "test?", true},
		{"test?", "tests", false},
		{"t?st", "test", false},
		{"[*]", "[x]", true},
		{"[*]", "x", false},
		{"a.b", "axb", false},
		{"post-merge", "Post-Merge", true},
	}
	for _, tt := range tests {
		if got := NameMatches(tt.pattern, tt.name); got != tt.want {
			t.Errorf("NameMatches(%q, %q) = %v, want %v", tt.pattern, tt.name, got, tt.want)
		}
	}
}

func TestFailedChecks(t *testing.T) {
	failedReq := githubapp.Check{Name: "required", Result: "FAILURE", Required: true}
	failedOpt := githubapp.Check{Name: "optional", Result: "TIMED_OUT"}
	passedReq := githubapp.Check{Name: "build", Result: "SUCCESS", Required: true}
	statusErr := githubapp.Check{Name: "ci/circleci: build", Result: "ERROR", Required: true}
	matrix1 := githubapp.Check{Name: "test (ubuntu-latest, 1.27)", Result: "FAILURE"}
	matrix2 := githubapp.Check{Name: "test (macos-latest, 1.27)", Result: "STARTUP_FAILURE"}
	running := githubapp.Check{Name: "slow", Result: "IN_PROGRESS", Required: true}
	all := []githubapp.Check{failedReq, failedOpt, passedReq, statusErr, matrix1, matrix2, running}

	tests := []struct {
		name         string
		checks       []githubapp.Check
		requiredOnly bool
		ignored      []string
		want         []githubapp.Check
	}{
		{"all checks", all, false, nil, []githubapp.Check{failedReq, failedOpt, statusErr, matrix1, matrix2}},
		{"required only", all, true, nil, []githubapp.Check{failedReq, statusErr}},
		{"a matrix ignored", all, false, []string{"test (*)"}, []githubapp.Check{failedReq, failedOpt, statusErr}},
		{"ignored in another case", all, false, []string{"REQUIRED", "Optional"}, []githubapp.Check{statusErr, matrix1, matrix2}},
		{"required only and ignored", all, true, []string{"req*"}, []githubapp.Check{statusErr}},
		{"required only, ignoring an optional one", all, true, []string{"optional"}, []githubapp.Check{failedReq, statusErr}},
		{"everything ignored", all, false, []string{"*"}, nil},
		{"an empty pattern ignores nothing", all, true, []string{""}, []githubapp.Check{failedReq, statusErr}},
		{"a passed check ignored", []githubapp.Check{passedReq}, false, []string{"build"}, nil},
		{"none failed", []githubapp.Check{passedReq, running}, false, nil, nil},
		{"no checks", nil, false, []string{"x"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FailedChecks(tt.checks, tt.requiredOnly, tt.ignored); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("FailedChecks =\n%v\nwant\n%v", got, tt.want)
			}
		})
	}
}

func TestIgnoresWorkflow(t *testing.T) {
	tests := []struct {
		name    string
		ignored []string
		run     string
		want    bool
	}{
		{"ignored", []string{"post-merge"}, "post-merge", true},
		{"another name", []string{"post-merge"}, "deploy", false},
		{"case ignored", []string{"Post-Merge"}, "POST-MERGE", true},
		{"a pattern", []string{"post-*"}, "post-merge", true},
		{"a part of the name only", []string{"post"}, "post-merge", false},
		{"one of several", []string{"deploy", "post-merge"}, "post-merge", true},
		{"none ignored", nil, "post-merge", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := records.RepoFilters{IgnoreWorkflows: tt.ignored}
			if got := IgnoresWorkflow(f, tt.run); got != tt.want {
				t.Errorf("IgnoresWorkflow(%q, %q) = %v, want %v", tt.ignored, tt.run, got, tt.want)
			}
		})
	}
}
