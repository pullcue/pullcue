# Create the GitHub App

PullCue reads pull requests through a GitHub App that belongs to your organization. This page creates that app from PullCue's setup page. It takes a few minutes, and nothing is typed into GitHub.

**Who does this:** an owner of the GitHub organization. For a personal account, the account's owner.

**It ends with:** a block of five lines to [add to PullCue](secrets.md).

If the app is to be owned by a GitHub enterprise and installed on several organizations, GitHub does not allow this short path. Use [Registering the GitHub App by hand](github-app-manual.md).

## Before you start

- PullCue is deployed and in setup mode.
- You have the address of its setup page, such as `https://pullcue.example.com/setup`, and the setup token. Whoever deployed PullCue has both.

## 1. Open the setup page

Open the setup page and enter the setup token. The page shows two cards, GitHub App and Slack App, and says which are done.

## 2. Create the app

Click **Set up the GitHub App**. The page says what happens next, and has one button: **Create the GitHub App**. Click it.

GitHub opens and asks you to confirm the app's name. The suggested name is PullCue followed by your organization's name, because a GitHub App's name must be unique across all of GitHub. Change it if you like, then confirm.

GitHub creates the app and sends you back to PullCue, to save its secrets.

## 3. Save the block

PullCue now shows the app's credentials as a block of five lines:

```
PULLCUE_GITHUB_APP_ID=<the app's ID>
PULLCUE_GITHUB_CLIENT_ID=<the client ID>
PULLCUE_GITHUB_CLIENT_SECRET=<the client secret>
PULLCUE_GITHUB_PRIVATE_KEY=<the private key, on one line>
PULLCUE_GITHUB_WEBHOOK_SECRET=<the webhook secret>
```

**Save it now. You will not see it again.** GitHub hands out the private key only this one time. Click **Download** to save it as `pullcue-github-secrets.env`, or click **Copy** and paste it into your password manager. PullCue shows the block until you click **I have saved it**, for an hour at most, and keeps no copy. If PullCue restarts before then, the block is lost, and the app has to be deleted and created again.

Then tick **I have downloaded the block or copied it somewhere safe**, and click **I have saved it**. The block is not shown again.

## 4. Install the app

PullCue now leads you to install the app. The app sees no repositories until it is installed.

**Optional: give the app its icon.** A new app has a plain default icon, and GitHub does not let PullCue set one. Click **Download icon.png**, then click **Open the app's settings on GitHub**. Under "Display information", click **Upload a logo**, choose icon.png, then click **Set new avatar**. GitHub's install page then shows the icon. You can do this later, or skip it. Nothing depends on it.

Click **Install the app on GitHub**. GitHub asks which repositories PullCue may see: all of them, or the ones you select. Choose, then click **Install**. You can change the selection later in GitHub, and PullCue follows the change without a restart.

GitHub sends you back to PullCue, which says where the app is installed, for example "Installed on https://github.com/example-org with 12 repositories available.", and lists the repositories it can see. **Change the selection on GitHub** opens the installation's settings on GitHub, if you want to change it now or later.

Click **Finish**. The setup home's GitHub App card now says "Created and installed", and what is left: add the GitHub App's secrets to PullCue, then restart it.

## 5. Hand over the block

[Add the secrets to PullCue](secrets.md), or pass them to the person who will. Use a secure channel, such as a shared vault in a password manager. Do not send them by email or chat.

Delete your copy once PullCue has the secrets.

## What the app can see

The app asks for read access only, and never for your code.

| Permission | Why |
|---|---|
| Metadata | Required by GitHub for every app. Also used to check that a person can read a repository before they send its pull requests to a channel |
| Pull requests | A pull request's state, reviewers, reviews and labels |
| Issues | Comments on a pull request's conversation |
| Checks | Check runs on a pull request |
| Commit statuses | Statuses on a pull request |
| Actions | Workflow runs after a pull request merges |
| Members (organization) | Whether a person belongs to your organization, and your teams, for rules that name a team |

The app is private to your organization. Nobody outside it can install the app.

## If something goes wrong

The setup page's GitHub screens have a link, **Help, something went wrong**, which gives these answers with your install's own addresses.

- **You got some values wrong on the app.** You do not need to delete it. Open its settings in GitHub and correct them, from the field table in [Registering the GitHub App by hand](github-app-manual.md#2-register-the-app-on-github). A secret you lost or mistyped can be replaced there too: generate a new client secret or private key under **Credentials**, or type a new webhook secret, and put the new value in the secrets you saved, and in PullCue if it has them.
- **You closed the page, or PullCue restarted, before you saved the block.** The quickest fix is to delete the app, as below, and start again from step 2. Or keep the app, generate a new client secret, private key and webhook secret in its settings, and write the block yourself, as in [Registering the GitHub App by hand](github-app-manual.md#5-make-the-block). The App ID and Client ID are near the top of the first settings page.
- **You want to delete the app and start over.** In GitHub, open your organization's settings, then Developer settings, then GitHub Apps, then the app. Choose **Advanced**, click **Delete GitHub App**, type the app's name and confirm. This also uninstalls it everywhere. Start again from step 2, and if you had added the old secrets to PullCue, replace them with the new ones, then restart it.
- **GitHub says the name is taken.** Choose another name on GitHub's confirmation page. The name is only a label.
- **GitHub did not send you back to PullCue.** Your browser must be able to open PullCue's address, which comes from `PULLCUE_BASE_URL`. Check it with whoever deployed it.
- **You are not an owner.** GitHub will not offer to create the app for the organization. Ask an owner to do this page.

More in [Troubleshooting](troubleshooting.md).

## Notes

- **A personal account** works the same way. There are no teams and no members there, so channel rules use repositories and labels.
- **GitHub Enterprise Server** needs `PULLCUE_GITHUB_HOST` set to your server's hostname before PullCue starts. See [Configuration](configuration.md).
- **The private key passes through PullCue once,** on its way from GitHub to your screen. If your policy needs a key that no service has seen, generate a new one in the app's settings after setup and delete the first, or [register the app by hand](github-app-manual.md).

## Next

[Add the secrets to PullCue](secrets.md).
