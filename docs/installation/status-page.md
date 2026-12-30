# The status page

The status page shows whether PullCue is working: what GitHub and Slack say about the two apps, whether webhooks arrive, whether PullCue is connected to Slack, and what is waiting to be sent. It is for whoever runs PullCue. This page says how to open it, what it shows, and how to have it at your address.

## Open the page

The page is at `/status` on a port of its own, 8081, which only the machine PullCue runs on can reach. It asks for no sign-in. PullCue serves it once it has left setup mode.

<!-- tabs -->
- **Package, tarball or container.** Open `http://localhost:8081/status` from the machine PullCue runs on. To use the browser on your own computer, forward the port over SSH first, with your server's name, and open the same address:

  ```sh
  ssh -L 8081:127.0.0.1:8081 pullcue.example.com
  ```

- **Kubernetes.** Forward the port and open `http://localhost:8081/status`:

  ```sh
  kubectl -n pullcue port-forward deployment/pullcue 8081:8081
  ```

<!-- /tabs -->

If you have [the page at your address](#have-the-page-at-your-address), open it there instead, such as `https://pullcue.example.com/status`.

If the page does not open, see [Troubleshooting](troubleshooting.md#starting).

## What the page shows

PullCue checks everything each time the page is opened, so reload it to see the current state. The page starts with one line: "Everything is working.", or how many things need attention, with a link to each. Under it are three tables, GitHub, Slack and PullCue. A row with a tick is working, and a row with a cross has a line in red that says what is wrong.

| Row | What you want to see |
|---|---|
| GitHub App | Its name and owner, and that it has every permission and event PullCue needs. A red line says that one is missing, that the GitHub App has more permissions than PullCue needs, or that the GitHub App is public and how to make it private |
| Installed on | Each account the GitHub App is installed on, such as `github.com/acme`, and how many repositories PullCue can see there. An account that does not own the GitHub App is named in red until PullCue has uninstalled itself from there |
| Webhooks | How many of GitHub's most recent webhooks PullCue accepted, and that the latest arrived. This proves GitHub can reach your address and that the webhook secret is right. Trouble with Slack does not show here, because PullCue accepts a webhook before it sends anything about it. Just after setup, the row can say that the latest webhook was sent while PullCue was being set up. PullCue asks GitHub for it again about a minute after it starts |
| Missed webhooks | Every few minutes PullCue asks GitHub which pull requests changed, in case a webhook did not arrive. The row says when that was last finished. If the GitHub App is installed on several accounts, it is the time of the one that was finished longest ago. For the first few minutes after setup, the row says that PullCue has not finished asking yet. A red line appears when it has not finished for an account for more than an hour and a quarter, or has not been able to check a pull request for that long |
| Slack App | The workspace the Slack App is installed in, or that it is installed for a whole Enterprise Grid organisation, and then the workspaces it has been added to |
| Connection to Slack | That PullCue is connected, and since when. Without the connection, `/pullcue` and the Home tab may not answer |
| Notifications | "No notifications are waiting to be sent.", or a few that have waited a moment. A red line says since when PullCue has not been able to send to Slack, and why, or that it could not read what is waiting. See [What the row "Notifications" shows](#what-the-row-notifications-shows) |
| Alerts | That they are off, with a dash in place of the tick, unless you have turned on [alerts in Slack](alerts.md). Then, where they go and no problem reported. A red line says that PullCue is not in the channel, or that the Slack account of the person who gets them has been deactivated |
| Version | The version of PullCue, and since when it has been running |
| This page | Who can open the page. That it cannot be opened at your address, unless you chose that. With `PULLCUE_STATUS_GITHUB_TEAM` set, who can sign in, and no red line saying that nobody can. In a container the first line says that anyone who can reach the local port can open the page, because its address is not loopback. That is expected, as long as Docker publishes the port as `127.0.0.1:8081:8081` |

If you run several copies of PullCue, each has its own connection to Slack. The rows "Connection to Slack" and "Version", what "Notifications" says about sending, how many notifications "Missed webhooks" counts, what it says about GitHub's limits and whether the last alert could be posted are about the copy that answered your request.

To be told of a problem without opening the page, turn on [alerts in Slack](alerts.md).

### What the row "Notifications" shows

PullCue keeps each notification in its data store until Slack has taken it. The row says what is there:

- **How many are waiting,** for how many people and channels, and how long the oldest has waited. A post for a channel notification with "Skip if labelled" waits a minute elsewhere first, and is not counted here.
- **Late notifications that are held back** appear after an outage of more than 30 minutes. PullCue holds what is late for up to 10 minutes, until it has asked GitHub about everything, and then [sends each person and channel one message](maintenance.md#stopping-and-restarting).
- **That PullCue has not been able to send to Slack,** in red, with the time since when, Slack's last answer and what PullCue found out about the cause. PullCue tries again by itself. Once Slack works again, the first try can be about 18 minutes away. [Troubleshooting](troubleshooting.md#slack) says what to do.
- **How many notifications PullCue has dropped since it started:** refused by Slack, or still waiting after 24 hours. The line appears only when there are some. The log has a line for each.

## The two ports

Once PullCue has left setup mode, it listens on two ports:

| Port | What it serves | Who can reach it |
|---|---|---|
| The main port, 8080 | Everything on [Network access](network.md#paths) but `/status`, which answers "not found" there unless you set `PULLCUE_STATUS_GITHUB_TEAM` or `PULLCUE_STATUS_BEHIND_PROXY` | Whoever you route to it |
| The local port, 8081 | `/status` and nothing else, always over plain HTTP | Only the machine PullCue runs on, or its pod, because it listens on `127.0.0.1` |

If you turn on the [metrics for Prometheus](metrics.md), PullCue serves them on a third port.

- **The local port asks for no sign-in.** Whoever can reach it can read the status page, so never route it from outside.
- **`PULLCUE_STATUS_LISTEN_ADDR` moves the local port.** Docker needs this, because it cannot publish a port that listens only inside the container. See [Deploy as a container](container.md#1-write-the-two-configuration-files). On Kubernetes, leave it unset: a port-forward works without it, and the rest of the cluster could reach the page with it.
- **PullCue warns in its log,** and says so on the status page, when the address is not a loopback one such as `127.0.0.1`. Other machines may then be able to reach the page, unless something else stops them.

## Have the page at your address

To open the page at your address as well, choose one of the two ways below. PullCue does not start with both set. The local port stays as it is in either.

### With a sign-in with GitHub

PullCue can ask people to sign in with GitHub before it shows them the page. Set `PULLCUE_STATUS_GITHUB_TEAM` to who may see it:

| Value | Who may see the page |
|---|---|
| `acme/platform` | The members of the team `platform` in the organisation `acme`, and of its child teams. Write both names as they appear in the team's address on GitHub |
| `*` | Everyone in the organisation PullCue serves, or in any of them if a GitHub enterprise owns the GitHub App. If a personal account owns it, that person alone |

- **Nothing changes on GitHub.** The sign-in uses the GitHub App you already have, with the permissions and the callback address it already has.
- **You may then route `/status` to PullCue from outside,** with everything under it, because PullCue shows the page to nobody who has not signed in. The sign-in also needs `/github/connect`, which is routed already. On Kubernetes, the chart's Ingress routes `/status` too once the variable is in `settings`. See [Deploy on Kubernetes](kubernetes.md#the-status-page-at-your-address).
- **A sign-in lasts 12 hours.** Who is in the team is checked when a person signs in, so someone who leaves it can see the page until their 12 hours are over. PullCue uses GitHub's answer about a person for up to 5 minutes, so a change to the team can take that long to count. Changing `PULLCUE_STATUS_GITHUB_TEAM` signs nobody out either. A new GitHub client secret signs everyone out.
- **The variable holds names.** If you rename the organisation or the team on GitHub, change the variable too and restart PullCue. Until you do, the people you meant cannot sign in, and if another team is given the old name, its members can.
- **It needs PullCue at the root of its address.** With a path in `PULLCUE_BASE_URL`, such as `https://example.com/pullcue`, signing in does not work.
- **Signing in proves the client secret,** which nothing checks when PullCue starts.
- **When nobody can sign in,** open the page on the local port. Its row "This page" says who can sign in, or why nobody can. Its row "Installed on" says whether an organisation has suspended the app, which stops that organisation's members from signing in.

### Behind a sign-in of your own

If you already run something that makes people sign in, such as an identity-aware proxy, it can protect the status page. Set `PULLCUE_STATUS_BEHIND_PROXY=true`, and the main port serves `/status` too, so that people can open the page at your address.

- **PullCue then checks nothing.** It shows the page to every request for `/status`, and does not look for a sign that your proxy let the person in. Set the variable only once the page is protected.
- **Nobody should be able to go round the proxy.** Whoever can reach port 8080 directly can read the page. On Kubernetes that is every pod in the cluster, unless a network policy stops them. With Docker, publish the port as `-p 127.0.0.1:8080:8080` when the proxy is on the same machine. Otherwise close the port to everything but the proxy.
- **Let only `/github/` and `/setup` through without a sign-in.** GitHub cannot sign in, so `/github/webhook` has to stay open. Have the proxy refuse every other path, or ask for the sign-in there.
- **Do not forward every path and ask for a sign-in only on `/status`.** The same path can be written in other ways, such as `/%73tatus`, which PullCue answers and a proxy may not recognise.
- **On Kubernetes, the protected route is yours to make.** The chart's Ingress does not route `/status`, because the annotations that ask for a sign-in apply to every path of an Ingress, the webhook among them. Make a second Ingress, or a route of another kind, that asks for your sign-in and sends `/status` to the Service `pullcue`, port 8080. Beside the chart's Ingress this is safe, because that one forwards only `/github/` and `/setup`, so no other spelling of `/status` gets past your sign-in. [Deploy on Kubernetes](kubernetes.md#behind-a-sign-in-of-your-own) has an example.

## Next

- [Alerts in Slack](alerts.md)
- [Network access](network.md)
- [Troubleshooting](troubleshooting.md)
