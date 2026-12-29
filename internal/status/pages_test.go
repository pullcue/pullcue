// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package status

import (
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/installpages"
)

// The table of problems on alerts.md has a row for every problem there is an
// alert for, and no other, with the alert's own title and level.
func TestAlertsPageProblems(t *testing.T) {
	page := installpages.Read(t, "alerts.md")
	tables := page.Section(t, "What is reported").TablesHeaded("Alert")
	if len(tables) != 1 {
		t.Fatalf("%s has %d tables headed Alert under \"What is reported\", want 1", page.Path(), len(tables))
	}
	table := tables[0]
	level, log := table.Column("Level"), table.Column("In the log")
	if level < 0 || log < 0 {
		t.Fatalf("%s's table of problems has the columns %q, want Level and \"In the log\" among them", page.Path(), table.Header)
	}

	type told struct{ title, level string }
	inCode := map[string]told{socketKind.key: {socketKind.title, string(socketKind.level)}}
	for _, k := range kinds {
		inCode[k.key] = told{k.title, string(k.level)}
	}
	var listed []string
	for _, row := range table.Rows {
		keys := installpages.CodeSpans(row[log])
		if len(keys) != 1 {
			t.Fatalf("%s's table of problems has a row this test cannot read: %q", page.Path(), row)
		}
		if slices.Contains(listed, keys[0]) {
			t.Errorf("%s's table of problems lists %s more than once", page.Path(), keys[0])
		}
		listed = append(listed, keys[0])
		if want, ok := inCode[keys[0]]; ok && (told{row[0], row[level]}) != want {
			t.Errorf("%s says the alert %s is %q at the level %q, and status has %q at the level %q",
				page.Path(), keys[0], row[0], row[level], want.title, want.level)
		}
	}
	onlyPage, onlyCode := installpages.Differences(listed, AlertKeys())
	for _, k := range onlyPage {
		t.Errorf("%s's table of problems lists %s, and status has no such problem", page.Path(), k)
	}
	for _, k := range onlyCode {
		t.Errorf("status has the problem %s, and %s's table of problems does not list it", k, page.Path())
	}
}

// The table on status-page.md has a row for every row the status page
// draws, and no other, in the page's order.
func TestStatusPageRows(t *testing.T) {
	page := installpages.Read(t, "status-page.md")
	tables := page.Section(t, "What the page shows").TablesHeaded("Row")
	if len(tables) != 1 {
		t.Fatalf("%s has %d tables headed Row under \"What the page shows\", want 1", page.Path(), len(tables))
	}
	var listed, drawn []string
	for _, row := range tables[0].Rows {
		listed = append(listed, row[0])
	}
	for _, r := range view(Facts{}, Copy{}, time.Now()).Rows() {
		drawn = append(drawn, r.Name)
	}
	if !slices.Equal(listed, drawn) {
		t.Errorf("%s's table lists the rows %q, and the status page draws %q", page.Path(), listed, drawn)
	}
}
