// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package rules

import (
	"testing"

	"github.com/pullcue/pullcue/internal/records"
)

func TestMatch(t *testing.T) {
	repos := []records.RuleRepository{{ID: 100, Name: "acme/api"}, {ID: 101, Name: "acme/web"}}
	team := &records.RuleTeam{ID: 9, Name: "acme/payments"}
	pr := func(repo records.RepositoryID, teams []records.TeamID, labels ...string) records.PullRequest {
		return records.PullRequest{
			Ref:    records.PRRef{Installation: 7, Repository: repo, Number: 5},
			Teams:  teams,
			Labels: labels,
		}
	}
	tests := []struct {
		name string
		rule records.Rule
		pr   records.PullRequest
		want bool
	}{
		{"repository only", records.Rule{Repositories: repos}, pr(100, nil), true},
		{"second repository", records.Rule{Repositories: repos}, pr(101, nil), true},
		{"other repository", records.Rule{Repositories: repos}, pr(200, []records.TeamID{9}, "frontend"), false},
		{"no repositories", records.Rule{}, pr(100, nil), false},
		{"team requested", records.Rule{Repositories: repos, Team: team}, pr(100, []records.TeamID{9}), true},
		{"team among others", records.Rule{Repositories: repos, Team: team}, pr(100, []records.TeamID{3, 9, 12}), true},
		{"team never requested", records.Rule{Repositories: repos, Team: team}, pr(100, nil), false},
		{"another team requested", records.Rule{Repositories: repos, Team: team}, pr(100, []records.TeamID{10}), false},
		{"required label", records.Rule{Repositories: repos, RequireLabels: []string{"frontend"}}, pr(100, nil, "frontend"), true},
		{"required label in another case", records.Rule{Repositories: repos, RequireLabels: []string{"Frontend"}}, pr(100, nil, "FRONTEND"), true},
		{"required label missing", records.Rule{Repositories: repos, RequireLabels: []string{"frontend"}}, pr(100, nil, "backend"), false},
		{"one of two required labels", records.Rule{Repositories: repos, RequireLabels: []string{"frontend", "urgent"}}, pr(100, nil, "frontend"), false},
		{"both required labels", records.Rule{Repositories: repos, RequireLabels: []string{"frontend", "urgent"}}, pr(100, nil, "urgent", "x", "frontend"), true},
		{"excluded label absent", records.Rule{Repositories: repos, ExcludeLabels: []string{"wip"}}, pr(100, nil, "frontend"), true},
		{"excluded label present", records.Rule{Repositories: repos, ExcludeLabels: []string{"wip"}}, pr(100, nil, "frontend", "wip"), false},
		{"excluded label in another case", records.Rule{Repositories: repos, ExcludeLabels: []string{"WIP"}}, pr(100, nil, "wip"), false},
		{"everything", records.Rule{Repositories: repos, Team: team, RequireLabels: []string{"frontend"}, ExcludeLabels: []string{"wip"}},
			pr(101, []records.TeamID{9}, "frontend"), true},
		{"everything but the team", records.Rule{Repositories: repos, Team: team, RequireLabels: []string{"frontend"}, ExcludeLabels: []string{"wip"}},
			pr(101, nil, "frontend"), false},
		{"everything and an excluded label", records.Rule{Repositories: repos, Team: team, RequireLabels: []string{"frontend"}, ExcludeLabels: []string{"wip"}},
			pr(101, []records.TeamID{9}, "frontend", "wip"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Match(tt.rule, tt.pr); got != tt.want {
				t.Errorf("Match = %v, want %v", got, tt.want)
			}
		})
	}
}
