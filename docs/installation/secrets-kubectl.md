# Store the secrets in Kubernetes Secrets

This page stores the two blocks as plain Kubernetes Secrets with `kubectl`. It follows [Deploy on Kubernetes](kubernetes.md) and uses its names: the namespace `pullcue` and the release `pullcue`.

The chart loads its secrets from three Secrets, each optional until it exists:

| Secret | Holds |
|---|---|
| `pullcue-setup` | The setup token. You created it when you deployed |
| `pullcue-github` | The GitHub block |
| `pullcue-slack` | The Slack block |

Each half has its own Secret, so you can store one when it arrives without touching the other.

## Store the GitHub block

```sh
kubectl -n pullcue create secret generic pullcue-github --from-env-file=github.env
kubectl -n pullcue rollout restart deployment/pullcue
rm github.env
```

## Store the Slack block

```sh
kubectl -n pullcue create secret generic pullcue-slack --from-env-file=slack.env
kubectl -n pullcue rollout restart deployment/pullcue
rm slack.env
```

After the first of the two, Pull Cue is still in setup mode and the setup page shows that half as working. After the second, Pull Cue leaves setup mode. Go on to [Start and verify](verify.md).

## Remove the setup token

Once Pull Cue is working, the setup token has no further use:

```sh
kubectl -n pullcue delete secret pullcue-setup
```

## Replacing a block later

To store a new value, for example after rotating a token, write the block to a file and replace the Secret:

```sh
kubectl -n pullcue create secret generic pullcue-slack --from-env-file=slack.env \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl -n pullcue rollout restart deployment/pullcue
rm slack.env
```

## If your Secrets live in Git

With Sealed Secrets, SOPS or a similar tool, produce the same two Secrets, `pullcue-github` and `pullcue-slack`, with the variable names as their keys. For example, with Sealed Secrets:

```sh
kubectl -n pullcue create secret generic pullcue-github --from-env-file=github.env \
  --dry-run=client -o yaml | kubeseal -o yaml > pullcue-github.sealed.yaml
```

Restart Pull Cue after the Secret reaches the cluster.

## Next

[Start and verify](verify.md).
