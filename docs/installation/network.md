# Network access

PullCue serves everything on one address, its base URL, except its status page, which is there only if you choose. Only one path has to be reachable from the internet. This page says who needs each path, what PullCue connects out to, and how HTTPS is served.

## Paths

| Path | Who must reach it | When |
|---|---|---|
| `/github/webhook` | GitHub | Always. For github.com this means the internet |
| `/github/callback` | Your users' browsers | When a person links their GitHub account with `/pullcue connect` |
| `/github/installed` | The browsers of the people doing the install | When GitHub sends them back after installing the GitHub App. Outside setup mode it says PullCue is installed |
| `/setup` | The browsers of the people doing the install | During setup only. Outside setup mode it answers "not found" |
| `/status` | Whoever runs PullCue | When checking on it. Served on a port of its own, and on your address only if you choose. See [The status page](#the-status-page) |
| `/healthz` | Your orchestrator or load balancer | For health checks |

In practice:

- **Route `/github/` and `/setup`** on your address to PullCue. The Helm chart's ingress does exactly this.
- **Keep `/healthz` internal,** and leave `/status` out, unless you put it [behind a sign-in of your own](#behind-a-sign-in-of-your-own).
- **The callback can be internal.** If your users reach PullCue's address only on your network or VPN, linking still works, because GitHub redirects the user's own browser there.
- **The setup page is protected by the setup token** and by HTTPS. It shows the GitHub App's secrets, and the Slack App's, to the person setting each one up, and PullCue stores neither.

## The status page

Once PullCue has left setup mode, it listens on two ports:

| Port | What it serves | Who can reach it |
|---|---|---|
| The main port, 8080 | Every path above but `/status`, which answers "not found" there unless you set `PULLCUE_STATUS_BEHIND_PROXY` | Whoever you route to it |
| The local port, 8081 | `/status` and nothing else, always over plain HTTP | Only the machine PullCue runs on, or its pod, because it listens on `127.0.0.1` |

- **The local port asks for no sign-in.** Whoever can reach it can read the status page, so never route it from outside.
- **To open the page,** use a browser on that machine, or forward the port to your own. On Kubernetes that is `kubectl port-forward`. See [Start and verify](verify.md#2-open-the-status-page).
- **`PULLCUE_STATUS_LISTEN_ADDR` moves the local port.** Docker needs this, because it cannot publish a port that listens only inside the container. See [Deploy as a container](container.md#1-write-the-two-configuration-files). On Kubernetes, leave it unset: a port-forward works without it, and the rest of the cluster could reach the page with it.
- **PullCue warns in its log,** and on the status page, when the address is not a loopback one such as `127.0.0.1`. Other machines may then be able to reach the page, unless something else stops them.

### Behind a sign-in of your own

If you already run something that makes people sign in, such as an identity-aware proxy, it can protect the status page. Set `PULLCUE_STATUS_BEHIND_PROXY=true`, and the main port serves `/status` too, so that people can open the page at your address. The local port stays as it is.

- **PullCue then checks nothing.** It shows the page to every request for `/status`, and does not look for a sign that your proxy let the person in. Set the variable only once the page is protected.
- **Nobody should be able to go round the proxy.** Whoever can reach port 8080 directly can read the page. On Kubernetes that is every pod in the cluster, unless a network policy stops them. With Docker, publish the port as `-p 127.0.0.1:8080:8080` when the proxy is on the same machine. Otherwise close the port to everything but the proxy.
- **Let only `/github/` and `/setup` through without a sign-in.** GitHub cannot sign in, so `/github/webhook` has to stay open. Have the proxy refuse every other path, or ask for the sign-in there.
- **Do not forward every path and ask for a sign-in only on `/status`.** The same path can be written in other ways, such as `/%73tatus`, which PullCue answers and a proxy may not recognize.
- **On Kubernetes, the protected route is yours to make.** The chart's Ingress does not route `/status`, because the annotations that ask for a sign-in apply to every path of an Ingress, the webhook among them. Make a second Ingress, or a route of another kind, that asks for your sign-in and sends `/status` to the Service `pullcue`, port 8080.

## Restricting the webhook path

GitHub publishes the addresses its webhooks come from, as the `hooks` list at `https://api.github.com/meta`. You can allow only those at your ingress or firewall for `/github/webhook`.

PullCue also checks every webhook's signature against the webhook secret and refuses any that do not match.

## Outbound connections

PullCue connects out to:

- **GitHub's API,** over HTTPS.
- **Slack's API,** over HTTPS, and a websocket to Slack that it keeps open. Slack's events and commands arrive over that websocket, which is why Slack needs no route in to you.
- **Your data store,** if you use one other than the built-in file. [Cloud Firestore](datastore-firestore.md) is `firestore.googleapis.com`, over HTTPS. With a key file, PullCue also gets its tokens from `oauth2.googleapis.com`.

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
