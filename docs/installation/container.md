# Deploy as a container

This page runs PullCue with Docker on one host. At the end PullCue is running in setup mode, ready for the GitHub App and the Slack App to be created.

The same image works with Podman and with other orchestrators. For Kubernetes, use the [Helm chart](kubernetes.md).

## Before you start

- A host with Docker.
- Your address, such as `https://pullcue.example.com`, reaching port 8080 on that host over HTTPS. A reverse proxy such as Caddy, nginx or Traefik usually does this. See [Network access](network.md) for the paths to route and for letting PullCue serve HTTPS itself.

## 1. Write the two configuration files

PullCue's configuration is two files of `KEY=value` lines: `settings.env` for ordinary settings and `secrets.env` for secrets.

```sh
mkdir pullcue && cd pullcue

cat > settings.env <<EOF
PULLCUE_BASE_URL=https://pullcue.example.com
PULLCUE_GITHUB_OWNER=example-org
PULLCUE_STATUS_LISTEN_ADDR=:8081
EOF

echo "PULLCUE_SETUP_TOKEN=$(openssl rand -hex 32)" > secrets.env
chmod 600 secrets.env
```

- **`PULLCUE_BASE_URL`** is the address PullCue is served at. The GitHub App is registered with it, so it must be final.
- **`PULLCUE_GITHUB_OWNER`** is the organisation, or personal account, that will own the GitHub App. Leave it out if an enterprise will own it.
- **`PULLCUE_STATUS_LISTEN_ADDR`** lets Docker publish the port of the [status page](status-page.md), which otherwise answers only inside the container. PullCue warns in its log, and says on the status page, that the address is not loopback. Here that is expected.
- **`PULLCUE_SETUP_TOKEN`** is a random value that protects the setup page. PullCue is in setup mode for as long as it is set. Removing it is the [last step of the install](verify.md#1-remove-the-setup-token).

## 2. Start the container

```sh
docker run -d --name pullcue --restart unless-stopped \
  -p 127.0.0.1:8080:8080 \
  -p 127.0.0.1:8081:8081 \
  -v pullcue-data:/data \
  --env-file settings.env --env-file secrets.env \
  ghcr.io/pullcue/pullcue:0.1.0
```

Use the latest version from the [releases page](https://github.com/pullcue/pullcue/releases) in place of `0.1.0`.

`127.0.0.1:` in front of a port lets only this host reach it.

- **Port 8080** is plain HTTP, and the setup page shows secrets, so only a reverse proxy on this host should reach it. If the proxy runs on another machine, publish it as `-p 8080:8080` and close the port in your firewall to everything but the proxy. If PullCue [serves HTTPS itself](network.md#https), publish it as `-p 8080:8080`.
- **Port 8081** always keeps the `127.0.0.1:`. The status page there has no sign-in, and without that address Docker offers the page to every machine that can reach the host.

The volume at `/data` holds `pullcue.db`, PullCue's [data](datastore-file.md). Keep it when you replace the container. With [Firestore](datastore-firestore.md) or [Postgres](datastore-postgres.md) no volume is needed.

## 3. Check that it is in setup mode

```sh
docker logs pullcue
```

The log says that PullCue is in setup mode and gives the address of the setup page.

Open `https://pullcue.example.com/setup`. It asks for the setup token, which is the value in `secrets.env`.

## Changing the configuration later

Docker reads the env files when it creates a container, not when it restarts one. After you change either file, stop and remove the container, then run it again. The 30 seconds let PullCue finish the message it is sending:

```sh
docker stop -t 30 pullcue
docker rm pullcue
docker run -d --name pullcue --restart unless-stopped \
  -p 127.0.0.1:8080:8080 \
  -p 127.0.0.1:8081:8081 \
  -v pullcue-data:/data \
  --env-file settings.env --env-file secrets.env \
  ghcr.io/pullcue/pullcue:0.1.0
```

The data in the volume is kept.

## See what is in the image

The image has a software bill of materials (SBOM), a list of the packages and Go modules in it. A vulnerability scanner can use it. To print it:

```sh
docker buildx imagetools inspect ghcr.io/pullcue/pullcue:0.1.0 \
  --format '{{ json (index .SBOM "linux/amd64").SPDX }}'
```

Each platform has its own. For arm64, write `linux/arm64`.

## Next

- [Create the GitHub App](github-app.md).
- [Create the Slack App](slack-app.md).

Send the setup page's address and the setup token to the GitHub organisation owner, and to the person who sets up the Slack App. They do their half when it suits them, and pass its block of secrets on to you. See [If other people create the two](index.md#if-other-people-create-the-two).

Then [add the secrets to PullCue](secrets.md). PullCue stays in setup mode until you [remove the setup token](verify.md#1-remove-the-setup-token), which comes last. Both steps change `secrets.env`, so [re-create the container](#changing-the-configuration-later) after each.
