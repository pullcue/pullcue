# Frequently asked questions

Short answers about PullCue, each with a link to the page that has the detail. If an install is not working, see [Troubleshooting](../installation/troubleshooting.md) in the installation guide. If a message you expected did not arrive, see [Troubleshooting](../usage/slack/troubleshooting.md) in the Slack guide.

## Before you install

### Is there a cloud hosted PullCue?

No. You run PullCue Core yourself, on your own machine or cluster, and you register a GitHub App and a Slack App that belong to you. [Install PullCue](../installation/index.md) has the steps.

### What does PullCue Core cost?

Nothing. PullCue Core is open source under [AGPL-3.0-only](https://github.com/pullcue/pullcue/blob/main/LICENSE). There is no paid plan and no paid support.

### Do I need a paid GitHub or Slack plan?

No. PullCue works with a personal GitHub account or a free organisation, and with a free Slack workspace, where it counts as one of the 10 apps that Slack allows.

### Why do I have to create my own GitHub App and Slack App?

The two apps are what can read your pull requests and post in your Slack. With apps of your own, only your deployment holds their credentials. PullCue's setup page can create both for you. See [Create the GitHub App](../installation/github-app.md) and [Create the Slack App](../installation/slack-app.md).

### How much does PullCue Core need to run?

Little. It is one program, and one replica is enough for an organisation of any size. The Helm chart asks for 10m of CPU and 64Mi of memory. See [Configuration](../installation/configuration.md).

### Does GitHub have to reach PullCue Core from the internet?

Yes, if you use github.com, on one path, `/github/webhook`. With GitHub Enterprise Server, your server has to reach that path. Slack is outbound only: PullCue connects out to Slack, so Slack needs no way in. See [Network access](../installation/network.md).

### Does PullCue Core work with GitHub Enterprise Server?

It is an untested feature. There is a setting for it, `PULLCUE_GITHUB_HOST`. See [Configuration](../installation/configuration.md).

### Does PullCue Core work with Slack Enterprise Grid?

Yes. An Org Admin or Org Owner installs the Slack App once for the organisation and chooses the workspaces that have it. See [Enterprise Grid](../installation/slack-app.md#enterprise-grid).

### Can one PullCue Core serve several GitHub organisations?

Only in a GitHub enterprise setup where the enterprise owns the GitHub App. A GitHub App that one organisation owns serves that organisation alone, and organisations that are not in one enterprise cannot share one PullCue. See [Create the GitHub App](../installation/github-app.md).

### Does PullCue Core work with Microsoft Teams, Discord, GitLab or Bitbucket?

Not yet. Right now it only supports GitHub and Slack. Other platforms are in the works.

## What PullCue can see and store

[Security and privacy](security.md) has the full account. These are the short answers.

### Can PullCue read our code?

It cannot open the files in your repositories, because its GitHub App does not ask for GitHub's Contents permission. It reads pull requests, checks, commit statuses, workflow runs, and the organisation's members and teams, and every permission is read-only. GitHub's Pull requests permission would let an app read the changed lines of a pull request. PullCue never asks GitHub for them. See [What the GitHub App can do](security.md#what-the-github-app-can-do).

### Does PullCue read our Slack messages?

No. Its Slack App has no permission to read messages. It can post, add reactions, look up people in the workspace, find out whether it is in a channel, join the public channel you choose for alerts, and list the workspace's user groups. See [What the Slack App can do](security.md#what-the-slack-app-can-do).

### Does PullCue Core send anything to the people who make it?

No. PullCue connects to GitHub, to Slack and to your data store, and to nothing else. If PullCue signs in to the data store as a Google service account, it also gets the token for that from Google. The icons in its Slack messages are images at pullcue.dev, which Slack loads. See [What PullCue connects to](security.md#what-pullcue-connects-to).

### What does PullCue store?

Account links, each person's notification settings, the notifications set up in channels, and a record of each pull request: its title, the start of its description, its labels, the names of its author and reviewers, and the start of what a reviewer wrote when they requested changes. It also stores records for its own running, such as which messages it has sent. It stores no credentials, and it deletes a pull request's record 30 days after the pull request closes. All the information is kept on your servers, in a Postgres database that you run, or in Cloud Firestore in your own Google Cloud project, whichever you choose. See [What PullCue stores](security.md#what-pullcue-stores).

### What does PullCue learn when I connect my GitHub account?

Which GitHub account is yours. GitHub gives PullCue a token, PullCue reads the account's name with it once, and the token is not kept. See [Connect your GitHub account](../usage/slack/connect.md).

### Why does GitHub say PullCue can "Act on your behalf"?

That is GitHub's wording when you authorise a GitHub App. An app acting for you [can only do what both you and the app have permission to do](https://docs.github.com/en/apps/using-github-apps/authorizing-github-apps#about-github-apps-acting-on-your-behalf). PullCue's permissions are all read-only, so it cannot comment on, approve or merge a pull request as you. It uses the authorisation once, to find out which GitHub account is yours. See [What the GitHub App can do](security.md#what-the-github-app-can-do).

### Can people in a channel see pull requests from a repository they cannot open on GitHub?

Yes, if someone who can read the repository added a channel notification for it there. A post shows the pull request's title, description, author and labels to everyone in the channel. See [Who can change a channel notification](../usage/slack/channels.md#who-can-change-a-channel-notification).

## Notifications

### Does PullCue tell me when my review is requested?

Not in a direct message. Direct messages go to the author of a pull request. A channel notification that names your team posts the pull requests that ask for the team's review. See [Post pull requests in a channel](../usage/slack/channels.md).

### Can outside collaborators use PullCue?

No. GitHub lets only members of the organisation link their accounts. Their pull requests are still posted in channels.

### What about pull requests from Dependabot and other bots?

A channel notification posts them like any other pull request. Nobody gets a direct message about them, because a bot cannot link a Slack account.

### What happens to notifications while PullCue is stopped?

They are sent within a few minutes after it starts again. PullCue asks GitHub what changed, up to 30 days back, and tells you how your pull requests stand. A check that failed meanwhile and has passed since is not reported. In rare cases PullCue can also miss a failed check, for example when someone runs a check again on a pull request that nobody has changed for more than 24 hours. After a stop of more than 30 minutes, each person and each channel that missed several things gets them in a single digest. See [Stopping and restarting](../installation/maintenance.md#stopping-and-restarting).

### Do we need more than one replica of PullCue Core?

No. After a restart, PullCue [catches up on what it missed](../installation/maintenance.md#stopping-and-restarting). Two or more replicas remove the gap while one restarts. They need Cloud Firestore or Postgres as the data store, because they cannot share a single file. See [Choose a data store](../installation/datastore.md).

### Who administers PullCue in Slack?

Nobody. Each person chooses their own notifications. Anyone whose GitHub account can read the repositories a channel notification names can change it. See [Who can change a channel notification](../usage/slack/channels.md#who-can-change-a-channel-notification).

### What are the limits?

Each GitHub account can subscribe to 50 repositories, and a channel can have 5 notifications set up.

### What happens when someone leaves the organisation?

PullCue removes their link and their notification settings within a day. It does so when GitHub says they have left the organisation, and it checks everyone once a day. Someone who is still in another organisation of the same GitHub enterprise can read its internal repositories, and keeps both if PullCue covers one. If only their Slack account is deactivated, the link goes and the settings stay, because they belong to the GitHub account. See [When someone leaves or disconnects](security.md#when-someone-leaves-or-disconnects).

## The project

### Where do I get help?

Start a [discussion](https://github.com/pullcue/pullcue/discussions) in the PullCue repository.

### How do I report a bug?

Open an [issue](https://github.com/pullcue/pullcue/issues) in the PullCue repository.

### How do I report a security problem?

Privately, with GitHub's vulnerability reporting on the repository or by email to [security@pullcue.dev](mailto:security@pullcue.dev). See the [security policy](../SECURITY.md).

### Which versions are supported?

Only the latest release.

### Can I contribute?

Yes. For anything larger than a small fix, describe it in a discussion first. PullCue can accept a contribution once you have accepted its contributor agreement. See [Contributing](https://github.com/pullcue/pullcue/blob/main/docs/CONTRIBUTING.md).
