# Network access

Pull Cue serves everything on one address, its base URL. Only one path has to be reachable from the internet. This page says who needs each path, what Pull Cue connects out to, and how HTTPS is served.

## Paths

| Path | Who must reach it | When |
|---|---|---|
| `/github/webhook` | GitHub | Always. For github.com this means the internet |
| `/github/callback` | Your users' browsers | When a person links their GitHub account with `/pullcue connect` |
| `/setup` | The browsers of the people doing the install | During setup only. Outside setup mode it answers "not found" |
| `/status` | Whoever runs Pull Cue | When checking on it. Keep it internal |
| `/healthz` | Your orchestrator or load balancer | For health checks |

In practice:

- **Route `/github/` and `/setup`** on your address to Pull Cue. The Helm chart's ingress does exactly this.
- **Keep `/status` and `/healthz` internal.** On Kubernetes, reach the status page with a port-forward. See [Start and verify](verify.md#2-open-the-status-page).
- **The callback can be internal.** If your users reach Pull Cue's address only on your network or VPN, linking still works, because GitHub redirects the user's own browser there.
- **The setup page is protected by the setup token** and by HTTPS. It shows a secret once, to the person who has just created the GitHub App, and stores nothing.

## Restricting the webhook path

GitHub publishes the addresses its webhooks come from, as the `hooks` list at `https://api.github.com/meta`. You can allow only those at your ingress or firewall for `/github/webhook`.

Pull Cue also checks every webhook's signature against the webhook secret and refuses any that do not match.

## Outbound connections

Pull Cue connects out to:

- **GitHub's API,** over HTTPS.
- **Slack's API,** over HTTPS, and a websocket to Slack that it keeps open. Slack's events and commands arrive over that websocket, which is why Slack needs no route in to you.
- **Your data store,** if you use one other than the built-in file.

## HTTPS

GitHub and your users' browsers reach Pull Cue over HTTPS. Pull Cue can sit behind something that serves HTTPS, or serve it itself.

| Arrangement | How | Suits |
|---|---|---|
| Something in front serves HTTPS | Pull Cue listens on plain HTTP, port 8080. This is the default | Kubernetes behind an ingress, a container or server behind a reverse proxy, a tunnel |
| Pull Cue serves HTTPS | Set `PULLCUE_TLS_CERT_FILE` and `PULLCUE_TLS_KEY_FILE` to the paths of your certificate and key | A server with nothing in front of it |

When Pull Cue serves HTTPS itself:

- **You supply the certificate.** Pull Cue does not obtain or renew certificates. A tool such as certbot, or your own certificate authority, keeps the two files current.
- **Restart Pull Cue after a renewal.** It reads the files when it starts and does not watch them. With certbot, a deploy hook that runs `systemctl restart pullcue` does this.
- **The user that runs Pull Cue must be able to read both files.** The key is a secret, so nobody else should.
- **Set the port** with `PULLCUE_LISTEN_ADDR`, for example `:443`. The packaged service is allowed to use ports below 1024.

On Kubernetes, to have Pull Cue serve HTTPS inside the cluster, give the chart the name of a TLS Secret, such as one that cert-manager maintains, as `tls.secretName`. The chart mounts it and sets the two variables.
