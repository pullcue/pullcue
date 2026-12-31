// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

var overview = diagram{
	name:  "overview",
	title: "The whole picture",
	intro: "GitHub says something changed, PullCue works out who should hear about it, and Slack tells them. The parts of PullCue leave work for each other in the data store.",
	covers: []string{
		"internal/app", "internal/linking", "internal/status", "internal/metrics", "docs/implementation.md#overview",
		"docs/implementation.md#the-status-page", "docs/implementation.md#metrics", "docs/layout.md#how-a-request-moves-through-the-packages",
	},
	parts: []part{
		figure{
			height: 850,
			alt:    "GitHub on the left, Slack on the right, and PullCue between them. Its parts are the pass, the rounds, the queue worker, the Slack screens, account linking, and the status page and metrics, around the data store.",
			draw: func(d *drawing) {
				d.band(rect{183, 20, 1034, 590}, "PullCue")
				github := d.box(rect{left, 86, 150, 370}, outside, 0, "GitHub", "pull requests, reviews, checks")
				slack := d.box(rect{right - 150, 86, 150, 370}, outside, 0, "Slack", "DMs, channels, the App Home tab")
				store := d.box(rect{630, 86, 140, 370}, stored, 4, "Data store", "a file, Firestore or Postgres")
				pass := d.box(rect{300, 86, 200, 134}, inside, 2, "The pass", "works out what changed and who is told")
				rounds := d.box(rect{300, 322, 200, 134}, inside, 6, "Rounds", "look for what no webhook told, every 5 minutes")
				worker := d.box(rect{900, 86, 200, 134}, inside, 3, "Queue worker", "sends what is waiting")
				screens := d.box(rect{900, 322, 200, 134}, inside, 5, "Slack screens", "commands, buttons and forms")
				linking := d.box(rect{590, 510, 220, 80}, inside, 0, "Account linking", "whose GitHub is whose Slack")
				browser := d.box(rect{590, 730, 220, 90}, outside, 0, "A person's browser", "signs in to GitHub, then confirms")

				health := d.box(rect{900, 510, 200, 80}, inside, 0, "Status and metrics", "how PullCue itself is doing")
				operator := d.box(rect{890, 730, 220, 90}, outside, 0, "Whoever runs PullCue", "in a browser, or with Prometheus")

				d.pair(github, pass, pass, "webhooks", "reads the PR")
				d.pair(github, rounds, rounds, "changed PRs,|failed runs", "what|changed?")
				d.pair(pass, store, pass, "PR record,|queue entries", "rules, settings,|links")
				d.pair(rounds, store, rounds, "when the|round began", "last round,|PR records")
				d.arrow(point{rounds.midX(), rounds.y}, point{pass.midX(), pass.bottom()})
				d.label(rounds.midX()+10, (pass.bottom()+rounds.y)/2, "start", "each PR|that differs")
				d.pair(store, worker, worker, "queue entries,|PR record", "what was told")
				d.pair(store, screens, screens, "what to show", "rules,|settings")
				d.pair(worker, slack, worker, "messages,|edits, emoji", "taken, or not")
				d.pair(screens, slack, screens, "screens", "commands,|clicks")

				d.arrow(point{linking.midX(), linking.y}, point{store.midX(), store.bottom()})
				d.label(store.midX()-10, (store.bottom()+linking.y)/2, "end", "the link")
				d.arrow(point{browser.midX(), browser.y}, point{linking.midX(), linking.bottom()})
				d.label(browser.midX()+10, 670, "start", "proof of the|GitHub account")

				const under = 483
				d.arrow(point{745, store.bottom()}, point{745, under}, point{health.midX(), under}, point{health.midX(), health.y})
				d.label(855, under+16, "middle", "last round")
				d.arrow(point{health.midX(), health.bottom()}, point{operator.midX(), operator.y})
				d.label(health.midX()+10, 670, "start", "the status page,|and numbers to graph")
			},
		},
		notes{
			{2, "Deciding", "A webhook about a pull request leads to a pass over it. The pass never calls Slack, so trouble with Slack cannot fail a webhook."},
			{3, "Telling", "The worker takes entries from the queue one person or channel at a time, and keeps each until Slack has answered."},
			{4, "Remembering", "Everything that has to last is in the store. PullCue can stop at any moment and carry on from there."},
			{5, "Being asked", "What people do in Slack arrives over a websocket that PullCue opens itself, so Slack never has to reach in."},
			{6, "Asking GitHub", "Every 5 minutes PullCue asks GitHub which pull requests changed, and makes a pass over each that differs from its record. So a lost webhook makes a notification a few minutes late, and an outage is made up for."},
			{0, "Watching it", "The status page asks GitHub and Slack how things stand, and shows what this copy of PullCue has seen. The metrics are counts that PullCue keeps in memory."},
			{0, "The numbers in the boxes", "Each number is the diagram below that goes further into that part."},
		},
	},
}
