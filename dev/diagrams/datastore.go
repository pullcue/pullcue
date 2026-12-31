// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

var dataStore = diagram{
	name:  "data-store",
	title: "The data store, there and back",
	intro: "Every read and write takes the same path. The store holds small JSON records under text keys, with no queries and no joins.",
	covers: []string{
		"internal/store", "internal/records", "docs/implementation.md#storage",
	},
	parts: []part{
		figure{
			height: 250,
			alt:    "Any part of PullCue reads and writes through the records package, which uses the store, which keeps its data in a file on disk, in Cloud Firestore or in Postgres.",
			draw: func(d *drawing) {
				caller := d.box(rect{left, 70, 230, 110}, inside, 0, "Any part of PullCue", "the pass, the worker, the screens")
				records := d.box(rect{380, 70, 230, 110}, inside, 0, "Records", "has the shape and key of each kind of record")
				store := d.box(rect{740, 70, 230, 110}, inside, 0, "Store", "get, put, create, delete, list")
				file := d.box(rect{right - 230, 20, 230, 62}, stored, 0, "A file on disk", "bbolt, the default")
				firestore := d.box(rect{right - 230, 94, 230, 62}, stored, 0, "Cloud Firestore", "over HTTPS")
				postgres := d.box(rect{right - 230, 168, 230, 62}, stored, 0, "Postgres", "one table")

				d.pair(caller, records, caller, "a PR to save", "a PR read")
				d.pair(records, store, records, "key + JSON", "JSON, version")
				const fork = 1080
				d.arrow(point{fork, store.midY()}, point{store.right(), store.midY()})
				d.line(point{fork, file.midY()}, point{fork, postgres.midY()})
				d.arrow(point{fork, file.midY()}, point{file.x, file.midY()})
				d.arrow(point{fork, firestore.midY()}, point{firestore.x, firestore.midY()})
				d.arrow(point{fork, postgres.midY()}, point{postgres.x, postgres.midY()})
				d.label((store.right()+fork)/2, store.midY()-26, "middle", "one of|the three")
			},
		},
		heading("What is kept, who writes it and who reads it back"),
		figure{
			height: 620,
			alt:    "The main writers and readers of each kind of record: account links, people's settings, channel notifications, pull requests, the queue, and what was told.",
			draw: func(d *drawing) {
				const side, middle, high, apart = 340, 400, 76, 96
				kept := rect{(figureWidth - middle) / 2, 0, middle, high}
				d.write(left+side/2, 30, "middle", titleSize, true, accent, "Written by")
				d.write(kept.midX(), 30, "middle", titleSize, true, accent, "Kept in the store")
				d.write(right-side/2, 30, "middle", titleSize, true, accent, "Read by")
				for i, r := range [][6]string{
					{"Account linking", "in the browser, once per account", "Account links", "which GitHub account is which Slack user", "The pass and the worker", "where do this author's DMs go?"},
					{"Slack screens", "the App Home tab, a subscription offer", "People's settings", "repositories, events and filters", "The pass and the worker", "does this author want to hear?"},
					{"Slack screens", "the channel notification form", "Channel notifications", "which PRs go to which channel", "The pass and the worker", "which channels get this PR?"},
					{"The pass", "each time a PR changes", "Pull requests", "each PR as last read from GitHub", "The next pass, the worker", "what changed? what should it say?"},
					{"The pass", "one entry per person or channel", "The queue", "what is still to be told", "The worker", "what is waiting? deletes it when done"},
					{"The worker", "after Slack takes a message", "What was told", "per PR, for each person and channel", "The worker and the pass", "told already? which post to edit?"},
				} {
					y := 46 + i*apart
					writer := d.box(rect{left, y, side, high}, inside, 0, r[0], r[1])
					record := d.box(rect{kept.x, y, middle, high}, stored, 0, r[2], r[3])
					reader := d.box(rect{right - side, y, side, high}, inside, 0, r[4], r[5])
					d.arrow(point{writer.right(), writer.midY()}, point{record.x, record.midY()})
					d.arrow(point{record.right(), record.midY()}, point{reader.x, reader.midY()})
				}
			},
		},
		notes{
			{0, "Saving without losing a change", "Every record is read with a version. A save can say “only if it is still that version”. If someone else saved first, PullCue reads it again and starts over."},
			{0, "Why several copies are safe", "That check is how two copies of PullCue avoid sending the same message. Several copies need Firestore or Postgres, because only one process can open the file."},
			{0, "What is not shown", "Short-lived bookkeeping, such as reservations, the time of the last round and alerts. Most of it has an expiry, and a daily sweep clears it."},
			{0, "What is never stored", "Tokens, keys and other secrets. Those come from the configuration."},
		},
	},
}
