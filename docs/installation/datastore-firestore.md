# Keep the data in Firestore

By default PullCue keeps its data in [one file](datastore-file.md), `pullcue.db`, which only one copy of PullCue can open at a time. Cloud Firestore keeps the same data in a database in your own Google Cloud project instead. PullCue then needs no volume, and you can run more than one copy of it. See [More than one copy](configuration.md#more-than-one-copy).

This step is optional, and you can take it at any time, before setup or long after. [Choose a data store](datastore.md) compares the two stores. If PullCue already has data in the file, copy it across as [Moving from the built-in file](#moving-from-the-built-in-file) describes.

## Before you start

- A Google Cloud project, and its project ID, such as `my-project`. Use a project for PullCue alone if you can. The role in step 2 lets PullCue read and write every Firestore database in its project, so a project of its own keeps both PullCue's data and its access apart from everything else.
- The `gcloud` CLI, signed in as someone who can create a database and a service account in that project, with the project set:

```sh
gcloud config set project my-project
```

## 1. Create the database

```sh
gcloud services enable firestore.googleapis.com
gcloud firestore databases create --location=europe-west2
```

Pick the location nearest to where PullCue runs. It cannot be changed later.

This creates the project's default database, in Native mode, which `gcloud` creates unless told otherwise. PullCue refuses a database in Datastore mode.

If PullCue has to share a project that already has a default database, give PullCue's database a name of its own with `--database=pullcue`, and add the name to the store's address in step 4. Google requires billing on the project to create a database with a name of its own. The service account can still reach the project's other databases.

## 2. Create a service account

PullCue reaches Firestore as a Google service account. It needs the role `roles/datastore.user`, which can read and write the database's documents and nothing else.

```sh
gcloud iam service-accounts create pullcue --display-name=PullCue

gcloud projects add-iam-policy-binding my-project \
  --member=serviceAccount:pullcue@my-project.iam.gserviceaccount.com \
  --role=roles/datastore.user
```

## 3. Give PullCue the identity

PullCue finds Google credentials the standard way. On Google Cloud it uses the identity of what it runs on, so no secret is needed. Anywhere else it uses a key file.

### On GKE, with Workload Identity

Your cluster needs Workload Identity turned on. Let the chart's Kubernetes service account, `pullcue` in the namespace `pullcue`, act as the Google service account:

```sh
gcloud iam service-accounts add-iam-policy-binding \
  pullcue@my-project.iam.gserviceaccount.com \
  --role=roles/iam.workloadIdentityUser \
  --member="serviceAccount:my-project.svc.id.goog[pullcue/pullcue]"
```

Then add this to your `values.yaml`:

```yaml
serviceAccount:
  annotations:
    iam.gke.io/gcp-service-account: pullcue@my-project.iam.gserviceaccount.com
```

### On a Compute Engine VM

Run PullCue's VM as the service account. The VM must be stopped while you change it:

```sh
gcloud compute instances set-service-account my-vm --zone=europe-west2-a \
  --service-account=pullcue@my-project.iam.gserviceaccount.com \
  --scopes=cloud-platform
```

### Anywhere else: a key file

Create a key for the service account:

```sh
gcloud iam service-accounts keys create pullcue-key.json \
  --iam-account=pullcue@my-project.iam.gserviceaccount.com
```

Your organisation may block the creation of service account keys with an organisation policy. There are ways to give PullCue an identity without a key file, but they are outside the scope of this documentation.

The key is a secret. Put it where PullCue can read it, set `PULLCUE_FIRESTORE_CREDENTIALS_FILE` to its path, and delete the downloaded copy.

- **Package.** Put it in the configuration directory, readable only by PullCue, and name it in `settings.env`. A relative path is relative to `/etc/pullcue`.

  ```sh
  sudo install -o pullcue -m 600 pullcue-key.json /etc/pullcue/pullcue-key.json
  echo "PULLCUE_FIRESTORE_CREDENTIALS_FILE=pullcue-key.json" \
    | sudo tee -a /etc/pullcue/settings.env > /dev/null
  ```

- **Tarball.** Put it beside `settings.env`, with `chmod 600`, and add `PULLCUE_FIRESTORE_CREDENTIALS_FILE=pullcue-key.json` to `settings.env`.

- **Container.** The container runs as the user 65532, which must be able to read the file. Mount it read-only, and name it in `settings.env`:

  ```sh
  sudo chown 65532 pullcue-key.json && sudo chmod 600 pullcue-key.json
  echo "PULLCUE_FIRESTORE_CREDENTIALS_FILE=/etc/pullcue/key.json" >> settings.env
  ```

  Then add `-v "$PWD/pullcue-key.json:/etc/pullcue/key.json:ro"` to the `docker run` command.

- **Kubernetes outside Google Cloud.** Store it in a Secret and mount it:

  ```sh
  kubectl -n pullcue create secret generic pullcue-firestore-key \
    --from-file=key.json=pullcue-key.json
  ```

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

## 4. Point PullCue at the database

Set `PULLCUE_STORE_URL` to `firestore://` and the project ID, such as `firestore://my-project`. For a database with a name of its own, add the name: `firestore://my-project/pullcue`.

If PullCue already has data in `pullcue.db`, copy it first, as [Moving from the built-in file](#moving-from-the-built-in-file) describes.

- **Package or tarball.** Add `PULLCUE_STORE_URL=firestore://my-project` to `settings.env`, and restart PullCue.
- **Container.** Add it to `settings.env`, and run the container again as [Changing the configuration later](container.md#changing-the-configuration-later) shows. The volume at `/data` is no longer needed.
- **Kubernetes.** Add it to `values.yaml`, turn off the volume, and upgrade:

  ```yaml
  settings:
    PULLCUE_STORE_URL: firestore://my-project
  persistence:
    enabled: false
  ```

  ```sh
  helm upgrade pullcue oci://ghcr.io/pullcue/charts/pullcue \
    --namespace pullcue --values values.yaml
  ```

  With `persistence.enabled: false`, Helm deletes the PersistentVolumeClaim, and `pullcue.db` with it.

  If you have not installed the chart yet, there is nothing to upgrade. Put these values in the `values.yaml` you install with, and no volume is ever created. See [Deploy on Kubernetes](kubernetes.md#if-you-chose-firestore).

When PullCue starts, it writes and deletes one document to check that it can use the database. If that fails, it exits, and the log says why. While PullCue has a setup token it does not exit, and the setup page gives the reason in its section "Data store". Correct what is wrong and load the page again. It needs no restart unless you changed PullCue's configuration. See [Troubleshooting](troubleshooting.md#firestore). A start that works has the same lines as with the file. See [Start and verify](verify.md#2-read-the-log).

## Moving from the built-in file

`pullcue copy-store` copies every record from one store to another. Run it while PullCue is stopped. A record already in the destination with the same value is left as it is, so it is safe to run again, and a second run that prints `copied 0 records` confirms the copy. A record already there with another value stops the copy.

```
copied 112 records; 0 were already there
```

It reads `PULLCUE_FIRESTORE_CREDENTIALS_FILE` from the configuration, if you use a key file. Then set `PULLCUE_STORE_URL` and start PullCue again, as step 4 says.

- **Package.**

  ```sh
  sudo systemctl stop pullcue
  sudo -u pullcue pullcue copy-store --config-dir /etc/pullcue \
    --from file:/var/lib/pullcue/pullcue.db --to firestore://my-project
  ```

- **Tarball.** In PullCue's directory, with PullCue stopped:

  ```sh
  ./pullcue copy-store --from file:pullcue.db --to firestore://my-project
  ```

- **Container.** Stop the container, then run the copy in a new one, with the same volume and files. Add the key file's `-v` option if you use one.

  ```sh
  docker stop pullcue
  docker run --rm \
    -v pullcue-data:/data \
    --env-file settings.env --env-file secrets.env \
    ghcr.io/pullcue/pullcue:1.0.0 \
    copy-store --from file:pullcue.db --to firestore://my-project
  ```

- **Kubernetes.** Stop PullCue, and run the copy as a Job with the data volume. Save this as `copy-store.yaml`, with your version and project ID:

  ```yaml
  apiVersion: batch/v1
  kind: Job
  metadata:
    name: pullcue-copy-store
  spec:
    backoffLimit: 0
    template:
      spec:
        serviceAccountName: pullcue
        restartPolicy: Never
        securityContext:
          runAsNonRoot: true
          runAsUser: 65532
          runAsGroup: 65532
          fsGroup: 65532
          seccompProfile:
            type: RuntimeDefault
        containers:
          - name: copy-store
            image: ghcr.io/pullcue/pullcue:1.0.0
            args: [copy-store, --from, file:pullcue.db, --to, firestore://my-project]
            securityContext:
              allowPrivilegeEscalation: false
              capabilities:
                drop: [ALL]
            volumeMounts:
              - name: data
                mountPath: /data
        volumes:
          - name: data
            persistentVolumeClaim:
              claimName: pullcue
  ```

  With a key file, give the Job the same `PULLCUE_FIRESTORE_CREDENTIALS_FILE` variable and Secret volume as above.

  ```sh
  kubectl -n pullcue scale deployment/pullcue --replicas=0
  kubectl -n pullcue apply -f copy-store.yaml
  kubectl -n pullcue wait --for=condition=complete job/pullcue-copy-store --timeout=5m
  kubectl -n pullcue logs job/pullcue-copy-store
  kubectl -n pullcue delete job pullcue-copy-store
  ```

  Then change `values.yaml` and upgrade as step 4 says. The upgrade starts PullCue again.

To move back to the file, run the same command with `--from` and `--to` swapped.

## What Firestore costs

Google charges for each document read, written and deleted, and for storage. One pull request that is opened, requests a team, passes its checks, is approved and merges, with one channel rule and a linked author, took about 35 reads and 20 writes in a test, over 29 webhooks. PullCue also reads one document, not counted in that test, for each webhook about a pull request, a review, or a check or workflow run that failed. When its records expire, 30 days after it closed, PullCue reads and deletes 7 documents. Each catch-up pass and each daily sweep adds a few reads. Every 10 seconds, each copy of PullCue also looks for posts that have waited for labels, which is one read when there are none, or about 8,600 a day. Once a minute it reads one document, about 1,400 a day, to check that no later version has upgraded the data store.

See Google's [Firestore pricing](https://cloud.google.com/firestore/pricing) for what these cost and what is free.

## Backing up

Google Cloud backs up a Firestore database on a schedule, and exports it to Cloud Storage on demand. See [Backing up](maintenance.md#backing-up).
