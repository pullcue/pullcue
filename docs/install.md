# Pull Cue install process

Status: proposed, 2026-12-17. This describes the install process we intend to build. It is not yet customer-facing documentation. Setup mode, the wizard and the packages are not built yet, so today Pull Cue runs only from a `settings.env` and `secrets.env` written by hand, with apps registered by hand. With the credentials or the base URL missing, it names the missing variables and exits, as [Setup mode](#setup-mode) describes for a half-finished configuration.

The design behind this process is in [design.md](design.md). What Pull Cue checks when it starts is in [implementation.md](implementation.md#startup-validation).

## Overview

The customer installs Pull Cue, which starts in a setup mode. A setup wizard then helps them register a GitHub App and a Slack App, and shows the configuration to save. They save it as two files, `settings.env` and `secrets.env`, or load the same values into their secret store. They restart Pull Cue, which then runs normally.

The process is the same on a laptop, on a single server and on Kubernetes.

Two people are usually involved, and they are often not the same person:

- The owner of the GitHub account: the person themselves for a personal account, an organization owner, or an enterprise owner for an enterprise-owned app.
- A Slack workspace admin, or an Org Admin for an org-level install on Enterprise Grid.

In the smallest install one person often holds both roles. The GitHub and Slack parts can be completed independently and in either order.

There are two paths for the GitHub App, depending on who owns it:

| Path | When to use it | How the app is registered |
|---|---|---|
| [Account-owned or org-owned](#path-a-account-owned-or-org-owned-app) | One personal account or one GitHub organization | The wizard registers it in one click |
| [Enterprise-owned](#path-b-enterprise-owned-app) | Several organizations in one enterprise | An enterprise owner submits a pre-filled form |

There are also two paths for the Slack App, depending on where it is installed:

| Path | When to use it | Who installs it |
|---|---|---|
| [Workspace install](#workspace-install) | One Slack workspace, on any plan | A workspace admin |
| [Org-level install](#org-level-install) | Several workspaces in one Enterprise Grid organization | An Org Admin |

The GitHub and Slack paths are chosen independently, and any combination works. The wizard defaults to path A and the workspace install. One person with one repository and a free Slack workspace follows those two and never sees an enterprise step.

Pull Cue itself is the same on every path: the same binary and the same variables.

## Ways to run Pull Cue

| Way | Install | Where the configuration goes |
|---|---|---|
| Standalone | Unpack the tarball, or install the OS package, which adds a systemd service | `settings.env` and `secrets.env` in the config directory. That is the unpacked directory for the tarball and `/etc/pullcue` for the package |
| Container | Pull the image | The same two files, each passed with `--env-file` |
| Kubernetes | Install the Helm chart | A ConfigMap and a Secret made from the same two files, or the customer's secret manager |

The rest of this document applies to all three. It describes the configuration as the two files. [Saving the configuration](#saving-the-configuration) says where their contents go in each case.

## Before first boot

The customer creates the two files with a few starting values.

`settings.env`:

```
PULLCUE_BASE_URL=https://pullcue.example.com
PULLCUE_GITHUB_OWNER=example-org
```

`secrets.env`:

```
PULLCUE_SETUP_TOKEN=<a random value>
```

- **Base URL.** The address Pull Cue will be served at. The webhook and callback URLs registered with GitHub derive from it, so it must be final before setup.
- **GitHub owner.** The name of the organization or personal account that will own the app. Customers on GitHub Enterprise Server also set `PULLCUE_GITHUB_HOST`.
- **Setup token.** A random value that gates the wizard.
- **Storage.** Nothing to set by default. Pull Cue creates a single file, `pullcue.db`, and keeps its data there. Customers who want Firestore set `PULLCUE_STORE_URL` in `settings.env`.

They also arrange for GitHub to reach Pull Cue. Only the GitHub webhook path needs to be reachable from GitHub. The wizard and the OAuth callback stay internal.

- **On Kubernetes,** an ingress does this and terminates TLS, usually with a certificate from cert-manager or from the cloud provider. Pull Cue serves plain HTTP behind it. A customer who wants Pull Cue itself to serve HTTPS gives the Helm chart the name of a TLS Secret, such as one cert-manager maintains, and the chart mounts it.
- **On a standalone host,** Pull Cue can serve HTTPS itself. The customer sets `PULLCUE_TLS_CERT_FILE` and `PULLCUE_TLS_KEY_FILE` in `settings.env` to the paths of their certificate and key. A tool such as certbot can issue and renew those files. Pull Cue reads them at startup, so the tool restarts Pull Cue after a renewal. A reverse proxy in front of plain HTTP also works.

The options are set out in [design.md](design.md#tls).

## Setup mode

Pull Cue starts in setup mode when it has no GitHub or Slack credentials. It is healthy but does nothing except serve the wizard at `/setup`.

- The wizard requires the setup token.
- Setup mode runs as one copy. In path A the wizard holds the new credentials in memory until it shows them, so a second copy would not have them. On Kubernetes the replica count stays at 1 until setup is finished.
- Once Pull Cue starts with credentials present, the setup endpoint is disabled.
- Setup mode is only for a deployment with none of the credentials. If some are set and others are not, Pull Cue starts in neither mode: it names the variables that are missing and exits with an error, since a half-finished configuration is more likely a mistake than a new install. It does the same when the base URL is not set.

## Path A: account-owned or org-owned app

This path is the same for a personal account and for an organization. The wizard registers the app under whichever `PULLCUE_GITHUB_OWNER` names.

1. **Open the wizard.** The account's owner, or an owner of the organization, opens `https://<host>/setup` and enters the setup token.
2. **Create the GitHub App.** They click one button. Pull Cue sends its manifest to GitHub, the owner confirms the app name, and GitHub redirects back to Pull Cue. The suggested name is PullCue followed by the owner's name, because a GitHub App's name must be unique across all of GitHub. Pull Cue exchanges the returned code for the app ID, private key, webhook secret and OAuth client credentials. GitHub requires this exchange to complete within one hour.
3. **Install the GitHub App.** The wizard links to the app's install page. The owner chooses all repositories or a selected subset.
4. **Save the configuration.** See [Saving the configuration](#saving-the-configuration). In this path Pull Cue holds the credentials in memory, because GitHub returned them to it in step 2.

The private key passes through Pull Cue in this path, which is unavoidable with the manifest flow. Pull Cue does not persist it. A customer who wants a key that Pull Cue's wizard never saw can rotate it in GitHub's UI after setup, or use the manual steps from path B, which also work for an organization.

## Path B: enterprise-owned app

GitHub's manifest flow does not support enterprise-owned apps, so registration is done by hand. The wizard still builds the registration link and prints the instructions.

1. **Choose "enterprise-owned" in the wizard.** The admin enters the enterprise slug. Pull Cue builds a link to `https://github.com/enterprises/<slug>/settings/apps/new` with the name, homepage, webhook URL, callback URL, permissions and events as query parameters.
2. **Generate a webhook secret.** The admin creates one themselves, for example with `openssl rand -hex 32`. The registration link cannot carry it.
3. **Create the app.** An enterprise owner opens the link, pastes the webhook secret into the form, reviews the pre-filled values and submits.
4. **Generate credentials.** On the new app's settings page they note the App ID and Client ID, generate a client secret, and generate a private key, which downloads as a `.pem` file.
5. **Save the configuration.** The wizard shows the `settings.env` and `secrets.env` blocks with placeholders for the values from steps 2 and 4. The admin fills them in locally. The private key can stay as the downloaded file: they save it beside `secrets.env` and set `PULLCUE_GITHUB_PRIVATE_KEY_FILE` to its path. Nothing secret is typed into Pull Cue. See [Saving the configuration](#saving-the-configuration).
6. **Install on each organization.** An owner of each organization opens the app's install link and chooses repositories. Being an enterprise owner is not enough on its own to install on an organization.

No enterprise-level installation is needed. That exists for apps that request enterprise permissions, and Pull Cue requests none.

A team that does not want to use the wizard at all can follow the same steps from a table of field values in the documentation.

## Slack App

The wizard asks whether the app is for one workspace or for an Enterprise Grid organization, and builds the manifest to match. The two manifests differ by one setting.

### Workspace install

1. **Create the app.** A Slack admin clicks a link in the wizard. It opens Slack's app creation page with Pull Cue's manifest pre-filled. The manifest names the app PullCue.
2. **Install to the workspace.** This produces the bot token (`xoxb-`). Many enterprise workspaces require an admin to approve new apps, which can add a wait here. On the free plan the workspace must be below its limit of 10 apps.
3. **Create an app-level token.** In the app's settings they create a token with the `connections:write` scope (`xapp-`). Slack offers no way to automate this step.
4. **Store both tokens.** They add the two tokens to `secrets.env`, or to the secret store, alongside the GitHub values. In path A they can paste them into the wizard instead, so its `secrets.env` block is complete.

This path also works for a single workspace inside a Grid organization. Only members of that workspace can then use Pull Cue.

### Org-level install

1. **Choose "Enterprise Grid organization" in the wizard.** The manifest link then includes `org_deploy_enabled: true`, which lets the app be installed across the organization.
2. **Create the app.** A Slack admin clicks the link and picks a workspace in the organization to hold the app.
3. **Involve an Org Admin.** Only an Org Admin or Org Owner can install at org level. If the person who created the app is not one, they add an Org Admin as a collaborator on the app, or request the install and wait for an Org Admin to approve it.
4. **Install to the organization.** This produces one bot token (`xoxb-`) that covers the whole organization.
5. **Add the app to workspaces.** An org-level install starts in no workspaces. In the organization's admin dashboard, under Integrations and then Installed apps, the Org Admin chooses "Add to more workspaces" and selects them. Nobody can use Pull Cue until this is done.
6. **Create an app-level token and store both tokens.** These are steps 3 and 4 of the workspace install, unchanged.

## Saving the configuration

Pull Cue reads its configuration at startup and never writes credentials anywhere. The variables and the file format are described in [design.md](design.md#secrets-and-configuration).

### What the wizard shows

The wizard ends with two blocks and tells the admin to save each as a file.

`settings.env`:

```
PULLCUE_BASE_URL=https://pullcue.example.com
PULLCUE_GITHUB_OWNER=example-org
PULLCUE_GITHUB_APP_ID=<app ID>
PULLCUE_GITHUB_CLIENT_ID=<client ID>
```

`secrets.env`:

```
PULLCUE_GITHUB_CLIENT_SECRET=<client secret>
PULLCUE_GITHUB_PRIVATE_KEY=<private key, base64-encoded on one line>
PULLCUE_GITHUB_WEBHOOK_SECRET=<webhook secret>
PULLCUE_SLACK_BOT_TOKEN=<xoxb- token>
PULLCUE_SLACK_APP_TOKEN=<xapp- token>
```

- In path A the blocks hold the real GitHub values. Pull Cue has them in memory, because GitHub returned them to it, and shows them a single time.
- In path B the blocks hold placeholders, and the admin fills them in locally.
- The blocks replace the starting files from [Before first boot](#before-first-boot). The setup token is no longer needed and is left out.

### Where the files go

| Way of running | What the admin does |
|---|---|
| Standalone | Saves both files in the config directory and makes `secrets.env` readable only by the user that runs Pull Cue |
| Container | Saves both files and passes each with `--env-file` |
| Kubernetes, plain Secrets | Runs `kubectl create configmap pullcue-settings --from-env-file=settings.env` and `kubectl create secret generic pullcue-secrets --from-env-file=secrets.env` |
| Kubernetes, secret manager | Pastes or imports `secrets.env` into Doppler, Vault or similar, and lets their operator sync it to the cluster |

### Direct write on Kubernetes

In path A on Kubernetes, Pull Cue can create the Secret itself through the cluster API instead of showing the values. This is opt-in:

- It is enabled by a Helm value and needs permission to write one named Secret.
- It suits plain Kubernetes Secrets only. It must not be used where an operator owns the Secret, such as the Doppler operator or External Secrets. The operator would overwrite what Pull Cue wrote.

## Start and verify

1. **Restart Pull Cue.** It starts with credentials present and leaves setup mode.
2. **Startup validation runs.** Pull Cue authenticates as the GitHub App and compares the registration's permissions and events against what it expects. Mismatches appear on the status page and in logs.
3. **Check the status page.** It shows whether GitHub's ping webhook arrived, whether the Slack socket is connected, and how many repositories are visible. It also shows whether the Slack install is workspace or org-level and, for org-level, which workspaces the app has been added to.

## Running locally for testing

A local run is the standalone install on a laptop. Nothing about Pull Cue changes.

1. Unpack the tarball, or build the binary from source.
2. Create `settings.env` and `secrets.env` in that directory, as in [Before first boot](#before-first-boot).
3. Start Pull Cue and open `/setup` on its base URL.

Three things differ from a production install:

- **GitHub must still reach the webhook path.** A tunnel provides that, and `PULLCUE_BASE_URL` is set to the tunnel's address. Slack needs nothing, because Socket Mode connects outwards.
- **Use separate apps.** A test run needs its own GitHub App and Slack App. Slack shares events between all the connections open for one app, so a test instance on the production Slack App would take some of production's events.
- **The store is a file.** Pull Cue creates `pullcue.db` in the working directory. Deleting it resets the identity links, channel rules and notification history.

## After install

- Users set up channel rules, which decide which PRs are posted to which Slack channels. See [features.md](features.md#channel-notifications).
- Users link their accounts with `/pullcue connect`.
- Whoever runs the deployment can optionally supply a list of account links, for service accounts and people who have not linked themselves. See [design.md](design.md#identity).
- On an org-level install, an Org Admin can add the app to more workspaces at any time. Pull Cue picks up the change without a restart.

## Later changes

- **New permissions in a release.** For an account-owned or org-owned app, the owner approves the updated permissions when GitHub prompts them. For an enterprise-owned app, an enterprise owner edits the registration by hand and each org owner approves it. Startup validation reports what is missing in both cases.
- **Key rotation.** The admin generates a new private key in GitHub's UI, updates `secrets.env` or the secret store, restarts Pull Cue and deletes the old key.
- **Base URL change.** The webhook and callback URLs in the GitHub App registration must be edited to match.
- **Moving from a workspace install to an org-level install.** This applies to a workspace that is already in a Grid organization. An admin opts the app in under "Org Level Apps" in its settings, an Org Admin reinstalls it at org level and adds it to workspaces. If the reinstall issues a new bot token, the admin updates `secrets.env` or the secret store and restarts Pull Cue. Identity links are kept.

## Open questions

- **Enterprise pre-fill link.** GitHub documents the query-parameter form for enterprise accounts, but we have not tested it against a live enterprise on github.com.
- **GitHub Enterprise Server and Enterprise Managed Users.** Both paths need checking there.
- **Slack Enterprise Grid.** The org-level install follows Slack's documentation and has not been run against a Grid organization. We also do not know whether moving from a workspace install to an org-level one changes the bot token.
- **One Slack manifest.** If a manifest with `org_deploy_enabled` also installs on a standalone workspace, the wizard's Slack question can go.
- **Growing from one GitHub organization to several.** An org-owned app cannot be installed on a second organization, so the customer would register a new enterprise-owned app with path B and swap the credentials. Identity links are keyed on users and would be kept, but routing data is keyed on the installation ID and would need carrying over. Not designed yet.
- **Local testing and the base URL.** The base URL is registered with GitHub, and free tunnel addresses change between runs. A tester either needs a stable tunnel address or has to edit the test GitHub App each time.
- **Package formats.** Which OS packages to ship besides the tarball. See the open questions in [design.md](design.md#open-questions).

## References

- [Registering a GitHub App from a manifest](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest)
- [Registering a GitHub App using URL parameters](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-using-url-parameters)
- [Creating GitHub Apps for your enterprise](https://docs.github.com/en/enterprise-cloud@latest/admin/managing-github-apps-for-your-enterprise/creating-github-apps-for-your-enterprise)
- [Configuring Slack apps with app manifests](https://docs.slack.dev/app-manifests/configuring-apps-with-app-manifests)
- [Using Slack Socket Mode](https://docs.slack.dev/apis/events-api/using-socket-mode/)
- [Developing Slack apps for Enterprise orgs](https://docs.slack.dev/enterprise/developing-for-enterprise-orgs/)
- [Slack organization-ready apps](https://docs.slack.dev/enterprise/organization-ready-apps)
