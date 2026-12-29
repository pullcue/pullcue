// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package installpages

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const sample = "# Title\n\nIntro.\n\n## One\n\n| Name | Value |\n|---|---|\n| `a` | First |\n| `b`, `c` | Second |\n\n" +
	"```sh\n# not a heading\n```\n\n### Inner\n\n```json\n{\"x\": 1}\n```\n\n## Two\n\nText.\n\n[link]: https://example.com/?q=1\n"

func TestParse(t *testing.T) {
	page := Page{Name: "sample.md", Text: sample}
	one := page.Section(t, "One")
	tables := one.Tables()
	if len(tables) != 1 {
		t.Fatalf("%d tables", len(tables))
	}
	tb := tables[0]
	if !reflect.DeepEqual(tb.Header, []string{"Name", "Value"}) || len(tb.Rows) != 2 {
		t.Fatalf("table %+v", tb)
	}
	if got := CodeSpans(tb.Rows[1][0]); !reflect.DeepEqual(got, []string{"b", "c"}) {
		t.Errorf("code spans %q", got)
	}
	if row, ok := tb.Row("`a`"); !ok || row[1] != "First" {
		t.Errorf("row %q, %v", row, ok)
	}
	if len(one.TablesHeaded("Name")) != 1 || len(one.TablesHeaded("Value")) != 0 || tb.Column("Value") != 1 {
		t.Error("tables by header")
	}
	// The section runs past the "# not a heading" line in the sh block and
	// takes in the deeper heading.
	if got := one.CodeBlocks("json"); !reflect.DeepEqual(got, []string{`{"x": 1}`}) {
		t.Errorf("json blocks %q", got)
	}
	if got := page.Section(t, "Two").Tables(); len(got) != 0 {
		t.Errorf("tables in Two: %+v", got)
	}
	if got := page.Reference(t, "link"); got != "https://example.com/?q=1" {
		t.Errorf("reference %q", got)
	}
	onlyPage, onlyCode := Differences([]string{"a", "b"}, []string{"b", "c"})
	if !reflect.DeepEqual(onlyPage, []string{"a"}) || !reflect.DeepEqual(onlyCode, []string{"c"}) {
		t.Errorf("differences %q %q", onlyPage, onlyCode)
	}
}

func TestRead(t *testing.T) {
	t.Chdir(t.TempDir())
	page := Read(t, "index.md")
	root, err := Root()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil || page.Text == "" || page.Path() != "docs/installation/index.md" {
		t.Errorf("root %s, %d bytes, path %s", root, len(page.Text), page.Path())
	}
}
