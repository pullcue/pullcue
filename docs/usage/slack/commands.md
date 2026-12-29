# Commands

PullCue has one command, `/pullcue`, followed by a word. Only you see its answers.

| Command | What it does | Where |
|---|---|---|
| `/pullcue` | Opens a window with your GitHub account and this channel's notifications, and buttons to connect or disconnect and to list or add notifications | Anywhere |
| `/pullcue connect` | Gives you a link to [connect your GitHub account](connect.md) | Anywhere |
| `/pullcue disconnect` | Disconnects your GitHub account | Anywhere |
| `/pullcue list` | Opens [this channel's notifications](channels.md#see-change-and-delete-channel-notifications) | In a channel PullCue is in |
| `/pullcue add` | Opens the form to [add a notification](channels.md#add-a-channel-notification) to this channel | In a channel PullCue is in |

<!-- SCREENSHOT images/help.png
Shows: the window that /pullcue opens on its own, for a linked user in a channel with two notifications: "This channel" with List notifications and Add a notification, and "Your GitHub account" with Disconnect.
-->

Your repositories and their settings have no command. They are on the App Home tab: see [Choose your notifications](subscriptions.md).

## In a channel PullCue is not in

`/pullcue list` and `/pullcue add` answer: "PullCue is not in this channel, so it cannot post here." The window that `/pullcue` opens says so too. Run `/invite @PullCue`, then run the command again.
