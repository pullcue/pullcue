# Registering the GitHub App by hand

Most installs create the GitHub App with [one button on the setup page](github-app.md). Register it by hand in two cases:

- **The app is owned by a GitHub enterprise,** so that it can be installed on several of the enterprise's organizations. GitHub does not offer the one-button path for enterprise-owned apps.
- **Your policy says the private key must never pass through a service.** By hand, the key goes from GitHub straight to you.

**Who does this:** an enterprise owner for an enterprise-owned app, or an organization owner for an organization-owned one.

**It ends with:** a block of five lines to [store](secrets.md).

## 1. Generate a webhook secret

GitHub signs each webhook with this value, and PullCue checks the signature.

```sh
openssl rand -hex 32
```

Keep the output for steps 2 and 5.

## 2. Open the registration form

On PullCue's setup page, click **Set up the GitHub App**, then **Register by hand**. PullCue builds a link to GitHub's registration form with every field filled in except the webhook secret. For an enterprise-owned app, choose **Enterprise** and enter the enterprise's name first.

Open the link, paste the webhook secret from step 1 into the form, check the values against the table below, and create the app.

If you would sooner not use the setup page, open the form yourself and fill it in from the table:

- An organization: `https://github.com/organizations/<organization>/settings/apps/new`
- An enterprise: `https://github.com/enterprises/<enterprise>/settings/apps/new`

| Field | Value |
|---|---|
| GitHub App name | PullCue followed by your name, such as `PullCue example-org`. It must be unique across GitHub |
| Homepage URL | `https://github.com/pullcue/pullcue` |
| Callback URL | Your address followed by `/github/callback`, such as `https://pullcue.example.com/github/callback` |
| Request user authorization (OAuth) during installation | Not selected |
| Enable Device Flow | Not selected |
| Setup URL | Empty |
| Webhook, Active | Selected |
| Webhook URL | Your address followed by `/github/webhook` |
| Webhook secret | The value from step 1 |
| Repository permissions | Read-only for each of: Actions, Checks, Commit statuses, Issues, Metadata, Pull requests |
| Organization permissions | Read-only for Members |
| Subscribe to events | Check run, Organization, Pull request, Pull request review, Status, Workflow run |
| Where can this GitHub App be installed? | Only the account that owns it. For an enterprise-owned app, the enterprise's organizations |

Leave every other field as GitHub sets it.

## 3. Collect the credentials

On the new app's settings page:

1. Note the **App ID** and the **Client ID**.
2. Generate a client secret and copy it. GitHub shows it once.
3. Generate a private key. GitHub downloads it as a `.pem` file.

## 4. Install the app

From the app's settings page, choose **Install App** and install it on each organization that will use PullCue, choosing all repositories or a selection.

An owner of each organization has to do this. Being an enterprise owner is not enough to install on an organization.

## 5. Write the block

Put the five values into a file named `pullcue-github-secrets.env`:

```
PULLCUE_GITHUB_APP_ID=<the App ID>
PULLCUE_GITHUB_CLIENT_ID=<the Client ID>
PULLCUE_GITHUB_CLIENT_SECRET=<the client secret>
PULLCUE_GITHUB_PRIVATE_KEY=<the private key, base64-encoded on one line>
PULLCUE_GITHUB_WEBHOOK_SECRET=<the webhook secret from step 1>
```

The private key has many lines and an env file holds one line per value, so encode it:

```sh
base64 -w0 < pullcue.private-key.pem      # Linux
base64 -i pullcue.private-key.pem         # macOS
```

On a server where PullCue reads its secrets from files, you can keep the `.pem` file as it is. Leave `PULLCUE_GITHUB_PRIVATE_KEY` out and set `PULLCUE_GITHUB_PRIVATE_KEY_FILE` to the file's path. See [An env file](secrets-env-file.md#keeping-the-private-key-as-a-file).

## Next

[Store the secrets](secrets.md). After PullCue restarts, it compares the app's permissions and events with what it needs and reports any difference on the status page, so a slip in the form shows up there.
