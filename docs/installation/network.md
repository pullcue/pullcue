# Network access

PullCue serves everything on one address, its base URL, except its status page, which is there only if you choose, and its metrics. Only one path has to be reachable from the internet. This page says who needs each path, what PullCue connects out to, and how HTTPS is served.

## Paths

| Path | Who must reach it | When |
|---|---|---|
| `/github/webhook` | GitHub | Always. For github.com this means the internet |
| `/github/connect` | Your users' browsers | When a person links their GitHub account with `/pullcue connect`, and when someone [signs in to see the status page](status-page.md#with-a-sign-in-with-github) |
| `/github/installed` | The browsers of the people doing the install | When GitHub sends them back after installing the GitHub App. Outside setup mode it says PullCue is installed, or, to someone who installed the GitHub App on an account that does not own it, that PullCue uninstalls itself from there |
| `/setup` | The browsers of the people doing the install | During setup only. Outside setup mode it answers "not found" |
| `/status` | Whoever runs PullCue | When checking on it. Served on a port of its own, and on your address only if you choose. See [The status page](#the-status-page) |
| `/healthz` | Your orchestrator or load balancer | For health checks |

In practice:

- **Route `/github/` and `/setup`** on your address to PullCue. The Helm chart's Ingress does this.
- **Keep `/healthz` internal,** and leave `/status` out, unless you have PullCue [ask for a sign-in with GitHub](status-page.md#with-a-sign-in-with-github) or put the page [behind a sign-in of your own](status-page.md#behind-a-sign-in-of-your-own).
- **`/github/connect` can be internal.** Only your users' browsers open it, so linking works on your network or VPN.
- **The setup page is protected by the setup token** and by HTTPS. It shows the GitHub App's secrets, and the Slack App's, to the person setting each one up, and PullCue stores neither.

## The status page

`/status` is [the status page](status-page.md), for whoever runs PullCue. Once PullCue has left setup mode, it serves the page on a port of its own, 8081, over plain HTTP. The port listens on `127.0.0.1`, so only the machine PullCue runs on, or its pod, can reach it.

The page asks for no sign-in on that port, so never route the port from outside. On your address, `/status` answers "not found" unless you choose one of the [two ways to have the page there](status-page.md#have-the-page-at-your-address).

## The metrics

`/metrics` is there only if you turn the [metrics for Prometheus](metrics.md) on. It is on a port of its own, which serves nothing else, over plain HTTP and without a sign-in. Only Prometheus has to reach that port, so never route it from outside. On your address, `/metrics` answers "not found".

## Restricting the webhook path

GitHub publishes the addresses its webhooks come from, as the `hooks` list at `https://api.github.com/meta`. You can allow only those at your ingress or firewall for `/github/webhook`.

PullCue also checks every webhook's signature against the webhook secret and refuses any that do not match.

## Outbound connections

PullCue connects out to:

- **GitHub,** over HTTPS: its API at `api.github.com`, and `github.com` itself, which PullCue calls when a person links their GitHub account or signs in to see the status page, and to check an enterprise's name on the setup page. With GitHub Enterprise Server, both are your server, and the name is not checked.
- **Slack's API,** over HTTPS, and a websocket to Slack that it keeps open. Slack's events and commands arrive over that websocket, which is why Slack needs no route in to you.
- **Your data store,** if you use one other than the built-in file. [Cloud Firestore](datastore-firestore.md) is `firestore.googleapis.com`, over HTTPS. With a key file, PullCue also gets its tokens from `oauth2.googleapis.com`. [Postgres](datastore-postgres.md) is your own server, on the port in the store's address, usually 5432. With IAM login on Cloud SQL, PullCue also gets tokens from Google: on Google Cloud from the machine's metadata server, and with a key file from `oauth2.googleapis.com`.

## HTTPS

GitHub and your users' browsers reach PullCue over HTTPS. PullCue can sit behind something that serves HTTPS, or serve it itself.

| Arrangement | How | Suits |
|---|---|---|
| Something in front serves HTTPS | PullCue listens on plain HTTP, port 8080. This is the default | Kubernetes behind an ingress, a container or server behind a reverse proxy, a tunnel |
| PullCue serves HTTPS | Set `PULLCUE_TLS_CERT_FILE` and `PULLCUE_TLS_KEY_FILE` to the paths of your certificate and key | A server with nothing in front of it |

When PullCue serves HTTPS itself:

- **You supply the certificate.** PullCue does not obtain or renew certificates. A tool such as certbot, or your own certificate authority, keeps the two files current.
- **Restart PullCue after a renewal.** It reads the files when it starts and does not watch them. With certbot, a deploy hook that runs `systemctl restart pullcue` does this.
- **The user that runs PullCue must be able to read both files.** The key is a secret, so nobody else should.
- **Set the port** with `PULLCUE_LISTEN_ADDR`, for example `:443`. The packaged service is allowed to use ports below 1024. The status page stays on its own port.

On Kubernetes, to have PullCue serve HTTPS inside the cluster, give the chart the name of a TLS Secret, such as one that cert-manager maintains, as `tls.secretName`. The chart mounts it and sets the two variables. Your ingress must then reach PullCue over HTTPS, or every request gets an error. With ingress-nginx, add the annotation `nginx.ingress.kubernetes.io/backend-protocol: HTTPS` to `ingress.annotations`.
