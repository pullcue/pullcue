# Deploy on a Linux server

PullCue is one binary with no dependencies. This page installs it from a package, which adds a systemd service, or from a tarball. At the end PullCue is running in setup mode, ready for the GitHub App and the Slack App to be created.

## Before you start

- A Linux server, or your own machine if you are trying PullCue out.
- Your address, such as `https://pullcue.example.com`, reaching the server over HTTPS. Either put a reverse proxy in front of PullCue, or let PullCue serve HTTPS itself. See [Network access](network.md#https).

## Install from a package

Download the package for your system from the [releases page](https://github.com/pullcue/pullcue/releases), then install it:

```sh
sudo apt install ./pullcue_0.1.0_amd64.deb
```

```sh
sudo dnf install ./pullcue-0.1.0.x86_64.rpm
```

The package adds:

| What | Where |
|---|---|
| The binary | `/usr/bin/pullcue` |
| The configuration directory | `/etc/pullcue` |
| The data directory, holding [`pullcue.db`](datastore-file.md) | `/var/lib/pullcue` |
| A systemd service, not yet started | `pullcue` |
| A user that the service runs as | `pullcue` |

### 1. Write the two configuration files

PullCue's configuration is two files of `KEY=value` lines: `settings.env` for ordinary settings and `secrets.env` for secrets.

```sh
sudo tee /etc/pullcue/settings.env > /dev/null <<EOF
PULLCUE_BASE_URL=https://pullcue.example.com
PULLCUE_GITHUB_OWNER=example-org
EOF

echo "PULLCUE_SETUP_TOKEN=$(openssl rand -hex 32)" \
  | sudo tee /etc/pullcue/secrets.env > /dev/null

sudo chown pullcue: /etc/pullcue/secrets.env
sudo chmod 600 /etc/pullcue/secrets.env
```

- **`PULLCUE_BASE_URL`** is the address PullCue is served at. The GitHub App is registered with it, so it must be final.
- **`PULLCUE_GITHUB_OWNER`** is the organisation, or personal account, that will own the GitHub App. Leave it out if an enterprise will own it.
- **`PULLCUE_SETUP_TOKEN`** is a random value that protects the setup page. PullCue is in setup mode for as long as it is set. Removing it is the [last step of the install](verify.md#1-remove-the-setup-token).

### 2. Start the service

```sh
sudo systemctl enable --now pullcue
```

### 3. Check that it is in setup mode

```sh
journalctl -u pullcue
```

The log says that PullCue is in setup mode and gives the address of the setup page.

Open `https://pullcue.example.com/setup`. It asks for the setup token, which is the value in `/etc/pullcue/secrets.env`.

## Install from the tarball

The tarball suits a machine without a package manager, and trying PullCue out on your own machine.

```sh
tar -xzf pullcue_0.1.0_linux_amd64.tar.gz
cd pullcue_0.1.0_linux_amd64
```

Create `settings.env` and `secrets.env` in that directory, with the same three values as above. Then start PullCue:

```sh
./pullcue
```

- PullCue reads the two files from the directory it is started in. To keep them elsewhere, pass `--config-dir`.
- It creates `pullcue.db` in the directory it is started in.
- It listens on port 8080 unless `PULLCUE_LISTEN_ADDR` says otherwise. Once set up, it also serves its [status page](status-page.md) on port 8081, to this machine only, unless `PULLCUE_STATUS_LISTEN_ADDR` says otherwise.
- It needs the system's CA certificates to reach GitHub and Slack over HTTPS. Nearly every system has them. On a minimal one, such as a container, install the `ca-certificates` package. The packages above do this themselves.

## Trying it on your own machine

Three things differ from a server:

- **GitHub must still reach PullCue.** Use a tunnel, and set `PULLCUE_BASE_URL` to the tunnel's address. The address must stay the same between runs, because the GitHub App is registered with it.
- **Use a GitHub App and a Slack App of your own.** Create separate ones for the trial. Slack shares events between every PullCue connected to one Slack App, so a trial on your production Slack App would take some of production's events.
- **The data is one file.** Deleting `pullcue.db` resets account links, each person's notification settings, the notifications set up in channels and notification history.

## Next

- [Create the GitHub App](github-app.md).
- [Create the Slack App](slack-app.md).

Send the setup page's address and the setup token to the GitHub organisation owner, and to the person who sets up the Slack App. They do their half when it suits them, and pass its block of secrets on to you. See [If other people create the two](index.md#if-other-people-create-the-two).

Then [add the secrets to PullCue](secrets.md). PullCue stays in setup mode until you [remove the setup token](verify.md#1-remove-the-setup-token), which comes last. Both steps end with a restart.
