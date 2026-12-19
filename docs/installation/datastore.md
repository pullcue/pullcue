# Choose a data store

PullCue keeps a small amount of data: account links, each person's notification settings, channel rules, and a record of open pull requests, the notifications sent for them and the [alerts](alerts.md) posted. It keeps no credentials there.

It can keep that data in one of two stores. The built-in file is the default, so if you do nothing here, PullCue uses it.

## The two stores

| | [The built-in file](datastore-file.md) | [Cloud Firestore](datastore-firestore.md) |
|---|---|---|
| What it is | One file, `pullcue.db`, on the machine PullCue runs on | A database in your own Google Cloud project |
| To set up | Nothing | A database, a service account and one variable |
| Copies of PullCue | One | Up to 10 |
| Needs | A disk that outlives PullCue. On Kubernetes, a persistent volume, which the chart creates | A Google Cloud project. PullCue then needs no volume |
| Costs | Nothing | Google charges for each read and write. See [What Firestore costs](datastore-firestore.md#what-firestore-costs) |
| Backing up | Copy the file while PullCue is stopped | Google Cloud's own backups |

## Which to choose

- **Start with the built-in file** unless you know you need Firestore. One copy of PullCue is enough for any size of organisation, and a restart loses nothing, because PullCue asks GitHub for what it missed.
- **Choose Firestore to run more than one copy.** With two or more copies there is no gap at all while one restarts. See [More than one copy](configuration.md#more-than-one-copy).
- **Choose Firestore to run without a volume,** for example on a cluster where you would rather not look after persistent storage.

## Changing your mind

The choice is not final. `pullcue copy-store` copies every record from one store to the other, in either direction, while PullCue is stopped. The commands are in [Moving from the built-in file](datastore-firestore.md#moving-from-the-built-in-file).

## How the store is named

One variable, `PULLCUE_STORE_URL`, names the store. PullCue reads it when it starts.

| Store | `PULLCUE_STORE_URL` |
|---|---|
| The built-in file | Unset. The default is `file:pullcue.db` |
| Cloud Firestore | `firestore://<project>`, or `firestore://<project>/<database>` for a database with a name of its own |

## If the data is lost

PullCue still starts. People link their accounts again, subscribe to their repositories again, and channel rules are added again. See [Backing up](maintenance.md#backing-up).
