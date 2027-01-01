# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.1.0] - 2027-01-01

The first version of PullCue. You run it yourself, and it tells people in Slack when a pull request on GitHub needs their attention.

- **Direct messages** tell the author of a pull request that it has every approval it needs, that a reviewer requested changes, that its checks failed, or that a workflow failed after it merged. Each person chooses which they want.
- **Posts in Slack channels** announce the pull requests that the channel's notifications cover, by repository, team and label, and say when each one is approved, merged or closed. Anyone whose GitHub account can read the repositories can manage the channel's notifications. A channel notification can mention a person, or a Slack user group, when a review is needed. A channel can have at most 5 notifications set up.
- **After an outage** of more than 30 minutes, each person and each channel gets what was missed in one message.
- **PullCue catches up by itself** after it was stopped or could not be reached. It looks at the pull requests that changed, as they are at present, so the number of missed webhooks makes little difference to how long that takes. A check that failed and has passed since is not reported, and a failed check can be missed, mostly where checks finish more than an hour after the push. The status page's row "Missed webhooks" says how many repositories are still to be looked at. If that goes on for an hour, the alert "PullCue has not caught up on missed webhooks" says so. This needs no permission beyond those that the GitHub App has.
- **A setup page** creates the GitHub App and the Slack App for you. PullCue runs on Kubernetes, in a container or on a Linux server.
- **People who leave** Slack or your GitHub organisation are disconnected by PullCue. A channel notification stops mentioning someone who has left Slack, and a user group that was disabled there.
- **Metrics for Prometheus** are there if you turn them on, with a dashboard for Grafana.
- **PullCue's log** can go to Grafana Cloud or to your own Loki. The installation guide says how, and has a dashboard for it.

To install it, follow the [installation guide](https://pullcue.dev/docs/installation/).

[unreleased]: https://github.com/pullcue/pullcue/compare/v0.1.0...main
[0.1.0]: https://github.com/pullcue/pullcue/releases/tag/v0.1.0
