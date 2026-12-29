// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package settings

import (
	"slices"
	"strings"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// The reasons Decide gives for not sending a notification, for the log.
const (
	WhyNotOn     = "the author has not subscribed to the repository"
	WhySilenced  = "the author has silenced the repository there"
	WhyLabels    = "the pull request's labels do not pass the author's filters"
	WhyNotTicked = "the author has turned off this kind of notification"
)

// Decide says whether a person is sent a kind of notification about a pull
// request on a delivery. The first of these that is not so ends it, and why
// says which:
//
//  1. The repository is on.
//  2. It is not silenced on the delivery.
//  3. The pull request's labels pass the repository's filters. For a failure
//     after a merge, pr's labels are the ones it had when it merged.
//  4. The box is ticked: the repository's own if it is set, and otherwise the
//     person's default.
//
// r is the person's record for the pull request's repository, which is for
// the caller to read, or the zero value if they have none.
func Decide(p records.Person, r records.PersonRepo, d records.DeliveryName, k records.Kind, pr records.PullRequest) (send bool, why string) {
	switch {
	case r.State != records.RepoOn:
		return false, WhyNotOn
	case slices.Contains(r.Silenced, d):
		return false, WhySilenced
	case !pr.LabelsMatch(r.Filters.RequireLabels, r.Filters.ExcludeLabels):
		return false, WhyLabels
	case !boxOf(p, r, d, k).On:
		return false, WhyNotTicked
	}
	return true, ""
}

// Box is one box of a delivery's column.
type Box struct {
	Kind records.Kind
	// On is whether the box is ticked.
	On bool
	// Set is whether it is set for the repository, rather than following the
	// person's default.
	Set bool
	// New is whether the person's defaults have never held the kind, because
	// it came with a later release than they did. Such a box is off until it
	// is ticked.
	New bool
}

// Boxes gives the box of every kind on a delivery, in order, as a screen shows
// them and Decide uses them. With the zero PersonRepo they are the person's
// defaults.
func Boxes(p records.Person, r records.PersonRepo, d records.DeliveryName) []Box {
	out := make([]Box, 0, len(Kinds()))
	for _, k := range Kinds() {
		out = append(out, boxOf(p, r, d, k))
	}
	return out
}

func boxOf(p records.Person, r records.PersonRepo, d records.DeliveryName, k records.Kind) Box {
	def, known := p.Deliveries[d].Defaults[k]
	b := Box{Kind: k, On: def, New: !known}
	if on, set := r.Boxes[d][k]; set {
		b.On, b.Set = on, true
	}
	return b
}

// NameMatches says whether a check's or a workflow's name matches a pattern
// from a repository's ignore lists. A * in the pattern matches any run of
// characters, including none, and nothing else is special. A pattern
// without * must match the whole name. Case is ignored. An empty pattern
// matches nothing.
func NameMatches(pattern, name string) bool {
	if pattern == "" {
		return false
	}
	pattern, name = strings.ToLower(pattern), strings.ToLower(name)
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == name
	}
	first, last := parts[0], parts[len(parts)-1]
	if !strings.HasPrefix(name, first) {
		return false
	}
	rest := name[len(first):]
	// Each part between two stars is taken at its first place, which leaves
	// the most of the name for the parts after it.
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(rest, p)
		if i < 0 {
			return false
		}
		rest = rest[i+len(p):]
	}
	return strings.HasSuffix(rest, last)
}

// matchesAny says whether the name matches any of the patterns.
func matchesAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if NameMatches(p, name) {
			return true
		}
	}
	return false
}

// IgnoresWorkflow says whether a repository's filters ignore the failed runs
// of a workflow, by the workflow's name.
func IgnoresWorkflow(f records.RepoFilters, name string) bool {
	return matchesAny(f.IgnoreWorkflows, name)
}

// FailedChecks returns the checks a checks failed DM is about: the ones
// that have failed, only the required ones if requiredOnly is true, and
// none whose name matches a pattern in ignored.
func FailedChecks(checks []githubapp.Check, requiredOnly bool, ignored []string) []githubapp.Check {
	var out []githubapp.Check
	for _, c := range checks {
		if !c.Failed() || (requiredOnly && !c.Required) || matchesAny(ignored, c.Name) {
			continue
		}
		out = append(out, c)
	}
	return out
}
