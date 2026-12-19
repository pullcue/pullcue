# Choose what you hear about

You hear about your pull requests one repository at a time. Each repository you subscribe to has its own settings. You manage them on PullCue's App Home tab: in Slack's sidebar, under **Apps**, choose **PullCue**, then **Home**.

A change takes effect at once.

## The App Home tab

<!-- SCREENSHOT images/home.png
Shows: the App Home tab of a linked user with two or three repositories. At the top, "Your Slack account is linked to GitHub @<login>." and the Disconnect button. Then the heading "Subscribed repositories", the line "You will receive notifications from these repositories.", one box per repository with its "Notify PRs when" lines and its Edit and Unsubscribe buttons, and the "Subscribe to a repository" button.
Purpose: the main picture of this page. Include one repository with non-default settings, so that the extra lines show.
-->

- **Your account.** The tab names the GitHub accounts you have linked. If you have not linked one, it shows **Connect GitHub** instead.
- **Subscribed repositories.** Each repository is in a box of its own. Under "Notify PRs when" it lists what is switched on: "Reviews complete", "Changes requested", "Failed checks" and "Failed workflow". It then lists any setting you have changed, such as labels or ignored checks.
- **Edit** opens the repository's settings.
- **Unsubscribe** stops the messages for that repository, after asking you to confirm. PullCue will not offer it to you again.
- **Subscribe to a repository** adds one that PullCue has not offered you.

**If you have connected more than one GitHub account,** each has a list of its own, headed "Subscribed repositories of @octocat", and its own **Subscribe to a repository** button. A list covers the pull requests that account wrote. Subscribing with one account changes nothing for another.

<!-- SCREENSHOT images/home-empty.png
Shows: the App Home tab of a linked user with no repositories: the heading "Subscribed repositories" and the text that begins "PullCue sends you no direct messages until you subscribe to a repository."
-->

## Subscribe to a repository

There are two ways.

- **Answer the offer.** The first time PullCue sees one of your pull requests in a repository, it [offers you a subscription](personal-notifications.md#the-first-message-an-offer). **Subscribe** turns on all four notifications.
- **From the App Home tab.** Press **Subscribe to a repository**, type the repository as `owner/name`, such as `acme/api`, and choose your settings.

You can subscribe to a repository if your GitHub account can read it and PullCue watches it. Otherwise the form says "PullCue can't find acme/api, or your GitHub account can't read it". Ask whoever looks after PullCue whether it is installed on that repository.

You can subscribe to at most 50 repositories with each GitHub account.

## The settings

<!-- SCREENSHOT images/subscription-form.png
Shows: the "Edit subscription" form with all four boxes under "Notify me when" ticked, so that every field shows: Must have labels, Skip if labelled, Checks (Required only / All checks), Ignore checks and Ignore workflows, each with its hint text.
-->

| Setting | What it does | To start with |
|---|---|---|
| **Notify me when: Reviews complete** | Sends [Reviews complete](personal-notifications.md#reviews-complete) | On |
| **Notify me when: Changes requested** | Sends [Changes requested](personal-notifications.md#changes-requested) | On |
| **Notify me when: Checks fail** | Sends [Checks failed](personal-notifications.md#checks-failed) | On |
| **Notify me when: A workflow fails after merge** | Sends [A workflow failed after merge](personal-notifications.md#a-workflow-failed-after-merge) | On |
| **Must have labels** | You hear about a pull request only if it has all of these labels | Empty |
| **Skip if labelled** | You hear nothing about a pull request that has any of these labels | Empty |
| **Checks** | **Required only**: the checks your branch requires. **All checks**: every check | Required only |
| **Ignore checks** | Checks whose failure you do not want to hear about | Empty |
| **Ignore workflows** | Workflows whose failure after merge you do not want to hear about | Empty |

- **Some fields come and go.** **Checks** and **Ignore checks** are shown only while **Checks fail** is ticked, and **Ignore workflows** only while **A workflow fails after merge** is. Unticking a box does not lose what you had entered.
- **Labels** are separated by commas, and apply to all four notifications. Capital letters do not matter.

### Ignoring checks and workflows

Use these for a check that fails for reasons that are not yours, such as a flaky test job.

- **One name per line.**
- **A check's name** is what GitHub shows on the pull request, such as `test / integration` or `ci/circleci: build`.
- **A workflow's name** is what the Actions tab shows, such as `Deploy staging`.
- **`*` stands for anything.** `test (*)` ignores every job of a `test` matrix. Without a `*`, the whole name must match. Capital letters do not matter.
- **PullCue sees whole checks.** It cannot ignore one test inside a job. To ignore one flaky test, your team would need to run it as a check of its own.
- **An ignored check still blocks your pull request** if the branch requires it. PullCue just stays quiet about it.

## Unsubscribe

Press **Unsubscribe** beside the repository and confirm. To stop only one kind of message, press **Edit** and untick it.

## A repository that is "Not available"

A repository that was deleted, or that PullCue no longer watches, stays in your list marked **Not available**. Nothing is sent about it. If it comes back, your settings work again. Otherwise, unsubscribe from it.

## Next

[Post pull requests in a channel](channels.md).
