# Store the secrets in Doppler

This page keeps PullCue's secrets in Doppler and delivers them to Kubernetes with Doppler's operator. It follows [Deploy on Kubernetes](kubernetes.md) and uses its names: the namespace `pullcue` and the release `pullcue`.

Doppler stays the one place the secrets live. The operator copies them into a Kubernetes Secret that it manages, and PullCue reads that Secret. PullCue never writes to it.

## Before you start

- [Doppler's Kubernetes operator](https://docs.doppler.com/docs/kubernetes-operator) is installed in the cluster.
- A Doppler project and config for PullCue. This page calls them `pullcue` and `prd`.

## 1. Put the blocks into Doppler

Upload each block when it arrives:

```sh
doppler secrets upload pullcue-github-secrets.env --project pullcue --config prd
doppler secrets upload pullcue-slack-secrets.env --project pullcue --config prd
rm pullcue-github-secrets.env pullcue-slack-secrets.env
```

Or enter the values in Doppler's dashboard. The names are the ones on the left of each line in the block.

**Someone with access to Doppler can skip the handover.** A Slack admin who can reach the config can type the two Slack tokens straight into Doppler, and no block needs to pass between people.

## 2. Give the operator access

Create a service token for the `prd` config in Doppler, then store it where the operator can read it:

```sh
kubectl create secret generic pullcue-doppler-token \
  --namespace doppler-operator-system \
  --from-literal=serviceToken=<the service token>
```

## 3. Create the DopplerSecret

Save this as `pullcue-doppler.yaml` and apply it with `kubectl apply -f pullcue-doppler.yaml`:

```yaml
apiVersion: secrets.doppler.com/v1alpha1
kind: DopplerSecret
metadata:
  name: pullcue
  namespace: doppler-operator-system
spec:
  tokenSecret:
    name: pullcue-doppler-token
  project: pullcue
  config: prd
  managedSecret:
    name: pullcue-doppler
    namespace: pullcue
    type: Opaque
```

The operator creates the Secret `pullcue-doppler` in the `pullcue` namespace and keeps it in step with Doppler, checking once a minute.

## 4. Point the chart at it

Add this to your `values.yaml`:

```yaml
secretNames:
  - pullcue-setup
  - pullcue-doppler

deploymentAnnotations:
  secrets.doppler.com/reload: "true"
```

Then apply it:

```sh
helm upgrade pullcue oci://ghcr.io/pullcue/charts/pullcue \
  --namespace pullcue --values values.yaml
```

- **`secretNames`** replaces the chart's default list with the setup token's Secret and the one Doppler manages.
- **The annotation** makes the operator restart PullCue whenever the secrets change in Doppler.

## What happens next

You do not restart PullCue by hand. Within about a minute of a change in Doppler, the operator updates the Secret and restarts PullCue.

After each restart, the setup page shows whether that half works. PullCue stays in setup mode, with both halves too, until you remove the setup token.

Doppler adds a few variables of its own to the Secret, such as `DOPPLER_PROJECT`. PullCue ignores variables it does not know.

## Remove the setup token

This is the step that starts PullCue. Once the setup page shows both halves as working, take the setup token's Secret out of the list in `values.yaml`:

```yaml
secretNames:
  - pullcue-doppler
```

Then delete the Secret and apply the values, which restarts PullCue without the token:

```sh
kubectl -n pullcue delete secret pullcue-setup
helm upgrade pullcue oci://ghcr.io/pullcue/charts/pullcue \
  --namespace pullcue --values values.yaml
```

Then go on to [Read the log](verify.md#2-read-the-log).

## Doppler without Kubernetes

On a server, start PullCue through Doppler's command line, which sets the variables for it:

```sh
doppler run --project pullcue --config prd -- pullcue
```

To remove the setup token, delete `PULLCUE_SETUP_TOKEN` from where you put it, Doppler or `secrets.env`, and start PullCue again.

## Next

[Start and verify](verify.md).
