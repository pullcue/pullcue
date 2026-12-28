# Create the Slack App

PullCue talks to Slack through a Slack App that belongs to your workspace. This page creates it and collects its two tokens.

**Who does this:** anyone who can create and install a Slack App in your workspace. If your workspace requires approval, an admin approves the request along the way. For several workspaces of an Enterprise Grid organisation, an Org Admin or Org Owner has to do the install.

**It ends with:** a block of two lines to [add to PullCue](secrets.md).

There are two ways to do it:

- **[From the setup page](#from-the-setup-page).** This is the shorter way. PullCue creates the Slack App for you. PullCue must be deployed and in setup mode, and its address must be HTTPS.
- **[By hand](#by-hand).** This way needs nothing from PullCue, so it can be done before PullCue is deployed, and it works without HTTPS.

To use PullCue in several workspaces of a Slack Enterprise Grid organisation, follow the steps under [Enterprise Grid](#enterprise-grid) instead. It has both ways too.

Either way, PullCue connects out to Slack, and Slack never connects in to you.

## From the setup page

You need the address of PullCue's setup page, such as `https://pullcue.example.com/setup`, and the setup token. Whoever deployed PullCue has both.

1. Open the setup page, enter the setup token, and click **Set up the Slack App**. If your workspace already has a Slack App for PullCue, [delete it first](troubleshooting.md#creating-the-slack-app), or there will be two with the same `/pullcue` command.
2. Open [api.slack.com/apps](https://api.slack.com/apps) in another tab. Below the list of your Slack Apps, under **Your App Configuration Tokens**, click **Generate Token** and pick your workspace. Copy the **access token**, which starts with `xoxe.xoxp-`, not the refresh token.
3. Paste the token into the setup page, leave **In one workspace** chosen, and click **Create the Slack App**.
4. Click **Install the Slack App on Slack**. Slack lists what the Slack App may do. Click **Allow**, and Slack sends you back to PullCue.
5. PullCue checks the Slack App's two tokens and shows them as a block of two lines. Click **Download** to save it as `pullcue-slack-secrets.env`, or click **Copy** and paste it into your password manager. Then tick **I have downloaded the block or copied it somewhere safe** and click **I have saved it**.
6. Delete the configuration token. On [api.slack.com/apps](https://api.slack.com/apps), under **Your App Configuration Tokens**, click the bin beside it.
7. [Add the secrets to PullCue](secrets.md), or pass them to the person who will. Use a secure channel, such as a shared vault in a password manager. Do not send them by email or chat.

Good to know:

- **`/pullcue` does not answer yet.** Slack says that it failed, or that the app did not respond. PullCue answers once both halves of setup are done, the [setup token is removed](verify.md#1-remove-the-setup-token) and PullCue is restarted.
- **The configuration token is powerful.** For 12 hours, whoever holds it can create, change and delete your Slack Apps in that workspace. PullCue uses it only to create the Slack App and give it its icon, and keeps no copy. The Slack App and its two tokens keep working after you delete the configuration token.
- **There is a time limit.** You have an hour to install the Slack App after creating it, and an hour to save the block after installing it. PullCue keeps no copy of the block after that.
- **If your workspace requires approval,** Slack asks you to request it instead of allowing it. Once an admin has approved the request, go back to the setup page and click the button again, within an hour of creating the Slack App. It is quicker if an admin follows this page in the first place.

If the hour passes, or PullCue restarts in the meantime, you can still finish by hand with the same Slack App. [Troubleshooting](troubleshooting.md#creating-the-slack-app) says how, and covers what else can go wrong.

## By hand

### 1. Create the Slack App

Open **[Create the Slack App][create]**. Slack opens its creation page with PullCue's settings filled in. Pick your workspace, review the summary and click **Create**.

To do the same by hand: go to [api.slack.com/apps](https://api.slack.com/apps), click **Create New App**, choose to create it from a manifest, pick your workspace, and paste [the manifest below](#the-manifest).

### 2. Create the app-level token

Slack now shows the new Slack App's **Basic information** page. The manifest cannot create this token for you.

1. Scroll down to **App-Level Tokens** and click **Generate Token and Scopes**.
2. Name it `pullcue`. Any name will do.
3. Add the scope `connections:write`.
4. Click **Generate**, then copy the token. It starts with `xapp-`.

Leave **Token rotation** off. PullCue needs a token that does not expire, and Slack cannot turn rotation off again.

To copy a token that is already listed, click its name under **App-Level Tokens**, then **Copy**.

The page that lists your Slack Apps, [api.slack.com/apps](https://api.slack.com/apps), also has "Your App Configuration Tokens", with a **Generate Token** button. This way does not need one. Leave it alone.

### 3. Install the Slack App to your workspace

In the left sidebar, under Settings, open **Install App** and install it. Slack lists what it may do and asks you to allow it.

If your workspace requires approval, the button asks for approval instead. Come back to this page once an admin has approved the request, and install then.

### 4. Copy the bot token

Still under **Install App**, click **Copy** next to **Bot User OAuth Token**. It starts with `xoxb-`.

### 5. Check the tokens (optional)

If PullCue is deployed and in setup mode, it can check the two tokens before you add them to it.

Open PullCue's setup page, such as `https://pullcue.example.com/setup`, enter the setup token, and click **Set up the Slack App**, then **Create the Slack App by hand instead**. That page is at `/setup/slack/manual`. It has the same steps as these, in the same order. **Create the Slack App for one workspace** opens the same link as step 1, and **Create the Slack App for an organisation** opens the one for [Enterprise Grid](#enterprise-grid). Below them is where to find each token, with a box to paste it into and a picture of its place under **Show me where**. If you have created the Slack App already, go straight to the two boxes. Paste both tokens and click **Check the tokens**. A box warns as soon as what is pasted into it does not start as its kind of token does, but the check runs anyway. PullCue asks Slack about each token and tells you what it found.

If a token does not pass, the page comes back with the reasons at the top and both boxes empty, since PullCue kept neither token. Correct what is wrong and paste both again.

If both pass, the page says "Slack accepted both tokens" and where the bot connects, for example "Connected to the Example workspace as PullCue", and shows the block below, with **Copy** and **Download** buttons.

**This checks the tokens. It does not store them.** PullCue forgets them as soon as it has answered, so that page is the only place the block is shown. If you leave it without saving the block, paste the two tokens again to get it back. Once you have saved it, tick **I have downloaded the block or copied it somewhere safe** and click **I have saved it**. That leads back to the setup home, whose Slack App card now says "Checked", where the bot connects, that its secrets were marked as saved, and what is left: add the Slack App's secrets to PullCue, then restart it. PullCue keeps that much for 30 days, also if it restarts, and nothing of the tokens.

The check catches the usual mistakes: the two tokens swapped, a different kind of token pasted, a token cut short, a missing scope, or two tokens that belong to different Slack Apps. It cannot tell that you picked the wrong workspace, so check the workspace's name on the page. For an organisation, PullCue may not be able to tell that the tokens belong to different Slack Apps, so take both from the same Slack App's settings.

### 6. Save the block

The two tokens make a block of two lines. If you used the check, copy it from the page, or download it as `pullcue-slack-secrets.env`. Otherwise write it yourself:

```
PULLCUE_SLACK_BOT_TOKEN=<the token starting xoxb->
PULLCUE_SLACK_APP_TOKEN=<the token starting xapp->
```

[Add the secrets to PullCue](secrets.md), or pass them to the person who will. Use a secure channel, such as a shared vault in a password manager. Do not send them by email or chat.

If you can reach your organisation's secret manager yourself, you can type the two tokens straight into it and skip the handover. See [Doppler](secrets-doppler.md).

## What the Slack App can do

The Slack App reads no messages. Its bot has eight permissions:

| Scope | Why |
|---|---|
| `commands` | The `/pullcue` command |
| `chat:write` | Sending direct messages and channel posts |
| `reactions:write` | Adding a reaction to a post when a pull request is approved, needs another review, is merged or is closed |
| `users:read` | Showing a person's Slack user name when they link their GitHub account and their display name in channel posts about their pull requests, and learning when an account is deactivated, from Slack's events and a check once a day |
| `channels:read` | Knowing whether the bot is in a public channel, so that it offers channel notifications only where it can post, and whether it has to join the one that alerts are posted to |
| `groups:read` | The same for a private channel |
| `channels:join` | Joining the public channel that [alerts](alerts.md) are posted to. PullCue joins no other |
| `usergroups:read` | Listing the workspace's user groups, such as `@payments-duty`, so that a channel notification can ping one. PullCue never asks who is in a group |

## Things to know

- **Free workspaces** can install 10 Slack Apps. PullCue counts as one.
- **One Slack App per deployment.** Slack shares events between every PullCue connected to one Slack App. A test deployment needs a Slack App of its own.
- **The icon.** A Slack App created from the setup page gets PullCue's icon by itself. One created by hand starts with a plain icon. The page that says "Slack accepted both tokens" offers PullCue's as **Download slack-icon.png**. Add it in the Slack App's settings, under **Display information** on the **Basic information** page.
- **People do not install anything themselves.** Once the Slack App is in the workspace, everyone can use `/pullcue`.

## Enterprise Grid

On Enterprise Grid, one Slack App can serve several workspaces. An Org Admin or Org Owner installs it once for the whole organisation and chooses the workspaces that have it.

If everyone who will use PullCue is in one workspace, you do not need this section. Follow the steps for one workspace.

### For an organisation, from the setup page

It is quickest if an Org Admin or Org Owner does all of this. If you are not one, see [If you are not an Org Admin](#if-you-are-not-an-org-admin).

1. Open the setup page, enter the setup token, and click **Set up the Slack App**. If one of your workspaces already has a Slack App for PullCue, [delete it first](troubleshooting.md#creating-the-slack-app), or that workspace can end up with two that have the same `/pullcue` command.
2. Open [api.slack.com/apps](https://api.slack.com/apps) in another tab. Below the list of your Slack Apps, under **Your App Configuration Tokens**, click **Generate Token** and pick any workspace of the organisation. Slack has no token for a whole organisation, and one workspace's token is enough. That workspace holds the Slack App's settings, and PullCue does not have to be used there.
3. Copy the **access token**, which starts with `xoxe.xoxp-`, not the refresh token.
4. Paste the token into the setup page, choose **In several workspaces of an Enterprise Grid organisation**, and click **Create the Slack App**.
5. Click **Install the Slack App on Slack**. Slack asks where you want to use the Slack App:
   - Keep **An organization** selected, with the right organisation below it.
   - Under **Add to specific workspaces now**, choose the workspaces that should have PullCue, up to 5. You can [add more later](#adding-the-slack-app-to-more-workspaces).
   - Click **Allow**, and Slack sends you back to PullCue.
6. Check that the page names your organisation, for example "Connected to the Example organisation as PullCue". Then save the block of two lines, delete the configuration token and add the secrets to PullCue, as in steps 5 to 7 of [From the setup page](#from-the-setup-page).

What that section says under "Good to know" applies here too.

#### If you are not an Org Admin

You can do steps 1 to 4, and an Org Admin or Org Owner then has an hour to do step 5. Give them the address of the setup page and the setup token, by a secure channel. They sign in, click **Continue** beside **Slack App**, and install it. If Slack does not offer them the install, add them as a collaborator in the Slack App's settings and finish [by hand](#for-an-organisation-by-hand), from step 4. The setup page has already created the app-level token, which is listed under **App-Level Tokens** on the Slack App's **Basic information** page.

After the install, Slack sends them, and not you, to the page with the secrets. So they save the block and pass it to the person who adds the secrets to PullCue. You delete the configuration token, because it is listed under your own account on Slack.

### For an organisation, by hand

1. **Create the Slack App** with **[Create the Slack App for an organisation][create-org]**, and pick any workspace of the organisation to hold it. This link differs from the one for a single workspace by one setting, `org_deploy_enabled`, which allows the install for the organisation. The setup page has the same link, as **Create the Slack App for an organisation**, behind **Create the Slack App by hand instead**.
2. **Create the app-level token,** as in step 2 of [By hand](#by-hand).
3. **Involve an Org Admin.** If you are not one, add an Org Admin as a collaborator on the Slack App, or request the install and wait for an Org Admin to approve it.
4. **Install it for the organisation.** Under **Install App** there are two buttons, one for the workspace that holds the Slack App and **Install to organization**. Click **Install to organization**. This gives one bot token, starting `xoxb-`, for the whole organisation. Copy it, as in step 4 of [By hand](#by-hand).
5. **Add it to workspaces.** Installing it for the organisation does not put it in any workspace. An Org Admin [adds it to each one](#adding-the-slack-app-to-more-workspaces) that should have it.
6. **Check the tokens and save the block,** as in steps 5 and 6 of [By hand](#by-hand).

If you have already created the Slack App for one workspace, open **Org Level Apps** in its settings and click **Opt-In**, which turns on the same setting. Then go on from step 2, or from step 3 if you already have its app-level token.

### Adding the Slack App to more workspaces

An Org Admin can do this at any time, in the organisation's admin dashboard. To open it, click the workspace's name in Slack and choose **Organization Settings**.

1. Click **Integrations** in the left sidebar, then **Installed apps**.
2. Find PullCue, open the menu with three dots beside it, and choose **Add to more workspaces**.
3. Select the workspaces and follow Slack's steps to the end.

PullCue follows the change without a restart. [Slack's page about this](https://docs.slack.dev/enterprise/organization-ready-apps#how-to-add-the-app-to-a-workspace-from-the-admin-dashboard) has the details.

### What is different on Enterprise Grid

- **`/pullcue` works only in the workspaces that have the Slack App.** In any other, Slack does not know the command.
- **The configuration is the same.** The block has the same two lines for both kinds of install, and PullCue asks Slack which kind it has. The [status page](status-page.md) says that the Slack App is installed for a whole organisation, and lists its workspaces.

## The manifest

```json
{
  "display_information": {
    "name": "PullCue",
    "description": "Tells you in Slack when a pull request needs your attention."
  },
  "features": {
    "app_home": {
      "home_tab_enabled": true,
      "messages_tab_enabled": true,
      "messages_tab_read_only_enabled": true
    },
    "bot_user": {
      "display_name": "PullCue"
    },
    "slash_commands": [
      {
        "command": "/pullcue",
        "description": "Link your GitHub account, or manage this channel's notifications",
        "usage_hint": "connect | disconnect | list | add",
        "should_escape": false
      }
    ]
  },
  "oauth_config": {
    "scopes": {
      "bot": [
        "commands",
        "chat:write",
        "reactions:write",
        "users:read",
        "channels:read",
        "groups:read",
        "channels:join",
        "usergroups:read"
      ]
    }
  },
  "settings": {
    "event_subscriptions": {
      "bot_events": [
        "app_home_opened",
        "user_change"
      ]
    },
    "interactivity": {
      "is_enabled": true
    },
    "org_deploy_enabled": false,
    "socket_mode_enabled": true
  }
}
```

For an Enterprise Grid organisation, set `org_deploy_enabled` to `true`.

A Slack App created from the setup page has one more setting, a redirect address: your address followed by `/setup/slack/installed`. Slack sends you back there after the install, and nothing uses it after setup.

## Next

[Add the secrets to PullCue](secrets.md).

[create]: https://api.slack.com/apps?new_app=1&manifest_json=%7B%22display_information%22%3A%7B%22name%22%3A%22PullCue%22%2C%22description%22%3A%22Tells%20you%20in%20Slack%20when%20a%20pull%20request%20needs%20your%20attention.%22%7D%2C%22features%22%3A%7B%22app_home%22%3A%7B%22home_tab_enabled%22%3Atrue%2C%22messages_tab_enabled%22%3Atrue%2C%22messages_tab_read_only_enabled%22%3Atrue%7D%2C%22bot_user%22%3A%7B%22display_name%22%3A%22PullCue%22%7D%2C%22slash_commands%22%3A%5B%7B%22command%22%3A%22%2Fpullcue%22%2C%22description%22%3A%22Link%20your%20GitHub%20account%2C%20or%20manage%20this%20channel%27s%20notifications%22%2C%22usage_hint%22%3A%22connect%20%7C%20disconnect%20%7C%20list%20%7C%20add%22%2C%22should_escape%22%3Afalse%7D%5D%7D%2C%22oauth_config%22%3A%7B%22scopes%22%3A%7B%22bot%22%3A%5B%22commands%22%2C%22chat%3Awrite%22%2C%22reactions%3Awrite%22%2C%22users%3Aread%22%2C%22channels%3Aread%22%2C%22groups%3Aread%22%2C%22channels%3Ajoin%22%2C%22usergroups%3Aread%22%5D%7D%7D%2C%22settings%22%3A%7B%22event_subscriptions%22%3A%7B%22bot_events%22%3A%5B%22app_home_opened%22%2C%22user_change%22%5D%7D%2C%22interactivity%22%3A%7B%22is_enabled%22%3Atrue%7D%2C%22org_deploy_enabled%22%3Afalse%2C%22socket_mode_enabled%22%3Atrue%7D%7D
[create-org]: https://api.slack.com/apps?new_app=1&manifest_json=%7B%22display_information%22%3A%7B%22name%22%3A%22PullCue%22%2C%22description%22%3A%22Tells%20you%20in%20Slack%20when%20a%20pull%20request%20needs%20your%20attention.%22%7D%2C%22features%22%3A%7B%22app_home%22%3A%7B%22home_tab_enabled%22%3Atrue%2C%22messages_tab_enabled%22%3Atrue%2C%22messages_tab_read_only_enabled%22%3Atrue%7D%2C%22bot_user%22%3A%7B%22display_name%22%3A%22PullCue%22%7D%2C%22slash_commands%22%3A%5B%7B%22command%22%3A%22%2Fpullcue%22%2C%22description%22%3A%22Link%20your%20GitHub%20account%2C%20or%20manage%20this%20channel%27s%20notifications%22%2C%22usage_hint%22%3A%22connect%20%7C%20disconnect%20%7C%20list%20%7C%20add%22%2C%22should_escape%22%3Afalse%7D%5D%7D%2C%22oauth_config%22%3A%7B%22scopes%22%3A%7B%22bot%22%3A%5B%22commands%22%2C%22chat%3Awrite%22%2C%22reactions%3Awrite%22%2C%22users%3Aread%22%2C%22channels%3Aread%22%2C%22groups%3Aread%22%2C%22channels%3Ajoin%22%2C%22usergroups%3Aread%22%5D%7D%7D%2C%22settings%22%3A%7B%22event_subscriptions%22%3A%7B%22bot_events%22%3A%5B%22app_home_opened%22%2C%22user_change%22%5D%7D%2C%22interactivity%22%3A%7B%22is_enabled%22%3Atrue%7D%2C%22org_deploy_enabled%22%3Atrue%2C%22socket_mode_enabled%22%3Atrue%7D%7D
