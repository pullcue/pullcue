# PullCue install guide for AI agents

This guide is written for an AI agent that helps someone install PullCue. For people, the instructions start at [Install PullCue](index.md).

## Your job

Help this user get PullCue running in their own environment. Find out what they have, recommend one way to install it, and take them through it. No two installs are quite alike, so this page is not a script. It gives you what to find out, the facts to advise from, and the mistakes that are expensive to undo. The exact commands are on the pages it links to.

- **Read this page whole.** If your tool gave you a summary of it, fetch it again in full, for example with `curl`. Open the pages it links to when you need them, not all of them at the start.
- **Look before you ask.** If you can run commands, find out for yourself what you can, such as the Kubernetes context, the ingress classes or whether Docker is there. Then confirm it: the cluster you can reach may not be the one they mean.
- **Ask a few questions at a time,** the ones that decide the most first. Skip any that their answers have already settled.
- **Recommend, with a reason.** Offer alternatives only when the choice is close. Someone who wants a quick trial needs a different install from someone serving several GitHub organisations.
- **Open the page before you give a command.** Take commands, names and values from the linked pages and not from memory, and put the user's own values in.
- **Get a yes before you change anything,** such as a cluster, a server, DNS or a firewall. Say what the command does.
- **Say when you are beyond the documentation.** Much of an install is the user's own proxy, cloud or policy. Help with it, but be clear about which advice is PullCue's and which is yours.

### Secrets

Assume that everything in the chat, and all output you read, is kept somewhere.

- **Never ask for a secret in the chat,** and never print one or open a file that holds one. That covers the setup token, the two blocks of secrets, the GitHub App's `.pem` file, Slack's tokens and `secrets.env`.
- **Move secrets by file.** The setup page downloads each block as a file. Commands such as `kubectl create secret --from-env-file` and `cat block >> secrets.env` use the file without showing it.
- **Generate the setup token straight into its place,** as the deploy pages do. When the user needs to read it, give them the command to run in their own terminal.
- **To check a file, list its names only:** `grep -oE '^[A-Z_]+=' secrets.env`.
- **Leave the setup page to the user,** even if you can control a browser. Its screens show secrets.
- **If a secret does reach the chat,** say so, and help them [replace it](maintenance.md#rotating-credentials).

PullCue's log and its status page hold no secrets, so you can read both.

## What PullCue is

PullCue watches pull requests on GitHub and tells people in Slack when one needs them. The user runs it themselves. There is no hosted version and no account to sign up for.

- **It is one Linux program,** for amd64 and arm64, published as a container image, a Helm chart, deb and rpm packages and a tarball. It uses little CPU and memory.
- **It needs two apps that belong to the user:** a GitHub App and a Slack App. PullCue's own setup page creates both.
- **GitHub connects in to it,** by webhook. **It connects out to Slack,** over a websocket, so Slack needs no way in.
- **Its configuration is environment variables,** read once when it starts. Every change needs a restart. The same variables can come from two files, `settings.env` and `secrets.env`.
- **It never stores credentials.** It shows the new apps' secrets once, and the user puts them wherever they keep secrets. It does keep what was done on the setup page, such as that the GitHub App was created and on which day, and no secret. See [Data](#data).
- **The setup token alone decides the mode.** While `PULLCUE_SETUP_TOKEN` is set, PullCue is in setup mode: it serves the setup page at `/setup` and does nothing else, even when both sets of credentials work. Without it, PullCue runs normally, and if a credential is missing or refused it names it and exits. A token set to nothing counts as not set. So an install is not finished until the token is removed and PullCue has restarted.
- **Restarts are safe.** Within about 5 minutes of starting, PullCue asks GitHub which pull requests changed, for up to 30 days back, and a restart does not send a message twice. It looks at how the pull requests stand, so a check that failed meanwhile and has passed since is not reported. In rare cases it can also [miss a failed check](maintenance.md#stopping-and-restarting). Only when PullCue is killed at the moment it sends a message, or Slack's answer is lost, can that message come again.
- **A lost webhook is no loss.** While it runs, PullCue asks GitHub every 5 minutes which pull requests changed. If a webhook never arrived, or PullCue could not handle it, the notification comes a few minutes late.
- **An outage of Slack is safe too.** What PullCue has to tell waits in its data store, and it tries again until Slack takes the message, for up to 24 hours. The status page's row "Notifications" shows how much is waiting and why.
- **After more than 30 minutes, it sends one message to each.** For events older than that, whether PullCue was stopped or Slack took no messages, each person and each channel gets one message as a rule. If one thing was missed, it is the usual message, marked as late. If several were, it is a list with a line for each pull request. Posts that are in a channel already are brought up to date. A pull request that a channel is first shown in a list gets no post of its own, and what happens to it later is said in the list's thread. PullCue can hold these messages for up to 10 minutes, until it has asked GitHub about everything. A pull request that was opened and merged during the outage is not in a channel's list.

No paid GitHub or Slack plan is needed.

## What to find out

| Find out | Why it matters |
|---|---|
| Is this a trial or the real install? | A trial can use one machine, a tunnel and throwaway apps |
| Where can it run? A cluster, a Docker host, a server or VM, a cloud account? | It decides the deploy page. See [Where to run it](#where-to-run-it) |
| What hostname will it have, and who controls its DNS? | The GitHub App is registered with it, so it must be settled first. See [The address](#the-address) |
| What serves HTTPS there today? | An ingress, a load balancer, a reverse proxy, a tunnel or nothing yet |
| Can the internet reach that place? | github.com has to reach one path |
| Who owns the repositories? One organisation, a personal account, several organisations, a GitHub enterprise? On github.com or on a GitHub Enterprise Server? | It decides how the GitHub App is made, and sometimes whether one PullCue is enough. See [GitHub](#github) |
| Is it one Slack workspace, or Enterprise Grid? Do apps need an admin's approval? | It decides how the Slack App is made, and whether someone has to wait. See [Slack](#slack) |
| Where do they keep secrets now? | PullCue fits in with it. See [Secrets storage](#secrets-storage) |
| Is the user an owner of the GitHub organisation? Can they install Slack Apps? | If not, other people have a part to do. Find out who early |
| Must it run as more than one copy, or without a disk? | Only then is the default data store the wrong one. See [Data](#data) |

Once you know enough, tell the user the plan in a few lines: where it runs, its address, who makes each app, where the secrets go, and what you still need from them. Agree it before you deploy anything.

## Facts to advise from

### Where to run it

| They have | Recommend | Check |
|---|---|---|
| A Kubernetes cluster they already run | [The Helm chart](kubernetes.md) | Helm 3.8 or later, an ingress controller serving HTTPS, and a default storage class, which `kubectl get storageclass` shows |
| A Linux server or VM, such as EC2 | [The deb or rpm package](standalone.md), which adds a systemd service. Use [Docker](container.md) if that is how they run everything else | The CPU, amd64 or arm64, and what will serve HTTPS |
| A Docker or Podman host | [The container](container.md) | A volume for `/data`, and a reverse proxy |
| Only a laptop, for a trial | [The tarball](standalone.md#trying-it-on-your-own-machine) on Linux, or the container on macOS and Windows, which have no build of their own | A tunnel with an address that stays the same |
| Another container platform, such as ECS | The container, if the platform meets the list below | There is no page for it, so say so |

Don't suggest building a cluster for PullCue. One small VM is enough for any size of organisation.

Some clusters have rules of their own. The chart has values for an image mirror or a digest, a service account that already exists, extra pod labels, node selectors and tolerations, and both security contexts. Take their names from [Helm values](configuration.md#helm-values): Helm ignores a value the chart does not have, and gives no error. With the default security contexts, the pod passes Kubernetes' restricted Pod Security Standard.

On a platform with no page, the container needs all of these:

- **It is always running,** with CPU between requests. Scaling to zero, or CPU only during a request, cuts the connection to Slack. A platform that only runs functions cannot host it.
- **One copy at a time, with a disk at `/data` that outlives it,** when the built-in data file is used. Only one process can have the file open, so an update has to stop the old copy before it starts the new one. Many platforms do the opposite by default. With Firestore or Postgres neither applies.
- **The disk is writable by user 65532,** which the image runs as.
- **Environment variables** for the settings and secrets, and HTTPS in front of port 8080.
- **A private way to port 8081,** for the status page. See [The address](#the-address).
- **`/healthz` as the health check,** allowing up to two minutes for a start, since PullCue checks GitHub and Slack before it listens.

Install the latest release candidate, and tell the user that it is one. It is the newest version on the [releases page](https://github.com/pullcue/pullcue/releases) that ends in `-rc.` and a number, such as `0.1.0-rc.1`, and GitHub marks it as a pre-release. Use that version, without the `v` of its tag, in place of the `0.1.0` in the commands. Add `--version` and the version to every `helm install` and `helm upgrade` of PullCue's chart, because Helm does not find a release candidate without it. If there is no release candidate there, or you cannot see the page, tell the user and stop: there is nothing to install without one.

### The address

The address is `PULLCUE_BASE_URL`, or `baseURL` in the chart, such as `https://pullcue.example.com`. Give PullCue a hostname of its own, because its paths start at the root.

- **It must be final before the GitHub App is created.** Changing it later means [editing the GitHub App by hand](maintenance.md#changing-the-address).
- **It should be HTTPS from the start.** The setup page shows secrets, and it can create the Slack App only over HTTPS.
- **Route two path prefixes to PullCue,** `/github/` and `/setup`, and nothing else unless the user wants the status page at the address, as below. The chart's Ingress does this.
- **The status page is not at the address,** unless the user chooses that. By default it is only at `/status` on a port of its own, 8081, over plain HTTP and with no sign-in. Only the machine PullCue runs on can reach it, or its pod, unless `PULLCUE_STATUS_LISTEN_ADDR` says otherwise. [Open the page](status-page.md#open-the-page) has how to open it.
- **Port 8081 must stay private.** A container has to set `PULLCUE_STATUS_LISTEN_ADDR=:8081`, or nothing outside it can reach the page. With Docker, publish the port as `-p 127.0.0.1:8081:8081`, with the address in front. On another container platform, let only the people who run PullCue reach it. On Kubernetes, leave the variable unset, because a port-forward works without it.
- **`PULLCUE_STATUS_GITHUB_TEAM` serves the status page at the address as well,** to people who sign in with GitHub. Suggest it when several people look after PullCue, or when port 8081 is hard to reach. `acme/platform` lets in the members of that team, and `*` everyone in the organisation, or the owner alone if a personal account owns the GitHub App. It needs nothing new on GitHub. `/status` must then be routed to PullCue too, which is safe from the internet. The chart's Ingress does it when the variable is in `settings`, and not when it comes from a Secret. Quote the star in `values.yaml`, as `"*"`. Port 8081 keeps working without a sign-in, and is the way in when signing in fails. [The status page](status-page.md#with-a-sign-in-with-github) has the details.
- **`PULLCUE_STATUS_BEHIND_PROXY=true` is the other way to have it there.** PullCue then checks nobody, and it does not start if both variables are set. Suggest it only if something the user already runs makes people sign in. The proxy should let only `/github/` and `/setup` through without a sign-in, and refuse every other path or ask for the sign-in there. Asking only on `/status` is not safe, because the path can be written in other ways. On Kubernetes the chart's Ingress does not route `/status` with this variable, so they make [a second Ingress that asks for the sign-in](kubernetes.md#behind-a-sign-in-of-your-own), for `/status` alone. That is safe beside the chart's, which forwards only `/github/` and `/setup`. [The status page](status-page.md#behind-a-sign-in-of-your-own) has the details.
- **Metrics for Prometheus are off unless the user turns them on,** with `PULLCUE_METRICS_LISTEN_ADDR=:9090`, or `metrics.enabled` in the chart. Suggest them only to someone who already runs Prometheus or something that reads its format. They are at `/metrics` on that port alone, over plain HTTP and with no sign-in, so the port stays private. The chart creates no `ServiceMonitor` or `PodMonitoring`: [Metrics for Prometheus](metrics.md) has an example of each, and every metric. For a user with Grafana, there is a [ready-made dashboard](grafana.md) to import.
- **Port 8080 should not be open to the internet,** because it is plain HTTP, and the setup page shows secrets. With `PULLCUE_STATUS_BEHIND_PROXY=true`, whoever reaches it directly can also read the status page without a sign-in. On a server, close it in the firewall or security group, or have PullCue listen on `127.0.0.1:8080` when the proxy is on the same machine. With Docker, publish it as `-p 127.0.0.1:8080:8080`.
- **PullCue can serve HTTPS itself** from a certificate and key. Prefer a proxy, because PullCue does not obtain or renew certificates.
- **Only `/github/webhook` has to be reachable by GitHub.** The other paths are opened by people's browsers, so they can stay on a VPN. Nothing in front of the webhook path may ask for a sign-in.

[Network access](network.md) has every path and every outbound connection.

### GitHub

| Who owns the repositories | How the GitHub App is made |
|---|---|
| One organisation, also if it is part of a GitHub enterprise | [With one button on the setup page](github-app.md), by an owner of the organisation |
| A personal account | The same, by that person. There are no teams, so channel notifications use repositories and labels. Only that person can link their GitHub account |
| Several organisations in one GitHub enterprise | [By hand](github-app-manual.md), owned by the enterprise, by an enterprise owner. On the setup page this is **Create the GitHub App for an enterprise**, which opens GitHub's form with every field filled in except the webhook secret. An owner of each organisation then installs it |
| Several organisations with no enterprise | One PullCue serves one of them. The GitHub App is private to its owner, and making it public is not a way round that. PullCue uninstalls itself from every account that does not own the GitHub App. A second PullCue needs a Slack App of its own, and two in one workspace would both have the `/pullcue` command |

- **What decides it is how many organisations PullCue will watch,** not whether there is an enterprise. Ask that before suggesting the way by hand.
- **`PULLCUE_GITHUB_OWNER`** is the owner's name as it appears in GitHub's URLs, not its display name. It names an organisation or a personal account. Leave it out if an enterprise will own the GitHub App. For a personal account, the user must be signed in to GitHub as that account when they create the GitHub App. Otherwise GitHub creates it under the account that is signed in, and the setup page refuses it and says how to start again.
- **PullCue needs a GitHub App of its own.** Never give it the credentials of a GitHub App that is used for something else. If one organisation or person owns that app, PullCue would uninstall it from every other account. For the same reason, never suggest transferring PullCue's GitHub App away from the account whose repositories it watches.
- **Only members of the organisation can link their GitHub accounts.** This is GitHub's rule for a private GitHub App. For one that an enterprise owns, it is the enterprise's members. Anyone else, an outside collaborator included, gets GitHub's "page not found" page after `/pullcue connect`. Ask early whether outside collaborators or a personal account's collaborators need personal notifications. If they do, they have to be made members of the organisation, or the personal account's repositories moved to one, which can be free. Never suggest making the GitHub App public instead.
- **GitHub Enterprise Server** needs `PULLCUE_GITHUB_HOST` before PullCue starts. The server, not the internet, then has to reach the webhook path.
- **If a policy says the private key must not pass through a service,** register the GitHub App by hand.
- **It never reads code.** [What the GitHub App can see](github-app.md#what-the-github-app-can-see) lists its permissions, for an owner who asks.

### Slack

- **One workspace:** [from the setup page](slack-app.md#from-the-setup-page). The user pastes a configuration token from Slack into the setup page, then clicks **Allow**. The token can change any of their Slack Apps in that workspace for 12 hours, so they delete it afterwards.
- **Enterprise Grid, for several workspaces:** [from the setup page](slack-app.md#for-an-organisation-from-the-setup-page) too, or [by hand](slack-app.md#for-an-organisation-by-hand). If everyone who needs PullCue is in one workspace, treat it as one workspace.
  - An Org Admin or Org Owner has to do the install. On the setup page, that is within an hour of the Slack App being created. Ask early who it is. If it is not the user, they need the setup page's address and the setup token, and they are the one who gets the block of secrets.
  - Slack has no configuration token for a whole organisation. A token of any of its workspaces works.
  - The user chooses **In several workspaces of an Enterprise Grid organisation** on the setup page, and keeps **An organization** selected on Slack's page.
  - They choose up to 5 workspaces on Slack's page, and an Org Admin can [add more later](slack-app.md#adding-the-slack-app-to-more-workspaces). `/pullcue` does not exist in a workspace that the Slack App was not added to.
  - At each start the log has the warning `could not read the Slack App's ID`, with `team_access_not_granted`. It is expected and needs no fix.
- **No HTTPS, or the user would rather not hand over a configuration token:** [by hand](slack-app.md#by-hand). This way needs nothing from PullCue, so it can also start before PullCue is deployed.
- **If an admin has to approve apps,** the best way is for an admin to do the Slack half on the setup page themselves. Otherwise ask for the approval early. The setup page can install the Slack App only within an hour of creating it, and after that it is finished by hand.
- **One Slack App for each PullCue.** Two that share one take each other's events. A trial needs its own.

### Data

PullCue keeps account links, what each person has chosen to be notified about, the notifications set up in channels, a record of open pull requests with the start of their descriptions and of the reviews that request changes, what is waiting to be sent, what it has sent, and for 30 days the name of any account that PullCue uninstalled itself from because it does not own the GitHub App. There are three stores, and no others: not MySQL, Redis or DynamoDB.

- **[The built-in file](datastore-file.md)** is the default, and right for nearly everyone. It needs a disk that outlives PullCue, and allows one copy. On Kubernetes that means one replica and a PersistentVolumeClaim (PVC) mounted at `/data`. The Helm chart creates the PVC. If the user writes their own manifests, check that they have one: without it, every account link, setting and channel notification is lost when the pod is replaced.
- **[Cloud Firestore](datastore-firestore.md)** is for running several copies, or with no disk. It needs a Google Cloud project, though PullCue can run anywhere.
- **[Postgres](datastore-postgres.md)** is for the same, where the user already runs Postgres 15 or later. It needs PullCue 0.2.0 or later. PullCue keeps one table there. It signs in with a password, or to Google Cloud SQL as a service account, with no password and no proxy. The address goes in `PULLCUE_STORE_URL`, and never has the password in it: that is the secret `PULLCUE_POSTGRES_PASSWORD`. Ask whether PullCue may create its table or the database team creates it, because the two need different rights. On Cloud SQL, ask before you turn on the flag for IAM login: the `gcloud` command removes every other flag that it does not repeat.

One copy is not a risk to argue about: after a restart, PullCue [catches up on what it missed](maintenance.md#stopping-and-restarting). The data can be moved to another store later.

To move a working PullCue to Firestore or Postgres, follow [Keep the data in Firestore](datastore-firestore.md) or [Keep the data in Postgres](datastore-postgres.md) in its order: prepare the database, set the setup token before the new address or together with it, restart in setup mode, check that "Data store" says "Working", copy the data with `pullcue copy-store` while PullCue is still in setup mode, run the same command again to check the copy, then remove the setup token. Nothing copies the data by itself. To go from Firestore to Postgres, or the other way, move back to the built-in file first, because the two pages cover only moves from the file and back to it. Without the token, PullCue starts work on an empty database, so the token stays until the second run has found every record already there. On Kubernetes, `persistence.enabled` stays `true` until then too. If the move fails before the token is removed, `pullcue.db` can be the only complete copy of the data, so never delete it or its volume. The section "Giving up the move" on either page returns PullCue to the file.

PullCue opens its store in setup mode too. The setup page has a section "Data store" that says "Working", or "Cannot be opened" with the reason. It also has a link, "Change data store", to [how to change to another store](datastore.md#changing-to-another-store), and changes nothing itself. Setup can go on while the store cannot be opened, but PullCue will not start without the setup token until it can. After a fix outside PullCue, such as a role granted in Google Cloud or a right granted in Postgres, loading the page again is enough.

In setup mode the store also keeps [what was done on the setup page](datastore.md#what-the-setup-page-keeps), for 30 days after the last change: which app was created, when, where it was installed, and whether its block was marked as saved. It never holds a secret. So the setup page still shows a half as done after a restart, before its secrets are added. If the store does not outlive a restart, or could not be opened at any time before the restart, PullCue forgets this at the restart, and the half shows as not set up. While "Data store" says "Cannot be opened", a half that was done can show as not set up too. Have the user correct the store and load the page again before anyone creates an app.

### Secrets storage

| They use | Page |
|---|---|
| Kubernetes, and no secret manager | [Kubernetes Secrets](secrets-kubectl.md). It also covers Sealed Secrets and SOPS |
| Doppler | [Doppler](secrets-doppler.md) |
| A server or a Docker host | [An env file](secrets-env-file.md) |
| Vault, External Secrets, a cloud's secret manager or anything else | [Another secret manager](secrets-other.md). PullCue has no code for any of them. It reads environment variables, or files named by variables ending `_FILE` |

### Alerts

PullCue can post in Slack when something is wrong with the deployment itself, such as failing webhooks. The messages are for whoever runs it. They are off until `PULLCUE_ALERTS_TO` is set. See [Alerts in Slack](alerts.md).

- **Suggest them for a real install.** Nobody looks at a status page every day. A trial does not need them.
- **The variable takes one Slack ID, not a name:** a channel's, such as `C0123456789`, or a person's, such as `U0123456789`. Suggest a channel, since a person can leave Slack. A name stops PullCue when it starts. The ID is not a secret, so the user can paste it into the chat.
- **The channel must exist first.** PullCue does not create it.
- **PullCue joins a public channel by itself.** For a private one, which suits alerts better, the user types `/invite @PullCue` there.
- **They need no step of their own in the install.** Set the variable with the other settings when you deploy, or add it at the end and restart.
- **A quiet channel is not proof of health.** PullCue posts nothing while it is stopped or in setup mode, or when Slack refuses its token. If the user depends on PullCue, suggest that something they already run also watches `/healthz`.

### The log

PullCue writes its log as text. If the user's log system reads JSON from a container's output, such as Google Cloud Logging, suggest `PULLCUE_LOG_FORMAT=json`. On Kubernetes it goes under `settings`, and the example `values.yaml` has it already. Leave `PULLCUE_LOG_LEVEL` unset: `debug` is for developing PullCue, and nothing in this guide needs it.

For a user with Grafana Cloud, or with a Loki of their own, [Logs in Grafana](grafana-logs.md) has a Grafana Alloy configuration for each install method and a dashboard to import. The dashboard needs the JSON log and the label `service_name="pullcue"`. The token for Loki is a secret: have the user put it in Alloy's configuration themselves.

## How an install goes

This is the order, and how you know each part is done.

1. **Decide.** The plan is agreed, the hostname is final, and the people who own GitHub and Slack know they are needed.
2. **Deploy.** PullCue runs with its address, the GitHub owner and a setup token, and no credentials. The log has the line `PullCue is in setup mode`. The user opens `/setup` at the public address and signs in. Don't go on until that works from a browser, because GitHub sends them back there.
3. **Create the GitHub App and install it.** The user, or an organisation owner, does this on the setup page. It ends with the file `pullcue-github-secrets.env`, and the setup page naming the repositories it can see.
4. **Create the Slack App.** The same, by someone who can install Slack Apps. It ends with the file `pullcue-slack-secrets.env`. Steps 3 and 4 can be done in either order.
5. **Add both blocks, then restart.** Use [the page for their store](secrets.md#pick-your-store). PullCue stays in setup mode, which is normal, and the setup page says whether each half works. Go on when both say "Working", and the section "Data store" does too.
6. **Remove the setup token, then restart.** This is what starts PullCue. The page for their store has the commands. The last start in the log, from the last `PullCue is starting, configuration loaded`, no longer has `PullCue is in setup mode`, and the setup page answers "not found".
7. **Verify.** Follow [Start and verify](verify.md): the log, the status page, then a real pull request posted in a test channel. The install is not proven until `/pullcue connect` and one webhook have worked, since PullCue checks neither the client secret nor the webhook secret when it starts. Signing in to the status page with GitHub, if they chose that, proves the client secret too. If alerts are on, their first message should be in the channel too.
8. **Tidy up.** Delete every copy of the two block files, and delete Slack's configuration token if they used one.

When someone else does step 3 or 4, offer to write them a short message: what it is for, the setup page's address, the page of this guide to follow, and what to send back. The setup token and the block travel by a shared password vault or similar, never in that message. They do their half on the setup page, save the block, click **I have saved it** and pass the block on. Until the secrets are added, the setup page shows that the half was done. After a restart it also gives the day. It knows less of an app made by hand: of a GitHub App, at most that one was installed, and of a Slack App, only that its tokens were checked there.

After a restart, a card on the setup page can say these things about a half whose secrets PullCue does not have:

| The card says | What it means, and what to do |
|---|---|
| "Created here on", "Created and installed on" or "Checked on", and a day | The app exists, so don't create it again. The card says what is left, which is to get the block from whoever saved it, add it to PullCue and restart, and for a GitHub App that was not installed yet, to install it. If a "Checked on" card says that the secrets were not marked as saved, and nobody has them, both tokens can be copied from the Slack App's settings again |
| "Created, secrets not saved" or "Installed, secrets not saved" | PullCue restarted before anyone clicked **I have saved it**. Ask whether someone has the block all the same. If not, the GitHub App needs new secrets, or is deleted and created again, and the Slack App's two tokens can be copied from its settings. See [Troubleshooting](troubleshooting.md#the-setup-page) |
| "Created, not checked", "Installed, not checked" or "Installed, check not passed" | "Created, not checked" is for a GitHub App which PullCue knows nothing else about, usually one registered by hand. Install it and collect its secrets if that is not done, then add them and restart. The other two are for the Slack App. "Not checked" means that Slack could not be reached, and "check not passed" that the check found a problem with the tokens. The link on the card leads to a page that checks both tokens again and gives the reason. Do that before adding them |
| "In progress", for the Slack App | It was created and not installed. It can be installed from its own settings on Slack. Its two tokens are then pasted into the page for a Slack App made by hand, which checks them and gives the block |
| "Not set up" | If "Data store" says "Cannot be opened", correct that first and load the page again. If the log has `setup progress could not be read`, load the page again too. Otherwise nothing was done here in the last 30 days, the store did not keep it, or the GitHub App was deleted, which the card says. Ask whether an app was made by hand |

None of these says that the half works. Only "Working" does, once PullCue has the secrets. A card that says "PullCue has the secrets of another" app names the one created on the setup page: either its block should replace the secrets, or that app is a leftover to delete. The line stays after it is deleted, because PullCue cannot see that, and does no harm. The same goes for a line that an earlier GitHub App was created here and PullCue cannot check it. Tell the user to delete that one, unless they have already.

The setup page may also say that the GitHub App belongs to one account and is installed on another. Then the user chose the wrong organisation, or made the GitHub App public. Ask which organisation is the right one. If it is the owner, they install the GitHub App there and make it private. If it is the other, they delete the GitHub App on GitHub, set `PULLCUE_GITHUB_OWNER` to that organisation, restart PullCue and create it again. If both are to be served and belong to one GitHub enterprise, the enterprise has to own the GitHub App, [registered by hand](github-app-manual.md). Once PullCue has left setup mode, it uninstalls itself from any account that does not own the GitHub App.

Finish by offering [alerts](#alerts), if they are not on yet. Tell the user how to [look after PullCue](maintenance.md), and what their team needs to know: `/pullcue connect` links an account, and `/pullcue add` in a channel sends pull requests there. The [Slack user guide](../usage/slack/index.md) has the rest.

## Mistakes that cost the most

Warn the user before they reach these.

- **Not saving the GitHub block.** GitHub gives the private key once, and PullCue shows the block for an hour at most.
- **Restarting PullCue while a block is unsaved.** The block is in memory, so a restart loses it. The setup page remembers that the app was created, and not its secrets. Two people may be working at once: check that both have saved theirs before you restart, upgrade or change a value.
- **`docker restart` after editing an env file.** Docker reads env files when it creates a container. Remove it and run it again. With Compose, use `docker compose up -d --force-recreate`.
- **Quotes in an env file.** The value is everything after the first `=`, so quotes become part of it.
- **A tunnel address that changes.** The GitHub App keeps the old one, and webhooks stop.
- **More than one copy during setup.** The blocks, and the creating and installing under way, are in one copy's memory. Scale up afterwards.
- **`helm uninstall`, or turning `persistence.enabled` off.** Either one deletes the data volume, and `pullcue.db` with it. When moving to another store, turn it off only after the copy has been checked.
- **Upgrading without a backup of the data store.** A new version may upgrade the data store, and an earlier version then stops with an error that says the store is newer. The only way back is [a backup](maintenance.md#backing-up) made before the upgrade.
- **Removing the setup token too soon.** Without it, missing credentials make PullCue exit instead of showing the setup page.
- **Leaving the setup token set.** PullCue then looks healthy, and `/healthz` answers 200, but it sends nothing. The log has `PullCue is in setup mode`, and the setup page says so at the top.

## When something goes wrong

Read the evidence before you suggest a fix, in this order:

1. **PullCue's log.** It names a missing variable or a refused credential. It does not show a webhook that was refused for its signature, since anyone can send one. The status page's row "Webhooks" does, and so do the GitHub App's **Recent Deliveries** on GitHub.
2. **The setup page or the status page.** While the setup token is set, `/setup` at the address gives each half's state, and the data store's, and the reason. Without it, `/status` on port 8081 does. Only one of the two is ever served. A working PullCue can be [put back into setup mode](troubleshooting.md#opening-the-setup-page-again), and sends nothing until it is taken out again. Use the commands there, which add the token. The ones on the deploy pages write `secrets.env` from nothing, and would delete the credentials in it. If alerts are on, an open one in Slack names the problem, but no alert does not mean no problem.
3. **What reaches PullCue from outside.** From another network, `curl -i https://<address>/github/webhook` gives `405` when the route works, because PullCue takes only POST there. A `404`, a sign-in page or a certificate error comes from whatever is in front.
4. **GitHub's side.** The GitHub App's settings, under **Advanced**, list **Recent Deliveries** with the answer each one got. `503` is normal while PullCue is in setup mode. About a minute after its first start, PullCue asks GitHub to send again the webhooks that installing the GitHub App sent, which shows whether GitHub can reach it.

Then look the symptom up in [Troubleshooting](troubleshooting.md). Every variable and every Helm value is in [Configuration](configuration.md). If neither explains it, say that you don't know, and suggest that the user asks in [a discussion](https://github.com/pullcue/pullcue/discussions), with the log attached. If it looks like a bug in PullCue, suggest [an issue](https://github.com/pullcue/pullcue/issues) instead.
