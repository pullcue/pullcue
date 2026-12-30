// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

var askingGitHub = diagram{
	name:  "asking-github",
	title: "Asking GitHub what changed",
	intro: "A webhook can be lost, and none arrives while PullCue is stopped. So every 5 minutes PullCue asks GitHub which pull requests changed, and looks at those that differ from its own records. That is called a round. After an outage, each person and channel gets one message, so that nobody is flooded.",
	covers: []string{
		"internal/poll", "internal/catchup", "internal/queue", "docs/implementation.md#asking-github-what-changed", "docs/implementation.md#late-notifications",
	},
	parts: []part{
		figure{
			height: lanesHeight - 26,
			alt:    "Six steps in PullCue, between GitHub above and the data store below: claim the round, ask GitHub which pull requests changed, compare them with the records, make a pass over each that differs, ask for the workflow runs after a merge, and note that the round has finished.",
			draw: lanes{
				top:     "GitHub",
				topText: "pull requests, reviews, checks",
				band:    "PullCue",
				steps: []step{
					{title: "Claim it", text: "unless another copy has begun this round", below: []flow{in("last|round"), out("claim")}},
					{title: "Ask", text: "which PRs changed since a day before the last round", above: []flow{out("one|search"), in("PRs that|changed")}},
					{title: "Compare", text: "does the PR's record say the same?", below: []flow{in("PR records")}},
					{title: "Look at each", text: "that differs, with a pass, as in diagram 2", above: []flow{in("state,|checks")}, below: []flow{out("queue|entries")}},
					{title: "Workflows", text: "did one fail after a merge?", above: []flow{in("runs on the|merge commit")}, below: []flow{out("queue|entries")}},
					{title: "Finish", text: "so that the next round goes on from here", below: []flow{out("when the|round began")}},
				},
			}.draw,
		},
		heading("Then the queue worker tells what is late in one message"),
		figure{
			height: 290,
			alt:    "An entry whose event is less than 30 minutes old is sent as on any day. For later ones the worker waits for the rest, then sends each person one DM and each channel one message.",
			draw: func(d *drawing) {
				late := d.box(rect{left, 50, 330, 116}, inside, 0, "Did it happen more than 30 minutes ago?", "after an outage, counted from the last round before it")
				usual := d.box(rect{left, 218, 330, 52}, plain, 0, "Sent as on any day", "")
				wait := d.box(rect{490, 50, 330, 116}, inside, 0, "Wait for the rest", "until a round has finished and no late news has come for 2 minutes, but at most 10 minutes")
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
			{0, "When it runs", "Every 5 minutes, for one GitHub account after another. After a restart, the first round comes within 5 minutes."},
			{0, "Webhooks are faster", "They tell PullCue of one change at once. What a webhook has told is on record by the next round, which then finds no difference."},
			{0, "Present state only", "PullCue compares how things stand with its own records. What came and went meanwhile, such as a check that failed and has passed since, is told to nobody."},
			{0, "What has gone", "Once a day PullCue compares its records with GitHub's lists, and deletes the records of pull requests in repositories and accounts that it is not installed on any more."},
			{0, "What it does not find", "What changed more than 30 days ago, and some rare cases that implementation.md lists, such as an old check that fails when someone runs it again."},
			{0, "Whether webhooks arrive", "Every 15 minutes PullCue reads GitHub's log of webhooks. If the newest one was not accepted, it asks GitHub to send that one again, which shows whether GitHub reaches PullCue."},
			{0, "When someone gets a second late message", "If more late news comes after the first message has gone, or if more than 30 PRs were waiting."},
			{0, "When Slack was the one down", "The entries waited in the queue, and the same rule for late messages applies."},
		},
	},
}
