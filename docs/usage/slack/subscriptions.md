# Choose your notifications

You get notifications about your pull requests one repository at a time. You say once which messages you want, as your [defaults](#your-defaults), and can choose differently for any one repository. You do both on PullCue's App Home tab: in Slack's sidebar, under **Apps**, choose **PullCue**, then **Home**.

## The App Home tab

![PullCue's Home tab. At the top are "Your Slack account is linked to GitHub @sam-acme." and a Disconnect button. Under "Subscribed repositories" are the Edit my defaults button and a box for each of two repositories, acme-enterprises/app and acme-enterprises/website. Each box lists what is switched on under "Notify PRs when", and has Edit and Unsubscribe buttons. The first also has the line "Set for this repository: Failed workflow (off)" and a Use my defaults button. The Subscribe to a repository button is at the bottom](images/home@2x.png)

The tab lists the repositories you are subscribed to, and what is switched on for each.

- **Use my defaults** is on a repository only if something is set for that repository.
- **Unsubscribe** stops the messages for that repository. PullCue does not offer it to you again.
- **Subscribe to a repository** adds one that PullCue has not offered you.

## Subscribe to a repository

There are two ways.

- **Answer the offer.** The first time PullCue sees one of your pull requests in a repository, it [offers you a subscription](personal-notifications.md#activity-in-a-new-repository). **Subscribe** turns on the messages that are ticked in [your defaults](#your-defaults), which is all four to start with.
- **From the App Home tab.** Press **Subscribe to a repository**, type the repository as `owner/name`, such as `acme/api`, choose your settings and press **Subscribe**.

You can subscribe to a repository if your GitHub account can read it and PullCue watches it. Otherwise the form says "PullCue can't find acme/api, or your GitHub account can't read it". Ask whoever looks after PullCue whether it is installed on that repository.

## Your defaults

![The "Edit my defaults" form. It says "These apply to every repository @sam-acme is subscribed to. A box you have set for one repository stays as you set it." Under "Notify me when" are four boxes. Reviews complete, Changes requested and Checks fail are ticked, and A workflow fails after merge is not](images/defaults-form@2x.png)

Press **Edit my defaults** on the App Home tab, above your repositories, to choose which of the four messages you want. All four are ticked to start with.

- **They apply to every repository you are subscribed to**, and to any you subscribe to later. Clear a box, and that kind of message stops for all of them at once.
- **A repository where you have chosen differently stays as you set it.**

### Choose differently for one repository

![The top of the "Edit subscription" form for acme-enterprises/app. Under "Notify me when", three boxes are ticked. The fourth, A workflow fails after merge, is not, and "Set for this repository" is below it. The line under the boxes says "A box follows your defaults until you change it here. One you change is set for this repository."](images/subscription-form-set@2x.png)

1. Press **Edit** on the repository.
2. Tick or clear the box and press **Save**.

That box is now set for this repository, and the form marks it so. Changing your defaults does not change it. The boxes you left alone still follow your defaults.

To go back, press **Use my defaults** on the repository. All four follow your defaults again. Your labels and ignored checks stay as they are.

## The settings

![The "Edit subscription" form for acme-enterprises/app. It has the four boxes under "Notify me when", then Must have labels, Skip if labelled, Checks with the choices Required only and All checks, and Ignore checks, each with a line that says what it does](images/subscription-form@2x.png)

| Setting | What it does | To start with |
|---|---|---|
| **Notify me when** | Which of the [four notifications](personal-notifications.md) you get | As your defaults |
| **Must have labels** | You get notifications about a pull request only if it has all of these labels | Empty |
| **Skip if labelled** | You get nothing about a pull request that has any of these labels | Empty |
| **Checks** | **Required only**: the checks your branch requires. **All checks**: every check | Required only |
| **Ignore checks** | Checks whose failure you do not want notifications about | Empty |
| **Ignore workflows** | Workflows whose failure after merge you do not want notifications about | Empty |

Labels are separated by commas, and apply to all four notifications. Capital letters do not matter.

### Ignoring checks and workflows

Use these for a check that fails for reasons that are not yours, such as a flaky test job.

- **One name per line.**
- **A check's name** is what GitHub shows on the pull request, such as `test / integration` or `ci/circleci: build`.
- **A workflow's name** is what the Actions tab shows, such as `Deploy staging`.
- **`*` stands for anything.** `test (*)` ignores every job of a `test` matrix. Without a `*`, the whole name must match. Capital letters do not matter.

## Next

[Post pull requests in a channel](channels.md).
