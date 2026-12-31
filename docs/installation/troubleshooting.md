# Troubleshooting

Start with the log, then the setup page or the status page. Between them they name most problems.

To read the log:

<!-- tabs -->
- **Package.** Run:

  ```sh
  journalctl -u pullcue
  ```

- **Tarball.** PullCue writes its log to the terminal it was started in.

- **Container.** Run:

  ```sh
  docker logs pullcue
  ```

- **Kubernetes.** Run:

  ```sh
  kubectl -n pullcue logs deployment/pullcue
  ```

<!-- /tabs -->

Most lines have a `component`, which names the part of PullCue that wrote the line, such as `webhooks`, `queue` or `socket`. Search for `component=queue`, or for `"component":"queue"` if the log is JSON, to see the lines of one part.

PullCue never writes a secret's value to its log.

## Starting

When PullCue exits, the package's service, Docker with `--restart unless-stopped`, and Kubernetes each start it again, and go on trying until it stays up. `systemctl status pullcue` then shows `activating (auto-restart)` between tries.

| What you see | Cause and fix |
|---|---|
| PullCue exits at once and the log names missing variables | Credentials are missing and there is no setup token, or the base URL is not set. To enter setup mode, set `PULLCUE_SETUP_TOKEN`. Otherwise add the values it names |
| PullCue runs and sends nothing, `/pullcue` fails, and the log has `PullCue is in setup mode` | If that line comes after the last `PullCue is starting, configuration loaded`, the setup token is still set. `/healthz` answers 200 all the same. [Remove the token](verify.md#1-remove-the-setup-token) and restart PullCue. If it was working before, it then asks GitHub what changed meanwhile. If you did remove it, PullCue has not restarted since. A container has to be [re-created](container.md#changing-the-configuration-later) |
| The log names a file and a line number | That line of `settings.env` or `secrets.env` is not in the form `KEY=value`. It has no `=`, or what is in front of the `=` is not a variable's name, for example because the line starts with `export` or has a space before the `=`. The log leaves the line out, since it may hold a secret |
| The log says a variable and its `_FILE` form are both set | Keep one of the two |
| The log says `PULLCUE_STATUS_BEHIND_PROXY` and `PULLCUE_STATUS_GITHUB_TEAM` are both set | Keep one of the two. See [The status page](status-page.md#have-the-page-at-your-address) |
| The log says the private key cannot be read | The key was damaged on the way. Add it again from the original block. Do not add quotes or line breaks |
| PullCue exits saying GitHub refused the GitHub App's credentials | The App ID and the private key do not belong to the same GitHub App, or the key has been deleted in GitHub. Add the right pair to PullCue, or [generate a new key](maintenance.md#rotating-credentials). If they were working before, check the machine's clock: GitHub refuses them when it is more than about a minute fast or 9 minutes slow |
| PullCue exits saying GitHub knows no GitHub App with the ID | The App ID is mistyped, or the GitHub App has been deleted. Replace the ID in PullCue's secrets with the **App ID** shown on the GitHub App's settings page. One that was deleted must be [created again](github-app.md) |
| PullCue exits saying the Slack bot token or the Slack app-level token was refused | The log names the variable and says what is probably wrong: the two tokens are swapped, one was cut short or revoked, or the app-level token lacks the `connections:write` scope. Copy the token again from the Slack App's settings, or create a new one there, and add it to PullCue. See [Rotating credentials](maintenance.md#rotating-credentials) |
| A warning that `secrets.env` is readable by other users | Run `chmod 600` on it |
| PullCue exits saying another PullCue process has the store's file open | Only one copy at a time can use the [built-in data file](datastore-file.md#one-copy-only). When a pod is deleted, Kubernetes starts its replacement before the old pod has stopped, so the new pod restarts until the file is free, within a minute or two. Otherwise, stop the other copy |
| PullCue exits saying the data store is newer than this version of PullCue | A later version of PullCue has upgraded the data store, or is upgrading it, and an earlier one could damage it. Run the later version everywhere, and stop any copy of the earlier one. To go back to the earlier version, restore a [backup](maintenance.md#backing-up) made before the upgrade. Until then PullCue exits each time it is started, and changes none of the data |
| PullCue exits, and the log has `listening for the status page` | Something else on the machine uses port 8081, or the address in `PULLCUE_STATUS_LISTEN_ADDR` is not one of the machine's. Set the variable to a free port, such as `127.0.0.1:8082` |
| PullCue exits, and the log has `listening for the metrics` | Something else on the machine uses the port in `PULLCUE_METRICS_LISTEN_ADDR`. Prometheus itself uses 9090 by default. Or the address is not one of the machine's. Set the variable to a free port, such as `:9091` |
| A warning that the status page has no sign-in and its address is not loopback, or a line on the page that says anyone who can reach the port can open it | `PULLCUE_STATUS_LISTEN_ADDR` lets other machines reach the [status page](status-page.md#the-two-ports). In a container this is expected, as long as Docker publishes the port as `127.0.0.1:8081:8081`. Otherwise remove the variable |
| `/status` answers "not found" | Your address does not serve the status page unless `PULLCUE_STATUS_GITHUB_TEAM` is set or `PULLCUE_STATUS_BEHIND_PROXY` is `true`, and what is in front of PullCue routes `/status` to it. The chart's Ingress does that only with `PULLCUE_STATUS_GITHUB_TEAM`, and only when it is in `settings`: see [Deploy on Kubernetes](kubernetes.md#the-status-page-at-your-address). The page is always on port 8081 of the machine PullCue runs on. See [Open the page](status-page.md#open-the-page) |
| Nothing answers on port 8081 | PullCue is in setup mode, which has no status page, until you [remove the setup token](verify.md#1-remove-the-setup-token). Or it runs in a container without `PULLCUE_STATUS_LISTEN_ADDR=:8081`, or without the port published. See [Deploy as a container](container.md#1-write-the-two-configuration-files) |

## Signing in to the status page

These are about the [sign-in with GitHub](status-page.md#with-a-sign-in-with-github) that `PULLCUE_STATUS_GITHUB_TEAM` turns on. Whatever is wrong with it, the page on [port 8081](status-page.md#open-the-page) needs no sign-in. Its row "This page" says who can sign in, or why nobody can. The log has a line for each attempt, `signed in to the status page` or `sign-in to the status page not completed`, and the second gives the `reason`.

| What you see | Cause and fix |
|---|---|
| "@name may not see this page" | GitHub says that account is not in the team. Check which account the browser is signed in to GitHub with, and that the person has accepted the invitation to the team. GitHub gives the same answer when there is no such team, so look at the page on port 8081 too. PullCue uses GitHub's answer for up to 5 minutes, so wait that long after you add someone to the team, or after you install the GitHub App on the organisation again |
| The page on port 8081 says that the organisation has no such team, or that the GitHub App is not installed on it | `PULLCUE_STATUS_GITHUB_TEAM` is mistyped, or names an organisation PullCue does not serve. Use the two names in the team's address on GitHub, such as `acme/platform` for `https://github.com/orgs/acme/teams/platform`, and restart PullCue. A personal account has no teams: use `*` |
| "PullCue could not confirm your GitHub account" | GitHub could not be reached, or refused the sign-in. `incorrect_client_credentials` in the log means that the GitHub App's client secret is wrong, which stops account linking too. [Replace it](maintenance.md#rotating-credentials). Until then, use port 8081 |
| "PullCue could not check whether @name may see this page" | GitHub knows the person, but could not say whether they are in the team. The log has the reason. The GitHub App may not be installed on the organisation, or the organisation may have suspended it, which the page on port 8081 shows. Otherwise GitHub is probably having trouble: try again. After you install the GitHub App on the organisation, it can take 5 minutes until signing in works |
| "Too many sign-ins in the last minute" | Each copy of PullCue takes 30 sign-ins a minute, failed ones included, so that nobody can use up the calls GitHub allows it. Wait a minute and try again. If it goes on, someone is probably doing that on purpose, and the log has a line `sign-in to the status page not completed` with the `reason` `too many sign-ins in the last minute` for each attempt refused. Notifications are not affected. Use port 8081 meanwhile |
| "GitHub did not sign you in", or GitHub complains about the redirect address | The person clicked **Cancel** on GitHub, or the callback address in the GitHub App's settings is not your base URL followed by `/github/connect`. See [Changing the address](maintenance.md#changing-the-address) |
| "This sign-in has expired, or was started in another browser" each time | Open the page at the address in `PULLCUE_BASE_URL` and no other, since GitHub sends people back there. That address must have no path after its hostname, and the browser must accept cookies. If it begins with `https://`, open the page over HTTPS |

## Firestore

PullCue checks the database when it starts, by writing and deleting one document. If the check fails, PullCue exits and the log says why. In setup mode it does not exit, and the setup page gives the same reason in its section "Data store". See [Keep the data in Firestore](datastore-firestore.md).

| What you see | Cause and fix |
|---|---|
| `finding Google credentials for Firestore: PullCue looked for ...` | PullCue found no Google identity. Off Google Cloud, set `PULLCUE_FIRESTORE_CREDENTIALS_FILE` to a key file. On GKE, check the service account's annotation and the Workload Identity binding |
| `Unable to generate access token` and `Permission 'iam.serviceAccounts.getAccessToken' denied` | On GKE, the pod's Kubernetes service account may not act as the Google service account. Run the command with `roles/iam.workloadIdentityUser` in [On GKE, with Workload Identity](datastore-firestore.md#on-gke-with-workload-identity), and check the namespace and the name in it, and the Google service account in the annotation. If you have just run it, wait a minute or two |
| `PullCue found the file of an OAuth client, which is not a credentials file` | `GOOGLE_APPLICATION_CREDENTIALS` names the wrong kind of file, such as `client_secret.json`. Name a service account's key file in `PULLCUE_FIRESTORE_CREDENTIALS_FILE` |
| `reading the Google credentials file named by PULLCUE_FIRESTORE_CREDENTIALS_FILE` | The path is wrong, or the user PullCue runs as cannot read the file. A relative path is relative to the configuration directory. In a container that user is 65532 |
| `the Google credentials file ... cannot be used`, `is not JSON`, or `is not of a type PullCue accepts` | The key file is damaged or is not a Google credentials file. Create a new key |
| `oauth2:` in the message | PullCue read the key file but could not get a token with it from Google. The key has been deleted or disabled, or PullCue cannot reach `oauth2.googleapis.com` |
| `403 PERMISSION_DENIED` | The project ID in `PULLCUE_STORE_URL` is wrong, or the service account lacks the role `roles/datastore.user` on that project. If you [limited the role to one database](datastore-firestore.md#if-the-project-has-other-databases), `PULLCUE_STORE_URL` must name that database |
| `404 NOT_FOUND` and `The database ... does not exist` | There is no database of that name in the project. Create it, or correct the name in `PULLCUE_STORE_URL` |
| `400 FAILED_PRECONDITION` and `The Cloud Firestore API is not available for Firestore in Datastore Mode database` | The database is in Datastore mode, and PullCue needs Native mode. Use a new project for PullCue, whose default database `gcloud` creates in Native mode, or a database in Native mode with a name of its own. Google's Firestore emulator gives `400 INVALID_ARGUMENT` and `Database mode not set to Firestore Mode` for the same case |
| `PULLCUE_FIRESTORE_CREDENTIALS_FILE is set, but PULLCUE_STORE_URL does not name a Firestore database` | Set `PULLCUE_STORE_URL` to `firestore://<project>`, or remove the key file's variable |

## Postgres

PullCue checks the database when it starts: the sign-in, the table, and its right to add, read, change and delete rows. If the check fails, PullCue exits and the log says why. In setup mode it does not exit, and the setup page gives the same reason in its section "Data store". See [Keep the data in Postgres](datastore-postgres.md).

| What you see | Cause and fix |
|---|---|
| `the store URL is not of the form ...`, or `the store URL has ...` | `PULLCUE_STORE_URL` is mistyped, and the message says what is wrong with it. An `@` in the user's name is written as `%40`, and the password does not go in the address. See [The address of a Postgres database](configuration.md#the-address-of-a-postgres-database) |
| `the Postgres driver does not accept the store URL` | A value in the address is wrong, such as a mistyped `sslmode` or a port that does not exist, or the file that `sslrootcert` names is empty or is not a certificate in PEM form |
| `PGHOST is set`, or the same with another name that starts with `PG` | PullCue does not use Postgres's own environment variables. Remove the variable from PullCue's environment |
| `PULLCUE_POSTGRES_PASSWORD is set, but PULLCUE_STORE_URL does not name a Postgres database`, or the same with another variable | Set `PULLCUE_STORE_URL` to the database's address, or remove the variable |
| `cannot be reached` | The host or the port is wrong, the name cannot be looked up, or a firewall is in the way. A Cloud SQL instance that accepts only Google's connectors does not answer on port 5432, so the connection times out. Reach that one [through the Cloud SQL Auth Proxy](datastore-postgres.md#through-the-cloud-sql-auth-proxy) |
| `server refused TLS connection` | The server has encryption turned off. Turn it on there. For a server on the same machine, or for the Cloud SQL Auth Proxy, use `sslmode=disable` |
| `refused the connection`, with `too many clients already`, `too many connections` or `remaining connection slots are reserved` | All the connections that the server, the user or the database may have are in use. Raise the limit, or close some of the others. Each copy of PullCue opens at most 4 |
| `refused the password of the user ...` | The password in `PULLCUE_POSTGRES_PASSWORD`, or the user in the address, is wrong. Quotes around the password in `secrets.env` count as part of it |
| `may not sign in to the database`, or `the database ... does not exist` | The user lacks the right to connect to that database, the server's `pg_hba.conf` does not allow the connection, or the database's name in the address is wrong. The end of the message has the server's own reason |
| `the certificate of the Postgres server ... was refused, and PULLCUE_STORE_URL names no CA certificate` | Save the certificate of the authority (CA) that signed the server's certificate, and give the path of the file in `sslrootcert` |
| `the certificate of the Postgres server ... was refused: check that the file ...` | The file that `sslrootcert` names does not have the certificate of the CA that signed the server's certificate. On Cloud SQL, save the instance's CA certificate again. A CA that was rotated has a new one |
| `the certificate of the Postgres server ..., or the CA certificate that signed it, has expired or is not valid yet` | Replace the certificate that has expired. On Cloud SQL, [rotate it](maintenance.md#the-certificate-of-a-cloud-sql-instance). If neither has expired, set the clock of the machine that PullCue runs on |
| `the certificate of the Postgres server ... is for another name` | With `sslmode=verify-full`, the host in the address has to be a name in the certificate. On Cloud SQL, that name ends with a dot. If you use the instance's IP address, and the instance has a CA of its own, use `sslmode=verify-ca` |
| `reading the file that sslrootcert in the store URL names` | The path is wrong, or the user PullCue runs as cannot read the file. In a container, that user is 65532, and the path is the one inside the container |
| `the server runs Postgres ..., and PullCue needs Postgres 15 or later`, or `PullCue needs a database with the encoding UTF8` | Use a newer server, or [create the database](datastore-postgres.md#1-create-the-database-and-the-user) again with the right encoding |
| `the Postgres server is a replica` | The address leads to a server that can only be read. Use the primary's address |
| `the table pullcue_records was not found in the schemas ...` | The table does not exist, and PullCue may not create it. [Create the table, or let PullCue create it](datastore-postgres.md#2-create-the-table-or-let-pullcue-create-it). If you did, check that you ran the SQL in PullCue's database, and not in another one on the same server |
| `the user ... may not add rows in the table pullcue_records`, or the same with `read`, `change` or `delete` | Run the `GRANT` that the message gives, as the table's owner |
| Any other message about `pullcue_records`, such as one that names a column, the collation or `not logged` | The table is not as PullCue needs it. Where the message gives a command that corrects the table, run it as the table's owner. Otherwise create the table again with [the statement on the install page](datastore-postgres.md#create-it-yourself) |

These come only with [IAM login on Cloud SQL](datastore-postgres.md#with-iam-login-on-cloud-sql):

| What you see | Cause and fix |
|---|---|
| `PullCue sends the Postgres server a Google token, so it has to check the server's certificate first` | Set `sslmode` to `verify-ca` or `verify-full` in the address, and `sslrootcert` to the path of the instance's CA certificate |
| `the service account is not a database user of the instance` | Create the database user, as in [step 1](datastore-postgres.md#on-cloud-sql-with-iam-login). If you did, check the user in the address: it is the service account's email address without `.gserviceaccount.com`, and with `%40` in place of the `@` |
| `refused the Google token` | The service account lacks the role `roles/cloudsql.instanceUser`, or the instance does not have the flag `cloudsql.iam_authentication` turned on. On a Compute Engine VM, it can also be the machine's access scopes, which have to include `cloud-platform` |
| `PullCue could not get a Google token to sign in to the Postgres server` | PullCue has no Google identity, or could not reach Google. The rest of the message says which. On GKE, check the service account's annotation and the Workload Identity binding, and if you have just made the binding, wait a minute or two. Outside Google Cloud, check the key file that `PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE` names, and that PullCue can reach `oauth2.googleapis.com` |

## The setup page

For the GitHub App, the setup page has most of the answers below, with your install's own addresses, behind its link **Help, something went wrong**.

| What you see | Cause and fix |
|---|---|
| `/setup` answers "not found" | PullCue has no setup token, so it is not in setup mode. To open the page again, see [below](#opening-the-setup-page-again). Or your ingress does not route `/setup` |
| The setup token is refused | Read it back from where you put it. If you changed it, restart PullCue |
| You added a half's secrets, and its card says neither "Working" nor what is wrong | PullCue has not restarted since you added them, or they did not reach it. Restart it. On Kubernetes, also check that the Secret's name is in `secretNames` and that its keys are the variable names |
| "Data store" says "Cannot be opened" | The page gives the reason. For a database, look it up in the table above for [Firestore](#firestore) or for [Postgres](#postgres). For the file, the directory does not exist, the user PullCue runs as cannot write to it, or [another PullCue has the file open](datastore-file.md#one-copy-only). Correct it, then load the page again. You can carry on with setup in the meantime, but PullCue does not start without the setup token until the store opens. Until then, a half that was already done can show as not set up. Do not create its app again |
| A card says "PullCue has the secrets of another GitHub App than the one created here", or the same of a Slack App | The secrets PullCue has belong to another app than the one last created on the setup page. The card names that one. If you meant to use it, replace the secrets with its block and restart PullCue. If not, delete it on GitHub or Slack, so that nobody mistakes it for the one in use. The line stays after you delete it, because PullCue cannot see that. It does no harm, and goes [30 days](datastore.md#what-the-setup-page-keeps) after the last change on the setup page |
| A card says that the app was created, or its tokens checked, on a certain day, and nobody has the block | Ask whoever did it to look in their password manager and their downloads folder. The files are `pullcue-github-secrets.env` and `pullcue-slack-secrets.env`. If the GitHub App's block is lost, see "You closed the page, or PullCue restarted, before you saved the GitHub block" below. If the Slack App's is, both tokens can be [copied from its settings](#creating-the-slack-app) |
| A half shows as wrong | The page gives the reason. The usual ones are a value cut short, quotes around a value, or the two Slack tokens swapped |
| Some values on the GitHub App are wrong, such as an address, a permission or an event | You do not need to delete it. Open its settings in GitHub and correct them, from the field table in [Registering the GitHub App by hand](github-app-manual.md#2-register-the-github-app), with your own address. After a restart, PullCue names any permission or event that is still missing |
| You lost or mistyped one of the GitHub App's secrets | Replace it in the GitHub App's settings: generate a new client secret or private key under **Credentials**, or type a new webhook secret. Put the new value in the secrets you saved, and in PullCue if it has them. The App ID and Client ID are near the top of the first settings page |
| You closed the page, or PullCue restarted, before you saved the GitHub block | The quickest fix is to delete the GitHub App and create it again. Or keep it, generate a new client secret and private key in its settings, type a new webhook secret there, and write the block yourself, as in [Registering the GitHub App by hand](github-app-manual.md#5-make-the-block) |
| You want to delete the GitHub App and start again | In GitHub, open the owner's Settings, then Developer settings, then GitHub Apps, then its name. For an enterprise there is no Developer settings: GitHub Apps is in its Settings. Choose **Advanced**, click **Delete GitHub App**, type its name and confirm. This also uninstalls it everywhere. Then create it again, and if you had added the old secrets to PullCue, replace them with the new ones and restart PullCue |
| Someone installed the GitHub App, and GitHub sent them to the page "PullCue does not serve this account" | They installed it on an account that does not own it. PullCue serves only the account that does, so it removes itself from any other. To serve several organisations, their enterprise has to own the GitHub App. See [Registering the GitHub App by hand](github-app-manual.md) |
| GitHub says the name is taken | Choose another name on GitHub's page. The name is only a label |
| "The GitHub App belongs to the wrong account" | You were signed in to GitHub as another account than the one `PULLCUE_GITHUB_OWNER` names. Delete the GitHub App from the account it is in, then sign in to GitHub as the right one and create it again. If the account it is in is the right one, delete it all the same, set `PULLCUE_GITHUB_OWNER` to that account, restart PullCue and create it again |
| "The GitHub App belongs to" one account, "but it is installed on" another | One PullCue serves the account that owns the GitHub App. The page gives a way out for each case. If the owner is the right account, install the GitHub App there and make it private. If the other one is, delete the GitHub App, set `PULLCUE_GITHUB_OWNER` to that account, restart PullCue and create it again. For several organisations of one GitHub enterprise, the enterprise has to own the GitHub App, which is [registered by hand](github-app-manual.md). PullCue uninstalls itself from accounts that do not own the GitHub App once it is out of setup mode |
| "An earlier GitHub App still exists", or that one was created here and PullCue cannot check it | Someone created the GitHub App again without deleting the one before. Delete the earlier one on GitHub, from the link on the page. PullCue can ask GitHub about it for only an hour after it was created, so the second notice can stay after you delete it, and does no harm |
| GitHub did not send you back after creating the GitHub App | Your browser cannot open PullCue's address. The address in `PULLCUE_BASE_URL` must be the one you reach PullCue at. Check it with whoever deployed PullCue |
| GitHub's registration form for an enterprise shows "404" | The enterprise's name is wrong, which the setup page says if it can tell, or you are not signed in to GitHub as an owner of the enterprise. The name is the last part of the enterprise's address on GitHub, `https://github.com/enterprises/<enterprise>` |
| Someone installed the GitHub App, and PullCue asks them for the setup token | PullCue is in setup mode. GitHub has saved the installation, so they can close the page |
| GitHub does not offer to create the GitHub App for your organisation | Only an owner of the organisation can create its GitHub App. Ask an owner to do it |

### Creating the Slack App

These are about creating the Slack App [from the setup page](slack-app.md#from-the-setup-page). "By hand" means the page behind the link **Create the Slack App by hand instead**. The Slack App's settings are at [api.slack.com/apps](https://api.slack.com/apps): click its name in the list.

| What you see | Cause and fix |
|---|---|
| The setup page has no box for a token, and says PullCue's address is not HTTPS | Slack sends people back only to an HTTPS address. Create the Slack App [by hand](slack-app.md#by-hand), which works without HTTPS |
| "The Slack App was not created" | The page gives the reason. The usual ones are the refresh token pasted in place of the access token, which starts with `xoxe.xoxp-`, a token cut short, or one more than 12 hours old. Slack also lets a token create a Slack App only about once a minute. If the page says that a Slack App may have been created all the same, look for a new one named PullCue at [api.slack.com/apps](https://api.slack.com/apps) and delete it before you try again |
| "PullCue could not finish creating the Slack App" | The Slack App exists, but PullCue cannot install it. Delete it, as below, then try again or create it by hand |
| Slack asks you to request approval | Your workspace requires an admin to approve each Slack App. Send the request. If it is approved within an hour of creating the Slack App, go back to the setup page, click **Continue** and install it. After that, finish by hand, as for a Slack App left half made, below |
| "The Slack App was not installed", or "This return from Slack cannot be used" | You clicked **Cancel** on Slack, the link was used already, or Slack did not hand over the bot token. The Slack App still exists. Open the setup home, click **Continue** and install it again. If there is no **Continue**, PullCue has restarted: see the next row |
| "The Slack App was installed on one workspace" | You chose an Enterprise Grid organisation on the setup page, and then a workspace on Slack's page. Click **Install the Slack App again**, and on Slack's page keep **An organization** selected. If Slack does not offer that, you are not an Org Admin or Org Owner, or the workspace you made the configuration token for is not in the organisation |
| A Slack App is left half made: it was created but not installed, and the hour has passed or PullCue has restarted | Finish by hand with the same Slack App. In its settings, open **Install App** and install it, with **Install to organization** if it is for an Enterprise Grid organisation, then copy the **Bot User OAuth Token**. Its app-level token is already listed on **Basic information**, under **App-Level Tokens**: click its name, then **Copy**. Paste both into the page for creating the Slack App by hand, which checks them and gives you the block. Or delete the Slack App, as below, and start again |
| You closed the page before you saved the Slack block | Within an hour of the install, open the setup home and click **Continue**. After that, or if PullCue has restarted, the block is gone, but both tokens can still be copied from the Slack App's settings, as in the row above |
| The Slack App has a plain icon in place of PullCue's | Slack did not take the icon from PullCue, or the Slack App was created by hand. Everything works without it. To add it, download `slack-icon.png` from the last page of the Slack setup, or [from the repository](https://github.com/pullcue/pullcue/blob/main/assets/icon.png), and upload it in the Slack App's settings, under **Display information** on the **Basic information** page |
| You did not delete the configuration token | Open [api.slack.com/apps](https://api.slack.com/apps) and, under **Your App Configuration Tokens**, click the bin beside it. Until then, or until it is 12 hours old, whoever holds it can create, change and delete your Slack Apps in that workspace. PullCue does not need it, and the Slack App keeps working without it |
| You want to delete the Slack App and start again, or your workspace has two Slack Apps named PullCue | In the settings of the one to delete, scroll to the bottom of **Basic information** and click **Delete App**. If you had added its secrets to PullCue, replace them with those of the other one, then restart PullCue |

### Opening the setup page again

A PullCue that is already working can go back into setup mode, for example to create a new GitHub App or Slack App, or to [change its data store](datastore.md#changing-to-another-store). Add a new setup token beside the secrets PullCue has, and restart it. Run one copy only.

**Add the token. Do not repeat the command from the deploy page,** which writes `secrets.env` from nothing and would delete the credentials in it.

<!-- tabs -->
- **Package.** Run:

  ```sh
  echo "PULLCUE_SETUP_TOKEN=$(openssl rand -hex 32)" | sudo tee -a /etc/pullcue/secrets.env > /dev/null
  sudo systemctl restart pullcue
  ```

- **Tarball.** In the directory holding the files:

  ```sh
  echo "PULLCUE_SETUP_TOKEN=$(openssl rand -hex 32)" >> secrets.env
  ```

  Then stop PullCue and start it again.

- **Container.** In the directory holding the files:

  ```sh
  echo "PULLCUE_SETUP_TOKEN=$(openssl rand -hex 32)" >> secrets.env
  ```

  Then [re-create the container](container.md#changing-the-configuration-later).

- **Kubernetes.** Run:

  ```sh
  kubectl -n pullcue create secret generic pullcue-setup \
    --from-literal=PULLCUE_SETUP_TOKEN="$(openssl rand -hex 32)"
  kubectl -n pullcue rollout restart deployment/pullcue
  ```

  If your `values.yaml` has a `secretNames` list without `pullcue-setup`, as with [Doppler](secrets-doppler.md#remove-the-setup-token), add it to the list and run `helm upgrade` in place of the restart.

<!-- /tabs -->

If a secret manager writes `secrets.env`, add `PULLCUE_SETUP_TOKEN` in the manager instead, or it is overwritten.

While PullCue is in setup mode:

- **It sends no notifications.** After the next normal start it asks GitHub what changed meanwhile, and [lists what is more than 30 minutes old](maintenance.md#stopping-and-restarting) in one message for each person and channel. Notifications that were already waiting to be sent are dropped once they have waited 24 hours.
- **`/pullcue` and the Home tab do not answer.**
- **There is no status page and there are no alerts.**

When you are done, [remove the setup token](verify.md#1-remove-the-setup-token) and restart PullCue.

## GitHub

GitHub keeps a record of every webhook it sent and the answer it got. Open the GitHub App's settings, choose **Advanced**, and look at **Recent Deliveries**.

| What you see | Cause and fix |
|---|---|
| The status page says no webhook has arrived, and Recent Deliveries shows failures to connect | GitHub cannot reach your address. Check DNS, the certificate, and that `/github/webhook` is routed to PullCue. See [Network access](network.md) |
| Recent Deliveries shows answers of 404 | Your ingress or proxy does not route `/github/webhook` to PullCue |
| Recent Deliveries shows answers of 401 | The webhook secret PullCue has differs from the GitHub App's. Set a new one in the GitHub App's settings and add the same value to PullCue. The log does not show these refusals, since anyone can send a request with a wrong signature. See [Rotating credentials](maintenance.md#rotating-credentials) |
| Recent Deliveries shows answers of 500 | PullCue could not handle the webhook, because GitHub's API or the data store failed. The log has a line `webhook failed` with the reason. Within a few minutes PullCue [asks GitHub what changed](maintenance.md#stopping-and-restarting) and makes up for it. The webhook can stay marked as failed on GitHub, because PullCue does not need it to be sent again. Trouble with Slack is not a cause |
| Recent Deliveries shows answers of 503 | If they are from while PullCue was in setup mode, was starting or was stopped, they are expected. In setup mode PullCue refuses every webhook, and a proxy or load balancer can give this answer when no PullCue is ready behind it. Within about 5 minutes of starting, PullCue [asks GitHub what changed](maintenance.md#stopping-and-restarting) meanwhile. The webhooks stay marked as failed on GitHub, because PullCue does not need them to be sent again. It asks for only one now and then, to see whether GitHub can reach it. After its first start on a new install, it asks for those that installing the GitHub App sent, and sends no notifications about anything from before |
| Recent Deliveries shows answers of 503, and the log has `too many webhooks arriving at once` | Large requests, not necessarily from GitHub, are filling the memory PullCue keeps for webhooks it has not checked yet. PullCue makes up for those it refuses by asking GitHub what changed. If it continues, let only GitHub's addresses reach the path. See [Restricting the webhook path](network.md#restricting-the-webhook-path) |
| The status page reports a missing permission or event | An owner has not yet approved a permission that this release needs, or the registration was edited. See [New permissions](maintenance.md#new-permissions-after-an-upgrade) |
| The log, the status page or the setup page says the GitHub App has more permissions than PullCue needs | The GitHub App was registered by hand or edited later, or an earlier version of PullCue needed the permission. PullCue works, and does not use the extra permissions, but someone who got hold of its credentials could. Open the GitHub App's settings on GitHub, choose **Permissions & events**, and set each permission the message names to the level it gives, or to **No access**. The right ones are in [Registering the GitHub App by hand](github-app-manual.md#2-register-the-github-app) |
| The status page shows no installations, or no repositories | The GitHub App was created but not installed, or was installed on a selection that is empty. Open its settings on GitHub and choose **Install App** |
| The status page names an account that does not own the GitHub App, or an alert says PullCue could not uninstall itself from another account | The GitHub App was public when that account installed it. PullCue tries every 5 minutes to uninstall itself, and ignores everything from there. If the account stays on the page for longer than that, the log has the reason, after `uninstalling from other accounts failed`. Ask an owner of the account to uninstall the GitHub App, and make it private, as in the row "The log, the status page, the setup page or an alert says the GitHub App is public" below. To use PullCue in several organisations of an enterprise, the enterprise has to own the GitHub App. See [Registering the GitHub App by hand](github-app-manual.md) |
| An installation is suspended | Someone suspended the GitHub App on that account, so GitHub sends nothing from it. An owner of the account opens **Installed GitHub Apps** in its settings on GitHub, then the GitHub App, and unsuspends it |
| The status page or an alert says PullCue has not finished asking GitHub what changed in an account, or has not been able to read which accounts there are | PullCue has not been able to ask GitHub, or to act on all that it said, for more than an hour and a quarter. If GitHub limits how many calls PullCue can make, the page says until when, and PullCue then goes on by itself. Otherwise look in the log for lines with the `component` `poll`, which name the account and give the reason. The usual one is that PullCue cannot connect out to GitHub's API. See [Network access](network.md#outbound-connections) |
| The status page or an alert says PullCue has not been able to check a pull request | What changed on that pull request may not have been told. PullCue tries it again every few minutes, for about a day, and tells the rest as usual. The log names it, in lines with the `component` `poll` that begin `PullCue could not bring a pull request up to date`, with the reason in `err` |
| The log, the status page, the setup page or an alert says the GitHub App is public | Anyone on GitHub, or on your GitHub Enterprise Server, can install your GitHub App. PullCue uninstalls itself from any account that does not own the GitHub App, except while it is in setup mode. The GitHub App has no need to be public. Open its settings on GitHub, choose **Advanced**, and under "Danger zone" click **Make private**. GitHub refuses while another account has it installed. PullCue uninstalls itself from there within 5 minutes, so try again. In setup mode, ask that account's owner to uninstall it, or [delete the GitHub App and create it again](#the-setup-page), which uninstalls it everywhere |
| The status page says that whether the app is public could not be checked | PullCue asks GitHub this without signing in, and GitHub allows 60 such requests an hour from one IP address. Other programs behind the same address use the same 60. PullCue's check for problems asks 12 times an hour, and the status page at most every 15 minutes while the GitHub App is private. PullCue carries on, and asks again at its next check. Until GitHub answers, PullCue cannot warn you that the GitHub App is public. You can see it yourself in the GitHub App's settings on GitHub, under **Advanced** |
| Someone who runs `/pullcue connect` gets GitHub's "page not found" page | GitHub lets only members of the organisation that owns the GitHub App link their accounts. Check that they are signed in to the right GitHub account, then that it is a member and not an outside collaborator. An owner can add them as a member. The organisation's base permission can be "No permission", so that they see only the repositories they are given. On a paid GitHub plan a member may use a seat. If a personal account owns the GitHub App, only that account can link. For others to link, move the repositories to an organisation, which can be a free one, make everyone a member, and create the GitHub App there. Do not make the GitHub App public to get round this, because anyone on GitHub could then install it |
| Linking an account ends with GitHub complaining about the redirect address | The callback address in the GitHub App's settings is not your base URL followed by `/github/connect`. This follows a change of address. See [Changing the address](maintenance.md#changing-the-address) |

## Slack

| What you see | Cause and fix |
|---|---|
| `/pullcue` fails with `dispatch_failed`, or Slack says the Slack App did not respond | PullCue is not connected to Slack. It is stopped, the setup token is still set, or it exits each time it starts, for example because Slack refuses one of its tokens. Check the log for `Slack socket connected`. If PullCue exits, see [Starting](#starting) |
| The log shows the socket failing to connect | The log line gives the reason, after `err`. PullCue may be unable to reach Slack: check [your outbound connections](network.md#outbound-connections). Or Socket Mode has been turned off in the Slack App's settings |
| Slack does not know the `/pullcue` command | The Slack App is not installed in this workspace. On Enterprise Grid, an Org Admin has not added it to this workspace |
| The status page reports a missing scope | Someone who manages the Slack App adds it and installs the Slack App again. See [New permissions](maintenance.md#new-permissions-after-an-upgrade) |
| The setup page says the two tokens belong to different Slack Apps, or the log at startup does, after `the Slack App's tokens are not as this release needs` | Copy both tokens again from the settings of the same Slack App, and replace them in PullCue |
| The log at startup says `could not read the Slack App's ID` | On Enterprise Grid, when the Slack App is installed for the whole organisation, expect this with `team_access_not_granted`. PullCue works, but it cannot check that the two tokens belong to the same Slack App, so make sure that you copied both from the same one. In any other case, the log line gives the reason, after `err` |
| Commands work only some of the time | Another PullCue is connected to the same Slack App and receives some of the events. Give each deployment a Slack App of its own |
| `/pullcue add` says PullCue is not in the channel | Type `/invite @PullCue` in the channel first |
| A pull request was not posted to a channel | Check the channel's notifications with `/pullcue list`. One of them has to cover the pull request: its repository, and the team or labels if the notification names any |
| Nobody gets messages, and the status page says, in the row "Notifications", that PullCue has not been able to send to Slack | The line ends with Slack's last answer and what PullCue found out about the cause. If Slack refuses the bot token, copy it again from the Slack App's settings and restart PullCue. If Slack cannot be reached, check [your outbound connections](network.md#outbound-connections) and [Slack's status](https://slack-status.com). PullCue keeps what it has to send for 24 hours and tries again by itself. Once Slack works again, the first try can be about 18 minutes away |
| Messages came late, or in one list | After more than 30 minutes of an outage, PullCue [sends one message](maintenance.md#stopping-and-restarting) to each person and channel on purpose. The log has a line `notification sent` for each notification in it, with `late=true` for those that are late |
| A message is missing, and the log has `notification expired, because it could not be sent for 24 hours` | Slack took no messages for 24 hours. The lines before it say why |
| A message, a reaction or a change of a post is missing, and the log has `notification refused, and it is not tried again`, `a reaction to a message was refused` or `the change of a message was refused` | Slack refused it, and `err` gives Slack's reason. PullCue does not send it again. `invalid_name` means that Slack does not know an emoji named in a `PULLCUE_REACTIONS_` variable. Correct the name and restart PullCue |
| A person gets no direct messages | They have not linked their account with `/pullcue connect`, or they have not subscribed to the repository, or they have turned that notification off for it. Ask them to open PullCue's Home tab in Slack. It shows the GitHub account they linked and the repositories they are subscribed to, and **Edit** beside a repository shows which notifications they get and for which labels |
| You want to know which webhook led to a message | The `notification sent` line in the log names the pull request, in `repository` and `pr`, and the webhook, in `github_delivery`. That is the ID that GitHub shows under **Recent Deliveries** |

## Alerts

[Alerts in Slack](alerts.md) says how to turn alerts on, and lists every problem they report. The fix for most of those is in the tables above.

| What you see | Cause and fix |
|---|---|
| PullCue exits saying `PULLCUE_ALERTS_TO must be a Slack channel ID` | The variable holds a name, a link or more than one ID. Give it [one ID](alerts.md#2-copy-its-id) |
| The status page says PullCue is not in the channel, or the log says `could not join the alerts channel` | PullCue joins only a public channel by itself. In a private one, type `/invite @PullCue`. If the log gives `missing_scope`, add the `channels:join` scope to the Slack App and install it again, or invite PullCue by hand. Otherwise the ID is wrong, or the channel has been archived |
| The status page says that the user's Slack account has been deactivated | Alerts go to a person who has left Slack. Set `PULLCUE_ALERTS_TO` to a channel or to another person, and restart PullCue |
| The status page says that Slack does not show PullCue a user with that ID | The ID is wrong, or is of a person in another Slack workspace. Give the variable [the right ID](alerts.md#2-copy-its-id) and restart PullCue |
| The first message never came | If the status page says alerts are off, PullCue does not have the variable. With Docker, [re-create the container](container.md#changing-the-configuration-later). If it says the last post failed, the reason follows. Each channel gets the first message only once, so look further back too |
| Something was wrong and no alert came | It may not have lasted [long enough](alerts.md#what-an-alert-looks-like), or be something [alerts cannot tell you](alerts.md#what-alerts-cannot-tell-you). An alert for the same problem may also be open already, further back or in the channel you used before. PullCue does not repeat it |
| A problem is fixed and its alert is still open | PullCue waits 10 to 15 minutes before it marks an alert as resolved. "Webhooks are failing" ends only after GitHub has sent a webhook that PullCue accepted. A `ping` does not count. If nothing has happened since the fix, open or update a pull request |

## Still stuck

Collect the log from a start of PullCue and a screenshot of the status page. Neither contains secrets, but check before you post. If you think you have found a bug, open an [issue](https://github.com/pullcue/pullcue/issues) with both. For help, start a [discussion](https://github.com/pullcue/pullcue/discussions).
