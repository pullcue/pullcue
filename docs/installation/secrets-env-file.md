# Store the secrets in an env file

On a server or a Docker host, PullCue's secrets live in `secrets.env`, beside `settings.env`. This page adds the two blocks to that file.

| Way of running | Where `secrets.env` is |
|---|---|
| Package, as a systemd service | `/etc/pullcue/secrets.env` |
| Tarball | The directory PullCue is started in, or the one named by `--config-dir` |
| Container | The directory you run `docker run` from, passed with `--env-file` |

## Add a block

Append the block to the file, delete the block's own file, and restart PullCue.

<!-- tabs -->
- **Package.** Run:

  ```sh
  sudo tee -a /etc/pullcue/secrets.env < pullcue-github-secrets.env > /dev/null
  rm pullcue-github-secrets.env
  sudo systemctl restart pullcue
  ```

- **Tarball.** In the directory holding the files:

  ```sh
  cat pullcue-github-secrets.env >> secrets.env
  rm pullcue-github-secrets.env
  ```

  Then stop PullCue and start it again.

- **Container.** In the directory holding the files:

  ```sh
  cat pullcue-github-secrets.env >> secrets.env
  rm pullcue-github-secrets.env
  ```

  Then re-create the container, because Docker reads env files only when it creates one. The commands are in [Deploy as a container](container.md#changing-the-configuration-later).

<!-- /tabs -->

Do the same with `pullcue-slack-secrets.env` when it arrives.

After each restart, the setup page shows whether that half works. PullCue stays in setup mode, with both blocks too, until you remove the setup token.

## Remove the setup token

This is the step that starts PullCue. Once the setup page shows both halves as working, delete the `PULLCUE_SETUP_TOKEN` line from `secrets.env`, then restart PullCue:

<!-- tabs -->
- **Package.** Run `sudo systemctl restart pullcue`.
- **Tarball.** Stop PullCue and start it again.
- **Container.** Re-create it, as in [Deploy as a container](container.md#changing-the-configuration-later). `docker restart` is not enough, because the container keeps the token it was created with.

<!-- /tabs -->

Then go on to [Read the log](verify.md#2-read-the-log).

## Keep the file private

`secrets.env` should be readable only by the user that runs PullCue:

```sh
sudo chown pullcue: /etc/pullcue/secrets.env
sudo chmod 600 /etc/pullcue/secrets.env
```

PullCue warns in its log at startup if other users can read the file.

## The file format

- Each line is `KEY=value`. The value is everything after the first `=`, exactly as written.
- There are no quotes, no `export` and no variable expansion. Do not wrap a value in quotes.
- Lines starting with `#` are comments.

A block downloaded from the setup page is already in this format.

## Keeping the private key as a file

If you [registered the GitHub App by hand](github-app-manual.md), you have the private key as a `.pem` file. With the package or the tarball you can keep it as it is. For a container, encode it into the block instead.

1. Put the file beside `secrets.env`, readable only by the user that runs PullCue.
2. In `secrets.env`, leave out `PULLCUE_GITHUB_PRIVATE_KEY` and add:

```
PULLCUE_GITHUB_PRIVATE_KEY_FILE=pullcue.private-key.pem
```

A path that does not start with `/` is relative to the directory holding `secrets.env`.

## Next

[Start and verify](verify.md).
