# Pull Cue implementation: how it works inside

Status: proposed, 2026-12-16. Nothing here is built yet.

This document describes how Pull Cue does what the other documents promise: the GitHub events it listens for, the API calls it makes, what it stores and what runs on a timer. What Pull Cue looks like from the outside is in [design.md](design.md). What it does for users is in [features.md](features.md).

Names, keys and layouts here are not final.

## Overview

Pull Cue reacts to events. It does not poll.

1. A GitHub webhook arrives. Pull Cue verifies its signature with the webhook secret.
2. Pull Cue updates its record of the pull request, fetching from the GitHub API anything the payload does not carry.
3. It works out what changed, and from that which personal notifications and channel rules apply.
4. For each notification, it claims a key in the store. If the key was already there, the notification has been sent and Pull Cue stops.
5. It calls Slack.

Slack events and commands arrive on the Socket Mode websocket and are handled the same way: verify, read or change the store, reply.

## GitHub

### Authentication

Pull Cue signs a short-lived token with the app's private key and exchanges it for an installation token, which lasts one hour. It keeps one installation token per installation in memory and requests a new one when the old one is about to expire.

### Installations

- Pull Cue treats installations as a list. Every webhook carries an installation ID, and API tokens are minted per installation.
- Everything stored about a repository or a pull request is keyed on the installation ID first.
- The `installation` and `installation_repositories` events tell Pull Cue when an installation is added or removed, or when its repository selection changes.
- An optional setting restricts Pull Cue to named organizations. Installations on any other organization are ignored.

### Webhook events

| Event | Used for |
|---|---|
| `pull_request` | Opened, ready for review, reviewer requested, labelled, new push, closed, merged, reopened |
| `pull_request_review` | Reviews submitted and dismissed, for reviews complete and for approval follow-ups |
| `check_run` | Check runs finishing on a PR's head commit |
| `status` | Commit statuses on a PR's head commit |
| `workflow_run` | Workflow runs finishing on a merge commit |
| `installation`, `installation_repositories` | Changes to where Pull Cue is installed |
| `organization` | A member leaving an organization, so that their link can be dropped. Not sent for a personal account |

### API calls

Pull Cue calls the GitHub API only in response to an event or a user's action.

| Call | When | Permission |
|---|---|---|
| The app's own registration | At startup, for validation | None beyond being the app |
| A PR's review decision, by GraphQL | After a review event | Pull requests |
| Whether each check is required, by GraphQL | After a check fails, for "required checks only" | Checks, Commit statuses |
| A team by its slug | When a rule naming a team is saved | Members |
| Organization membership of a user | After a user links, for the wrong-account warning | Members |
| The owner account's type | In the setup wizard, to tell a personal account from an organization | None |
| A user's permission on a repository | When a rule is saved | Metadata |
| The authenticated user | Once during linking, with the user's own token | None |

The repository permission check uses `GET /repos/{owner}/{repo}/collaborators/{username}/permission` with the installation token. A result of `read` or higher passes.

### Personal accounts

An installation on a personal account differs in three ways:

- GitHub does not apply organization permissions, so the team and membership calls are never made and the `organization` event never arrives.
- The wrong-account warning uses the repository permission check instead of the membership check. It passes if the user can read any repository in the installation.
- Nothing tells Pull Cue that a collaborator was removed, so that does not remove a link.

## Slack

### Connection

Pull Cue opens one Socket Mode websocket with the app-level token and reconnects when Slack closes it. Slash commands, App Home events and button presses all arrive on it.

### Slash commands

There is one slash command, `/pullcue`. The first words of its text choose the action, such as `connect`, `notify` or `rule add`, and the rest are that action's arguments.

- The manifest sets `should_escape` on the command, so a channel or user typed in a command arrives as an ID and not as a name.
- Replies are ephemeral: only the user who ran the command sees them.

### Methods and events

| Method | Used for |
|---|---|
| `auth.test` | Working out the install model at startup |
| `auth.teams.list` | Listing the workspaces of an org-level install |
| `chat.postMessage` | DMs, channel posts and thread replies. `reply_broadcast` gives the `thread_channel` mode |
| `chat.update` | Editing a checks-failed DM when more checks fail |
| `reactions.add` | The `emoji` mode |
| `views.publish` | The App Home tab |
| `users.info` | A user's name for the linking confirmation page |

| Event | Used for |
|---|---|
| `app_home_opened` | Drawing the App Home tab |
| `user_change` | Noticing that a user was deactivated |
| `team_access_granted`, `team_access_revoked` | Changes to the workspaces of an org-level install |

### Telling the install models apart

At startup Pull Cue calls `auth.test`:

- If the response has an `enterprise_id`, the workspace belongs to a Grid organization.
- If `is_enterprise_install` is true, the install is org-level.

### Org-level installs

- Pull Cue treats workspaces as a list, in the same way as GitHub installations. It reads the list with `auth.teams.list` at startup and keeps it current with the two access events.
- The bot token covers every workspace the app has been added to. The methods in the table above do not need to name a workspace.
- Methods that enumerate, such as `users.list` and `conversations.list`, need a `team_id` argument with an org-level token. If Pull Cue comes to use one, it loops over its workspace list and always passes `team_id`. A workspace token accepts the argument and ignores it, so there is one code path.

### The Slack tenant

Wherever Pull Cue stores a Slack user, it stores a tenant ID beside the user ID.

- The tenant ID is the enterprise ID if the workspace belongs to a Grid organization, and the team ID otherwise. Pull Cue uses the enterprise ID whenever a payload carries one.
- On Grid a user has one ID across the whole organization, which is why the tenant is the organization and not the workspace.
- Slack sends the enterprise ID from any Grid workspace, including under a workspace install. Stored users therefore survive a later move from a workspace install to an org-level one.

## Identity linking

The user's view of linking is in [features.md](features.md#linking-accounts).

### The flow

1. `/pullcue connect` or the App Home button arrives from Slack. The signed payload gives the Slack user ID and the tenant ID.
2. Pull Cue replies with an ephemeral link to GitHub's authorize URL. The link carries a `state` value that is signed by Pull Cue, names the Slack user, and expires in 10 minutes.
3. GitHub redirects the user's browser to Pull Cue's callback with a code and the `state`.
4. Pull Cue checks the signature and the expiry, then exchanges the code for a user token and reads the user's numeric ID and login.
5. Pull Cue shows the confirmation page.
6. On confirmation Pull Cue claims the `state` in the store, so that it cannot be used a second time, writes the link, discards the user token and sends the Slack DM.

### The link record

```
link
  github_user_id       -- the key
  github_login         -- cached, refreshed from webhook payloads
  slack_tenant_id
  slack_user_id
  source               -- self_oauth | admin | sso
  linked_at
```

- The key is the numeric GitHub user ID, because logins can be renamed. Webhook payloads carry the ID for authors, reviewers and senders.
- Keying on the GitHub user ID is what makes a GitHub account linkable to only one Slack user. The Slack side is deliberately not unique, so a person with two GitHub accounts can link both.
- A pointer record keyed on the Slack tenant, Slack user and GitHub user ID finds a person's links from the Slack side. `/pullcue disconnect` and deactivation use it.

### When links are removed

| Trigger | How Pull Cue learns of it |
|---|---|
| `/pullcue disconnect` | The slash command |
| The Slack user is deactivated | The `user_change` event. On Grid this means deactivated in the organization. Removal from one workspace does not count |
| The GitHub user leaves every organization with an installation | The `organization` event, followed by a membership check against the other installations |

### Supplied links

Whoever runs the deployment can supply a list of GitHub-to-Slack account pairs. Pull Cue writes them as links with source `admin`. A self-made link for the same GitHub account replaces a supplied one. How the list reaches Pull Cue is not decided.

### Suggested links, later

For organizations with SAML single sign-on, GitHub's GraphQL API exposes each member's SAML name ID, usually the corporate email, next to their GitHub login. Slack's `users.lookupByEmail` turns that email into a Slack user ID. That join needs no identity provider API.

- The planned use is to DM people a "confirm your link" prompt. A setting would let the customer trust the match outright, recorded with source `sso`.
- It needs the `users:read.email` Slack scope, which the first version does not request.
- It is not part of the first version.

## Storage

The store is a key-value store, as [design.md](design.md#storage) explains.

### Interface

A backend implements five operations and nothing else:

| Operation | What it does |
|---|---|
| Get | Reads one record by its key |
| Put | Writes a record, replacing any that exists |
| Create | Writes a record only if the key is absent |
| Delete | Removes a record |
| List | Reads the records whose keys start with a prefix |

- A record is a JSON document. A key is a string built from IDs.
- There are no queries, no joins and no transactions across records. Create is the only operation that must be atomic.
- Put and Create take an optional expiry time. See [Removing old records](#removing-old-records).
- These operations map directly onto a document database, onto an embedded key-value file, and onto a SQL table with a key column and a document column.

### Pointer records

A lookup by anything other than the key uses a second record that Pull Cue writes itself. The link's pointer from the Slack side is one example.

The two writes are not atomic. Pull Cue writes the pointer first and deletes it last, and ignores a pointer whose target is missing.

### Records and keys

| Record | Key | Holds |
|---|---|---|
| Link | `links/<github_user_id>` | See [The link record](#the-link-record) |
| Link pointer | `links_by_slack/<tenant>/<slack_user>/<github_user_id>` | Nothing. The key is the content |
| Used linking state | `link_states/<state_id>` | Nothing |
| Subscriptions | `subscriptions/<tenant>/<slack_user>` | One user's settings: each event on or off, and required checks only |
| Channel rule | `rules/<number>` | The rule's fields, with repositories, team and channel held as IDs, plus who saved it and when |
| Pull request | `prs/<installation>/<repository>/<number>` | Head commit, merge commit and time, every team ever requested, last known review state |
| Merge pointer | `merges/<installation>/<repository>/<merge_commit>` | The PR number, so a workflow run can be matched to its PR |
| Channel post | `posts/<installation>/<repository>/<number>/<channel>` | The rule that posted and the original message's timestamp |
| Sent notification | `sent/<installation>/<repository>/<number>/<event key>` | The Slack message's timestamp, so that a DM can be edited |

- Repositories, teams, channels and users are held by ID, never by name.
- Every record about a pull request has the same path after its first segment. One List by prefix therefore finds everything for a PR, a repository or an installation.
- The event key of a sent notification says which notification it was, for example reviews complete at a given head commit, or a workflow run ID.

### Backends

Embedded file, using bbolt:

- bbolt is pure Go, so the binary stays static.
- The file is created in the working directory. The package's systemd unit sets that to `/var/lib/pullcue`.
- bbolt locks the file, which is why this backend allows only one Pull Cue process.

Cloud Firestore:

- This is Cloud Firestore, not the Firebase Realtime Database. The design assumes Native mode, which is the default for a new database.
- Each of the five operations is a single Firestore call. Create is native, and a prefix listing is a range query on the document ID.
- Credentials come from Application Default Credentials. Off Google Cloud, Google's own `GOOGLE_APPLICATION_CREDENTIALS` variable names a key file.

One shared test suite runs against every backend. The Firestore backend is tested against Google's Firestore emulator.

### Removing old records

Records are removed in two ways: at once when an event makes them pointless, and by a periodic sweep when they have simply aged.

| Record | Removed by an event | Removed by the sweep |
|---|---|---|
| Link and its pointer | See [When links are removed](#when-links-are-removed) | Never |
| Subscriptions | The Slack user is deactivated | Never |
| Channel rule | A user deletes it | Never |
| Used linking state | None | Once its 10-minute life has passed |
| Pull request, with its merge pointer, channel posts and sent notifications | Its repository leaves the installation, or the installation is deleted | A set time after the PR is closed or merged. Proposed: 30 days |

- **Put and Create take an optional expiry time.** It marks when a record may be removed. Closing or merging a PR sets it on that PR's records, and reopening the PR clears it.
- **The sweep is a List and some Deletes.** It reads each kind of record that can expire and deletes those past their time. It needs nothing new from a backend.
- **A backend may do the sweep itself.** Firestore's TTL policies delete documents by a timestamp field, so the Firestore backend can leave the work to them.
- **Expiry is housekeeping, not logic.** A record may outlive its expiry time by a day or more. Pull Cue never relies on a record having gone. Where a time limit matters, as with a linking state or the post-merge window, Pull Cue checks the time itself.

An open PR is kept for as long as it is open. A PR reopened after its records were swept is treated as new.

## Notifications

### The pull request record

Pull Cue keeps one record per open pull request and updates it from webhooks. Comparing an incoming event with the record is how Pull Cue knows that something changed, for example that the review state went from pending to approved.

The record also remembers every team that was ever requested as a reviewer. GitHub removes a team's request when one of its members reviews, so the current request list is not enough to match a rule.

### Sending once

Before it sends, Pull Cue calls Create with the notification's key. If Create reports that the key exists, the notification was already sent, and Pull Cue does nothing. A repeated webhook, or two Pull Cue replicas handling the same event, therefore produce one message.

### Channel rules

- **Evaluation.** When a PR event arrives, Pull Cue reads the list of rules and tests the ones that name the PR's repository. The list is small.
- **Posting.** For each match, Pull Cue calls Create on the channel post's key before posting, so that a PR is posted once per channel.
- **Saving.** A rule is saved by a slash command, whose payload names the Slack user and the channel it was run in. Pull Cue finds the user's link, and calls the repository permission check for each repository the rule names, old and new.
- **Numbering.** A new rule takes the next free number. Pull Cue claims it with Create and tries the following number if another rule got there first.
- **Follow-ups.** Approval, merge and close each list the PR's channel posts by prefix and act on each according to its rule.

### The post-merge window

When a PR merges, Pull Cue writes the merge pointer. A `workflow_run` event is matched to a PR by looking up its head commit there. Pull Cue ignores the run if the merge was more than 24 hours ago. Nothing is scheduled.

## Configuration and startup

### Loading configuration

One loader does all of this and produces one configuration structure:

1. It reads `settings.env` and `secrets.env` from the config directory, if they exist.
2. It lets variables in the process environment override them.
3. It resolves each `_FILE` variant by reading the named file.

The rest of Pull Cue does not know where a value came from or how Pull Cue is hosted. If TLS is configured, the certificate and key are read here too, once.

### Startup validation

- **GitHub.** Pull Cue authenticates as the app and reads back its registration. It compares the permissions and events against what this release expects and reports any mismatch on the status page and in logs. This catches hand-edited registrations and permissions that a newer release needs but that have not been granted.
- **Slack.** Pull Cue calls `auth.test` to work out the install model. The status page shows the model and, for an org-level install, the workspaces the app has been added to. An org-level install that is in no workspaces is reported as a problem, since nobody can use it.

## Timers

Pull Cue polls nothing. These are the only things that run without an event:

| What | How often |
|---|---|
| The sweep of expired records | About once a day. Not needed on a backend that expires records itself |
| Renewing an installation token | When a call finds the cached token close to its one-hour expiry |
| Reconnecting the Slack websocket | When Slack closes it |

## Open questions

- **Required checks lookup.** We believe GraphQL's `isRequired` on check runs and statuses works with Checks and Commit statuses read access, and needs no Administration permission. Not confirmed.
- **Repository permission check.** GitHub documents the endpoint as needing only Metadata: read. How it answers for public and internal repositories, where a user can read without being a collaborator, needs testing.
- **Channel membership check.** Checking that the bot is in a rule's channel when the rule is saved needs `conversations.info`, which needs the `channels:read` and `groups:read` scopes. The alternative is to find out when the first post fails.
- **Member-left event.** We believe the `organization` webhook event is available with Members: read. Not confirmed.
- **Slack Enterprise Grid.** Not tested on a Grid organization. Three things to confirm:
  - That a user's DM conversation with an org-level app is a single conversation across the organization, as DMs between people are.
  - Whether an org-level app can DM a user who is in none of the workspaces it has been added to.
  - What Slack sends when a user is removed from one workspace but stays active in the organization.
- **Workspace that joins a Grid organization.** Users who existed before the migration get new organization-wide IDs, so stored Slack users would need rekeying. Slack offers `migration.exchange` and the `grid_migration_finished` event for this. Not designed yet.
- **SAML lookup permission.** For suggested links, we believe Members: read is enough to read SAML identities. Not confirmed.
- **Embedded store library.** bbolt is proposed. It has not been compared in depth with the alternatives.
- **Retention period.** 30 days after a PR closes is a proposal. It may need to be configurable.

## References

- [Generating a user access token for a GitHub App](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-user-access-token-for-a-github-app)
- [REST API endpoints for collaborators](https://docs.github.com/en/rest/collaborators/collaborators)
- [Permissions required for GitHub Apps](https://docs.github.com/en/rest/authentication/permissions-required-for-github-apps)
- [Developing Slack apps for Enterprise orgs](https://docs.slack.dev/enterprise/developing-for-enterprise-orgs/)
- [bbolt](https://github.com/etcd-io/bbolt)
- [GitHub changelog: SAMLIdentity GraphQL object supports read scope](https://github.blog/changelog/2023-03-30-samlidentity-graphql-object-now-supports-read-scope)
