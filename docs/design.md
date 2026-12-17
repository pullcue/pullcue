# Pull Cue design: hosting, apps and configuration

Status: partly built, 2026-12-17. Pull Cue runs as described here with a Slack workspace install and GitHub on github.com: the configuration files and variables, the embedded store, the webhook and callback endpoints, the GitHub App's permissions and events, the Slack App's scopes and Socket Mode, and the checks at startup, which go to the log. Not built yet: setup mode and its wizard, the Firestore backend, the status page (only the health check is served), packaging (the container image, the Helm chart and the OS packages), the option that restricts Pull Cue to named organizations, and a way to supply account links. Slack org-level installs and GitHub Enterprise Server are in the code as described but have not been tested, and an org-level install's workspaces are not yet listed at startup.

This document describes Pull Cue from the outside: how it is hosted, how it connects to GitHub and Slack, what it asks of them, and how it is configured. Four other documents cover the rest:

- [features.md](features.md): what Pull Cue does for its users.
- [implementation.md](implementation.md): how it works inside.
- [install.md](install.md): how a customer installs it.
- [layout.md](layout.md): how the code is organised.

## Summary

Pull Cue watches pull requests on GitHub and tells people in Slack when something needs their attention.

- Pull Cue is self-hosted. We ship one binary as a tarball, as OS packages and as a container image. The customer runs it on a single machine or on Kubernetes. We run no service on the customer's behalf.
- All configuration is environment variables. They come from the process environment or from two files, `settings.env` and `secrets.env`, and are the same wherever Pull Cue runs.
- Each customer registers their own GitHub App and their own Slack App, both pointing at their deployment.
- The same binary serves every size of customer, from one repository and a free Slack workspace up to a GitHub enterprise and a Slack Enterprise Grid organization. Only the app registration and install steps differ.
- Each user links their GitHub account to their Slack account once, by authorizing with GitHub from inside Slack.
- Pull Cue never writes app credentials anywhere. The customer keeps them in `secrets.env` or in their secret store, and Pull Cue reads them at startup.

## Goals and non-goals

Goals:

- One product for every size of deployment. See [Range of deployments](#range-of-deployments).
- Runs anywhere: on a Kubernetes cluster, on one small server, or on a laptop for testing. Configuration is the same in each.
- A verified mapping from GitHub user to Slack user, with no dependency on the customer's identity provider.
- Support for a GitHub App owned by a personal account, by one organization, or by an enterprise and installed on several of its organizations.
- Support for a Slack App installed on one workspace, and for one installed across an Enterprise Grid organization.
- An install that a GitHub org owner and a Slack admin can finish in minutes. The smallest install must not include any enterprise step.
- A permission set small enough to pass an enterprise security review. Pull Cue does not need read access to source code.

Non-goals:

- A hosted or multi-tenant version of Pull Cue.
- Public GitHub Apps. A Pull Cue GitHub App cannot be installed outside the account, organization or enterprise that owns it.
- Direct integration with Okta or any other identity provider.
- Issuing or renewing TLS certificates. Pull Cue reads certificate files that something else maintains.
- A chat platform other than Slack, in the first version. See [Other chat platforms](#other-chat-platforms).
- An admin role for day-to-day use. Once Pull Cue is running, users manage channel rules and their own settings themselves. The one administrative task is optional: whoever runs the deployment can supply a list of account links. See [Identity](#identity).

## Deployment model

Pull Cue is a single static binary with no runtime dependencies. One deployment serves one customer: one GitHub App registration and one Slack App installation. The GitHub registration may have several installations. The Slack installation covers either a single workspace or an Enterprise Grid organization.

### Ways to run it

| Way | What we ship | How configuration reaches Pull Cue | Suits |
|---|---|---|---|
| Standalone | A tarball, or an OS package that adds a systemd service | `settings.env` and `secrets.env` in the config directory | One server, a laptop, local testing |
| Container | The image | The same two files passed with `--env-file` | Docker hosts and other orchestrators |
| Kubernetes | The image and a Helm chart | Environment variables from a ConfigMap and a Secret, or mounted files | Clusters, usually with a secret manager |

The image contains the same binary as the tarball. Pull Cue has no code that depends on how it is hosted, with one exception: the opt-in step where the wizard writes a Kubernetes Secret, described in [install.md](install.md#saving-the-configuration).

### Storage

Pull Cue keeps a small amount of data: account links, users' settings, channel rules, and a record of open pull requests and the notifications sent for them. It holds no app credentials.

The store is a key-value store. The data has no relations, so Pull Cue needs nothing more, and a backend can be a document database, an embedded file or a SQL database without the rest of Pull Cue knowing the difference.

`PULLCUE_STORE_URL` selects the backend. The initial design has two:

| Backend | `PULLCUE_STORE_URL` | Suits |
|---|---|---|
| Embedded file, using bbolt | `file:pullcue.db`, the default | Testing, and standalone installs that want no external service |
| Cloud Firestore | `firestore://<project>` | The first production backend, on Google Cloud |

- **Embedded file.** One file and no server, so a standalone install needs nothing else. Only one Pull Cue process can open the file, so this backend means one replica. On Kubernetes it also needs a persistent volume.
- **Cloud Firestore.** Pull Cue finds its Google credentials the standard way, through Application Default Credentials. On Google Cloud that needs no secret in Pull Cue's configuration.
- **Others.** More backends can follow as customers need them.

The store's interface, what is kept in it and how old records are removed are in [implementation.md](implementation.md#storage).

### Stopping and restarting

Pull Cue does not have to run without a break. A restart is the normal way to change its configuration, and one copy is enough for any size of customer.

- **It catches up when it starts.** GitHub keeps a log of the webhooks it sent. Pull Cue asks for the ones it missed to be sent again, and then sends the notifications that are still due.
- **The limit is 3 days.** That is how long GitHub keeps the log. A Pull Cue stopped for longer loses the older events.
- **The same mechanism covers failures while running.** A webhook Pull Cue could not handle, for example because Slack was unreachable, is asked for again a few minutes later.

How this works is in [implementation.md](implementation.md#catching-up).

### Running more than one copy

A customer who wants no gap during a restart or a node failure can run two or more copies of Pull Cue.

- **The copies need no coordination.** They have the same configuration and share only the store. There is no leader and nothing extra to set.
- **The store must allow it.** Firestore does. The embedded file does not, because only one process can open it.
- **Setup mode runs as one copy.** See [install.md](install.md#setup-mode).

What makes this safe is in [implementation.md](implementation.md#running-more-than-one-copy).

### Range of deployments

The same binary and the same configuration cover every size of customer.

| | Smallest | Typical | Largest |
|---|---|---|---|
| GitHub | App owned by a personal account, installed on one repository | Org-owned app installed on one organization | Enterprise-owned app installed on several organizations |
| Slack | Workspace install on the free plan | Workspace install on a paid plan | Org-level install on Enterprise Grid |
| Hosting | Standalone on one machine, embedded file store | Container or Kubernetes | Kubernetes with a secret manager and a managed store |

The three rows are independent, so any combination works. Four rules keep this one product:

- **Nothing at runtime is configured by size.** The binary and the variables are the same in every column. Pull Cue reads what it has been installed on from GitHub and Slack and adapts.
- **Lists from the start.** GitHub installations and Slack workspaces are both lists. The smallest deployment has one entry in each.
- **Enterprise steps are opt-in.** The wizard defaults to a GitHub App owned by one account or organization and a workspace Slack install. The enterprise paths are branches that a small customer never sees.
- **No paid plan is required.** The first version must not depend on a paid Slack or GitHub plan. Features that do are optional additions.

## Connectivity

| Connection | Direction | Exposure needed |
|---|---|---|
| Slack events and commands | Outbound websocket from Pull Cue (Socket Mode) | None |
| Slack and GitHub API calls, including reading GitHub's webhook log | Outbound from Pull Cue | None |
| GitHub webhooks | Inbound to Pull Cue | Reachable from GitHub. For github.com that means the internet. |
| GitHub OAuth callback | Browser redirect to Pull Cue | Reachable from the user's browser only, so an internal hostname works |
| Setup wizard | Browser to Pull Cue | Internal only |

The webhook path is the only one that must be exposed to the internet. GitHub publishes its webhook source IP ranges, so customers can allowlist them at the ingress.

### TLS

Pull Cue can serve HTTPS itself, or sit behind something that does.

| Mode | Configuration | Suits |
|---|---|---|
| HTTPS | `PULLCUE_TLS_CERT_FILE` and `PULLCUE_TLS_KEY_FILE` are set | A standalone host with nothing in front of it |
| Plain HTTP | Neither is set | Behind an ingress, a reverse proxy or a tunnel that already terminates TLS, and testing on localhost |

- The key file is a secret and should be readable only by the user that runs Pull Cue.
- Plain HTTP stays the default because most deployments already have TLS in front, and a second layer would only add a certificate to manage.
- `PULLCUE_LISTEN_ADDR` sets the address and port. It defaults to `:8080`.

Pull Cue does not obtain certificates. It reads two files, and the customer's existing tooling keeps them current:

| Where | Tool | How it reaches Pull Cue |
|---|---|---|
| Kubernetes, at the ingress | cert-manager, or the cloud's managed certificates | The ingress or load balancer terminates TLS. Pull Cue serves plain HTTP. This is the usual arrangement |
| Kubernetes, in Pull Cue | cert-manager | cert-manager writes the certificate and key to a Secret. The Helm chart mounts the Secret as files and points the two variables at them |
| Standalone | certbot or another ACME client | The client writes the files, and restarts Pull Cue when it renews them |
| Anywhere | The customer's own certificate authority | The customer places the files |

- cert-manager is a widely used Kubernetes add-on that requests certificates from an issuer, such as Let's Encrypt or an internal CA, stores them in Secrets and renews them before they expire.
- Pull Cue has no code specific to cert-manager or any other tool. It only reads files.
- Pull Cue reads the certificate and key once at startup, like the rest of its configuration. When the files change, Pull Cue is restarted. It does not watch them.
- Pull Cue will not issue or renew certificates itself. A customer who wants that automated uses cert-manager, or manages the files with a tool of their own.

## GitHub App

### Ownership models

The customer chooses how the GitHub App is registered. We support three models.

| Model | Visibility | Where it can be installed | Registration |
|---|---|---|---|
| Personal account | Private | The owning account only | Setup wizard, using GitHub's manifest flow |
| Org-owned | Private | The owning organization only | Setup wizard, using GitHub's manifest flow |
| Enterprise-owned | Internal | Any organization in the owning enterprise | Manual, using a pre-filled registration form |

The first two are the same path in the wizard. The customer names the account or organization, and the wizard registers the app there. GitHub's manifest flow does not support enterprise-owned apps, which is why that model is manual.

We decided against a further model, an org-owned app flipped to public. It would allow installs outside the enterprise, but anyone on GitHub could install it and send webhooks to the customer's deployment.

### Personal accounts

A personal account has repositories and collaborators, but no organization, no members and no teams. Pull Cue works there with a few differences:

- **Organization permissions do not apply.** GitHub only applies them when an app is installed on an organization. The Members permission is therefore unused, and the account's owner installs the app.
- **No teams.** Channel rules cannot name a team. They use repositories and labels.
- **No membership.** Where Pull Cue would check that a user belongs to an organization, it checks that they can read a repository instead.

The effect on features is described in [features.md](features.md#a-personal-github-account).

### Installations

- An installation is on one organization or one personal account. Its owner chooses all repositories or a selected subset, and can change that at any time. Pull Cue follows the change without a restart.
- An enterprise-owned app can be installed on several organizations. Pull Cue then serves all of them from one deployment.
- GitHub already limits where each model can be installed, so Pull Cue accepts any installation it sees. A configuration option can restrict it to named organizations for customers who want that.
- Pull Cue acts as the app, not as the person who installed it. Nothing depends on that person's account continuing to exist.

### Permissions

The registration declares the permissions and the owner accepts or declines the set as a whole. The expected set is:

| Permission | Level | Why |
|---|---|---|
| Metadata | Read | Mandatory for all apps. Also used to check that a user can read a repository before they make a channel rule for it |
| Pull requests | Read | PR state, reviewers, reviews, labels |
| Issues | Read | PR conversation comments arrive as issue comments |
| Checks | Read | Check runs on a PR's head commit |
| Commit statuses | Read | Statuses on a PR's head commit |
| Actions | Read | Workflow runs after a PR merges |
| Members (organization) | Read | Org membership check when linking, and teams in channel rules |

Contents is deliberately absent; [implementation.md](implementation.md#api-calls) says how PRs on private repositories are read without it. The webhook events Pull Cue subscribes to are listed in [implementation.md](implementation.md#webhook-events).

Two consequences of this set:

- Members is an organization permission, so on an organization only an org owner can install the app. A repository admin can only request it.
- If a later release adds a permission, org owners must approve it before it takes effect. Until then the app keeps running with the old set.

### Visibility of repository data in Slack

Pull Cue can see every pull request in the repositories it is installed on, whoever ends up reading the Slack message.

- **DMs are safe.** They go to a PR's author, who already has access.
- **Channel posts need care.** A post shows a PR's title, author and labels to everyone in the channel, including people who cannot see the repository on GitHub.
- **The guard.** A channel rule names the repositories it applies to, and a user can only create or change a rule if their linked GitHub account can read those repositories. The person who chooses a channel for a repository's PRs is therefore always someone entitled to see them.

See [features.md](features.md#who-can-manage-rules).

## Slack App

- The customer creates the Slack App from a manifest that the setup wizard generates, and a Slack admin installs it once. Users do not install anything individually.
- The app uses Socket Mode, so Slack needs no inbound route to Pull Cue.
- The bot has six scopes, each for one need:

  | Scope | Why |
  |---|---|
  | `commands` | The `/pullcue` command |
  | `chat:write` | DMs, channel posts, thread replies, and editing a checks-failed DM |
  | `reactions:write` | Follow-ups that add a reaction |
  | `users:read` | A user's name on the linking confirmation page, the event that says a user was deactivated, and the app's own ID at startup, which links to its App Home tab need |
  | `channels:read` | Whether the bot is a member of a public channel, so that rules are not listed, added or saved in a channel where it cannot post |
  | `groups:read` | The same for a private channel |

  `channels:read` and `groups:read` read a channel's information and who is in it, never its messages. Pull Cue asks only about the channel a rule is listed, added or changed in.
- A scope added in a later release takes effect only when a Slack admin adds it to the app and reinstalls the app. Until then the app keeps running with the old set. An app without `channels:read` and `groups:read` works as if Pull Cue were in every channel, and the log names the two scopes to add.
- User-facing surfaces are a slash command (`/pullcue`), the forms it opens for channel rules, and the App Home tab for a user's own settings.
- The App Home has its Home tab and its Messages tab, which is where Pull Cue's DMs appear. The Messages tab is read-only, because Pull Cue reads no message sent to it. Slack tells a user there that sending messages to the app is turned off, and `/pullcue` is typed in a channel or another conversation instead.
- The app's name in Slack is PullCue, and its command is `/pullcue`.
- None of this needs a paid Slack plan. On the free plan Pull Cue counts as one of the 10 apps a workspace may install.

### Install models

The customer chooses how the Slack App is installed. We support two models.

| Model | Where it works | Who installs | Reach |
|---|---|---|---|
| Workspace | Any workspace on any plan, including one inside a Grid organization | A workspace admin | Members of that workspace |
| Org-level | Enterprise Grid only | An Org Admin or Org Owner | Every workspace the Org Admin adds the app to |

- The wizard defaults to a workspace install. A Grid customer whose engineers all sit in one workspace can use it too.
- The registrations differ by one manifest setting, `settings.org_deploy_enabled: true`, which the wizard adds when org-level is chosen.
- Both models produce one bot token and one app-level token, and Socket Mode works with both, so the environment variables are identical.
- There is no configuration setting for the install model. Pull Cue asks Slack which one it is running under.

### Org-level installs

- Installing at org level does not add the app to any workspace. The Org Admin adds it to workspaces afterwards from the admin dashboard, and can change the selection at any time. Pull Cue follows the change without a restart.
- People in workspaces the app has not been added to cannot use Pull Cue.
- On Grid a person has one Slack identity across the whole organization, so they link their GitHub account once, whichever workspace they do it from.

## Other chat platforms

Slack is the only chat platform Pull Cue supports. Support for an alternative, such as Microsoft Teams or Discord, is a future feature. It is not designed yet. The first version is built so that adding one does not mean rewriting the rest.

Slack does three things for Pull Cue:

| Role | What it covers | On Slack |
|---|---|---|
| Delivery | Sending DMs and channel posts, and the follow-ups to them | The bot's messages, thread replies and reactions |
| Configuration | Where users link their accounts, choose their notifications and edit channel rules | The `/pullcue` command, the rule forms and the App Home tab |
| Identity | Saying who a user is, so that a link can be proven | Slack tells Pull Cue who ran a command or submitted a form |

- **Delivery sits behind an interface.** The code that decides and sends notifications does not know that Slack delivers them. See [layout.md](layout.md#the-chat-platform).
- **Configuration is built for each platform.** The command, the forms and the App Home tab are written for Slack. They sit on top of operations that are not: link an account, change a subscription, add or change a rule. Another platform would get its own screens over the same operations.
- **One platform per deployment.** An alternative would take Slack's place in a deployment. It would not run beside it.
- **Each platform brings its own setup.** That means its own app registration, install steps, credentials and connectivity needs. The [Slack App](#slack-app) section above is Slack's.
- **Features may differ between platforms.** Some of what Pull Cue does in Slack, such as a reaction on a message or a thread reply that is also sent to the channel, may have no equivalent elsewhere.

## Identity

Pull Cue has to know which Slack user a GitHub user is. Three things hold however the link is made:

- **Links are proven.** Each user links their own accounts. They start in Slack, which proves their Slack identity, and authorize with GitHub, which proves their GitHub identity. Nobody can link an account they do not control.
- **No identity provider is involved.** The customer's SSO system is not consulted and needs no integration.
- **No user tokens are kept.** Pull Cue uses the GitHub user token once, to read who the user is, and then discards it.

There is one exception to self-linking. Whoever runs the deployment can supply a list of GitHub-to-Slack account pairs, for service accounts and for people who have not linked themselves. This is the only administrative function Pull Cue has.

What linking looks like to a user is in [features.md](features.md#linking-accounts). How it works is in [implementation.md](implementation.md#identity-linking).

## Secrets and configuration

All configuration is environment variables. There is no second format for standalone installs and no hosting-specific setting.

Pull Cue never writes app credentials anywhere. They live in `secrets.env` or in the customer's secret store, both of which the customer owns, and Pull Cue holds them in process memory while running.

### Configuration files

Pull Cue looks in its config directory for two files and loads them if they exist:

| File | Holds | Typical handling |
|---|---|---|
| `settings.env` | Non-secret values | Can be committed and reviewed |
| `secrets.env` | Secrets | Readable only by the user that runs Pull Cue, kept out of version control |

- The config directory is set with `--config-dir`. It defaults to the working directory, and packages use `/etc/pullcue`.
- Variables in the process environment take precedence over the files, and `secrets.env` takes precedence over `settings.env`. On Kubernetes there are usually no files and everything comes from the environment.
- Pull Cue does not care which file a variable is in. The split exists so that the two files can be handled differently.
- Each line is `KEY=value`. Lines starting with `#` are comments. There is no quoting, no `export` and no variable expansion. That subset is also accepted by systemd's `EnvironmentFile`, by `docker run --env-file` and by `kubectl create --from-env-file`, so the same files work with all of them.
- The value is everything after the first `=`, as written. A Windows line ending is removed. A line with no `=` is an error that names the file and the line number, but not the line, which may hold a secret.
- A variable set to an empty value counts as unset. Variables Pull Cue does not know are ignored.
- Relative paths in the `_FILE` variants and the two TLS variables are relative to the config directory. The store file is relative to the working directory.
- Pull Cue warns at startup if `secrets.env` is readable by other users.
- The files are read once at startup. A change needs a restart.

### Sources for a secret

Customers use different secret managers. Doppler, External Secrets and plain Kubernetes Secrets usually deliver environment variables, while Vault users often prefer mounted files. Pull Cue accepts both:

- One variable per secret, from the environment or from `secrets.env`.
- A `_FILE` variant of each, which reads the value from a file instead. On a standalone host this lets the GitHub private key stay as the `.pem` file GitHub issued. One trailing newline is removed from the file's content. Setting both a variable and its `_FILE` variant is an error.
- A forgiving private key parser. The key is multi-line and newlines often get mangled in secret pipelines, so Pull Cue accepts a raw PEM, a PEM with literal `\n` escapes, and a base64-encoded PEM, each in PKCS#1 or PKCS#8 form. The wizard emits the base64 form, because an env file holds one line per value.

### Variables

The Secret column says which file the wizard puts a variable in. `PULLCUE_GITHUB_OWNER` and `PULLCUE_SETUP_TOKEN` are read but have no use until the wizard is built.

| Variable | Secret | Purpose |
|---|---|---|
| `PULLCUE_BASE_URL` | No | Hostname Pull Cue is served at; webhook and callback URLs derive from it |
| `PULLCUE_GITHUB_HOST` | No | Set only for GitHub Enterprise Server |
| `PULLCUE_GITHUB_OWNER` | No | Organization or personal account that will own the app, for the wizard |
| `PULLCUE_STORE_URL` | No | Storage backend. Unset means an embedded file, `pullcue.db`, in the working directory |
| `PULLCUE_LISTEN_ADDR` | No | Address and port to listen on. Defaults to `:8080` |
| `PULLCUE_TLS_CERT_FILE` | No | Path to a TLS certificate. Set with the key file to serve HTTPS |
| `PULLCUE_TLS_KEY_FILE` | No | Path to the certificate's private key. The file itself is a secret |
| `PULLCUE_SETUP_TOKEN` | Yes | Gates the setup wizard |
| `PULLCUE_GITHUB_APP_ID` | No | GitHub App ID |
| `PULLCUE_GITHUB_CLIENT_ID` | No | GitHub App OAuth client ID |
| `PULLCUE_GITHUB_CLIENT_SECRET` | Yes | GitHub App OAuth client secret |
| `PULLCUE_GITHUB_PRIVATE_KEY` | Yes | GitHub App private key |
| `PULLCUE_GITHUB_WEBHOOK_SECRET` | Yes | Verifies webhook signatures |
| `PULLCUE_SLACK_BOT_TOKEN` | Yes | Slack bot token (`xoxb-`) |
| `PULLCUE_SLACK_APP_TOKEN` | Yes | Slack app-level token for Socket Mode (`xapp-`) |
| `PULLCUE_REACTIONS_APPROVED` | No | Emoji names, without colons and separated by commas, that a channel rule's reaction mode adds when a PR is approved. Defaults to `white_check_mark` |
| `PULLCUE_REACTIONS_MERGED` | No | The same, when a PR is merged. Defaults to `tada` |
| `PULLCUE_REACTIONS_CLOSED` | No | The same, when a PR is closed without merging. Defaults to `x` |

## Open questions

- **GitHub flavour.** The design assumes GitHub Enterprise Cloud on github.com. GitHub Enterprise Server and Enterprise Managed Users need checking, mainly for webhook reachability.
- **Customers who cannot expose a webhook endpoint.** GitHub's device flow would remove the OAuth callback, but webhooks would still need polling or a relay.
- **Slack Enterprise Grid.** The org-level design follows Slack's documentation and has not been tested on a Grid organization. The details to confirm are in [implementation.md](implementation.md#open-questions) and [install.md](install.md#open-questions).
- **Issues permission.** No feature in [features.md](features.md) reads PR conversation comments yet. If none will, Issues: read can be dropped from the set.
- **Supplying account links.** How whoever runs the deployment supplies a list of links is not decided. Options are a file named in `settings.env` or a command.
- **Package formats.** Which OS packages to ship besides the tarball. Not decided.
- **Personal accounts.** Support follows GitHub's documentation and has not been tested. The thing to confirm is that a manifest that asks for the Members organization permission registers and installs cleanly on a personal account.

## References

- [Registering a GitHub App from a manifest](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest)
- [Making a GitHub App public or private](https://docs.github.com/en/enterprise-cloud@latest/apps/creating-github-apps/registering-a-github-app/making-a-github-app-public-or-private)
- [Installing a GitHub App on your enterprise](https://docs.github.com/en/enterprise-cloud@latest/apps/using-github-apps/installing-a-github-app-on-your-enterprise)
- [Permissions required for GitHub Apps](https://docs.github.com/en/rest/authentication/permissions-required-for-github-apps)
- [Configuring Slack apps with app manifests](https://docs.slack.dev/app-manifests/configuring-apps-with-app-manifests)
- [Using Slack Socket Mode](https://docs.slack.dev/apis/events-api/using-socket-mode/)
- [Slack organization-ready apps](https://docs.slack.dev/enterprise/organization-ready-apps)
- [Usage limits for free Slack workspaces](https://slack.com/help/articles/115002422943-Usage-limits-for-free-workspaces)
