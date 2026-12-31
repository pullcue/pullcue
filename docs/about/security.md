# Security and privacy

PullCue Core is self-hosted. It runs on your own system or cluster, with a GitHub App and a Slack App that belong to you. This page details what PullCue Core can read, what it stores and for how long, where secrets are kept, and what it connects to.

PullCue Core sends no usage data or crash reports to PullCue's servers, and it does not check for updates.

PullCue Core's source code is public under the [AGPL-3.0 licence](https://github.com/pullcue/pullcue/blob/main/LICENSE).

## What the GitHub App can do

Every permission is read-only, so PullCue cannot comment on, approve or merge a pull request. It does not request GitHub's **Contents** permission, so it cannot read the files in your repositories.

| Permission | What PullCue uses it for |
|---|---|
| Metadata | Required by GitHub for every GitHub App. PullCue also uses it to check that a person can read a repository before they add it to a channel notification, and, in a GitHub enterprise, that someone who is not a member of your organisation can still read its internal repositories |
| Pull requests | The title, description, author, state, labels, reviewers and reviews of a pull request |
| Checks | Which checks failed on a pull request |
| Commit statuses | The same, for services that report a commit status instead of a check |
| Actions | Whether a workflow failed after a pull request was merged |
| Members (organisation) | The members of your organisation and of its teams |

These permissions allow more than PullCue uses. **Pull requests** also covers the changed lines of a pull request and the comments on them. **Actions** covers workflow logs and artifacts, and **Checks** covers the output of each check, which can quote code. PullCue does not read any of these. GitHub's webhooks also carry more than PullCue needs. PullCue reads the fields it uses and never stores the webhook itself.

When someone connects their account, GitHub's page says that the app can "Act on your behalf". This is GitHub's wording for authorising a GitHub App, and it does not add to the permissions above: an app acting for a person [can only do what both the person and the app have permission to do](https://docs.github.com/en/apps/using-github-apps/authorizing-github-apps#about-github-apps-acting-on-your-behalf).

You choose which repositories the GitHub App is installed on. The setup page creates it as a private app, so only the account that owns it can install it. If a GitHub enterprise owns it, only that enterprise's organisations can.

## What the Slack App can do

| Scope | What PullCue uses it for |
|---|---|
| `commands` | The `/pullcue` command |
| `chat:write` | Sending direct messages and posting in channels |
| `reactions:write` | Adding reactions to its own posts |
| `users:read` | Showing people's Slack names, and detecting when an account is deactivated |
| `channels:read`, `groups:read` | Checking whether PullCue is a member of a public or private channel |
| `channels:join` | Joining the public channel you choose for [alerts](../installation/alerts.md). PullCue does not join any other channel |
| `usergroups:read` | Listing the workspace's user groups, such as `@payments-duty`, so that a channel notification can ping one. It never looks up who is in a group |

PullCue has no scope for reading messages, files or email addresses. `users:read` allows an app to list everyone in the workspace, but PullCue only looks up the people it needs. Slack also notifies PullCue whenever someone's profile changes. PullCue ignores these events unless the account was deactivated.

PullCue connects to Slack with a separate app-level token, whose scope is `connections:write`.

## What PullCue stores

PullCue stores its data in a [data store](../installation/datastore.md) that you configure: a local file, Cloud Firestore in your own Google Cloud project, or a Postgres database that you run.

| Record | What it contains | How long it is kept |
|---|---|---|
| Account links | A person's GitHub login and ID, and their Slack user and workspace IDs | Until they disconnect or leave |
| Notification settings | A person's GitHub login and ID, the repositories they were offered or chose, and the notifications they get for each | Until they leave the GitHub organisation |
| Channel notifications | The repositories, team, labels and channel, who is pinged, and the Slack ID of the person who last saved the notification | Until someone deletes the notification |
| Pull requests | The title, the first 2,000 characters of the description, labels, branch, commit IDs, failed checks and workflows, the logins of the author, reviewers and approvers, and the first 1,000 characters of each review that requests changes | Until 30 days after the pull request closes |
| Queued notifications | The event, the pull request, and the person or channel the notification is for | Until Slack accepts the message, or for 24 hours |

PullCue also keeps records for its own operation, such as which messages it has sent, open alerts, when it last asked GitHub what changed, the names of repositories with a pull request it could not read, what was done on the setup page, and the names of accounts it has uninstalled itself from. None of these records contains a secret.

PullCue does not collect source code or email addresses, and it does not store GitHub user tokens.

Expired records are removed once a day while PullCue is running, and each time it starts, so a record can remain for up to a day after it expires. Removing a record from the data store does not remove it from your backups.

PullCue does not encrypt the local file. It creates the file with permissions that allow only the user PullCue runs as to read it. If you need the data encrypted at rest, use an encrypted disk, and protect your backups in the same way. Firestore data is [encrypted at rest by Google](https://docs.cloud.google.com/firestore/docs/server-side-encryption). In Postgres, encryption at rest is up to the server. The connection to Postgres is encrypted if you [configure it to be](../installation/configuration.md#the-address-of-a-postgres-database), and PullCue logs a warning if a connection to another machine is not.

## When someone leaves or disconnects

- **Disconnecting** removes the links between a person's Slack account and their GitHub accounts. Their notification settings are kept, and apply again if they reconnect.
- **Leaving the GitHub organisation** removes the person's link and their settings. If PullCue serves several organisations, this happens when they leave the last one. In a GitHub enterprise, someone who is still in another of its organisations keeps both for as long as PullCue covers an internal repository, because GitHub still lets them read it.
- **Deactivating a Slack account** removes its links, and channel notifications stop pinging it. The notification settings are kept, because they belong to the GitHub account.
- **Removing a repository from the GitHub App** deletes the records of its pull requests. Channel notifications and settings that name the repository are kept.
- **Uninstalling the GitHub App** from an organisation deletes the records of that organisation's pull requests. Channel notifications are kept. If PullCue serves other organisations as well, people who belong to none of them lose their links and settings after 7 days, unless they can still read an internal repository of your enterprise that PullCue covers. If it serves no other organisation, links and settings are kept.

To remove everything, delete the data store. This is one of the steps in [Uninstalling](../installation/maintenance.md#uninstalling).

A person who has left can still be named in pull request records until those records expire, and in any channel notification that pings them or that they were the last to save.

GitHub and Slack notify PullCue when someone leaves. While it is running, PullCue also checks once a day for anyone it missed. If an organisation uninstalls or suspends the GitHub App while PullCue still serves other organisations, the check for people who have left GitHub waits 7 days, in case the app is installed or unsuspended again. After that, people who belong only to a suspended organisation lose their links and settings as well. Suspending the app does not delete pull request records.

PullCue deletes the pull request records as soon as GitHub tells it that a repository was removed or the GitHub App uninstalled. If it was not running then, it finds out by itself, usually within a day after it is started again. If the GitHub App is installed on a personal account, PullCue cannot check who has left GitHub, so links and settings are kept.

Messages that PullCue has already sent remain in Slack, subject to your workspace's retention settings.

## Who sees private repositories in Slack

A direct message about a pull request is sent only to its author, and only after they have connected their account.

To add or change a channel notification, a person needs a connected GitHub account that can read every repository named in it. PullCue checks this with GitHub each time a channel notification is saved. There is no administrator role that bypasses the check.

A channel post shows the pull request's title, description, repository, author and labels to everyone in the channel, including people who cannot access the repository on GitHub. They can also list the channel's notifications, which name repositories, teams and labels. A channel notification continues to post if the person who saved it later loses access to a repository. See [Post pull requests in a channel](../usage/slack/channels.md#who-can-change-a-channel-notification) for details.

## Where secrets are kept

PullCue needs the GitHub App's private key, client secret and webhook secret, and two Slack tokens. During setup it also uses a setup token. If you use a TLS key, a Google credentials file or a password for Postgres, PullCue reads those as well. It reads its secrets at startup, from environment variables or from files that you manage, and never writes them to its data store or its log.

If you create the apps from the setup page, the page shows you their secrets so that you can save them. PullCue holds these secrets only in memory, for at most an hour after you create the GitHub App, or create or install the Slack App. To create the Slack App, the setup page asks for a Slack configuration token, which can manage your Slack Apps for 12 hours. PullCue uses the token to create the Slack App and set its icon, and does not keep it.

To keep the GitHub App's secrets away from PullCue until you add them yourself, [register the GitHub App by hand](../installation/github-app-manual.md). [Rotating credentials](../installation/maintenance.md#rotating-credentials) explains how to replace each secret.

## How requests are verified

- **Webhooks.** PullCue verifies GitHub's signature on every webhook before reading its contents, and rejects any webhook whose signature does not match.
- **Slack.** Commands and form submissions arrive over a connection that PullCue opens to Slack, so PullCue exposes no address for Slack to call.
- **Connecting accounts.** A person starts in Slack, signs in on GitHub, and then confirms on a page that names both accounts. The link they start from works once, and expires after 10 minutes. PullCue uses GitHub's token only to identify who signed in, and does not keep it. It never matches people by name or email address. People should only open a link that they requested themselves.
- **The setup page.** It is available only while a setup token is set, and you sign in with that token. You remove the token when setup is finished.
- **The status page.** It is served on a separate port, over plain HTTP and without a sign-in. By default the port accepts connections only from the machine PullCue runs on, and in a container [you choose who can reach it](../installation/status-page.md#the-two-ports). You can also [serve the page at your address](../installation/status-page.md#have-the-page-at-your-address), protected by a GitHub sign-in or by your own proxy that requires one.

GitHub must be able to reach `/github/webhook`. For github.com, that means the path is open to the internet. People's browsers must be able to reach `/github/connect`, which can be restricted to your own network. [Network access](../installation/network.md) lists every path.

## What PullCue connects to

- **GitHub,** over HTTPS: github.com and its API, or your own GitHub Enterprise Server. Every 5 minutes, PullCue asks GitHub which pull requests changed. It then reads those that it does not know the latest state of, with their checks and workflow runs. It also reads GitHub's list of the webhooks it sent, to see whether they arrive.
- **Slack,** over HTTPS and an encrypted WebSocket.
- **Google Cloud,** over HTTPS, if you use Firestore as the data store, or if PullCue signs in to Cloud SQL as a Google service account. In the second case, PullCue only asks Google for the token that it signs in with. Where PullCue runs on Google Cloud, it gets its tokens from the machine's metadata server, over plain HTTP that does not leave the machine.
- **Your Postgres server,** if you use Postgres as the data store.

The icons in PullCue's Slack messages are images hosted on `pullcue.dev`. PullCue does not fetch them itself. It gives Slack their addresses, which are the same for every deployment and contain no information about you, your repositories or your pull requests. It also gives Slack the address of the pull request author's picture on GitHub.

## Logs and metrics

PullCue writes its log to standard error, or to standard output when the log format is JSON, and does not send it anywhere else. The log contains the names of repositories, branches, checks, workflows, teams and organisations, along with pull request numbers, commit IDs, and people's GitHub logins and Slack IDs. It does not contain pull request titles, descriptions or review text. Treat the log as internal data, and decide how long to retain it.

[Metrics](../installation/metrics.md) are disabled unless you enable them. They do not name any repository, person, channel or pull request. The metrics port has no sign-in, so keep it on your own network.

## Your responsibilities

- **HTTPS,** from the start of setup, because the setup page displays secrets. PullCue listens on plain HTTP unless you give it a certificate, so either put something in front of it that serves HTTPS, or [have PullCue serve HTTPS itself](../installation/network.md#https).
- **Access to the machine, the data store, the log and the backups.** Anyone who can read the data store can read the pull request text it contains.
- **Updates.** Only the latest release is supported, and PullCue does not check for new releases.
- **Agreements with GitHub, Slack and Google.** Your data passes through your own accounts with these services, under your own terms with them.

The container image runs as an unprivileged user. The Helm chart also gives the container a read-only root file system and drops all Linux capabilities. The Linux packages run PullCue under a dedicated user account.

## Reporting a security problem

To report a vulnerability, use **Report a vulnerability** on the [Security tab of PullCue's repository](https://github.com/pullcue/pullcue/security), or email [security@pullcue.dev](mailto:security@pullcue.dev). Please do not open a public issue.
