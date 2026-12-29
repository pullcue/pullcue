# Connect your GitHub account

PullCue needs to know which Slack user you are on GitHub. You tell it once, by signing in to GitHub from Slack.

Until you connect, PullCue sends you no direct messages, and you cannot add or change a channel's notifications.

## Connect

1. **In Slack, run `/pullcue connect`.** Any channel or conversation will do. PullCue answers with a link, **Connect GitHub**, that only you can see.

   You can also open PullCue's App Home tab and press **Connect GitHub** there.

   ![PullCue's answer in Slack, marked "Only visible to you". It says "To link your GitHub account to PullCue, open this link and authorise on GitHub: Connect GitHub", then "It works once and expires in 10 minutes." and "If GitHub says the page is not found, you may be signed in to the wrong GitHub account, or not be a member of the organisation."](images/connect-reply@2x.png)

2. **Open the link.** PullCue shows you what GitHub is about to ask, and what it means. Choose **Continue to GitHub**. The link works once and expires after 10 minutes. If it has expired, run the command again.

   ![PullCue's page "Connect your GitHub account to PullCue". It lists the three things that GitHub's page says authorising allows, "Verify your GitHub identity", "Know which resources you can access" and "Act on your behalf", with what each means for PullCue. Below are a warning to close the page unless you ran /pullcue connect or pressed the Connect GitHub button, and the Continue to GitHub button](images/connect-start@2x.png)

3. **Approve on GitHub.** GitHub asks whether PullCue may know who you are. Check that you are signed in as the account you use for work, then choose **Authorize**. If GitHub shows a "page not found" page instead, see [If GitHub says the page is not found](#if-github-says-the-page-is-not-found).

   ![GitHub's page "PullCue acme-enterprises by acme-enterprises wants access to your GitHub account". The first line under "Authorizing allows this app to" is "Verify your GitHub identity (sam-acme)", which names the account you are signed in to. The Authorize and Cancel buttons are at the bottom](images/connect-github-authorize@2x.png)

4. **Confirm.** PullCue shows a page that names both sides, such as "Link your Slack account (@jane) to the GitHub account github.com/octocat?". Check that both accounts are yours, then choose **Link accounts**.

   The page shows your Slack user name, which can differ from the name Slack shows beside your messages.

   ![PullCue's page "Link your Slack account (@sam) to the GitHub account github.com/sam-acme?", with the same warning and the Link accounts button](images/connect-confirm@2x.png)

5. **Done.** The page says your account is linked, and PullCue sends you a message in Slack: "Your GitHub account @octocat is now linked to PullCue."

## If GitHub says the page is not found

GitHub shows that page, a 404, when the account you are signed in to is not allowed to connect. There are two causes.

- **You are signed in to the wrong GitHub account.** Sign in to GitHub as the account you use for work, then run `/pullcue connect` again.
- **Your account is not a member of the GitHub organisation.** Ask an owner of the organisation to add you as a member. Access to one of its repositories, as an outside collaborator, is not enough.

## Disconnect

- Run `/pullcue disconnect`, or press **Disconnect** on the App Home tab or in the window that `/pullcue` opens.
- Your repositories and their settings are kept. Nothing is sent while you are disconnected, and connecting again brings them back.

## Next

[Get notified about your pull requests](personal-notifications.md).
