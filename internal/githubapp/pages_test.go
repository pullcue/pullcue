package githubapp

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/pullcue/pullcue/internal/installpages"
)

// githubNames are GitHub's own names, on its registration form, for the
// permissions the spec uses, and whether each is a repository or an
// organization permission. A permission added to the spec needs a line here.
var githubNames = map[string]struct{ name, kind string }{
	"actions":       {"Actions", "repository"},
	"checks":        {"Checks", "repository"},
	"statuses":      {"Commit statuses", "repository"},
	"issues":        {"Issues", "repository"},
	"metadata":      {"Metadata", "repository"},
	"pull_requests": {"Pull requests", "repository"},
	"members":       {"Members", "organization"},
}

// githubLevels are GitHub's names for the levels the pages use.
var githubLevels = map[string]string{"Read-only": "read", "Read and write": "write"}

// specPermission returns GitHub's name and kind for one of the spec's
// permissions, and fails t if this test does not know it.
func specPermission(t *testing.T, perm string) (name, kind string) {
	t.Helper()
	n, ok := githubNames[perm]
	if !ok {
		t.Fatalf("githubapp.CurrentSpec has the permission %s, which this test cannot name as GitHub does: add it to githubNames", perm)
	}
	return n.name, n.kind
}

// eventName is GitHub's name for a webhook event on its registration form:
// check_run is "Check run".
func eventName(event string) string {
	s := strings.ReplaceAll(event, "_", " ")
	return strings.ToUpper(s[:1]) + s[1:]
}

// The permission table on github-app.md lists the spec's permissions, no
// more and no fewer.
func TestGitHubAppPagePermissions(t *testing.T) {
	page := installpages.Read(t, "github-app.md")
	tables := page.Section(t, "What the app can see").TablesHeaded("Permission")
	if len(tables) != 1 {
		t.Fatalf("%s has %d tables headed Permission under \"What the app can see\", want 1", page.Path(), len(tables))
	}
	var listed, want []string
	for _, row := range tables[0].Rows {
		listed = append(listed, row[0])
	}
	for perm := range CurrentSpec().Permissions {
		name, kind := specPermission(t, perm)
		if kind == "organization" {
			name += " (organization)"
		}
		want = append(want, name)
	}
	slices.Sort(want)
	onlyPage, onlyCode := installpages.Differences(listed, want)
	for _, p := range onlyPage {
		t.Errorf("%s's permission table lists %q, and githubapp.CurrentSpec has no such permission", page.Path(), p)
	}
	for _, p := range onlyCode {
		t.Errorf("githubapp.CurrentSpec has the permission GitHub calls %q, and %s's permission table does not list it", p, page.Path())
	}
}

// The permission and event rows of github-app-manual.md's field table name
// the spec's permissions, at the spec's levels, and the spec's events.
func TestGitHubAppManualPage(t *testing.T) {
	page := installpages.Read(t, "github-app-manual.md")
	tables := page.TablesHeaded("Field")
	if len(tables) != 1 {
		t.Fatalf("%s has %d tables headed Field, want 1", page.Path(), len(tables))
	}
	spec := CurrentSpec()
	for _, kind := range []string{"repository", "organization"} {
		field := strings.ToUpper(kind[:1]) + kind[1:] + " permissions"
		var want []string
		for perm, level := range spec.Permissions {
			if name, k := specPermission(t, perm); k == kind {
				want = append(want, name+": "+level)
			}
		}
		slices.Sort(want)
		listed := manualPermissions(t, page, tables[0], field)
		onlyPage, onlyCode := installpages.Differences(listed, want)
		for _, p := range onlyPage {
			t.Errorf("%s's row %q gives %s, and githubapp.CurrentSpec does not ask for that", page.Path(), field, p)
		}
		for _, p := range onlyCode {
			t.Errorf("githubapp.CurrentSpec asks for %s, and %s's row %q does not give it", p, page.Path(), field)
		}
	}

	// The rows the registration link fills in from constants give the same
	// values, and the setup address is PullCue's path for it.
	for field, want := range map[string]string{
		"Description":  "`" + Description + "`",
		"Homepage URL": "`" + Homepage + "`",
		"Setup URL":    "Your address followed by `" + InstalledPath + "`",
	} {
		row, ok := tables[0].Row(field)
		if !ok {
			t.Errorf("%s's field table has no row %q", page.Path(), field)
		} else if row[1] != want {
			t.Errorf("%s's row %q is %q, want %q", page.Path(), field, row[1], want)
		}
	}

	const field = "Subscribe to events"
	row, ok := tables[0].Row(field)
	if !ok {
		t.Fatalf("%s's field table has no row %q", page.Path(), field)
	}
	var want []string
	for _, e := range spec.Events {
		want = append(want, eventName(e))
	}
	onlyPage, onlyCode := installpages.Differences(strings.Split(row[1], ", "), want)
	for _, e := range onlyPage {
		t.Errorf("%s's row %q lists %q, and githubapp.CurrentSpec has no such event", page.Path(), field, e)
	}
	for _, e := range onlyCode {
		t.Errorf("githubapp.CurrentSpec has the event GitHub calls %q, and %s's row %q does not list it", e, page.Path(), field)
	}
}

// manualPermissions reads a permission row of the manual page's field
// table, such as "Read-only for each of: Actions, Checks", as "Actions: read"
// and "Checks: read".
func manualPermissions(t *testing.T, page installpages.Page, tb installpages.Table, field string) []string {
	t.Helper()
	row, ok := tb.Row(field)
	if !ok {
		t.Fatalf("%s's field table has no row %q", page.Path(), field)
	}
	levelName, list, ok := strings.Cut(row[1], " for ")
	level, known := githubLevels[levelName]
	if !ok || !known {
		t.Fatalf("%s's row %q does not start with a level this test knows, such as \"Read-only for\": %q", page.Path(), field, row[1])
	}
	list = strings.TrimPrefix(list, "each of: ")
	var perms []string
	for _, name := range strings.Split(list, ", ") {
		perms = append(perms, fmt.Sprintf("%s: %s", name, level))
	}
	return perms
}
