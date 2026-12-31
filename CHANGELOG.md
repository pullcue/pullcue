# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed since 0.1.0

- **PullCue asks GitHub every 5 minutes which pull requests changed,** and sends the notifications that no webhook led to. So when a webhook is lost, its notification comes a few minutes late. PullCue 0.1.0 looked every 15 minutes, and only for webhooks that GitHub had tried to send. Webhooks still bring most notifications within seconds, and their setup stays the same.
- **After an outage,** PullCue catches up on changes from up to 30 days back. The limit was 3 days. A failed check is missed less often: mostly where someone runs a check again on a pull request that nobody has changed for more than 24 hours.
- **A workflow that failed after a merge** is found even if its webhook never came.
- **A message about something from more than 30 minutes before** says that PullCue is catching up, and does not speak of an outage.
- **Repositories and accounts that have gone:** if PullCue missed the webhook that says that a repository was removed from the GitHub App, or that the app was uninstalled, it finds out within about a day and deletes the records of the pull requests there.
- **The status page's row "Missed webhooks"** says when PullCue last finished asking GitHub. The alert about it is "PullCue cannot ask GitHub what changed", and comes after an hour and a quarter without success.
- **Metrics:** `pullcue_catchup_notifications_total` is new, and counts the notifications that were sent because PullCue asked GitHub. `pullcue_catchup_last_success_timestamp_seconds` is the time of the account that was finished longest ago. If you have an alert on it, a value of more than an hour and a quarter ago is a problem. Among the values of the label `operation`, `search_pull_requests` takes the place of `list_pull_requests`.
- **Postgres is a third data store,** beside the built-in file and Cloud Firestore. PullCue keeps one table in a database that you run, on Postgres 15 or later. It then needs no volume, and several copies can run at once. On Google Cloud SQL, PullCue can sign in as a service account, with no password and no proxy. [Keep the data in Postgres](https://pullcue.dev/docs/installation/datastore-postgres/) has the steps, and `pullcue copy-store` moves the data you have.
- **`pullcue copy-store`** names the two stores in its messages in the way that the setup page does, and does not repeat an address that it cannot read.
- **On Firestore, the wrong kind of Google file no longer crashes PullCue.** If `GOOGLE_APPLICATION_CREDENTIALS` named the file of an OAuth client, such as `client_secret.json`, PullCue crashed, in setup mode too. It now says what is wrong with the file.
- **On Firestore,** PullCue reads and writes a little more: about 1,200 reads and 600 writes a day for one account that the GitHub App is installed on, and about 45 more reads for each pull request. The free tier is enough for about 180 pull requests a day, where it was about 250.
- **To upgrade,** install the new version and restart PullCue. It needs no new permission, no new setting and no step by hand, and it goes on from where 0.1.0 had caught up to.

### In 0.1.0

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

[unreleased]: https://github.com/pullcue/pullcue/commits/main
