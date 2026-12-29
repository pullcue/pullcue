// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const root = "../.."

// TestUpToDate checks that docs/diagrams is what the sources give, with nothing
// left over.
func TestUpToDate(t *testing.T) {
	files, err := generate()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(root, outDir, name))
		if err != nil {
			t.Error(err)
		} else if !bytes.Equal(got, want) {
			t.Errorf("%s/%s is not what dev/diagrams gives", outDir, name)
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, outDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if _, ok := files[e.Name()]; !ok {
			t.Errorf("%s/%s belongs to no diagram", outDir, e.Name())
		}
	}
	if t.Failed() {
		t.Log("run: go run ./dev/diagrams")
	}
}

// TestCovers checks that what the diagrams say they show is there, so that a
// package or a section that is renamed is renamed here too.
func TestCovers(t *testing.T) {
	for _, d := range diagrams {
		if len(d.covers) == 0 {
			t.Errorf("%s does not say what it covers", d.name)
		}
		for _, c := range d.covers {
			path, section, _ := strings.Cut(c, "#")
			if section == "" {
				if _, err := os.Stat(filepath.Join(root, path)); err != nil {
					t.Errorf("%s covers %s: %v", d.name, c, err)
				}
				continue
			}
			text, err := os.ReadFile(filepath.Join(root, path))
			if err != nil {
				t.Errorf("%s covers %s: %v", d.name, c, err)
			} else if !hasSection(string(text), section) {
				t.Errorf("%s covers %s, which has no such section", d.name, c)
			}
		}
	}
}

var (
	headingLine = regexp.MustCompile(`(?m)^#+ (.+)$`)
	notInAnchor = regexp.MustCompile(`[^a-z0-9 _-]`)
)

// hasSection says whether a Markdown text has a heading with the anchor that
// GitHub gives it.
func hasSection(text, anchor string) bool {
	for _, m := range headingLine.FindAllStringSubmatch(text, -1) {
		if strings.ReplaceAll(notInAnchor.ReplaceAllString(strings.ToLower(m[1]), ""), " ", "-") == anchor {
			return true
		}
	}
	return false
}

// TestCheck checks that a drawing with faults is refused.
func TestCheck(t *testing.T) {
	for name, draw := range map[string]func(*drawing){
		"a text too long for its box": func(d *drawing) {
			d.box(rect{20, 20, 100, 50}, inside, 0, "Title", "a text that needs many more lines than there are")
		},
		"two boxes in one place": func(d *drawing) {
			d.box(rect{20, 20, 100, 50}, inside, 0, "One", "")
			d.box(rect{60, 40, 100, 50}, inside, 0, "Two", "")
		},
		"two labels in one place": func(d *drawing) {
			d.label(50, 50, "start", "one label")
			d.label(60, 55, "start", "another")
		},
		"a label on an arrow": func(d *drawing) {
			d.arrow(point{20, 50}, point{200, 50})
			d.label(100, 50, "middle", "webhook")
		},
		"a slanted line": func(d *drawing) { d.line(point{20, 20}, point{50, 60}) },
		"a box outside":  func(d *drawing) { d.box(rect{20, 160, 100, 50}, inside, 0, "Low", "") },
	} {
		d := newDrawing(200)
		draw(d)
		d.check()
		if len(d.problems) == 0 {
			t.Errorf("%s is not noticed", name)
		}
	}
}
