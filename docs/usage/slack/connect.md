# Connect your GitHub account

PullCue needs to know which Slack user you are on GitHub. You tell it once, by signing in to GitHub from Slack. Nobody else can link your account, and PullCue never guesses from your name or email address.

Until you connect, PullCue sends you no direct messages, and you cannot add or change a channel's rules.

## Connect

1. **In Slack, run `/pullcue connect`.** Any channel or conversation will do. PullCue answers with a link, **Connect GitHub**, that only you can see.

   You can also open PullCue's App Home tab and press **Connect GitHub** there.

   <!-- SCREENSHOT images/connect-reply.png
   Shows: the answer to /pullcue connect in a channel: "To link your GitHub account to PullCue, open this link and authorise on GitHub: Connect GitHub", with "It works once and expires in 10 minutes.", the line that begins "If GitHub says the page is not found", and Slack's "Only visible to you" above it.
   -->

2. **Open the link.** It works once and expires after 10 minutes. If it has expired, run the command again.

3. **Approve on GitHub.** GitHub asks whether PullCue may know who you are. Check that you are signed in as the account you use for work, then choose **Authorize**. If GitHub shows a "page not found" page instead, see [If GitHub says the page is not found](#if-github-says-the-page-is-not-found).

   <!-- SCREENSHOT images/connect-github-authorize.png
   Shows: GitHub's "Authorize PullCue" page, with the signed-in account's name visible at the top and the green Authorize button.
   Purpose: the place to notice you are signed in as the wrong account. Mark the account name.
   -->

4. **Confirm.** PullCue shows a page that names both sides, such as "Link GitHub @octocat to Slack user Jane Doe?". If both are you, confirm.

   <!-- SCREENSHOT images/connect-confirm.png
   Shows: PullCue's confirmation page: the title "Link GitHub @<login> to Slack user <name>?", the line "PullCue will send <name> notifications about pull requests by @<login>.", the confirm button, and the note "If you did not run /pullcue connect yourself, or this is not you, close this page."
   -->

5. **Done.** The page says your account is linked, and PullCue sends you a message in Slack: "Your GitHub account @octocat is now linked to PullCue."

   <!-- SCREENSHOT images/connect-linked-dm.png
   Shows: the direct message from PullCue, "Your GitHub account @<login> is now linked to PullCue."
   -->

## If GitHub says the page is not found

GitHub shows that page, a 404, when the account you are signed in to is not allowed to connect. There are two causes.

- **You are signed in to the wrong GitHub account.** It is easy to be signed in to a personal account in your browser. Sign in to GitHub as the account you use for work, then run `/pullcue connect` again.
- **Your account is not a member of the GitHub organisation.** Ask an owner of the organisation to add you as a member. Access to one of its repositories, as an outside collaborator, is not enough.

If PullCue watches the repositories of a personal account and not an organisation, only that account can connect.

## If you were sent a link by someone else

Do not use it. The link ties whoever opens it to the Slack account of whoever asked for it. The confirmation page names the Slack user for this reason: if it is not you, close the page.

## More than one GitHub account

- **You can link several.** Run `/pullcue connect` again and approve as the other account. PullCue first tells you which accounts are already linked. Each account has its own repositories and settings on [the App Home tab](subscriptions.md#the-app-home-tab), and you hear about the pull requests of both.
- **A GitHub account belongs to one Slack user.** If you link an account that another Slack user had linked, it becomes yours, and they are told that it moved. Its repositories and their settings come with it.

## If you linked the wrong account

The message that confirms the link names the GitHub account. If that account is not in any organisation PullCue watches, the message also warns you that PullCue will not see its pull requests.

To fix it, sign in to GitHub as the right account and run `/pullcue connect` again. To remove the wrong one, disconnect first.

## Disconnect

- Run `/pullcue disconnect`, or press **Disconnect** on the App Home tab. The command's answer names the accounts it removed. The tab shows **Connect GitHub** again.
- Your repositories and their settings are kept. Nothing is sent while you are disconnected, and connecting again brings them back.
- PullCue also removes your link by itself if you leave the GitHub organisation. Your repositories and their settings are then deleted too.

## Next

[Get notified about your pull requests](personal-notifications.md).
