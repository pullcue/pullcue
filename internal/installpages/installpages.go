// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package installpages reads the install pages in docs/installation, for the
// tests that compare what a page says with what the code does. It finds the
// pages from its own source file, so a test may run in any directory, and it
// parses only what those tests need of Markdown: headings, tables, fenced
// code blocks, code spans and link references. Only tests import it.
package installpages

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Dir is the pages' directory, from the repository's root.
const Dir = "docs/installation"

// Page is one install page, or a section of one.
type Page struct {
	// Name is the page's file name, such as "slack-app.md".
	Name string
	// Text is the page's Markdown, or the section's.
	Text string
}

// Path is the page's path from the repository's root, for messages.
func (p Page) Path() string { return Dir + "/" + p.Name }

// Read reads the page with the given file name, and fails t if it cannot.
func Read(t testing.TB, name string) Page {
	t.Helper()
	root, err := Root()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(Dir), name))
	if err != nil {
		t.Fatalf("reading the install page %s/%s: %v", Dir, name, err)
	}
	return Page{Name: name, Text: string(data)}
}

// Root returns the repository's root: the nearest directory above this
// source file that holds go.mod.
func Root() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok || !filepath.IsAbs(file) {
		return "", errNoSource
	}
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		if parent := filepath.Dir(dir); parent == dir {
			return "", errNoSource
		}
	}
}

var errNoSource = errors.New("installpages: cannot find the repository from this package's source file; build the tests without -trimpath")

// heading returns the level and title of a Markdown heading line, or 0.
func heading(line string) (int, string) {
	level := len(line) - len(strings.TrimLeft(line, "#"))
	if level == 0 || level > 6 || !strings.HasPrefix(line[level:], " ") {
		return 0, ""
	}
	return level, strings.TrimSpace(line[level:])
}

// Section returns the part of the page under the first heading whose title
// is title, up to the next heading of the same or a higher level. It fails t
// if the page has no such heading.
func (p Page) Section(t testing.TB, title string) Page {
	t.Helper()
	lines := p.lines()
	fenced := fences(lines)
	for i, line := range lines {
		level, got := heading(line)
		if level == 0 || fenced[i] || got != title {
			continue
		}
		end := len(lines)
		for j := i + 1; j < len(lines); j++ {
			if l, _ := heading(lines[j]); l > 0 && l <= level && !fenced[j] {
				end = j
				break
			}
		}
		return Page{Name: p.Name, Text: strings.Join(lines[i+1:end], "\n")}
	}
	t.Fatalf("%s has no heading %q", p.Path(), title)
	return Page{}
}

func (p Page) lines() []string { return strings.Split(p.Text, "\n") }

// fences says which lines are a fenced code block's fences or contents.
func fences(lines []string) []bool {
	fenced := make([]bool, len(lines))
	in := false
	for i, line := range lines {
		switch {
		case !in && strings.HasPrefix(line, "```"):
			in, fenced[i] = true, true
		case in:
			fenced[i] = true
			in = line != "```"
		}
	}
	return fenced
}

// Table is a Markdown table: its header's cells and its rows' cells, each
// with the space around it trimmed.
type Table struct {
	Header []string
	Rows   [][]string
}

// Tables returns the page's tables, in order. A table is a line of cells,
// a line of dashes, and the lines of cells that follow it.
func (p Page) Tables() []Table {
	var tables []Table
	lines := p.lines()
	for i := 0; i+1 < len(lines); i++ {
		if !isRow(lines[i]) || !isDelimiter(lines[i+1]) {
			continue
		}
		tb := Table{Header: cells(lines[i])}
		i += 2
		for ; i < len(lines) && isRow(lines[i]); i++ {
			tb.Rows = append(tb.Rows, cells(lines[i]))
		}
		tables = append(tables, tb)
	}
	return tables
}

// TablesHeaded returns the page's tables whose first column is headed
// first.
func (p Page) TablesHeaded(first string) []Table {
	var tables []Table
	for _, tb := range p.Tables() {
		if len(tb.Header) > 0 && tb.Header[0] == first {
			tables = append(tables, tb)
		}
	}
	return tables
}

// Row returns the first row whose first cell is first.
func (tb Table) Row(first string) ([]string, bool) {
	for _, row := range tb.Rows {
		if len(row) > 0 && row[0] == first {
			return row, true
		}
	}
	return nil, false
}

// Column returns the index of the column headed name, or -1.
func (tb Table) Column(name string) int { return slices.Index(tb.Header, name) }

func isRow(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), "|") }

func isDelimiter(line string) bool {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") {
		return false
	}
	return strings.Trim(line, "|-: ") == ""
}

func cells(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	parts := strings.Split(line, "|")
	for i, c := range parts {
		parts[i] = strings.TrimSpace(c)
	}
	return parts
}

// CodeBlocks returns the contents of the page's fenced code blocks whose
// opening fence names lang, such as "json". An empty lang means blocks that
// name none.
func (p Page) CodeBlocks(lang string) []string {
	var blocks []string
	var block []string
	in, wanted := false, false
	for _, line := range p.lines() {
		switch {
		case !in && strings.HasPrefix(line, "```"):
			in, wanted, block = true, strings.TrimPrefix(line, "```") == lang, nil
		case in && line == "```":
			if wanted {
				blocks = append(blocks, strings.Join(block, "\n"))
			}
			in = false
		case in:
			block = append(block, line)
		}
	}
	return blocks
}

// Reference returns the address of the link reference definition labelled
// label, a line such as "[create]: https://…". It fails t if there is none.
func (p Page) Reference(t testing.TB, label string) string {
	t.Helper()
	prefix := "[" + label + "]: "
	for _, line := range p.lines() {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(rest)
		}
	}
	t.Fatalf("%s has no link reference [%s]", p.Path(), label)
	return ""
}

// CodeSpans returns the text of each `code span` in s, in order.
func CodeSpans(s string) []string {
	var spans []string
	for {
		_, rest, ok := strings.Cut(s, "`")
		if !ok {
			return spans
		}
		span, after, ok := strings.Cut(rest, "`")
		if !ok {
			return spans
		}
		spans = append(spans, span)
		s = after
	}
}

// Differences compares what a page lists with what the code has, ignoring
// order. It returns what only the page has and what only the code has, each
// in its own order.
func Differences(page, code []string) (onlyPage, onlyCode []string) {
	for _, s := range page {
		if !slices.Contains(code, s) {
			onlyPage = append(onlyPage, s)
		}
	}
	for _, s := range code {
		if !slices.Contains(page, s) {
			onlyCode = append(onlyCode, s)
		}
	}
	return onlyPage, onlyCode
}
