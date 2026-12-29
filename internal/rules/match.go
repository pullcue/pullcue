// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package rules holds the channel rules: the operations that list, add,
// change and delete them, and the function that says whether one matches a
// pull request.
package rules

import (
	"slices"
	"strings"

	"github.com/pullcue/pullcue/internal/records"
)

// Match says whether a rule matches a pull request record. The pull
// request's repository must be one of the rule's. If the rule names a team,
// the team must be among the teams ever requested as reviewers. Every label
// the rule requires must be on the pull request, and none it excludes. Labels
// compare without regard to case.
//
// Whether the pull request is open, or a draft, is for the caller.
func Match(rule records.Rule, pr records.PullRequest) bool {
	if !slices.ContainsFunc(rule.Repositories, func(r records.RuleRepository) bool { return r.ID == pr.Ref.Repository }) {
		return false
	}
	if rule.Team != nil && !slices.Contains(pr.Teams, rule.Team.ID) {
		return false
	}
	return pr.LabelsMatch(rule.RequireLabels, rule.ExcludeLabels)
}

// hasLabel reports whether labels holds l, without regard to case.
func hasLabel(labels []string, l string) bool {
	return slices.ContainsFunc(labels, func(x string) bool { return strings.EqualFold(x, l) })
}
