# Piped

Run shell scripts on your servers over SSH from a web interface.

## Features

- Run jobs across hosts sequentially or in parallel, manually or on a cron schedule.
- Select or deselect job hosts individually or in bulk with search.
- Target tags with individual exclusions, automatically including future tag members.
- Follow live terminal output, answer prompts, and cancel individual hosts.
- Manage SSH keys, encrypted passwords and job secrets, and host-key approvals.
- Send webhook notifications with body templates and per-job target selection.
- Keep run history and compressed logs in SQLite, PostgreSQL, MariaDB, or MySQL.
- Automate through the [production API](API.md) with scoped personal keys.
- Extend Piped with approved local [WASM and UI plugins](docs/PLUGINS.md).

## Screenshots

![Jobs page](docs/screenshots/jobs.jpg)

![Job editor](docs/screenshots/job-editor.jpg)

![Hosts page](docs/screenshots/hosts.jpg)

## Install

### Binary (Linux)

```bash
mkdir -m 700 "$HOME/piped"
cd "$HOME/piped"
curl -fL -o piped "https://github.com/dj0rdj3/piped/releases/latest/download/piped-$(uname -m | sed 's/^x86_64$/amd64/;s/^aarch64$/arm64/')"
chmod 700 piped
./piped keygen
./piped register
./piped
```

Open [http://127.0.0.1:8080](http://127.0.0.1:8080).
Beta binaries: [Releases](https://github.com/dj0rdj3/piped/releases).

### Docker

```bash
mkdir -m 700 "$HOME/piped-data"
docker run --rm --user "$(id -u):$(id -g)" -v "$HOME/piped-data:/var/lib/piped" ghcr.io/dj0rdj3/piped:beta keygen
```

Set the [HTTPS configuration](docs/OPERATIONS.md#docker-configuration) in `$HOME/piped-data/.env`, then run:

```bash
docker run --rm -it --user "$(id -u):$(id -g)" -v "$HOME/piped-data:/var/lib/piped" ghcr.io/dj0rdj3/piped:beta register
docker run -d --name piped --restart unless-stopped --user "$(id -u):$(id -g)" --cap-drop ALL --security-opt no-new-privileges=true -v "$HOME/piped-data:/var/lib/piped" -v /etc/localtime:/etc/localtime:ro -p 127.0.0.1:8080:8080 ghcr.io/dj0rdj3/piped:beta
```

[Configuration, services, and upgrades](docs/OPERATIONS.md) &middot; [Build from source](DEV.md)
