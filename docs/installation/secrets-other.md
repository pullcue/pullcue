# Store the secrets in another secret manager

PullCue has no code for any particular secret manager. It accepts a secret in two forms, as an environment variable or as a file, and every manager can deliver one of them. This page is for Vault, External Secrets and any other manager that has no page of its own.

The secrets are the two blocks in [Add the secrets to PullCue](secrets.md#what-you-need): five variables for the GitHub App and two for the Slack App.

## As environment variables

Set the seven variables in PullCue's environment.

<!-- tabs -->
- **Package, tarball or container.** Start PullCue through your manager's own wrapper, or have the manager write `secrets.env`. The file's format is in [An env file](secrets-env-file.md#the-file-format).

- **Kubernetes.** Have your manager produce a Secret whose keys are the variable names, and name that Secret in the chart's `secretNames`. This is how External Secrets, Sealed Secrets and the Doppler operator are used.

  ```yaml
  secretNames:
    - pullcue-setup
    - pullcue-secrets
  ```

  - The list replaces the chart's default one, so keep `pullcue-setup`, the setup token's Secret, until you [remove the setup token](#remove-the-setup-token).
  - A Secret that does not exist yet is skipped. You can name it before your manager has created it.
  - One Secret can hold both blocks, or each block can have its own.

  The [Doppler](secrets-doppler.md) page is a worked example.

<!-- /tabs -->

## As files

Each secret has a second variable, ending `_FILE`, that names a file to read the value from. This suits managers that mount secrets as files, such as Vault's agent.

On Kubernetes, the variables go in `settings` in your `values.yaml`:

```yaml
settings:
  PULLCUE_GITHUB_APP_ID: "1234567"
  PULLCUE_GITHUB_CLIENT_ID: Iv23liAbCdEfGhIjKlMn
  PULLCUE_GITHUB_CLIENT_SECRET_FILE: /vault/secrets/github-client-secret
  PULLCUE_GITHUB_PRIVATE_KEY_FILE: /vault/secrets/github-private-key
  PULLCUE_GITHUB_WEBHOOK_SECRET_FILE: /vault/secrets/github-webhook-secret
  PULLCUE_SLACK_BOT_TOKEN_FILE: /vault/secrets/slack-bot-token
  PULLCUE_SLACK_APP_TOKEN_FILE: /vault/secrets/slack-app-token
```

- A file holds the value alone. One newline at the end is ignored.
- The private key file may be the `.pem` file exactly as GitHub issued it.
- Set a variable or its `_FILE` form, not both.
- The App ID and the Client ID are not secret and have no `_FILE` form, so they are set as they are. Put the App ID in quotes, or Helm rewrites a long number.
- The files reach the pod by your manager's own means. The chart takes pod annotations, as Vault's agent uses, in `podAnnotations`, and volumes in `extraVolumes` and `extraVolumeMounts`. See [Helm values](configuration.md#helm-values).

On a server, set the same variables in `settings.env`.

## The private key

The private key is the value most often damaged by a secret pipeline, because it has many lines. PullCue accepts it in any of three forms: the original `.pem` text, the same text with each line break written as `\n`, or base64-encoded on one line. The setup page gives the base64 form, which survives everywhere.

## Restart PullCue

PullCue reads its configuration only when it starts. Restart it after your manager has delivered a block, unless your manager does that itself.

After the restart, the setup page shows whether each half works. PullCue stays in setup mode, with both halves too, until you remove the setup token.

## Remove the setup token

This is the step that starts PullCue. Once the setup page shows both halves as working, remove the token from where you put it when you deployed, and restart PullCue:

<!-- tabs -->
- **Package, tarball or container.** Delete `PULLCUE_SETUP_TOKEN` from where you put it, your manager or `secrets.env`, and restart PullCue. If your manager writes `secrets.env`, delete it in the manager, or it comes back. A container has to be [re-created](container.md#changing-the-configuration-later), because it keeps the token it was created with.

- **Kubernetes.** Delete the Secret and restart PullCue. You can leave its name in `secretNames`, because a Secret that does not exist is skipped.

  ```sh
  kubectl -n pullcue delete secret pullcue-setup
  kubectl -n pullcue rollout restart deployment/pullcue
  ```

<!-- /tabs -->

A token that is set to nothing, or whose file is empty, counts as removed.

Then go on to [Read the log](verify.md#2-read-the-log).

## Next

[Start and verify](verify.md).
