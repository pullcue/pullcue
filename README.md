[![License: AGPL v3](https://img.shields.io/badge/License-AGPL%20v3-blue.svg)](https://www.gnu.org/licenses/agpl-3.0)

Notifications for you and your team in Slack when a GitHub pull request needs attention.

<p align="center"><img src="assets/banner-dark.png" alt="PullCue"></p>

<img src="docs/usage/slack/images/dm-approved%403x.png" width="400px" align="right"/>

PullCue tells people in Slack when a pull request on GitHub needs them. Authors get a direct message when their pull request has every approval it needs, when a reviewer requests changes, when its checks fail, or when a workflow fails after it merges. 

Teams get their review requests posted in their own channel, once per pull request, with a follow-up when it is approved, merged or closed. Each change sends one message, however many times GitHub reports it.

## What it does

<img src="docs/usage/slack/images/card-medium%403x.png" width="400px" align="right"/>

- **Personal notifications.** A Slack DM to a PR's author when the PR has all the reviews it needs, when a reviewer requests changes, when its checks fail, or when a workflow fails after it merges. Each user chooses which they want.
- **Channel notifications.** Posts in a Slack channel about the PRs you choose for it, for example "PRs in these repositories where this team is asked to review". PullCue posts once per PR, then reports approval, another review being required, merge and close against that message.
- **Account linking.** Each user links their GitHub account to their Slack account once, with `/pullcue connect`. Links are proven, never guessed from email.

PullCue sends one notification per change of state: repeated webhooks, re-run checks and restarts don't send a message twice.

## Ways of running it

PullCue is self-hosted: you run it, and you register your own GitHub App and Slack App for it. There is no hosted version.

It is one small program, and you can run it:

- **On Kubernetes**, with the Helm chart.
- **As a container**, with Docker, Podman or another orchestrator.
- **On a Linux server**, from a deb or rpm package or a tarball. This is also the quickest way to try it on your own machine.

Only GitHub needs to reach PullCue. Slack is reached over an outgoing connection, so nothing else is exposed. One copy is enough for most teams. With Cloud Firestore or Postgres as its data store, several copies can run side by side.

It works the same for one personal repository on a free Slack workspace as for several GitHub organisations on Slack Enterprise Grid. No paid plan is needed.

## Getting started

There is no one-line install, because PullCue needs a GitHub App and a Slack App that belong to you. The [installation guide](https://pullcue.dev/docs/installation/) walks through it:

1. Deploy PullCue on Kubernetes, as a container or on a Linux server. It starts with a setup page.
2. Create the GitHub App from the setup page.
3. Create the Slack App.
4. Store the credentials both apps give you, wherever you keep secrets.
5. Remove the setup token, restart PullCue and check that it works.

In a small team one person does all five. In a larger one, an infrastructure owner, a GitHub organisation owner and a Slack admin each do a short part.

Once it is running, people link their accounts with `/pullcue connect` in Slack. The [Slack user guide](https://pullcue.dev/docs/usage/slack/) covers what they can do from there.

## Documentation

- [Installation guide](https://pullcue.dev/docs/installation/): installing, configuring and running PullCue
- [Slack user guide](https://pullcue.dev/docs/usage/slack/): using PullCue from Slack
- [Security and privacy](https://pullcue.dev/docs/about/security/): what PullCue can read, what it stores and what it connects to
- [Frequently asked questions](https://pullcue.dev/docs/about/faq/): short answers, each with a link to the detail

## Licence

- Copyright © 2026 Nick Clifford, trading as PullCue
- Copyright © their respective authors for accepted third-party contributions.
- [Dependency third-party licences](THIRD_PARTY_LICENSES)

PullCue Core is licensed under the GNU Affero General Public License,
version 3 only (`AGPL-3.0-only`). See [LICENSE](LICENSE). [Additional terms](COPYRIGHT)
under section 7 of that licence cover attribution, the origin of modified versions,
and the PullCue name.

PullCue’s logos and other artwork are [licensed separately](TRADEMARKS.md) for use and redistribution without modification.
