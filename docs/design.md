# PullCue design: hosting, apps and configuration

Status: built, 2026-12-18, apart from what is noted here. PullCue runs as described here with a Slack workspace install and GitHub on github.com: the configuration files and variables, the embedded store, the Firestore store and the Postgres store, the webhook and callback endpoints, the GitHub App's permissions and events, the Slack App's scopes and Socket Mode, the checks at startup, setup mode and its setup page, the status page, the packaging, and `pullcue copy-store`. Not built yet: the option that restricts PullCue to named organisations and a way to supply account links. The alerts that `PULLCUE_ALERTS_TO` turns on have been tried in a real public channel with one problem, failing webhooks. Not yet in a private channel, as a DM, or with the other problems. No release has been made yet, so nothing described under [Packaging](#packaging) has been published, and the workflows that test and release PullCue have not yet run on GitHub. GitHub Enterprise Server is in the code as described but has not been tested. An enterprise-owned GitHub App has been tried on two organisations of a trial enterprise on github.com, and a Slack org-level install in one workspace of a Grid sandbox. What has not been seen of them is in [implementation.md](implementation.md#open-questions). So is what has not been tried of IAM login to Cloud SQL. An org-level install's workspaces are listed on the status page but not yet at startup.

This document describes PullCue from the outside: how it is hosted, how it connects to GitHub and Slack, what it asks of them, and how it is configured. Other documents cover the rest:

- [features.md](features.md): what PullCue does for its users.
- [implementation.md](implementation.md): how it works inside.
- [installation/](installation/index.md): how a customer installs it, step by step.
- [install-design.md](install-design.md): the reasons behind the install process.
- [layout.md](layout.md): how the code is organised.

## Summary

PullCue watches pull requests on GitHub and tells people in Slack when something needs their attention.

- PullCue is self-hosted. We ship one binary as a tarball, as OS packages and as a container image. The customer runs it on a single machine or on Kubernetes. We run no service on the customer's behalf.
- All configuration is environment variables. They come from the process environment or from two files, `settings.env` and `secrets.env`, and are the same wherever PullCue runs.
- Each customer registers their own GitHub App and their own Slack App, both pointing at their deployment.
- The same binary serves every size of customer, from one repository and a free Slack workspace up to a GitHub enterprise and a Slack Enterprise Grid organisation. Only the app registration and install steps differ.
- Each user links their GitHub account to their Slack account once, by authorising with GitHub from inside Slack.
- PullCue never writes app credentials anywhere. The customer keeps them in `secrets.env` or in their secret store, and PullCue reads them at startup.

## Goals and non-goals

Goals:

- One product for every size of deployment. See [Range of deployments](#range-of-deployments).
- Runs anywhere: on a Kubernetes cluster, on one small server, or on a laptop for testing. Configuration is the same in each.
- A verified mapping from GitHub user to Slack user, with no dependency on the customer's identity provider.
- Support for a GitHub App owned by a personal account, by one organisation, or by an enterprise and installed on several of its organisations.
- Support for a Slack App installed on one workspace, and for one installed across an Enterprise Grid organisation.
- An install that a GitHub org owner and a Slack admin can finish in minutes. The smallest install must not include any enterprise step.
- A permission set small enough to pass an enterprise security review. PullCue does not need read access to source code.

Non-goals:

- A hosted or multi-tenant version of PullCue.
- Public GitHub Apps. A PullCue GitHub App cannot be installed outside the account, organisation or enterprise that owns it.
- Direct integration with Okta or any other identity provider.
- Issuing or renewing TLS certificates. PullCue reads certificate files that something else maintains.
- A chat platform other than Slack, in the first version. See [Other chat platforms](#other-chat-platforms).
- An admin role for day-to-day use. Once PullCue is running, users manage channel notifications and their own settings themselves. The one administrative task is optional: whoever runs the deployment can supply a list of account links. See [Identity](#identity).

## Deployment model

PullCue is a single static binary with no runtime dependencies but the system's CA certificates. One deployment serves one customer: one GitHub App registration and one Slack App installation. The GitHub registration may have several installations. The Slack installation covers either a single workspace or an Enterprise Grid organisation.

### Ways to run it

| Way | What we ship | How configuration reaches PullCue | Suits |
|---|---|---|---|
| Standalone | A tarball, or an OS package that adds a systemd service | `settings.env` and `secrets.env` in the config directory | One server, a laptop, local testing |
| Container | The image | The same two files passed with `--env-file` | Docker hosts and other orchestrators |
| Kubernetes | The image and a Helm chart | Environment variables, set from the chart's values and from the Secrets it names, or mounted files | Clusters, usually with a secret manager |

The image contains the same binary as the tarball. PullCue has no code that depends on how it is hosted. Besides its own data, it writes nothing where it is hosted: not a configuration file, not a Kubernetes Secret, nothing that holds a credential. The reasons are in [install-design.md](install-design.md#pullcue-never-stores-credentials).

### Packaging

GoReleaser builds every artefact from one build of the binary, for Linux on amd64 and arm64. The release workflow runs it when a tag starting `v` is pushed, and then packages and pushes the Helm chart.

| Artefact | Name, for version `0.1.0` |
|---|---|
| Tarball | `pullcue_0.1.0_linux_amd64.tar.gz`, unpacking to a directory of the same name |
| Debian package | `pullcue_0.1.0_amd64.deb` |
| RPM package | `pullcue-0.1.0.x86_64.rpm` |
| Image | `ghcr.io/pullcue/pullcue:0.1.0`, one tag for both platforms |
| Helm chart | `oci://ghcr.io/pullcue/charts/pullcue`, version `0.1.0` |

- **One version number.** The version is the tag without its `v`. The binary carries it, `pullcue --version` prints it, and PullCue logs it when it starts and shows it on the status page. A binary built any other way says `dev`. The chart's version and its app version are the release's version too, and the image tag defaults to it.
- **Pre-releases.** A tag with a pre-release part, such as `v0.1.0-rc.1`, makes a pre-release on GitHub, and its image is not tagged `latest`. Any other release also tags the image `latest`. The tarballs, the packages and a checksum file are attached to the GitHub release.
- **Release notes.** The notes on the GitHub release are the version's section of `CHANGELOG.md`. A pre-release without one gets the section **Unreleased**. The release workflow stops before it publishes anything if there are no notes.
- **The image has an SBOM.** Each platform's image has one attached in the registry, in SPDX form. It lists the base's packages and the Go modules in the binary.
- **Nothing is signed.** The image carries no provenance attestation.
- **Pinned inputs.** The workflows name each GitHub Action by the commit SHA of a release, with its version in a comment, so a tag moved by an action's owner changes nothing here. Dependabot, set in `.github/dependabot.yml`, opens a pull request for each new release of an action and each new build of the image's base.

The image:

- **Its base is distroless,** `gcr.io/distroless/static-debian12:nonroot`, for its CA certificates and its unprivileged user. It has no shell. The Dockerfile names it by digest as well as tag, so two builds of a commit have the same base.
- **It runs as that user,** 65532, in `/data`, which the user can write and where PullCue creates `pullcue.db`. The binary is `/usr/bin/pullcue`, and `LICENSE`, `COPYRIGHT` and `THIRD_PARTY_LICENSES` are under `/licenses/`. It listens on port 8080, and for the status page on port 8081 of the container's own loopback. To publish that second port, whoever runs the container sets `PULLCUE_STATUS_LISTEN_ADDR`.

The Helm chart:

- **Variables.** `baseURL`, `github.owner`, `github.host` and every entry of `settings` become environment variables on the container, so a change of values replaces the pod. Each Secret named in `secretNames` is loaded whole, in list order, and is optional, so the chart installs before the Secrets exist. The chart creates no Secret and no ConfigMap.
- **One pod with the built-in file.** While `persistence.enabled` is true, the chart mounts a volume at `/data` and replaces the pod with the `Recreate` strategy, since two pods cannot open the file. A `replicaCount` above 1 then fails the render with a message. Without persistence it uses a rolling update and mounts nothing at `/data`, so the built-in file cannot be written and another store, Firestore or Postgres, is needed. The chart writes out the rolling update's two limits, at Kubernetes' defaults, so that an upgrade that turns persistence on removes them: Kubernetes refuses `Recreate` while they are set.
- **A deleted pod is not a rollout.** `Recreate` orders upgrades and `rollout restart`. When a pod is deleted, Kubernetes starts its replacement at once, and the new pod exits saying another PullCue has the file open, and restarts, until the old one has stopped. In setup mode it does not exit, and opens the file once it is free and the setup page is loaded. Nothing is opened twice.
- **Probes.** Liveness and readiness use `/healthz`. A startup probe on `/healthz` allows two minutes, because PullCue opens the data store and then checks GitHub and Slack before it listens, for up to 30 seconds for each check. Without it, a slow network would let the liveness probe kill the pod before it ever listened.
- **The pod.** It runs as the image's user with a read-only root file system, no added capabilities and the `RuntimeDefault` seccomp profile, and the volume is given the user's group. These settings are the defaults of `podSecurityContext` and `securityContext`, which a cluster with other rules can change. Its service account's token is not mounted, since PullCue never calls the cluster. The chart creates that account, or uses one the customer names.
- **The image's name.** `image.repository` holds the registry and the path. `image.registry` is empty by default, and replaces only the registry, so a `values.yaml` that names a mirror's full path in `image.repository` works without it. `image.digest` takes the place of the tag.
- **The metrics,** with `metrics.enabled`, have a port named `metrics` on the pod and on the Service, and the chart sets the variable to it. The Ingress never routes there. The chart makes no `ServiceMonitor` or `PodMonitoring`, since a cluster without their custom resources would refuse the release. [metrics.md](installation/metrics.md) has an example of each.
- **The Ingress,** when enabled, takes its host from `baseURL` and routes two path prefixes to PullCue, `/github/` and `/setup`. It routes a third, `/status`, when `settings` has `PULLCUE_STATUS_GITHUB_TEAM`, because PullCue then asks for a sign-in itself. With `PULLCUE_STATUS_BEHIND_PROXY` it does not: the annotations that make an ingress ask for a sign-in apply to all of an Ingress's paths, the webhook among them, so the customer makes a protected route of their own. The chart sees only `settings`, not a variable that comes from a Secret. Nothing else is routed.
- **`tls.secretName`** mounts a TLS Secret and points the two TLS variables at it, and the probes then use HTTPS.

The deb and rpm packages:

- **What they install.** `/usr/bin/pullcue`, a systemd unit, the configuration directory `/etc/pullcue`, owned by root, and the data directory `/var/lib/pullcue`, owned by a system user `pullcue` that the package creates before it installs anything. No configuration file is shipped, so the administrator's two files are never a package's to replace. They depend on the system's CA certificates.
- **The service.** Installing neither enables nor starts it, because it has no configuration yet. An upgrade restarts it if it is running. Removing the package stops and disables it, and leaves the user, `/etc/pullcue` and the data.
- **The unit** runs `/usr/bin/pullcue --config-dir /etc/pullcue` as `pullcue`, in `/var/lib/pullcue`, and restarts it 5 seconds after a failure, however many there have been. systemd's own default gives up after five quick ones, which would leave PullCue stopped, with nobody told, after a problem that passes by itself. It may bind a port below 1024 and has no other capability. Everything is read-only to it but `/var/lib/pullcue`.
- **Their test.** The packages workflow builds the packages of a commit twice, with two version numbers, and runs `dev/packages/check.sh` on the amd64 ones under systemd: the `.deb` on an Ubuntu runner and the `.rpm` in a Fedora container. The check installs the older package, writes the configuration as the install page does, starts the service and loads the setup page. It makes PullCue exit at each start for a while, and checks that the service comes back by itself once the cause is gone. It upgrades to the newer one and checks that the service restarted on it with its configuration unchanged. Then it removes the package, and purges the `.deb`, and checks that the service is stopped and disabled and that the user, the configuration and the data are left. The workflow runs when a version tag is pushed, at the same time as the release workflow, which does not wait for it, and when someone starts it from the Actions tab.

The tarball holds `pullcue`, `LICENSE`, `COPYRIGHT` and `THIRD_PARTY_LICENSES` in one directory. It needs the system's CA certificates, which nearly every system has.

### Storage

PullCue keeps a small amount of data: account links, users' settings, the notifications set up in channels, a record of open pull requests, the notifications waiting to be sent, what each person and channel has been told, a record of alerts, for 30 days the name of any account that PullCue uninstalled itself from because it does not own the GitHub App, and what was done on the setup page. It holds no app credentials. The record of a PR holds its title, the first 2,000 characters of its description, the first 1,000 of what each reviewer who requests changes wrote in their review, its labels and the names of its author and reviewers, since a message is written from it when it is sent. PullCue deletes it 30 days after the PR closes.

The store is a key-value store. The data has no relations, so PullCue needs nothing more, and a backend can be a document database, an embedded file or a SQL database without the rest of PullCue knowing the difference.

`PULLCUE_STORE_URL` selects the backend. There are three:

| Backend | `PULLCUE_STORE_URL` | Suits |
|---|---|---|
| Embedded file, using bbolt | `file:pullcue.db`, the default | Testing, and standalone installs that want no external service |
| Cloud Firestore | `firestore://<project>`, or `firestore://<project>/<database>` | More than one copy of PullCue, and installs that keep no volume |
| Postgres 15 or later | `postgres://<user>@<host>:<port>/<database>`, with parameters | The same, in an organisation that already runs Postgres |

- **Embedded file.** One file and no server, so a standalone install needs nothing else. Only one PullCue process can open the file, so this backend means one replica. On Kubernetes it also needs a persistent volume, which the Helm chart provides by default. See [Packaging](#packaging).
- **Cloud Firestore.** A database in the customer's own Google Cloud project, in Native mode. PullCue finds its Google credentials the standard way, through Application Default Credentials, so on Google Cloud that needs no secret in PullCue's configuration. Elsewhere `PULLCUE_FIRESTORE_CREDENTIALS_FILE` names a key file.
- **Postgres.** One table in a database that the customer runs, on any server or on Google Cloud SQL. The customer's database team creates the table, or gives PullCue the right to create it. PullCue signs in with a password, which is a secret and is never in the address, or with [IAM login](https://cloud.google.com/sql/docs/postgres/iam-authentication) on Cloud SQL: as a Google service account, with a token that Google gives, and with no password and no proxy. An instance that accepts only Google's connectors is reached through the Cloud SQL Auth Proxy.
- **Others.** More backends can follow as customers need them.
- **A store newer than PullCue.** PullCue stops with an error when a later version has converted its data store, at startup and while it runs. See [The store's format](implementation.md#the-stores-format).
- **Moving between stores.** `pullcue copy-store --from <url> --to <url>`, run while PullCue is stopped or in setup mode on another store than the file, copies every record from one store to another, in either direction.

The store's interface, what is kept in it and how old records are removed are in [implementation.md](implementation.md#storage).

### Stopping and restarting

PullCue does not have to run without a break. A restart is the normal way to change its configuration, and one copy is enough for any size of customer.

- **It catches up when it starts.** Within 5 minutes, PullCue asks GitHub which pull requests changed since it last asked, compares them with its own records, and sends the notifications that are still due.
- **After more than 30 minutes it sends one message to each.** A person or a channel that missed several things gets them in one list, as [features.md](features.md#after-an-outage) describes.
- **It asks again every 5 minutes** while it runs. So a webhook that GitHub never sent, or that PullCue could not handle, makes a notification a few minutes late.
- **It tells what is so at present.** What came and went in between is not told, and in rare cases something else is missed. [implementation.md](implementation.md#what-pullcue-can-miss) lists them.
- **The limit is 30 days.** A PullCue stopped for longer can miss what changed before that.
- **Trouble with Slack loses nothing for a day.** What is to be told waits in the store, and PullCue tries again until Slack takes it, for up to 24 hours.

How this works is in [implementation.md](implementation.md#asking-github-what-changed).

### Running more than one copy

A customer who wants no gap during a restart or a node failure can run two or more copies of PullCue.

- **The copies need no coordination.** They have the same configuration and share only the store. There is no leader and nothing extra to set.
- **Their clocks must agree** to within a minute, as machines that set their clocks over the network do. Otherwise two copies can send the same message.
- **The store must allow it.** Firestore and Postgres do. The embedded file does not, because only one process can open it.
- **Setup mode runs as one copy.** The setup page keeps in memory the credentials of a new GitHub App and a new Slack App, the states of GitHub's manifest flow and of the Slack App's install, and what each half has done since PullCue started. It also keeps what was done in the data store, never a credential, in one record that a second copy would overwrite. See [implementation.md](implementation.md#setup-mode).

What makes this safe is in [implementation.md](implementation.md#running-more-than-one-copy).

### Alerts

The status page says what is wrong with a deployment, but only to someone who opens it. PullCue can also post it in Slack, for whoever runs it.

- **Off unless asked for.** `PULLCUE_ALERTS_TO` names one Slack channel, or one user who gets DMs. Nothing else is configured: not the level, the times or which problems.
- **PullCue joins the channel itself** if it is public. A member has to invite it to a private one.
- **One message for each problem.** It is posted once the problem has lasted a while, or at once if the GitHub App is public, which PullCue looks for every five minutes. It mentions nobody, is not repeated, and is edited when the problem is over. Several copies of PullCue post it once between them.
- **The same facts as the status page.** The problems are judged from what the page shows, so the two cannot disagree.
- **They do not replace monitoring from outside.** PullCue cannot post when it is stopped or in setup mode, when Slack is down or refuses the bot token, or when it cannot read its store. A quiet channel is therefore no proof of health. Something else has to watch that PullCue runs, through `/healthz` or the orchestrator. `/healthz` answers in setup mode too.
- **Partial failures are not told of.** Webhooks count as failing only when none is accepted any more, so that one PullCue can never handle does not raise an alert.

The problems, and what to do about each, are on the [install page](installation/alerts.md). How PullCue judges them and sends each alert once is in [implementation.md](implementation.md#alerts).

### Range of deployments

The same binary and the same configuration cover every size of customer.

| | Smallest | Typical | Largest |
|---|---|---|---|
| GitHub | App owned by a personal account, installed on one repository | Org-owned app installed on one organisation | Enterprise-owned app installed on several organisations |
| Slack | Workspace install on the free plan | Workspace install on a paid plan | Org-level install on Enterprise Grid |
| Hosting | Standalone on one machine, embedded file store | Container or Kubernetes | Kubernetes with a secret manager and a managed store |

The three rows are independent, so any combination works. Four rules keep this one product:

- **Nothing at runtime is configured by size.** The binary and the variables are the same in every column. PullCue reads what it has been installed on from GitHub and Slack and adapts.
- **Lists from the start.** GitHub installations and Slack workspaces are both lists. The smallest deployment has one entry in each.
- **Enterprise steps are opt-in.** The setup page's first button registers a GitHub App owned by one account or organisation, and the Slack App's install page leads with a workspace install. Registering by hand for an enterprise is a page of its own that a small customer never opens, and the org-level install is one choice on the page that creates the Slack App, with one workspace chosen already.
- **No paid plan is required.** The first version must not depend on a paid Slack or GitHub plan. Features that do are optional additions.

## Connectivity

| Connection | Direction | Exposure needed |
|---|---|---|
| Slack events and commands | Outbound websocket from PullCue (Socket Mode) | None |
| Slack and GitHub API calls, including asking GitHub every 5 minutes what changed | Outbound from PullCue | None |
| GitHub webhooks | Inbound to PullCue | Reachable from GitHub. For github.com that means the internet. |
| Linking a GitHub account, and signing in to the status page | Browser to PullCue | Reachable from the user's browser only, so an internal hostname works |
| Setup page, and the return to it from GitHub after creating or installing the GitHub App, and from Slack after installing the Slack App | Browser to PullCue, during setup | Reachable from the browsers of the people doing the install |
| Status page | Browser to PullCue, on a port of its own | None. It listens on loopback, and is reached from the same machine or through a forwarded port. A customer can have it served on the main port too, behind a sign-in of their own in front of PullCue, or behind PullCue's sign-in with GitHub. It then needs to be reachable from the browsers of the people who look after PullCue |
| Metrics, if they are turned on | Prometheus to PullCue, on a port of their own | Internal only |
| Health check | Orchestrator to PullCue | Internal only |

The webhook path is the only one that must be exposed to the internet. GitHub publishes its webhook source IP ranges, so customers can allowlist them at the ingress. Every path, and who must reach it, is in [network.md](installation/network.md).

### TLS

PullCue can serve HTTPS itself, or sit behind something that does.

| Mode | Configuration | Suits |
|---|---|---|
| HTTPS | `PULLCUE_TLS_CERT_FILE` and `PULLCUE_TLS_KEY_FILE` are set | A standalone host with nothing in front of it |
| Plain HTTP | Neither is set | Behind an ingress, a reverse proxy or a tunnel that already terminates TLS, and testing on localhost |

- The key file is a secret and should be readable only by the user that runs PullCue.
- Plain HTTP stays the default because most deployments already have TLS in front, and a second layer would only add a certificate to manage.
- `PULLCUE_LISTEN_ADDR` sets the address and port. It defaults to `:8080`.
- The status page's own port is always plain HTTP, since it is on loopback.

PullCue does not obtain certificates. It reads two files, and the customer's existing tooling keeps them current:

| Where | Tool | How it reaches PullCue |
|---|---|---|
| Kubernetes, at the ingress | cert-manager, or the cloud's managed certificates | The ingress or load balancer terminates TLS. PullCue serves plain HTTP. This is the usual arrangement |
| Kubernetes, in PullCue | cert-manager | cert-manager writes the certificate and key to a Secret. The Helm chart mounts the Secret named in `tls.secretName` as files and points the two variables at them. The ingress must then reach PullCue over HTTPS |
| Standalone | certbot or another ACME client | The client writes the files, and restarts PullCue when it renews them |
| Anywhere | The customer's own certificate authority | The customer places the files |

- cert-manager is a widely used Kubernetes add-on that requests certificates from an issuer, such as Let's Encrypt or an internal CA, stores them in Secrets and renews them before they expire.
- PullCue has no code specific to cert-manager or any other tool. It only reads files.
- PullCue reads the certificate and key once at startup, like the rest of its configuration. When the files change, PullCue is restarted. It does not watch them.
- PullCue will not issue or renew certificates itself. A customer who wants that automated uses cert-manager, or manages the files with a tool of their own.

## GitHub App

### Ownership models

The customer chooses how the GitHub App is registered. We support three models.

| Model | Visibility | Where it can be installed | Registration |
|---|---|---|---|
| Personal account | Private | The owning account only | The setup page, using GitHub's manifest flow |
| Org-owned | Private | The owning organisation only | The setup page, using GitHub's manifest flow |
| Enterprise-owned | Internal | Any organisation in the owning enterprise | By hand, with a registration form that the setup page's link fills in |

The first two are the same path on the setup page. The customer names the account or organisation in `PULLCUE_GITHUB_OWNER`, PullCue asks GitHub which of the two it is, and the setup page registers the app there. GitHub's manifest flow does not support enterprise-owned apps, which is why that model is by hand. Registering by hand also works for an organisation, for a customer whose policy says the private key must never pass through a service.

We decided against a further model, an org-owned app flipped to public. It would allow installs outside the enterprise, but anyone on GitHub could install it and send webhooks to the customer's deployment. An app can still be made public by mistake, so PullCue uninstalls itself from every account that does not own the app, and says in its log, on the setup page and on the status page that the app should be private. Approved: developer.

### Who can link

Linking has the user authorise the GitHub App, and GitHub decides who may. Since [a change in June 2025](https://github.blog/changelog/2025-06-24-security-updates-for-apps-and-api-access), an app that is not public can be authorised only by these people:

| Owner of the app | Who can link |
|---|---|
| Personal account | The owner |
| Organisation | Members of the organisation |
| Enterprise | Members of the enterprise |

Anyone else gets GitHub's 404 page and never reaches PullCue. That includes an outside collaborator on a repository PullCue watches. GitHub Enterprise Server has the same rule from 3.19.

GitHub's advice to anyone this affects is to make the app public. PullCue's app stays private, for the reasons above, and the person is made a member of the organisation instead. Membership can come with no access of its own: an organisation's base permission can be "No permission", with access then given for each repository. A member may take up a seat on a paid GitHub plan. Approved: developer.

### Personal accounts

A personal account has repositories and collaborators, but no organisation, no members and no teams. PullCue works there with a few differences:

- **Organisation permissions do not apply.** GitHub only applies them when an app is installed on an organisation. The Members permission is therefore unused, and the account's owner installs the app.
- **No teams.** Channel notifications cannot name a team. They use repositories and labels.
- **Only the owner can link.** See [Who can link](#who-can-link). Collaborators can once the repositories are in an organisation, which can be a free one, and they are members of it.
- **No membership.** Where PullCue would check that a user belongs to an organisation, it checks that they can read a repository instead.

The effect on features is described in [features.md](features.md#a-personal-github-account).

### Installations

- An installation is on one organisation or one personal account. Its owner chooses all repositories or a selected subset, and can change that at any time. PullCue follows the change without a restart.
- An enterprise-owned app can be installed on several organisations. PullCue then serves all of them from one deployment.
- PullCue serves an installation only if it is on the account that owns the app. Another installation usually means that the app has been made public. PullCue uninstalls itself from that account, and tells whoever installed it: "PullCue doesn't support multiple organisations for one PullCue installation, and will now uninstall itself from `<account>`." Webhooks from there are ignored. In setup mode PullCue uninstalls nothing, and the setup page says which account owns the app and which has it installed. An enterprise-owned app is the exception: PullCue accepts every installation of it, because GitHub allows it only on the enterprise's own organisations. For such an app, a configuration option can restrict PullCue to named organisations.
- GitHub also lets an organisation in an enterprise make its app internal, for the enterprise's other organisations. The organisation still owns the app, so PullCue uninstalls itself from the others. To serve several organisations, the enterprise has to own the app.
- PullCue needs a GitHub App of its own. Given the credentials of one that is used for something else and installed on other accounts, it would uninstall that app from them.
- PullCue acts as the app, not as the person who installed it. Nothing depends on that person's account continuing to exist.

### Permissions

The registration declares the permissions and the owner accepts or declines the set as a whole. The expected set is:

| Permission | Level | Why |
|---|---|---|
| Metadata | Read | Mandatory for all apps. Also used to check that a user can read a repository before they add a channel notification for it, and that someone in no organisation PullCue is installed on can read an internal repository there, before they are taken to have left |
| Pull requests | Read | PR state, reviewers, reviews, labels |
| Checks | Read | Check runs on a PR's head commit |
| Commit statuses | Read | Statuses on a PR's head commit |
| Actions | Read | Workflow runs after a PR merges |
| Members (organisation) | Read | Org membership check when linking, the daily check for people who have left, teams in channel notifications, and who may sign in to see the status page |

Contents is deliberately absent; [implementation.md](implementation.md#api-calls) says how PRs on private repositories are read without it. The webhook events PullCue subscribes to are listed in [implementation.md](implementation.md#webhook-events).

Two consequences of this set:

- Members is an organisation permission, so on an organisation only an org owner can install the app. A repository admin can only request it.
- If a later release adds a permission, org owners must approve it before it takes effect. Until then the app keeps running with the old set.

### Visibility of repository data in Slack

PullCue can see every pull request in the repositories it is installed on, whoever ends up reading the Slack message.

- **DMs are safe.** They go to a PR's author, who already has access.
- **Channel posts need care.** A post shows a PR's title, description, author and labels to everyone in the channel, including people who cannot see the repository on GitHub.
- **The guard.** A channel notification names the repositories it applies to, and a user can only create or change one if their linked GitHub account can read those repositories. The person who chooses a channel for a repository's PRs is therefore always someone entitled to see them.

See [features.md](features.md#who-can-manage-channel-notifications).

## Slack App

- The customer creates the Slack App from PullCue's manifest, in one of two ways, and a Slack admin installs it once. The setup page creates it through Slack's API, with a configuration token the customer pastes, and leads on to the install. Or the customer creates it by hand, with a link on the install pages and the setup page that opens Slack's app creation page with the manifest filled in, and the setup page can check its two tokens. The manifest in that link names no address of the deployment, so by hand the Slack App can be created before PullCue is deployed. Users do not install anything individually.
- The app uses Socket Mode, so Slack needs no inbound route to PullCue.
- The bot has eight scopes, each for one need:

  | Scope | Why |
  |---|---|
  | `commands` | The `/pullcue` command |
  | `chat:write` | DMs, channel posts, thread replies, and editing a checks-failed DM or a channel post |
  | `reactions:write` | Follow-ups that add a reaction |
  | `users:read` | A user's Slack user name on the linking confirmation page, their display name in a channel post about their PR, the event that says a user was deactivated and the daily check for it, the name of the user that alerts go to, and the app's own ID at startup, which links to its App Home tab need |
  | `channels:read` | Whether the bot is a member of a public channel, so that channel notifications are not listed, added or saved in a channel where it cannot post, and whether it has to join the one that alerts are posted to |
  | `groups:read` | The same for a private channel |
  | `channels:join` | Joining the public channel that alerts are posted to. PullCue joins no other |
  | `usergroups:read` | Listing the workspace's user groups, so that a channel notification can ping one |

  `channels:read` and `groups:read` read a channel's information and who is in it, never its messages. PullCue asks only about the channel where a notification is listed, added or changed, and the one that alerts are posted to.
- A scope added in a later release takes effect only when a Slack admin adds it to the app and reinstalls the app. Until then the app keeps running with the old set. An app without `channels:read` and `groups:read` works as if PullCue were in every channel, and the log names the two scopes to add.
- User-facing surfaces are a slash command (`/pullcue`), the forms it opens for channel notifications, and the App Home tab for a user's own settings.
- The App Home has its Home tab and its Messages tab, which is where PullCue's DMs appear. The Messages tab is read-only, because PullCue reads no message sent to it. Slack tells a user there that sending messages to the app is turned off, and `/pullcue` is typed in a channel or another conversation instead.
- The app's name in Slack is PullCue, and its command is `/pullcue`.
- None of this needs a paid Slack plan. On the free plan PullCue counts as one of the 10 apps a workspace may install.

### Install models

The customer chooses how the Slack App is installed. We support two models.

| Model | Where it works | Who installs | Reach |
|---|---|---|---|
| Workspace | Any workspace on any plan, including one inside a Grid organisation | A workspace admin | Members of that workspace |
| Org-level | Enterprise Grid only | An Org Admin or Org Owner | Every workspace the Org Admin adds the app to |

- The install page leads with a workspace install. A Grid customer whose engineers all sit in one workspace can use it too.
- The registrations differ by one manifest setting, `settings.org_deploy_enabled: true`, which the install page's second link sets, and so does the setup page when the customer chooses an organisation.
- Both models produce one bot token and one app-level token, and Socket Mode works with both, so the environment variables are identical.
- There is no configuration setting for the install model. PullCue asks Slack which one it is running under.

### Org-level installs

- Installing at org level does not by itself add the app to any workspace. The Org Admin adds it to up to 5 on Slack's install page, or to any afterwards from the admin dashboard, and can change the selection at any time. PullCue follows the change without a restart.
- People in workspaces the app has not been added to cannot use PullCue.
- On Grid a person has one Slack identity across the whole organisation, so they link their GitHub account once, whichever workspace they do it from.

## Other chat platforms

Slack is the only chat platform PullCue supports. Support for an alternative, such as Microsoft Teams or Discord, is a future feature. It is not designed yet. The first version is built so that adding one does not mean rewriting the rest.

Slack does three things for PullCue:

| Role | What it covers | On Slack |
|---|---|---|
| Delivery | Sending DMs and channel posts, and the follow-ups to them | The bot's messages, thread replies and reactions |
| Configuration | Where users link their accounts, choose their notifications and edit channel notifications | The `/pullcue` command, the channel notification forms and the App Home tab |
| Identity | Saying who a user is, so that a link can be proven | Slack tells PullCue who ran a command or submitted a form |

- **Delivery sits behind an interface.** The code that decides and sends notifications does not know that Slack delivers them. See [layout.md](layout.md#the-chat-platform).
- **Configuration is built for each platform.** The command, the forms and the App Home tab are written for Slack. They sit on top of operations that are not: link an account, change a subscription, add or change a channel notification. Another platform would get its own screens over the same operations.
- **One platform per deployment.** An alternative would take Slack's place in a deployment. It would not run beside it.
- **Each platform brings its own setup.** That means its own app registration, install steps, credentials and connectivity needs. The [Slack App](#slack-app) section above is Slack's.
- **Features may differ between platforms.** Some of what PullCue does in Slack, such as a reaction on a message or a thread reply that is also sent to the channel, may have no equivalent elsewhere.

## Identity

PullCue has to know which Slack user a GitHub user is. Three things hold however the link is made:

- **Links are proven.** Each user links their own accounts. They start in Slack, which proves their Slack identity, and authorise with GitHub, which proves their GitHub identity. Nobody can link a GitHub account without its owner signing in to it. A person who opens a link that somebody else sent them could still link their own account to that Slack user, which the confirmation page warns about: see [Cases PullCue handles](features.md#cases-pullcue-handles).
- **No identity provider is involved.** The customer's SSO system is not consulted and needs no integration.
- **No user tokens are kept.** PullCue uses the GitHub user token once, to read who the user is, and then discards it.

There is one exception to self-linking. Whoever runs the deployment can supply a list of GitHub-to-Slack account pairs, for service accounts and for people who have not linked themselves. This is the only administrative function PullCue has.

The one other use of a GitHub identity is the status page. The customer can let a GitHub team, or everyone in the organisation, see it at PullCue's address by signing in with GitHub. The same three things hold: the identity is proven, no identity provider is involved, and the user's token is discarded once it has said who they are. No Slack account is involved, and nobody has to have linked one. How it works is in [implementation.md](implementation.md#signing-in).

What linking looks like to a user is in [features.md](features.md#linking-accounts). How it works is in [implementation.md](implementation.md#identity-linking).

## Secrets and configuration

All configuration is environment variables. There is no second format for standalone installs and no hosting-specific setting.

PullCue never writes app credentials anywhere. They live in `secrets.env` or in the customer's secret store, both of which the customer owns, and PullCue holds them in process memory while running.

### Configuration files

PullCue looks in its config directory for two files and loads them if they exist:

| File | Holds | Typical handling |
|---|---|---|
| `settings.env` | Non-secret values | Can be committed and reviewed |
| `secrets.env` | Secrets | Readable only by the user that runs PullCue, kept out of version control |

- The config directory is set with `--config-dir`. It defaults to the working directory, and packages use `/etc/pullcue`.
- Variables in the process environment take precedence over the files, and `secrets.env` takes precedence over `settings.env`. On Kubernetes there are usually no files and everything comes from the environment.
- PullCue does not care which file a variable is in. The split exists so that the two files can be handled differently.
- Each line is `KEY=value`. Lines starting with `#` are comments. There is no quoting, no `export` and no variable expansion. That subset is also accepted by systemd's `EnvironmentFile`, by `docker run --env-file` and by `kubectl create --from-env-file`, so the same files work with all of them.
- The value is everything after the first `=`, as written. A Windows line ending is removed. A line with no `=` is an error that names the file and the line number, but not the line, which may hold a secret.
- A variable set to an empty value counts as unset. Variables PullCue does not know are ignored.
- Relative paths in the `_FILE` variants and the two TLS variables are relative to the config directory. The store file is relative to the working directory.
- PullCue warns at startup if `secrets.env` is readable by other users.
- The files are read once at startup. A change needs a restart.

### Sources for a secret

Customers use different secret managers. Doppler, External Secrets and plain Kubernetes Secrets usually deliver environment variables, while Vault users often prefer mounted files. PullCue accepts both:

- One variable per secret, from the environment or from `secrets.env`.
- A `_FILE` variant of each, which reads the value from a file instead. On a standalone host this lets the GitHub private key stay as the `.pem` file GitHub issued. One trailing newline is removed from the file's content. Setting both a variable and its `_FILE` variant is an error.
- A forgiving private key parser. The key is multi-line and newlines often get mangled in secret pipelines, so PullCue accepts a raw PEM, a PEM with literal `\n` escapes, and a base64-encoded PEM, each in PKCS#1 or PKCS#8 form. The setup page gives the base64 form, because an env file holds one line per value.

### Variables

The Secret column says which file a variable belongs in. The setup page's GitHub block carries the app ID and the client ID with the three GitHub secrets all the same, so that the half is stored as one thing, and PullCue does not mind where a variable comes from.

| Variable | Secret | Purpose |
|---|---|---|
| `PULLCUE_BASE_URL` | No | Hostname PullCue is served at; webhook and callback URLs derive from it |
| `PULLCUE_GITHUB_HOST` | No | Set only for GitHub Enterprise Server |
| `PULLCUE_GITHUB_OWNER` | No | Organisation or personal account that will own the app. Used only by the setup page |
| `PULLCUE_STORE_URL` | No | Storage backend. Unset means an embedded file, `pullcue.db`, in the working directory |
| `PULLCUE_FIRESTORE_CREDENTIALS_FILE` | No | Path to a Google credentials file, for a Firestore store off Google Cloud. The file itself is a secret. Unset means Google's standard discovery |
| `PULLCUE_POSTGRES_PASSWORD` | Yes | Password of the database user, for a Postgres store |
| `PULLCUE_POSTGRES_AUTH` | No | How PullCue signs in to a Postgres store. `password`, the default, or `google-iam` for IAM login on Cloud SQL |
| `PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE` | No | Path to a Google credentials file, for IAM login off Google Cloud. The file itself is a secret. Unset means Google's standard discovery |
| `PULLCUE_LISTEN_ADDR` | No | Address and port to listen on. Defaults to `:8080` |
| `PULLCUE_STATUS_LISTEN_ADDR` | No | Address and port of the status page, which has no sign-in. Defaults to `127.0.0.1:8081` |
| `PULLCUE_METRICS_LISTEN_ADDR` | No | Address and port that serves metrics for Prometheus, and nothing else, without sign-in. Unset means there is no such port |
| `PULLCUE_STATUS_BEHIND_PROXY` | No | `true` serves the status page on the main port too, without sign-in, because what is in front of PullCue protects it. Defaults to `false` |
| `PULLCUE_STATUS_GITHUB_TEAM` | No | The GitHub team, as `org/team`, whose members can see the status page on the main port by signing in with GitHub. `*` means everyone in the organisations PullCue is installed on. Unset means there is no such sign-in. It is a name, so change it if the organisation or the team is renamed. Not together with `PULLCUE_STATUS_BEHIND_PROXY` |
| `PULLCUE_TLS_CERT_FILE` | No | Path to a TLS certificate. Set with the key file to serve HTTPS |
| `PULLCUE_TLS_KEY_FILE` | No | Path to the certificate's private key. The file itself is a secret |
| `PULLCUE_SETUP_TOKEN` | Yes | Puts PullCue in setup mode for as long as it is set, whatever else is configured, and is what the setup page asks for. At least 20 characters |
| `PULLCUE_GITHUB_APP_ID` | No | GitHub App ID |
| `PULLCUE_GITHUB_CLIENT_ID` | No | GitHub App OAuth client ID |
| `PULLCUE_GITHUB_CLIENT_SECRET` | Yes | GitHub App OAuth client secret |
| `PULLCUE_GITHUB_PRIVATE_KEY` | Yes | GitHub App private key |
| `PULLCUE_GITHUB_WEBHOOK_SECRET` | Yes | Verifies webhook signatures |
| `PULLCUE_SLACK_BOT_TOKEN` | Yes | Slack bot token (`xoxb-`) |
| `PULLCUE_SLACK_APP_TOKEN` | Yes | Slack app-level token for Socket Mode (`xapp-`) |
| `PULLCUE_REACTIONS_APPROVED` | No | Emoji names, without colons and separated by commas, that a channel notification's reaction mode adds when a PR is approved. Defaults to `white_check_mark` |
| `PULLCUE_REACTIONS_RE_REVIEW` | No | The same, when a PR needs another review. Defaults to `arrows_counterclockwise` |
| `PULLCUE_REACTIONS_MERGED` | No | The same, when a PR is merged. Defaults to `tada` |
| `PULLCUE_REACTIONS_CLOSED` | No | The same, when a PR is closed without merging. Defaults to `x` |
| `PULLCUE_ALERTS_TO` | No | Where alerts about the deployment are posted: one Slack ID, of a channel (`C` or `G`) or of a user (`U` or `W`), who gets a DM. Anything else stops PullCue at startup. Unset means alerts are off. See [Alerts](#alerts) |
| `PULLCUE_LOG_FORMAT` | No | `text`, the default, writes the log as text on stderr. `json` writes one JSON object per line on stdout, for log systems that read a container's output. Anything else stops PullCue at startup |
| `PULLCUE_LOG_LEVEL` | No | The least severe lines that are logged: `debug`, `info`, the default, `warn` or `error`. Anything else stops PullCue at startup. Nobody who runs PullCue should need `debug` |

## Open questions

- **GitHub flavour.** The design assumes GitHub Enterprise Cloud on github.com, where it has been tried with a trial enterprise whose people have personal accounts. GitHub Enterprise Server and Enterprise Managed Users need checking, mainly for webhook reachability. For managed users there is one more thing to check: whether the GitHub App can read their accounts by ID, which GitHub refuses for a managed user the caller may not see. PullCue does that only when someone's stored login has stopped matching. If the app cannot, a managed user who is renamed is refused in Slack until they link again, and loses their link and settings if they leave one of several organisations.
- **Customers who cannot expose a webhook endpoint.** PullCue asks GitHub every 5 minutes what changed, so most notifications would come without webhooks, a few minutes late. Linking an account would still need GitHub's device flow in place of the OAuth callback, and the status page and the alerts would have to know that no webhooks are expected.
- **Slack Enterprise Grid.** The org-level design follows Slack's documentation. It has been tried in one workspace of a Grid sandbox, and works there. What was tried and what is left to confirm are in [implementation.md](implementation.md#open-questions) and [install-design.md](install-design.md#open-questions).
- **Supplying account links.** How whoever runs the deployment supplies a list of links is not decided. Options are a file named in `settings.env` or a command.
- **Personal accounts.** Support follows GitHub's documentation and has not been tested. The thing to confirm is that a manifest that asks for the Members organisation permission registers and installs cleanly on a personal account.

## References

- [Registering a GitHub App from a manifest](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest)
- [Making a GitHub App public or private](https://docs.github.com/en/enterprise-cloud@latest/apps/creating-github-apps/registering-a-github-app/making-a-github-app-public-or-private)
- [Installing a GitHub App on your enterprise](https://docs.github.com/en/enterprise-cloud@latest/apps/using-github-apps/installing-a-github-app-on-your-enterprise)
- [Permissions required for GitHub Apps](https://docs.github.com/en/rest/authentication/permissions-required-for-github-apps)
- [Configuring Slack apps with app manifests](https://docs.slack.dev/app-manifests/configuring-apps-with-app-manifests)
- [Using Slack Socket Mode](https://docs.slack.dev/apis/events-api/using-socket-mode/)
- [Slack organization-ready apps](https://docs.slack.dev/enterprise/organization-ready-apps)
- [Usage limits for free Slack workspaces](https://slack.com/help/articles/115002422943-Usage-limits-for-free-workspaces)
