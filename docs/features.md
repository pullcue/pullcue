# PullCue features: account linking and notifications

Status: built, 2026-12-17, apart from what is noted here. Account linking, the personal notifications with subscriptions per repository and their offer, the App Home tab, channel notifications with their list and form, channel posts and follow-ups, and catching up after a stop all work as described. Not built yet: links supplied by the customer (only a development tool can import them), suggested links, and everything under [Ideas for later](#ideas-for-later). Slack Enterprise Grid has been tried in one workspace of one sandbox, and a GitHub App that an enterprise owns on two organisations of one enterprise: see [Open questions](implementation.md#open-questions). A person has tried in Slack linking through GitHub's authorisation page, the App Home tab, unsubscribing as it was before Slack's confirmation dialog, the subscription form and its refusal, the offer's Subscribe and Ignore repository buttons, and the list of channel notifications and their form. The subscription form's fields appearing and disappearing as its boxes are ticked, the links to the App Home tab and Slack's confirmation dialog on Unsubscribe have been tested against Slack's documented payloads, but not yet by a person in Slack. The changes requested notification has been tried in Slack with one reviewer, who requested changes, did so again with nothing pushed, and again after a push. Two reviewers have not been tried there yet.

This document describes what PullCue does for its users: how they link their accounts, the Slack notifications it sends and the settings that decide them. How PullCue is hosted and connected to GitHub and Slack is in [design.md](design.md). How it works inside is in [implementation.md](implementation.md). How a customer installs it is in [installation/](installation/index.md).

## Summary

Each user links their GitHub account to their Slack account once. PullCue then sends two kinds of notification.

- **Personal notifications** are Slack DMs to the author of a pull request: their PR has all the reviews it needs, a reviewer has requested changes, its checks have failed, or a workflow that ran after it merged has failed. Each user subscribes to the repositories they want to hear about, and chooses the events for each.
- **Channel notifications** post pull requests in Slack channels. Users set them up from the channel itself. Each one names the repositories it covers and usually matches PRs where a GitHub team is requested as a reviewer, optionally narrowed by labels. PullCue posts one message per PR, then reports approval, another review being required, merge and close against that message in the way the user chose.

Both kinds are built from the same GitHub events and the same record of each PR's state. More events will be added to both. See [Ideas for later](#ideas-for-later).

## Goals and non-goals

Goals:

- Tell a PR author when they need to act, so they don't have to watch GitHub.
- Let a team see the PRs waiting for its review in its own channel, and see them resolve, without each member setting anything up.
- One notification per change of state. A repeated webhook or a re-run check must not send a second message. Only if PullCue is killed at the moment it sends a message, or Slack takes a message and its answer is lost, can the message come twice. PullCue then cannot tell whether it arrived, and a second one is better than none.
- Nothing lost across a short outage. A notification that fell due while PullCue was stopped, or while Slack took no messages, is sent afterwards if that was at most 30 minutes ago. After a longer outage, each person and each channel is told in one message. See [After an outage](#after-an-outage).
- The same behaviour at every size, from one person's repository and one Slack workspace to several GitHub organisations and a Slack Enterprise Grid organisation. See [Small and large installations](#small-and-large-installations).
- No paid GitHub or Slack plan needed, in line with [design.md](design.md#range-of-deployments).

Non-goals:

- Replacing GitHub's own notifications or email.
- Assigning reviewers or balancing review load.
- Notifications about issues. PullCue only handles pull requests.

## Linking accounts

PullCue has to know which Slack user a GitHub user is. Each user makes that link themselves, and it is proven rather than guessed: they start in Slack and authorise with GitHub, so nobody can link a GitHub account without its owner signing in to it. A person can be tricked into doing that for somebody else: see "Forwarded link" below. The principles are in [design.md](design.md#identity).

### How a user links

1. The user runs `/pullcue connect` in Slack, or clicks "Connect GitHub" on the App Home tab or in the window that `/pullcue` opens.
2. PullCue replies, visible only to them, with a link. The button is such a link. The link works once and expires after 10 minutes. If they have linked before, the reply first names the GitHub accounts already linked, so they can tell whether they need to.
3. The link opens a page of PullCue's that says what GitHub is about to ask, and what each part of it means for PullCue. "Continue to GitHub" leads to GitHub.
4. The user approves on GitHub.
5. PullCue shows a confirmation page naming both identities, for example "Link your Slack account (@jane) to the GitHub account github.com/octocat?".
6. When the user confirms, PullCue stores the link and confirms with a Slack DM.

A person with two GitHub accounts can link both to their one Slack account. A GitHub account can be linked to only one Slack user.

### Cases PullCue handles

- **People outside the organisation.** They cannot link, because GitHub lets only members of the organisation that owns the GitHub App authorise it. Anyone else gets GitHub's "page not found" page, which does not mention PullCue. An outside collaborator has to become a member first. A line beside the link, in the reply, in the popup of `/pullcue`, on the App Home tab and on the page before GitHub's, says so: "If GitHub says the page is not found, you may be signed in to the wrong GitHub account, or not be a member of the organisation." The rule for each kind of owner is in [design.md](design.md#who-can-link).
- **Wrong GitHub account.** People are often signed into a personal account in their browser. GitHub usually refuses it, as above. If GitHub allows it, PullCue warns the user after linking if the account they linked does not belong to any organisation PullCue is installed on, and cannot read an internal repository there. That can happen when an enterprise owns the GitHub App. Unless that changes, PullCue removes the link at its next daily check, as [Unlinking](#unlinking) says.
- **Forwarded link.** If a user sends their link to someone else, and that person authorises and confirms, their GitHub account is tied to the sender's Slack account. The sender then gets the notifications about that person's pull requests, and can add channel notifications for any repository that PullCue covers and that person can read. The confirmation page in step 5 is the only guard that always applies:
  - **What the page does.** It names the Slack user by their Slack user name. It never shows the display name, which the sender could set to the other person's name. A user whose user name cannot be shown is named by their Slack user ID. Above the button is a warning: "Close this page unless you ran /pullcue connect or pressed the Connect GitHub button." The page before GitHub's has the same warning, but the sender can go round that page by sending the address of GitHub's page instead.
  - **What it does not protect against.** A person who confirms without reading the page is linked. The page says "your Slack account" whoever opens it, and does not say what the sender gains. Slack rarely shows user names, so a person may not recognise their own. A user name can change, and the sender's may resemble the other person's. The page cannot tell who opened the link. The Slack DM that confirms the link goes to the sender. If the GitHub account had no link before, its owner is told nothing more. If it had one, the Slack user who held it gets the DM described next.
- **An account linked by someone else.** A user who authorises as a GitHub account takes its link, even if another Slack user had linked it. The Slack user who had it gets a DM: "GitHub @octocat is now linked to another Slack user. If that was not you, run /pullcue connect." The DM does not say who linked it. Running `/pullcue connect` and authorising as that account takes the link back.
- **People who have not linked.** They receive no personal notifications and cannot manage channel notifications. Channel posts about their PRs name their GitHub login.
- **Bot accounts.** Ignored.

### Unlinking

- `/pullcue disconnect` removes a user's links, and the reply names the GitHub accounts it removed. The Disconnect button on the App Home tab asks to confirm, then removes them too. It does not name them: the tab is drawn again as for a user who has not linked. The one in the window that `/pullcue` opens does the same.
- PullCue removes a link itself when the Slack user is deactivated, or when the GitHub user has left, which means that they are no longer a member of any organisation PullCue is installed on and cannot read an internal repository there. It acts as soon as it hears of it from Slack or GitHub, and checks everyone once a day in case it did not hear, for example because it was stopped. When someone left an organisation by being taken out of an enterprise team, GitHub sent no webhook, so only the daily check finds that.
- GitHub lets the members of every organisation in an enterprise read the internal repositories of all of them. So someone who is only in an organisation without PullCue keeps their link, as long as PullCue covers an internal repository. If it covers none, they lose the link at the daily check, even if they were given access to a private repository, because PullCue cannot tell them from someone who has left. The same can happen to a guest collaborator, because GitHub does not show guests the internal repositories of organisations they are not in.
- If the GitHub App is uninstalled from an organisation, or suspended there, while PullCue is still installed on another, the daily check removes nobody for 7 days, so that nothing is lost if the app is put back. The 7 days are counted for each organisation. After that, the people who were only in that organisation lose their links and what they chose, unless they can still read an internal repository that PullCue covers.
- What the user chose to be notified about belongs to their GitHub account, so it stays when a link is removed, and applies again once that account is linked. It is deleted only when the GitHub user has left, as above.

### Links supplied by the customer

Whoever runs the deployment can supply a list of GitHub-to-Slack account pairs. This is for service accounts and for people who have not linked themselves. It is the only administrative function PullCue has.

These links are not proven by their owners, so PullCue records which links were supplied and which were self-made. How the list is supplied is not decided. See the open questions in [design.md](design.md#open-questions).

## Personal notifications

### Who receives them

The PR author receives them, if they have [linked their GitHub account](#linking-accounts) and [subscribed](#subscribing) to the PR's repository and the event. PullCue sends nothing to an author who has not linked. A channel notification is the way to reach those authors.

### Events

| Event | Sent when | Options, in each subscription |
|---|---|---|
| [Reviews complete](#reviews-complete) | The PR has every approval it needs to merge | Labels |
| [Changes requested](#changes-requested) | A reviewer submits a review that requests changes | Labels |
| [Checks failed](#checks-failed) | A check on the PR's latest commit fails | Labels. All checks, or required checks only. Checks to ignore |
| [Post-merge workflow failed](#post-merge-workflow-failed) | A workflow run on the merge commit fails after the PR merges | Labels. Workflows to ignore |

The labels and the checks and workflows to ignore are described in [Subscription settings](#subscription-settings).

#### Reviews complete

"Every approval it needs" follows the repository's own rules:

- If branch protection or a ruleset requires reviews on the base branch, including code owner reviews, PullCue uses GitHub's review decision. The event fires when the decision becomes approved.
- If nothing requires reviews, GitHub reports no review decision until the PR has been reviewed. PullCue then treats the PR as reviewed when it has at least one approval, no reviewer's latest review requests changes, and no review request is outstanding.
- Once such a PR has an approving review, GitHub does report a decision, and PullCue follows it. GitHub calls a PR approved after one approval, even while a review it requested from someone else is still outstanding, so on a branch with no review requirement the first approval fires the event.

The event fires on the change of state. If a new push dismisses the approvals and the PR is approved again, the author hears again.

A draft never counts as reviewed. If a draft has every approval it needs, the event fires when it is marked ready for review.

The subscription's label filters are checked against the PR's labels when it becomes approved.

This event says nothing about checks. A combined "ready to merge" event is listed in [Ideas for later](#ideas-for-later).

#### Changes requested

- The event fires when a reviewer submits a review with GitHub's "Request changes". A comment on the PR, or a review that only comments, sends nothing.
- Each reviewer's request sends a DM of its own, with a link to their review, because what one asks for may need different work from what another does.
- **The DM quotes what the reviewer wrote** in the review itself, as it was when PullCue last read the PR. It is plain text, as GitHub gives it, without its formatting, images, list numbers or bullets, and with one empty line at most between paragraphs. One longer than 1,000 characters is cut and ends with "…". A reviewer who only commented on lines of the code wrote nothing in the review itself, so the DM has no quotation. Comments on lines are not shown.
- **The quotation is only ever text.** Slack shows it as it is, set apart as a quotation. Slack's markup for a mention, a link or formatting has no effect in it, so it notifies nobody, cannot hide an address behind other words, and cannot pass for part of PullCue's own message.
- PullCue sends one DM for each reviewer, and then no more about that reviewer until the author has dealt with the requests. While a request is outstanding and nothing has been pushed, another from a reviewer the author has been told about sends nothing.
- After the author pushes a commit, a reviewer's next request sends a DM again, even if the author was told about that reviewer before. The same is true once no request is outstanding, because each reviewer has approved or had their review dismissed. PullCue cannot tell whether a push fixes what was asked, so any push counts.
- Any reviewer counts, whether or not their review can block the PR.
- Drafts are included. A draft's author hears like any other.
- The DM describes the PR as it is when the DM is sent. If the reviewer has approved by then, or their review was dismissed, nothing is sent. Neither is anything sent for a PR that has closed or merged.
- The subscription's label filters are checked against the PR's labels when the review is handled.

#### Checks failed

- PullCue looks at both check runs and commit statuses on the PR's head commit, because some CI systems still report through the older statuses API.
- A check run counts as failed when it concludes `failure`, `timed_out` or `startup_failure`. A status counts as failed when its state is `failure` or `error`. Cancelled and skipped checks are not failures.
- With "required checks only", PullCue ignores checks that branch protection or rulesets do not require on the base branch.
- **Which failures count.** PullCue takes the failed checks on the head commit, keeps only the required ones if the subscription asks for that, and then drops the ones the subscription ignores. If none are left, nothing is sent.
- PullCue sends one DM per head commit. It lists the checks that are failing when it is sent. If more checks fail on the same commit, PullCue edits that DM to list them, rather than sending another. A new push starts again.
- An ignored check never adds a line to the DM or causes an edit. A check the DM already lists stays listed if the user ignores it later.
- A re-run that passes sends nothing. A check that a DM already lists stays listed.
- A check that fails again on the same commit sends nothing if the author has been told of it. If they have not, for example because Slack refused the DM, they are told then.
- A check can fail before the PR is opened on its commit, or while the PR is closed. The author is told when the PR is opened or reopened, if the check still fails. This is an ordinary notification, however old the failure is.
- Drafts are included. A draft whose checks fail tells its author like any other PR.

#### Post-merge workflow failed

- When the PR merges, PullCue records its merge commit. For merge, squash and rebase merges alike, this is the commit that lands on the base branch.
- PullCue then watches for workflow runs on that commit on the base branch. A run that fails sends a DM. This covers workflows triggered by the push and workflows chained from them with a `workflow_run` trigger, since those run on the same commit.
- Watching stops after a window, proposed as 24 hours from the merge.
- PullCue sends one DM per failed workflow run. A re-run attempt of the same run that fails again does not send another.
- A failed run of a workflow the subscription ignores sends nothing. The subscription's label filters are checked against the labels the PR had when it merged.
- Only GitHub Actions is covered. External CI that reports check runs or statuses on the merge commit could be handled the same way later.

### Subscribing

A user subscribes to personal notifications one repository at a time. They get DMs about their PRs in a repository only after they have subscribed to it. With no subscription they get nothing from that repository.

Subscriptions belong to the user's GitHub account, not to their Slack account. A user who has linked two GitHub accounts has two sets of them, and each covers the PRs that account wrote.

Which notifications a user gets is set once, as their [defaults](#defaults), and can be set differently for any one repository. The labels, checks and workflows to look for or ignore are set for each repository alone.

#### The subscription offer

So that nobody misses out without knowing it, PullCue offers a subscription by DM the first time it sees one of the user's PRs in a repository they have not decided on. The offer is a box like the other DMs, with a subscribe icon, and the repository's name in it links to the repository on GitHub:

```
Subscribe to repository acme/api?
You recently created a PR in acme/api. Would you like to receive notifications when your PRs in this repository need attention?
[Subscribe]  [Ignore repository]
```

- **When it is sent.** Something happens to an open PR that is not a draft, its author is linked, and the author has not subscribed to its repository, turned it down or been offered it. This covers a new PR, and a user who has just linked and already has open PRs: the next event on any of them sends the offer. There is no separate offer when a user links.
- **Drafts.** A draft never sends an offer. A PR opened as a draft sends one when it is marked ready for review, if nothing has been decided for its repository by then.
- **Subscribe** subscribes with the user's defaults, and no labels, checks or workflows set. All of it can be changed afterwards on the App Home tab.
- **Ignore repository** turns the repository down. PullCue does not offer it again. The user can still subscribe from the App Home tab.
- **After an answer**, PullCue edits the offer into a box with no icon and no buttons that says what happened. "App Home" in it is a link that opens PullCue's App Home tab, or plain text if the Slack App is installed for a whole Enterprise Grid organisation:

  ```
  Subscribed to acme/api
  You will receive notifications for your PRs in this repository. You can adjust your settings in App Home
  ```

  ```
  Repository acme/api ignored
  You will receive no notifications for your PRs in this repository. You can subscribe in the App Home tab
  ```

  The repository's name in the second links to it on GitHub.
- **Once per repository.** An offer is sent once, like any notification. One the user leaves unanswered is not sent again, and its buttons keep working. An offer that could not be sent for a day, or that Slack refused, is made again with the user's next PR event in the repository after that day. A button pressed after the repository was decided another way, such as on the App Home tab, still applies: the last decision wins.
- **Not retroactive.** The event that sends the offer sends no notification, because the user was not subscribed when it happened. A PR approved before its author subscribed does not send "Reviews complete" afterwards. Its next change of state sends as usual.

#### Defaults

Each linked GitHub account has a default for each of the four notifications, on or off. They all start on. The user changes them with **Edit my defaults** on the App Home tab.

- **A repository follows the defaults** for every notification the user has not set for that repository. Changing a default changes all those repositories at once, and the ones subscribed to later.
- **A notification set for one repository stays as it is set**, whatever the default becomes, also where the two are the same. It is set when the user changes its box in that repository's subscription form.
- **Use my defaults**, on the repository's entry on the App Home tab, makes the repository follow the defaults again for all four. Its labels, checks and workflows stay as they are.
- **A notification that a later release of PullCue adds** is off for a user who had defaults before it, until they tick it. The form marks it "New" until they next save their defaults.

#### Subscription settings

| Setting | Meaning | Default |
|---|---|---|
| Repository | The repository, as `org/repo`. Typed when subscribing from the App Home tab, and fixed after that | |
| Reviews complete | Send [Reviews complete](#reviews-complete) | The user's default |
| Changes requested | Send [Changes requested](#changes-requested) | The user's default |
| Checks fail | Send [Checks failed](#checks-failed) | The user's default |
| A workflow fails after merge | Send [Post-merge workflow failed](#post-merge-workflow-failed) | The user's default |
| Must have labels | Labels that must all be on the PR, separated by commas | None |
| Skip if labelled | If any of these labels is on the PR, nothing is sent | None |
| Checks | Required checks only, or all checks | Required only |
| Ignore checks | Check names, one per line. A failed check that matches is treated as not failed | None |
| Ignore workflows | Workflow names, one per line. A failed post-merge run of a matching workflow sends nothing | None |

- **Labels** work as a channel notification's do, and apply to all four events. They are checked against the PR's labels when the event happens, which for a post-merge failure means the labels it had when it merged. Case is ignored, and there are no wildcards.
- **Check names** are a check run's name or a commit status's context, as GitHub shows them on the PR, for example `test / integration` or `ci/circleci: build`.
- **PullCue only sees whole checks.** A failing test inside a larger job fails that job's check, and PullCue cannot tell which test it was. To ignore one flaky test, run it as its own check.
- **Workflow names** are the workflow's `name:`, as the Actions tab shows it. They are a separate list from check names, because the jobs in a workflow show up as checks under the job's name, not the workflow's.
- **Wildcards in names.** `*` matches any run of characters, including none. Nothing else is special. A name without `*` must match the whole name. Case is ignored. For example, `test (*)` ignores every entry of a `test` matrix.
- **Ignoring a required check** is the user's choice. The PR stays blocked and its author hears nothing about it. The form does not warn about it.

#### The App Home tab

Users manage their subscriptions on the App Home tab. There is no command for this. A change takes effect at once, also for a notification that is waiting to be sent: it is not sent if the user no longer wants it.

- **Accounts.** The tab names the GitHub accounts the user has linked. A user who has not linked sees a "Connect GitHub" button instead.
- **A section for each account.** A user with one linked GitHub account sees one section, with the repositories and the buttons below. With more than one, each account has a section of its own, and its heading names the account, such as "Subscribed repositories of @octocat".
- **Edit my defaults.** A button at the top of the section, above the repositories. It opens a form with a box for each of the four notifications, for the section's account. Saving it changes the [defaults](#defaults).
- **Subscribed repositories.** Under the section's heading and the line "You will receive notifications from these repositories.", each repository the user has subscribed to is in a box of its own. Its name, linked to GitHub, is beside what it notifies about: under "Notify PRs when", a line for each notification that is on, "Reviews complete", "Changes requested", "Failed checks" and "Failed workflow", or "Never" when none is. If any is set for this repository, a line names those that are, such as "Set for this repository: Reviews complete, Failed checks (off)". After them is a line for each other setting that is not as it starts: all checks rather than required ones, the labels it must have and those that skip it, and how many checks and workflows it ignores. Below them are its buttons: Edit, which opens the subscription form, "Use my defaults", only if a notification is set for this repository, and Unsubscribe, which asks to confirm first. Unsubscribing counts as turning the repository down, so it is not offered again.
- **Subscribe to a repository.** A button that opens an empty subscription form, with the account's defaults ticked.
- **No subscriptions.** Under the heading, the tab says that PullCue sends no DMs until the user subscribes to a repository, and that it offers a subscription the first time it sees one of their PRs.
- **Offered or turned down.** A repository that has been offered and not answered, or turned down, is not listed. To subscribe to it, the user presses its offer's button or uses "Subscribe to a repository".
- **A repository that has gone.** A repository PullCue is no longer installed on, or that was deleted, is listed as not available, with only the Unsubscribe button. If the repository comes back, the subscription works again. If GitHub cannot be asked when the tab is drawn, every repository is listed as usual.
- **The last line** gives the copyright, says that there is no warranty, and links to the licence. See [implementation.md](implementation.md#the-legal-line).
- **A full tab.** Slack limits how much the tab can hold. One account's repositories always fit. With two accounts, the tab lists the first 89 repositories, and a little fewer with more accounts. A line in the account's section says how many are not shown, and that typing the name of one under "Subscribe to a repository" opens its settings. PullCue still sends notifications about those repositories. To unsubscribe from one, the user first makes room by unsubscribing from others, or clears its boxes.

#### The subscription form

- It has the settings in the table above, in that order: the repository, "Notify me when" with a box for each of the four events, the two label fields, then the checks fields, Checks and Ignore checks, then Ignore workflows.
- **Each box shows what is in force.** For a notification the user has not set for the repository, that is their default. One they have set for it is marked "Set for this repository".
- **Saving sets only the boxes the user changed.** A box follows their default until they change it here, and then stays as they set it. The hint below the boxes says so.
- **Only the fields that matter are shown.** Checks and Ignore checks are in the form only while "Checks fail" is ticked, and Ignore workflows only while "A workflow fails after merge" is. They appear and disappear as the user ticks and clears the boxes, before saving, and what the user has entered in the other fields stays. A form opened for a subscription with "Checks fail" off opens without the checks fields.
- **A hidden field keeps its value.** Saving with a field hidden leaves that setting as the subscription has it, so clearing "Checks fail" does not lose the ignored checks. For a new subscription, a hidden field gets its default. A field shown again starts from the subscription's value, or the default, not from what was typed in it before it was hidden.
- Labels are separated by commas, as in the channel notification form. Check and workflow names are one per line, because matrix check names often contain commas, such as `test (ubuntu-latest, 1.27)`.
- When it is saved, PullCue checks that the repository is one it is installed on, and that the GitHub account the form is for can read it. Its hint names that account. Channel notifications use the same check, but there any of the user's linked accounts will do. A subscription only ever sends the user DMs about their own PRs, but without the check, anyone could use the form to find out whether a private repository exists.
- Both failures give the same message under the repository, "PullCue can't find acme/x, or your GitHub account can't read it", so the form does not say which it was.
- A repository the user has already subscribed to opens its existing settings instead.
- The view says "Saving subscription…" while PullCue asks GitHub, and then what was saved. If the subscription was refused, the form comes back as the user filled it in, with the reason. A user who closed it meanwhile gets a DM if it was not saved.
- The repository is fixed once the subscription exists. A refusal is then shown under the first setting.

#### At most 50 subscriptions

A user can subscribe to at most 50 repositories with each GitHub account. That keeps the App Home tab within Slack's limit on its size. It is fixed, not a setting. A better way to handle more repositories can come later, if anyone needs it.

- **Subscribing past the limit is refused**, from an offer's Subscribe button or from "Subscribe to a repository". The form says "You have 50 subscriptions, the most PullCue allows. Unsubscribe from one on the App Home tab first." An offer says, below its question and after a blank line, "However, you have 50 subscriptions, the most PullCue allows. You will need to remove one in App Home before you can subscribe to this one.", with App Home a link to the tab. The offer keeps its buttons, so the user can press Subscribe again once they have freed a place.
- **An offer's other refusals** take the same place, after the question. A repository that does not exist any more, that PullCue is no longer installed on or that the user can no longer read gets one message, "However, PullCue can't find this repository, or your GitHub account can't read it.", so the offer does not say which. A user who has unlinked the account the offer was for is told "However, you will need to link your GitHub account first, so that PullCue can check that you can read this repository."
- **Offers are still sent at the limit.** Otherwise the user would never find out about the repository they are missing.
- **Only subscriptions count**, not repositories offered or turned down.

#### Cases PullCue handles

- **Two linked GitHub accounts.** Each has its own subscriptions and is offered repositories for its own PRs. Unsubscribing one account changes nothing for the other.
- **Unlinking.** Subscriptions stay. Nothing is sent without a link, and linking again brings them back, from another Slack account too. An offer left unanswered is the exception: it stays in the Slack account it was sent to, and is not sent again, so after linking from another Slack account the user subscribes to that repository from the App Home tab.
- **A deactivated Slack user.** Their links are removed and their subscriptions stay, as after unlinking. A channel notification that pings them [stops doing so](#the-ping).
- **Leaving.** A GitHub user who is no longer a member of any organisation PullCue is installed on loses their link and their subscriptions. If they come back, they are offered each repository afresh.
- **A renamed or transferred repository.** A subscription holds the repository's ID, so it keeps working. The name on the App Home tab is updated the next time PullCue sends the user a notification about the repository, or when they save its form.
- **After an outage.** A PR that changed during an outage can lead to an offer, under the same conditions. One that has closed since does not, because offers are only for open PRs.
- **Links supplied by the customer.** A service account linked that way gets offers like anyone else.
- **Bot accounts.** Ignored, as everywhere.

### What a DM contains

Each DM is a box headed by what happened, with the PR's number linked to it, and the repository's name, beside an icon for the kind of DM. Inside it is the PR's title in bold, then what failed, if something did, or what the reviewer who requested changes wrote. An approval names the approvers below a line, in smaller text, and a request for changes names the reviewer there, with a link to the review. For example:

```
PR 1423 is fully approved!
acme/api
Add rate limiting to /search
Approved by @alice, @bob
```

```
Changes requested on PR 1423
acme/api
Add rate limiting to /search
> Please add a test for the case with no API key.
Requested by @carol  ·  View review
```

```
Required checks failed on PR 1423
acme/api
Add rate limiting to /search
The following checks failed:
• build: failed
• test / integration: timed out
```

```
A workflow failed after PR 1423 merged
acme/api
Add rate limiting to /search
The deploy-staging workflow failed on main at a1b2c3d.
```

Approvers and reviewers link to their GitHub profiles, and failed checks and workflow runs to their GitHub pages. A title too long for the box is cut short. A checks failed DM lists at most 20 checks, fewer if their names are long, and then says how many more failed. A bot that reviewed is named as GitHub's API names it, without `[bot]`, for example `github-actions`.

## Channel notifications

### What a channel notification covers

A channel notification is set up once and posts many PRs. The code, the data store and the log call it a rule. There is one list of them for the whole deployment. They belong to the deployment, not to a user. Each one posts to one channel.

| Field | In the form | Meaning |
|---|---|---|
| `org` | Organisation | The GitHub organisation, or personal account, that owns the channel notification's repositories and team. Chosen from the organisations and accounts PullCue is installed on. Required. |
| `repositories` | Repositories | One or more repositories in the organisation, by name, separated by commas. The channel notification only matches PRs in these. Required. |
| `team` | Team | A GitHub team in the organisation, by its slug. The channel notification matches PRs where this team is requested as a reviewer. Optional. |
| `require_labels` | Must have labels | Labels that must all be on the PR, separated by commas. Optional. |
| `exclude_labels` | Skip if labelled | If any of these labels is on the PR, the channel notification does not match. A notification with any waits a minute before it posts a new PR: see [Matching](#matching). Optional. |
| `ping` | Ping | One person, or one Slack user group, to mention when a review is needed. Optional. See [The ping](#the-ping). |
| `card_style` | Needs a review | The card that is posted for a PR that needs a review: large, medium, Medium Flat or small, which is how much of its description it shows, and whether it has a frame. Medium unless chosen. See [The original message](#the-original-message). |
| `notify_on_approval` | Approved | What to do when the notification's team approves the PR, or, for a notification with no team, when the PR has all the reviews it needs. See [Follow-up notifications](#follow-up-notifications). |
| `notify_on_re_review` | Another review required | What to do when the team's approval is dismissed and the team has to review again. |
| `notify_on_merge` | Merged | What to do when the PR is merged. |
| `notify_on_close` | Closed | What to do when the PR is closed without merging. |
| `channel` | Not in the form | The Slack channel to post in. It is the channel the notification was added from. |

A channel notification with no `team` and no labels matches every PR in its repositories. The four `notify_on_*` fields default to `none`.

PullCue stores the repositories and the team by their numeric IDs and the channel by its ID, so renaming any of them does not break a channel notification. It shows them by the names they had when the notification was last saved.

Example: a payments team sends frontend PRs to one channel and everything else to another. Each channel notification is added from the channel it should post to.

| In the form | Added from `#payments-frontend` | Added from `#payments-reviews` |
|---|---|---|
| Organisation | `acme` | `acme` |
| Repositories | `api, web` | `api, web` |
| Team | `payments` | `payments` |
| Must have labels | `frontend` | |
| Skip if labelled | | `frontend` |
| Approved | Reply in thread | Add a reaction |
| Another review required | Reply in thread, also in channel | Post a new message |
| Merged | Reply in thread, also in channel | Add a reaction |
| Closed | Do nothing | Reply in thread |

### Editing channel notifications

Users edit a channel's notifications from that channel. They run a command there, and PullCue opens a form that only they see. There is no file of them, and no command takes the fields as text.

| Command | What it does |
|---|---|
| `/pullcue` | Opens a window that says how many notifications are set up in this channel and for which repositories, with buttons to list them and to add one. It also shows the user's GitHub account, with a button to connect or disconnect it |
| `/pullcue list` | Opens the list of this channel's notifications. Each one shows what it matches, with its repositories and team linked to GitHub, a list of what PullCue does when a PR needs a review, is approved, needs another review, is merged and is closed, and a menu to edit or delete it, and the list has a button to add another |
| `/pullcue add` | Opens the form for a new notification in this channel |

- **The form.** It has the fields from the table above. The organisation is chosen from a list, which starts on it when PullCue is installed on only one. Repositories, the team and labels are typed. The ping is chosen from a list of the people in the workspace, or from one of its user groups. The labels, the ping and the actions each have a header. Under "Actions" is a row for each thing that can happen to a PR, with the names that the list uses: it needs a review, is approved, needs another review, is merged or is closed. Each row has a menu at its right, for the card that is posted or for what PullCue does then. Edit opens the same form with the channel notification's values filled in. If PullCue is not installed on any organisation or account yet, no form opens, and PullCue says so.
- **Saving takes a moment.** The view says "Saving notification…" while PullCue asks GitHub about the repositories, usually for a second or so. PullCue waits up to 22 seconds for GitHub, then says that GitHub did not answer in time and brings the form back. A user who closes the view meanwhile gets a DM if the channel notification was not saved.
- **Errors.** If a channel notification cannot be saved, the form comes back as the user filled it in, names the fields at fault at the top, and says why under each, in red. If GitHub did not answer in time, or something else failed, the form says so at the top. If saving it again could not succeed, because the user is not linked, someone else changed the notification or the channel has 5 notifications, PullCue shows the reason in place of the form.
- **After saving.** PullCue shows the channel notification that was saved, on top of the channel's list, or for `/pullcue add` the list itself. On top of the list there are two buttons: **Close**, in green, closes everything, and **Back to the list** goes back for another change. It is the same after a notification is deleted. When something was not saved or deleted, there is no green button.
- **At most 5 notifications in a channel.** The list then says "This channel has 5 notifications set up, the most PullCue allows. Delete one to add another." in place of the button, and `/pullcue add` answers with it. It keeps the list short enough to read. A channel that already has more keeps them.
- **Deleting.** Delete shows the channel notification and asks the user to confirm first. PullCue then says "Deleting notification…" until it can say that the notification was deleted, or why it was not.
- **The channel is told.** Each notification that is added, changed or deleted is announced in its channel, in small print, naming who did it, so that nobody can quietly change or delete what a channel is told. The note mentions the user and sums up the notification: its repositories, its team and its labels. For a change it gives them as they were and as they are now, or once if they are the same. For example, "@alice added a channel notification: acme/api, acme/web (team acme/payments, must have frontend).", "@alice changed the channel notification for acme/api (team acme/payments). It is now for acme/api, acme/web (team acme/payments)." and "@alice deleted the channel notification for acme/api (team acme/payments)." The number that the log gives a rule is on no Slack screen, so the note leaves it out. A refusal is not announced, and nor is deleting a notification that was already gone. If the note cannot be posted, the change stands, and the failure is logged.
- **Long lists.** The list shows channel notifications in the order they were added. A channel with more than 30 notifications shows the first 30 and says how many there are.
- **The channel.** A channel notification posts to the channel its command was run in. The form has no field for it, so a user never names a channel or a workspace. To move a notification to another channel, delete it and add it there.
- **A channel PullCue is not in.** PullCue does not join a channel for a notification, so one can only post in a channel PullCue has been invited to. In a channel it is not in, `/pullcue list` and `/pullcue add` open nothing and answer, for the user only: "PullCue is not in this channel, so it cannot post here. Run /invite @PullCue to invite it, then run /pullcue list again." `/pullcue add` gives the same answer, ending "run /pullcue add again." The window that `/pullcue` opens says the same in place of the channel's notifications. Notifications left behind after PullCue was removed from a channel have no effect, since nothing can post there. Once PullCue is invited back, they work again and can be managed. A list or form that was already open when PullCue was removed still deletes notifications, but refuses to save one. If PullCue cannot find out whether it is in the channel, it goes on as if it were.
- **Direct messages.** In a direct message, `/pullcue list` and `/pullcue add` tell the user to run them in a channel, and so does the window that `/pullcue` opens.

Typing repositories and labels is the first version. Choosing them from lists is in [Ideas for later](#ideas-for-later).

### Who can manage channel notifications

There is no admin role. Any user can add, change or delete a channel notification, on one condition:

- **The user can read the channel notification's repositories.** Their linked GitHub account must have read access to every repository the notification names. For a change, that means the repositories named before and after it. A user who has linked several GitHub accounts needs, for each repository, one account that can read it. A repository the notification names that has since been deleted, or that PullCue is no longer installed on, is the one exception, described in [Saving a channel notification](#saving-a-channel-notification).

That is the only condition, apart from a secret team. The user does not need to have created the channel notification, to be in the team it names, or to hold any role in Slack or GitHub. To name a secret team in a notification, the user must be a member of it, even if they own the organisation, as [Saving a channel notification](#saving-a-channel-notification) says.

The condition exists because of private repositories. A channel post shows a PR's title, description, author and labels to everyone in the channel, including people who cannot see the repository on GitHub. The person who decides where a repository's PRs are posted must therefore be someone entitled to see them. This is the concern described in [design.md](design.md#visibility-of-repository-data-in-slack).

- A user who has not linked their GitHub account cannot manage channel notifications, because PullCue cannot tell what they can read. They can open a channel's list. Add, Edit and Delete tell them to link first.
- Anyone who can run the command in a channel can see that channel's list. The channel already sees the PRs that its notifications post.
- Access is checked when the channel notification is saved. A notification stays in place if the person who saved it later loses access or leaves.

### Saving a channel notification

When a channel notification is saved, PullCue checks that:

- The user can read every repository the channel notification names, as above.
- Every repository is one PullCue is installed on.
- Every repository, and the team if there is one, is in the channel notification's organisation. A name may be written with the organisation in front, as `acme/api`, but only that organisation's. The team exists. Repositories owned by a personal account cannot have a team.
- A secret team is one the user is in, with one of their linked GitHub accounts. A team that is not secret can be seen by every member of the organisation and needs nothing more. A change that keeps the secret team a channel notification names already needs nothing more either, since the notification shows it. If the secret team has been renamed since, the notification keeps the name it was saved with until one of the team's members saves it, so that the new name is not shown to anyone else.
- A change that leaves the team as it is keeps the channel notification's own team, even if the team or the organisation has been renamed. A team that was deleted and made again under the same name is another team. To use it, save the notification without a team, then change it again and name the team.
- PullCue is a member of the channel.

If a check fails, the form says which, under each field at fault, and says the same about a repository whether it does not exist, PullCue is not installed on it, or the user cannot read it, so that a private repository's existence is not revealed. In the same way, a secret team the user is not in gets the message for a team that does not exist. A channel notification whose repository is later deleted or removed from PullCue stays, and matches nothing in that repository. Nobody can show they can read such a repository, so when a notification is changed or deleted, PullCue does not check access to a repository the notification names if GitHub says it no longer exists or that PullCue is not installed on it. Any linked user who can read the notification's other repositories can then delete the notification, or change it to leave that repository out. A change that keeps it is refused, with a message that it is no longer available and should be removed. If PullCue cannot ask GitHub, or GitHub gives no clear answer, the notification cannot be changed or deleted until it can. A repository PullCue is still installed on is always checked, even a private one the user cannot read.

### Matching

- **Repositories.** A channel notification only ever matches PRs in the repositories it names.
- **Team.** The channel notification matches once the team has been requested as a reviewer, whether by the author, by someone else, or automatically through CODEOWNERS. It stays matched after the request disappears. GitHub removes a team's request when one of its members reviews on the team's behalf, so the current request list alone is not enough.
- **Labels.** Labels are checked against the PR's labels at the time PullCue evaluates the channel notification.
- **The wait for labels.** Labels are often added by a workflow, 10 to 30 seconds after the PR is opened. A channel notification with labels under "Skip if labelled" therefore posts nothing until a minute after the PR was opened, or marked ready for review. PullCue then checks the notification against the PR as it is, and posts it if it still matches, up to 10 seconds later. A notification without such labels does not wait: if it requires a label, it posts when the label is added. Personal notifications do not wait either, because they are about an event, and use the labels the PR has when it happens.
- **What the wait can miss.** A label to skip that is added after the wait comes too late, and the post stays. A PR that is closed or merged when the wait ends is not posted, and if it is reopened later, it is posted at its next change of the kinds below. Where another channel notification in the same channel also matches, the first notification in the list still decides, so the channel's post waits if that notification does.
- **When channel notifications are evaluated.** PullCue evaluates notifications when a PR is opened, marked ready for review, has a reviewer requested, or has a label added or removed. A PR that starts matching later, for example when someone adds a label, is posted then.
- **Drafts.** Draft PRs are not posted until they are marked ready for review. GitHub does not request code owner reviews on drafts either.
- **Closed PRs.** A closed PR is never posted for the first time.
- **A post that has to wait,** because Slack takes no messages for a while, is made only if the PR is still open and not a draft, and the channel notification still exists and still matches it.
- **Several channel notifications.** Notifications are evaluated independently. A PR that matches several notifications is posted in each of their channels, once per channel. To split a team's PRs between channels, give the notifications opposite labels, as in the example above.
- **Several channel notifications, one channel.** If two notifications that post in the same channel match a PR, there is one original message, and the first notification in the channel's list decides it, its ping and its follow-ups.
- **Channel notifications added later.** A new notification posts the PRs that match it from then on. An open PR that already matched is posted at its next change of the kinds above, such as a label added.
- **No longer matching.** Once a PR has been posted, the post stays even if the PR stops matching, for example because a label was removed. Follow-up notifications still go to it.

Matching does not depend on identity links. Posts name the GitHub author, and their Slack user as well when they have linked.

### The original message

When a channel notification first matches a PR, PullCue posts one message in the notification's channel. It is a line with the PR's number, linked to it, and its title, above a card. Slack names a thread by that line, so a reply also sent to the channel says which PR it is about. The card has the PR's title, the repository and the team that matched, the PR's description, and below a line the author, with their GitHub picture, and the labels. In plain text, a post looks like this:

```
PR 1423  Add rate limiting to /search
acme/api  ·  for acme/payments
Limits each client to 100 searches a minute.
Clients over the limit get a 429 answer.…  Read more
alice (@Alice)   ·   🏷️ backend
```

- **The card's style** is the channel notification's. It decides how much of the description the card shows:

  | Style | What the card shows |
  |---|---|
  | Large | The whole description. Slack folds a long one behind "Show more" |
  | Medium | Its first two lines that are not empty, or less if they are longer than about 240 characters together |
  | Medium Flat | As much as Medium, but as text with no frame, which takes less room. See below |
  | Small | Nothing until the reader opens the card, which is closed to its title, repository and team. Opened, it is the large card |

- **Medium Flat** is laid out in its own way, to take as little room as it can:

  ```
  👀 PR 1423  Add rate limiting to /search
  > Limits each client to 100 searches a minute.
  > Clients over the limit get a 429 answer.…  Read more
  alice (@Alice)  ·  acme/api  ·  Ready 2 minutes ago
  Ping @payments-duty
  ```

  The last two lines are in small print. Slack keeps the time since the PR was opened, or marked ready for review, up to date. The team and the labels are left out. An emoji takes the place of the card's icon: 👀 while the PR waits for review, 🔄 if it needs another review when the emoji last changed, ✅, 🎉 and ❌ once it is approved, merged or closed.
- **The description is plain text,** as GitHub gives it, without its formatting, images or the comments a PR template leaves. Slack still formats any `*`, `_`, `~` or backtick pairs left in it. One longer than about 2,000 characters is cut. Where a card leaves some out, "Read more" links to the PR. A PR with no description has none.
- **The author's Slack user** is named only if they have linked their account. The name links to their Slack profile and is not a mention, so a post does not notify them.
- **A channel notification with no team** shows the repository alone, and a PR with no labels leaves them out.
- **The card's icon shows where the PR is,** and PullCue changes it as the PR moves on, whatever the channel notification's follow-ups are:

  | The PR | Icon |
  |---|---|
  | Waits for review | A blue pull request |
  | Has all the reviews it needs, or the approval of the notification's team | A green pull request with a tick |
  | Was merged | A purple merge |
  | Was closed without merging | A grey pull request with a cross |

  A PR that loses its approval, or is reopened, goes back to the icon it had. A draft is never green. Slack notifies nobody of the change.
- **The rest of the card** is brought up to date only when the icon changes. It then shows the PR's title, description and labels as they are, in the style and with the team the channel notification has by then. An edit to the PR alone does not change the post.
- **A post whose channel notification was deleted** stays as it was.

A follow-up reply says what happened in one line, such as "Approved by @alice for acme/payments", with the approvers linked to GitHub, "Merged into main" or "Closed without merging". It is in small print, and starts with the event's icon. A follow-up posted as a new message goes on with the PR's repository, number and title.

#### The ping

A channel notification can name one person or one Slack user group, such as `@payments-duty`, to mention when a review is needed, to catch the eye of whoever is on review duty. Nobody is mentioned unless the notification says so.

- **Where it is.** The post has a line of its own between the PR's number and title and the card: "For review: @alice". In a Medium Flat post it is the last line: "Ping @alice".
- **When a review is needed.** The original message mentions the person or the group, and so does a follow-up that says [another review is required](#another-review-is-required). Other follow-ups and changes of the card do not, and nor does a review requested again later.
- **Only a PR that needs a review pings.** A PR that already has every review it needs, or the approval of the notification's team, when it is first posted is posted without the line.
- **A post keeps the ping it was posted with.** Changing a channel notification's ping affects the messages after it, so that a change to an old post never mentions anyone new.
- **Someone who leaves Slack is no longer pinged.** When the Slack account of the person a channel notification pings is deactivated, PullCue removes the ping and leaves the rest of the notification as it is. The channel is told: "PullCue removed the ping from the channel notification for acme/api, because @Dana's Slack account has been deactivated." PullCue does not choose someone else.
- **A user group that is disabled in Slack is no longer pinged** either. PullCue looks once a day, and tells the channel: "PullCue removed the ping from the channel notification for acme/api, because the user group @payments-duty has been disabled in Slack." Until then the posts go on with the mention.
- **One person or one user group, each chosen from a list.** Under "Ping (optional)", the form has a row with a list of the people in the workspace, "Person", and one with a list of its user groups, "User group". The second lists each group's handle and name, and narrows as the user types a part of either. Choosing both is refused: "Choose a person or a user group, not both." A channel notification cannot name several people or groups, or `@here`, `@channel` and `@everyone`.
- **A workspace without user groups** has only the row for a person. Slack has user groups on its paid plans only. The form is the same if the Slack App lacks the permission to list the groups. A channel notification that already pings a group still shows both rows.
- **Whom Slack notifies is up to Slack.** It follows each person's own notification settings. The person, or the group's members, should be in the channel, and PullCue does not check that they are.
- **It does not follow from the notification's team.** The team says which PRs match, and the ping who is told. The person pinged, or a member of the group, need not be in the team or have linked an account. A GitHub team is not a Slack user group, and PullCue does not match one to the other.

PullCue remembers the original message, so follow-ups can reply in its thread or react to it.

### Follow-up notifications

Each channel notification sets a mode for four events:

| Setting | Event |
|---|---|
| `notify_on_approval` | [Approval](#approval): the notification's team approves, or for a notification with no team, the PR has all the reviews it needs |
| `notify_on_re_review` | [Another review is required](#another-review-is-required) |
| `notify_on_merge` | The PR was merged |
| `notify_on_close` | The PR was closed without merging |

The modes are:

| Mode | In the form | What PullCue does |
|---|---|---|
| `none` | Do nothing | Nothing |
| `message` | Post a new message | Posts a new message in the channel. It names and links the PR, since it is not attached to the original. |
| `thread` | Reply in thread | Replies in the original message's thread |
| `thread_channel` | Reply in thread, also in channel | Replies in the thread and also sends the reply to the channel, as Slack's "Also send to channel" does |
| `emoji` | Add a reaction | Adds one or more reactions to the original message |

Default reactions, proposed:

| Event | Reactions |
|---|---|
| Approval | `white_check_mark` |
| Another review required | `arrows_counterclockwise` |
| Merge | `tada` |
| Close | `x` |

The reactions are a deployment-wide setting, so a customer can use their own custom emoji, such as a `merged` icon. Each event can have several. The settings are the `PULLCUE_REACTIONS_` variables in [design.md](design.md#variables). Reactions chosen for each channel notification could come later.

#### Approval

When a PR needs several teams, each team's channel wants to know when one of its own people has approved, so that nobody else in the team starts a review that is no longer needed.

- **A channel notification with a team** follows the team's approval: one of the team's people approves, and GitHub counts the review for the team, as [Another review is required](#another-review-is-required) describes. The message is "Approved by @alice for acme/payments", naming only the people who approved for the team.
- **A channel notification with no team** follows the PR as a whole: it has all the reviews it needs, by the same definition as [Reviews complete](#reviews-complete). The message is "Approved by @alice, @bob", naming every approver.
- **Once for each approval.** A second approver from the same team says nothing. When the whole PR becomes approved after a team's approval, the team's channel gets nothing more.
- **Approved without the team.** If the PR gets all the reviews it needs before the notification's team approves, for example because other reviewers were enough, the team's channel is told as a notification with no team would be: "Approved by @dave". If the team approves later, that is told too.
- **An enterprise team's approval is never named.** GitHub does not say that a review was made for a team that the enterprise owns, whose slug begins with `ent:`. The channel of such a team is told once the PR has all the reviews it needs, as under "Approved without the team", and is not told that [another review is required](#another-review-is-required). PullCue does not wait for such a team to be named.
- **Again after a loss.** If the approval is dismissed and given again, the `message`, `thread` and `thread_channel` modes post again. A reaction that is already there is left as it is.
- **Not while it is a draft, or closed.** An approval given while the PR is a draft is told when it is marked ready for review. For a team's own approval, marking the PR a draft and ready again does not tell it twice. The whole PR's approval is told again, since a draft never has all the reviews it needs.
- **GitHub names the team a moment after the review.** PullCue waits up to 5 seconds for it, if a channel notification that has matched the PR names a team that has not approved. If GitHub has not named the team by then, the message comes with the next event about the PR while it is open, and not at all if the next event is its merge. If that approval was also the last one the PR needed, the channel can then get two messages: "Approved by @alice" first, and "Approved by @alice for acme/payments" with the next event.

#### Another review is required

GitHub can dismiss approvals when someone pushes to a PR ("Dismiss stale pull request approvals when new commits are pushed"). It then dismisses every team's approval, whichever files the push changed, and asks nobody to review again. This event tells the team.

- **When it happens.** The channel notification's team had approved the PR, its approval no longer stands, and the PR still lacks a review it needs. A dismissal by hand counts as well as one by a push.
- **Only the teams that had approved are told.** If `payments` had approved and `search` had not, a push tells the channel of `payments` alone. The post for `search` still stands, as its review was never given. If both had approved, both are told.
- **A channel notification with no team** goes by the PR as a whole: it had every review it needs, and now does not.
- **Once for each approval that is lost.** More pushes say nothing until the team has approved again.
- **Not while it is a draft, or closed.** Marking a PR as a draft and then as ready again does not send it. If the approval is dismissed while the PR is a draft, the message is sent when the PR is marked ready for review.
- **Not when a reviewer requests changes** after approving. The next step is then the author's.
- **It does not wait for checks.** The message is sent at the push, while the checks run again.
- **Which approvals are a team's** is up to GitHub. It counts a review for a team when the team's review was requested and one of its members reviews. An approval that GitHub counts for no team is not the notification's team's either.
- **An approval that PullCue never recorded does not count,** such as one that was given and dismissed while PullCue was stopped.
- **Not for a PR that is posted at the same moment,** such as a draft that lost its approval and is then marked ready for review. The post itself asks for the review.

The message is "Another review is required from acme/payments", without the team for a channel notification that names none, or "@alice another review is required from acme/payments" if the notification has a ping. PullCue cannot tell whether the push changed the team's files, since it never reads a repository's contents.

### Slack requirements

- PullCue's bot must be a member of the channel of each notification, public or private, to post and react there. `/pullcue list` and `/pullcue add` say when it is not, and notifications there cannot be listed, added or changed until it is invited. If the bot is removed from a channel after a notification is saved, the notification's posts there are dropped until it is invited again. A PR whose post was dropped is posted at its next change of the kinds under [Matching](#matching).
- PullCue finds out whether it is in a channel with the `channels:read` and `groups:read` scopes, which read channel information and membership, never messages.
- Reactions need the `reactions:write` scope, one of the scopes listed in [design.md](design.md#slack-app).

## After an outage

A notification can be held up in three ways: PullCue is stopped, GitHub's webhooks come late or not at all, or Slack takes no messages. None of them loses it at once. Every 5 minutes, PullCue asks GitHub which PRs changed, and finds what no webhook told it. It does so within 5 minutes of starting, too. While Slack takes no messages, PullCue keeps what it has to tell, tries again, and sends it once Slack takes messages again. How it works is in [implementation.md](implementation.md#asking-github-what-changed).

- **Up to 30 minutes late, everything is sent.** A notification that fell due during the outage arrives after it, for people and channels alike. The 30 minutes count from when it happened on GitHub. A check run counts from when GitHub told PullCue, because the app that reports a check run can give it any time. What PullCue finds when it asks GitHub counts from the last time it was up to date.
- **After more than 30 minutes, a person gets one DM.** If one thing is due, it is the usual DM, with "This notification is late because PullCue is catching up" under it. If several are, it is a list with a line for each PR, which links to it and says what happened:

  ```
  PullCue is catching up. Here is what happened to your pull requests:

  • PR 12 Fix the login page: approved
  • PR 15 Add export: changes requested by @sam, checks failed
  • PR 18 Update the README: the Deploy workflow failed after merge
  ```

  The repository is named before the number if the PRs are in more than one. A checks failed DM that is there already for the same commit is edited, and its checks are not in the list. If another check fails on a commit whose failure was in a list, the author gets the usual DM, which names every failed check. An offer to subscribe to a repository is never late, and is sent as always.
- **After more than 30 minutes, a channel's posts are brought up to date first.** Each is edited to show the PR as it is now, and gets the reactions that its channel notification asks for.
- **What is left for the channel is one message.** That is the PRs that would have been posted meanwhile and are still open, and what a channel notification reports as a reply or a new message about a PR that is posted already. If it is one thing, it is sent as on any day, with "This notification is late because PullCue is catching up" under it. If there are several, they are a list with a line for each PR:

  ```
  PullCue is catching up, the following is a condensed list of updates:

  • [Open, Approved] PR 1234 Add rate limits
  • [Open] PR 1255 Fix the retry loop
  • [Merged] PR 1200 Remove the old exporter

  For review: @alex @sam
  ```

  - **The words in brackets.** A PR that the channel had not been shown is "Open". It is also "Approved", or "Another review required", if that is so now and its channel notification reports it in any way. A PR that has a post has only what happened to it: "Approved", "Another review required", "Merged" or "Closed".
  - **The last line** mentions everyone whom the channel notifications ping, once each, if a PR of theirs is new to the channel or needs another review, and has not been approved. If there is nobody to mention, there is no such line.
- **A PR that is only in a list gets no post of its own.** What happens to it later is a reply in the list's thread, which names the PR, also if the channel notification asks for reactions. If the notification asks for a new message, it is one. The list itself is never edited and gets no reactions.
- **What came on time goes out as on any day,** after the late message. Only something that is due between two late things is in the list with them.
- **Late notifications wait for each other.** PullCue holds them until it has asked GitHub what it missed, for at most 10 minutes, so that one message can tell all of them. A person or a channel can still get more than one late message for one outage, for example when more comes in after the first has gone, or when more than 30 PRs are waiting for them.
- **It describes the PR as it is now.** If a PR was approved, had its approvals dismissed and was approved again while PullCue was stopped, the author gets one DM, not two. A check that failed while PullCue was stopped and has passed since is told to nobody. In rare cases something that is still so is missed too, such as a check that fails on a PR that nobody has changed for more than 24 hours, if its webhook was lost. [implementation.md](implementation.md#what-pullcue-can-miss) lists the cases.
- **A notification that no longer applies is not sent.** A PR that was opened and merged during the outage is not posted to a channel, because a closed PR is never posted for the first time. Reviews complete, changes requested and checks failed are not sent for a PR that has since merged or closed, nor checks failed after a new push. A post-merge workflow failure can still be sent. A notification that the user has since switched off, or one for a channel notification that has since been deleted, is not sent either.
- **The limits are 30 days and 24 hours.** If PullCue was stopped for more than 30 days, it can miss what changed before that. A notification that PullCue has not been able to send for 24 hours is dropped.
- **A repository that PullCue is newly installed on** is treated in the same way. Its open PRs that changed in the last 24 hours are new to PullCue. Those that match a channel notification are posted within a few minutes, and as one list if there are several from more than 30 minutes ago. This is not so when PullCue is first installed for an organisation, where it tells nothing from before.
- **Slack commands and forms are not replayed.** A `/pullcue` command run, a button pressed or a form submitted while PullCue is stopped fails, and the user does it again.

## Small and large installations

PullCue may be installed on one person's repositories, on one GitHub organisation or on several. Its Slack App may cover one workspace or several workspaces of an Enterprise Grid organisation. Everything above works the same in each case. This section says how.

### A personal GitHub account

PullCue can be installed on repositories owned by a personal account, with no GitHub organisation involved.

- **No teams.** A personal account has no teams, so a channel notification there cannot name one. Notifications use repositories and labels.
- **Only the owner can link.** GitHub lets nobody else authorise a GitHub App that a personal account owns. Collaborators get no personal notifications and cannot manage channel notifications, but channel posts cover their PRs. To include them, the owner moves the repositories to an organisation, which can be a free one, and makes them members.
- **A GitHub Enterprise Server before 3.19 lets collaborators link too.** The next two points are about them.
- **The wrong-account warning looks at repositories.** With no organisation to be a member of, PullCue warns if the linked account cannot read any repository PullCue is installed on.
- **Links are not removed when a collaborator is removed.** GitHub does not tell PullCue about that on a personal account. The link stays until the user disconnects or their Slack account is deactivated. It does no harm, because a removed collaborator has no PRs to be notified about and cannot manage channel notifications.
- **Managing channel notifications is the same.** The condition is still read access to the notification's repositories.

### Several GitHub organisations

- **Names carry the organisation.** A channel notification's form names the organisation once, and its repositories and team within it. The list writes each repository as `org/repo`, and the team without its organisation, which is the same one. Messages always write `org/repo` and `org/team-slug`. Two organisations can each have a `payments` team and they are different teams.
- **One link covers every organisation.** A GitHub account is the same account in each organisation, so a user links once.
- **Personal notifications are per repository.** A user subscribes to each repository they want to hear about, in any organisation PullCue is installed on, and is offered each one the first time PullCue sees one of their PRs there.
- **A channel notification names one organisation.** A team can only be requested on its own organisation's repositories, and the form names the organisation first, so every notification names repositories from one organisation. A channel that follows several organisations has a notification for each.
- **The form lists up to 100 organisations.** Slack's select holds 100 options, so a deployment installed on more lists the first 100 by name and says so. A channel notification's own organisation is always listed.
- **Access is checked per repository.** The condition for managing a channel notification needs no special handling across organisations. GitHub lets every member of an enterprise read its internal repositories, so a person can subscribe to one in an organisation they are not in. The [daily check](#unlinking) keeps the link of such a person.
- **One list of channel notifications.** All organisations share it.

### Slack Enterprise Grid

- **One app.** The customer still has one PullCue Slack App. It is installed once for the Grid organisation and then added to the workspaces that should have it.
- **One identity.** On Grid a person has one Slack identity across the whole organisation. They link once, from any workspace, and their link, and with it their subscriptions, follow them everywhere.
- **One DM conversation.** On Grid, direct messages belong to the organisation, not to a workspace. A user has one conversation with PullCue and receives each notification once, whichever workspace they are looking at. There is no per-workspace choice for personal notifications.
- **Where PullCue is available.** `/pullcue` and the App Home tab work in every workspace the app has been added to, and show the same settings in each.
- **People PullCue cannot reach.** Someone who is only in workspaces the app has not been added to cannot use PullCue. PullCue treats a DM it cannot deliver to them as it treats an author who has not linked.
- **Channels are identified, not named.** A channel belongs to a workspace, and two workspaces can each have a `#reviews` channel. Slack gives every channel an ID that is unique across the organisation, and that is what a channel notification holds. A notification posts to the channel its command was run in, so a user never types a channel or a workspace.
- **Where a channel notification can post.** The channel must be in a workspace the app has been added to. A channel shared between workspaces works as one channel.
- **One list of channel notifications.** All workspaces share it.
- **Reactions.** A custom emoji used as a reaction must exist in every workspace where a channel notification posts. An emoji added for the whole Grid organisation is the simple way to ensure that.
- **A workspace install inside a Grid organisation.** If the customer installed the app on one workspace only, PullCue serves that workspace's members and channels and nobody else.

## Ideas for later

- **Ready to merge.** One DM when reviews are complete and required checks pass, instead of two separate events.
- **Review requested** from the user, for reviewers rather than authors.
- **Merge conflict** with the base branch.
- **Post-merge success**, such as a deploy workflow finishing.
- **Reminders** for PRs that have waited a long time for review, in DMs or in channels.
- **Checks on the original message.** Show the state of the PR's checks on the channel post, as its icon shows the state of its reviews.
- **Pickers in the channel notification form.** Choosing repositories, the team and labels from lists instead of typing them.
- **Editing channel notifications by conversation.** A small chatbot in Slack that turns a plain request, such as "send payments PRs labelled frontend to this channel", into the same operations as the form. It would use Claude through the Messages API, with a Haiku model and a fixed set of tools, and an API key that the customer supplies. With no key the feature is off, so nothing else depends on it.
- **Suggested links.** For organisations with SAML single sign-on, PullCue could match a member's GitHub identity to their Slack account by email and DM them a "confirm your link" prompt. This only helps customers on GitHub Enterprise Cloud with SAML. The mechanics are in [implementation.md](implementation.md#suggested-links-later).

## Open questions

- **Reviews complete without required reviews.** On a branch with no review requirement, GitHub's own decision makes the first approval fire the event, so PullCue's stricter fallback rarely applies. Is that right, or should repositories with no review requirement never send this event?
- **Who caused a post-merge failure.** When several PRs merge close together, a workflow with a concurrency group may run only on the latest commit, and the failure is reported to that PR's author even if an earlier PR caused it. Also, should the person who merged hear as well as the author?
- **All matches or first match.** Channel notifications are evaluated independently. An ordered list where the first match wins would make splitting a team between channels simpler, but makes the list order matter.
- **PR stops matching.** Should PullCue delete or mark the post when, for example, a required label is removed?
- **Undoing reactions.** Should PullCue remove the approval reaction when approval is lost, or the close reaction when a PR is reopened?
- **More than one mode.** Should a setting accept a list, such as `[thread, emoji]`?
- **A list of every channel notification.** `/pullcue list` shows one channel's notifications. Nothing shows every notification in the deployment, for example to find all the channels a repository's PRs are posted to. If that is added, should it leave out notifications for repositories the user cannot read?
- **Channel notifications that cover many repositories.** A team that reviews across dozens of repositories has to list them all. A notification could instead accept every repository in an organisation, but the read-access condition would then have to be applied to each PR as it arrives, not once when the notification is saved.
- **Profiles across workspaces.** On Grid, a channel post may name a linked author who is not in the channel's workspace. With an org-level install the name is not a link, since there is no one workspace to link to.
