# Configuration

All of PullCue's configuration is environment variables. They come from the process environment, or from two files, `settings.env` and `secrets.env`. PullCue reads them once, when it starts, so a change needs a restart.

## Variables

### Always needed

| Variable | Secret | Purpose |
|---|---|---|
| `PULLCUE_BASE_URL` | No | The address PullCue is served at, such as `https://pullcue.example.com`. The GitHub App's webhook and callback addresses come from it |

### The GitHub App

These five are the block from [Create the GitHub App](github-app.md).

| Variable | Secret | Purpose |
|---|---|---|
| `PULLCUE_GITHUB_APP_ID` | No | The GitHub App's App ID |
| `PULLCUE_GITHUB_CLIENT_ID` | No | The GitHub App's client ID, used when a person links their account |
| `PULLCUE_GITHUB_CLIENT_SECRET` | Yes | The GitHub App's client secret |
| `PULLCUE_GITHUB_PRIVATE_KEY` | Yes | The GitHub App's private key |
| `PULLCUE_GITHUB_WEBHOOK_SECRET` | Yes | Checks that a webhook came from GitHub |

### The Slack App

These two are the block from [Create the Slack App](slack-app.md).

| Variable | Secret | Purpose |
|---|---|---|
| `PULLCUE_SLACK_BOT_TOKEN` | Yes | The bot token, starting `xoxb-` |
| `PULLCUE_SLACK_APP_TOKEN` | Yes | The app-level token, starting `xapp-` |

### Setup

| Variable | Secret | Purpose |
|---|---|---|
| `PULLCUE_SETUP_TOKEN` | Yes | Puts PullCue in setup mode for as long as it is set, and is what the setup page asks for. It must be at least 20 characters long, or PullCue names it and exits. [Remove it](verify.md#1-remove-the-setup-token) to finish the install |
| `PULLCUE_GITHUB_OWNER` | No | The organisation or personal account that will own the GitHub App. Leave it out if an enterprise will own it. Used only by the setup page |

The setup token alone decides the mode. While it is set, PullCue serves the setup page and sends nothing, even when every credential works. Without it, PullCue runs normally, and if a credential is missing or refused it says which and exits. A token set to nothing counts as not set.

### Postgres

Used only when `PULLCUE_STORE_URL` names a Postgres database. PullCue signs in with a password, or on Cloud SQL with IAM login and no password. If one of these is set with another store, PullCue names it and exits.

| Variable | Secret | Purpose |
|---|---|---|
| `PULLCUE_POSTGRES_PASSWORD` | Yes | The password of the user in `PULLCUE_STORE_URL`. It never goes in the address: PullCue refuses an address that has a password in it |
| `PULLCUE_POSTGRES_AUTH` | No | How PullCue signs in. `password` is the default. With `google-iam` it signs in to Cloud SQL as a Google service account. Each new connection signs in with an access token from Google. PullCue asks for a new token when the one it has is about to end. See [IAM login on Cloud SQL](#iam-login-on-cloud-sql) |
| `PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE` | No | The path of a Google credentials file, for `google-iam` off Google Cloud. The file itself is a secret. Unset, Google's standard discovery is used |

### Optional

| Variable | Default | Purpose |
|---|---|---|
| `PULLCUE_GITHUB_HOST` | github.com | Your server's hostname, for GitHub Enterprise Server |
| `PULLCUE_STORE_URL` | `file:pullcue.db` | Where PullCue keeps its data. See [Data](#data) |
| `PULLCUE_FIRESTORE_CREDENTIALS_FILE` | None | The path of a Google credentials file, for a Firestore store off Google Cloud. Unset, Google's standard discovery is used. See [Keep the data in Firestore](datastore-firestore.md#anywhere-else-a-key-file) |
| `PULLCUE_LISTEN_ADDR` | `:8080` | The address and port to listen on |
| `PULLCUE_STATUS_LISTEN_ADDR` | `127.0.0.1:8081` | The address and port of the status page, which has no sign-in. Change it for Docker, and leave it unset on Kubernetes. See [The status page](status-page.md#the-two-ports) |
| `PULLCUE_STATUS_BEHIND_PROXY` | `false` | `true` serves the status page on your address too, with no sign-in. Set it only when something in front of PullCue makes people sign in to see it. See [Behind a sign-in of your own](status-page.md#behind-a-sign-in-of-your-own) |
| `PULLCUE_STATUS_GITHUB_TEAM` | None | Serves the status page on your address too, to the people who sign in with GitHub and are in this team, such as `acme/platform`. `*` lets in everyone in the organisation. It cannot be set while `PULLCUE_STATUS_BEHIND_PROXY` is `true`. See [With a sign-in with GitHub](status-page.md#with-a-sign-in-with-github) |
| `PULLCUE_METRICS_LISTEN_ADDR` | None | The port that serves metrics for Prometheus, such as `:9090`, or an address and port. It asks for no sign-in. Unset, there are none. On Kubernetes, use `metrics.enabled` instead. See [Metrics for Prometheus](metrics.md) |
| `PULLCUE_TLS_CERT_FILE` | None | The path of a certificate. Set it with the key file to serve HTTPS. See [Network access](network.md#https) |
| `PULLCUE_TLS_KEY_FILE` | None | The path of the certificate's key |
| `PULLCUE_REACTIONS_APPROVED` | `white_check_mark` | Emoji that a channel notification's reaction mode adds when a pull request is approved. Names without colons, separated by commas |
| `PULLCUE_REACTIONS_RE_REVIEW` | `arrows_counterclockwise` | The same, when a team's approval was dismissed and it has to review again |
| `PULLCUE_REACTIONS_MERGED` | `tada` | The same, when a pull request is merged |
| `PULLCUE_REACTIONS_CLOSED` | `x` | The same, when a pull request is closed without merging |
| `PULLCUE_ALERTS_TO` | None | Where PullCue posts when something is wrong with the deployment: a Slack channel ID, such as `C0123456789`, or a user ID, such as `U0123456789`, for direct messages. A channel is better, because more than one person sees it. Unset, alerts are off. See [Alerts in Slack](alerts.md) |
| `PULLCUE_LOG_FORMAT` | `text` | `json` writes the log to standard output with one JSON object on each line, for a log system that reads a container's output, such as Google Cloud Logging. Each object has `severity`, `time` and `message`, and the line's other fields. `text` writes lines of text to standard error. For Grafana, see [Logs in Grafana](grafana-logs.md) |
| `PULLCUE_LOG_LEVEL` | `info` | The least severe lines that PullCue logs. `info` logs what it does and what people do with it, and every warning and error. `warn` logs only warnings and errors, and `error` only errors, so either leaves out lines that this guide tells you to look for. `debug` adds a line for every webhook, for every request from Slack and for every notification that someone has turned off. It is there for developing PullCue, and you should not need it |

## Secrets from files

Each secret can be read from a file instead. Add `_FILE` to the variable's name and set it to the file's path:

- `PULLCUE_GITHUB_CLIENT_SECRET_FILE`
- `PULLCUE_GITHUB_PRIVATE_KEY_FILE`
- `PULLCUE_GITHUB_WEBHOOK_SECRET_FILE`
- `PULLCUE_SLACK_BOT_TOKEN_FILE`
- `PULLCUE_SLACK_APP_TOKEN_FILE`
- `PULLCUE_SETUP_TOKEN_FILE`
- `PULLCUE_POSTGRES_PASSWORD_FILE`

The file holds the value alone, and one newline at the end is ignored. Setting both a variable and its `_FILE` form is an error.

## The private key

PullCue accepts the private key in three forms:

- The `.pem` text as GitHub issued it.
- The same text with each line break written as `\n`.
- The `.pem` file base64-encoded on one line. The setup page gives this form.

## The two files

PullCue looks for `settings.env` and `secrets.env` in its configuration directory and loads them if they are there.

| File | Holds | Handle it as |
|---|---|---|
| `settings.env` | Ordinary settings | Something you can commit and review |
| `secrets.env` | Secrets | Readable only by the user that runs PullCue, and kept out of version control |

- **The configuration directory** is the one PullCue is started in, unless `--config-dir` names another. The package uses `/etc/pullcue`.
- **The format** is one `KEY=value` per line. The value is everything after the first `=`, as written. There are no quotes, no `export` and no variable expansion. Lines starting with `#` are comments.
- **Order of precedence:** the process environment, then `secrets.env`, then `settings.env`.
- **Either file may hold any variable.** The split exists so that the two can be handled differently.
- **An empty value counts as not set.** Variables PullCue does not know are ignored.
- **Relative paths.** A path in a `_FILE` variable, `PULLCUE_TLS_CERT_FILE`, `PULLCUE_TLS_KEY_FILE`, `PULLCUE_FIRESTORE_CREDENTIALS_FILE` or `PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE` is relative to the configuration directory. A path in `PULLCUE_STORE_URL` is relative to the directory PullCue is started in.

On Kubernetes there are usually no files, and everything comes from the environment.

## Data

PullCue keeps a small amount of data: account links, each person's notification settings, the notifications set up in channels, and a record of open pull requests, the notifications waiting and sent for them, the [alerts](alerts.md) posted, and for 30 days the name of any account that PullCue uninstalled itself from because it does not own the GitHub App. During setup it also keeps [what was done on the setup page](datastore.md#what-the-setup-page-keeps). It keeps no credentials there. [Choose a data store](datastore.md) compares the two stores.

| Store | `PULLCUE_STORE_URL` | Notes |
|---|---|---|
| A built-in file | `file:pullcue.db`, the default | One copy of PullCue only, with a disk that outlives it. On Kubernetes it needs a PersistentVolumeClaim (PVC), which the Helm chart creates. See [Keep the data in the built-in file](datastore-file.md) |
| Cloud Firestore | `firestore://<project>`, or `firestore://<project>/<database>` for a database with a name of its own | Allows more than one copy of PullCue. Credentials are found the standard Google Cloud way, so on Google Cloud no secret is needed. See [Keep the data in Firestore](datastore-firestore.md) |
| Postgres 15 or later | `postgres://<user>@<host>:<port>/<database>`. `postgresql://` works too, and the port is 5432 if you leave it out | Allows more than one copy of PullCue. PullCue signs in with a password, or with [IAM login on Cloud SQL](#iam-login-on-cloud-sql). See [The address of a Postgres database](#the-address-of-a-postgres-database) |

### The address of a Postgres database

PullCue keeps its data in one table, `pullcue_records`, and creates it when it starts if the user has the right to create tables. The database must have the encoding UTF8.

Write `%40` for an `@` in the user's name. After a `?`, the address can have these parameters, separated by `&`. PullCue refuses an address with any other:

| Parameter | Purpose |
|---|---|
| `sslmode` | How the connection is encrypted. `verify-full` encrypts it, and checks the server's certificate and that the certificate has the host's name. `verify-ca` leaves out the check of the name if `sslrootcert` is set, and checks the same as `verify-full` if it is not. `require` checks nothing if `sslrootcert` is not set, and the same as `verify-ca` if it is. `disable` turns encryption off. If you leave `sslmode` out, the connection is encrypted only if the server offers it. PullCue logs a warning when a connection to another machine is not encrypted |
| `sslrootcert` | The path of the certificate of the CA that signed the server's certificate. If you leave it out, `verify-full` and `verify-ca` accept only a certificate from a CA that the system trusts |
| `sslcert`, `sslkey` | The paths of a client certificate and its key, for a server that asks for one |
| `connect_timeout` | How many seconds opening a connection can take, with the sign-in. The default is 15. If the server does not take the connection within 5, PullCue gives up sooner. With `google-iam`, getting a token can take as long again |
| `options` | Settings for the connection, such as `-csearch_path%3Dapps`, which keeps the table in the schema `apps`. Write `%3D` for an `=` and `%20` for a space |
| `application_name` | The name that Postgres shows for PullCue's connections |

PullCue does not use Postgres's own environment variables, such as `PGHOST` and `PGPASSWORD`, and refuses to open the database while one of them has a value.

### IAM login on Cloud SQL

With `PULLCUE_POSTGRES_AUTH=google-iam`, PullCue signs in to the instance as a Google service account, and needs no password and no proxy.

- **The instance** has the flag `cloudsql.iam_authentication` turned on.
- **The service account** is a database user of the instance, of the type `cloud_iam_service_account`, and has the role `roles/cloudsql.instanceUser`.
- **The user in the address** is the service account's email address without `.gserviceaccount.com`, such as `pullcue%40my-project.iam`.
- **The server's certificate must be checked**, because PullCue sends the server a token that can sign in as the service account. The address needs `sslmode=verify-ca` or `sslmode=verify-full`, and `sslrootcert` with the path of the instance's CA certificate. PullCue refuses an address with which the certificate would not be checked.
- **The credentials** are those of the machine on Google Cloud. A VM needs the access scope `cloud-platform`. Anywhere else, `PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE` names a credentials file.

For `verify-full`, the host is the instance's `dnsName` as `gcloud sql instances describe` prints it, with the dot at its end.

### More than one copy

One copy of PullCue is enough for any size of organisation. After a restart, PullCue [catches up on what it missed](maintenance.md#stopping-and-restarting).

To have no gap at all during a restart, run two or more copies with a store that allows it. The copies need no coordination, and only one of them sends each notification. Their clocks must agree to within a minute, which they do on machines that set their clocks over the network. On Kubernetes, set these in `values.yaml`, with the address under the `settings` that is there:

```yaml
settings:
  PULLCUE_STORE_URL: firestore://my-project
persistence:
  enabled: false
replicaCount: 2
```

Two limits apply:

- **Run one copy during setup.** Setup mode keeps the new credentials of the GitHub App and the Slack App in memory until you save them, so the setup page must reach the same copy each time.
- **At most 10 copies.** Each copy opens its own connection to Slack, and Slack allows one Slack App 10 connections at a time.

## Helm values

| Value | Default | Purpose |
|---|---|---|
| `baseURL` | None. Required | Sets `PULLCUE_BASE_URL`. The ingress host comes from it |
| `github.owner` | None | Sets `PULLCUE_GITHUB_OWNER`, for setup |
| `github.host` | None | Sets `PULLCUE_GITHUB_HOST`, for GitHub Enterprise Server |
| `secretNames` | `pullcue-setup`, `pullcue-github`, `pullcue-slack` | Secrets whose keys become environment variables. One that does not exist is skipped |
| `settings` | Empty | Any other variable from this page, as `NAME: value`. `PULLCUE_STATUS_GITHUB_TEAM` here also changes what the Ingress routes |
| `image.registry` | None | A registry to use in place of the one in `image.repository`, such as a mirror's `registry.example.com`, which gives `registry.example.com/pullcue/pullcue`. It can include a path |
| `image.repository` | `ghcr.io/pullcue/pullcue` | The image. If your mirror has it under another path, set the whole of it here, and leave `image.registry` out |
| `image.tag` | The chart's version | The image's tag |
| `image.digest` | None | Pins the image to a digest, such as `sha256:...`, and the tag is then not used. Change it at every upgrade, or the new chart runs the old image |
| `replicaCount` | `1` | Copies of PullCue. More than one needs a store that allows it |
| `persistence.enabled` | `true` | A volume for the built-in data file. Without it the file cannot be written, so set `false` only with another store. Changing it to `false` deletes the volume claim, and `pullcue.db` with it, so [copy the data](datastore-firestore.md#5-copy-the-data) first |
| `persistence.size` | `1Gi` | The volume's size |
| `persistence.storageClass` | The cluster's default | The volume's storage class |
| `ingress.enabled` | `false` | Create an Ingress routing `/github/` and `/setup`, and `/status` too when `settings` has `PULLCUE_STATUS_GITHUB_TEAM`. See [The status page at your address](kubernetes.md#the-status-page-at-your-address) |
| `ingress.className` | None | The ingress class |
| `ingress.annotations` | Empty | Annotations for the Ingress, such as a cert-manager issuer |
| `ingress.tls.secretName` | None | The TLS Secret the ingress serves |
| `tls.secretName` | None | A TLS Secret for PullCue to serve HTTPS itself, inside the cluster |
| `metrics.enabled` | `false` | Serve metrics for Prometheus. Sets `PULLCUE_METRICS_LISTEN_ADDR`, and adds a port named `metrics` to the pod and the Service. The Ingress does not route to it. See [Metrics for Prometheus](metrics.md) |
| `metrics.port` | `9090` | The number of that port. It cannot be 8080 or 8081, which PullCue uses |
| `deploymentAnnotations` | Empty | Annotations for the Deployment |
| `podAnnotations` | Empty | Annotations for the pod |
| `podLabels` | Empty | Extra labels for the pod. The install fails if they include `app.kubernetes.io/name` or `app.kubernetes.io/instance`, by which the Deployment and the Service find the pod |
| `serviceAccount.create` | `true` | Create a service account for the pod. Set `false` to use one that already exists. Changing it to `false` deletes the one the chart created |
| `serviceAccount.name` | The release's name | The name of the service account, whether the chart creates it or not |
| `serviceAccount.annotations` | Empty | Annotations for the service account, such as a cloud identity for Firestore. They are added only to one the chart creates |
| `resources` | Requests of `10m` CPU and `64Mi` memory, and a memory limit of `512Mi` | The container's resources. The memory limit leaves room for many large webhooks arriving at once. There is no CPU limit. Your values are merged with these, so a memory request above `512Mi` needs a larger limit too. `limits: null` removes the limit |
| `nodeSelector` | Empty | Labels a node must have for the pod to run on it |
| `tolerations` | Empty | Taints of nodes that the pod tolerates |
| `podSecurityContext` | Runs as the user and group `65532`, never as root, with the `RuntimeDefault` seccomp profile. The volume gets the group `65532` | The pod's security settings. Your values are merged with these, and `null` removes one, such as `runAsUser: null` |
| `securityContext` | No privilege escalation, a read-only root file system and no capabilities | The container's security settings, merged in the same way. With the defaults of both, the pod passes Kubernetes' restricted Pod Security Standard |
| `extraVolumes`, `extraVolumeMounts` | Empty | Extra volumes, for secrets mounted as files |
