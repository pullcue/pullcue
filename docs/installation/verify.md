# Start and verify

Once PullCue has the secrets of both halves and has restarted, it leaves setup mode and starts work. This page checks that it did, and tries it in Slack.

## 1. Read the log

| Way of running | Command |
|---|---|
| Kubernetes | `kubectl -n pullcue logs deployment/pullcue` |
| Container | `docker logs pullcue` |
| Package | `journalctl -u pullcue` |

A healthy start has these lines, in this order:

| Line | Meaning |
|---|---|
| `configuration loaded` | The settings and secrets were read |
| `GitHub App registration checked` | GitHub accepted the GitHub App's credentials, and its permissions and events are what PullCue needs |
| `Slack install checked` | Slack accepted the bot token |
| `listening` | PullCue is serving its address |
| `Slack socket connected` | Slack accepted the app-level token, and commands can now arrive |

If the log says PullCue is still in setup mode, a half is missing or wrong. Open the setup page, which says which and why, and see [Troubleshooting](troubleshooting.md#the-setup-page).

## 2. Open the status page

The status page is at `/status`. It is meant for whoever runs PullCue, so it is not routed from outside.

On Kubernetes, forward a port and open `http://localhost:8080/status`:

```sh
kubectl -n pullcue port-forward service/pullcue 8080:8080
```

On a container host or a server, open `http://localhost:8080/status` from that machine.

The page shows:

| Item | What you want to see |
|---|---|
| GitHub App | Its name and owner, with no permission or event reported missing, and no red warning at the top of the page that the GitHub App is public |
| Webhooks | GitHub's most recent webhooks and whether PullCue accepted them, with the newest accepted. This proves GitHub can reach your address and that the webhook secret is right |
| Installations | Each organisation the GitHub App is installed on, and how many repositories PullCue can see. None reported as ignored |
| Slack | Whether the Slack App is installed to one workspace or to an organisation. For an organisation, the workspaces it has been added to |
| Alerts | That they are off, unless you have turned on [alerts in Slack](alerts.md). Then, where they go and, for a channel, no problem reported |
| This copy | That the socket is connected. Each running copy of PullCue has its own connection to Slack, so this is about the copy that drew the page |

## 3. Try it in Slack

1. **Run the command.** In any channel, type `/pullcue`. PullCue answers with a short help message that only you can see.
2. **Link your accounts.** Type `/pullcue connect` and follow the link. GitHub asks you to authorise, PullCue asks you to confirm the two accounts, and then confirms in a direct message.
3. **Add PullCue to a channel.** In a test channel, type `/invite @PullCue`.
4. **Add a rule.** In that channel, type `/pullcue add`. A form opens. Name a repository the GitHub App can see, and save.
5. **Open a pull request** in that repository. PullCue posts it in the channel.

## 4. Tidy up

- **Remove the setup token.** It has no further use. Each store's page says how: [kubectl](secrets-kubectl.md#remove-the-setup-token), [Doppler](secrets-doppler.md#remove-the-setup-token), [env file](secrets-env-file.md#remove-the-setup-token), [another secret manager](secrets-other.md#remove-the-setup-token).
- **Delete the block files,** `pullcue-github-secrets.env` and `pullcue-slack-secrets.env`, wherever copies remain.
- **Delete the configuration token,** if you created the Slack App from the setup page and have not deleted the token yet. On [api.slack.com/apps](https://api.slack.com/apps), under **Your App Configuration Tokens**, click the bin beside it.

## 5. Tell your team

Nobody else installs anything. Each person needs to know three things:

- **`/pullcue connect`** links their GitHub account, once.
- **PullCue's Home tab** in Slack is where they choose their own notifications.
- **`/pullcue add`** and **`/pullcue list`**, typed in a channel, manage what is posted there. PullCue has to be invited to the channel first.

There is no admin. Anyone whose GitHub account can read a repository can send its pull requests to a channel.

## Next

- [Alerts in Slack](alerts.md), to be told when something is wrong with your deployment
- [Upgrades and later changes](maintenance.md)
- [Troubleshooting](troubleshooting.md)
