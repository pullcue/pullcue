// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package installpages

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// markdownOnly holds the files that pullcue.dev publishes as markdown and not
// as a page, so docs/nav.json does not list them. The website's site.yaml has
// the same list.
var markdownOnly = map[string]bool{
	"installation/install": true, // the install guide for AI agents
}

// TestNav checks docs/nav.json, which gives the sidebar of each docs folder
// that pullcue.dev publishes: every page it lists is a file in the folder,
// once, and every Markdown file in the folder is listed, except those in
// markdownOnly.
func TestNav(t *testing.T) {
	root, err := Root()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "docs", "nav.json"))
	if err != nil {
		t.Fatal(err)
	}
	var nav map[string]struct {
		Title  string `json:"title"`
		Groups []struct {
			Title string   `json:"title"`
			Pages []string `json:"pages"`
		} `json:"groups"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&nav); err != nil {
		t.Fatalf("docs/nav.json: %v", err)
	}
	if len(nav) == 0 {
		t.Fatal("docs/nav.json lists no folders")
	}
	for folder, section := range nav {
		dir := filepath.Join(root, "docs", filepath.FromSlash(folder))
		if section.Title == "" {
			t.Errorf("docs/nav.json: %s has no title", folder)
		}
		listed := map[string]bool{}
		for _, g := range section.Groups {
			if g.Title == "" {
				t.Errorf("docs/nav.json: a group in %s has no title", folder)
			}
			for _, name := range g.Pages {
				if listed[name] {
					t.Errorf("docs/nav.json lists %s/%s twice", folder, name)
				}
				listed[name] = true
				if _, err := os.Stat(filepath.Join(dir, name+".md")); err != nil {
					t.Errorf("docs/nav.json lists %s/%s, but there is no docs/%s/%s.md", folder, name, folder, name)
				}
			}
		}
		files, err := filepath.Glob(filepath.Join(dir, "*.md"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			name := strings.TrimSuffix(filepath.Base(f), ".md")
			if markdownOnly[folder+"/"+name] {
				if listed[name] {
					t.Errorf("docs/nav.json lists %s/%s, which has no page on pullcue.dev", folder, name)
				}
				continue
			}
			if !listed[name] {
				t.Errorf("docs/%s/%s.md is not in docs/nav.json", folder, name)
			}
		}
	}
}
