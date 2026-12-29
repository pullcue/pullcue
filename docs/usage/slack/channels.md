# Post pull requests in a channel

A channel can have PullCue post pull requests in it, so that a team sees what is waiting for its review without anyone watching GitHub. What gets posted is decided by the channel's notifications, which anyone on the team can set up and change from the channel itself.

<!-- SCREENSHOT images/channel-post.png
Shows: a channel with one PullCue post from a channel notification with the medium card: the line "PR <number>" and the pull request's title, then the card with its title, "<org>/<repository> · for <org>/<team>", two lines of its description with "Read more", and the author's picture, "<login> (@<Slack user>)" and a label. Under it, a thread with one reply, "Approved by @<login>", and a reaction on the post.
Purpose: the main picture of this page: a post and how it is followed up.
-->

A channel notification belongs to one channel. It names repositories, and can be narrowed to the pull requests that ask for one GitHub team's review, and by labels.

## Before you start

- **Invite PullCue to the channel.** Run `/invite @PullCue` there. It can only post in channels it is a member of, public or private.
- **Connect your GitHub account,** if you have not. See [Connect your GitHub account](connect.md). Anyone can look at a channel's notifications, but only a linked user can change them.

## Add a channel notification

1. **In the channel, run `/pullcue add`.** A form opens that only you can see.

   <!-- SCREENSHOT images/rule-form.png
   Shows: the "Add a notification" form: the line that begins "Choose which pull requests PullCue posts in #<channel>", then Organisation, Repositories and Team, the header Labels with Must have labels and Skip if labelled, the header Ping (optional) with Person and User group, and the header Actions with the rows Needs a review, Approved, Another review required, Merged and Closed, each with a menu at its right, filled in with example values (api, web / payments / frontend).
   -->

2. **Fill it in and press Save.** The form says what each field is for.
3. **PullCue shows the channel's notifications,** with the new one in it.

## See, change and delete channel notifications

Run `/pullcue list` in the channel.

<!-- SCREENSHOT images/rule-list.png
Shows: the "Channel notifications" window for a channel with two notifications. Each one shows its repositories, the team requested and its labels, then the rows Needs a review, Approved, Another review required, Merged and Closed, with the menu at its right open on one of them to show Edit and Delete. The white "Add a new notification" button is at the bottom, above a green "Close" button.
-->

- The menu beside a notification has **Edit**, which opens the same form, and **Delete**, which asks you to confirm.
- **Add a new notification** is at the bottom. A channel can have 5 notifications.
- When someone adds, changes or deletes a notification, PullCue says so in the channel, and names them.

## Who can change a channel notification

There is no administrator. You can add, change or delete a channel notification if **your GitHub account can read every repository it names**. You do not need to have added it yourself, or to be in the team it names.

## What gets posted, and when

- **Once per pull request.** PullCue posts when a pull request first fits the notification's settings: when it is opened, when the team's review is requested, when a label is added or removed, or when a draft is marked ready for review.
- **A notification with "Skip if labelled" waits a minute** after a pull request is opened or marked ready for review, and then posts it if it still fits. This gives a workflow time to add its labels.
- **Drafts are not posted** until they are ready for review.
- **Pull requests that are already open** when you add a notification are not posted at once. One is posted the next time something about it changes, such as a label being added.

## The card

Each post is a card with the pull request's title, its repository, the team, its author and its labels. The choice beside **Needs a review** decides how much of the description it shows. [Card sizes](cards.md) has a picture of each.

The card's icon shows where the pull request is, and changes by itself:

| Icon | The pull request |
|---|---|
| Blue pull request | Is waiting for review |
| Green pull request with a tick | Has every approval it needs, or, if the notification names a team, the team has approved |
| Purple merge | Was merged |
| Grey pull request with a cross | Was closed without merging |

## Ping someone

To catch the eye of whoever is on review duty, give the notification a **Ping**: one person, or one Slack user group such as `@payments-duty`. Each post then has a line above the card, such as "For review: @alice".

- **The post pings,** and so does the message that says another review is required. Other follow-ups and changes of the card's icon do not.
- **Invite them to the channel,** and the members of a group too. Slack may not notify someone who is not in it. Their own Slack notification settings apply too.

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

- **"Approved" means the notification's team has approved.** When one of the team's people approves for it, the channel is notified, so that nobody else in the team starts the same review. If the notification names no team, it means the pull request has every approval it needs, the same as the [Reviews complete](personal-notifications.md#reviews-complete) message.
- **"Another review is required" means the team approved, and its approval was dismissed.** A repository can be set to do that when someone pushes a commit. GitHub does not ask the team again, so this is how the team finds out. If the notification names no team, it means the pull request had every approval it needs and no longer does.
- **After an outage of more than 30 minutes,** the channel gets one message that lists what it missed.

  <!-- SCREENSHOT images/channel-digest.png
  Shows: the message in a channel that begins "PullCue missed a few updates due to an outage", with a line for each of three pull requests, such as "[Open, Approved] PR 1234 Add rate limits".
  -->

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

## Next

[Card sizes](cards.md).
