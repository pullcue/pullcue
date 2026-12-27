# Get notified about your pull requests

PullCue sends you a direct message when one of your own pull requests needs you. There are four kinds. You get them for the repositories you have subscribed to, and only once you have [connected your GitHub account](connect.md).

| Notification | You get it when |
|---|---|
| [Reviews complete](#reviews-complete) | Your pull request has every approval it needs |
| [Changes requested](#changes-requested) | A reviewer requests changes on your pull request |
| [Checks failed](#checks-failed) | A check fails on your pull request's latest commit |
| [A workflow failed after merge](#a-workflow-failed-after-merge) | A GitHub Actions workflow fails on your pull request's commit after it merges |

Every message names the pull request, linked to GitHub, with its repository and title.

## The first message: an offer

You do not have to set anything up before your first notification. The first time PullCue sees one of your pull requests in a repository, it asks whether you want to hear about that repository.

<!-- SCREENSHOT images/offer.png
Shows: the offer in the direct message: the title "Subscribe to repository <org>/<repo>?", the text "You recently created a PR in <org>/<repo>. Would you like to receive notifications when your PRs in this repository need attention?", and the two buttons, Subscribe and Ignore repository.
-->

- **Subscribe** subscribes you to that repository, with the notifications that are on in [your defaults](subscriptions.md#your-defaults). That is all four unless you have changed them. You can change them afterwards. See [Choose what you hear about](subscriptions.md).
- **Ignore repository** means PullCue never asks about it again. You can still subscribe later from the App Home tab.
- **The offer is sent once.** If you leave it unanswered, its buttons keep working.
- **What prompted the offer is not sent.** You hear about what happens after you subscribe. A pull request that was already approved does not send "reviews complete" when you subscribe. Its next change does.
- **Drafts do not prompt an offer.** It comes when the draft is marked ready for review.

## Reviews complete

<!-- SCREENSHOT images/dm-approved.png
Shows: the direct message titled "PR <number> is fully approved!", with the repository, the pull request's title in bold, and "Approved by @<login>, @<login>" below.
-->

- **It follows your repository's own rules.** If the branch requires reviews, including reviews from code owners, the message comes when GitHub counts the pull request as approved.
- **If the branch requires no reviews,** the message comes with the first approval.
- **It says who approved,** each linked to their GitHub profile.
- **You hear again after a new approval.** If a push dismisses the approvals and the pull request is approved again, you get another message.
- **Drafts wait.** A draft with every approval sends the message when it is marked ready for review.
- **It is about reviews only.** It does not wait for checks to pass.

## Changes requested

<!-- SCREENSHOT images/dm-changes-requested.png
Shows: the direct message titled "Changes requested on PR <number>", with the repository, the pull request's title in bold, a sentence from the reviewer as a quotation, and "Requested by @<login> · View review" below.
-->

- **It comes when a reviewer chooses "Request changes"** as they submit their review on GitHub. Comments, and reviews that only comment, send nothing.
- **It says who asked,** linked to their GitHub profile, with a link to the review.
- **It quotes what they wrote** in the review itself, as plain text. A long one is cut. Comments on lines of the code are not in the message, so if that is all the reviewer left, follow the link to read them.
- **One message for each reviewer.** If a second reviewer requests changes, you get a message about theirs too. If the same reviewer requests changes again before you have pushed anything, you do not.
- **You hear again after your fixes.** Once you have pushed, or the reviewers have approved, the next request for changes sends a new message, even from a reviewer you have heard about.
- **Drafts are included.**

## Checks failed

<!-- SCREENSHOT images/dm-checks-failed.png
Shows: the direct message titled "Required checks failed on PR <number>", with the repository, the title, "The following checks failed:" and two checks listed, one "failed" and one "timed out".
-->

- **One message per commit.** If more checks fail on the same commit, PullCue adds them to the message it already sent. A new push starts a new message.
- **Each failed check links to its page on GitHub.**
- **Required checks only, unless you say otherwise.** By default you hear about the checks your branch requires. You can ask for all of them.
- **Cancelled and skipped checks are not failures.** A re-run that passes sends nothing, and a check that the message lists stays listed.
- **Drafts are included.**
- **You can ignore a check you know is flaky.** See [Ignoring checks and workflows](subscriptions.md#ignoring-checks-and-workflows).

## A workflow failed after merge

<!-- SCREENSHOT images/dm-workflow-failed.png
Shows: the direct message titled "A workflow failed after PR <number> merged", with the repository, the title and the line "The <name> workflow failed on <branch> at <short commit>."
-->

- **It covers the 24 hours after your pull request merges.** PullCue watches the workflows that run on your merge commit, such as a deploy.
- **One message per failed run.** Re-running a failed run does not send another.
- **GitHub Actions only.**

## What you will not get

- **Anything about other people's pull requests.** Direct messages are for the author. To see pull requests that are waiting for your team, use [a channel](channels.md).
- **Anything from a repository you have not subscribed to.**
- **The same message twice,** except on the rare occasion that PullCue cannot tell whether Slack took a message, and sends it again.

## If messages were held up

PullCue can be stopped for a while, or Slack can have trouble. Notifications from the last 30 minutes arrive when that is over.

Anything older, up to 3 days back, comes in one direct message. It can come up to 10 minutes after the trouble is over.

- **If you missed one thing,** you get the usual message, with "Late notification due to an outage" under it.
- **If you missed several,** you get a list with a line for each pull request that says what happened, such as "PR 15 Add export: changes requested by @sam, checks failed". Each links to where you can read more.

You can get a second message if more comes in after the first. If Slack has trouble for more than a day, the messages from before the last 24 hours are lost.

A message that no longer applies is dropped: you are not told that a pull request's reviews are complete after it has merged, or about a notification that you have switched off in the meantime.

## Next

[Choose what you hear about](subscriptions.md).
