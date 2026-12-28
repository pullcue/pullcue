# Card sizes

PullCue posts each pull request in a channel as a card, which comes in three sizes. This page shows the same pull request in each. The card's [icon](channels.md#the-card) says where the pull request is, whatever the size.

The menu beside **Needs a review** in the form of a [channel notification](channels.md) decides the size, and different notifications can have different ones. To change it, run `/pullcue list` in the channel, and choose **Edit** in the menu beside the notification. The new size applies to later posts, and to an earlier one the next time its icon changes.

## Large

The card shows the whole description. Slack folds a long one behind **Show more**.

![A post by PullCue that begins "PR 519 Stop charging twice when a payment is retried". Below that line is a large card, with the title, the repository acme/api, the team acme/payments, all six lines of the description, the author and the label "bug"](images/card-large@3x.png)

## Medium

The card shows the first two lines of the description, or less if they are long. If there is more, **Read more** opens the pull request on GitHub. A notification has this size unless you choose another.

![The same post with a medium card. It has the title, the repository, the team, the first two lines of the description with a Read more link, the author and the label](images/card-medium@3x.png)

## Small

The card shows only the title, the repository and the team. Click it to see the whole description, the author and the labels.

![The same post with a small card. It has only the title, the repository, the team and an arrow that opens the card](images/card-small@3x.png)

## Next

[Commands](commands.md).
