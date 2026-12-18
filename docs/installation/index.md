# Install PullCue

PullCue is a service you run yourself. You deploy it, register a GitHub App and a Slack App that belong to you, and give PullCue their credentials. Nothing is hosted by us.

An install has five steps. Three people are usually involved, and each has one short job.

| Step | Who | Ends with |
|---|---|---|
| 1. Deploy PullCue | Whoever runs your infrastructure | PullCue running in setup mode |
| 2. [Create the GitHub App](github-app.md) | An owner of your GitHub organization | A block of five lines to store |
| 3. [Create the Slack App](slack-app.md) | Someone who can install apps in your Slack workspace | A block of two lines to store |
| 4. [Store the secrets](secrets.md) | Whoever runs your infrastructure | Both blocks in your secret store |
| 5. [Start and verify](verify.md) | Whoever runs your infrastructure | PullCue working in Slack |

In a small team one person does all five.

## What you need

- **Somewhere to run it.** A Kubernetes cluster, a Docker host or a Linux server.
- **An address.** For example `https://pullcue.example.com`. GitHub sends webhooks there, so GitHub must be able to reach it. Choose it before you start, because the GitHub App is registered with it.
- **A GitHub organization owner.** For a personal account, the account's owner.
- **Someone who can install a Slack App.** In many workspaces any member can create an app and an admin approves it.
- **Somewhere to keep secrets.** Kubernetes Secrets, a secret manager such as Doppler, or a file on the server.

No paid GitHub or Slack plan is needed.

## Step 1: deploy

Pick the page for where you run it:

- [Kubernetes, with Helm](kubernetes.md)
- [A container, with Docker](container.md)
- [A Linux server, or your own machine](standalone.md)

All three end the same way: PullCue is running in setup mode and serves a setup page at `/setup` on its address.

PullCue keeps its data in a file on the same machine. To keep it in Cloud Firestore instead, which also lets you run more than one copy, see [Keep the data in Firestore](firestore.md). This is optional, and can be done at any time.

## Steps 2 and 3: the two apps

The two apps are independent. They can be created in either order, by different people, on different days.

- [Create the GitHub App](github-app.md) uses the setup page, so PullCue must be deployed first.
- [Create the Slack App](slack-app.md) needs nothing from PullCue. It can be started before step 1.

Each ends with a short block of `KEY=value` lines. That block is what step 4 stores.

## Step 4: store the secrets

PullCue never stores credentials itself. The setup page shows the GitHub values once and can check the Slack tokens, and then you put them where you keep secrets:

- [Kubernetes Secrets, with kubectl](secrets-kubectl.md)
- [Doppler](secrets-doppler.md)
- [An env file](secrets-env-file.md)
- [Another secret manager](secrets.md#another-secret-manager)

If the person who created an app is not the person who stores secrets, they pass the block on by whatever secure means your organization already uses, such as a shared vault in a password manager.

## Step 5: start and verify

PullCue reads its configuration when it starts. Once both blocks are stored and it has restarted, it leaves setup mode. [Start and verify](verify.md) says what to check and how to try it in Slack.

## Reference

- [Network access](network.md): which paths must be reachable, and by whom
- [Configuration](configuration.md): every variable and every Helm value
- [Keep the data in Firestore](firestore.md)
- [Troubleshooting](troubleshooting.md)
- [Upgrades and later changes](maintenance.md)
- [Registering the GitHub App by hand](github-app-manual.md), for an app owned by a GitHub enterprise
