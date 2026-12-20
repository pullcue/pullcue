# Start and verify

Once PullCue has the secrets of both halves, it is ready to start work. This page takes it out of setup mode, checks that it starts, and tries it in Slack.

## 1. Remove the setup token

If you have already removed the token, as your store's page describes, go on to [step 2](#2-read-the-log).

Open the setup page once more. Both cards should say "Working". If one does not, the card gives the reason. See [Troubleshooting](troubleshooting.md#the-setup-page).

PullCue is in setup mode for as long as it has a setup token, even when everything works, and it sends nothing while it is. Remove the token, or set it to nothing, and restart PullCue. Each store's page has the commands:

- [Kubernetes Secrets, with kubectl](secrets-kubectl.md#remove-the-setup-token)
- [Doppler](secrets-doppler.md#remove-the-setup-token)
- [An env file](secrets-env-file.md#remove-the-setup-token)
- [Another secret manager](secrets-other.md#remove-the-setup-token)

PullCue then starts work, and the setup page answers "not found".

## 2. Read the log

| Way of running | Command |
|---|---|
| Kubernetes | `kubectl -n pullcue logs deployment/pullcue` |
| Container | `docker logs pullcue` |
| Package | `journalctl -u pullcue` |

The log may also hold earlier starts, from before you removed the token. The last start begins at the last `configuration loaded`. A healthy one has these lines, in this order:

| Line | Meaning |
|---|---|
| `configuration loaded` | The settings and secrets were read |
| `GitHub App registration checked` | GitHub accepted the GitHub App's credentials, and its permissions and events are what PullCue needs |
| `Slack install checked` | Slack accepted the bot token |
| `listening` | PullCue is serving its address |
| `Slack socket connected` | Slack accepted the app-level token, and commands can now arrive |

If the log ends with an error, PullCue exited. The error says why, and [Troubleshooting](troubleshooting.md#starting) says what to do. Otherwise, if the last start has the line `in setup mode`, PullCue still has the setup token. Go back to step 1.

## 3. Open the status page

The status page is for whoever runs PullCue. It is at `/status` on a port of its own, 8081, which only the machine PullCue runs on can reach. It asks for no sign-in. Your address does not serve it, unless you chose one of the [two ways to have it there](network.md#the-status-page).

On Kubernetes, forward the port and open `http://localhost:8081/status`:

```sh
kubectl -n pullcue port-forward deployment/pullcue 8081:8081
```

On a container host or a server, open `http://localhost:8081/status` from that machine. To use the browser on your own computer, forward the port over SSH first, with your server's name, and open the same address:

```sh
ssh -L 8081:127.0.0.1:8081 pullcue.example.com
```

If you set `PULLCUE_STATUS_GITHUB_TEAM`, and `/status` on your address is routed to PullCue, open it there instead, such as `https://pullcue.example.com/status`, and sign in with GitHub. Getting in also proves that the GitHub App's client secret is right. If you cannot get in, open the page on port 8081 as above. It needs no sign-in, and says who can sign in.

The page shows:

| Item | What you want to see |
|---|---|
| GitHub App | Its name and owner, with no permission or event reported missing, and no red warning at the top of the page that the GitHub App is public |
| Webhooks | GitHub's most recent webhooks and whether PullCue accepted them, with the newest accepted. This proves GitHub can reach your address and that the webhook secret is right |
| Installations | Each organisation the GitHub App is installed on, and how many repositories PullCue can see. None reported as ignored |
| Slack | Whether the Slack App is installed to one workspace or to an organisation. For an organisation, the workspaces it has been added to |
| Alerts | That they are off, unless you have turned on [alerts in Slack](alerts.md). Then, where they go and, for a channel, no problem reported |
| This page | Who can read the page. Not served on the main port, unless you chose that. With `PULLCUE_STATUS_GITHUB_TEAM` set, who can sign in, and no red line saying that nobody can. In a container the local port is in red, because its address is not loopback. That is expected, as long as Docker publishes the port as `127.0.0.1:8081:8081` |
| This copy | That the socket is connected. Each running copy of PullCue has its own connection to Slack, so this is about the copy that drew the page |

## 4. Try it in Slack

1. **Run the command.** In any channel, type `/pullcue`. PullCue answers with a short help message that only you can see.
2. **Link your accounts.** Type `/pullcue connect` and follow the link. GitHub asks you to authorise, PullCue asks you to confirm the two accounts, and then confirms in a direct message.
3. **Add PullCue to a channel.** In a test channel, type `/invite @PullCue`.
4. **Add a rule.** In that channel, type `/pullcue add`. A form opens. Name a repository the GitHub App can see, and save.
5. **Open a pull request** in that repository. PullCue posts it in the channel.

## 5. Tidy up

- **Delete the block files,** `pullcue-github-secrets.env` and `pullcue-slack-secrets.env`, wherever copies remain.
- **Delete the configuration token,** if you created the Slack App from the setup page and have not deleted the token yet. On [api.slack.com/apps](https://api.slack.com/apps), under **Your App Configuration Tokens**, click the bin beside it.

## 6. Tell your team

Nobody else installs anything. Each person needs to know three things:

- **`/pullcue connect`** links their GitHub account, once. They have to be members of the GitHub organisation. Outside collaborators get a "page not found" page from GitHub. See [Troubleshooting](troubleshooting.md#github).
- **PullCue's Home tab** in Slack is where they choose their own notifications.
- **`/pullcue add`** and **`/pullcue list`**, typed in a channel, manage what is posted there. PullCue has to be invited to the channel first.

There is no admin. Anyone whose GitHub account can read a repository can send its pull requests to a channel.

## Next

- [Alerts in Slack](alerts.md), to be told when something is wrong with your deployment
- [Upgrades and later changes](maintenance.md)
- [Troubleshooting](troubleshooting.md)
