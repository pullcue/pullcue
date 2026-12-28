# Registering the GitHub App by hand

How you create the GitHub App depends on how many organisations PullCue will watch:

- **One organisation.** You do not need this page, even if the organisation is part of an enterprise. [One button on the setup page](github-app.md) creates the GitHub App.
- **Several organisations in an enterprise.** Follow this page. The enterprise has to own the GitHub App, so that it can be installed on each of those organisations, and GitHub has no single button for that. You create it with GitHub's own form, which the setup page fills in for you except for one field.

Follow this page for one organisation too if your policy says that the private key must never pass through a service. By hand, the key goes from GitHub straight to you.

Register a new GitHub App for PullCue, and do not reuse one that serves another purpose. PullCue uninstalls its GitHub App from every account that does not own it, unless an enterprise owns it.

**Who does this:** an enterprise owner if the enterprise will own the GitHub App, or an organisation owner if the organisation will.

**It ends with:** a block of five lines to [add to PullCue](secrets.md).

## 1. Generate a webhook secret

On PullCue's setup page, click **Set up the GitHub App**. Then:

- **For an enterprise,** click **Create the GitHub App for an enterprise**. Under "Who will own the GitHub App?", enter the enterprise's name and click **Update**. Its name is the last part of its address on GitHub, `https://github.com/enterprises/<enterprise>`. On github.com, the page says so if there is no enterprise of that name. `PULLCUE_GITHUB_OWNER` is not used for an enterprise.
- **For one organisation,** click **register the GitHub App by hand instead**. The page starts with the organisation named by `PULLCUE_GITHUB_OWNER`. For another one, enter its name and click **Update**.

The page that opens leads through the steps on this page. Click **Generate a webhook secret**, then **Copy**. GitHub signs each webhook with this secret, and PullCue checks the signature. The secret is made in your browser and is not sent to PullCue.

Keep the page open until step 5 is done. It fills in the secret there for you. Closing the page, loading it again or clicking **Update** loses the secret. If GitHub has it by then, generate another and put that one in the GitHub App's settings on GitHub.

If you would sooner not use the setup page, make the secret yourself, and keep the output for steps 2 and 5:

```sh
openssl rand -hex 32
```

## 2. Register the GitHub App

Click **Open GitHub's registration form**. Every field is filled in except the webhook secret, which GitHub does not allow.

**You must set the webhook secret.** Scroll to **Webhook** and paste the secret from step 1 into the **Secret** box. Without it, PullCue refuses everything GitHub sends, and sends no notifications.

Check the values against the table below, then click **Create GitHub App** at the bottom.

If you would sooner not use the setup page, open the form yourself and fill it in from the table:

- An organisation: `https://github.com/organizations/<organization>/settings/apps/new`
- An enterprise: `https://github.com/enterprises/<enterprise>/settings/apps/new`

| Field | Value |
|---|---|
| GitHub App name | PullCue followed by your name, such as `PullCue example-org`. It must be unique across GitHub |
| Description | `Tells you in Slack when a pull request needs your attention.` |
| Homepage URL | `https://pullcue.dev/` |
| Callback URL | Your address followed by `/github/connect`, such as `https://pullcue.example.com/github/connect` |
| Request user authorization (OAuth) during installation | Not selected |
| Enable Device Flow | Not selected |
| Setup URL | Your address followed by `/github/installed` |
| Webhook, Active | Selected |
| Webhook URL | Your address followed by `/github/webhook` |
| Webhook secret | The value from step 1 |
| Repository permissions | Read-only for each of: Actions, Checks, Commit statuses, Metadata, Pull requests |
| Organization permissions | Read-only for Members |
| Subscribe to events | Check run, Organization, Pull request, Pull request review, Status, Workflow run |
| Where can this GitHub App be installed? | **Only on this account**. Never **Any account**: anyone on GitHub could then install your GitHub App and send you their webhooks. For a GitHub App owned by an enterprise, the enterprise's organisations |

Leave every other field as GitHub sets it.

## 3. Collect the credentials

GitHub now shows the new GitHub App's settings page. On it:

1. Note the **App ID** and the **Client ID**, near the top.
2. Optional: under "Display information", upload its icon, then set **Badge background color** to `#1F1B2D`. The setup page offers the icon as **Download github-icon.png**.
3. In the left sidebar click **Credentials**. Under **Client secrets**, generate a new client secret and copy it. GitHub shows it once.
4. Under **Key pairs**, click **New key**. GitHub downloads a `.pem` file.

If your GitHub Enterprise Server has no **Credentials** page, both are on the GitHub App's first settings page: generate the client secret there, and under "Private keys" click **Generate a private key**.

## 4. Install the GitHub App

In the left sidebar click **Install App**, and install it on each organisation that will use PullCue, choosing all repositories or a selection.

An owner of each organisation has to do this. Being an enterprise owner is not enough to install on an organisation.

GitHub then sends whoever installed it to a PullCue page. While PullCue is in setup mode, that page asks for the setup token, unless the browser is signed in to the setup page. The installation is saved by then, so an owner who is not setting PullCue up can close it. If you are, come back to the tab with the setup page.

You can install the GitHub App on more of the enterprise's organisations at any time. PullCue follows them without a restart, and does not have to be in setup mode.

## 5. Make the block

The easy way is the setup page's **Generate env file** tab. Type the App ID, the Client ID, the client secret and the webhook secret, choose the `.pem` file as the private key, and click **Download**. If you generated the webhook secret on the same page, it is there already. It saves the block as `pullcue-github-secrets.env`. The file is made in your browser, and nothing you type is sent to PullCue. Each box shows a tick when its value looks right and a warning when it does not, but a warning does not stop the download.

To write it yourself instead, choose **I'll write it myself**, or do without the setup page. Put the five values into a file named `pullcue-github-secrets.env`:

```
PULLCUE_GITHUB_APP_ID=<the App ID>
PULLCUE_GITHUB_CLIENT_ID=<the Client ID>
PULLCUE_GITHUB_CLIENT_SECRET=<the client secret>
PULLCUE_GITHUB_PRIVATE_KEY=<the private key, base64-encoded on one line>
PULLCUE_GITHUB_WEBHOOK_SECRET=<the webhook secret from step 1>
```

The private key has many lines and an env file holds one line per value, so encode it, with `key.pem` standing for the file GitHub downloaded:

```sh
base64 -w0 < key.pem      # Linux
base64 -i key.pem         # macOS
```

On a server where PullCue reads its secrets from files, you can keep the `.pem` file as it is. Leave `PULLCUE_GITHUB_PRIVATE_KEY` out and set `PULLCUE_GITHUB_PRIVATE_KEY_FILE` to the file's path. See [An env file](secrets-env-file.md#keeping-the-private-key-as-a-file).

When you have the file or the five lines in a safe place, tick the box at the end of the setup page and click **I have saved it**. The setup home then shows the GitHub App with a tick and the words "Created, not checked": PullCue cannot check it until it has its secrets and has restarted.

## Next

[Add the secrets to PullCue](secrets.md). After PullCue restarts, it compares the GitHub App's permissions and events with what it needs and reports any difference on the status page, so a slip in the form shows up there.
