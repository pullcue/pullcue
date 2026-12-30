# Alerts in Slack

PullCue can post in Slack when something is wrong with your deployment, for example when GitHub can no longer reach it. Alerts are for whoever runs PullCue, not for the people who use it. They are off until you turn them on.

## Turn alerts on

### 1. Choose where they go

Alerts go to one place: a channel, or one person.

- **A channel is better,** because more than one person sees it. Make it private, or keep it small. Alerts name your PullCue's address and your GitHub accounts, and they are of no use to anyone who does not run PullCue.
- **A person** gets the alerts as direct messages from PullCue. If their Slack account is deactivated later, the alerts reach nobody.

**PullCue does not create the channel.** If you want a new one, such as `#pullcue-alerts`, create it in Slack first.

### 2. Copy its ID

PullCue takes Slack's ID for the channel or the person, not the name.

- **A channel.** Click its name at the top of the channel. The ID is at the bottom of the **About** tab, such as `C0123456789`.
- **A person.** Open their profile, click the three dots, then **Copy member ID**. It looks like `U0123456789`.

### 3. Set the variable and restart

`PULLCUE_ALERTS_TO` takes the ID. It is not a secret.

<!-- tabs -->
- **Package.** Add this line to `/etc/pullcue/settings.env`, then run `sudo systemctl restart pullcue`:

  ```
  PULLCUE_ALERTS_TO=C0123456789
  ```

- **Tarball.** Add this line to `settings.env`, then stop PullCue and start it again:

  ```
  PULLCUE_ALERTS_TO=C0123456789
  ```

- **Container.** Add this line to `settings.env`, then remove the container and run it again, as in [Deploy as a container](container.md#changing-the-configuration-later):

  ```
  PULLCUE_ALERTS_TO=C0123456789
  ```

- **Kubernetes.** Add it under `settings` in `values.yaml`, then upgrade. The pod is replaced:

  ```yaml
  settings:
    PULLCUE_ALERTS_TO: C0123456789
  ```

  ```sh
  helm upgrade pullcue oci://ghcr.io/pullcue/charts/pullcue \
    --namespace pullcue --values values.yaml
  ```

<!-- /tabs -->

You can also set it when you first deploy. It takes effect once you have removed the setup token.

### 4. Let PullCue into the channel

- **A public channel** needs nothing. PullCue joins it by itself. It joins no other channel.
- **A private channel** needs an invitation. Type `/invite @PullCue` in it.

### 5. See the first message

PullCue says hello as soon as it can post:

```
PullCue will post here when something needs the attention of whoever runs it. PullCue 0.1.0 at pullcue.example.com.
```

It comes soon after a start, or within five minutes of inviting PullCue to a private channel. Each channel or person gets it once, so a later restart does not repeat it. The [status page](status-page.md#open-the-page) also says where alerts go, and whether PullCue is in the channel or the person's Slack account is still active.

If the message does not come, see [Troubleshooting](troubleshooting.md#alerts).

## What an alert looks like

```
🚨 Error: Webhooks are failing

PullCue has not accepted GitHub's last 3 webhooks, the first of them at 2026-12-17 09:43:00 UTC. The latest attempt, pull_request.opened at 2026-12-17 09:58:00 UTC, failed. GitHub got the answer 502 Bad Gateway.
GitHub cannot reach PullCue. Check DNS, the certificate and the route to /github/webhook.
See https://pullcue.dev/docs/installation/troubleshooting/.

Priority: Error
Server: PullCue 0.1.0 at pullcue.example.com
Status: Open
```

- **The last three lines are in small print,** so that it is clear where one alert ends and the next begins.
- **There are two levels.** An error, marked 🚨, stops PullCue working for everyone, or makes it unsafe. A warning, marked ⚠️, stops part of it, or soon will.
- **Each problem makes one message.** PullCue does not repeat it while the problem lasts, however often it restarts and however many copies are running.
- **Nobody is mentioned.** To be told of every alert, set your own Slack notifications for the channel to all new messages.
- **When the problem is over, the same message is edited,** 10 to 15 minutes later. Its first line becomes "✅ Resolved: Webhooks are failing", and its status says when, and how long after the alert. The priority stays. There is no new message. "Webhooks are failing" is over only once PullCue has accepted a webhook, so after a fix it can stay open until something next happens on GitHub.

PullCue looks for problems every five minutes. How soon it tells you depends on the problem:

| Problem | Reported |
|---|---|
| The GitHub App is public | At the next check after it is made public, and at once when PullCue starts |
| Webhooks are failing | 20 to 40 minutes after the first failure. PullCue first asks GitHub to send at least one of them again, which often puts it right |
| PullCue cannot ask GitHub what changed | After about an hour and a quarter |
| Any other | After 10 to 15 minutes, so that one that comes and goes is not reported |

## What is reported

The alert itself says what to do. [Troubleshooting](troubleshooting.md) has more on most of these. The last column is the name the problem has in PullCue's log.

| Alert | Level | What it means | In the log |
|---|---|---|---|
| The GitHub App is public | Error | Anyone can install your GitHub App and send you their webhooks. PullCue uninstalls itself from their accounts, and the GitHub App should be private | `github-public` |
| GitHub refuses the GitHub App's credentials | Error | The private key has been deleted, or the GitHub App has. PullCue sends no notifications | `github-credentials` |
| The GitHub App lacks something this release needs | Warning | A permission or an event is missing. After an upgrade, an owner may still have to [approve it](maintenance.md#new-permissions-after-an-upgrade) | `github-registration` |
| The GitHub App is not installed | Error | It is installed nowhere, or not on the account that owns it, so PullCue sees no repositories | `github-installations` |
| An installation of the GitHub App is suspended | Warning | Someone suspended it on one of your accounts, and GitHub sends nothing from there | `github-suspended` |
| PullCue could not uninstall itself from another account | Warning | The GitHub App is installed on an account that does not own it. PullCue tries every 5 minutes to uninstall itself, and has not managed to. The log says why. PullCue ignores everything from that account | `github-ignored` |
| Webhooks are failing | Error | GitHub cannot reach PullCue, or PullCue does not accept what it sends | `webhooks` |
| The Slack App is not set up as this release needs | Warning | The bot lacks a scope | `slack-install` |
| The Slack App has been added to no workspace | Error | On Enterprise Grid, an Org Admin has still to add it to a workspace. Nobody can use it until then. PullCue may not be able to post this one, but the status page shows it | `slack-workspaces` |
| PullCue cannot ask GitHub what changed | Warning | Every few minutes PullCue asks GitHub which pull requests changed, to find what it was not sent. For more than an hour and a quarter it has not finished that for an account, or has not been able to check a pull request there. Some notifications may be late or never be sent | `catchup` |
| A copy of PullCue is not connected to Slack | Error | `/pullcue` and the Home tab may not answer. Notifications are still sent | `socket` |

## What alerts cannot tell you

**A quiet channel does not prove that PullCue is healthy.** Only a running PullCue that can reach Slack can post an alert. You get none when:

- **PullCue is stopped, or keeps exiting.** Have something else watch it: your orchestrator's own alerting, or a monitor on your network that asks `/healthz`, which answers 200 while PullCue is running.
- **PullCue is in setup mode.** `/healthz` answers then too. PullCue stays in setup mode until you [remove the setup token](verify.md#1-remove-the-setup-token). Without the token, it exits when its credentials are missing or refused, and your monitor sees that.
- **Slack is down, or refuses the bot token.** The log says so, and so does the status page, whose row "Notifications" says how many are waiting.
- **PullCue cannot read its data store.** It cannot know what it has already posted, so it posts nothing rather than repeat itself. The log says so.
- **Only some webhooks fail.** The alert is for when none is accepted any more. If every `pull_request` webhook fails while `check_run` webhooks are accepted, there is no alert. The status page says how many of the recent webhooks were accepted, and [GitHub's own record](troubleshooting.md#github) shows each one.
- **The GitHub App has more permissions than PullCue needs.** PullCue works all the same. The log and the status page say so.
- **A proxy in front of PullCue answers webhooks with 400.** PullCue takes that for its own answer to a webhook it cannot read, which is not worth sending again. The status page does show it.

## Changing where alerts go

Set the variable to the new ID and restart PullCue. The new channel gets its own first message, but **it is not told of problems that are already open.** Those alerts stay in the old channel, and are marked as resolved there. Look at the status page when you move, to see what is wrong now.

To turn alerts off, remove the variable and restart PullCue. Alerts that are open then stay as they are.

## Next

- [Troubleshooting](troubleshooting.md)
- [Upgrades and later changes](maintenance.md)
