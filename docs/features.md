# Pull Cue features: account linking and notifications

Status: proposed, 2026-12-16. Nothing here is built yet.

This document describes what Pull Cue does for its users: how they link their accounts, the Slack notifications it sends and the rules that decide them. How Pull Cue is hosted and connected to GitHub and Slack is in [design.md](design.md). How it works inside is in [implementation.md](implementation.md). How a customer installs it is in [install.md](install.md).

## Summary

Each user links their GitHub account to their Slack account once. Pull Cue then sends two kinds of notification.

- **Personal notifications** are Slack DMs to the author of a pull request. Each user chooses the events they want: their PR has all the reviews it needs, its checks have failed, or a workflow that ran after it merged has failed.
- **Channel notifications** are posts to Slack channels, driven by a list of rules that users maintain. A rule names the repositories it covers and usually matches PRs where a GitHub team is requested as a reviewer, optionally narrowed by labels. Pull Cue posts one message per PR, then reports approval, merge and close against that message in the way the rule says.

Both kinds are built from the same GitHub events and the same record of each PR's state. More events will be added to both. See [Ideas for later](#ideas-for-later).

## Goals and non-goals

Goals:

- Tell a PR author when they need to act, so they don't have to watch GitHub.
- Let a team see the PRs waiting for its review in its own channel, and see them resolve, without each member setting anything up.
- One notification per change of state. A repeated webhook or a re-run check must not send a second message.
- Nothing lost across a restart. A notification that fell due while Pull Cue was stopped is sent when it starts again. See [After Pull Cue has been stopped](#after-pull-cue-has-been-stopped).
- The same behaviour at every size, from one person's repository and one Slack workspace to several GitHub organizations and a Slack Enterprise Grid organization. See [Small and large installations](#small-and-large-installations).
- No paid GitHub or Slack plan needed, in line with [design.md](design.md#range-of-deployments).

Non-goals:

- Replacing GitHub's own notifications or email.
- Assigning reviewers or balancing review load.
- Notifications about issues. Pull Cue only handles pull requests.

## Linking accounts

Pull Cue has to know which Slack user a GitHub user is. Each user makes that link themselves, and it is proven rather than guessed: they start in Slack and authorize with GitHub, so nobody can link an account they do not control. The principles are in [design.md](design.md#identity).

### How a user links

1. The user runs `/pullcue connect` in Slack, or clicks "Connect GitHub" on the App Home tab.
2. Pull Cue replies, visible only to them, with a link to GitHub. The link works once and expires after 10 minutes.
3. The user approves on GitHub.
4. Pull Cue shows a confirmation page naming both identities, for example "Link GitHub @octocat to Slack user Jane Doe?".
5. When the user confirms, Pull Cue stores the link and confirms with a Slack DM.

A person with two GitHub accounts can link both to their one Slack account. A GitHub account can be linked to only one Slack user.

### Cases Pull Cue handles

- **Wrong GitHub account.** People are often signed into a personal account in their browser. After linking, Pull Cue warns the user if the account they linked does not belong to any organization Pull Cue is installed on.
- **Forwarded link.** If a user sends their link to someone else, that person's GitHub account would be tied to the sender's Slack account. The confirmation page in step 4 guards against this.
- **People who have not linked.** They receive no personal notifications and cannot manage channel rules. Channel posts about their PRs name their GitHub login.
- **Bot accounts.** Ignored.

### Unlinking

- `/pullcue disconnect` removes a user's link.
- Pull Cue removes a link itself when the Slack user is deactivated, or when the GitHub user is no longer a member of any organization Pull Cue is installed on.

### Links supplied by the customer

Whoever runs the deployment can supply a list of GitHub-to-Slack account pairs. This is for service accounts and for people who have not linked themselves. It is the only administrative function Pull Cue has.

These links are not proven by their owners, so Pull Cue records which links were supplied and which were self-made. How the list is supplied is not decided. See the open questions in [design.md](design.md#open-questions).

## Personal notifications

### Who receives them

The PR author receives them, if they have [linked their GitHub account](#linking-accounts) and subscribed to the event. Pull Cue sends nothing to an author who has not linked. A channel rule is the way to reach those authors.

### Events

| Event | Sent when | Options |
|---|---|---|
| [Reviews complete](#reviews-complete) | The PR has every approval it needs to merge | None |
| [Checks failed](#checks-failed) | A check on the PR's latest commit fails | All checks, or required checks only |
| [Post-merge workflow failed](#post-merge-workflow-failed) | A workflow run on the merge commit fails after the PR merges | None |

#### Reviews complete

"Every approval it needs" follows the repository's own rules:

- If branch protection or a ruleset requires reviews on the base branch, including code owner reviews, Pull Cue uses GitHub's review decision. The event fires when the decision becomes approved.
- If nothing requires reviews, GitHub reports no review decision. Pull Cue then treats the PR as reviewed when it has at least one approval, no reviewer's latest review requests changes, and no review request is outstanding.

The event fires on the change of state. If a new push dismisses the approvals and the PR is approved again, the author hears again.

This event says nothing about checks. A combined "ready to merge" event is listed in [Ideas for later](#ideas-for-later).

#### Checks failed

- Pull Cue looks at both check runs and commit statuses on the PR's head commit, because some CI systems still report through the older statuses API.
- A check run counts as failed when it concludes `failure`, `timed_out` or `startup_failure`. A status counts as failed when its state is `failure` or `error`. Cancelled and skipped checks are not failures.
- With "required checks only", Pull Cue ignores checks that branch protection or rulesets do not require on the base branch.
- Pull Cue sends one DM per head commit. If more checks fail on the same commit, Pull Cue edits that DM to list them, rather than sending another. A new push starts again.
- A re-run that passes sends nothing.

#### Post-merge workflow failed

- When the PR merges, Pull Cue records its merge commit. For merge, squash and rebase merges alike, this is the commit that lands on the base branch.
- Pull Cue then watches for workflow runs on that commit on the base branch. A run that fails sends a DM. This covers workflows triggered by the push and workflows chained from them with a `workflow_run` trigger, since those run on the same commit.
- Watching stops after a window, proposed as 24 hours from the merge.
- Pull Cue sends one DM per failed workflow run. A re-run attempt of the same run that fails again does not send another.
- Only GitHub Actions is covered. External CI that reports check runs or statuses on the merge commit could be handled the same way later.

### Subscribing

- Users manage their subscriptions on the App Home tab: one toggle per event, plus the choice between all checks and required checks only.
- `/pullcue notify` shows the same settings and changes them from the command line.
- When a user links their account, all three events are switched on, with checks set to required only. They can switch any of them off.
- Subscriptions apply to every repository Pull Cue can see, in every organization it is installed on. Per-repository filters could come later.

### What a DM contains

Each DM names the repository, PR number and title, links to the PR, and says what happened. For example:

```
Your PR is fully approved
acme/api #1423  Add rate limiting to /search
Approved by alice, bob
```

```
Required checks failed
acme/api #1423  Add rate limiting to /search
- build: failed
- test / integration: timed out
```

```
A workflow failed after your PR merged
acme/api #1423  Add rate limiting to /search
deploy-staging failed on main at a1b2c3d
```

Failed checks and workflow runs link to their GitHub pages.

## Channel notifications

### Rules

Channel notifications come from one list of rules for the whole deployment. Rules belong to the deployment, not to a user.

| Field | Meaning |
|---|---|
| `repositories` | One or more repositories, each written `org/repo`. The rule only matches PRs in these. Required. |
| `team` | A GitHub team, written `org/team-slug`. The rule matches PRs where this team is requested as a reviewer. Optional. |
| `require_labels` | Labels that must all be on the PR. Optional. |
| `exclude_labels` | If any of these labels is on the PR, the rule does not match. Optional. |
| `channel` | The Slack channel to post in. Defaults to the channel the rule is added from. |
| `notify_on_approval` | What to do when the PR has all the reviews it needs. See [Follow-up notifications](#follow-up-notifications). |
| `notify_on_merge` | What to do when the PR is merged. |
| `notify_on_close` | What to do when the PR is closed without merging. |

A rule with no `team` and no labels matches every PR in its repositories. The three `notify_on_*` fields default to `none`.

Pull Cue stores the repositories and the team by their numeric IDs and the channel by its ID, so renaming any of them does not break a rule. It shows them by name.

Example: a payments team sends frontend PRs to one channel and everything else to another. Each command is run in the channel it should post to.

In `#payments-frontend`:

```
/pullcue rule add repositories=acme/api,acme/web team=acme/payments require_labels=frontend notify_on_approval=thread notify_on_merge=thread_channel
```

In `#payments-reviews`:

```
/pullcue rule add repositories=acme/api,acme/web team=acme/payments exclude_labels=frontend notify_on_approval=emoji notify_on_merge=emoji notify_on_close=thread
```

### Editing rules

Users edit rules in Slack with `/pullcue` commands. There is no rules file.

| Command | What it does |
|---|---|
| `/pullcue rules` | Lists the rules that post to the channel it is run in |
| `/pullcue rules all` | Lists every rule |
| `/pullcue rule add <fields>` | Adds a rule that posts to the channel it is run in |
| `/pullcue rule change <number> <fields>` | Changes the given fields of a rule |
| `/pullcue rule delete <number>` | Deletes a rule |

- **Fields.** Each field is written `name=value`, with the names from the table above. Lists are separated by commas. A value containing a space is quoted, as in `require_labels="good first issue"`.
- **Numbers.** Every rule has a short number. Lists show it, and `change` and `delete` take it.
- **Channel.** A rule posts to the channel where `rule add` is run. Adding `channel=#name` posts to a different channel instead. A rule holds the channel itself, not its name, so it never needs to say which workspace the channel is in. See [Slack Enterprise Grid](#slack-enterprise-grid).
- **Replies.** Only the user who ran the command sees the reply. It shows the rule as saved, or says why it was refused.

Commands are the first way to edit rules, and they get unwieldy for a rule with many fields. An easier way is listed in [Ideas for later](#ideas-for-later).

### Who can manage rules

There is no admin role. Any user can add, change or delete a rule, on one condition:

- **The user can read the rule's repositories.** Their linked GitHub account must have read access to every repository the rule names. For a change, that means the repositories named before and after it.

That is the only condition. The user does not need to have created the rule, to be in the team it names, or to hold any role in Slack or GitHub.

The condition exists because of private repositories. A channel post shows a PR's title, author and labels to everyone in the channel, including people who cannot see the repository on GitHub. The person who decides where a repository's PRs are posted must therefore be someone entitled to see them. This is the concern described in [design.md](design.md#visibility-of-repository-data-in-slack).

- A user who has not linked their GitHub account cannot manage rules, because Pull Cue cannot tell what they can read.
- Access is checked when the rule is saved. A rule stays in place if the person who saved it later loses access or leaves.

### Saving a rule

When a rule is saved, Pull Cue checks that:

- The user can read every repository the rule names, as above.
- Every repository is one Pull Cue is installed on.
- The team, if there is one, exists and is in the same organization as the rule's repositories. Repositories owned by a personal account cannot have a team.
- The channel exists and the bot is a member.

### Matching

- **Repositories.** A rule only ever matches PRs in the repositories it names.
- **Team.** The rule matches once the team has been requested as a reviewer, whether by the author, by someone else, or automatically through CODEOWNERS. It stays matched after the request disappears. GitHub removes a team's request when one of its members reviews on the team's behalf, so the current request list alone is not enough.
- **Labels.** Labels are checked against the PR's labels at the time Pull Cue evaluates the rule.
- **When rules are evaluated.** Pull Cue evaluates rules when a PR is opened, marked ready for review, has a reviewer requested, or has a label added or removed. A PR that starts matching later, for example when someone adds a label, is posted then.
- **Drafts.** Draft PRs are not posted until they are marked ready for review. GitHub does not request code owner reviews on drafts either.
- **Closed PRs.** A closed PR is never posted for the first time.
- **Several rules.** Rules are evaluated independently. A PR that matches several rules is posted in each of their channels, once per channel. To split a team's PRs between channels, give the rules opposite labels, as in the example above.
- **No longer matching.** Once a PR has been posted, the post stays even if the PR stops matching, for example because a label was removed. Follow-up notifications still go to it.

Matching does not depend on identity links. Posts name the GitHub author, and mention their Slack user as well when they have linked.

### The original message

When a rule first matches a PR, Pull Cue posts one message in the rule's channel. It names the repository, PR number, title and author, shows the PR's labels and the team that matched, and links to the PR.

Pull Cue remembers that message, so later notifications can reply in its thread or react to it.

### Follow-up notifications

Each rule sets a mode for three events:

| Setting | Event |
|---|---|
| `notify_on_approval` | The PR has all the reviews it needs, by the same definition as [Reviews complete](#reviews-complete) |
| `notify_on_merge` | The PR was merged |
| `notify_on_close` | The PR was closed without merging |

The modes are:

| Mode | What Pull Cue does |
|---|---|
| `none` | Nothing |
| `message` | Posts a new message in the channel. It names and links the PR, since it is not attached to the original. |
| `thread` | Replies in the original message's thread |
| `thread_channel` | Replies in the thread and also sends the reply to the channel, as Slack's "Also send to channel" does |
| `emoji` | Adds one or more reactions to the original message |

Default reactions, proposed:

| Event | Reactions |
|---|---|
| Approval | `white_check_mark` |
| Merge | `tada` |
| Close | `x` |

The reactions are a deployment-wide setting, so a customer can use their own custom emoji, such as a `merged` icon. Each event can have several. Per-rule reactions could come later.

Approval fires on the change of state, as for personal notifications. If approvals are dismissed and the PR is approved again, the `message`, `thread` and `thread_channel` modes post again. A reaction that is already there is left as it is.

### Slack requirements

- Pull Cue's bot must be a member of each rule's channel. That is needed to post in private channels and to add reactions anywhere. When a rule is saved, Pull Cue checks this and says if the bot needs inviting.
- Reactions need the `reactions:write` scope, one of the scopes listed in [design.md](design.md#slack-app).

## After Pull Cue has been stopped

When Pull Cue starts, it finds out from GitHub what it missed and sends the notifications that are still due. The same happens when a notification could not be sent, for example because Slack was unreachable. How it works is in [implementation.md](implementation.md#catching-up).

- **Late, not lost.** A notification that fell due while Pull Cue was stopped arrives after it starts.
- **It describes the PR as it is now.** If a PR was approved, had its approvals dismissed and was approved again while Pull Cue was stopped, the author gets one DM, not two.
- **A notification that no longer applies is not sent.** A PR that was opened and merged while Pull Cue was stopped is not posted to a channel, because a closed PR is never posted for the first time. Reviews complete and checks failed are not sent for a PR that has since merged or closed. A post-merge workflow failure is still sent.
- **The limit is 3 days.** GitHub keeps its record of events for that long. Events older than that are lost if Pull Cue was stopped for longer.
- **Slack commands are not replayed.** A `/pullcue` command run while Pull Cue is stopped fails, and the user runs it again.

## Small and large installations

Pull Cue may be installed on one person's repositories, on one GitHub organization or on several. Its Slack App may cover one workspace or several workspaces of an Enterprise Grid organization. Everything above works the same in each case. This section says how.

### A personal GitHub account

Pull Cue can be installed on repositories owned by a personal account, with no GitHub organization involved.

- **No teams.** A personal account has no teams, so a rule there cannot name one. Rules use repositories and labels.
- **Linking is the same.** The owner and their collaborators each link their own account.
- **The wrong-account warning looks at repositories.** With no organization to be a member of, Pull Cue warns if the linked account cannot read any repository Pull Cue is installed on.
- **Links are not removed when a collaborator is removed.** GitHub does not tell Pull Cue about that on a personal account. The link stays until the user disconnects or their Slack account is deactivated. It does no harm, because a removed collaborator has no PRs to be notified about and cannot manage rules.
- **Managing rules is the same.** The condition is still read access to the rule's repositories.

### Several GitHub organizations

- **Names carry the organization.** Repositories are always `org/repo` and teams `org/team-slug`, in rules and in messages. Two organizations can each have a `payments` team and they are different teams.
- **One link covers every organization.** A GitHub account is the same account in each organization, so a user links once.
- **Personal notifications follow the author.** A user's subscriptions apply to their PRs in every organization Pull Cue is installed on.
- **A rule's team ties it to one organization.** A team can only be requested on its own organization's repositories, so a rule with a team names repositories from that organization. A rule without a team can name repositories from several.
- **Access is checked per repository.** The condition for managing a rule needs no special handling across organizations.
- **One list of rules.** All organizations share it. The list can be shown filtered by organization or repository.

### Slack Enterprise Grid

- **One app.** The customer still has one Pull Cue Slack App. It is installed once for the Grid organization and then added to the workspaces that should have it.
- **One identity.** On Grid a person has one Slack identity across the whole organization. They link once, from any workspace, and their link and subscriptions follow them everywhere.
- **One DM conversation.** On Grid, direct messages belong to the organization, not to a workspace. A user has one conversation with Pull Cue and receives each notification once, whichever workspace they are looking at. There is no per-workspace choice for personal notifications.
- **Where Pull Cue is available.** `/pullcue` and the App Home tab work in every workspace the app has been added to, and show the same settings in each.
- **People Pull Cue cannot reach.** Someone who is only in workspaces the app has not been added to cannot use Pull Cue. Pull Cue treats a DM it cannot deliver to them as it treats an author who has not linked.
- **Channels are identified, not named.** A channel belongs to a workspace, and two workspaces can each have a `#reviews` channel. Slack gives every channel an ID that is unique across the organization, and that is what a rule holds. A rule posts to the channel its command was run in, or to one the user names in that command, which Slack resolves within the workspace they are in. They never type a workspace. Pull Cue shows the workspace alongside the name wherever a rule is displayed.
- **Where a rule can post.** The channel must be in a workspace the app has been added to. A channel shared between workspaces works as one channel.
- **One list of rules.** All workspaces share it.
- **Reactions.** A custom emoji used as a reaction must exist in every workspace where a rule posts. An emoji added for the whole Grid organization is the simple way to ensure that.
- **A workspace install inside a Grid organization.** If the customer installed the app on one workspace only, Pull Cue serves that workspace's members and channels and nobody else.

## Ideas for later

- **Ready to merge.** One DM when reviews are complete and required checks pass, instead of two separate events.
- **Changes requested** on the author's PR.
- **Review requested** from the user, for reviewers rather than authors.
- **Merge conflict** with the base branch.
- **Post-merge success**, such as a deploy workflow finishing.
- **Reminders** for PRs that have waited a long time for review, in DMs or in rule channels.
- **Live original message.** Edit the channel post in place to show current review and check state.
- **Repository filters** for subscriptions.
- **Editing rules by conversation.** A small chatbot in Slack that turns a plain request, such as "send payments PRs labelled frontend to this channel", into the same operations as the commands. It would use Claude through the Messages API, with a Haiku model and a fixed set of tools, and an API key that the customer supplies. With no key the feature is off, so nothing else depends on it.
- **Suggested links.** For organizations with SAML single sign-on, Pull Cue could match a member's GitHub identity to their Slack account by email and DM them a "confirm your link" prompt. This only helps customers on GitHub Enterprise Cloud with SAML. The mechanics are in [implementation.md](implementation.md#suggested-links-later).

## Open questions

- **Reviews complete without required reviews.** Is the fallback definition right, or should repositories with no review requirement never send this event?
- **Drafts and personal notifications.** Should checks failed be sent for draft PRs? Should reviews complete wait until the PR is ready for review? Proposed: yes to both.
- **Who caused a post-merge failure.** When several PRs merge close together, a workflow with a concurrency group may run only on the latest commit, and the failure is reported to that PR's author even if an earlier PR caused it. Also, should the person who merged hear as well as the author?
- **Several rules, one channel.** If two rules match the same PR and post in the same channel, there is one original message but the rules may set different modes. Proposed: the first rule in the list decides.
- **All matches or first match.** Rules are evaluated independently. An ordered list where the first match wins would make splitting a team between channels simpler, but makes the list order matter.
- **PR stops matching.** Should Pull Cue delete or mark the post when, for example, a required label is removed?
- **Undoing reactions.** Should Pull Cue remove the approval reaction when approval is lost, or the close reaction when a PR is reopened?
- **Existing PRs.** When a rule is added, should Pull Cue post the open PRs that already match it, or only PRs that match from then on?
- **More than one mode.** Should a setting accept a list, such as `[thread, emoji]`?
- **Who can see the list of rules.** `/pullcue rules all` shows every rule, including the names of repositories the user cannot read. Should the list leave those rules out?
- **Rules that cover many repositories.** A team that reviews across dozens of repositories has to list them all. A rule could instead accept every repository in an organization, but the read-access condition would then have to be applied to each PR as it arrives, not once when the rule is saved.
- **Mentions across workspaces.** On Grid, a channel post may mention a linked author who is not in the channel's workspace. Whether that mention reaches them is not checked.
