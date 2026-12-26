# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

The first release of PullCue.

### Added

- **Account linking.** Each person links their GitHub account to their Slack account with `/pullcue connect`. The link follows a GitHub account that is renamed.
- **Direct messages to a pull request's author** in Slack: when it has every approval it needs, when a reviewer requests changes, with what they wrote, when its checks fail, and when a workflow fails after it merges. Each person chooses which they want, for every repository or for one, on the App Home tab.
- **Posts to Slack channels** for the pull requests that match a channel's rules, by repository, by the GitHub team asked to review, and by label. PullCue follows up when a pull request is approved, needs another review, is merged or is closed. `/pullcue add` and `/pullcue list` manage the rules.
- **Catching up after a stop.** PullCue asks GitHub for the webhooks it missed, up to 3 days back.
- **Waiting for Slack.** While Slack takes no messages, PullCue keeps what it has to send in its data store, for up to 24 hours, and sends it afterwards.
- **Fewer messages after a long outage.** When PullCue or Slack was down for more than 30 minutes, each person and each channel usually gets one late message, which says that others may have been missed.
- **A setup page** that creates the GitHub App and the Slack App, shows the credentials to store, and says whether the data store works.
- **A status page, and alerts in Slack,** for whoever runs PullCue.
- **Three ways to install:** a Helm chart for Kubernetes, a container image, and deb and rpm packages or a tarball for Linux. Each is for amd64 and arm64.
- **A log as text or as JSON.** `PULLCUE_LOG_FORMAT=json` writes one JSON object per line to standard output, with the field names that Google Cloud Logging reads.
- **Two data stores:** a file, which is the default, and Cloud Firestore, which lets several copies of PullCue run at once.

[unreleased]: https://github.com/pullcue/pullcue/commits/main
