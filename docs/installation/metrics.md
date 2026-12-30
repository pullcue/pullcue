# Metrics for Prometheus

PullCue can give [Prometheus](https://prometheus.io) numbers about itself, so that you can graph them and set alerts with the tools you already have. This page says how to turn the metrics on, how to have Prometheus read them, and what each one is. They are optional, and off by default. For Grafana, there is a [ready-made dashboard](grafana.md).

## Turn them on

PullCue serves its metrics at `/metrics` on a port of their own, and that port serves nothing else. `/metrics` on ports 8080 and 8081 answers "not found".

<!-- tabs -->
- **Package or tarball.** Add this to `settings.env` and restart PullCue:

  ```
  PULLCUE_METRICS_LISTEN_ADDR=:9090
  ```

  If Prometheus runs on the same machine, use `127.0.0.1:9091` instead. Prometheus itself listens on port 9090 unless it is told otherwise, and no other machine can reach an address that begins `127.0.0.1`.

- **Container.** Add this to `settings.env` and [replace the container](container.md#changing-the-configuration-later). A Prometheus on the same Docker network can then reach port 9090 of the container:

  ```
  PULLCUE_METRICS_LISTEN_ADDR=:9090
  ```

  If Prometheus is elsewhere, publish the port too, with another `-p` option in the `docker run` command. Give the machine's address on the private network that Prometheus is on, such as `-p 10.0.0.5:9090:9090`.

- **Kubernetes.** Add this to `values.yaml` and run the `helm upgrade` command again:

  ```yaml
  metrics:
    enabled: true
  ```

  This sets the variable, and adds a port named `metrics` to the pod and to the Service. `metrics.port` changes its number from 9090. The chart's Ingress never routes to it.

<!-- /tabs -->

The port is plain HTTP and asks for no sign-in. No metric names a repository, a person, a channel or a pull request, and none holds a secret. Even so, do not open the port to the internet.

In setup mode the port serves only PullCue's version and the metrics of Go and the process.

## Have Prometheus read them

Without an operator, add PullCue to Prometheus's own configuration, with the address where Prometheus reaches it:

```yaml
scrape_configs:
  - job_name: pullcue
    static_configs:
      - targets: ["pullcue.internal.example.com:9090"]
```

On Kubernetes, clusters often have an operator that finds what to read from an object that you create. The chart does not create one, because not every cluster has them. These examples are for a release named `pullcue` in the namespace `pullcue`.

For the Prometheus Operator, which kube-prometheus-stack includes, create a `ServiceMonitor`. Your Prometheus may select only those with a certain label, such as `release: kube-prometheus-stack`:

```yaml
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: pullcue
  namespace: pullcue
spec:
  selector:
    matchLabels:
      app.kubernetes.io/name: pullcue
      app.kubernetes.io/instance: pullcue
  endpoints:
    - port: metrics
      interval: 30s
```

For Google Cloud Managed Service for Prometheus on GKE, create a `PodMonitoring`:

```yaml
apiVersion: monitoring.googleapis.com/v1
kind: PodMonitoring
metadata:
  name: pullcue
  namespace: pullcue
spec:
  selector:
    matchLabels:
      app.kubernetes.io/name: pullcue
      app.kubernetes.io/instance: pullcue
  endpoints:
    - port: metrics
      interval: 30s
```

## The metrics

| Metric | Labels | What it is |
|---|---|---|
| `pullcue_build_info` | `version` | Always 1. The label is PullCue's version |
| `pullcue_webhooks_total` | `event`, `outcome` | Requests to the webhook address |
| `pullcue_webhook_duration_seconds` | `event` | A histogram of how long webhooks took to handle |
| `pullcue_notifications_total` | `kind`, `delivery`, `outcome` | Notifications that PullCue has finished with |
| `pullcue_github_requests_total` | `operation`, `outcome` | Calls to GitHub's API |
| `pullcue_github_request_duration_seconds` | `operation`, `outcome` | A histogram of how long they took |
| `pullcue_github_rate_limit_remaining` | `installation`, `resource` | How many calls an installation of the GitHub App has left, as GitHub last said. There is no value once the time that GitHub gave for the count to start again has passed, until the next call |
| `pullcue_slack_requests_total` | `method`, `outcome` | Calls to Slack's Web API |
| `pullcue_slack_request_duration_seconds` | `method`, `outcome` | A histogram of how long they took |
| `pullcue_slack_socket_connected` | None | 1 while PullCue is connected to Slack, and 0 while it is not |
| `pullcue_store_operations_total` | `operation`, `outcome` | Operations on the data store |
| `pullcue_store_operation_duration_seconds` | `operation`, `outcome` | A histogram of how long they took |
| `pullcue_catchup_last_success_timestamp_seconds` | None | When PullCue last finished asking GitHub what changed, as a Unix time. It asks every 5 minutes. If the GitHub App is installed on several accounts, this is the time of the account that was finished longest ago, and a suspended one does not count. A value of more than an hour and a quarter ago is a problem |
| `pullcue_catchup_notifications_total` | None | Notifications that were sent because PullCue asked GitHub what changed, and not because of a webhook |

The metrics that begin `go_` and `process_` are the usual ones of Prometheus's Go client, such as `process_resident_memory_bytes`.

The labels have these values:

- **`event`** is the name of the GitHub event, such as `pull_request`. It is `other` for an event that PullCue does not use, and for a request without a right signature, which anyone can send.
- **`kind`** is what the notification is about: `reviews_complete`, `changes_requested`, `checks_failed`, `workflow_failed` or `offer` for a person, and `needs_review`, `approved`, `review_again`, `merged` or `closed` for a channel. `offer` is the question whether someone wants notifications about a repository. `changed` is an update of a channel's post that tells nobody anything, and is counted only if it is refused or expires.
- **`delivery`** is `slack`.
- **`operation`** and **`method`** name the call: PullCue's own names for GitHub and the data store, such as `get_pull_request` and `put`, and Slack's for Slack, such as `chat.postMessage`.
- **`installation`** is the number GitHub gives the installation, which ends the address of its settings page on GitHub.
- **`resource`** is `core` for GitHub's REST API and `graphql` for its GraphQL API, because GitHub counts the two apart.
- **`outcome`** depends on the metric:

| Metrics | Outcomes |
|---|---|
| Webhooks | `handled`. `ignored`, for an event or an account that PullCue leaves alone. `failed`, which PullCue makes up for by itself, usually within about 5 minutes. `refused`, for a request that is not a webhook of your GitHub App's, or that PullCue could not read |
| Notifications | `told`. `not_told`, when it was no longer true or wanted, or had been told before. `refused`, when Slack will not take it. `expired`, when it could not be sent for 24 hours |
| Calls to GitHub | `ok`, `not_found`, `rate_limited` or `failed`. `not_found` is often an ordinary answer, such as that someone is not in a team |
| Calls to Slack | `ok`, `rate_limited`. `refused`, when Slack answered with another error, which is ordinary for `views.update`: PullCue tries it before a form is ready for its result, and someone may have closed the form. `failed`, when there was no such answer |
| The data store | `ok`, `not_found`, `conflict` or `failed`. `not_found` is an ordinary answer. So is `conflict`, when another copy or another webhook was quicker |

Two things to know when you write a query:

- **Each copy of PullCue counts what it did itself.** With more than one, add the counts up with `sum`. Every copy has a connection to Slack of its own. Two metrics are about something that the copies share, so do not add those up: use `min by (installation, resource)` for `pullcue_github_rate_limit_remaining`, and `max` for `pullcue_catchup_last_success_timestamp_seconds`.
- **Each count is there from the start, at 0,** and goes back to 0 when PullCue restarts. Once Prometheus has read the counts for the first time, `increase()` and `rate()` therefore see the first failure of each kind too. This is so for PullCue's own metrics whose names end in `_total`. Its histograms appear when there is first something to time. In setup mode there are neither.
