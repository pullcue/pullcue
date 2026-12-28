# Using PullCue in Slack

PullCue tells you in Slack when a pull request on GitHub needs your attention. This is the Slack user guide, for the people who get those messages. If you are installing PullCue for your organisation, see the [installation guide](../../installation/index.md).

## What PullCue does

- **It messages you about your own pull requests.** You get a direct message when your pull request has every approval it needs, when a reviewer requests changes, when its checks fail, and when a workflow fails after it merges. You choose which repositories you hear about, and which of the four.
- **It posts pull requests in channels.** A channel can have notifications such as "post every pull request in `api` that asks for the payments team's review". PullCue posts each one once, then marks it when it is approved, needs another review, is merged or is closed.
- **It sends one message per change.** A re-run check or a repeated event never sends a second message.

<!-- SCREENSHOT images/overview.png
Shows: Slack, with a PullCue direct message open. The newest message is a "PR 1423 is fully approved!" notification, with the repository, the pull request's title and "Approved by" under it.
Purpose: the first picture a new user sees. Show the whole message, with PullCue's name and icon above it.
-->

## Start here

1. [Connect your GitHub account](connect.md). This takes a minute, and you do it once.
2. [Get notified about your pull requests](personal-notifications.md), and [choose what you hear about](subscriptions.md).
3. [Post pull requests in a channel](channels.md), for your team.

## Reference

- [Commands](commands.md): everything `/pullcue` can do
- [Troubleshooting](troubleshooting.md): when a message you expected did not arrive

## Where to find PullCue in Slack

- **The command.** Type `/pullcue` in any channel or conversation. On its own, it opens a window with buttons for what it can do. Only you see it.
- **The App Home tab.** In Slack's sidebar, under **Apps**, choose **PullCue**, then the **Home** tab. Your linked account and your repositories are there. If PullCue is not in your sidebar, choose **Add apps** and search for it.
- **Your messages from PullCue.** The **Messages** tab, beside Home, is where your notifications arrive.

<!-- SCREENSHOT images/sidebar.png
Shows: Slack's sidebar with PullCue under Apps, selected, and the Home and Messages tabs at the top of the main pane.
Purpose: how to find the app. Mark the PullCue entry and the two tabs.
-->
