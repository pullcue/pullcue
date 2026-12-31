# Deploy on Kubernetes

This page installs PullCue with its Helm chart. At the end PullCue is running in setup mode, ready for the GitHub App and the Slack App to be created.

## Before you start

- A cluster, with `kubectl` and Helm 3.8 or later.
- An ingress controller that serves HTTPS for your address, for example ingress-nginx with cert-manager. If you route traffic another way, see [Using your own ingress](#using-your-own-ingress).
- DNS for your address, such as `pullcue.example.com`, pointing at the ingress.
- A default storage class. PullCue keeps its data in [one small file](datastore-file.md) on a persistent volume. With [Firestore](datastore-firestore.md) or [Postgres](datastore-postgres.md) it needs no volume, and no storage class: see [If you chose Firestore or Postgres](#if-you-chose-firestore-or-postgres).

## 1. Create the namespace and the setup token

The setup token is a random value that protects the setup page. PullCue is in setup mode for as long as it is set. Removing it is the [last step of the install](verify.md#1-remove-the-setup-token).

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

settings:
  PULLCUE_LOG_FORMAT: json

ingress:
  enabled: true
  className: nginx
  annotations:
    cert-manager.io/cluster-issuer: letsencrypt
  tls:
    secretName: pullcue-tls
```

- **`baseURL`** is the address PullCue is served at. The GitHub App is registered with it, so it must be final.
- **`github.owner`** is the organisation, or personal account, that will own the GitHub App. Leave it out if an enterprise will own it.

Every value is listed in [Configuration](configuration.md#helm-values).

### If you chose Firestore or Postgres

Set the database up now, before the install, so that the chart never creates a volume.

**For Firestore,** follow steps 1 to 3 of [Keep the data in Firestore](datastore-firestore.md), and add these values to `values.yaml`, with the address under the `settings` that is there:

```yaml
settings:
  PULLCUE_STORE_URL: firestore://my-project
persistence:
  enabled: false
```

**For Postgres,** follow steps 1 to 3 of [Keep the data in Postgres](datastore-postgres.md). Its step 3 puts the address and the sign-in in `values.yaml`. If a secret manager holds the password, add it there now, because no PullCue is running yet. Then turn the volume off there:

```yaml
persistence:
  enabled: false
```

Leave out the rest of the page you followed. Step 3 below installs with these values, and there is no data to copy.

After the install, the setup page has a section "Data store" that says whether PullCue can use the database, and why if it cannot. Troubleshooting has the reasons for [Firestore](troubleshooting.md#firestore) and for [Postgres](troubleshooting.md#postgres).

You can also install with the built-in file and change to another store later. Until PullCue leaves setup mode, its data file holds only [what was done on the setup page](datastore.md#what-the-setup-page-keeps), so there is nothing you need to move, though a half whose secrets PullCue does not have yet then shows as not set up. Once PullCue has left setup mode, the data has to be copied across before you set `persistence.enabled` to `false`, which deletes the file. Both pages have the steps.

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
| Ingress `pullcue` | Routes `/github/` and `/setup` on your address, and `/status` if you [have the status page there](#the-status-page-at-your-address) with a sign-in with GitHub |
| ServiceAccount `pullcue` | The pod's identity. It has no access to the cluster, since PullCue never calls it. Not created with `serviceAccount.create: false` |

The chart creates no Secrets. PullCue loads its secrets from three Secrets that you create, and each is optional until it exists:

| Secret | Holds | Created in |
|---|---|---|
| `pullcue-setup` | The setup token | Step 1 above |
| `pullcue-github` | The GitHub App's credentials | [Add the secrets](secrets-kubectl.md) |
| `pullcue-slack` | The Slack App's tokens | [Add the secrets](secrets-kubectl.md) |

If your secrets come from Doppler or another secret manager, you name its Secret instead. See [Doppler](secrets-doppler.md) and [Another secret manager](secrets-other.md).

Because nothing is generated at install time, the chart behaves the same under Argo CD and Flux as it does with `helm install`.

## The status page at your address

The [status page](status-page.md) has a port of its own, which nothing outside the pod can reach. To open it, [forward the port](status-page.md#open-the-page). That works in every case below, once PullCue has left setup mode.

To have the page at your address as well, set one of two variables in `settings`. PullCue does not start with both.

| In `settings` | Who asks for the sign-in | What the chart's Ingress routes |
|---|---|---|
| Neither | Nobody. The page is not at your address | `/github/` and `/setup` |
| `PULLCUE_STATUS_GITHUB_TEAM` | PullCue, with GitHub | `/github/`, `/setup` and `/status` |
| `PULLCUE_STATUS_BEHIND_PROXY: true` | Something of yours | `/github/` and `/setup`. The route for `/status` is yours to make |

The chart looks for the variables only in `settings`. PullCue also obeys one that comes from a Secret in `secretNames`, or from a file you mount, but the Ingress then does not route `/status`. Neither variable is a secret, so keep them in `settings`.

### With a sign-in with GitHub

Add this under `settings` in your `values.yaml`, with your own organisation and team, and run `helm upgrade`:

```yaml
settings:
  PULLCUE_STATUS_GITHUB_TEAM: acme/platform
```

To let in everyone in the organisation, use `"*"`, with the quotes. [The status page](status-page.md#with-a-sign-in-with-github) says who each value lets in.

### Behind a sign-in of your own

The chart's Ingress does not route `/status` here, because the annotations that ask for a sign-in apply to every path of an Ingress, and GitHub's webhooks cannot sign in. Make a second Ingress, for `/status` alone. This one is for ingress-nginx and an OAuth2 Proxy at `auth.example.com`, whose `--cookie-domain` and `--whitelist-domain` must cover PullCue's address too:

```yaml
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: pullcue-status
  namespace: pullcue
  annotations:
    nginx.ingress.kubernetes.io/auth-url: https://auth.example.com/oauth2/auth
    nginx.ingress.kubernetes.io/auth-signin: https://auth.example.com/oauth2/start?rd=https://$host$escaped_request_uri
spec:
  ingressClassName: nginx
  tls:
    - hosts:
        - pullcue.example.com
      secretName: pullcue-tls
  rules:
    - host: pullcue.example.com
      http:
        paths:
          - path: /status
            pathType: Prefix
            backend:
              service:
                name: pullcue
                port:
                  number: 8080
```

1. Create it, and check that `https://pullcue.example.com/status` asks for your sign-in. After it, PullCue answers "not found".
2. Add the variable under `settings` in your `values.yaml`, and run `helm upgrade`:

   ```yaml
   settings:
     PULLCUE_STATUS_BEHIND_PROXY: true
   ```

- **A separate route for `/status` is safe beside the chart's Ingress,** because that one sends PullCue only what is under `/github/` and `/setup`. Another spelling of the path, such as `/%73tatus`, either counts as `/status` and asks for the sign-in, or is not routed at all. This stops being true if any route without a sign-in sends every path on your address to PullCue.
- **Any pod in the cluster can still read the page,** through the Service, unless a network policy stops it.
- **Some controllers give each Ingress an address of its own.** With one of those, set `ingress.enabled: false` and [make all the routes yourself](#using-your-own-ingress).
- **To change to a sign-in with GitHub later,** take this variable out, run `helm upgrade`, and wait until the old pod is gone. Then delete the second Ingress, add the other variable and upgrade again. In a single upgrade, the chart's Ingress can route `/status` while a pod that asks for no sign-in is still running. While the second Ingress exists, ingress-nginx refuses the chart's `/status`, and the upgrade fails.
- **To change the other way,** take `PULLCUE_STATUS_GITHUB_TEAM` out and upgrade before you create the second Ingress, for the same reason.

## Using your own ingress

Set `ingress.enabled: false` and route these two path prefixes on your address to the Service `pullcue`, port 8080:

- `/github/`
- `/setup`

Leave `/healthz` unrouted.

Leave `/status` unrouted too, unless you have [the status page at your address](#the-status-page-at-your-address). With `PULLCUE_STATUS_GITHUB_TEAM`, route the prefix `/status` in the same way as the other two. With `PULLCUE_STATUS_BEHIND_PROXY`, give it a route that asks for your sign-in, and route nothing but `/github/` and `/setup` without one. [Network access](network.md) explains who needs each path.

## Next

- [Create the GitHub App](github-app.md).
- [Create the Slack App](slack-app.md).

Send the setup page's address and the setup token to the GitHub organisation owner, and to the person who sets up the Slack App. They do their half when it suits them, and pass its block of secrets on to you. See [If other people create the two](index.md#if-other-people-create-the-two).

Then [add the secrets to PullCue](secrets.md). PullCue stays in setup mode until you [remove the setup token](verify.md#1-remove-the-setup-token), which comes last.
