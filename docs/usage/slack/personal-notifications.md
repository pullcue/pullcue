# Get notified about your pull requests

PullCue sends you a direct message when one of your own pull requests needs you. There are four kinds. You get them for the repositories you have subscribed to, and only once you have [connected your GitHub account](connect.md). To see pull requests that are waiting for your team, use [a channel](channels.md).

| Notification | You get it when |
|---|---|
| [Reviews complete](#reviews-complete) | Your pull request has every approval it needs |
| [Changes requested](#changes-requested) | A reviewer requests changes on your pull request |
| [Checks failed](#checks-failed) | A check fails on your pull request's latest commit |
| [A workflow failed after merge](#a-workflow-failed-after-merge) | A GitHub Actions workflow fails on your pull request's commit after it merges |

## Activity in a new repository

You do not have to set anything up before your first notification. The first time PullCue sees one of your pull requests in a repository, it asks whether you want notifications about that repository.

![A message titled "Subscribe to repository acme-enterprises/app?". It says "You recently created a PR in acme-enterprises/app. Would you like to receive notifications when your PRs in this repository need attention?" Below it are two buttons, Subscribe and Ignore repository](images/offer@2x.png)

- **Subscribe** turns on all four notifications for that repository, or those in [your defaults](subscriptions.md#your-defaults) if you have changed them. You can [choose differently](subscriptions.md) afterwards.
- **Ignore repository** means PullCue never asks about it again. You can still subscribe later from the App Home tab.
- You get notifications for what happens after you subscribe.

## Reviews complete

![A message titled "PR 586 is fully approved!", with the repository, the pull request's title "Retry failed payments", and "Approved by @alex-acme"](images/dm-approved@3x.png)

- **It follows your repository's own rules.** If the branch requires reviews, including reviews from code owners, the message comes when GitHub counts the pull request as approved.
- **If the branch requires no reviews,** the message comes with the first approval.
- **If a push dismisses the approvals** and the pull request is approved again, you get another message.
- **It is about reviews only.** It does not wait for checks to pass.

## Changes requested

![A message titled "Changes requested on PR 587", with the repository, the pull request's title "Add a refund button", the reviewer's comment "Please ask for confirmation before the refund is sent.", and "Requested by @alex-acme" beside a View review link](images/dm-changes-requested@3x.png)

- **It comes when a reviewer chooses "Request changes"** as they submit their review on GitHub. Comments, and reviews that only comment, send nothing.
- **One message for each reviewer.** The same reviewer sends another only after you have pushed.

## Checks failed

![A message titled "Required checks failed on PR 588", with the repository, the pull request's title "Speed up the invoice export", and a list of the checks that failed, "unit tests" and "lint"](images/dm-checks-failed@3x.png)

- **One message per commit.** If more checks fail on the same commit, PullCue adds them to the message it already sent. A new push starts a new message.
- **Required checks only, unless you say otherwise.** By default you get notifications about the checks your branch requires. You can ask for all of them.
- **Cancelled and skipped checks are not failures.**
- **You can ignore a check you know is flaky.** See [Ignoring checks and workflows](subscriptions.md#ignoring-checks-and-workflows).

## A workflow failed after merge

![A message titled "A workflow failed after PR 589 merged", with the repository, the pull request's title "Update the tax rates", and "The deploy workflow failed on main at 65dd9d6."](images/dm-workflow-failed@3x.png)

- **It covers the 24 hours after your pull request merges.** PullCue watches the workflows that run on your merge commit, such as a deploy.
- **GitHub Actions only.**

## After an outage

If PullCue was stopped, or Slack had trouble, for more than 30 minutes, you get one message that lists what you missed.

![A message that says "PullCue missed a few updates due to an outage. Here is what happened to your pull requests:". Below is a list of three: "PR 595 Show the currency on invoices: approved", "PR 596 Add a search box to orders: changes requested by @alex-acme" and "PR 597 Send the password reset by email: checks failed"](images/dm-digest@3x.png)

## Next

[Choose your notifications](subscriptions.md).
