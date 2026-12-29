# Troubleshooting

## I got no message about my pull request

Check these in order.

1. **Have you connected?** Open PullCue's App Home tab. It names your GitHub account if you have. If it shows **Connect GitHub**, see [Connect your GitHub account](connect.md).
2. **Is it the right GitHub account?** The App Home tab names the account. If your pull requests are by another account, see [I linked the wrong GitHub account](#i-linked-the-wrong-github-account).
3. **Are you subscribed to the repository?** It must be listed on the App Home tab. If it is not, press **Subscribe to a repository**.
4. **Is that notification switched on?** Under the repository, "Notify PRs when" lists what is on. Press **Edit** to change it for that repository, or **Edit my defaults** to change it for every repository where you have not set it.
5. **Do your labels rule it out?** If the repository has "Must have labels" or "Skip if labelled", the pull request has to pass them.
6. **For a failed check:** by default you get notifications only about checks the branch requires. Choose **All checks** in the repository's settings to get the rest. Check also that you are not ignoring it.
7. **Did it happen before you subscribed?** You get notifications for what happens afterwards.
8. **Is the pull request a draft?** "Reviews complete" waits until it is marked ready for review.
9. **Are you the author?** Direct messages go to the pull request's author only.
10. **Was PullCue stopped, or did Slack have trouble, for more than 30 minutes?** You then get [one message](personal-notifications.md#after-an-outage) that lists what you missed.

If all of that is right, ask whoever looks after PullCue in your organisation. They can see whether it is running and whether it watches the repository.

## I never got an offer for a repository

- PullCue offers a repository once, the first time it sees one of your pull requests there that is open and not a draft.
- It does not offer a repository you have already subscribed to, ignored or unsubscribed from.
- You can always subscribe yourself, with **Subscribe to a repository** on the App Home tab.

## "PullCue can't find acme/api, or your GitHub account can't read it"

One of these is true, and PullCue does not say which:

- the name is misspelt. Write it as `owner/name`;
- PullCue is not installed on that repository. Ask whoever looks after PullCue;
- the GitHub account you connected cannot read it. You may have connected a personal account. See [I linked the wrong GitHub account](#i-linked-the-wrong-github-account).

## GitHub says "page not found" when I connect

You are signed in to the wrong GitHub account, or your account is not a member of the GitHub organisation. See [If GitHub says the page is not found](connect.md#if-github-says-the-page-is-not-found).

## I linked the wrong GitHub account

The message that confirms the link names the GitHub account. If that account is not in any organisation PullCue watches, the message also warns you that PullCue will not see its pull requests. PullCue removes such a link by itself, usually within a day.

To fix it, sign in to GitHub as the right account and run `/pullcue connect` again. To remove the wrong one, disconnect first.

## My link has expired, or "was already used"

A link from `/pullcue connect` works once and lasts 10 minutes. Run `/pullcue connect` again for a new one.

## "GitHub @octocat is now linked to another Slack user"

Someone linked that GitHub account from another Slack account. If that was not you, run `/pullcue connect` to take it back, and change your GitHub password.

## The channel is not getting posts

1. **Is PullCue in the channel?** Run `/pullcue list` there. If it is not, it says so. Run `/invite @PullCue`.
2. **Does a notification cover it?** In the list, check the repositories, the team and the labels. A notification with a team posts a pull request only once that team's review has been requested.
3. **Was the pull request already open when the notification was added?** It is posted at its next change, such as a label being added.
4. **Is it a draft?** Drafts are posted when they are marked ready for review.
5. **Does the notification have "Skip if labelled"?** It then posts about a minute after the pull request is opened or marked ready for review. One merged or closed before that is not posted.
6. **Was it already posted?** A pull request is posted once per channel. Search the channel for its number.
7. **Was PullCue stopped, or did Slack have trouble, when it should have been posted?** After an outage of more than 30 minutes, the channel gets [one message](channels.md#following-up) that lists what it missed, and not a post for each pull request. Look for a message that starts "PullCue missed a few updates due to an outage".

## I cannot save or delete a channel notification

- **"PullCue cannot find …"** under Repositories: the same three causes as above. You must be able to read every repository the notification names.
- **"PullCue cannot find the team …"**: use the team's slug, the last part of its address on GitHub, such as `payments`. For a secret team, you must also be in it.
- **The view still says "Saving notification…", "Saving subscription…" or "Deleting notification…" after a minute.** PullCue was probably restarted. Close it and run `/pullcue list` to see whether your change was made. For a subscription, look at the App Home tab.

## A team that your GitHub enterprise owns

The slug of such a team begins with `ent:`, such as `ent:payments`. Write it that way in a channel notification's **Team**.

GitHub does not say when such a team has approved. The channel is notified when the pull request has every approval it needs, and is not notified that another review is required.

## A command did nothing

If Slack does not know the command, PullCue has not been added to this Slack workspace. Ask whoever looks after PullCue.

If `/pullcue` gives no answer at all, or Slack says the app did not respond, PullCue may be stopped or restarting. Wait a minute and try again. Notifications that fall due meanwhile are sent when it is back.
