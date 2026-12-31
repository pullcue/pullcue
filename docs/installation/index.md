# Install PullCue

PullCue is a service you run yourself. You deploy it, register a GitHub App and a Slack App that belong to you, and give PullCue their credentials. Nothing is hosted by us.

An install has five steps. Three people are usually involved, and each has one short job.

| Step | Who | Ends with |
|---|---|---|
| 1. Deploy PullCue | Whoever runs your infrastructure | PullCue running in setup mode |
| 2. [Create the GitHub App](github-app.md) | An owner of your GitHub organisation. For [several organisations in an enterprise](github-app-manual.md), an enterprise owner, then an owner of each organisation | Five lines of secrets to add to PullCue |
| 3. [Create the Slack App](slack-app.md) | Someone who can install apps in your Slack workspace. For [several workspaces on Enterprise Grid](slack-app.md#enterprise-grid), an Org Admin or Org Owner | Two lines of secrets to add to PullCue |
| 4. [Add the secrets to PullCue](secrets.md) | Whoever runs your infrastructure | PullCue has both sets of secrets |
| 5. [Start and verify](verify.md) | Whoever runs your infrastructure | PullCue working in Slack |

In a small team one person does all five.

If you use an AI agent such as Claude Code, it can guide you through these steps. See [Install PullCue with an AI agent](ai-agent.md).

## What you need

- **Somewhere to run it.** A Kubernetes cluster, a Docker host or a Linux server.
- **An address.** For example `https://pullcue.example.com`. GitHub sends webhooks there, so GitHub must be able to reach it. Choose it before you start, because the GitHub App is registered with it.
- **A GitHub organisation owner.** For a personal account, the account's owner.
- **Everyone who will use PullCue in the GitHub organisation.** GitHub lets only its members link their accounts. Outside collaborators cannot.
- **Someone who can install a Slack App.** In many workspaces any member can create one and an admin approves it. On Enterprise Grid, an Org Admin or Org Owner has to install it for several workspaces.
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

PullCue keeps a small amount of data, such as account links and the notifications set up in channels.

| Option | Suits | Page |
|---|---|---|
| The built-in file | Most installs. It is the default. One copy of PullCue only, with a disk that outlives it. **On Kubernetes: one replica only, and a PersistentVolumeClaim (PVC) is required.** The Helm chart creates the PVC. Without one, all the data is lost when the pod is replaced | [Keep the data in the built-in file](datastore-file.md) |
| Cloud Firestore | Running more than one copy of PullCue, or running it with no volume. Needs a Google Cloud project | [Keep the data in Firestore](datastore-firestore.md) |
| Postgres | The same, where you already run Postgres 15 or later. On Google Cloud SQL, PullCue can also sign in without a password | [Keep the data in Postgres](datastore-postgres.md) |

If you are unsure, start with the built-in file. The data can be moved to another store later. [Choose a data store](datastore.md) compares the three.

### Where to keep the secrets

PullCue never stores credentials itself. It reads them when it starts, from wherever you keep secrets.

| Option | Suits | Page |
|---|---|---|
| Kubernetes Secrets, with kubectl | Kubernetes, with no secret manager | [Store the secrets in Kubernetes Secrets](secrets-kubectl.md) |
| Doppler | Teams that keep their secrets in Doppler | [Store the secrets in Doppler](secrets-doppler.md) |
| An env file | A container or a Linux server | [Store the secrets in an env file](secrets-env-file.md) |
| Another secret manager | Vault, External Secrets, or any other manager that can set environment variables or mount files | [Store the secrets in another secret manager](secrets-other.md) |

[Add the secrets to PullCue](secrets.md) says what the secrets are, and what the four have in common.

## The steps

### Step 1: deploy

Follow the page for where you run it: [Kubernetes](kubernetes.md), [a container](container.md) or [a Linux server](standalone.md). All three end the same way: PullCue is running in setup mode and serves a setup page at `/setup` on its address.

The built-in file needs no setting up. If you chose another store, [Keep the data in Firestore](datastore-firestore.md) or [Keep the data in Postgres](datastore-postgres.md) sets it up. That can be done now or at any time later.

### Steps 2 and 3: the GitHub App and the Slack App

The two are independent. They can be created in either order, by different people, on different days.

The setup page has a card for each. After you enter the setup token on a new install, it looks like this:

![The setup page of a new install, with a GitHub App card and a Slack App card, both marked Not set up](images/setup-page.png)

- [Create the GitHub App](github-app.md) uses the setup page, so PullCue must be deployed first.
- [Create the Slack App](slack-app.md) is quickest from the setup page as well. By hand, it needs nothing from PullCue, so it can be started before step 1.

Each ends with a short block of `KEY=value` lines. Step 4 adds those lines to PullCue.

#### If other people create the two

Often the owner of the GitHub organisation creates the GitHub App, someone else creates the Slack App, and neither of them runs PullCue.

- **Send each of them the setup page's address, the setup token and the page of this guide for their half.** Send the token by a secure channel, such as a shared vault in a password manager, and not by email or chat.
- **Each does their half on the setup page** and saves its block. They click **I have saved it**, and pass the block on to the person who adds the secrets, in the same secure way.
- **The setup page remembers what was done on it,** for [30 days](datastore.md#what-the-setup-page-keeps). Until the secrets are added, it shows that the half was done. After a restart it also gives the day. So nobody creates the same app again. It knows less of an app made by hand: of a GitHub App, at most that one was installed, and of a Slack App, only that its tokens were checked there.
- **Restart PullCue only when nobody has a block left to save.** A restart loses a block that was not saved yet.
- **If your Slack workspace needs an admin to approve each Slack App,** ask an admin to do the Slack half. Anyone else has to wait for the approval, and the setup page can install the new Slack App only within an hour of creating it. After that it can still be [finished by hand](troubleshooting.md#creating-the-slack-app).

### Step 4: add the secrets to PullCue

The setup page shows the secrets of a GitHub App or a Slack App that it created until you save them, for an hour at most. It can also check the tokens of a Slack App made by hand. [Add the secrets to PullCue](secrets.md) then puts both where PullCue reads them, on the page for the option you chose.

If someone else created the GitHub App or the Slack App, they pass its block on to you. See [If other people create the two](#if-other-people-create-the-two).

### Step 5: start and verify

PullCue stays in setup mode for as long as it has a setup token. Once the setup page shows both halves as working, remove the token and restart PullCue, and it starts work. [Start and verify](verify.md) has the steps, what to check, and how to try it in Slack.

## Reference

- [Network access](network.md): which paths must be reachable, and by whom
- [The status page](status-page.md): what it shows, how to open it, and who can see it
- [Configuration](configuration.md): every variable and every Helm value
- [Alerts in Slack](alerts.md): being told when something is wrong with your deployment
- [Metrics for Prometheus](metrics.md): graphs and alerts in the tools you already have
- [Grafana dashboard](grafana.md): a ready-made dashboard that draws those metrics
- [Logs in Grafana](grafana-logs.md): PullCue's log in Grafana Cloud or your own Loki, with a dashboard
- [Troubleshooting](troubleshooting.md)
- [Upgrades and later changes](maintenance.md)
- [Registering the GitHub App by hand](github-app-manual.md), for several organisations in a GitHub enterprise
