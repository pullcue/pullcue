// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

// lanes is a figure of steps in a row, in PullCue, between something outside it
// above and the data store below. It works out where everything goes.
type lanes struct {
	// top is what is above, with a smaller text, and band the name of the row.
	top, topText string
	band         string
	steps        []step
}

// step is one box in the row, with its arrows to and from what is above and the
// data store below. Each side has two arrows at most.
type step struct {
	title, text string
	above       []flow
	below       []flow
	// apart leaves out the arrow from the step before.
	apart bool
}

// flow is an arrow between a step and a lane. in is true if it ends at the step.
type flow struct {
	in    bool
	label string
}

func in(label string) flow  { return flow{true, label} }
func out(label string) flow { return flow{false, label} }

const lanesHeight = 600

func (l lanes) draw(d *drawing) {
	const (
		laneHigh          = 64
		bandTop, bandHigh = 172, 200
		stepHigh          = 134
		storeTop          = 490
		inset             = 14
		gap               = 46
	)
	top := d.box(rect{left, margin, right - left, laneHigh}, outside, 0, l.top, l.topText)
	d.band(rect{left, bandTop, right - left, bandHigh}, l.band)
	store := d.box(rect{left, storeTop, right - left, laneHigh}, stored, 0, "Data store", "")

	n := len(l.steps)
	wide := (right - left - 2*inset - (n-1)*gap) / n
	var before rect
	for i, s := range l.steps {
		b := d.box(rect{left + inset + i*(wide+gap), bandTop + 48, wide, stepHigh}, inside, i+1, s.title, s.text)
		if i > 0 && !s.apart {
			d.arrow(point{before.right(), b.midY()}, point{b.x, b.midY()})
		}
		before = b
		d.flows(b, s.above, b.y, top.bottom(), (top.bottom()+bandTop)/2)
		d.flows(b, s.below, b.bottom(), store.y, (bandTop+bandHigh+store.y)/2)
	}
}

// flows draws the arrows between a step's edge and a lane's. One is at the step's
// middle with its label on the right. Two are at the thirds, with their labels on
// the outside.
func (d *drawing) flows(b rect, fs []flow, edge, lane, labelAt int) {
	for i, f := range fs {
		x, anchor, side := b.midX(), "start", 10
		if len(fs) == 2 {
			x = b.thirdX(i + 1)
			if i == 0 {
				anchor, side = "end", -10
			}
		}
		from, to := point{x, edge}, point{x, lane}
		if f.in {
			from, to = to, from
		}
		d.arrow(from, to)
		d.label(x+side, labelAt, anchor, f.label)
	}
}
