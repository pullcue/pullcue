# Post pull requests in a channel

A channel can have PullCue post pull requests in it, so that a team sees what is waiting for its review without anyone watching GitHub. What gets posted is decided by the channel's notifications, which anyone on the team can set up and change from the channel itself.

![Two posts by PullCue in a channel. The first begins "PR 592 Warn before a card expires", and its card has the title, "acme-enterprises/app · for acme-enterprises/payments", the description and the author. The second, "PR 593 Round the invoice totals", is merged: its card's icon is purple, and under it are a party popper reaction and "1 reply"](images/channel-post@3x.png)

A channel notification belongs to one channel. It names repositories, and can be narrowed to the pull requests that ask for one GitHub team's review, and by labels.

## Before you start

- **Invite PullCue to the channel.** Run `/invite @PullCue` there. It can only post in channels it is a member of, public or private.
- **Connect your GitHub account,** if you have not. See [Connect your GitHub account](connect.md). Anyone can look at a channel's notifications, but only a linked user can change them.

## Add a channel notification

1. **In the channel, run `/pullcue add`.** A form opens that only you can see.

   ![The "Add a notification" form, filled in. Organisation is acme-enterprises, Repositories is "app" and Team is "payments". Below are Labels with Must have labels and Skip if labelled, Ping with Person, and Actions with a menu beside each of Needs a review, Approved, Another review required, Merged and Closed](images/rule-form@2x.png)

2. **Fill it in and press Save.** The form says what each field is for.
3. **PullCue shows the channel's notifications,** with the new one in it.

## See, change and delete channel notifications

Run `/pullcue list` in the channel.

![The "Channel notifications" window for #pull-requests, with one notification. It shows acme-enterprises/app, "Team requested: payments", and what PullCue does at each of Needs a review, Approved, Another review required, Merged and Closed. A menu button is at its right, and the Add a new notification button is below it](images/rule-list@2x.png)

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

![A post's thread in Slack. The post is "PR 593 Round the invoice totals", and its card's icon is green with a tick. Under it is one reply by PullCue, "Approved by @alex-acme for acme-enterprises/payments"](images/channel-thread@2x.png)

- **"Approved" means the notification's team has approved.** When one of the team's people approves for it, the channel is notified, so that nobody else in the team starts the same review. If the notification names no team, it means the pull request has every approval it needs, the same as the [Reviews complete](personal-notifications.md#reviews-complete) message.
- **"Another review is required" means the team approved, and its approval was dismissed.** A repository can be set to do that when someone pushes a commit. GitHub does not ask the team again, so this is how the team finds out. If the notification names no team, it means the pull request had every approval it needs and no longer does.
- **After an outage of more than 30 minutes,** the channel gets one message that lists what it missed.

  ![A message by PullCue in a channel: "PullCue missed a few updates due to an outage, the following is a condensed list of updates:". Below is a list of three: "[Open] PR 599 Remember the last delivery address", "[Approved] PR 598 Export orders as a spreadsheet" and "[Open, Approved] PR 600 Limit sign-in attempts"](images/channel-digest@3x.png)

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
