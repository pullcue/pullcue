// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

var githubToQueue = diagram{
	name:  "github-to-queue",
	title: "From GitHub to the queue",
	intro: "One webhook, from arriving to being answered. The webhook only says which pull request to look at. PullCue then reads the current state from GitHub.",
	covers: []string{
		"internal/githubapp", "internal/pass", "internal/router", "docs/implementation.md#uninstalling-from-other-accounts", "docs/implementation.md#handling-a-webhook", "docs/implementation.md#the-pass",
		"docs/implementation.md#failures-that-arrive-before-their-pull-request",
	},
	parts: []part{
		figure{
			height: lanesHeight - 26,
			alt:    "Six steps in PullCue, between GitHub above and the data store below: check the webhook, read the last state, read the current state, compare, save, and answer.",
			draw: lanes{
				top:  "GitHub",
				band: "PullCue",
				steps: []step{
					{title: "Check it", text: "signed by GitHub, and from an account it serves?", above: []flow{in("webhook")}},
					{title: "Last state", text: "what this PR was like before", below: []flow{in("the PR's record")}},
					{title: "Current state", text: "what this PR is like at this moment", above: []flow{out("one query"), in("title, labels, reviews,|checks, open or merged")}},
					{title: "Compare", text: "what changed, and who is to be told", below: []flow{in("the rules, the|author's settings,|what was told")}},
					{title: "Save", text: "the new state, then the entries, and wake the worker", below: []flow{out("new|record"), out("queue entries")}},
					{title: "Answer", text: "once all of that is done", above: []flow{out("success")}},
				},
			}.draw,
		},
		notes{
			{0, "Repeats do no harm", "A webhook that arrives twice finds nothing changed the second time, so it queues nothing."},
			{0, "The record is saved first", "It lists the entries it owes. If PullCue stops before they are queued, the next pass for that PR queues them."},
			{0, "Two webhooks at once", "A save fails if another pass saved the record first. The pass then starts again from step 2. It gives up after 10 starts."},
			{0, "If a step fails", "PullCue answers with an error. GitHub logs the failure, and catch-up looks at the repository later, as diagram 6 shows."},
			{0, "Checks and workflows", "They name a commit, not a PR. PullCue looks up which PR has that commit. A failure that arrives before its PR is kept for 24 hours."},
			{0, "Webhooks from other accounts", "PullCue serves only the account or enterprise that owns its GitHub App. It ignores webhooks from any other account, and uninstalls itself from there."},
			{0, "Renamed reviewers", "The record identifies reviewers by the ID of their GitHub account, so a new login does not make someone a new reviewer."},
			{0, "What is in an entry", "The event and who to tell, with no text. The message is written when it is sent, from the PR as it is by then."},
		},
	},
}
