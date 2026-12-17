# Deploy on a Linux server

Pull Cue is one binary with no dependencies. This page installs it from a package, which adds a systemd service, or from a tarball. At the end Pull Cue is running in setup mode, ready for the two apps to be created.

## Before you start

- A Linux server, or your own machine if you are trying Pull Cue out.
- Your address, such as `https://pullcue.example.com`, reaching the server over HTTPS. Either put a reverse proxy in front of Pull Cue, or let Pull Cue serve HTTPS itself. See [Network access](network.md#https).

## Install from a package

Download the package for your system from the [releases page](https://github.com/pullcue/pullcue/releases), then install it:

```sh
sudo apt install ./pullcue_1.0.0_amd64.deb
```

```sh
sudo dnf install ./pullcue-1.0.0.x86_64.rpm
```

The package adds:

| What | Where |
|---|---|
| The binary | `/usr/bin/pullcue` |
| The configuration directory | `/etc/pullcue` |
| The data directory, holding `pullcue.db` | `/var/lib/pullcue` |
| A systemd service, not yet started | `pullcue` |
| A user that the service runs as | `pullcue` |

### 1. Write the two configuration files

Pull Cue's configuration is two files of `KEY=value` lines: `settings.env` for ordinary settings and `secrets.env` for secrets.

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

- **`PULLCUE_BASE_URL`** is the address Pull Cue is served at. The GitHub App is registered with it, so it must be final.
- **`PULLCUE_GITHUB_OWNER`** is the organization, or personal account, that will own the GitHub App.
- **`PULLCUE_SETUP_TOKEN`** is a random value that protects the setup page.

### 2. Start the service

```sh
sudo systemctl enable --now pullcue
```

### 3. Check that it is in setup mode

```sh
journalctl -u pullcue
```

The log says that Pull Cue is in setup mode and gives the address of the setup page.

Open `https://pullcue.example.com/setup`. It asks for the setup token, which is the value in `/etc/pullcue/secrets.env`.

## Install from the tarball

The tarball suits a machine without a package manager, and trying Pull Cue out on your own machine.

```sh
tar -xzf pullcue_1.0.0_linux_amd64.tar.gz
cd pullcue_1.0.0_linux_amd64
```

Create `settings.env` and `secrets.env` in that directory, with the same three values as above. Then start Pull Cue:

```sh
./pullcue
```

- Pull Cue reads the two files from the directory it is started in. To keep them elsewhere, pass `--config-dir`.
- It creates `pullcue.db` in the directory it is started in.
- It listens on port 8080 unless `PULLCUE_LISTEN_ADDR` says otherwise.

## Trying it on your own machine

Three things differ from a server:

- **GitHub must still reach Pull Cue.** Use a tunnel, and set `PULLCUE_BASE_URL` to the tunnel's address. The address must stay the same between runs, because the GitHub App is registered with it.
- **Use apps of your own.** Create a separate GitHub App and Slack App for the trial. Slack shares events between every Pull Cue connected to one Slack App, so a trial on your production Slack App would take some of production's events.
- **The data is one file.** Deleting `pullcue.db` resets account links, channel rules and notification history.

## Next

- [Create the GitHub App](github-app.md). Send the GitHub organization owner the setup page's address and the setup token.
- [Create the Slack App](slack-app.md).
