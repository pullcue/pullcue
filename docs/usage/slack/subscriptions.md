# Choose what you hear about

You hear about your pull requests one repository at a time. You say once which messages you want, as your [defaults](#your-defaults), and can choose differently for any one repository. You do both on PullCue's App Home tab: in Slack's sidebar, under **Apps**, choose **PullCue**, then **Home**.

A change takes effect at once.

## The App Home tab

<!-- SCREENSHOT images/home.png
Shows: the App Home tab of a linked user with two or three repositories. At the top, "Your Slack account is linked to GitHub @<login>." and the Disconnect button. Then the heading "Subscribed repositories", the line "You will receive notifications from these repositories." with the "Edit my defaults" button beside it, one box per repository with its "Notify PRs when" lines and its Edit and Unsubscribe buttons, and the "Subscribe to a repository" button.
Purpose: the main picture of this page. Include one repository with a box set for it and a label, so that the line "Set for this repository", the extra lines and the "Use my defaults" button show.
-->

- **Your account.** The tab names the GitHub accounts you have linked. If you have not linked one, it shows **Connect GitHub** instead.
- **Edit my defaults** opens [your defaults](#your-defaults): the messages you want from every repository.
- **Subscribed repositories.** Each repository is in a box of its own. Under "Notify PRs when" it lists what is switched on: "Reviews complete", "Changes requested", "Failed checks" and "Failed workflow". "Set for this repository" names any of them you have [set for that repository](#choose-differently-for-one-repository). It then lists any other setting you have changed, such as labels or ignored checks.
- **Edit** opens the repository's settings.
- **Use my defaults** makes the repository follow your defaults again. It is there only if something is set for that repository.
- **Unsubscribe** stops the messages for that repository, after asking you to confirm. PullCue will not offer it to you again.
- **Subscribe to a repository** adds one that PullCue has not offered you.

**If you have connected more than one GitHub account,** each has a list of its own, headed "Subscribed repositories of @octocat", and its own **Edit my defaults** and **Subscribe to a repository** buttons. A list covers the pull requests that account wrote. Subscribing with one account, or changing its defaults, changes nothing for another.

Slack limits how much the tab can hold. If your accounts have more than about 90 repositories between them, a line says how many are not shown. You still hear about those. To see or change the settings of one, press **Subscribe to a repository** and type its name. To unsubscribe from one, first unsubscribe from others to make room in the list, or untick all its boxes.

<!-- SCREENSHOT images/home-empty.png
Shows: the App Home tab of a linked user with no repositories: the heading "Subscribed repositories" and the text that begins "PullCue sends you no direct messages until you subscribe to a repository."
-->

## Subscribe to a repository

There are two ways.

- **Answer the offer.** The first time PullCue sees one of your pull requests in a repository, it [offers you a subscription](personal-notifications.md#the-first-message-an-offer). **Subscribe** turns on the messages that are ticked in [your defaults](#your-defaults), which is all four to start with.
- **From the App Home tab.** Press **Subscribe to a repository**, type the repository as `owner/name`, such as `acme/api`, choose your settings and press **Subscribe**. It says "Saving subscription…" while PullCue checks the repository with GitHub, and then "Subscribed to acme/api".

You can subscribe to a repository if your GitHub account can read it and PullCue watches it. Otherwise the form says "PullCue can't find acme/api, or your GitHub account can't read it". Ask whoever looks after PullCue whether it is installed on that repository.

You can subscribe to at most 50 repositories with each GitHub account.

## Your defaults

<!-- SCREENSHOT images/defaults-form.png
Shows: the "Edit my defaults" form: the line that begins "These apply to every repository", and the four boxes under "Notify me when", with one of them cleared.
-->

Press **Edit my defaults** on the App Home tab, above your repositories, to choose which of the four messages you want. All four are ticked to start with.

- **They apply to every repository you are subscribed to**, and to any you subscribe to later. Clear a box, and that kind of message stops for all of them at once.
- **A repository where you have chosen differently stays as you set it.**
- **A box marked "New"** is a kind of message that a newer version of PullCue added. It is off until you tick it.

### Choose differently for one repository

<!-- SCREENSHOT images/subscription-form-set.png
Shows: the top of the "Edit subscription" form, with one box under "Notify me when" cleared and marked "Set for this repository", the others not marked, and the hint below the boxes.
-->

1. Press **Edit** on the repository.
2. Tick or clear the box and press **Save**. When the form says that your settings are saved, close it.

That box is now set for this repository, and the form marks it so. Changing your defaults does not change it. The boxes you left alone still follow your defaults.

To go back, press **Use my defaults** on the repository. All four follow your defaults again. Your labels and ignored checks stay as they are.

## The settings

<!-- SCREENSHOT images/subscription-form.png
Shows: the "Edit subscription" form with all four boxes under "Notify me when" ticked, so that every field shows: Must have labels, Skip if labelled, Checks (Required only / All checks), Ignore checks and Ignore workflows, each with its hint text.
-->

| Setting | What it does | To start with |
|---|---|---|
| **Notify me when: Reviews complete** | Sends [Reviews complete](personal-notifications.md#reviews-complete) | As your defaults |
| **Notify me when: Changes requested** | Sends [Changes requested](personal-notifications.md#changes-requested) | As your defaults |
| **Notify me when: Checks fail** | Sends [Checks failed](personal-notifications.md#checks-failed) | As your defaults |
| **Notify me when: A workflow fails after merge** | Sends [A workflow failed after merge](personal-notifications.md#a-workflow-failed-after-merge) | As your defaults |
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

Press **Unsubscribe** beside the repository and confirm. To stop only one kind of message, press **Edit** and untick it, or untick it in [your defaults](#your-defaults) to stop it for every repository where you have not set it.

## A repository that is "Not available"

A repository that was deleted, or that PullCue no longer watches, stays in your list marked **Not available**. Nothing is sent about it. If it comes back, your settings work again. Otherwise, unsubscribe from it.

## Next

[Post pull requests in a channel](channels.md).
