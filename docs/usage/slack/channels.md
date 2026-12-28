# Post pull requests in a channel

A channel can have PullCue post pull requests in it, so that a team sees what is waiting for its review without anyone watching GitHub. What gets posted is decided by the channel's notifications, which anyone on the team can set up and change from the channel itself.

<!-- SCREENSHOT images/channel-post.png
Shows: a channel with one PullCue post from a channel notification with the medium card: the line "PR <number>" and the pull request's title, then the card with its title, "<org>/<repository> · for <org>/<team>", two lines of its description with "Read more", and the author's picture, "<login> (@<Slack user>)" and a label. Under it, a thread with one reply, "Approved by @<login>", and a reaction on the post.
Purpose: the main picture of this page: a post and how it is followed up.
-->

## What a channel notification covers

A channel notification belongs to one channel, and says which pull requests are posted there.

| In the form | Meaning |
|---|---|
| **Organisation** | The GitHub organisation, or personal account, that owns the repositories |
| **Repositories** | One or more repositories, separated by commas. Only their pull requests are posted |
| **Team** | A GitHub team, by its slug, such as `payments`. The slug of a team that your GitHub enterprise owns begins with `ent:`, such as `ent:payments`. Only pull requests that ask for this team's review are posted. Leave it empty to post every pull request in the repositories |
| **Must have labels** | Labels that must all be on the pull request |
| **Skip if labelled** | A pull request with any of these labels is not posted. A notification with any of these [waits a minute](#what-gets-posted-and-when) before it posts |
| **Ping** | One person, or one Slack user group, to mention when a review is needed. Leave it empty to ping nobody. See [Ping someone](#ping-someone) |
| **Needs a review** | The size of the card that PullCue posts, which is how much of the pull request's description it shows. See [The card](#the-card) |
| **Approved**, **Another review required**, **Merged**, **Closed** | What PullCue does to the post when that happens. See [Following up](#following-up) |

## Before you start

- **Invite PullCue to the channel.** Run `/invite @PullCue` there. It can only post in channels it is a member of, public or private.
- **Connect your GitHub account,** if you have not. See [Connect your GitHub account](connect.md). Anyone can look at a channel's notifications, but only a linked user can change them.

## Add a channel notification

1. **In the channel, run `/pullcue add`.** A form opens that only you can see. It may say "Loading form…" for a moment.

   <!-- SCREENSHOT images/rule-form.png
   Shows: the "Add a notification" form: the line that begins "Choose which pull requests PullCue posts in #<channel>", then Organisation, Repositories and Team, the header Labels with Must have labels and Skip if labelled, the header Ping (optional) with Person and User group, and the header Actions with the rows Needs a review, Approved, Another review required, Merged and Closed, each with a menu at its right, filled in with example values (api, web / payments / frontend).
   -->

2. **Fill it in and press Save.** It says "Saving notification…" while PullCue checks the repositories with GitHub. If something is wrong, the form comes back as you filled it in. The top of it names the fields to look at, and the reason is under each, in red.
3. **PullCue shows the channel's notifications,** with the new one in it.

If you close the form while it says "Saving notification…", PullCue carries on. It sends you a direct message only if the notification could not be saved.

The notification belongs to the channel you ran the command in. The form has no field for the channel.

## See, change and delete channel notifications

Run `/pullcue list` in the channel.

<!-- SCREENSHOT images/rule-list.png
Shows: the "Channel notifications" window for a channel with two notifications. Each one shows its repositories, the team requested and its labels, then the rows Needs a review, Approved, Another review required, Merged and Closed, with the menu at its right open on one of them to show Edit and Delete. The white "Add a new notification" button is at the bottom, above a green "Close" button.
-->

- Each notification shows which pull requests it posts. Its repositories and team link to GitHub. Under that is what PullCue does when a pull request needs a review, is approved, needs another review, is merged or is closed.
- The menu beside a notification has **Edit**, which opens the same form, and **Delete**, which asks you to confirm.
- After you save or delete, press **Close**, or **Back to the list** to make another change.
- **Add a new notification** is at the bottom. A channel can have 5 notifications set up. If it has that many, delete one to add another.
- To move a notification to another channel, delete it and add it there.
- **The channel is told.** When someone adds, changes or deletes a notification, PullCue says so in the channel, in small print, naming them and the notification's repositories, team and labels. For example: "@alice changed the channel notification for acme/api (team acme/payments). It is now for acme/api, acme/web (team acme/payments)."

## Who can change a channel notification

There is no administrator. You can add, change or delete a channel notification if **your GitHub account can read every repository it names**. You do not need to have added it yourself, or to be in the team it names. The one exception is a secret team on GitHub: to choose one, you must be in it.

This is because a post shows a pull request's title, description, author and labels to everyone in the channel, including people who cannot see the repository on GitHub. Whoever decides where a repository's pull requests appear must be someone who is allowed to see them.

## What gets posted, and when

- **Once per pull request.** PullCue posts when a pull request first fits the notification's settings: when it is opened, when the team's review is requested, when a label is added or removed, or when a draft is marked ready for review.
- **A notification with "Skip if labelled" waits a minute** after a pull request is opened or marked ready for review, and then posts it if it still fits. This gives a workflow time to add its labels. A label to skip that is added later than that does not remove the post, and a pull request that is merged or closed by then is not posted. If one is reopened later, it is posted the next time something about it changes, such as a label being added.
- **Drafts are not posted** until they are ready for review.
- **The post names the author,** and their Slack user if they have connected, without notifying them.
- **The post stays** if the pull request stops fitting the settings later, for example when a label is removed.
- **A new notification looks forward.** It posts pull requests that fit its settings from now on. One that is already open is posted the next time something about it changes, such as a label being added.
- **Two notifications in one channel** that both cover a pull request post it once. The first one in the list decides who is pinged and what follows.
- **Notifications in different channels** each post it, once in each channel.

## The card

Each post is a card with the pull request's title, its repository, the team, its author and its labels, unless you choose **Medium Flat**. The size chosen beside **Needs a review** decides how much of the description it shows.

| Choice | What you see |
|---|---|
| **Large card** | The whole description. Slack folds a long one behind **Show more** |
| **Medium card** | The first two lines, or less if they are long, with a **Read more** link to GitHub if there is more. This is what a notification has unless you choose another |
| **Medium Flat** | As much as the medium card, as plain text with no frame, which takes less room. It shows how long ago the pull request was ready for review, and leaves out the team and the labels |
| **Small card** | Only the title, repository and team, until you open the card |

[Card sizes](cards.md) has more about each, with a picture.

The description is shown as plain text. Web addresses in it are not links, and the bullets of a list are left out. A very long one is cut, with a **Read more** link.

The card's icon shows where the pull request is, and changes by itself:

| Icon | The pull request |
|---|---|
| Blue pull request | Is waiting for review |
| Green pull request with a tick | Has every approval it needs, or, if the notification names a team, the team has approved |
| Purple merge | Was merged |
| Grey pull request with a cross | Was closed without merging |

The title, description and labels on the card are brought up to date at the same time. Between those changes, editing the pull request does not change the post.

## Ping someone

To catch the eye of whoever is on review duty, give the notification a **Ping**. Each post then has a line above the card, such as "For review: @alice".

If your workspace has Slack user groups, such as `@payments-duty`, the form has two lists under **Ping**. Use one of them:

- **Person:** choose one person.
- **User group:** choose one group. Type part of its handle or its name to shorten the list.

To choose someone else, or nobody, first remove the one that is there with the **×** beside the name.

If your workspace has no user groups, the form has only **Person**. Slack has user groups on its paid plans only.

- **The post pings,** and so does the message that says another review is required. Other follow-ups and changes of the card's icon do not.
- **A pull request that is already approved,** or already approved by the notification's team, when it is posted does not ping.
- **Invite them to the channel,** and the members of a group too. Slack may not notify someone who is not in it. Their own Slack notification settings apply too.
- **If the person on duty changes,** edit the notification and choose the next one. With a user group, change its members in Slack and leave the notification alone.
- **If the person leaves Slack,** PullCue removes the ping and says so in the channel. The rest of the notification stays as it is. The same happens within a day if a user group is disabled in Slack.
- **Changing the ping** affects new messages only.
- Several people or groups, `@here`, `@channel` and `@everyone` cannot be chosen.

## Following up

For each of approved, another review required, merged and closed, a channel notification says what else PullCue does, beside changing the card's icon.

| Choice | What you see |
|---|---|
| **Do nothing** | Nothing |
| **Add a reaction** | A reaction on the post |
| **Reply in thread** | A reply under the post, such as "Approved by @alice for acme/payments", "Another review is required from acme/payments", "Merged into main" or "Closed without merging" |
| **Reply in thread, also in channel** | The same reply, also shown in the channel |
| **Post a new message** | A new message in the channel that names the pull request |

<!-- SCREENSHOT images/channel-followups.png
Shows: three posts in a channel, one for each style: one with a reaction only, one with a thread reply "Merged into main", and one followed by a new message "Closed without merging" that names the pull request.
-->

- **"Approved" means the notification's team has approved.** When one of the team's people approves for it, the channel is told, so that nobody else in the team starts the same review. The message names only the team's approvers. When the whole pull request becomes approved later, the channel gets nothing more. If it becomes approved before the team has approved, the channel is told that, naming every approver, and is told again when the team approves.
  - If the notification names no team, it means every approval it needs, the same as the [Reviews complete](personal-notifications.md#reviews-complete) message, and the message names every approver.
  - A second approver from the same team adds nothing. If the approval is dismissed and given again, the channel is told again.
  - GitHub says which team a review is for a moment after the review. PullCue waits a few seconds for it, and if GitHub is slower, the message comes with the next change to the pull request.
  - For a team that your enterprise owns, whose slug begins with `ent:`, GitHub does not say so at all. The channel is told when the pull request has every approval it needs, and is not told that another review is required.
- **"Another review is required" means the team approved, and its approval was dismissed.** A repository can be set to do that when someone pushes a commit. GitHub does not ask the team again, so this is how the team finds out. If the notification names no team, it means the pull request had every approval it needs and no longer does.
  - Only a team that had approved is told. A team that has not reviewed yet still has the first post.
  - The channel is told once. More pushes add nothing until the team has approved again.
  - A pull request marked as a draft and then as ready again does not count. If the approval is dismissed while it is a draft, the channel is told when it is ready.
  - If a reviewer requests changes after approving, the channel is not told, because the author has to act first.
- **After PullCue has been stopped, or Slack has had trouble,** for more than 30 minutes, the channel gets what it missed in one message. The icons and the reactions of posts that are there are brought up to date first.
  - If the channel missed one thing, it gets the usual message, with "Late notification due to an outage" under it.
  - If it missed several, it gets a list with a line for each pull request, such as "[Open, Approved] PR 1234 Add rate limits". The last line mentions the people your notifications ping, if a pull request in the list still needs their review.
  - A pull request that was first shown in a list gets no post of its own. What happens to it later is a reply in the list's thread, even if the notification adds reactions, or a new message if it asks for one.
  - A pull request that was opened and merged while PullCue was stopped is not in the list.
- **Which reactions are used** is set for your whole organisation by whoever installed PullCue.

## An example: splitting a team's pull requests

The payments team wants frontend pull requests in one channel and everything else in another. They add one notification in each channel, with opposite labels.

| In the form | Added in `#payments-frontend` | Added in `#payments-reviews` |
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

## Next

[Card sizes](cards.md).
