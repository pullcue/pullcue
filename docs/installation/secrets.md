# Add the secrets to PullCue

Creating the GitHub App and the Slack App left you with two blocks of `KEY=value` lines. This step puts them where PullCue reads its configuration, restarts PullCue, and checks that they work.

**Who does this:** whoever runs your infrastructure.

PullCue never stores credentials itself. It reads them when it starts, from environment variables or from files, and holds them only in memory. So the secrets live in a store of your own, and each store has its own page. This page says what you need and what the stores have in common, then [links to each](#pick-your-store).

## What you need

The two blocks. From [Create the GitHub App](github-app.md), `pullcue-github-secrets.env`:

```
PULLCUE_GITHUB_APP_ID=…
PULLCUE_GITHUB_CLIENT_ID=…
PULLCUE_GITHUB_CLIENT_SECRET=…
PULLCUE_GITHUB_PRIVATE_KEY=…
PULLCUE_GITHUB_WEBHOOK_SECRET=…
```

From [Create the Slack App](slack-app.md), `pullcue-slack-secrets.env`:

```
PULLCUE_SLACK_BOT_TOKEN=…
PULLCUE_SLACK_APP_TOKEN=…
```

The App ID and the Client ID are not secret. They are in the block so that the whole GitHub half stays together. PullCue does not mind where a variable comes from.

You also need to be able to restart PullCue, since it reads the blocks only when it starts.

## How it works

Whichever store you use:

- **Add each block as it arrives.** The two halves need not come on the same day. After the first, the setup page shows that half as working, and what has been done for the other.
- **Restart PullCue after adding a block.** It reads its configuration only when it starts. Each store's page gives the command.
- **PullCue tests what it loaded.** After the restart, the setup page marks each half it has secrets for as working, or as wrong with the reason. A value damaged on the way shows up here.
- **Remove the setup token last.** PullCue stays in setup mode, and sends nothing, for as long as it has the token. Once both halves work, remove it and restart PullCue. The setup page stops answering, and the status page takes over. See [Start and verify](verify.md#1-remove-the-setup-token).
- **Delete the block files** once PullCue has the secrets, and ask the people who created the GitHub App and the Slack App to delete their copies.

## Pick your store

| Store | Where PullCue runs | How the secrets reach PullCue |
|---|---|---|
| [Kubernetes Secrets, with kubectl](secrets-kubectl.md) | Kubernetes | Two Secrets that you create, one for each block |
| [Doppler](secrets-doppler.md) | Kubernetes, or a server | Doppler's operator keeps a Secret in step with Doppler, and restarts PullCue when a value changes. On a server, Doppler's command line starts PullCue |
| [An env file](secrets-env-file.md) | A container or a server | `secrets.env`, a file beside `settings.env` |
| [Another secret manager](secrets-other.md) | Anywhere | Environment variables that your manager sets, or files that it mounts |

Each of these pages ends at [Start and verify](verify.md).
