# Keep the data in Postgres

PullCue keeps its data in [one file](datastore-file.md), `pullcue.db`, unless you tell it otherwise. This page shows how to keep the data in a Postgres database that you run, on your own server or at a cloud provider. With Postgres, PullCue needs no volume, and you can run [more than one copy](configuration.md#more-than-one-copy) of it.

Most installs do not need Postgres, and [Choose a data store](datastore.md) says when it is worth having. You can set it up when you install PullCue, or move to it at any time later.

## The steps

1. Create a database, and a user for PullCue.
2. Create PullCue's table, or allow PullCue to create it.
3. Give PullCue a setup token, the database's address and a way to sign in.
4. Restart PullCue in setup mode, and check on its setup page that it can use the database.
5. Copy the data from the file to the database.
6. Remove the setup token, which takes PullCue out of setup mode. It then works from Postgres.

**If PullCue is already working,** follow all six. Step 5 copies its data, so that nobody has to link their account or add a channel notification again, and step 6 starts PullCue on the copy.

PullCue is out of action from step 4 until step 6 is done, or from step 3 if it restarts during that step. It sends no notifications in that time, and `/pullcue` does not answer. When it starts work again, it asks GitHub what changed and sends the notifications that are still due. Anything that happened more than 30 minutes earlier [comes in one list](maintenance.md#stopping-and-restarting), so do steps 3 to 6 in one sitting, to keep the stop short. Notifications that were still waiting to be sent are copied with the rest of the data, and are dropped once they have waited 24 hours. IAM login on a Compute Engine VM can also stop PullCue for a minute or two in step 1.

**If your data is in Firestore,** first [move it back to the built-in file](datastore-firestore.md#moving-back-to-the-built-in-file), and then follow this page.

**If you are installing PullCue,** there is no data to move, so steps 1 to 4 are enough. Do them straight after you deploy PullCue, before you create the GitHub App and the Slack App, because the setup page keeps its record of the two in the data store, and a record made in the file is not in Postgres. On Kubernetes, start from [If you chose Firestore or Postgres](kubernetes.md#if-you-chose-firestore-or-postgres) instead, which sets Postgres up before the chart is installed.

## Before you start

**Check that PullCue is version 0.2.0 or later.** Earlier ones cannot use Postgres. The [status page](status-page.md) shows the version. If yours is older, [upgrade it](maintenance.md#upgrading) first.

**Choose how PullCue signs in.** Steps 1 to 3 differ for each way:

| Way to sign in | Choose it for |
|---|---|
| A password | Any Postgres server, Cloud SQL included |
| IAM login | An instance of Google Cloud SQL. PullCue signs in as a Google service account, so there is no password to keep or to change |
| The Cloud SQL Auth Proxy | A Cloud SQL instance that accepts only Google's connectors, or one that you already reach through the proxy |

**Check that the server suits PullCue:**

- **It runs Postgres 15 or later,** and PullCue's database has the encoding UTF8.
- **The address leads to the primary.** PullCue reads what it has just written, so it does not work with a read replica, or with an address that sends reads to one.
- **PullCue connects to Postgres directly,** and not through a connection pooler such as PgBouncer. Each copy of PullCue opens at most 4 connections.
- **A write that Postgres has confirmed is kept.** PullCue's data says what it has already sent, so if the database loses the last writes, PullCue can send some messages a second time. That can happen when `synchronous_commit` is off, after a failover to a standby with asynchronous replication, and after you restore a backup.

Each PullCue needs a table of its own. If you run two, for example one for testing, give each its own database.

You also need someone who can create databases and users on the server, and `psql` or another client to run SQL with. The names on this page are examples, so put your own in their place: `db.example.com` is the server, `pullcue` is both the database and PullCue's user, and `my-project` and `my-instance` are a Google Cloud project and its Cloud SQL instance.

## 1. Create the database and the user

<!-- tabs -->

### On any Postgres server

Sign in to the server as a user who can create databases, and run:

```sql
CREATE USER pullcue;
CREATE DATABASE pullcue TEMPLATE template0 ENCODING 'UTF8';
```

Then give the user a password. In `psql`, this command asks for one:

```
\password pullcue
```

`openssl rand -hex 32` makes a suitable one. Keep it for step 3.

### On Cloud SQL, with IAM login

PullCue signs in as a Google service account, and Cloud SQL has a database user of the same name. These steps are also the ones for the Cloud SQL Auth Proxy.

You need the `gcloud` command, signed in as someone who can change the instance, create service accounts and grant roles in the project. Tell it which project the commands are for:

```sh
gcloud config set project my-project
```

**Turn on IAM login for the instance.** It is a database flag, `cloudsql.iam_authentication`. First see which flags the instance has:

```sh
gcloud sql instances describe my-instance --format='yaml(settings.databaseFlags)'
```

**The next command replaces every flag that is set on the instance.** If the first one listed others, add them after this one, separated by commas, or they are removed. Turning this flag on does not restart the instance:

```sh
gcloud sql instances patch my-instance \
  --database-flags=cloudsql.iam_authentication=on
```

**Create the service account, and allow it to sign in.** If PullCue has a service account in this project already, use that one and leave out the first command. The role lets the service account sign in to the instances where it is a database user:

```sh
gcloud iam service-accounts create pullcue --display-name=PullCue

gcloud projects add-iam-policy-binding my-project \
  --member=serviceAccount:pullcue@my-project.iam.gserviceaccount.com \
  --role=roles/cloudsql.instanceUser
```

**Create the database and the database user.** The user's name is the service account's email address without `.gserviceaccount.com`:

```sh
gcloud sql databases create pullcue --instance=my-instance

gcloud sql users create pullcue@my-project.iam \
  --instance=my-instance --type=cloud_iam_service_account
```

**Let PullCue act as the service account,** in the way that fits where it runs. Outside Google Cloud, a key file does that, and step 3 covers it.

<!-- tabs -->
- **Package, tarball or container.** A Compute Engine VM acts as the service account that it runs as. If that is another one, change it. Google allows that only while the VM is stopped, which stops PullCue too.

  **If people and GitHub reach PullCue at the VM's own external IP address, reserve that address first.** Otherwise the VM has a new one when it starts again, and PullCue's DNS record leads nowhere. Google says [how to make the address static](https://cloud.google.com/compute/docs/ip-addresses/configure-static-external-ip-address). Then run:

  ```sh
  gcloud compute instances stop my-vm --zone=europe-west2-a
  gcloud compute instances set-service-account my-vm --zone=europe-west2-a \
    --service-account=pullcue@my-project.iam.gserviceaccount.com \
    --scopes=cloud-platform
  gcloud compute instances start my-vm --zone=europe-west2-a
  ```

- **Kubernetes.** On GKE, which is Google Kubernetes Engine, Workload Identity lets PullCue's pod act as the service account without a key. This command lets the Kubernetes service account `pullcue`, in the namespace `pullcue`, act as the Google one. Google can take a minute or two to apply it:

  ```sh
  gcloud iam service-accounts add-iam-policy-binding \
    pullcue@my-project.iam.gserviceaccount.com \
    --role=roles/iam.workloadIdentityUser \
    --member="serviceAccount:my-project.svc.id.goog[pullcue/pullcue]"
  ```

  [The Firestore page](datastore-firestore.md#on-gke-with-workload-identity) says what to change if your names are different, or if the cluster does not have Workload Identity yet.

<!-- /tabs -->

<!-- /tabs -->

## 2. Create the table, or let PullCue create it

PullCue keeps everything in one table, `pullcue_records`. It can create the table itself, or you can create it and give PullCue only the right to use it.

Either way, run the SQL below in the new database, and not in the one that your client opens first. In `psql`, `\c pullcue` changes to it. Run it as the user who created the database. On Cloud SQL, that is the built-in user `postgres`: sign in with it to Cloud SQL Studio in the Google Cloud console, or with `psql` from a machine that can reach the instance. If you do not have its password, `gcloud sql users set-password postgres --instance=my-instance --prompt-for-password` sets a new one. Ask first who else uses it, because everything else that signs in as `postgres` stops working until it has the new password.

**With IAM login or the Auth Proxy,** write PullCue's user as `"pullcue@my-project.iam"` in place of `pullcue` at the end of each `GRANT`. The double quotes are needed.

### Let PullCue create it

Give PullCue the right to create tables in the database:

```sql
GRANT CREATE ON SCHEMA public TO pullcue;
```

PullCue creates the table when it first opens the database, in step 4.

PullCue's user then owns the table. On Cloud SQL, `postgres` cannot read or change it until you allow that, which you need if you ever want to empty the table or back it up as `postgres`:

```sql
GRANT "pullcue@my-project.iam" TO postgres;
```

### Create it yourself

Create the table with this statement, and give PullCue the right to read, add, change and delete its rows:

```sql
CREATE TABLE IF NOT EXISTS pullcue_records (
    key     text COLLATE "C" PRIMARY KEY,
    value   text NOT NULL,
    version uuid NOT NULL,
    expires timestamptz
);
```

```sql
GRANT SELECT, INSERT, UPDATE, DELETE ON pullcue_records TO pullcue;
```

PullCue needs no other rights. It checks the table each time it starts, and says what is wrong if a column, the primary key or the collation is different.

## 3. Give PullCue a setup token, the address and the sign-in

**Set the setup token before anything else in this step.** `PULLCUE_SETUP_TOKEN` puts PullCue in setup mode the next time it starts. Without it, PullCue would start work on the empty database if it restarted for any reason once it has the address.

These commands make a random token. On a new install PullCue has one already, so leave this out. If a secret manager writes your `secrets.env`, set the token in the manager instead, because a line that you add to the file yourself is overwritten.

<!-- tabs -->
- **Package.** Run:

  ```sh
  echo "PULLCUE_SETUP_TOKEN=$(openssl rand -hex 32)" | sudo tee -a /etc/pullcue/secrets.env > /dev/null
  ```

- **Tarball or container.** In the directory that holds `secrets.env`:

  ```sh
  echo "PULLCUE_SETUP_TOKEN=$(openssl rand -hex 32)" >> secrets.env
  ```

- **Kubernetes.** Create the token's Secret:

  ```sh
  kubectl -n pullcue create secret generic pullcue-setup \
    --from-literal=PULLCUE_SETUP_TOKEN="$(openssl rand -hex 32)"
  ```

  **If you use [Doppler](secrets-doppler.md#remove-the-setup-token), or set `secretNames` yourself,** check that `pullcue-setup` is in that list in `values.yaml`. You may have removed it at the end of the install, and without it PullCue does not see the token.

<!-- /tabs -->

**Then give PullCue the address and the sign-in.** PullCue reads the address from `PULLCUE_STORE_URL`. Follow the section for the way you chose:

<!-- tabs -->

### With a password

The address has this form:

```
postgres://pullcue@db.example.com:5432/pullcue?sslmode=verify-full&sslrootcert=/etc/pullcue/postgres-ca.pem
```

- **The first part** is the user, the server, the port and the database. The password is not in it, and PullCue refuses an address that has one.
- **`sslmode=verify-full`** encrypts the connection and checks the server's certificate, with the name in it. If the certificate does not have the server's name, use `verify-ca`, which leaves out the check of the name. If the server is on the same machine and has no certificate, use `sslmode=disable`, and no `sslrootcert`.
- **`sslrootcert`** is the path of a file with the certificate of the authority (CA) that signed the server's certificate. Whoever runs the server can give you the file, and a cloud provider offers it as a download. Save it as `postgres-ca.pem`. If the server's certificate is from a public authority, which the system trusts already, leave `sslrootcert` out.

[The address of a Postgres database](configuration.md#the-address-of-a-postgres-database) has the other parameters. For a Cloud SQL instance, the [next section](#with-iam-login-on-cloud-sql) shows how to get the host and the certificate.

The password goes in `PULLCUE_POSTGRES_PASSWORD`, which is a secret. If a secret manager holds PullCue's secrets, leave out the part about it below, and add it there after you have set the address. PullCue does not start if it has the password and no Postgres address. On Kubernetes, that means after the `helm upgrade` in step 4, because some secret managers restart PullCue as soon as a secret changes.

<!-- tabs -->
- **Package.** Copy the certificate into `/etc/pullcue` and add the address to `settings.env`:

  ```sh
  sudo install -m 644 postgres-ca.pem /etc/pullcue/postgres-ca.pem
  echo 'PULLCUE_STORE_URL=postgres://pullcue@db.example.com:5432/pullcue?sslmode=verify-full&sslrootcert=/etc/pullcue/postgres-ca.pem' \
    | sudo tee -a /etc/pullcue/settings.env > /dev/null
  ```

  Then open `/etc/pullcue/secrets.env` in an editor, with `sudoedit`, and add the line `PULLCUE_POSTGRES_PASSWORD=` followed by the password.

- **Tarball.** Put the certificate where PullCue's user can read it. Add the address to `settings.env` as `PULLCUE_STORE_URL=postgres://...`, with the full path of the certificate in `sslrootcert`. Add `PULLCUE_POSTGRES_PASSWORD=` followed by the password to `secrets.env`.

- **Container.** Move the certificate to the directory that holds `settings.env`, on the machine that runs Docker, and run these commands there. The address has the path that the file will have inside the container:

  ```sh
  chmod 644 postgres-ca.pem
  echo 'PULLCUE_STORE_URL=postgres://pullcue@db.example.com:5432/pullcue?sslmode=verify-full&sslrootcert=/etc/pullcue/postgres-ca.pem' \
    >> settings.env
  ```

  Then add the line `PULLCUE_POSTGRES_PASSWORD=` followed by the password to `secrets.env`, in an editor. The container gets the certificate in step 4, where you re-create the container with one more option.

- **Kubernetes.** Write the line `PULLCUE_POSTGRES_PASSWORD=` followed by the password to a file, `postgres.env`. Put the password in a Secret and the certificate, which is not secret, in a ConfigMap:

  ```sh
  kubectl -n pullcue create secret generic pullcue-postgres --from-env-file=postgres.env
  rm postgres.env

  kubectl -n pullcue create configmap pullcue-postgres-ca \
    --from-file=ca.pem=postgres-ca.pem
  ```

  Add this to `values.yaml`. It gives PullCue the address and the password, and mounts the certificate in its pod:

  ```yaml
  settings:
    PULLCUE_STORE_URL: postgres://pullcue@db.example.com:5432/pullcue?sslmode=verify-full&sslrootcert=/etc/pullcue/postgres/ca.pem
  secretNames:
    - pullcue-setup
    - pullcue-github
    - pullcue-slack
    - pullcue-postgres
  extraVolumes:
    - name: postgres-ca
      configMap:
        name: pullcue-postgres-ca
  extraVolumeMounts:
    - name: postgres-ca
      mountPath: /etc/pullcue/postgres
      readOnly: true
  ```

  If `values.yaml` already has one of these sections, add the lines to that section, because Helm keeps only the last of two sections with the same name, and gives no error. If you set `secretNames` before, keep your own list and add `pullcue-postgres` to it.

<!-- /tabs -->

### With IAM login on Cloud SQL

PullCue connects to the instance on port 5432, with no proxy in between. It asks Google for a token that lasts about an hour, and signs in with it.

**Get the instance's host and certificate.** This command shows the instance's addresses, its DNS names and the kind of CA that signed its certificate:

```sh
gcloud sql instances describe my-instance \
  --format='yaml(ipAddresses,dnsName,dnsNames,settings.ipConfiguration.serverCaMode)'
```

This one saves the CA's certificate, which is not secret:

```sh
gcloud sql instances describe my-instance \
  --format='value(serverCaCert.cert)' > postgres-ca.pem
```

**Write the address.** PullCue sends a Google token to the server, so it insists on checking the server's certificate first. What it can check depends on how you reach the instance:

| The instance | Host in the address | `sslmode` |
|---|---|---|
| You reach it at its private or its public IP address, and the CA mode is `GOOGLE_MANAGED_INTERNAL_CA`, the default | The IP address | `verify-ca` |
| You reach it through Private Service Connect, or its CA mode is another one | The DNS name, with the dot at its end | `verify-full` |

In what `gcloud` prints, the private IP address has the type `PRIVATE` and the public one `PRIMARY`. The type `OUTGOING` is for connections that the instance makes, so do not use that address. The instance accepts connections to its public address only from its [authorised networks](https://cloud.google.com/sql/docs/postgres/configure-ip), so add the address that PullCue's connections come from. On GKE, the private address needs a cluster that is VPC-native and in the same network as the instance.

The user is the database user from step 1, with `%40` in place of the `@`. These are examples of the two:

```
postgres://pullcue%40my-project.iam@10.20.0.5/pullcue?sslmode=verify-ca&sslrootcert=/etc/pullcue/postgres-ca.pem

postgres://pullcue%40my-project.iam@1a23b4cd5e67.1a2b345c6d27.europe-west2.sql.goog./pullcue?sslmode=verify-full&sslrootcert=/etc/pullcue/postgres-ca.pem
```

Copy the DNS name as `gcloud` prints it. If `dnsNames` lists several, take the one with the `dnsScope` `INSTANCE` and the `connectionType` that fits how you reach the instance. Cloud SQL writes the name in the certificate with the dot at its end, and the two have to be the same. PullCue also has to be able to look the name up. If there is no DNS record for it, [add one](https://cloud.google.com/sql/docs/postgres/configure-ssl-instance#enable-server-id-verify) that leads to the instance.

**Give PullCue the address and the certificate:**

<!-- tabs -->
- **Package, tarball or container.** Put `postgres-ca.pem` in place and add the address to `settings.env`, in the same way as [with a password](#with-a-password), but without setting `PULLCUE_POSTGRES_PASSWORD`. Add this line to `settings.env` as well:

  ```
  PULLCUE_POSTGRES_AUTH=google-iam
  ```

- **Kubernetes.** Put the certificate in a ConfigMap:

  ```sh
  kubectl -n pullcue create configmap pullcue-postgres-ca \
    --from-file=ca.pem=postgres-ca.pem
  ```

  Add this to `values.yaml`, with your own address. The annotation names the Google service account that the pod acts as. If the file already has one of these sections, add the lines to that section, because Helm keeps only the last of two sections with the same name, and gives no error:

  ```yaml
  settings:
    PULLCUE_STORE_URL: postgres://pullcue%40my-project.iam@10.20.0.5/pullcue?sslmode=verify-ca&sslrootcert=/etc/pullcue/postgres/ca.pem
    PULLCUE_POSTGRES_AUTH: google-iam
  serviceAccount:
    annotations:
      iam.gke.io/gcp-service-account: pullcue@my-project.iam.gserviceaccount.com
  extraVolumes:
    - name: postgres-ca
      configMap:
        name: pullcue-postgres-ca
  extraVolumeMounts:
    - name: postgres-ca
      mountPath: /etc/pullcue/postgres
      readOnly: true
  ```

<!-- /tabs -->

**If PullCue runs outside Google Cloud,** it needs a key file for the service account, as well as the address and `PULLCUE_POSTGRES_AUTH`. The Firestore page says how to create the file and where to put it, under [Anywhere else: a key file](datastore-firestore.md#anywhere-else-a-key-file). Give its path in `PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE`, in place of the variable that is named there.

### Through the Cloud SQL Auth Proxy

Google's [Cloud SQL Auth Proxy](https://cloud.google.com/sql/docs/postgres/sql-proxy) signs in to the instance and encrypts the connection, and PullCue connects to the proxy. Google says [how to run it](https://cloud.google.com/sql/docs/postgres/connect-auth-proxy), and what it needs, such as the Cloud SQL Admin API in your project.

The proxy acts as the service account from step 1. Outside Google Cloud, create a [key file](datastore-firestore.md#anywhere-else-a-key-file) and name it in the proxy's option `--credentials-file`. The service account needs one more role for the proxy:

```sh
gcloud projects add-iam-policy-binding my-project \
  --member=serviceAccount:pullcue@my-project.iam.gserviceaccount.com \
  --role=roles/cloudsql.client
```

Start the proxy with the option `--auto-iam-authn`. If the instance has no public IP address, add `--private-ip`, or `--psc` if you reach it through Private Service Connect.

The connection between PullCue and the proxy is not encrypted, so run the two side by side:

- **Package or tarball.** Run the proxy on the same machine.
- **Container.** Create a Docker network, and run PullCue and the proxy as two containers on it. Give the proxy the option `--address 0.0.0.0`. In the address below, put the name of the proxy's container in place of `127.0.0.1`, which in PullCue's container is that container itself. PullCue then logs a warning that the connection is not encrypted.
- **Kubernetes.** Run the proxy in PullCue's pod. PullCue's chart does not add it, but Google's [Cloud SQL Proxy Operator](https://cloud.google.com/sql/docs/postgres/connect-proxy-operator) can. On GKE, the pod also needs the annotation under `serviceAccount` that is [shown for IAM login](#with-iam-login-on-cloud-sql).

Set `PULLCUE_STORE_URL` to the proxy's address, in `settings.env` or under `settings` in `values.yaml`:

```
postgres://pullcue%40my-project.iam@127.0.0.1:5432/pullcue?sslmode=disable
```

PullCue needs no password and no certificate here. Leave `PULLCUE_POSTGRES_AUTH` unset too, because the proxy does the sign-in.

<!-- /tabs -->

## 4. Restart in setup mode and check the database

In setup mode PullCue sends nothing, and its setup page says whether it can use the database. You therefore learn of a wrong address or a missing right before any data is moved.

<!-- tabs -->
- **Package.** Run `sudo systemctl restart pullcue`.
- **Tarball.** Stop PullCue and start it again.
- **Container.** [Re-create the container](container.md#changing-the-configuration-later), because Docker reads `settings.env` and `secrets.env` only when it creates a container. Keep the `-v` option for `/data`, since that volume holds your existing data. If you have a certificate from step 3, add the option `-v "$PWD/postgres-ca.pem:/etc/pullcue/postgres-ca.pem:ro"`, which gives the container the file.
- **Kubernetes.** If you are moving from the built-in file, leave `persistence.enabled` as it is in `values.yaml`. It keeps the volume that holds your existing data. Then apply the values:

  ```sh
  helm upgrade pullcue oci://ghcr.io/pullcue/charts/pullcue \
    --namespace pullcue --values values.yaml
  ```

  **If a secret manager holds the password,** add it there now, and wait until it is in the Secret that PullCue reads.

  Then restart PullCue. The upgrade does not do so if Argo CD or Flux has applied the values already, and a running pod does not see a change to a Secret:

  ```sh
  kubectl -n pullcue rollout restart deployment/pullcue
  ```

<!-- /tabs -->

When PullCue has restarted, open its setup page, such as `https://pullcue.example.com/setup`. It asks for the setup token, which is the value after `PULLCUE_SETUP_TOKEN=` in `secrets.env`. On Kubernetes, this command prints it:

```sh
kubectl -n pullcue get secret pullcue-setup \
  -o jsonpath='{.data.PULLCUE_SETUP_TOKEN}' | base64 --decode; echo
```

If the page answers "not found", PullCue does not have the setup token, and has started work on the empty database. Check where you set the token, and restart PullCue. The copy in step 5 may then stop at a record that PullCue wrote meanwhile, and that step says how to clear it.

Otherwise, the page's section "Data store" says one of three things:

- **"Working", and it names your database.** PullCue has the table, and can read and write it. Go on to step 5.
- **"Working", and it names a file.** PullCue does not have the new `PULLCUE_STORE_URL`. Check where you set it, and restart PullCue.
- **"Cannot be opened".** The page gives the reason, and [Troubleshooting](troubleshooting.md#postgres) says what to do about each reason. If you correct something in the database, loading the page again is enough. If you change PullCue's configuration, restart PullCue. If you cannot solve it, you can [give up the move](#giving-up-the-move).

**On a new install, you have finished with this page.** Carry on with the install, by creating the [GitHub App](github-app.md) and the [Slack App](slack-app.md).

**If PullCue has data to copy, leave it in setup mode until step 6.** Without the setup token, PullCue would start work on the empty database, where nobody's account is linked and no channel has notifications set up. Do not create a GitHub App or a Slack App on the setup page either. Creating one saves a record in the database, which can stop the copy in step 5.

## 5. Copy the data

`pullcue copy-store` copies everything in the file to the database, and leaves the file as it is. Leave PullCue running while you copy. That is safe because, in setup mode with the database's address, PullCue does not use the file.

Run the command for the way you run PullCue, with the address from step 3 after `--to`. Keep the single quotes around it, because the shell gives `?` and `&` a meaning of their own. The command takes the password, or the setting for IAM login, from PullCue's configuration.

<!-- tabs -->
- **Package.** The command runs as the user `pullcue`, which owns `pullcue.db`. `--config-dir` is where it finds `settings.env` and `secrets.env`:

  ```sh
  sudo -u pullcue pullcue copy-store --config-dir /etc/pullcue \
    --from file:/var/lib/pullcue/pullcue.db \
    --to 'postgres://pullcue@db.example.com:5432/pullcue?sslmode=verify-full&sslrootcert=/etc/pullcue/postgres-ca.pem'
  ```

- **Tarball.** In PullCue's directory:

  ```sh
  ./pullcue copy-store --from file:pullcue.db \
    --to 'postgres://pullcue@db.example.com:5432/pullcue?sslmode=verify-full&sslrootcert=/srv/pullcue/postgres-ca.pem'
  ```

- **Container.** This runs the command inside PullCue's container, which has `pullcue.db` and the sign-in from step 3:

  ```sh
  docker exec pullcue \
    pullcue copy-store --from file:pullcue.db \
    --to 'postgres://pullcue@db.example.com:5432/pullcue?sslmode=verify-full&sslrootcert=/etc/pullcue/postgres-ca.pem'
  ```

- **Kubernetes.** This runs the command inside PullCue's pod, which has `pullcue.db` and the sign-in from step 3:

  ```sh
  kubectl -n pullcue exec deployment/pullcue -- \
    pullcue copy-store --from file:pullcue.db \
    --to 'postgres://pullcue@db.example.com:5432/pullcue?sslmode=verify-full&sslrootcert=/etc/pullcue/postgres/ca.pem'
  ```

<!-- /tabs -->

When the copy is done, the command prints how many records it copied, for example:

```
copied 111 records; 1 were already there
```

The one that was there already is a record that PullCue writes when it first opens a database.

**Then run the same command a second time, to check the copy.** The command copies only the records that the database does not have yet. If the first run copied everything, the second run copies nothing and finds every record there:

```
copied 0 records; 112 were already there
```

If you see something else:

- **`copied 0 records; 0 were already there` on the first run.** The file that the command read was empty. Check the path after `--from`.
- **The second run copies some records.** The first run did not finish. Run the command again, until a run copies none.
- **`another PullCue process has this file open`.** PullCue is still using the file, which means that it does not have the new `PULLCUE_STORE_URL`. Go back to step 4.
- **`the destination already holds ... with another value or expiry`.** The database has data of its own that differs from the file's, and the command never overwrites data. This happens when PullCue has run on the database without the setup token, or when an app was created on the setup page after step 4. To start again with an empty table, run `DELETE FROM pullcue_records;` in the database, then run the copy again. If that is refused on Cloud SQL, [allow `postgres` to use the table](#let-pullcue-create-it) first. That also deletes anything people did in PullCue while it ran on the database.

## 6. Remove the setup token

Without the setup token, PullCue leaves setup mode at its next restart and starts work on Postgres. Remove the token only when the second run in step 5 copied 0 records and gave no error, because from then on PullCue works with what is in the database.

Remove the token from where you set it in step 3. If that was a secret manager, delete it there, and not in `secrets.env`.

<!-- tabs -->
- **Package.** Delete the `PULLCUE_SETUP_TOKEN` line from `/etc/pullcue/secrets.env`, then run `sudo systemctl restart pullcue`.
- **Tarball.** Delete the `PULLCUE_SETUP_TOKEN` line from `secrets.env`, then stop PullCue and start it again.
- **Container.** Delete the `PULLCUE_SETUP_TOKEN` line from `secrets.env`, then [re-create the container](container.md#changing-the-configuration-later). PullCue no longer uses the volume at `/data`, so you can leave out its `-v` option. Keep the certificate's `-v` option if you added one.
- **Kubernetes.** PullCue no longer uses its volume, so the upgrade below turns the volume off as well.

  **Turning the volume off deletes `pullcue.db`.** When `persistence.enabled` is `false`, Helm deletes the PersistentVolumeClaim, and the file with it. Do it only if the copy passed its check in step 5.

  In `values.yaml`, set:

  ```yaml
  persistence:
    enabled: false
  ```

  If you added `pullcue-setup` to `secretNames` in step 3, take it out again.

  Then delete the setup token, apply the values and restart PullCue. As in step 4, the upgrade alone may not restart it:

  ```sh
  kubectl -n pullcue delete secret pullcue-setup
  helm upgrade pullcue oci://ghcr.io/pullcue/charts/pullcue \
    --namespace pullcue --values values.yaml
  kubectl -n pullcue rollout restart deployment/pullcue
  ```

<!-- /tabs -->

To check that PullCue works, [read its log](verify.md#2-read-the-log), which has the same lines as after the install. If PullCue cannot use the database, it exits, and the log says why. When the log has those lines, type `/pullcue list` in a channel that has notifications set up, and check that they are all there.

## Giving up the move

Until step 6, all your data is still in `pullcue.db`, so you can return to the file at any time. Do not delete the file or its volume, because it can be the only complete copy of your data.

1. Remove `PULLCUE_STORE_URL` and every variable that starts with `PULLCUE_POSTGRES_`, because PullCue does not start with one of those when its data is in the file. If a secret manager holds the password, remove it there first, and on Kubernetes wait until it is gone from the Secret that PullCue reads. On Kubernetes, take `pullcue-postgres` out of `secretNames` too.
2. Remove the setup token from where you set it in step 3, and restart PullCue:

   <!-- tabs -->
   - **Package or tarball.** Restart PullCue as in step 4.
   - **Container.** [Re-create the container](container.md#changing-the-configuration-later), with the `-v` option for `/data`.
   - **Kubernetes.** Leave `persistence.enabled` as `true`. Run these in this order, which keeps PullCue in setup mode until it has the file again:

     ```sh
     helm upgrade pullcue oci://ghcr.io/pullcue/charts/pullcue \
       --namespace pullcue --values values.yaml
     kubectl -n pullcue delete secret pullcue-setup
     kubectl -n pullcue rollout restart deployment/pullcue
     ```

   <!-- /tabs -->

PullCue then works from the file as before, and [catches up](maintenance.md#stopping-and-restarting) on what it missed.

**Before you try the move again,** empty the database with `DELETE FROM pullcue_records;`. Otherwise it still has the records that PullCue has deleted from the file since the first try.

## Moving back to the built-in file

This is for a PullCue that has worked from Postgres, after step 6. If you have not finished step 6, [give up the move](#giving-up-the-move) instead, because step 1 below deletes the old file.

The same steps move the data from Postgres to the file, with the copy in the other direction. PullCue stays on Postgres, in setup mode, until the copy has been checked.

1. **Give PullCue an empty place for the file.** The copy stops if it finds an old `pullcue.db` whose data differs from the database's.

   <!-- tabs -->
   - **Package.** Delete `/var/lib/pullcue/pullcue.db`, if one is left from before.
   - **Tarball.** Delete `pullcue.db` in PullCue's directory, if one is left from before.
   - **Container.** Run `docker rm -f pullcue`, then `docker volume rm pullcue-data`, which deletes the old file. Docker deletes a volume only when no container uses it, so PullCue is stopped from then until the next step.
   - **Kubernetes.** In `values.yaml`, set `persistence.enabled` to `true`, and `replicaCount` to 1, because only one copy of PullCue can use the file. The `helm upgrade` in the next step then creates the volume.

   <!-- /tabs -->

2. **Restart PullCue in setup mode.** Set a setup token, as at the start of [step 3](#3-give-pullcue-a-setup-token-the-address-and-the-sign-in), and restart as in [step 4](#4-restart-in-setup-mode-and-check-the-database). For a container, the old one is already removed, so run only the `docker run` command, with `-v pullcue-data:/data` in it again.
3. **Copy the data and check the copy,** as in [Copy the data](#5-copy-the-data), with the addresses after `--from` and `--to` swapped.
4. **Start PullCue on the file,** when the second run of the copy has copied 0 records and given no error. Follow the two steps of [Giving up the move](#giving-up-the-move), which remove the address, the sign-in and the setup token. Keep the volume, because it holds your data from here on.

## Backing up

Back the database up as you back up your others. [Backing up](maintenance.md#backing-up) has an example, and says what to do when the certificate of a Cloud SQL instance is rotated.
