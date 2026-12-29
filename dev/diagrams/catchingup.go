// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

var catchingUp = diagram{
	name:  "catching-up",
	title: "Catching up after a stop",
	intro: "PullCue was stopped or unreachable and GitHub's webhooks failed. It gets them back from GitHub's own log, then tells each person and channel in one message, so that nobody is flooded.",
	covers: []string{
		"internal/catchup", "internal/queue", "docs/implementation.md#catching-up", "docs/implementation.md#late-notifications",
	},
	parts: []part{
		figure{
			height: lanesHeight - 26,
			alt:    "Five steps in PullCue, between GitHub above and the data store below: find the place in GitHub's log, read the log, pick the failures, ask for them again, and handle each webhook as it arrives.",
			draw: lanes{
				top:     "GitHub",
				topText: "keeps a log of every webhook for 3 days",
				band:    "PullCue: at startup and every 15 minutes",
				steps: []step{
					{title: "Find its place", text: "when the log was last read", below: []flow{in("a time")}},
					{title: "Read the log", text: "back to then, and 5 minutes more", above: []flow{in("each delivery and|whether it worked")}},
					{title: "Pick the failures", text: "those that never got through", below: []flow{out("a note for each one|still to come")}},
					{title: "Ask again", text: "oldest first", above: []flow{out("“send this one again”")}, below: []flow{out("log read|up to now")}},
					{title: "Handle it", text: "as in diagram 2", above: []flow{in("the same|webhook")}, below: []flow{out("queue|entries"), out("clears|its note")}, apart: true},
				},
			}.draw,
		},
		heading("Then the queue worker tells what is late in one message"),
		figure{
			height: 290,
			alt:    "An entry whose event is less than 30 minutes old is sent as on any day. For later ones the worker waits for the rest, then sends each person one DM and each channel one message.",
			draw: func(d *drawing) {
				late := d.box(rect{left, 50, 330, 116}, inside, 0, "Did it happen more than 30 minutes ago?", "counted from GitHub's first try at the webhook")
				usual := d.box(rect{left, 218, 330, 52}, plain, 0, "Sent as on any day", "")
				wait := d.box(rect{490, 50, 330, 116}, inside, 0, "Wait for the rest", "until no more late news has come for 2 minutes, and for 10 minutes at most")
				person := d.box(rect{960, 20, 420, 84}, good, 0, "A person gets one DM", "The usual one, marked late, for one thing. A list with a line for each PR for several.")
				channel := d.box(rect{960, 126, 420, 84}, good, 0, "A channel gets one message", "The same, after the icons and reactions of earlier posts are brought up to date.")

				d.arrow(point{late.right(), late.midY()}, point{wait.x, wait.midY()})
				d.above(late, wait, late.midY(), "yes, it is late")
				d.arrow(point{late.midX(), late.bottom()}, point{usual.midX(), usual.y})
				d.label(late.midX()+10, (late.bottom()+usual.y)/2, "start", "no")
				const fork = 890
				d.line(point{wait.right(), wait.midY()}, point{fork, wait.midY()})
				d.line(point{fork, person.midY()}, point{fork, channel.midY()})
				d.arrow(point{fork, person.midY()}, point{person.x, person.midY()})
				d.arrow(point{fork, channel.midY()}, point{channel.x, channel.midY()})
			},
		},
		notes{
			{0, "What cannot be recovered", "Webhooks older than GitHub's 3 days, those GitHub never logged, and any that still fail 24 hours after PullCue first asked for them."},
			{0, "When someone gets a second late message", "If more late news comes after the first message has gone, or if more than 30 PRs were waiting."},
			{0, "When Slack was the one down", "No webhook was missed. The entries waited in the queue, and the same rule for late messages applies."},
		},
	},
}
