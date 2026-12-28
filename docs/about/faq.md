# Frequently asked questions

Short answers about PullCue, each with a link to the page that has the detail. If an install is not working, see [Troubleshooting](../installation/troubleshooting.md) in the installation guide. If a message you expected did not arrive, see [Troubleshooting](../usage/slack/troubleshooting.md) in the Slack guide.

## Before you install

### Is there a hosted PullCue?

No. You run PullCue Core yourself, on your own machine or cluster, and you register a GitHub App and a Slack App that belong to you. [Install PullCue](../installation/index.md) has the steps.

### What does PullCue cost?

Nothing. PullCue Core is open source under [AGPL-3.0-only](https://github.com/pullcue/pullcue/blob/main/LICENSE). There is no paid plan and no paid support.

### Do I need a paid GitHub or Slack plan?

No. PullCue Core works with a personal GitHub account or a free organisation, and with a free Slack workspace, where it counts as one of the 10 apps that Slack allows.

### Why do I have to create my own GitHub App and Slack App?

The two apps are what can read your pull requests and post in your Slack. With apps of your own, only your deployment holds their credentials. PullCue's setup page can create both for you. See [Create the GitHub App](../installation/github-app.md) and [Create the Slack App](../installation/slack-app.md).

### How much does PullCue need to run?

Little. PullCue Core is one program, and one copy is enough for an organisation of any size. The Helm chart asks for 10m of CPU and 64Mi of memory. See [Configuration](../installation/configuration.md).

### Does GitHub have to reach PullCue from the internet?

Yes, if you use github.com, on one path, `/github/webhook`. With GitHub Enterprise Server, your server has to reach that path. Slack needs no way in, because PullCue connects out to Slack. See [Network access](../installation/network.md).

### Does PullCue work with GitHub Enterprise Server?

It has a setting for it, `PULLCUE_GITHUB_HOST`. It has not been tried on a GitHub Enterprise Server yet. See [Configuration](../installation/configuration.md).

### Does PullCue work with Slack Enterprise Grid?

Yes. An Org Admin or Org Owner installs the Slack App once for the organisation and chooses the workspaces that have it. See [Enterprise Grid](../installation/slack-app.md#enterprise-grid).

### Can one PullCue serve several GitHub organisations?

Only if they are in one GitHub enterprise, and the enterprise owns the GitHub App. A GitHub App that one organisation owns serves that organisation alone, and organisations that are not in one enterprise cannot share one PullCue. See [Create the GitHub App](../installation/github-app.md).

### Does PullCue work with Microsoft Teams, Discord, GitLab or Bitbucket?

No. PullCue Core reads GitHub and sends to Slack.

## What PullCue can see and what it keeps

[Security and privacy](security.md) has the full account. These are the short answers.

### Can PullCue read our code?

It cannot open the files in your repositories, because its GitHub App does not ask for GitHub's Contents permission. It reads pull requests, checks, commit statuses, workflow runs, and the organisation's members and teams, and every permission is read-only. GitHub's Pull requests permission would let an app read the changed lines of a pull request. PullCue never asks GitHub for them. See [What the GitHub App can do](security.md#what-the-github-app-can-do).

### Does PullCue read our Slack messages?

No. Its Slack App has no permission to read messages. It can post, add reactions, look up people in the workspace, find out whether it is in a channel, join the public channel you choose for alerts, and list the workspace's user groups. See [What the Slack App can do](security.md#what-the-slack-app-can-do).

### Does PullCue send anything to the people who make it?

No. PullCue Core runs in your own environment, and connects to GitHub, to Slack and to your data store, and to nothing else. The icons in its Slack messages are pictures at pullcue.dev, which Slack loads. See [What PullCue connects to](security.md#what-pullcue-connects-to).

### What does PullCue keep?

Account links, each person's notification settings, channel rules, and a record of each pull request: its title, the start of its description, its labels, the names of its author and reviewers, and the start of what a reviewer wrote when they requested changes. It also keeps records for its own running, such as which messages it has sent. It keeps no credentials, and it deletes a pull request's record 30 days after the pull request closes. See [What PullCue stores](security.md#what-pullcue-stores).

### What does PullCue learn when I connect my GitHub account?

Which GitHub account is yours. GitHub gives PullCue a token, PullCue reads the account's name with it once, and the token is not kept. See [Connect your GitHub account](../usage/slack/connect.md).

### Can people in a channel see pull requests from a repository they cannot open on GitHub?

Yes, if someone who can read the repository added a rule for it in that channel. A post shows the pull request's title, description, author and labels to everyone in the channel. See [Who can change a rule](../usage/slack/channels.md#who-can-change-a-rule).

## Notifications

### Does PullCue tell me when my review is requested?

Not in a direct message. Direct messages go to the author of a pull request. A channel rule that names your team posts the pull requests that ask for the team's review. See [Post pull requests in a channel](../usage/slack/channels.md).

### Why does PullCue not match Slack and GitHub accounts by email address?

A wrong match would send one person's notifications to another. Each person proves the link once, by signing in to GitHub from Slack. See [Connect your GitHub account](../usage/slack/connect.md).

### Can outside collaborators use PullCue?

No. GitHub lets only members of the organisation link their accounts. Their pull requests are still posted in channels.

### What about pull requests from Dependabot and other bots?

A channel rule posts them like any other pull request. Nobody gets a direct message about them, because a bot cannot link a Slack account.

### Can PullCue send the same message twice?

Only if PullCue is killed at the moment it sends a message, or Slack's answer is lost. Otherwise each change sends one message, however many times GitHub reports it.

### What happens to notifications while PullCue is stopped?

They are sent when it starts again. PullCue asks GitHub for what it missed, up to 3 days back. After a stop of more than 30 minutes, each person and each channel that missed several things gets them in one list. See [Stopping and restarting](../installation/maintenance.md#stopping-and-restarting).

### Do we need more than one copy of PullCue?

No. A restart loses nothing. Two or more copies remove the gap while one restarts, and they need Cloud Firestore as the data store. See [Choose a data store](../installation/datastore.md).

### Who administers PullCue in Slack?

Nobody. Each person chooses their own notifications. Anyone whose GitHub account can read the repositories a rule names can change that rule. See [Who can change a rule](../usage/slack/channels.md#who-can-change-a-rule).

### What are the limits?

Each GitHub account can subscribe to 50 repositories, and a channel can have 5 rules.

### What happens when someone leaves the organisation?

PullCue removes their link. It does so when Slack says their account is deactivated, or when GitHub says they have left the organisation, and it checks everyone once a day. See [When someone leaves or disconnects](security.md#when-someone-leaves-or-disconnects).

## The project

### Where do I get help?

Start a discussion in the [PullCue repository](https://github.com/pullcue/pullcue/discussions).

### How do I report a security problem?

Privately, with GitHub's vulnerability reporting on the repository or by email to [security@pullcue.dev](mailto:security@pullcue.dev). See the [security policy](https://github.com/pullcue/pullcue/blob/main/docs/SECURITY.md).

### Which versions are supported?

Only the latest release.

### Can I contribute?

Yes. For anything larger than a small fix, describe it in a discussion first. PullCue can accept a contribution once you have accepted its contributor agreement. See [Contributing](https://github.com/pullcue/pullcue/blob/main/docs/CONTRIBUTING.md).
