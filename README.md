<p align="center"><img src="assets/banner-dark.png" alt="PullCue"></p>

# PullCue

PullCue watches pull requests on GitHub and tells people in Slack when something needs their attention.

> **Status:** early development. Account linking, personal notifications, channel rules, catching up after a stop, setup mode with its setup page, the status page and the packaging are built, with the embedded store and the Cloud Firestore store. No release has been made yet. Each document in [docs/](docs/) says at the top what of it is built.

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

Copyright © 2026 Nick Clifford, and PullCue contributors.

PullCue is licensed under the GNU Affero General Public License,
version 3 only (`AGPL-3.0-only`). See [LICENSE](LICENSE).

Commercial licensing is also available from Nick Clifford.
