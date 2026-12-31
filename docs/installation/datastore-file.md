# Keep the data in the built-in file

The built-in file is PullCue's default data store. PullCue keeps all its data in one file, `pullcue.db`, which it creates the first time it starts. There is no database to run and nothing to set up, because each way of deploying PullCue already gives the file a place. This page says where the file is and how to look after it.

The other stores are [Cloud Firestore](datastore-firestore.md) and [Postgres](datastore-postgres.md). [Choose a data store](datastore.md) compares the three.

## Where the file is

| Way of running | Where `pullcue.db` is |
|---|---|
| Kubernetes | On the PersistentVolumeClaim `pullcue`, mounted at `/data` |
| Container | In the volume mounted at `/data`, which the `docker run` command names `pullcue-data` |
| Package | `/var/lib/pullcue` |
| Tarball | The directory PullCue is started in |

- **Only the user that runs PullCue can read the file.** It holds no credentials.
- **The place comes from `PULLCUE_STORE_URL`.** Its default is `file:pullcue.db`, a file of that name in the directory PullCue is started in. The chart, the image and the package each start PullCue in the directory the table gives, so leave the variable unset with them.
- **With the tarball you can name another path,** such as `file:/srv/pullcue/pullcue.db`. A path that does not start with `/` is relative to the directory PullCue is started in.
- **The setup page names the file.** While PullCue is in setup mode, the page's section "Data store" gives the file's full path and says whether PullCue can write to it.
- **The file stays small.** The records of a pull request are removed 30 days after it closes.

## One copy only

Only one PullCue process can have the file open. A second one started on the same file exits, and its log says that another PullCue process has the file open. In setup mode it does not exit, and the setup page says so instead.

One copy is enough for any size of organisation. After a restart, PullCue [catches up on what it missed](maintenance.md#stopping-and-restarting).

To run more than one copy, keep the data in [Firestore](datastore-firestore.md) or in [Postgres](datastore-postgres.md).

## On Kubernetes

**The built-in file needs a PersistentVolumeClaim (PVC) mounted at `/data`, and one replica only.** Without the PVC, `pullcue.db` is lost each time the pod is replaced, such as in an upgrade or when its node is drained. People then have to link their accounts again, and channel notifications have to be added again.

The Helm chart creates the PVC and runs one pod. If you write your own manifests, add the PVC yourself, set `replicas: 1`, and use the `Recreate` strategy, so that the old pod stops before the new one starts.

With the chart:

- **`persistence.size` and `persistence.storageClass`** set the volume's size and storage class. The defaults are 1 GiB and the cluster's default class. See [Helm values](configuration.md#helm-values).
- **An upgrade stops the old pod before it starts the new one,** since the two cannot share the file. PullCue catches up on what it missed in between.
- **A `replicaCount` above 1 is refused** while `persistence.enabled` is true.
- **A deleted pod's replacement may restart a few times.** Kubernetes starts it before the old pod has stopped, so it finds the file open and exits, until the file is free. This takes a minute or two. In setup mode it does not exit. Load the setup page again once the old pod has stopped.
- **The volume belongs to the release.** `helm uninstall` deletes the PersistentVolumeClaim, and so does setting `persistence.enabled` to `false`. Back the file up first, or [move the data](#moving-to-another-store) and check the copy.

## Backing up

Stop PullCue, copy `pullcue.db`, and start PullCue again. On Kubernetes, snapshot the volume.

If the file is lost, PullCue still starts with an empty one. People link their accounts again, subscribe to their repositories again, and set up their channel notifications again. See [Backing up](maintenance.md#backing-up).

## Moving to another store

Put PullCue back in setup mode with the address of the Firestore or Postgres database, check on the setup page that it works, then copy the data across with `pullcue copy-store`. [Keep the data in Firestore](datastore-firestore.md) and [Keep the data in Postgres](datastore-postgres.md) have the steps.
