# Store the secrets

Creating the two apps left you with two blocks of `KEY=value` lines. This step puts them where PullCue reads its configuration, and restarts PullCue.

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

The app ID and the client ID are not secret. They are in the block so that the whole GitHub half travels and is stored as one thing. PullCue does not mind where a variable comes from.

You also need to be able to restart PullCue, since it reads the blocks only when it starts.

## How it works

Whichever store you use:

- **Store each block as it arrives.** The two halves need not come on the same day. With one half stored, PullCue stays in setup mode, and the setup page shows that half as working.
- **Restart PullCue after storing a block.** It reads its configuration only when it starts. Each store's page gives the command.
- **PullCue tests what it loaded.** After the restart, the setup page marks each half as working, as not set up, or as wrong with the reason. A value damaged on the way shows up here.
- **With both halves stored, PullCue leaves setup mode** and starts work. The setup page stops answering, and the status page takes over. See [Start and verify](verify.md).
- **Delete the block files** once they are stored, and ask the people who created the apps to delete their copies.

## Pick your store

| Store | Where PullCue runs | How the secrets reach PullCue |
|---|---|---|
| [Kubernetes Secrets, with kubectl](secrets-kubectl.md) | Kubernetes | Two Secrets that you create, one for each block |
| [Doppler](secrets-doppler.md) | Kubernetes, or a server | Doppler's operator keeps a Secret in step with Doppler, and restarts PullCue when a value changes. On a server, Doppler's command line starts PullCue |
| [An env file](secrets-env-file.md) | A container or a server | `secrets.env`, a file beside `settings.env` |
| [Another secret manager](secrets-other.md) | Anywhere | Environment variables that your manager sets, or files that it mounts |

Each of these pages ends at [Start and verify](verify.md).
