# Upgrades and later changes

PullCue reads its configuration when it starts, so nearly every change here ends with a restart. Restarts are safe.

## Stopping and restarting

PullCue does not have to run without a break.

- **It catches up when it starts.** PullCue asks GitHub which pull requests changed while it was stopped, and sends the notifications that are still due. After a stop of a few minutes, they can take 5 minutes more to arrive.
- **It asks again every 5 minutes** while it runs. So if a webhook never arrives, or PullCue could not handle it, the notification comes a few minutes late.
- **After a longer stop it sends one message to each person and channel.** For events from more than 30 minutes before, each person and each channel that missed several things gets them in one list. Posts that are in a channel already are brought up to date. PullCue can hold the list for up to 10 minutes, until it has asked GitHub about everything.
- **It tells how things stand, not all that happened.** A check that failed during the stop and has passed since is not reported. PullCue can also miss a check that failed during the stop, if nobody changed the pull request during the stop or in the 24 hours before it. That happens when someone runs an old check again, or when checks run on a schedule.
- **A restart sends nothing twice.** A notification already sent before the stop is not sent again. Only if PullCue is killed at the moment it sends a message, or Slack's answer is lost, can that one come twice.
- **What was still to be sent is sent afterwards.** PullCue keeps it in its data store. The same is true while Slack takes no messages: PullCue tries again for up to 24 hours, and what is more than 30 minutes old by then comes in one list, as after a longer stop.
- **The limit is 30 days.** A PullCue stopped for longer can miss what changed before that.

## Upgrading

<!-- tabs -->
- **Package.** Install the new package. The service restarts if it is running.

- **Tarball.** Stop PullCue, replace the `pullcue` binary with the one from the new tarball, and start it again. `settings.env`, `secrets.env` and `pullcue.db` stay where they are.

- **Container.** Remove the container and run the new version, as in [Deploy as a container](container.md#changing-the-configuration-later). The data volume is kept.

- **Kubernetes.** Run:

  ```sh
  helm upgrade pullcue oci://ghcr.io/pullcue/charts/pullcue \
    --namespace pullcue --values values.yaml
  ```

  If your `values.yaml` sets `image.tag` or `image.digest`, change it to the new version's first. Otherwise the old version keeps running.

<!-- /tabs -->

**You cannot always go back.** A new version may upgrade the data store, and an earlier version then stops with an error that says so. [Back up](#backing-up) the data store before you upgrade, so that you can restore it if you have to go back.

After an upgrade, look at the [status page](status-page.md#open-the-page). It says if the new release needs something the GitHub App or the Slack App does not yet allow. With [alerts](alerts.md) on, PullCue posts that in Slack too.

## New permissions after an upgrade

A release may need a permission the GitHub App or the Slack App did not have before. The release notes say so. Until the permission is granted, PullCue keeps working with the old set, and the status page names what is missing.

- **GitHub.** GitHub asks the organisation's owners to approve the new permission. An owner opens the request in the organisation's settings and accepts it. For a GitHub App [registered by hand](github-app-manual.md), an owner first adds the permission to its registration.
- **Slack.** Someone who manages the Slack App adds the new scope on its **OAuth & permissions** page and installs the Slack App again. If Slack shows a different bot token afterwards, add the new one to PullCue.

## Rotating credentials

Each rotation follows the same pattern: make the new value, add it to PullCue as you added the original, restart PullCue, then remove the old value.

| Credential | Where to make a new one | Variable |
|---|---|---|
| GitHub private key | The GitHub App's settings, on the **Credentials** page under **Key pairs**. GitHub downloads a `.pem` file | `PULLCUE_GITHUB_PRIVATE_KEY` |
| GitHub client secret | The GitHub App's settings, on the **Credentials** page under **Client secrets** | `PULLCUE_GITHUB_CLIENT_SECRET` |
| GitHub webhook secret | Generate one with `openssl rand -hex 32` and set it in the GitHub App's settings | `PULLCUE_GITHUB_WEBHOOK_SECRET` |
| Slack app-level token | The Slack App's **Basic information** page, under **App-Level Tokens** | `PULLCUE_SLACK_APP_TOKEN` |
| Slack bot token | The Slack App's **OAuth & permissions** page. Revoke its tokens there, then install the Slack App again | `PULLCUE_SLACK_BOT_TOKEN` |

- **The private key and the client secret rotate with no gap.** GitHub accepts the old and the new together until you delete the old one. A new client secret signs everyone out of the [status page](status-page.md#with-a-sign-in-with-github), if they sign in to see it.
- **Encode a new private key** before adding it as a variable: `base64 -w0 < key.pem` on Linux, `base64 -i key.pem` on macOS.
- **The webhook secret has a short gap.** Between changing it in GitHub and restarting PullCue with the same value, PullCue refuses webhooks. It [catches up](#stopping-and-restarting) on them afterwards.
- **Revoking the bot token stops PullCue's messages** until it has the new one. They wait meanwhile, and after more than 30 minutes [they come in one list](#stopping-and-restarting). Do it at a quiet time.

How to add a value is on your store's page: [kubectl](secrets-kubectl.md#replacing-a-block-later), [Doppler](secrets-doppler.md), [env file](secrets-env-file.md), [another secret manager](secrets-other.md).

### The password of a Postgres database

If PullCue [signs in to Postgres with a password](datastore-postgres.md#with-a-password), change it in the database, change `PULLCUE_POSTGRES_PASSWORD` to match, and restart PullCue. Between the first step and the last, PullCue keeps the connections that it has open but cannot open new ones, so do them one right after the other.

### The certificate of a Cloud SQL instance

The certificate that `sslrootcert` names is the one of the instance's certificate authority (CA). These steps are for an instance with a CA of its own, which is the default. About three months before the certificate expires, Google adds a new one to the instance and sends the project's owners an email, and you then rotate it. PullCue needs the new certificate before the rotation, and so does every other program that checks this instance's certificate.

1. Find out whether the instance has the new certificate already. The first command lists its certificates, and the second gives the fingerprint of the one in use. The new one is in the list if one was created later than the one in use:

   ```sh
   gcloud sql ssl server-ca-certs list --instance=my-instance
   gcloud sql instances describe my-instance \
     --format='value(serverCaCert.sha1Fingerprint)'
   ```

2. **Only if there is no new one,** create it. If there is one, this command replaces it, and programs that were given the first one cannot connect after the rotation:

   ```sh
   gcloud sql ssl server-ca-certs create --instance=my-instance
   ```

3. Save the old and the new certificate in one file:

   ```sh
   gcloud sql ssl server-ca-certs list --instance=my-instance \
     --format='value(cert)' > postgres-ca.pem
   ```

4. Put the file in the place of the old one, and restart PullCue, which reads it only when it starts. Give the file to the other programs too. On Kubernetes, that is the ConfigMap `pullcue-postgres-ca`:

   ```sh
   kubectl -n pullcue create configmap pullcue-postgres-ca \
     --from-file=ca.pem=postgres-ca.pem \
     --dry-run=client -o yaml | kubectl apply -f -
   kubectl -n pullcue rollout restart deployment/pullcue
   ```

5. Complete the rotation:

   ```sh
   gcloud sql ssl server-ca-certs rotate --instance=my-instance
   ```

   If a program cannot connect afterwards, `gcloud sql ssl server-ca-certs rollback --instance=my-instance` brings the old certificate back, until it expires.

With a shared CA, PullCue's file stays as it is when the instance's certificate is rotated, which is once a year, because the CA that the file names does not change. [Google's page](https://cloud.google.com/sql/docs/postgres/manage-ssl-instance) says how to rotate that certificate.

## Changing the address

The GitHub App is registered with PullCue's address. To move PullCue to a new one:

1. Set `PULLCUE_BASE_URL`, or `baseURL` in the chart, to the new address.
2. In the GitHub App's settings, change the webhook address to the new address followed by `/github/webhook`, and the callback address to the new address followed by `/github/connect`.
3. Restart PullCue.

The Slack App needs no change.

## More repositories, organisations and workspaces

None of these needs a restart.

- **Repositories.** An owner changes the GitHub App's repository selection in GitHub.
- **Organisations.** A GitHub App owned by an enterprise can be installed on more of its organisations. One owned by one organisation cannot be installed on another.
- **Taking PullCue off an organisation.** If it is still installed on another, PullCue waits 7 days, in case you put the GitHub App back. Then it deletes the account links and the settings of the people who were only in that organisation. Channel notifications for its repositories are kept, and post again if you install the GitHub App there again.
- **Slack workspaces.** On Enterprise Grid, an Org Admin [adds the Slack App to more workspaces](slack-app.md#adding-the-slack-app-to-more-workspaces).

## Transferring the GitHub App

GitHub lets you transfer a GitHub App to another account. PullCue then serves the new owner, and within 5 minutes it uninstalls itself from the old one, because it serves only the account that owns the GitHub App. Install the GitHub App on the new owner's account after the transfer. If the repositories stay with the old account, do not transfer the GitHub App away from it.

## Backing up

PullCue's data is account links, each person's notification settings, the notifications set up in channels, a record of open pull requests, the notifications and alerts waiting and sent, and for 30 days the name of any account that PullCue uninstalled itself from because it does not own the GitHub App. During setup it is also [what was done on the setup page](datastore.md#what-the-setup-page-keeps). It holds no credentials.

- **[The built-in file](datastore-file.md)** is `pullcue.db`. Stop PullCue, copy the file, and start it again. On Kubernetes, snapshot the volume.
- **[Firestore](datastore-firestore.md)** is backed up with Google Cloud's own tools. A backup schedule keeps daily copies inside Firestore, and an export writes the database to a Cloud Storage bucket:

  ```sh
  gcloud firestore backups schedules create --database='(default)' \
    --recurrence=daily --retention=7d
  gcloud firestore export gs://my-bucket/pullcue
  ```

  Name your database in place of `(default)`, and pass `--database` to the export, if it has a name of its own.
- **[Postgres](datastore-postgres.md)** is backed up with the database's own tools, like your other databases. On Cloud SQL, [automated backups](https://cloud.google.com/sql/docs/postgres/backup-recovery/backups) cover it. To back up PullCue's table alone, use `pg_dump`:

  ```sh
  pg_dump --host=db.example.com --username=pullcue --table=pullcue_records \
    --format=custom --file=pullcue.dump pullcue
  ```

  A restored database does not know what PullCue sent after the backup was made, so PullCue can send some of those messages again.

If the data is lost, PullCue still starts. People link their accounts again, subscribe to their repositories again, and set up their channel notifications again.

## Uninstalling

1. **Remove PullCue.**

   <!-- tabs -->
   - **Package.** Remove the `pullcue` package, then delete `/etc/pullcue` and `/var/lib/pullcue`. The package also leaves the `pullcue` user, which `sudo userdel pullcue` deletes.
   - **Tarball.** Stop PullCue, then delete its directory, and the directory named by `--config-dir` if you used one.
   - **Container.** Run `docker rm -f pullcue`, then `docker volume rm pullcue-data`.
   - **Kubernetes.** Run `helm uninstall pullcue --namespace pullcue`, then `kubectl delete namespace pullcue`. This deletes the data volume and the Secrets.

   <!-- /tabs -->

2. **Delete the GitHub App.** In its settings on GitHub, choose **Advanced** and delete it. This also removes it from every repository.
3. **Delete the Slack App.** At the bottom of its **Basic information** page in its settings on Slack.
4. **Remove the secrets** from your secret store.
5. **Delete the Firestore data**, if you used Firestore. The database is in your Google Cloud project, and uninstalling PullCue leaves it there. Delete the database, or the project, and the service account `pullcue`.
6. **Delete the Postgres data**, if you used Postgres. Delete PullCue's database and its user, and on Cloud SQL the service account `pullcue` as well.
