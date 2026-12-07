# Piped

Run shell scripts on your servers over SSH from a web interface.

## Features

- Run jobs across hosts sequentially or in parallel, manually or on a cron schedule.
- Select or deselect job hosts individually or in bulk with search.
- Target tags with individual exclusions, automatically including future tag members.
- Follow live terminal output, answer prompts, and cancel individual hosts.
- Manage SSH keys, encrypted passwords and job secrets, and optional host-key approvals.
- Send webhook notifications with body templates and per-job target selection.
- Keep run history and compressed logs in SQLite, PostgreSQL, MariaDB, or MySQL.
- Automate through the [production API](API.md) with scoped personal keys.
- Extend Piped with approved local [WASM and UI plugins](docs/PLUGINS.md).
- Sync Proxmox hosts with [an official plugin](https://dj0rdj3.github.io/piped/docs/official-plugins/proxmox/).
- Update Piped and installed official plugins from the navbar with [integrated updates](docs/OPERATIONS.md#integrated-updates).

## Screenshots

![Jobs page](docs/screenshots/jobs.jpg)

![Job editor](docs/screenshots/job-editor.jpg)

![Hosts page](docs/screenshots/hosts.jpg)

## Install

### Binary (Linux)

```bash
sudo curl -fL -o /usr/local/bin/piped "https://github.com/dj0rdj3/piped/releases/download/v1.0.0-beta6/piped-$(uname -m | sed 's/^x86_64$/amd64/;s/^aarch64$/arm64/')"
curl -fsSL https://github.com/dj0rdj3/piped/releases/download/v1.0.0-beta6/SHA256SUMS |
  sed -n "s|  piped-$(uname -m | sed 's/^x86_64$/amd64/;s/^aarch64$/arm64/')$|  /usr/local/bin/piped|p" |
  sha256sum -c - &&
sudo chmod 755 /usr/local/bin/piped &&
sudo install -d -m 700 -o "$(id -u)" -g "$(id -g)" /var/lib/piped &&
piped keygen &&
piped register &&
piped
```

Open [http://127.0.0.1:8080](http://127.0.0.1:8080).
Configuration: `/var/lib/piped/.env`. Database: `/var/lib/piped/piped.db`.

### Docker

```bash
sudo install -d -m 700 -o "$(id -u)" -g "$(id -g)" /var/lib/piped
docker run --rm --user "$(id -u):$(id -g)" -v "/var/lib/piped:/var/lib/piped" ghcr.io/dj0rdj3/piped:beta keygen
```

Set the [HTTPS configuration](docs/OPERATIONS.md#docker-configuration) in `/var/lib/piped/.env`, then run:

```bash
docker run --rm -it --user "$(id -u):$(id -g)" -v "/var/lib/piped:/var/lib/piped" ghcr.io/dj0rdj3/piped:beta register
docker run -d --name piped --restart unless-stopped --user "$(id -u):$(id -g)" --cap-drop ALL --security-opt no-new-privileges=true -v "/var/lib/piped:/var/lib/piped" -v /etc/localtime:/etc/localtime:ro -p 127.0.0.1:8080:8080 ghcr.io/dj0rdj3/piped:beta
```

[Configuration, services, and upgrades](docs/OPERATIONS.md) &middot; [Build from source](DEV.md)
