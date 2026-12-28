# Card sizes

PullCue posts each pull request in a channel as a card, which comes in three sizes, or as plain text with no frame, which is called Medium Flat. The [icon](channels.md#the-card), or the emoji in Medium Flat, says where the pull request is.

The menu beside **Needs a review** in the form of a [channel notification](channels.md) decides the size, and different notifications can have different ones. To change it, run `/pullcue list` in the channel, and choose **Edit** in the menu beside the notification. The new size applies to later posts, and to an earlier one the next time its icon changes.

## Large

The card shows the whole description. Slack folds a long one behind **Show more**.

![A post by PullCue that begins "PR 519 Stop charging twice when a payment is retried". Below that line is a large card, with the title, the repository acme/api, the team acme/payments, all six lines of the description, the author and the label "bug"](images/card-large@3x.png)

## Medium

The card shows the first two lines of the description, or less if they are long. If there is more, **Read more** opens the pull request on GitHub. A notification has this size unless you choose another.

![The same post with a medium card. It has the title, the repository, the team, the first two lines of the description with a Read more link, the author and the label](images/card-medium@3x.png)

## Medium Flat

The post shows as much of the description as the medium card, but has no frame, so it takes less room in the channel. Below the description, in small print, are the author, the repository and how long ago the pull request was ready for review, then whoever the notification pings. The team and the labels are left out.

The post starts with an emoji: 👀 while the pull request waits for review, 🔄 if it needs another review, ✅ once it is approved, 🎉 once it is merged and ❌ if it is closed without merging.

![The same pull request in a Medium Flat post, with no frame. An emoji of two eyes comes before "PR 519" and the title in bold. The first two lines of the description are below as a quotation, with a Read more link, then in small print the author, the repository and "Ready 1 minute ago", and "Ping @Alex Morgan"](images/card-medium-flat@3x.png)

## Small

The card shows only the title, the repository and the team. Click it to see the whole description, the author and the labels.

![The same post with a small card. It has only the title, the repository, the team and an arrow that opens the card](images/card-small@3x.png)

## Next

[Commands](commands.md).
