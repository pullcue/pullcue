# Deploy on Kubernetes

This page installs PullCue with its Helm chart. At the end PullCue is running in setup mode, ready for the GitHub App and the Slack App to be created.

## Before you start

- A cluster, with `kubectl` and Helm 3.8 or later.
- An ingress controller that serves HTTPS for your address, for example ingress-nginx with cert-manager. If you route traffic another way, see [Using your own ingress](#using-your-own-ingress).
- DNS for your address, such as `pullcue.example.com`, pointing at the ingress.
- A default storage class. PullCue keeps its data in [one small file](datastore-file.md) on a persistent volume. With [Firestore](datastore-firestore.md) it needs no volume, and no storage class: see [If you chose Firestore](#if-you-chose-firestore).

## 1. Create the namespace and the setup token

The setup token is a random value that protects the setup page.

```sh
kubectl create namespace pullcue

kubectl -n pullcue create secret generic pullcue-setup \
  --from-literal=PULLCUE_SETUP_TOKEN="$(openssl rand -hex 32)"
```

## 2. Write your values

Save this as `values.yaml`, with your own address and GitHub organisation:

```yaml
baseURL: https://pullcue.example.com

github:
  owner: example-org

ingress:
  enabled: true
  className: nginx
  annotations:
    cert-manager.io/cluster-issuer: letsencrypt
  tls:
    secretName: pullcue-tls
```

- **`baseURL`** is the address PullCue is served at. The GitHub App is registered with it, so it must be final.
- **`github.owner`** is the organisation, or personal account, that will own the GitHub App.

Every value is listed in [Configuration](configuration.md#helm-values).

### If you chose Firestore

Set Firestore up now, before the install, so that the chart never creates a volume. Follow steps 1 to 3 of [Keep the data in Firestore](datastore-firestore.md), and add the values from its step 4 to `values.yaml`:

```yaml
settings:
  PULLCUE_STORE_URL: firestore://my-project
persistence:
  enabled: false
```

Skip the `helm upgrade` in that step, because step 3 below installs with these values.

PullCue does not open its data store in setup mode. A mistake in the Firestore setup shows only when PullCue leaves setup mode: it exits, and the log says why. See [Troubleshooting](troubleshooting.md#firestore).

You can also install with the built-in file and change to Firestore later. Until PullCue leaves setup mode the volume is empty, so there is nothing to move. After that, the data has to be copied across. See [Moving from the built-in file](datastore-firestore.md#moving-from-the-built-in-file).

## 3. Install the chart

```sh
helm install pullcue oci://ghcr.io/pullcue/charts/pullcue \
  --namespace pullcue --values values.yaml
```

## 4. Check that it is in setup mode

```sh
kubectl -n pullcue rollout status deployment/pullcue
kubectl -n pullcue logs deployment/pullcue
```

The log says that PullCue is in setup mode and gives the address of the setup page.

Open `https://pullcue.example.com/setup`. It asks for the setup token, which you can read back with:

```sh
kubectl -n pullcue get secret pullcue-setup \
  -o jsonpath='{.data.PULLCUE_SETUP_TOKEN}' | base64 --decode; echo
```

## What the chart created

| Object | What it is for |
|---|---|
| Deployment `pullcue` | One copy of PullCue |
| Service `pullcue` | Port 8080 |
| PersistentVolumeClaim `pullcue` | 1 GiB for `pullcue.db`, PullCue's data. Not created with `persistence.enabled: false` |
| Ingress `pullcue` | Routes `/github/` and `/setup` on your address |
| ServiceAccount `pullcue` | The pod's identity. It has no access to the cluster, since PullCue never calls it |

The chart creates no Secrets. PullCue loads its secrets from three Secrets that you create, and each is optional until it exists:

| Secret | Holds | Created in |
|---|---|---|
| `pullcue-setup` | The setup token | Step 1 above |
| `pullcue-github` | The GitHub App's credentials | [Add the secrets](secrets-kubectl.md) |
| `pullcue-slack` | The Slack App's tokens | [Add the secrets](secrets-kubectl.md) |

If your secrets come from Doppler or another secret manager, you name its Secret instead. See [Doppler](secrets-doppler.md) and [Another secret manager](secrets-other.md).

Because nothing is generated at install time, the chart behaves the same under Argo CD and Flux as it does with `helm install`.

## Using your own ingress

Set `ingress.enabled: false` and route these two path prefixes on your address to the Service `pullcue`, port 8080:

- `/github/`
- `/setup`

Leave `/healthz` unrouted, and `/status` too. The status page has a port of its own: [forward it](verify.md#2-open-the-status-page) to open the page. To have the page at your address instead, have PullCue [ask for a sign-in with GitHub](network.md#with-a-sign-in-with-github) and route `/status` as well, or put it [behind a sign-in of your own](network.md#behind-a-sign-in-of-your-own). [Network access](network.md) explains who needs each path.

## Next

- [Create the GitHub App](github-app.md).
- [Create the Slack App](slack-app.md).

Send the setup page's address and the setup token to the GitHub organisation owner, and to the person who sets up the Slack App.
