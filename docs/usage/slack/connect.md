# Connect your GitHub account

PullCue needs to know which Slack user you are on GitHub. You tell it once, by signing in to GitHub from Slack. Nobody can link your GitHub account unless you sign in and confirm, and PullCue never guesses from your name or email address.

Until you connect, PullCue sends you no direct messages, and you cannot add or change a channel's notifications.

## Connect

1. **In Slack, run `/pullcue connect`.** Any channel or conversation will do. PullCue answers with a link, **Connect GitHub**, that only you can see.

   You can also open PullCue's App Home tab and press **Connect GitHub** there.

   <!-- SCREENSHOT images/connect-reply.png
   Shows: the answer to /pullcue connect in a channel: "To link your GitHub account to PullCue, open this link and authorise on GitHub: Connect GitHub", with "It works once and expires in 10 minutes.", the line that begins "If GitHub says the page is not found", and Slack's "Only visible to you" above it.
   -->

2. **Open the link.** PullCue shows you what GitHub is about to ask, and what it means. Choose **Continue to GitHub**. The link works once and expires after 10 minutes. If it has expired, run the command again.

   <!-- SCREENSHOT images/connect-start.png
   Shows: PullCue's page "Connect your GitHub account to PullCue", with GitHub's three lines and what each means, the yellow warning and the **Continue to GitHub** button.
   -->

3. **Approve on GitHub.** GitHub asks whether PullCue may know who you are. Check that you are signed in as the account you use for work, then choose **Authorize**. If GitHub shows a "page not found" page instead, see [If GitHub says the page is not found](#if-github-says-the-page-is-not-found).

   <!-- SCREENSHOT images/connect-github-authorize.png
   Shows: GitHub's "Authorize PullCue" page, with the signed-in account's name visible at the top and the green Authorize button.
   Purpose: the place to notice you are signed in as the wrong account. Mark the account name.
   -->

4. **Confirm.** PullCue shows a page that names both sides, such as "Link your Slack account (@jane) to the GitHub account github.com/octocat?". If you asked for the link yourself, with the command or the button, and both accounts are yours, choose **Link accounts**.

   The page shows your Slack user name, which can differ from the name Slack shows beside your messages. If Slack gives PullCue no user name for you, the page shows your Slack user ID instead, such as U012ABCDEF.

   <!-- SCREENSHOT images/connect-confirm.png
   Shows: PullCue's confirmation page: the title "Link your Slack account (@<user name>) to the GitHub account github.com/<login>?", the line "This links your Slack account (@<user name>) to GitHub account github.com/<login> so PullCue can send you notifications about pull requests and review requests.", the yellow warning "Close this page unless you ran /pullcue connect or pressed the Connect GitHub button.", and the **Link accounts** button below it.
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

Do not use it. The link ties the GitHub account of whoever opens it to the Slack account of whoever asked for it. That person would get the notifications about your pull requests, and could have pull requests from any repository that PullCue watches and you can read posted in Slack channels.

If you have opened the link, close the page without choosing **Link accounts**. Nothing is linked until you do. A user name that looks like yours is not proof that the account is yours. Go on only if you asked for the link yourself, with the command or the button.

If you have already confirmed, run `/pullcue connect` yourself and approve on GitHub again. The link then moves to your own Slack account.

Channel notifications the other person added stay, and keep posting. `/pullcue list` shows the notifications of one channel, and the other person may have used a private channel that you cannot see. Ask whoever runs PullCue to look in its log. A `linking callback` line with the outcome `linked` has your GitHub login and the other person's Slack user ID. Each `rule saved` line is about a channel notification, which the log calls a rule. It has the notification's number, the channel's ID and the Slack user ID of whoever saved it.

To delete a channel notification, run `/pullcue list` in its channel. You have to be in the channel, and your GitHub account has to be able to read the repositories it names. If you are not in the channel, ask someone who is to add you, or to remove PullCue from it, which stops the posts.

## More than one GitHub account

- **You can link several.** Run `/pullcue connect` again and approve as the other account. PullCue first tells you which accounts are already linked. Each account has its own repositories and settings on [the App Home tab](subscriptions.md#the-app-home-tab), and you hear about the pull requests of both.
- **A GitHub account belongs to one Slack user.** If you link an account that another Slack user had linked, it becomes yours, and they are told that it moved. Its repositories and their settings come with it.

## If you linked the wrong account

The message that confirms the link names the GitHub account. If that account is not in any organisation PullCue watches, the message also warns you that PullCue will not see its pull requests. PullCue removes such a link by itself, usually within a day.

To fix it, sign in to GitHub as the right account and run `/pullcue connect` again. To remove the wrong one, disconnect first.

## Disconnect

- Run `/pullcue disconnect`, or press **Disconnect** on the App Home tab or in the window that `/pullcue` opens. The command's answer names the accounts it removed. The tab and the window show **Connect GitHub** again.
- Your repositories and their settings are kept. Nothing is sent while you are disconnected, and connecting again brings them back.
- PullCue also removes your link by itself, within a day, if you leave the GitHub organisation. If PullCue watches several, it does so when you leave the last one you were in. Your repositories and their settings are then deleted too.

## Next

[Get notified about your pull requests](personal-notifications.md).
