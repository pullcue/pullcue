# PullCue

Notifications for you and your team in Slack when a GitHub pull request needs attention.

<p align="center"><img src="assets/banner-dark.png" alt="PullCue"></p>

PullCue tells people in Slack when a pull request on GitHub needs them. Authors get a direct message when their pull request has every approval it needs, when its checks fail, or when a workflow fails after it merges. Teams get their review requests posted in their own channel, once per pull request, with a follow-up when it is approved, merged or closed. Each change sends one message, however many times GitHub reports it.

> **Status:** Early development. It functions as the website says, but it is still being polished and fixed. Refer to the [website](https://pullcue.dev/) for polished documentation. For more details, each document in [docs/](docs/) says at the top what of it is built.

## What it does

- **Personal notifications.** A Slack DM to a PR's author when the PR has all the reviews it needs, when its checks fail, or when a workflow fails after it merges. Each user chooses which they want.
- **Channel notifications.** Posts to a Slack channel for the PRs that match the channel's rules, for example "PRs in these repositories where this team is asked to review". PullCue posts once per PR, then reports approval, merge and close against that message.
- **Account linking.** Each user links their GitHub account to their Slack account once, with `/pullcue connect`. Links are proven, never guessed from email.

PullCue sends one notification per change of state: repeated webhooks, re-run checks and restarts don't send a message twice.

## How it runs

PullCue is self-hosted. There is no hosted version: each deployment registers its own GitHub App and Slack App.

- One static Go binary, packaged as a tarball, deb and rpm packages and a container image, with a Helm chart.
- GitHub sends webhooks to PullCue. Slack is reached over Socket Mode, so the webhook endpoint is the only thing exposed.
- Configuration is environment variables, or `settings.env` and `secrets.env` files. On first start, with a setup token set, PullCue runs in setup mode, whose setup page creates the GitHub App and checks the Slack App's tokens. PullCue never stores the credentials itself: the person installing it stores the blocks the page shows.
- State lives in an embedded bbolt file, or in Cloud Firestore, which lets more than one copy of PullCue run.
- It works the same for one personal repository on a free Slack workspace as for several GitHub organizations on Slack Enterprise Grid. No paid plan is needed.

## Documentation

- [docs/features.md](docs/features.md): what PullCue does for users
- [docs/design.md](docs/design.md): hosting, the GitHub and Slack apps, configuration
- [docs/installation/](docs/installation/index.md): installing PullCue, step by step
- [docs/install-design.md](docs/install-design.md): the reasons behind the install process
- [docs/implementation.md](docs/implementation.md): how it works inside
- [docs/layout.md](docs/layout.md): how the Go code is organised

## Licence

- Copyright © 2026 Nick Clifford, trading as PullCue
- Copyright © their respective authors for accepted third-party contributions.
- [Dependency third party licenses](THIRD_PARTY_LICENSES)

The PullCue software is licensed under the GNU Affero General Public License,
version 3 only (`AGPL-3.0-only`). See [LICENSE](LICENSE).

PullCue’s logos and other artwork are [licensed separately](TRADEMARKS.md) for use and redistribution without modification.

Commercial licensing is also available from Nick Clifford.
