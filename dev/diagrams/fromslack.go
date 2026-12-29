// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

var fromSlack = diagram{
	name:  "from-slack",
	title: "What comes back from Slack",
	intro: "Commands, buttons and forms arrive on a websocket that PullCue opens to Slack. The example is someone saving a channel notification, which the code calls a rule.",
	covers: []string{
		"internal/slackapp", "internal/slackui", "internal/rules", "internal/access", "internal/settings", "internal/alerts", "internal/peopleleft", "docs/implementation.md#questions-about-a-person", "docs/implementation.md#when-links-are-removed", "docs/implementation.md#slack", "docs/implementation.md#startup-validation",
	},
	parts: []part{
		figure{
			height: 480,
			alt:    "A submitted form goes from Slack to the socket, the Slack screens and the rules, which ask GitHub whether the person may do this and save the rule in the data store. The answer goes back the same way.",
			draw: func(d *drawing) {
				d.band(rect{304, 170, 852, 206}, "PullCue")
				slack := d.box(rect{left, 220, 150, 134}, outside, 0, "Slack", "someone presses Save")
				socket := d.box(rect{320, 220, 190, 134}, inside, 1, "Socket", "reads the request")
				screens := d.box(rect{630, 220, 200, 134}, inside, 2, "Slack screens", "work out what was asked")
				rules := d.box(rect{950, 220, 190, 134}, inside, 3, "Rules", "may this person do this?")
				store := d.box(rect{right - 140, 220, 140, 134}, stored, 0, "Data store", "")
				github := d.box(rect{950, 20, 190, 60}, outside, 0, "GitHub", "")

				d.pair(slack, socket, socket, "the form", "saved, or what|to put right")
				d.pair(socket, screens, socket, "what was|filled in", "answer")
				d.pair(screens, rules, screens, "“save this”", "yes, or|why not")
				d.arrow(point{rules.right(), rules.midY()}, point{store.x, store.midY()})
				d.label(1198, rules.midY()-16, "middle", "the rule")
				ask, answer := rules.thirdX(1), rules.thirdX(2)
				d.arrow(point{ask, rules.y}, point{ask, github.bottom()})
				d.label(ask-10, 125, "end", "can they read|these repositories?")
				d.arrow(point{answer, github.bottom()}, point{answer, rules.y})
				d.label(answer+10, 125, "start", "yes or no")

				const under = 420
				d.arrow(point{screens.midX(), screens.bottom()}, point{screens.midX(), under}, point{slack.midX(), under}, point{slack.midX(), slack.bottom()})
				d.label((slack.midX()+screens.midX())/2, under+18, "middle", "an ordinary call to Slack, which opens a form or redraws a screen")
			},
		},
		heading("Everything that arrives this way"),
		table{
			head: []string{"What arrives", "Its answer", "What PullCue does"},
			rows: [][]string{
				{"/pullcue", "within 3 seconds", "Opens a popup with the person's GitHub account, the channel's notifications, and buttons for the commands below"},
				{"/pullcue connect, disconnect", "within 3 seconds", "Replies with a link that starts linking a GitHub account, or removes the person's links"},
				{"/pullcue list, add", "within 3 seconds", "Opens the list of the channel's notifications, or the form for a new one"},
				{"A form is submitted", "within 3 seconds", "Says at once that it is saving, asks GitHub about any repository it names, saves, then shows the result"},
				{"The menu of user groups is opened or typed in", "within 3 seconds", "Lists the workspace's user groups that match, for a channel notification to mention"},
				{"A button is pressed", "acknowledged at once", "Opens a form, redraws a screen, or answers a subscription offer"},
				{"The App Home tab is opened", "acknowledged at once", "Reads the person's accounts and settings, and draws the tab"},
				{"A user is deactivated", "acknowledged at once", "Removes their account links, and their ping from channel notifications. A check once a day finds anyone who was missed"},
			},
		},
		heading("How PullCue checks that Slack is working"),
		notes{
			{0, "At startup", "It tries both Slack tokens. If Slack refuses one, PullCue stops with an error. If Slack cannot be reached, it starts anyway."},
			{0, "While connected", "Slack pings the websocket. After 30 seconds without a ping PullCue replaces it, and it keeps trying if Slack is away."},
			{0, "While sending", "Its own messages show whether Slack takes them. If they fail, it asks Slack at most once a minute what is wrong, for the log and status page."},
			{0, "Every 5 minutes", "If alerts are on, it checks the install, the bot's permissions and the websocket, and posts an alert when something needs fixing."},
			{0, "If PullCue is stopped", "Slack keeps nothing to send again. The command or form fails in front of the person, who tries again."},
		},
		heading("Asking GitHub during a save"),
		notes{
			{0, "Renamed GitHub accounts", "PullCue identifies people by account ID. If GitHub's answer is not about that account, PullCue looks up its login by ID and asks again if it has changed."},
			{0, "If GitHub is slow", "The form is answered before GitHub is asked. GitHub then has 22 seconds, after which the person is asked to try again."},
		},
	},
}
