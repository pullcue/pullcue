// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"html"
	"strings"
)

// The size of the drawings. Every figure is as wide as the others, so that their
// text is the same size on the page.
const (
	figureWidth = 1400
	margin      = 20
	left        = margin
	right       = figureWidth - margin
)

// The sizes of text, and the heights of its lines.
const (
	titleSize, titleLine = 17, 23
	smallSize, smallLine = 15, 20
	boxPadding           = 10
	badgeSize, badgeGap  = 20, 8
)

const (
	ink    = "#211d2d"
	muted  = "#625d68"
	paper  = "#f8f3eb"
	accent = "#a9361f"
	arrows = "#6f6878"
)

// A kind says what a box stands for, and so how it looks.
type kind int

const (
	inside  kind = iota // a part of PullCue
	outside             // something PullCue talks to: GitHub, Slack, a browser
	stored              // the data store, or a record in it
	good                // a result that is wanted
	bad                 // a result that is not
	plain               // any other box
)

func (k kind) style() string {
	switch k {
	case outside:
		return `fill="#ebe3d6" stroke="#a89d8c" stroke-width="1.5"`
	case stored:
		return `fill="#ffffff" stroke="` + ink + `" stroke-width="1.5" stroke-dasharray="4 3"`
	case good:
		return `fill="#eef3ea" stroke="#6c8a5c" stroke-width="1.5"`
	case bad:
		return `fill="#fbebe6" stroke="` + accent + `" stroke-width="1.5"`
	case plain:
		return `fill="#ffffff" stroke="#d8d0c7" stroke-width="1.5"`
	}
	return `fill="#ffffff" stroke="#d84d2c" stroke-width="1.5"`
}

type point struct{ x, y int }

type rect struct{ x, y, w, h int }

func (r rect) midX() int   { return r.x + r.w/2 }
func (r rect) midY() int   { return r.y + r.h/2 }
func (r rect) right() int  { return r.x + r.w }
func (r rect) bottom() int { return r.y + r.h }

// thirdX and thirdY give the point one or two thirds along an edge, for the two
// arrows of a pair.
func (r rect) thirdX(i int) int { return r.x + r.w*i/3 }
func (r rect) thirdY(i int) int { return r.y + r.h*i/3 }

func (r rect) overlaps(o rect) bool {
	return r.x < o.right() && o.x < r.right() && r.y < o.bottom() && o.y < r.bottom()
}

// drawing collects the parts of one figure. The first drawn is at the back.
type drawing struct {
	height int
	bands  strings.Builder
	lines  strings.Builder
	front  strings.Builder

	boxes    []rect
	labels   []placed
	segments []rect
	// problems are what a reader would see as a fault, such as text that does not
	// fit. The generator refuses a drawing that has any.
	problems []string
}

// placed is a label and where it is.
type placed struct {
	rect
	text string
}

func newDrawing(height int) *drawing { return &drawing{height: height} }

func (d *drawing) problem(format string, args ...any) {
	d.problems = append(d.problems, fmt.Sprintf(format, args...))
}

// width is how wide a line of text is.
func width(s string, size int, bold bool) int {
	table := &regularWidths
	if bold {
		table = &boldWidths
	}
	total := 0
	for _, r := range s {
		switch {
		case r >= ' ' && r <= '~':
			total += table[r-' ']
		case r == '’':
			total += 278
		default:
			// The curly double quotes are the widest of what else is used.
			total += 500
		}
	}
	return (total*size + 999) / 1000
}

// wrap breaks text into lines that are at most limit wide.
func wrap(s string, size int, bold bool, limit int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(s) {
		longer := strings.TrimSpace(line + " " + word)
		if line != "" && width(longer, size, bold) > limit {
			lines = append(lines, line)
			longer = word
		}
		line = longer
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

// write puts a line of text at a point of its baseline. anchor is SVG's
// text-anchor.
func (d *drawing) write(x, y int, anchor string, size int, bold bool, color, s string) {
	weight := ""
	if bold {
		weight = ` font-weight="700"`
	}
	fmt.Fprintf(&d.front, `<text x="%d" y="%d" text-anchor="%s" font-size="%d"%s fill="%s">%s</text>`+"\n",
		x, y, anchor, size, weight, color, html.EscapeString(s))
}

// band draws the area that holds the parts of PullCue, with its name in the
// corner.
func (d *drawing) band(r rect, name string) {
	fmt.Fprintf(&d.bands, `<rect x="%d" y="%d" width="%d" height="%d" rx="14" fill="#f1e9de" stroke="#b3a796" stroke-width="1.5" stroke-dasharray="6 5"/>`+"\n", r.x, r.y, r.w, r.h)
	d.write(r.x+14, r.y+24, "start", smallSize, true, accent, name)
	d.labels = append(d.labels, placed{rect{r.x + 14, r.y + 10, width(name, smallSize, true), 18}, name})
}

// box draws a box with a title and, under it, a smaller text. A number other than
// 0 goes before the title. It returns the box's place, for arrows.
func (d *drawing) box(r rect, k kind, number int, title, text string) rect {
	fmt.Fprintf(&d.front, `<rect x="%d" y="%d" width="%d" height="%d" rx="10" %s/>`+"\n", r.x, r.y, r.w, r.h, k.style())
	room := r.w - 2*boxPadding
	badge := 0
	if number > 0 {
		badge = badgeSize + badgeGap
	}
	titles := wrap(title, titleSize, true, room-2*badge)
	texts := wrap(text, smallSize, false, room)
	high := len(titles)*titleLine + len(texts)*smallLine
	if high > r.h-boxPadding {
		d.problem("the text of the box %q needs a height of %d, and the box has %d", title, high+boxPadding, r.h)
	}
	y := r.y + (r.h-high)/2
	for i, line := range titles {
		wide := width(line, titleSize, true)
		if wide+badge > room {
			d.problem("a word in the title of the box %q is wider than the box", title)
		}
		x := r.midX()
		if i == 0 && number > 0 {
			start := x - (wide+badge)/2
			fmt.Fprintf(&d.front, `<circle cx="%d" cy="%d" r="%d" fill="%s"/>`+"\n", start+badgeSize/2, y+11, badgeSize/2, ink)
			d.write(start+badgeSize/2, y+15, "middle", 12, true, "#ffffff", fmt.Sprint(number))
			x += badge / 2
		}
		d.write(x, y+17, "middle", titleSize, true, ink, line)
		y += titleLine
	}
	for _, line := range texts {
		if width(line, smallSize, false) > room {
			d.problem("a word in the text of the box %q is wider than the box", title)
		}
		d.write(r.midX(), y+15, "middle", smallSize, false, muted, line)
		y += smallLine
	}
	for _, b := range d.boxes {
		if b.overlaps(r) {
			d.problem("the box %q is over another box", title)
		}
	}
	d.boxes = append(d.boxes, r)
	return r
}

// arrow draws a line through points, with a head at the last. Each stretch is
// horizontal or vertical.
func (d *drawing) arrow(points ...point) {
	n := len(points)
	from, tip := points[n-2], points[n-1]
	const long, half = 9, 5
	end, head := tip, ""
	switch {
	case tip.x > from.x:
		end.x -= long
		head = fmt.Sprintf("%d,%d %d,%d %d,%d", tip.x, tip.y, end.x, tip.y-half, end.x, tip.y+half)
	case tip.x < from.x:
		end.x += long
		head = fmt.Sprintf("%d,%d %d,%d %d,%d", tip.x, tip.y, end.x, tip.y-half, end.x, tip.y+half)
	case tip.y > from.y:
		end.y -= long
		head = fmt.Sprintf("%d,%d %d,%d %d,%d", tip.x, tip.y, tip.x-half, end.y, tip.x+half, end.y)
	default:
		end.y += long
		head = fmt.Sprintf("%d,%d %d,%d %d,%d", tip.x, tip.y, tip.x-half, end.y, tip.x+half, end.y)
	}
	d.line(append(points[:n-1:n-1], end)...)
	fmt.Fprintf(&d.lines, `<polygon points="%s" fill="%s"/>`+"\n", head, arrows)
}

// line draws a line through points, without a head.
func (d *drawing) line(points ...point) {
	var at []string
	for i, p := range points {
		at = append(at, fmt.Sprintf("%d,%d", p.x, p.y))
		if i == 0 {
			continue
		}
		q := points[i-1]
		if p.x != q.x && p.y != q.y {
			d.problem("the line from %v to %v is slanted", q, p)
		}
		d.segments = append(d.segments, rect{min(p.x, q.x) - 2, min(p.y, q.y) - 2, abs(p.x-q.x) + 4, abs(p.y-q.y) + 4})
	}
	fmt.Fprintf(&d.lines, `<polyline points="%s" fill="none" stroke="%s" stroke-width="2"/>`+"\n", strings.Join(at, " "), arrows)
}

func abs(n int) int { return max(n, -n) }

// label writes the text of an arrow, whose lines "|" separates. x is its left
// edge, its middle or its right edge, as anchor says, and y its middle.
func (d *drawing) label(x, y int, anchor, text string) {
	lines := strings.Split(text, "|")
	wide := 0
	for _, l := range lines {
		wide = max(wide, width(l, smallSize, false))
	}
	r := rect{x, y - len(lines)*smallLine/2, wide, len(lines) * smallLine}
	switch anchor {
	case "middle":
		r.x -= wide / 2
	case "end":
		r.x -= wide
	}
	for i, l := range lines {
		d.write(x, r.y+15+i*smallLine, anchor, smallSize, false, ink, l)
	}
	d.labels = append(d.labels, placed{r, strings.Join(lines, " ")})
}

// above and below label a horizontal arrow at y, between two boxes.
func (d *drawing) above(a, b rect, y int, text string) {
	d.label((a.right()+b.x)/2, y-6-smallLine*(1+strings.Count(text, "|"))/2, "middle", text)
}

func (d *drawing) below(a, b rect, y int, text string) {
	d.label((a.right()+b.x)/2, y+6+smallLine*(1+strings.Count(text, "|"))/2, "middle", text)
}

// pair draws the two arrows between two boxes that are side by side, of the same
// height or with a the shorter: the upper one to the right and the lower one to
// the left, each with its label. by is the box whose thirds they are at.
func (d *drawing) pair(a, b, by rect, toRight, toLeft string) {
	up, down := by.thirdY(1), by.thirdY(2)
	d.arrow(point{a.right(), up}, point{b.x, up})
	d.arrow(point{b.x, down}, point{a.right(), down})
	d.above(a, b, up, toRight)
	d.below(a, b, down, toLeft)
}

// check looks for what overlaps or is outside the drawing. It is called once
// everything is drawn.
func (d *drawing) check() {
	page := rect{0, 0, figureWidth, d.height}
	inPage := func(r rect) bool {
		return r.x >= page.x && r.y >= page.y && r.right() <= page.right() && r.bottom() <= page.bottom()
	}
	for _, b := range d.boxes {
		if !inPage(b) {
			d.problem("the box at %d,%d is outside the drawing", b.x, b.y)
		}
	}
	for i, l := range d.labels {
		if !inPage(l.rect) {
			d.problem("the label %q is outside the drawing", l.text)
		}
		for _, o := range d.labels[:i] {
			if l.overlaps(o.rect) {
				d.problem("the labels %q and %q overlap", o.text, l.text)
			}
		}
		for _, b := range d.boxes {
			if l.overlaps(b) {
				d.problem("the label %q is over the box at %d,%d", l.text, b.x, b.y)
			}
		}
		for _, s := range d.segments {
			if l.overlaps(s) {
				d.problem("the label %q is over an arrow", l.text)
			}
		}
	}
}

// svg gives the drawing as an SVG document. alt is what a screen reader says.
func (d *drawing) svg(alt string) string {
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" role="img" aria-label="%s" font-family="Helvetica, Arial, 'Liberation Sans', sans-serif">
<rect width="%d" height="%d" fill="%s"/>
%s%s%s</svg>
`, figureWidth, d.height, html.EscapeString(alt), figureWidth, d.height, paper, d.bands.String(), d.lines.String(), d.front.String())
}
