# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

The first version of PullCue. You run it yourself, and it tells people in Slack when a pull request on GitHub needs their attention.

- **Direct messages** tell the author of a pull request that it has every approval it needs, that a reviewer requested changes, that its checks failed, or that a workflow failed after it merged. Each person chooses which they want.
- **Posts in Slack channels** announce the pull requests that the channel's notifications cover, by repository, team and label, and say when each one is approved, merged or closed. Anyone whose GitHub account can read the repositories can manage the channel's notifications. A channel notification can mention a person, or a Slack user group, when a review is needed. A channel can have at most 5 notifications set up.
- **After an outage** of more than 30 minutes, each person and each channel gets what was missed in one message.
- **A setup page** creates the GitHub App and the Slack App for you. PullCue runs on Kubernetes, in a container or on a Linux server.
- **People who leave** Slack or your GitHub organisation are disconnected by PullCue. A channel notification stops mentioning someone who has left Slack, and a user group that was disabled there.
- **Metrics for Prometheus** are there if you turn them on, with a dashboard for Grafana.
- **PullCue's log** can go to Grafana Cloud or to your own Loki. The installation guide says how, and has a dashboard for it.

To install it, follow the [installation guide](https://pullcue.dev/docs/installation/).

[unreleased]: https://github.com/pullcue/pullcue/commits/main
