# Store the secrets

Creating the two apps left you with two blocks of `KEY=value` lines. This step puts them where Pull Cue reads its configuration, and restarts Pull Cue.

**Who does this:** whoever runs your infrastructure.

Pull Cue never stores credentials itself. It reads them when it starts, from environment variables or from files, and holds them only in memory.

## Pick your store

- [Kubernetes Secrets, with kubectl](secrets-kubectl.md)
- [Doppler](secrets-doppler.md)
- [An env file](secrets-env-file.md), for a container or a server
- [Another secret manager](#another-secret-manager)

## The two blocks

From [Create the GitHub App](github-app.md), `github.env`:

```
PULLCUE_GITHUB_APP_ID=…
PULLCUE_GITHUB_CLIENT_ID=…
PULLCUE_GITHUB_CLIENT_SECRET=…
PULLCUE_GITHUB_PRIVATE_KEY=…
PULLCUE_GITHUB_WEBHOOK_SECRET=…
```

From [Create the Slack App](slack-app.md), `slack.env`:

```
PULLCUE_SLACK_BOT_TOKEN=…
PULLCUE_SLACK_APP_TOKEN=…
```

The app ID and the client ID are not secret. They are in the block so that the whole GitHub half travels and is stored as one thing. Pull Cue does not mind where a variable comes from.

## How it works

- **Store each block as it arrives.** The two halves need not come on the same day. With one half stored, Pull Cue stays in setup mode, and the setup page shows that half as working.
- **Restart Pull Cue after storing a block.** It reads its configuration only when it starts. Each store's page gives the command.
- **Pull Cue tests what it loaded.** After the restart, the setup page marks each half as working, as missing, or as wrong with the reason. A value damaged on the way shows up here.
- **With both halves stored, Pull Cue leaves setup mode** and starts work. The setup page stops answering, and the status page takes over. See [Start and verify](verify.md).
- **Delete the block files** once they are stored, and ask the people who created the apps to delete their copies.

## Another secret manager

Pull Cue has no code for any particular secret manager. It accepts a secret in two forms, and every manager can deliver one of them.

**As environment variables.** The seven names above, set in Pull Cue's environment.

- On Kubernetes, have your manager produce a Secret whose keys are the variable names, and name that Secret in the chart's `secretNames`. This is how External Secrets, Sealed Secrets and the Doppler operator are used. The [Doppler](secrets-doppler.md) page is a worked example.
- On a server, start Pull Cue through your manager's own wrapper, or have the manager write `secrets.env`.

**As files.** Each secret has a second variable, ending `_FILE`, that names a file to read the value from. This suits managers that mount secrets as files, such as Vault's agent.

```yaml
settings:
  PULLCUE_GITHUB_CLIENT_SECRET_FILE: /vault/secrets/github-client-secret
  PULLCUE_GITHUB_PRIVATE_KEY_FILE: /vault/secrets/github-private-key
  PULLCUE_GITHUB_WEBHOOK_SECRET_FILE: /vault/secrets/github-webhook-secret
  PULLCUE_SLACK_BOT_TOKEN_FILE: /vault/secrets/slack-bot-token
  PULLCUE_SLACK_APP_TOKEN_FILE: /vault/secrets/slack-app-token
```

- A file holds the value alone. One newline at the end is ignored.
- The private key file may be the `.pem` file exactly as GitHub issued it.
- Set a variable or its `_FILE` form, not both.

The private key is the value most often damaged by a secret pipeline, because it has many lines. Pull Cue accepts it in any of three forms: the original `.pem` text, the same text with each line break written as `\n`, or base64-encoded on one line. The setup page gives the base64 form, which survives everywhere.

## Next

[Start and verify](verify.md).
