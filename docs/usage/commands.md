# Commands

PullCue has one command, `/pullcue`, followed by a word. Only you see its answers.

| Command | What it does | Where |
|---|---|---|
| `/pullcue` | Lists the commands | Anywhere |
| `/pullcue connect` | Gives you a link to [connect your GitHub account](connect.md) | Anywhere |
| `/pullcue disconnect` | Removes your links to GitHub, and names the accounts it removed | Anywhere |
| `/pullcue list` | Opens the [rules that post to this channel](channels.md#see-change-and-delete-rules) | In a channel PullCue is in |
| `/pullcue add` | Opens the form to [add a rule](channels.md#add-a-rule) that posts to this channel | In a channel PullCue is in |

<!-- SCREENSHOT images/help.png
Shows: the answer to /pullcue on its own: "PullCue tells you in Slack when a pull request needs your attention. Commands:" and the four lines below it, with Slack's "Only visible to you".
-->

## Things without a command

- **Your repositories and their settings** are on the App Home tab. See [Choose what you hear about](subscriptions.md).
- **Changing or deleting a rule** is done from `/pullcue list`.

## In a channel PullCue is not in

`/pullcue list` and `/pullcue add` answer: "PullCue is not in this channel, so it cannot post here." Run `/invite @PullCue`, then run the command again.

## In a direct message

`/pullcue list` and `/pullcue add` ask you to run them in a channel, since a rule belongs to one.
