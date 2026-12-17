<p align="center"><img src="assets/logo-white.png" alt="Pull Cue" width="320"></p>

# Pull Cue

Pull Cue watches pull requests on GitHub and tells people in Slack when something needs their attention.

> **Status:** early development. Account linking, personal notifications, channel rules and catching up after a stop are built, and run from a configuration written by hand with the embedded store. Not built yet: the setup wizard, the Firestore backend, the status page and the packages. Each document in [docs/](docs/) says at the top what of it is built.

## What it does

- **Personal notifications.** A Slack DM to a PR's author when the PR has all the reviews it needs, when its checks fail, or when a workflow fails after it merges. Each user chooses which they want.
- **Channel notifications.** Posts to a Slack channel for the PRs that match the channel's rules, for example "PRs in these repositories where this team is asked to review". Pull Cue posts once per PR, then reports approval, merge and close against that message.
- **Account linking.** Each user links their GitHub account to their Slack account once, with `/pullcue connect`. Links are proven, never guessed from email.

Pull Cue sends one notification per change of state: repeated webhooks, re-run checks and restarts don't send a message twice.

## How it runs

Pull Cue is self-hosted. There is no hosted version: each deployment registers its own GitHub App and Slack App.

- One static Go binary, shipped as a tarball, OS packages and a container image.
- GitHub sends webhooks to Pull Cue. Slack is reached over Socket Mode, so the webhook endpoint is the only thing exposed.
- Configuration is environment variables, or `settings.env` and `secrets.env` files. On first start a setup wizard registers the GitHub App and generates the Slack App manifest.
- State lives in an embedded bbolt file by default, or in Cloud Firestore.
- It works the same for one personal repository on a free Slack workspace as for several GitHub organizations on Slack Enterprise Grid. No paid plan is needed.

## Documentation

- [docs/features.md](docs/features.md): what Pull Cue does for users
- [docs/design.md](docs/design.md): hosting, the GitHub and Slack apps, configuration
- [docs/install.md](docs/install.md): the install process
- [docs/implementation.md](docs/implementation.md): how it works inside
- [docs/layout.md](docs/layout.md): how the Go code is organised

## Licence

Copyright © 2026 Nick Clifford, and PullCue contributors.

PullCue is licensed under the GNU Affero General Public License,
version 3 only (`AGPL-3.0-only`). See [LICENSE](LICENSE).

Commercial licensing is also available from Nick Clifford.
