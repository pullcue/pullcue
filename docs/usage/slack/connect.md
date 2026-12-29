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

## Disconnect

- Run `/pullcue disconnect`, or press **Disconnect** on the App Home tab or in the window that `/pullcue` opens. The command's answer names the accounts it removed. The tab and the window show **Connect GitHub** again.
- Your repositories and their settings are kept. Nothing is sent while you are disconnected, and connecting again brings them back.

## Next

[Get notified about your pull requests](personal-notifications.md).
