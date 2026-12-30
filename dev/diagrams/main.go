// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Command diagrams draws the diagrams of how PullCue's data flows. It is for
// development only and is never shipped.
//
// Each diagram is one Go file here, such as datastore.go. Edit that, then run this
// from the repository root:
//
//	go run ./dev/diagrams
//
// It writes docs/diagrams: index.html, which has every diagram and opens in a
// browser from the disk, and README.md with an SVG file for each figure, for
// reading on GitHub. A test fails if what is there differs from the sources.
//
// It refuses to draw text that does not fit its box, or labels that overlap.
package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// outDir is where the files go, from the repository root.
const outDir = "docs/diagrams"

// diagrams are in the order they are shown. The numbers in the titles, and in the
// boxes of the overview, follow it.
var diagrams = []diagram{overview, githubToQueue, queueToSlack, dataStore, fromSlack, askingGitHub}

// diagram is one diagram, with what is written around it.
type diagram struct {
	// name is the diagram's in file names and links.
	name  string
	title string
	intro string
	// covers are the packages and the sections of the docs that the diagram shows.
	// Whoever changes one of them looks at the diagram again.
	covers []string
	parts  []part
}

// part is a piece of a diagram: a figure, notes, a table or a heading.
type part interface{}

type heading string

// figure is a drawing. alt says in words what it shows.
type figure struct {
	height int
	alt    string
	draw   func(*drawing)
}

// note is a title and a sentence or two. A number other than 0 is the diagram's
// that the note is about.
type note struct {
	number      int
	title, text string
}

type notes []note

// table is rows of cells. The first cell of a row names it.
type table struct {
	head []string
	rows [][]string
}

// generate gives the content of every file, by its name in outDir.
func generate() (map[string][]byte, error) {
	files := map[string][]byte{}
	drawn := map[string]string{}
	var errs []error
	for _, d := range diagrams {
		n := 0
		for i, p := range d.parts {
			f, ok := p.(figure)
			if !ok {
				continue
			}
			n++
			g := newDrawing(f.height)
			f.draw(g)
			g.check()
			for _, p := range g.problems {
				errs = append(errs, fmt.Errorf("%s, figure %d: %s", d.name, n, p))
			}
			svg := g.svg(f.alt)
			files[figureFile(d, i)] = []byte(svg)
			drawn[figureFile(d, i)] = svg
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	page, err := htmlPage(drawn)
	if err != nil {
		return nil, err
	}
	files["index.html"], files["README.md"] = page, readme()
	return files, nil
}

// figureFile names the file of the figure that is the part i of a diagram: the
// diagram's name, with a number from the second figure on.
func figureFile(d diagram, i int) string {
	n := 0
	for _, p := range d.parts[:i+1] {
		if _, ok := p.(figure); ok {
			n++
		}
	}
	if n == 1 {
		return d.name + ".svg"
	}
	return fmt.Sprintf("%s-%d.svg", d.name, n)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if _, err := os.Stat("go.mod"); err != nil {
		return errors.New("run this from the repository root")
	}
	files, err := generate()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	old, err := filepath.Glob(filepath.Join(outDir, "*.svg"))
	if err != nil {
		return err
	}
	for _, path := range old {
		if _, still := files[filepath.Base(path)]; still {
			continue
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		path := filepath.Join(outDir, name)
		if err := os.WriteFile(path, files[name], 0o644); err != nil {
			return err
		}
		fmt.Println(path)
	}
	return nil
}
