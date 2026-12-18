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

## Decisions to make

Three choices shape an install: where PullCue runs, where it keeps its data, and where its secrets are kept. Each decides which pages you follow.

### Where to run it

| Option | Suits | Page |
|---|---|---|
| Kubernetes, with Helm | A cluster you already run | [Deploy on Kubernetes](kubernetes.md) |
| A container, with Docker | One Docker host. The same image works with Podman and with other orchestrators | [Deploy as a container](container.md) |
| A Linux server | A server or a virtual machine, from a package or a tarball. Also trying PullCue out on your own machine | [Deploy on a Linux server](standalone.md) |

### Where to keep the data

PullCue keeps a small amount of data, such as account links and channel rules.

| Option | Suits | Page |
|---|---|---|
| The built-in file | Most installs. It is the default and needs nothing else. One copy of PullCue only | [Keep the data in the built-in file](datastore-file.md) |
| Cloud Firestore | Running more than one copy of PullCue, or running it with no volume. Needs a Google Cloud project | [Keep the data in Firestore](datastore-firestore.md) |

If you are unsure, start with the built-in file. The data can be moved to the other store later. [Choose a data store](datastore.md) compares the two.

### Where to keep the secrets

PullCue never stores credentials itself. It reads them when it starts, from wherever you keep secrets.

| Option | Suits | Page |
|---|---|---|
| Kubernetes Secrets, with kubectl | Kubernetes, with no secret manager | [Store the secrets in Kubernetes Secrets](secrets-kubectl.md) |
| Doppler | Teams that keep their secrets in Doppler | [Store the secrets in Doppler](secrets-doppler.md) |
| An env file | A container or a Linux server | [Store the secrets in an env file](secrets-env-file.md) |
| Another secret manager | Vault, External Secrets, or any other manager that can set environment variables or mount files | [Store the secrets in another secret manager](secrets-other.md) |

[Store the secrets](secrets.md) says what is stored, and what the four have in common.

## The steps

### Step 1: deploy

Follow the page for where you run it: [Kubernetes](kubernetes.md), [a container](container.md) or [a Linux server](standalone.md). All three end the same way: PullCue is running in setup mode and serves a setup page at `/setup` on its address.

The built-in file needs no setting up. If you chose Firestore, [Keep the data in Firestore](datastore-firestore.md) sets it up. That can be done now or at any time later.

### Steps 2 and 3: the two apps

The two apps are independent. They can be created in either order, by different people, on different days.

- [Create the GitHub App](github-app.md) uses the setup page, so PullCue must be deployed first.
- [Create the Slack App](slack-app.md) needs nothing from PullCue. It can be started before step 1.

Each ends with a short block of `KEY=value` lines. That block is what step 4 stores.

### Step 4: store the secrets

The setup page shows the GitHub values once and can check the Slack tokens. [Store the secrets](secrets.md) then puts both blocks where you keep secrets, on the page for the option you chose.

If the person who created an app is not the person who stores secrets, they pass the block on by whatever secure means your organization already uses, such as a shared vault in a password manager.

### Step 5: start and verify

PullCue reads its configuration when it starts. Once both blocks are stored and it has restarted, it leaves setup mode. [Start and verify](verify.md) says what to check and how to try it in Slack.

## Reference

- [Network access](network.md): which paths must be reachable, and by whom
- [Configuration](configuration.md): every variable and every Helm value
- [Troubleshooting](troubleshooting.md)
- [Upgrades and later changes](maintenance.md)
- [Registering the GitHub App by hand](github-app-manual.md), for an app owned by a GitHub enterprise
