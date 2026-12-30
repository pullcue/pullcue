// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

var catchingUp = diagram{
	name:  "catching-up",
	title: "Catching up after a stop",
	intro: "PullCue was stopped or unreachable and GitHub's webhooks failed. GitHub's own log says which repositories they came from. PullCue looks at what changed there, then tells each person and channel in one message, so that nobody is flooded.",
	covers: []string{
		"internal/catchup", "internal/queue", "docs/implementation.md#catching-up", "docs/implementation.md#late-notifications",
	},
	parts: []part{
		figure{
			height: lanesHeight - 26,
			alt:    "Six steps in PullCue, between GitHub above and the data store below: find the place in GitHub's log, read the log, note the repositories that missed a webhook, list the pull requests that changed in each, make a pass over each, and mark the repository as looked at.",
			draw: lanes{
				top:     "GitHub",
				topText: "keeps a log of every webhook for 3 days",
				band:    "PullCue",
				steps: []step{
					{title: "Find its place", text: "when the log was last read", below: []flow{in("a time")}},
					{title: "Read the log", text: "back to then, and 5 minutes more", above: []flow{in("each delivery and|whether it worked")}},
					{title: "Note where", text: "which repositories missed a webhook", below: []flow{out("where, and|since when"), out("log read|up to now")}},
					{title: "List the PRs", text: "updated since an hour before the first one missed", above: []flow{in("PRs that|changed")}, below: []flow{in("where, and|since when")}, apart: true},
					{title: "Look at each", text: "with a pass, as in diagram 2", above: []flow{in("state, checks,|workflow runs")}, below: []flow{out("queue|entries")}},
					{title: "Mark it", text: "or try again later if something failed", below: []flow{out("looked at")}},
				},
			}.draw,
		},
		heading("Then the queue worker tells what is late in one message"),
		figure{
			height: 290,
			alt:    "An entry whose event is less than 30 minutes old is sent as on any day. For later ones the worker waits for the rest, then sends each person one DM and each channel one message.",
			draw: func(d *drawing) {
				late := d.box(rect{left, 50, 330, 116}, inside, 0, "Did it happen more than 30 minutes ago?", "after an outage, counted from the first webhook its repository missed")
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
			{0, "When it runs", "Steps 1 to 3 run at startup and every 15 minutes. Steps 4 to 6 follow for one repository after another, a minute after the newest webhook it missed at the earliest, and are tried again on a timer of their own."},
			{0, "Present state only", "PullCue compares how things stand with its own records. What came and went meanwhile, such as a check that failed and has passed since, is told to nobody."},
			{0, "What PullCue still asks for again", "The webhooks about an installation, its repositories or its members, because they can say that something has gone. If there are none, it may ask for one other, which shows that GitHub reaches PullCue."},
			{0, "What it does not find", "What changed before GitHub's 3 days, what GitHub never logged, and some other cases that implementation.md lists, such as a check that fails more than an hour after the push."},
			{0, "When someone gets a second late message", "If more late news comes after the first message has gone, or if more than 30 PRs were waiting."},
			{0, "When Slack was the one down", "No webhook was missed. The entries waited in the queue, and the same rule for late messages applies."},
		},
	},
}
