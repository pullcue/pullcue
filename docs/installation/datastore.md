# Choose a data store

PullCue keeps a small amount of data: account links, each person's notification settings, the notifications set up in channels, and a record of open pull requests, the notifications waiting and sent for them, the [alerts](alerts.md) posted, and for 30 days the name of any account that PullCue uninstalled itself from because it does not own the GitHub App. During setup it also keeps [what was done on the setup page](#what-the-setup-page-keeps). It keeps no credentials there.

The record of a pull request holds its title, the first 2,000 characters of its description, the first 1,000 of what each reviewer who requests changes wrote in their review, its labels, and the names of its author and reviewers. PullCue writes its messages from it, and deletes it 30 days after the pull request closes.

It can keep that data in one of three stores. The built-in file is the default, so if you do nothing here, PullCue uses it.

## The three stores

| | [The built-in file](datastore-file.md) | [Cloud Firestore](datastore-firestore.md) | [Postgres](datastore-postgres.md) |
|---|---|---|---|
| What it is | One file, `pullcue.db`, on the machine PullCue runs on | A database in your own Google Cloud project | One table in a Postgres database that you run |
| To set up | Nothing | A database, a service account and one variable | A database, a user, and variables for the address and the sign-in |
| Copies of PullCue | One | Up to 10 | Up to 10 |
| Needs | A disk that outlives PullCue. On Kubernetes, a PersistentVolumeClaim (PVC) is required. The Helm chart creates it | A Google Cloud project. PullCue then needs no volume | Postgres 15 or later. PullCue then needs no volume |
| Costs | Nothing | Google charges for each read and write. See [Firestore costs](datastore-firestore.md#firestore-costs) | Nothing beyond what your server costs |
| Backing up | Copy the file while PullCue is stopped | Google Cloud's own backups | With your other Postgres databases |

## Which to choose

- **Start with the built-in file** unless you know you need one of the others. One copy of PullCue is enough for any size of organisation. After a restart, it [catches up on what it missed](maintenance.md#stopping-and-restarting).
- **Choose Firestore or Postgres to run more than one copy.** With two or more copies there is no gap at all while one restarts. See [More than one copy](configuration.md#more-than-one-copy).
- **Choose Firestore or Postgres to run without a volume,** for example on a cluster where you would rather not look after persistent storage.
- **Between those two, choose Postgres if your organisation already runs it,** because the database is then backed up and watched with your others. Firestore suits an organisation on Google Cloud that has no Postgres server, because there is no server to run.

## What the setup page keeps

PullCue uses its data store in setup mode too, so that a restart does not lose what was done on the setup page. It keeps facts and never a secret:

- the GitHub App created there: its name, ID and owner, when it was created, the accounts it was installed on, with how many repositories, and whether GitHub said, while PullCue could still ask, that it was deleted
- up to five GitHub Apps created there before that one: the name, ID and owner of each, when it was created, and whether GitHub said that it was deleted
- that a GitHub App was installed when PullCue could not check it, and when that was
- the Slack App created there: its ID, when it was created and installed, the workspace and the bot it connects as, and whether its tokens passed their check
- that the two tokens of a Slack App made by hand passed their check, when, the Slack App's ID and where the bot connects
- when each block of secrets was marked as saved

PullCue forgets all of it 30 days after the last change. It plays no part once PullCue has the secrets and has left setup mode. If the store is in memory, or its file is not on a lasting volume, a restart loses it.

## Changing to another store

The choice is not final. **On a new install** there is no data to copy, so change the store before you create the GitHub App and the Slack App. The pages for [Firestore](datastore-firestore.md#the-steps) and [Postgres](datastore-postgres.md#the-steps) say which steps you need.

**If PullCue is already working,** put PullCue back in setup mode with the new store, and check on the setup page that the store works. Then copy the data with `pullcue copy-store`, and remove the setup token. PullCue sends no notifications until the token is removed. [Keep the data in Firestore](datastore-firestore.md) and [Keep the data in Postgres](datastore-postgres.md) have the steps, from the built-in file and back to it. To go from one of the two databases to the other, move back to the file first. On Kubernetes, keep the volume until the copy has been checked, because turning it off deletes `pullcue.db`.

## How the store is named

One variable, `PULLCUE_STORE_URL`, names the store. PullCue reads it when it starts.

| Store | `PULLCUE_STORE_URL` |
|---|---|
| The built-in file | Unset. The default is `file:pullcue.db` |
| Cloud Firestore | `firestore://<project>`, or `firestore://<project>/<database>` for a database with a name of its own |
| Postgres | `postgres://<user>@<host>:<port>/<database>`, with [parameters](configuration.md#the-address-of-a-postgres-database) after a `?` |

## If the data is lost

PullCue still starts. People link their accounts again, subscribe to their repositories again, and set up their channel notifications again. See [Backing up](maintenance.md#backing-up).
