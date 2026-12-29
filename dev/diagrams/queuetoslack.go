// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

var queueToSlack = diagram{
	name:  "queue-to-slack",
	title: "From the queue to Slack",
	intro: "How one waiting entry becomes a message. An entry is one event for one destination: a person's DMs, or a channel.",
	covers: []string{
		"internal/queue", "internal/notify", "docs/implementation.md#the-queue", "docs/implementation.md#when-a-message-is-not-taken",
	},
	parts: []part{
		figure{
			height: lanesHeight - 26,
			alt:    "Five steps in the queue worker, between Slack above and the data store below: find work, reserve it, check again, write and send, and record it.",
			draw: lanes{
				top:  "Slack",
				band: "PullCue: the queue worker",
				steps: []step{
					{title: "Find work", text: "woken by the pass, or reading the queue every 15 seconds", below: []flow{in("entries, oldest first")}},
					{title: "Reserve it", text: "one copy of PullCue per destination", below: []flow{out("held for 3 minutes")}},
					{title: "Check again", text: "still wanted, true and not told? If not, it is dropped", below: []flow{in("PR record, rule or|settings, what was told")}},
					{title: "Write and send", text: "from the PR as it is by now", above: []flow{out("DM, post, edit,|reply or emoji"), in("its answer")}},
					{title: "Record it", text: "then take the next entry, a second later", below: []flow{out("what was told"), out("deletes|the entry")}},
				},
			}.draw,
		},
		heading("What Slack's answer leads to"),
		table{
			head: []string{"Slack's answer", "What happens to the entry"},
			rows: [][]string{
				{"Slack took it", "It is recorded as told and deleted."},
				{"Slack refused it", "It is logged and deleted, and the destination's other entries go on. An example is a channel that the bot is not in."},
				{"Slack did not manage it", "It stays in the queue and is tried again. Examples are a timeout, a server error and being told to slow down."},
			},
		},
		heading("When things go wrong"),
		notes{
			{0, "Trying again", "After 10 seconds, then twice as long each time up to 15 minutes. After 24 hours the entry is given up and logged."},
			{0, "When Slack is down for everyone", "After 3 failures in a row the worker tries one destination at a time. The first success releases everyone who is waiting."},
			{0, "When a message can go twice", "Only if PullCue is killed between Slack taking it and step 5, or if Slack's answer is lost. A repeat was preferred to a lost message."},
		},
	},
}
