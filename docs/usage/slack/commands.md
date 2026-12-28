# Commands

PullCue has one command, `/pullcue`, followed by a word. Only you see its answers.

| Command | What it does | Where |
|---|---|---|
| `/pullcue` | Opens a window with your GitHub account and this channel's rules, and buttons to connect or disconnect and to list or add rules | Anywhere |
| `/pullcue connect` | Gives you a link to [connect your GitHub account](connect.md) | Anywhere |
| `/pullcue disconnect` | Removes your links to GitHub, and names the accounts it removed | Anywhere |
| `/pullcue list` | Opens the [rules that post to this channel](channels.md#see-change-and-delete-rules) | In a channel PullCue is in |
| `/pullcue add` | Opens the form to [add a rule](channels.md#add-a-rule) that posts to this channel | In a channel PullCue is in |

<!-- SCREENSHOT images/help.png
Shows: the window that /pullcue opens on its own, for a linked user in a channel with two rules: "This channel" with List rules and Add a rule, and "Your GitHub account" with Disconnect.
-->

## Things without a command

- **Your repositories and their settings** are on the App Home tab. See [Choose what you hear about](subscriptions.md).
- **Changing or deleting a rule** is done from `/pullcue list`.

## In a channel PullCue is not in

`/pullcue list` and `/pullcue add` answer: "PullCue is not in this channel, so it cannot post here." The window that `/pullcue` opens says so too. Run `/invite @PullCue`, then run the command again.

## In a direct message

`/pullcue list` and `/pullcue add` ask you to run them in a channel, since a rule belongs to one.
