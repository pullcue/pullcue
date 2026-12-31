# Keep the data in Firestore

PullCue keeps its data in [one file](datastore-file.md), `pullcue.db`, unless you tell it otherwise. This page shows how to keep the data in Cloud Firestore, a database in your own Google Cloud project. With Firestore, PullCue needs no volume, and you can run [more than one copy](configuration.md#more-than-one-copy) of it.

Most installs do not need Firestore, and [Choose a data store](datastore.md) says when it is worth having. You can set it up when you install PullCue, or move to it at any time later.

## The steps

1. Create the database.
2. Create a service account, which is the identity PullCue uses in Google Cloud.
3. Give PullCue that identity.
4. Restart PullCue in setup mode, and check on its setup page that it can use the database.
5. Copy the data from the file to the database.
6. Remove the setup token, which takes PullCue out of setup mode. It then works from Firestore.

**If PullCue is already working,** follow all six. Step 5 copies its data, so that nobody has to link their account or add a channel notification again, and step 6 starts PullCue on the copy.

PullCue is out of action for part of that time. It keeps working through steps 1 to 3, except on a Compute Engine VM, which step 3 stops for a minute or two. From step 4 until step 6 is done, PullCue sends no notifications and `/pullcue` does not answer. When it starts work again, it asks GitHub what changed and sends the notifications that are still due. Anything that happened more than 30 minutes earlier [comes in one list](maintenance.md#stopping-and-restarting), so do steps 4 to 6 in one sitting, to keep the stop short. Notifications that were still waiting to be sent are copied with the rest of the data, and are dropped once they have waited 24 hours.

**If you are installing PullCue,** there is no data to move, so steps 1 to 4 are enough. Do them straight after you deploy PullCue, before you create the GitHub App and the Slack App, because the setup page keeps its record of the two in the data store, and a record made in the file is not in Firestore. On Kubernetes, start from [If you chose Firestore or Postgres](kubernetes.md#if-you-chose-firestore-or-postgres) instead, which sets Firestore up before the chart is installed.

## Before you start

You need:

- **A Google Cloud project.** The commands on this page use the project ID `my-project`, so put your own in its place. Use a project for PullCue alone if you can, because the role in step 2 lets PullCue read and write every Firestore database in the project. In a project that you share, you can [limit the role to one database](#if-the-project-has-other-databases).
- **The `gcloud` command,** signed in as an owner of that project, or as someone who can create databases and service accounts and grant roles in it.

Tell `gcloud` which project the commands that follow are for:

```sh
gcloud config set project my-project
```

## 1. Create the database

A project has one default database, and can have more, each with a name. The commands below create the default one.

Choose the database's location with care, because it cannot be changed later. The one nearest to where PullCue runs is best. This example uses London, `europe-west2`.

**If the project already has a default database** that something else uses, or that is in Datastore mode, give PullCue a database of its own. Add `--database=pullcue` to the second command below, which names the new database `pullcue`. Google requires billing on the project for a second database. Firestore's free tier covers one database in each project, the first one created, so it does not cover this one.

```sh
gcloud services enable firestore.googleapis.com
gcloud firestore databases create --location=europe-west2
```

Either way the database is in Native mode, which is the mode PullCue needs.

## 2. Create a service account

PullCue signs in to Firestore as a Google service account. These commands create one named `pullcue`, and give it the role `roles/datastore.user`, which lets it read and write data in Firestore and nothing else:

```sh
gcloud iam service-accounts create pullcue --display-name=PullCue

gcloud projects add-iam-policy-binding my-project \
  --member=serviceAccount:pullcue@my-project.iam.gserviceaccount.com \
  --role=roles/datastore.user
```

### If the project has other databases

The role above covers every Firestore database in the project. To limit it to PullCue's own, run this in place of the second command. It is for a database named `pullcue`:

```sh
gcloud projects add-iam-policy-binding my-project \
  --member=serviceAccount:pullcue@my-project.iam.gserviceaccount.com \
  --role=roles/datastore.user \
  --condition='expression=resource.name=="projects/my-project/databases/pullcue",title=pullcue-database'
```

If you have already given PullCue the role for the whole project, run the command above, then take the wider role away:

```sh
gcloud projects remove-iam-policy-binding my-project \
  --member=serviceAccount:pullcue@my-project.iam.gserviceaccount.com \
  --role=roles/datastore.user --condition=None
```

Google can take a few minutes to apply a change of role.

## 3. Give PullCue the identity

PullCue has to prove to Google that it is that service account. How it does so depends on where it runs, so follow one of these three: [on GKE](#on-gke-with-workload-identity), which is Google Kubernetes Engine, [on a Compute Engine VM](#on-a-compute-engine-vm), or [anywhere else](#anywhere-else-a-key-file), with a key file.

<!-- tabs -->

### On GKE, with Workload Identity

<!-- for: Kubernetes -->

Workload Identity lets a pod act as a Google service account without a key. An Autopilot cluster always has it. On a Standard cluster it has to be turned on for the cluster and its node pools, as [Google describes](https://cloud.google.com/kubernetes-engine/docs/how-to/workload-identity). PullCue's pod runs as the Kubernetes service account `pullcue` in the namespace `pullcue`, and this command lets that account act as the Google service account:

```sh
gcloud iam service-accounts add-iam-policy-binding \
  pullcue@my-project.iam.gserviceaccount.com \
  --role=roles/iam.workloadIdentityUser \
  --member="serviceAccount:my-project.svc.id.goog[pullcue/pullcue]"
```

Then name the Google service account in your `values.yaml`:

```yaml
serviceAccount:
  annotations:
    iam.gke.io/gcp-service-account: pullcue@my-project.iam.gserviceaccount.com
```

The Kubernetes service account has the name of the Helm release, unless you set `serviceAccount.name` in `values.yaml`. If yours has another name, or PullCue is in another namespace, use them in the command above, in place of `[pullcue/pullcue]`: the namespace comes first. To use a service account that already exists, set `serviceAccount.create: false` and its name, and annotate it yourself, because the chart changes only an account it created.

Do not run `helm upgrade` yet. Step 4 applies these values together with its own. Google can take a minute or two to apply the first command, so if the setup page in step 4 says "Unable to generate access token", wait and load it again.

### On a Compute Engine VM

A VM acts as the service account it runs as, so make that PullCue's service account. Google allows the change only while the VM is stopped, which stops PullCue too.

**If people and GitHub reach PullCue at the VM's own external IP address, reserve that address first.** Otherwise the VM has a new one when it starts again, and PullCue's DNS record leads nowhere. Google says [how to make the address static](https://cloud.google.com/compute/docs/ip-addresses/configure-static-external-ip-address). Then run:

```sh
gcloud compute instances stop my-vm --zone=europe-west2-a
gcloud compute instances set-service-account my-vm --zone=europe-west2-a \
  --service-account=pullcue@my-project.iam.gserviceaccount.com \
  --scopes=cloud-platform
gcloud compute instances start my-vm --zone=europe-west2-a
```

When the VM is up again, PullCue works as before, with the file, until step 4.

### Anywhere else: a key file

<!-- for: Package, Tarball, Container -->

Outside Google Cloud, PullCue signs in with a key file for the service account. Create one:

```sh
gcloud iam service-accounts keys create pullcue-key.json \
  --iam-account=pullcue@my-project.iam.gserviceaccount.com
```

If Google refuses to create the key, your organisation may not allow service account keys. In that case use Google's Workload Identity Federation, which gives PullCue an identity without a key. This guide does not cover setting it up. It produces a credentials file, and PullCue accepts that file in the variable `PULLCUE_FIRESTORE_CREDENTIALS_FILE`, which the rest of this step sets for a key file.

The key file is a secret. Put it where PullCue can read it, and give PullCue its path in the variable `PULLCUE_FIRESTORE_CREDENTIALS_FILE`, as below for the way you run PullCue.

**Do not restart PullCue or run `helm upgrade` when you have done that.** PullCue does not start if it has a key file and no Firestore address. Step 4 sets the address, in `PULLCUE_STORE_URL`, and restarts PullCue.

<!-- tabs -->
- **Package.** Copy the file into `/etc/pullcue`, readable only by PullCue, and name it in `settings.env`. The name alone is enough, because PullCue looks for it in `/etc/pullcue`.

  ```sh
  sudo install -o pullcue -m 600 pullcue-key.json /etc/pullcue/pullcue-key.json
  echo "PULLCUE_FIRESTORE_CREDENTIALS_FILE=pullcue-key.json" \
    | sudo tee -a /etc/pullcue/settings.env > /dev/null
  ```

  Then delete the `pullcue-key.json` that `gcloud` wrote.

- **Tarball.** Move the file beside `settings.env`, run `chmod 600` on it, and add the line `PULLCUE_FIRESTORE_CREDENTIALS_FILE=pullcue-key.json` to `settings.env`.

- **Container.** Move the file to the directory that holds `settings.env`, on the machine that runs Docker, and run these commands there. PullCue runs in the container as the user 65532, so the first makes that user the file's owner. The second names the file in `settings.env` by the path it will have inside the container:

  ```sh
  sudo chown 65532 pullcue-key.json && sudo chmod 600 pullcue-key.json
  echo "PULLCUE_FIRESTORE_CREDENTIALS_FILE=/etc/pullcue/key.json" >> settings.env
  ```

  The container gets the file in step 4, where you re-create the container with one more option.

- **Kubernetes.** Store the file in a Secret, then delete the file:

  ```sh
  kubectl -n pullcue create secret generic pullcue-firestore-key \
    --from-file=key.json=pullcue-key.json
  ```

  Add this to `values.yaml`. It mounts the Secret in PullCue's pod and gives PullCue the path. If `values.yaml` already has a `settings` section, put the `PULLCUE_FIRESTORE_CREDENTIALS_FILE` line in that section, because Helm keeps only the last `settings` section of a file, and gives no error:

  ```yaml
  settings:
    PULLCUE_FIRESTORE_CREDENTIALS_FILE: /etc/pullcue/firestore/key.json
  extraVolumes:
    - name: firestore-key
      secret:
        secretName: pullcue-firestore-key
  extraVolumeMounts:
    - name: firestore-key
      mountPath: /etc/pullcue/firestore
      readOnly: true
  ```

<!-- /tabs -->

<!-- /tabs -->

## 4. Restart in setup mode and check the database

In setup mode PullCue sends nothing, and its setup page says whether it can use the database. You therefore learn of a wrong address or a missing permission before any data is moved.

PullCue needs two variables for this:

- **`PULLCUE_STORE_URL`** is the database's address: `firestore://` followed by your project ID, such as `firestore://my-project`. If you named the database in step 1, add the name: `firestore://my-project/pullcue`.
- **`PULLCUE_SETUP_TOKEN`** puts PullCue in setup mode, and the setup page asks for it. The commands below make a random one. On a new install PullCue has a token already, so leave out the command that makes one. If a secret manager writes your `secrets.env`, leave that command out too and set the token in the manager, because a line that you add to the file yourself is overwritten.

Set both and restart PullCue, in the way that fits how you run it:

<!-- tabs -->
- **Package.** Run:

  ```sh
  echo "PULLCUE_STORE_URL=firestore://my-project" | sudo tee -a /etc/pullcue/settings.env > /dev/null
  echo "PULLCUE_SETUP_TOKEN=$(openssl rand -hex 32)" | sudo tee -a /etc/pullcue/secrets.env > /dev/null
  sudo systemctl restart pullcue
  ```

- **Tarball.** In the directory that holds `settings.env` and `secrets.env`:

  ```sh
  echo "PULLCUE_STORE_URL=firestore://my-project" >> settings.env
  echo "PULLCUE_SETUP_TOKEN=$(openssl rand -hex 32)" >> secrets.env
  ```

  Then stop PullCue and start it again.

- **Container.** In the directory that holds `settings.env` and `secrets.env`:

  ```sh
  echo "PULLCUE_STORE_URL=firestore://my-project" >> settings.env
  echo "PULLCUE_SETUP_TOKEN=$(openssl rand -hex 32)" >> secrets.env
  ```

  Then [re-create the container](container.md#changing-the-configuration-later), because Docker reads the two files only when it creates a container. Keep the `-v` option for `/data`, since that volume holds your existing data. If you made a key file in step 3, add the option `-v "$PWD/pullcue-key.json:/etc/pullcue/key.json:ro"`, which gives the container the file.

- **Kubernetes.** Create the setup token first, so that PullCue cannot start work on the empty database when it gets the address:

  ```sh
  kubectl -n pullcue create secret generic pullcue-setup \
    --from-literal=PULLCUE_SETUP_TOKEN="$(openssl rand -hex 32)"
  ```

  Add the address to the `settings` section of `values.yaml`, beside any lines already there:

  ```yaml
  settings:
    PULLCUE_STORE_URL: firestore://my-project
  ```

  **Important:** If you are migrating from the built-in file, leave `persistence.enabled` as it is. It keeps the volume that holds your existing data.

  **If you use [Doppler](secrets-doppler.md#remove-the-setup-token), or set `secretNames` yourself:** check that `pullcue-setup` is in that list in `values.yaml`. You may have removed it at the end of the install. Without it, PullCue does not see the setup token, and starts work on the empty database instead of going into setup mode. With Doppler, the list is:

  ```yaml
  secretNames:
    - pullcue-setup
    - pullcue-doppler
  ```

  Apply the values and restart PullCue. The upgrade does not restart it if Argo CD or Flux has applied the values already, and a running pod does not see a new Secret:

  ```sh
  helm upgrade pullcue oci://ghcr.io/pullcue/charts/pullcue \
    --namespace pullcue --values values.yaml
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

- **"Working", and it names your Google Cloud project.** PullCue can read and write the database. Go on to step 5.
- **"Working", and it names a file.** PullCue does not have the new `PULLCUE_STORE_URL`. Check where you set it, and restart PullCue.
- **"Cannot be opened".** The page gives the reason, and [Troubleshooting](troubleshooting.md#firestore) says what to do about each reason. If you correct something in Google Cloud, loading the page again is enough. If you change PullCue's configuration, restart PullCue. If you cannot solve it, you can [give up the move](#giving-up-the-move).

**On a new install, you have finished with this page.** Carry on with the install, by creating the [GitHub App](github-app.md) and the [Slack App](slack-app.md).

**If PullCue has data to copy, leave it in setup mode until step 6.** Without the setup token, PullCue would start work on the empty database, where nobody's account is linked and no channel has notifications set up. Do not create a GitHub App or a Slack App on the setup page either. Creating one saves a record in the database, which can stop the copy in step 5.

## 5. Copy the data

`pullcue copy-store` copies everything in the file to the database, and leaves the file as it is. Leave PullCue running while you copy. That is safe because, in setup mode with the database's address, PullCue does not use the file.

Run the command for the way you run PullCue. If you named the database in step 1, put the address from step 4 after `--to`, such as `firestore://my-project/pullcue`.

<!-- tabs -->
- **Package.** The command runs as the user `pullcue`, which owns `pullcue.db`. `--config-dir` is where it finds `settings.env`, and with it the key file's path if you made a key file:

  ```sh
  sudo -u pullcue pullcue copy-store --config-dir /etc/pullcue \
    --from file:/var/lib/pullcue/pullcue.db --to firestore://my-project
  ```

- **Tarball.** In PullCue's directory:

  ```sh
  ./pullcue copy-store --from file:pullcue.db --to firestore://my-project
  ```

- **Container.** This runs the command inside PullCue's container, which has `pullcue.db` and the identity from step 3:

  ```sh
  docker exec pullcue \
    pullcue copy-store --from file:pullcue.db --to firestore://my-project
  ```

- **Kubernetes.** This runs the command inside PullCue's pod, which has `pullcue.db` and the identity from step 3:

  ```sh
  kubectl -n pullcue exec deployment/pullcue -- \
    pullcue copy-store --from file:pullcue.db --to firestore://my-project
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
- **`the destination already holds ... with another value or expiry`.** The database has data of its own that differs from the file's, and the command never overwrites data. This happens when PullCue has run on the database without the setup token, or when an app was created on the setup page after step 4. To start again with an empty database, delete the collection `records` from it in the Google Cloud console, then run the copy again. That also deletes anything people did in PullCue while it ran on the database.

## 6. Remove the setup token

Without the setup token, PullCue leaves setup mode at its next restart and starts work on Firestore. Remove the token only when the second run in step 5 copied 0 records and gave no error, because from then on PullCue works with what is in the database.

Remove the token from where you set it in step 4. If that was a secret manager, delete it there, and not in `secrets.env`.

<!-- tabs -->
- **Package.** Delete the `PULLCUE_SETUP_TOKEN` line from `/etc/pullcue/secrets.env`, then run `sudo systemctl restart pullcue`.
- **Tarball.** Delete the `PULLCUE_SETUP_TOKEN` line from `secrets.env`, then stop PullCue and start it again.
- **Container.** Delete the `PULLCUE_SETUP_TOKEN` line from `secrets.env`, then [re-create the container](container.md#changing-the-configuration-later). PullCue no longer uses the volume at `/data`, so you can leave out its `-v` option. Keep the key file's `-v` option if you added one.
- **Kubernetes.** PullCue no longer uses its volume, so the upgrade below turns the volume off as well.

  **Turning the volume off deletes `pullcue.db`.** When `persistence.enabled` is `false`, Helm deletes the PersistentVolumeClaim, and the file with it. Do it only if the copy passed its check in step 5.

  In `values.yaml`, set:

  ```yaml
  persistence:
    enabled: false
  ```

  If you added `pullcue-setup` to `secretNames` in step 4, take it out again.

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

1. Remove `PULLCUE_STORE_URL`, and `PULLCUE_FIRESTORE_CREDENTIALS_FILE` if you set it.
2. Remove the setup token from where you set it in step 4, and restart PullCue:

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

**Before you try the move again,** empty the database, by deleting the collection `records` from it in the Google Cloud console. Otherwise it still has the records that PullCue has deleted from the file since the first try.

## Moving back to the built-in file

This is for a PullCue that has worked from Firestore, after step 6. If you have not finished step 6, [give up the move](#giving-up-the-move) instead, because step 1 below deletes the old file.

The same steps move the data from Firestore to the file, with the copy in the other direction. PullCue stays on Firestore, in setup mode, until the copy has been checked.

1. **Give PullCue an empty place for the file.** The copy stops if it finds an old `pullcue.db` whose data differs from the database's.

   <!-- tabs -->
   - **Package.** Delete `/var/lib/pullcue/pullcue.db`, if one is left from before.
   - **Tarball.** Delete `pullcue.db` in PullCue's directory, if one is left from before.
   - **Container.** Run `docker rm -f pullcue`, then `docker volume rm pullcue-data`, which deletes the old file. Docker deletes a volume only when no container uses it, so PullCue is stopped from then until the next step.
   - **Kubernetes.** In `values.yaml`, set `persistence.enabled` to `true`, and `replicaCount` to 1, because only one copy of PullCue can use the file. The `helm upgrade` in the next step then creates the volume.

   <!-- /tabs -->

2. **Restart PullCue in setup mode,** as in [Restart in setup mode and check the database](#4-restart-in-setup-mode-and-check-the-database). `PULLCUE_STORE_URL` is set already, so only the setup token is new. For a container, the old one is already removed, so run only the `docker run` command, with `-v pullcue-data:/data` in it again.
3. **Copy the data and check the copy,** as in [Copy the data](#5-copy-the-data), with the addresses after `--from` and `--to` swapped.
4. **Start PullCue on the file,** when the second run of the copy has copied 0 records and given no error. Follow the two steps of [Giving up the move](#giving-up-the-move), which remove the address and the setup token. Keep the volume, because it holds your data from here on.

## Firestore costs

Google Cloud's Firestore is very cost effective, and includes a free tier that makes it more so. In almost all cases you will not exceed the free tier, and even if you do, it costs cents per day. With one copy of PullCue, the free tier covers about 180 pull requests a day.

Most of what a quiet PullCue uses is reads. It looks every few seconds for notifications that are due, and each copy reads about 16,000 documents a day that way even when nothing happens. With [alerts](alerts.md) on, the check every five minutes adds about 1,200. Asking GitHub every five minutes what changed adds about 1,200 reads and 600 writes a day. For each further account that the GitHub App is installed on, that is about 900 reads and 600 writes more. A pull request adds about 170 reads, 30 writes and 11 deletes from when it is opened to when its records are removed. While Slack takes no messages, each notification that waits is read again every 15 seconds, so a day with a long outage of Slack uses more.

After a stop, each pull request that changed meanwhile costs about as much as a webhook about it.

If you pay full rates, as you do for a second database in a project, a very busy repository of 2,000 pull requests _per day_ would use about 450,000 Firestore operations a day. Google charges per 100,000 operations, and at typical prices that comes to less than $0.20 a day.

These figures are estimates, and prices can differ between locations. Always [check the prices with Google](https://cloud.google.com/firestore/pricing).

## Backing up

Google Cloud does not back up a Firestore database until you ask it to. It can keep daily backups on a schedule that you create, and export the database to Cloud Storage. [Backing up](maintenance.md#backing-up) has the commands.
