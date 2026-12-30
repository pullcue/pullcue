# Create the GitHub App

PullCue reads pull requests through a GitHub App. How you create it depends on how many organisations PullCue will watch:

- **One organisation.** Follow this page. The setup page creates the GitHub App with one button, and your organisation owns it. This is also the way for one organisation that is part of an enterprise, and for a personal account.
- **Several organisations in an enterprise.** Follow [Registering the GitHub App by hand](github-app-manual.md). The enterprise has to own the GitHub App, and GitHub has no single button for that. You create it with GitHub's own form, which the setup page fills in for you except for one field.

Several organisations that are not in one enterprise cannot share one PullCue.

The rest of this page is for one organisation. It takes a few minutes, and nothing is typed into GitHub.

**Who does this:** an owner of the GitHub organisation. For a personal account, the account's owner.

**It ends with:** a block of five lines to [add to PullCue](secrets.md).

## Before you start

- PullCue is deployed and in setup mode.
- You have the address of its setup page, such as `https://pullcue.example.com/setup`, and the setup token. Whoever deployed PullCue has both.

## 1. Open the setup page

Open the setup page and enter the setup token. The page shows two cards, GitHub App and Slack App, and says which are done. Below them, "Data store" says whether PullCue can use its [data store](datastore.md).

## 2. Create the GitHub App

Click **Set up the GitHub App**. Under **One organisation**, the page says what happens next. Click **Create the GitHub App**.

GitHub opens and asks you to confirm the GitHub App's name. The suggested name is PullCue followed by your organisation's name, because the name must be unique across all of GitHub. Change it if you like, then confirm.

GitHub creates it and sends you back to PullCue, to save its secrets.

## 3. Save the block

PullCue now shows the GitHub App's credentials as a block of five lines:

```
PULLCUE_GITHUB_APP_ID=<the App ID>
PULLCUE_GITHUB_CLIENT_ID=<the Client ID>
PULLCUE_GITHUB_CLIENT_SECRET=<the client secret>
PULLCUE_GITHUB_PRIVATE_KEY=<the private key, on one line>
PULLCUE_GITHUB_WEBHOOK_SECRET=<the webhook secret>
```

**Save it now. You will not see it again.** GitHub hands out the private key only this one time. Click **Download** to save it as `pullcue-github-secrets.env`, or click **Copy** and paste it into your password manager. PullCue shows the block until you click **I have saved it**, for an hour at most, and keeps no copy. If PullCue restarts before then, the block is lost, and the GitHub App has to be deleted and created again.

Then tick **I have downloaded the block or copied it somewhere safe**, and click **I have saved it**. The block is not shown again.

## 4. Install the GitHub App

PullCue now leads you to install the GitHub App. It sees no repositories until it is installed.

**Optional: give the GitHub App its icon.** A new GitHub App has a plain default icon, and GitHub does not let PullCue set one. Click **Download github-icon.png**, then click **Open the GitHub App's settings**. Under "Display information", click **Upload a logo**, choose github-icon.png, then click **Set new avatar**. Then set **Badge background color**, which appears after the upload, to `#1F1B2D`. GitHub saves it by itself. GitHub's install page then shows the icon. You can do this later, or skip it. Nothing depends on it.

Click **Install the GitHub App**. GitHub asks which repositories PullCue may see: all of them, or the ones you select. Choose, then click **Install**. You can change the selection later in GitHub, and PullCue follows the change without a restart.

GitHub sends you back to PullCue, which says where the GitHub App is installed, for example "Installed on https://github.com/example-org with 12 repositories available.", and lists the repositories it can see. **Change the selection on GitHub** opens the installation's settings on GitHub, if you want to change it now or later.

Click **Finish**. The setup home's GitHub App card now says "Created and installed", and what is left: add the GitHub App's secrets to PullCue, then restart it. If PullCue restarts before it has the secrets, the card says "Created here on" and the day, so that nobody creates a second one.

## 5. Hand over the block

[Add the secrets to PullCue](secrets.md), or pass them to the person who will. Use a secure channel, such as a shared vault in a password manager. Do not send them by email or chat.

Delete your copy once PullCue has the secrets.

## What the GitHub App can see

The GitHub App asks for read access only, and never for your code.

| Permission | Why |
|---|---|
| Metadata | Required by GitHub for every GitHub App. Also used to check that a person can read a repository before they send its pull requests to a channel, and, in a GitHub enterprise, whether someone who is not a member of your organisation can read its internal repositories |
| Pull requests | A pull request's state, reviewers, reviews and labels |
| Checks | Check runs on a pull request |
| Commit statuses | Statuses on a pull request |
| Actions | Workflow runs after a pull request merges |
| Members (organisation) | Whether a person belongs to your organisation, with a check once a day for those who have left, and your teams, for channel notifications that name a team. Also who may see the status page, if you have people [sign in to it](status-page.md#with-a-sign-in-with-github) |

The GitHub App is private to your organisation. Nobody outside your organisation can install it.

## If something goes wrong

The setup page's GitHub screens have a link, **Help, something went wrong**, which gives these answers with your install's own addresses.

- **You got some values wrong on the GitHub App.** You do not need to delete it. Open its settings in GitHub and correct them, from the field table in [Registering the GitHub App by hand](github-app-manual.md#2-register-the-github-app). A secret you lost or mistyped can be replaced there too: generate a new client secret or private key under **Credentials**, or type a new webhook secret, and put the new value in the secrets you saved, and in PullCue if it has them.
- **You closed the page, or PullCue restarted, before you saved the block.** The quickest fix is to delete the GitHub App, as below, and start again from step 2. Or keep it, generate a new client secret and private key in its settings, type a new webhook secret there, and write the block yourself, as in [Registering the GitHub App by hand](github-app-manual.md#5-make-the-block). The App ID and Client ID are near the top of the first settings page.
- **You want to delete the GitHub App and start over.** In GitHub, open your organisation's settings, then Developer settings, then GitHub Apps, then its name. Choose **Advanced**, click **Delete GitHub App**, type its name and confirm. This also uninstalls it everywhere. Start again from step 2, and if you had added the old secrets to PullCue, replace them with the new ones, then restart PullCue.
- **GitHub says the name is taken.** Choose another name on GitHub's confirmation page. The name is only a label.
- **GitHub did not send you back to PullCue.** Your browser must be able to open PullCue's address, which comes from `PULLCUE_BASE_URL`. Check it with whoever deployed it.
- **You are not an owner.** GitHub will not offer to create the GitHub App for the organisation. Ask an owner to do this page.

More in [Troubleshooting](troubleshooting.md).

## Notes

- **A personal account** works the same way. The setup page then says **A personal account** in place of **One organisation**. Be signed in to GitHub as the account that `PULLCUE_GITHUB_OWNER` names before you click, because GitHub creates the GitHub App under whichever account is signed in. If it was another one, PullCue says so and does not show the block. There are no teams there, so channel notifications use repositories and labels. Only the account's owner can link their GitHub account to Slack. If other people need personal notifications, use an organisation, which can be a free one, and make them members.
- **GitHub Enterprise Server** needs `PULLCUE_GITHUB_HOST` set to your server's hostname before PullCue starts. See [Configuration](configuration.md).
- **The private key passes through PullCue once,** on its way from GitHub to your screen. If your policy needs a key that no service has seen, generate a new one in the GitHub App's settings after setup and delete the first, or [register the GitHub App by hand](github-app-manual.md).

## Next

[Add the secrets to PullCue](secrets.md).
