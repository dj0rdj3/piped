# Operations

Use this guide to install Piped, update it, and recover your data. For source builds, see
[DEV.md](../DEV.md). For integrations, see [API.md](../API.md). The full project contract is in
[REQUIREMENTS.md](../REQUIREMENTS.md).

## Deploy and start

Start with a release binary or GHCR image from the [README](../README.md#install). If you build from
source, use `make build` or the production Docker target with CGO disabled. Production builds need
the integration-exclusion and binary vulnerability checks described in [DEV.md](../DEV.md).

The default persistent directory is `/var/lib/piped`. For a new installation, run `piped keygen`,
then `piped register`, then `piped`. Existing installations keep their data directory and encryption
key; do not run `keygen` again. Keep `.env` a regular file with mode `0600` and SQLite's directory
at `0700`. Do not print the encryption key or database connection string in logs or support
requests.

For network access, place an HTTPS reverse proxy in front of a private backend listener. Set
`PIPED_PUBLIC_URL` to the exact HTTPS origin, preserve the `Host` header, and forward WebSocket
connections. Trust only the proxy's actual peer addresses. The Docker steps below show how to
prepare a bind mount for a non-root container.

`/api/health` checks whether HTTP is available. `/api/ready` checks whether Piped can safely run
work, including execution ownership and pending writes. It uses monitored state rather than querying
the database on every probe.

If startup stops, check the logs for a competing instance, damaged migrations, or an incorrect
encryption key. Direct probes must send the configured public-origin or listener `Host`, including
its port. Forwarded host headers cannot replace it.

## Binary installation

The installer selects the Linux x86_64 or ARM64 binary, checks its SHA-256 checksum, and installs it
at `/usr/local/lib/piped/piped`, with a command symlink at `/usr/local/bin/piped`. The
dedicated directory and executable are owned by your UID:GID, with mode `755`, so one-click
updates work immediately when you run Piped as that user.
The command symlink keeps `piped` available through the existing `PATH`.
It creates a private data directory only when one does not exist. Run it as your normal user;
it uses `sudo` or `doas` for system paths. It never overwrites an existing
executable, configuration, or database.

```sh
curl -fsSL https://raw.githubusercontent.com/dj0rdj3/piped/main/install.sh | sh
```

For a new installation, create your account and start Piped:

```sh
piped keygen && piped register && piped
```

You can [review the script](../install.sh) before running it, or run `sh install.sh` from a
checkout. It needs `curl`, CA certificates, SHA-256 tools, and standard Linux utilities (GNU or
BusyBox). It does not install packages or change system services. Use `sh install.sh --help` for
release and directory options, including `--link-directory` for the command symlink.
Create any custom parent directories and the command directory first. Custom paths also need
the configuration overrides described below when starting Piped. Existing installations should use
[integrated updates](#integrated-updates) instead.

### Manual download

For a new installation, download the Linux stable release (x86_64 or ARM64) into a
private temporary directory. Verify it before copying anything into the executable path:

```bash
(
  set -eu
  staging=$(mktemp -d); trap 'rm -rf "$staging"' EXIT
  cd "$staging" || exit 1
  asset="piped-$(uname -m | sed 's/^x86_64$/amd64/;s/^aarch64$/arm64/')"
  release=https://github.com/dj0rdj3/piped/releases/download/v1.1.1
  curl -qfL --proto '=https' --proto-redir '=https' -O "$release/$asset" -O "$release/SHA256SUMS" &&
  grep -E "^[a-f0-9]{64}  $asset$" SHA256SUMS | sha256sum -c - &&
  sudo install -d -m 755 -o "$(id -u)" -g "$(id -g)" /usr/local/lib/piped &&
  sudo install -m 755 -o "$(id -u)" -g "$(id -g)" "$asset" /usr/local/lib/piped/piped &&
  sudo ln -sT /usr/local/lib/piped/piped /usr/local/bin/piped
)
```

Then prepare the data directory, create your account, and start Piped:

```bash
sudo install -d -m 700 -o "$(id -u)" -g "$(id -g)" /var/lib/piped &&
piped keygen && piped register && piped
```

Open [http://127.0.0.1:8080](http://127.0.0.1:8080) and sign in. Piped uses `/var/lib/piped/.env`
and `/var/lib/piped/piped.db`, regardless of the working directory. For an existing installation,
use [integrated updates](#integrated-updates) or the [manual upgrade procedure](#upgrade-and-recover).
The binary and checksum links use the same stable release tag,
`v1.1.1`.

To use another configuration file, set `PIPED_ENV_FILE` before running any command:

```bash
PIPED_ENV_FILE=/srv/piped/.env piped
```

Set `PIPED_DATA_DIRECTORY` in that file to choose the data directory. SQLite uses `piped.db` in that
directory unless `PIPED_DATABASE_PATH` selects another file. Plugin archive and storage paths remain
configurable through `PIPED_PLUGIN_DIRECTORY` and `PIPED_PLUGIN_DATA_DIRECTORY`. Paths may be
absolute or relative to the process's working directory; use absolute paths for services.

For network access, set `PIPED_PUBLIC_URL` in `.env` to your exact HTTPS origin. Use a reverse proxy
that preserves the Host header and forwards WebSocket connections to `http://127.0.0.1:8080`. Keep
the backend listener private.
[Nginx with a self-signed certificate](#nginx-with-a-self-signed-certificate) provides a complete
example for binary and Docker installations. [.env.example](../.env.example) lists supported
settings.

Set `PIPED_SSH_HOST_KEY_APPROVAL=false` in the private `.env` and restart Piped to skip SSH
fingerprint approval for manual and scheduled runs, including changed keys. This permits server
impersonation and credential exposure. The default is `true`; omitted or empty values also require
approval. Bypassed connections do not save approvals. Restore `true` and restart to resume
verification.

## Docker installation

Install [Docker Engine](https://docs.docker.com/engine/install/) and its
[Compose plugin](https://docs.docker.com/compose/install/). Run these commands as your normal user
with Docker access, in a separate deployment directory:

```bash
mkdir -p ~/piped-compose && cd ~/piped-compose
export PIPED_UID="$(id -u)" PIPED_GID="$(id -g)"
export PIPED_DOCKER_GID="$(stat -c %g "${PIPED_DOCKER_SOCKET:-/var/run/docker.sock}")"
mkdir -m 700 -p .piped-updater-state
sudo install -d -m 700 -o "$(id -u)" -g "$(id -g)" /var/lib/piped
```

Save the following as `compose.yaml`, also available in the repository's
[Compose example](../compose.yaml):

<!-- Keep the complete reference identical to compose.yaml. -->
<!-- prettier-ignore -->
```yaml
services:
  piped:
    image: ${PIPED_IMAGE:-ghcr.io/dj0rdj3/piped:latest}
    container_name: piped
    user: '${PIPED_UID:?Set PIPED_UID}:${PIPED_GID:?Set PIPED_GID}'
    restart: unless-stopped
    mem_limit: 1g
    memswap_limit: 1g
    cpus: 2
    pids_limit: 256
    environment:
      GOMEMLIMIT: 768MiB
    stop_grace_period: 1m
    healthcheck:
      test: ['CMD', '/usr/local/bin/piped', 'healthcheck']
      interval: 10s
      timeout: 3s
      start_period: 30s
      retries: 3
    labels:
      io.piped.compose.updates: 'true'
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    ports:
      - '127.0.0.1:8080:8080'
    volumes:
      - /var/lib/piped:/var/lib/piped
      - /etc/localtime:/etc/localtime:ro
    logging:
      driver: local
      options:
        max-size: '10m'
        max-file: '3'
  piped-updater:
    container_name: piped-updater
    image: ${PIPED_IMAGE:-ghcr.io/dj0rdj3/piped:latest}
    user: '${PIPED_UID:?Set PIPED_UID}:${PIPED_GID:?Set PIPED_GID}'
    restart: unless-stopped
    mem_limit: 1g
    memswap_limit: 1g
    cpus: 1
    pids_limit: 128
    environment:
      GOMEMLIMIT: 768MiB
    stop_grace_period: 2m
    depends_on:
      - piped
    command:
      - updater
      - --container
      - piped
      - --updater-container
      - piped-updater
      - --compose-directory
      - '${PWD:?Run Compose from the deployment directory}'
      - --state-directory
      - '${PWD:?Run Compose from the deployment directory}/.piped-updater-state'
    group_add:
      - '${PIPED_DOCKER_GID:?Set PIPED_DOCKER_GID}'
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    healthcheck:
      disable: true
    volumes:
      - /var/lib/piped:/var/lib/piped
      - '${PIPED_DOCKER_SOCKET:-/var/run/docker.sock}:/var/run/docker.sock'
      - '${PWD:?Run Compose from the deployment directory}:${PWD:?Run Compose from the deployment directory}'
    logging:
      driver: local
      options:
        max-size: '10m'
        max-file: '3'
```

```bash
docker compose pull piped
docker compose run --rm --no-deps piped keygen
```

Run Compose from this deployment directory. In a new shell, export `PIPED_UID`, `PIPED_GID`, and
`PIPED_DOCKER_GID` again, or save those non-secret IDs in Compose's `.env` next to `compose.yaml`.
Keep that interpolation file separate from Piped's private `/var/lib/piped/.env`. Never copy the
deployment key into it or use the private file as Compose's `env_file`. `PIPED_IMAGE` can select
another image; the default is the official beta image.

Only the updater companion mounts the Docker socket and Compose project. This gives it control of
the Docker engine; the application has no Docker access. For rootless Docker, set
`PIPED_DOCKER_SOCKET` to your local Unix socket before computing its group. Keep the project and
`.piped-updater-state` outside every directory mounted into the app.

### Docker configuration

Edit `/var/lib/piped/.env`, preserving the generated encryption key:

```dotenv
PIPED_LISTEN=0.0.0.0:8080
PIPED_PUBLIC_URL=https://piped.example.com
PIPED_TRUSTED_PROXIES=
```

Replace `piped.example.com` with your HTTPS hostname. Configure a reverse proxy to
`http://127.0.0.1:8080` that preserves the Host header and forwards WebSocket connections. Leave
trusted proxies empty unless forwarded client IPs are needed; then trust only the actual proxy peer
IP or a narrow CIDR. The [Nginx example](#nginx-with-a-self-signed-certificate) works with the
loopback port published by the Compose file.

### Start Docker Compose

```bash
docker compose run --rm --no-deps piped register
docker compose up -d
```

Open your HTTPS address after startup. The bind mount keeps `.env` and `piped.db` on the host; back
up both. Skip registration if an account already exists. The localtime mount gives cron the host
timezone; without it, the image uses UTC.

To override configuration, add supported settings to the service's `environment` mapping. Compose
does not automatically pass exported host variables to containers. Command-line options take
priority, then process variables, `/var/lib/piped/.env`, and defaults. An unset variable falls back
to the file; an explicitly empty value uses that setting's empty-value behavior. Use
`PIPED_ENV_FILE` to select another mounted file.

`:beta` follows the latest beta release; `:latest` follows stable releases. Use
`docker compose logs -f piped` for logs and `docker compose stop piped` to stop.
`docker compose down` removes containers and the Compose network but leaves bind-mounted data on the
host.

Docker's compressed, rotating [`local` logs](https://docs.docker.com/engine/logging/drivers/local/)
keep at most three 10 MB files per container. Adjust the limits to suit your diagnostic needs.
Native systemd installations use the host's journald retention policy.

## Nginx with a self-signed certificate

This example runs Nginx on the same Linux host as Piped and serves `https://piped.example.com`.
Install Nginx and OpenSSL 3 using your distribution's packages. Point that hostname at the server
using local DNS or each client's hosts file. Replace `piped.example.com` throughout with your
hostname.

### Configure Piped

Edit `/var/lib/piped/.env`, keeping its generated encryption key:

```dotenv
PIPED_LISTEN=127.0.0.1:8080
PIPED_PUBLIC_URL=https://piped.example.com
PIPED_TRUSTED_PROXIES=
```

For Docker, keep `PIPED_LISTEN=0.0.0.0:8080` inside the container and publish only
`127.0.0.1:8080:8080` in Compose's `ports`. Leave trusted proxies empty unless you need forwarded
client IPs for rate limiting.

If you enable forwarded IPs, trust only `127.0.0.1/32` for a host binary, or the actual proxy peer
seen by Piped in Docker (which may be the bridge gateway). Never trust all addresses. After editing
the file, run `sudo systemctl restart piped` for the system service or
`docker compose restart piped` for Docker.

### Create the certificate

Run this single command on the Nginx host, replacing `piped.example.com` with your hostname. It
creates a self-signed certificate and a private key without interactive prompts:

```bash
sudo openssl req -x509 -newkey rsa:2048 -noenc -days 365 \
  -subj "/CN=piped.example.com" \
  -addext "subjectAltName=DNS:piped.example.com" \
  -addext "basicConstraints=critical,CA:FALSE" \
  -keyout /etc/ssl/private/piped.key -out /etc/ssl/certs/piped.crt
```

The subject alternative name must match the browser hostname. To use an IP address instead, use
`IP:192.0.2.10` in that extension and the same address in `PIPED_PUBLIC_URL` and Nginx's
`server_name` and redirect. OpenSSL creates the key with private permissions. Keep it on the server;
distribute only the certificate. Use fresh filenames if either output file already exists.

### Configure Nginx

Create `/etc/nginx/conf.d/piped.conf` with the following content. It must be included inside Nginx's
existing `http` block; the `map` belongs outside the `server` blocks. This example uses the standard
root master process to read the private key. Allow inbound TCP ports 80 and 443 from your intended
clients; keep port 8080 private.

```nginx
map $http_upgrade $piped_connection_upgrade {
    default upgrade;
    '' close;
}

server {
    listen 80;
    server_name piped.example.com;
    return 301 https://piped.example.com$request_uri;
}

server {
    listen 443 ssl;
    server_name piped.example.com;

    ssl_certificate /etc/ssl/certs/piped.crt;
    ssl_certificate_key /etc/ssl/private/piped.key;
    ssl_protocols TLSv1.2 TLSv1.3;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $http_host;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $piped_connection_upgrade;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_read_timeout 300s;
        proxy_buffering off;
    }
}
```

The proxy preserves the original Host and WebSocket upgrades for interactive terminals. It replaces
incoming client-IP headers because Nginx is the only public-facing proxy in this example. For a
non-default HTTPS port, update the listener, redirect and `PIPED_PUBLIC_URL` to include that port.

Disable Nginx's packaged default site before reloading. On Debian/Ubuntu, use
`sudo unlink /etc/nginx/sites-enabled/default` if that symlink exists.

Validate the configuration before reloading:

```bash
sudo nginx -t && sudo systemctl reload nginx
```

### Trust and verify

Check the certificate's SHA-256 fingerprint through a trusted channel, then import `piped.crt` into
each client's OS or browser certificate store as a trusted server certificate. Do this before
signing in.

If your browser cannot trust an individual server certificate, use a private CA or a publicly
trusted certificate. Never distribute `piped.key` or disable TLS verification. Piped does not send
HSTS.

```bash
openssl x509 -in /etc/ssl/certs/piped.crt -noout -sha256 -fingerprint
curl --fail --cacert /etc/ssl/certs/piped.crt https://piped.example.com/api/health
```

Open `https://piped.example.com`, sign in, and verify live terminal output and input with a harmless
job on a test host. Renew before the 365-day expiry, update Nginx's certificate paths, validate and
reload, and install the replacement certificate on clients.

## Move an existing installation

Wait for any update or restore to finish. Stop Piped before exporting. For a move to a new database or machine, use
[encrypted export and restore](#back-up-and-restore). The archive includes the database,
configuration, plugin archives, plugin files, official plugin snapshots and configured custom CA.
Restore into an empty installation with a supported Piped version; the CLI asks for the destination
database DSN when using PostgreSQL, MariaDB or MySQL. SQLite needs no DSN. Keep the archive password
and original installation until the restored one is verified.

If you are keeping the same external database, stop the app and updater companion before copying
local files. Copy the complete data directory, the private `.env` and any explicitly configured
plugin, plugin-data or CA paths outside it. Keep the encryption key, database DSN and file
permissions. Adjust absolute paths and service mounts at the destination. For SQLite file moves,
also preserve any remaining `-wal` and `-shm` files alongside the database. Never run both copies
against the same database.

Updater state belongs to its original executable or container deployment. Finish pending recovery
there before moving; set up the updater at the destination rather than copying its socket or
deployment journal. Verify login, records, plugin configuration and private files before removing
the old copy. Piped never moves an existing database automatically.

## Remote host requirements

Remote hosts need Linux, SSH with PTY support, Bash, `stty`, `sleep`, `mktemp`, `chmod`, and `rm`;
non-root jobs also need `setpriv`, and job secrets need `base64`.

## Run the binary on boot

After the binary installation, stop any foreground instance with Ctrl+C. Create the service account
and give it ownership of Piped's data:

```bash
id piped >/dev/null 2>&1 || sudo useradd --system --user-group --home-dir /var/lib/piped --shell /bin/false piped
sudo chown -R piped:piped /var/lib/piped
sudo chown -R piped:piped /usr/local/lib/piped
```

Use `sudoedit /etc/systemd/system/piped.service` to create this system service:

```ini
[Unit]
Description=Piped SSH job runner
After=network.target

[Service]
Type=exec
User=piped
Group=piped
WorkingDirectory=/var/lib/piped
ExecStart=/usr/local/lib/piped/piped
Restart=on-failure
RestartSec=5
UMask=0077
NoNewPrivileges=true
Environment=GOMEMLIMIT=768MiB
MemoryHigh=768M
MemoryMax=1G
MemorySwapMax=0

[Install]
WantedBy=multi-user.target
```

Enable the service and start Piped:

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now piped
```

Use `sudo journalctl -u piped -f` for logs and `sudo systemctl stop piped` before replacing the
binary. For custom paths, update `ExecStart` and `WorkingDirectory`, set
`Environment=PIPED_ENV_FILE=/path/to/.env`, and give the `piped` account access to the configuration
and data. Compose's `restart: unless-stopped` handles container restarts when Docker starts.

## Integrated updates

Release builds check for updates after you sign in. Open **Update available** above the navigation
links, then choose **Update**. The dialog shows verification, backup, restart, readiness, and
recovery progress. You can close and reopen it while the update continues. Reload the page after
success. Restarting interrupts running jobs, so finish important work first.

Stable releases stay on the stable channel. Prereleases can move to newer prereleases or stable
releases.

Piped verifies the release before stopping the app. It then creates an encrypted checkpoint of the
database, effective configuration, plugin archives and files, and version metadata. It reads the
archive back to verify it before replacing the app.

The new version applies its database migrations while writes and scheduled work stay paused. The
update commits only after both the app and updater are ready.

If an update fails before it commits, Piped restores the previous database schema, records,
sessions, and plugin files, then starts the previous version. Recovery can resume after an
interruption. Once the update commits and writes resume, automatic recovery cannot overwrite newer
records with the old checkpoint.

If cleanup or rollback fails, Piped blocks further updates. Keep the recovery files, resolve the
reported error, and restart Piped or its updater companion to resume recovery. A committed update
keeps its new version and records.

Keep your own [CLI exports](#back-up-and-restore) for later recovery. Automatic checkpoints depend
on this installation's configuration and encryption key and are not portable replacements for
exports.

Allow space for the encrypted archive, compressed database snapshot, and restore staging. Piped
checks database and file metadata before downtime and refuses an update when the estimated
checkpoint workspace would consume the configured free-space reserve. This estimate is advisory;
concurrent writes and compression can change the actual size. The offline checkpoint still checks
space as it writes and must verify completely before replacement. Setting
`PIPED_MIN_FREE_DISK_MIB=0` also disables this early capacity check.

Piped keeps the current and previous verified checkpoints in the private `.piped-upgrade` directory under
`PIPED_DATA_DIRECTORY`. Do not remove recovery files or change configuration during an update or
recovery.

Keep configuration, the database, CA files, and plugin directories outside the updater's private
paths under `PIPED_DATA_DIRECTORY`: `.piped-upgrade`, `.piped-update-*`, `.piped-update.sock`,
`.piped-update.lock`, and `.piped-plugins-*`. Plugin directories must also be separate from the
configuration, database, and executable. Piped refuses unsafe layouts before starting or cleaning
up recovery files.

Native installations also reserve the executable's `.previous`, `.next`, `.update-pending`, and
`.update-handoff` siblings. Do not use those paths for configuration, certificates, or application
data.

For a server database, the configured account needs permission to create, alter, and drop Piped's
own tables, as well as read and write them. It does not need permission to create another database.

Installed official plugins update and roll back with Piped, using the matching verified release
bundle. Their enabled state, settings, secrets, files, schedules, and notification subscriptions are
preserved. Missing plugins are not installed; disabled plugins stay disabled.

A package must exactly match the running release bundle or previous verified update history to
qualify as official. Third-party, locally modified, and unmatched older archives still need manual
review and approval.

Verified replacements live in private `.piped-plugins-VERSION.json` snapshots under
`PIPED_DATA_DIRECTORY`. Keep the current and previous snapshots with your backups. The original
installed archives and `.env` approvals stay unchanged.

The updater is part of Piped. Native release builds supervise their server automatically.
The binary installer prepares `/usr/local/lib/piped/piped` and its dedicated directory with
ownership matching the installing UID:GID, and creates `/usr/local/bin/piped` as a command
symlink. The shared `/usr/local/bin` directory keeps its existing ownership. If you use the
systemd setup above, its ownership commands transfer that directory and the data to the
`piped` service account. Keep both the
executable and its directory at mode `755`; group or other write access is refused. Keep
`/usr/local/bin` owned by root. Custom installation directories must be dedicated to Piped,
owned by the runtime account, and writable on the current filesystem.

The update dialog identifies unsafe executable permissions, unsafe directory permissions,
and a directory that Piped cannot write to. Correct permissions take effect on the next
status check. An unavailable release check or missing/inaccessible updater socket is reported
separately; it does not imply that a running supervisor needs enabling.

For an older installation where `/usr/local/bin/piped` is the executable itself, stop Piped
and copy that binary to the new dedicated directory before replacing the command with a
symlink. The installer refuses existing destinations. For the documented systemd account:

```bash
sudo systemctl stop piped
sudo install -d -m 755 -o piped -g piped /usr/local/lib/piped
sudo install -m 755 -o piped -g piped /usr/local/bin/piped /usr/local/lib/piped/piped
sudo ln -sfnT /usr/local/lib/piped/piped /usr/local/bin/piped
sudo systemctl start piped
```

The existing service command continues to work through the symlink. New service units use
`ExecStart=/usr/local/lib/piped/piped`. The configuration and database stay at their existing paths.

Read-only/package-managed installations retain notifications and must be upgraded by their
package/deployment manager. Development/source builds never replace themselves.

Native updates refresh the server and supervisor, then check readiness again before committing.
Until both are ready, Piped keeps the previous executable and recovery instructions. A failed
supervisor startup restores the previous version.

After installing a newer executable over beta7 or earlier, restart the native service once to load
this behavior. If startup finds a replacement interrupted before the supervisor handoff, it restores
and reloads the previous supervisor before accepting another update. The recovery record stays until
both restored processes are ready.

The Compose installation above starts the same integrated updater in the `piped-updater` service.
Use **Update available** in the UI as for a native installation. Only the companion receives Docker
access; the app communicates over its private Unix socket. Keep its project directory mounted at the
same absolute path as on the host, and retain the private `.piped-updater-state` directory across
companion replacement.

The application's initial Compose healthcheck runs `piped healthcheck`, verifying local `/api/ready`
and the running release version. It runs every ten seconds with a three-second timeout, a
thirty-second startup period and three retries. The companion disables the image's inherited HTTP
probe because it serves a Unix socket. Its startup must not depend on application health: it needs
to recover an unhealthy application after an interrupted update.

Before stopping the app, the updater verifies the release, matching plugins, schema fingerprint, and
official image digest. It records the recovery operation and writes a private
`compose.override.yaml` that pins both services to verified images. Your base `compose.yaml` and
interpolation `.env` stay unchanged.

A temporary worker from the trusted installed companion image replaces the companion too. Both
previous containers remain until the app passes its healthcheck and the new companion confirms
readiness through private recovery state. If readiness fails, the worker restores both previous
containers and image pins. If interrupted, it resumes the recorded operation when Docker restarts
it.

The worker removes itself after completion. Another update waits until Docker confirms removal, even
if the companion restarts during cleanup. The whole update finishes from the UI; no later
`docker compose up -d` is needed.

Each update reuses the same managed override. A failed update restores the image pins from
immediately before that attempt.

Run normal `docker compose` commands from the project directory so the generated override is
included. Do not omit it with `-f compose.yaml`. Keep it with the deployment and its backups; do not
edit it or add other settings to it. Piped refuses an existing custom `compose.override.yaml` rather
than overwriting it.

This integration supports the supplied single-instance layout. Use your deployment manager for Swarm
or Kubernetes. Published host ports must be fixed, as in the example: automatically allocated ports
are refused before downtime because restoring a retained container could change its address. The
companion must be a persistent, independently named container; `--updater-container piped-updater`
enables its coordinated replacement.

Wait for an update or recovery to finish before editing manifests or asking Compose to recreate
services. The updater rejects changed image pins, unrelated projects, unsafe files, and mounts that
expose its project or recovery state to the app.

If verification or recovery fails, keep the private recovery directory, temporary worker, and
previous containers. Check `docker compose logs piped-updater` and
`docker logs piped-update-handoff-NONCE`, using the worker's actual name. Fix the cause before
retrying. Do not remove recovery records or run Compose reconciliation while a worker owns the
operation. Schema changes use the checkpoint and recovery procedure above.

For manual deployment changes, stop the updater before changing its managed pin. Select the desired
official version in `PIPED_IMAGE` and retain it in Compose's interpolation `.env`. Remove only the
generated image override after any update has finished, then pull and recreate through Compose using
that selected version. Keep the matching database backup when moving to an older schema.

For an existing **standalone container not managed by Compose**, updater mode can run from the same
image in a companion container. The following example assumes that application container is named
`piped`, with the UID/GID and data directory shown above:

```bash
docker run -d --name piped-updater --restart unless-stopped \
  --log-driver local --log-opt max-size=10m --log-opt max-file=3 \
  --no-healthcheck \
  --user "$(id -u):$(id -g)" \
  --group-add "$(stat -c %g /var/run/docker.sock)" \
  --cap-drop ALL --security-opt no-new-privileges=true \
  -v /var/lib/piped:/var/lib/piped \
  -v /var/run/docker.sock:/var/run/docker.sock \
  ghcr.io/dj0rdj3/piped:latest updater --container piped
```

Only updater mode gets Docker access, which gives it control of the engine. Never mount the Docker
socket into the application. For rootless Docker, mount its local socket at `/var/run/docker.sock`.
Keep the companion image current when changing deployment configuration, after any update has
finished.

By default, recovery state lives in the companion's private `/tmp/piped-updater` directory and
survives ordinary restarts. To keep it across container replacement, bind a separate private host
directory there. Never mount that directory into the app. Use `--state-directory` to choose another
path.

The example above updates only the application. To update the standalone companion from the UI too,
bind a separate private host directory at the same absolute path in the companion, select it with
`--state-directory`, and add `--updater-container piped-updater`. This state must be persistent and
outside all application mounts. Preflight resolves the bind mount's host source and rejects overlap
or missing persistence. Both containers must be persistent (`--rm` is unsupported), with fixed
published host ports.

If storage pressure stops an update before restart, Piped discards its prepared candidate without
stopping the running application. Free space and retry from the UI. Failed cleanup retains recovery
state and reports that the updater needs recovery.

If release verification fails, the running app stays unchanged. An interrupted replacement is
recovered on the next supervisor or updater start. A candidate that fails readiness is replaced with
the previous version.

The previous native executable stays beside the installed file as `piped.previous`, including after
rollback, so recovery can survive another interruption. Keep the app container's Piped healthcheck
enabled. Updates preserve the database location and encryption key. Failed schema upgrades restore
both the database and the app; replacing the executable alone is insufficient.

For diagnostics, use `journalctl -u piped`, `docker compose logs piped`, or
`docker logs piped-updater` for a standalone companion.

## Back up and restore

Stop Piped and run the export as the service account, selecting its private configuration. Choose a
destination outside the live data and plugin directories.

The encrypted archive includes the logical database, effective configuration and encryption key
(including environment values), installed plugin archives, plugin storage, and retained official
plugin snapshots. Store the separate recovery passphrase safely. You need both the archive and
passphrase to recover the installation.

```sh
PIPED_ENV_FILE=/var/lib/piped/.env piped export /secure/installation.piped-backup
```

The terminal hides and confirms the export passphrase. Existing destinations are never replaced.
`piped database-version` reports validated applied migration checksums, the executable's schema
fingerprint and pending migrations without modifying the database.

Restore into a new, absent or empty installation directory. Keep the old installation for diagnosis,
and use a binary that recognizes the backup's migration history.

Piped stages the restore privately, then renames the complete directory into place. The service
account therefore needs write access to the parent directory, and the destination cannot be a mount
point. Use a child of the writable data directory, including inside a Docker data mount.

```sh
PIPED_ENV_FILE=/var/lib/piped/restored/.env piped restore /secure/installation.piped-backup
```

The terminal asks for the recovery passphrase and destination database. SQLite is the default. For
PostgreSQL, MariaDB, or MySQL, enter a **new DSN** for an empty database; input is hidden. Piped
never reuses the archived DSN. Populated or unrelated server databases are refused before
migrations. A pending restore may reopen populated data only if the committed transaction identity
matches its recovery journal.

Configuration and plugin paths move to the new installation. The original encryption key and public
record IDs are preserved. Browser sessions and development keys are revoked; personal keys remain
valid.

Sign in again, check plugin files, and run a harmless SSH job before switching the service. Keep the
selected `PIPED_ENV_FILE` path in the service configuration.

A bare installation can restore and then start in one command:

```sh
PIPED_ENV_FILE=/var/lib/piped/restored/.env piped --restore /secure/installation.piped-backup
```

For unattended exports, `--passphrase-stdin` reads one passphrase from standard input. An unattended
restore also needs `--target-config /private/destination.env`: a private regular file with
`PIPED_DATABASE_DRIVER` and, for a server database, `PIPED_DATABASE_DSN`. Keep it outside the empty
restore directory. Never put passphrases or DSNs in command arguments. Restore is CLI-only; there is
no browser or HTTP endpoint.

Before starting the restored service, check that environment overrides match its database, key, and
relocated paths. Bare and pending restores reject conflicting overrides before connecting. After
correcting them, start normally rather than repeating a completed restore.

For Docker, stop the service with `docker compose stop piped` and prepare the owner-writable data
mount as in the installation steps, then restore into its `restored` child. The archive mount is
read-only:

```sh
docker compose run --rm --no-deps \
  --env PIPED_ENV_FILE=/var/lib/piped/restored/.env \
  --volume /secure/installation.piped-backup:/restore.piped-backup:ro \
  piped restore /restore.piped-backup
```

Use the destination database's Docker network when needed. Review the restored listener and public
URL using the Docker configuration instructions, then start the normal Compose service after adding
`PIPED_ENV_FILE` under the application's `environment`:

```yaml
environment:
  PIPED_ENV_FILE: /var/lib/piped/restored/.env
```

Also set the companion's `--directory` to `/var/lib/piped/restored` so its private updater socket
uses the restored data root. Run `docker compose up -d` and retain both settings whenever the
containers are recreated. A bare container can use `--restore` in the same way, continuing into
server startup after restoration.

Before making the installation available, Piped authenticates the archive and validates its files,
migration history, database rows, and encryption key in private staging. Interrupted server restores
keep a journal. Restart with the published configuration so Piped can confirm the SQL commit before
services start; never remove the journal manually.

Restore syncs files and nested directories before publication so acknowledged plugin files survive
power loss. Ordinary reads need no extra syncs. Allow disk space for the complete compressed
snapshot, restored database, and plugin files, plus an appropriate maintenance window. Export and
restore stream bounded chunks; the export snapshot is staged beside the archive rather than in
memory-backed temporary storage.

Failed commands remove their staging files. An abrupt termination before publication may leave a
sibling `.piped-restore-*` directory. Remove an abandoned stage only after stopping restore commands
and keeping the encrypted archive. A published restore journal must be reconciled by Piped instead.

Current exports use logical snapshot format 2 with named table columns. The reader also accepts
beta7's positional format 1. Supported older backups retain their original source-version metadata
after restore. A newer backup format or unknown migration history requires a matching newer reader;
an older executable cannot restore an unknown format. Additive fields with migration defaults can be
restored from older backups without reinterpreting stored IDs or ciphertext.

Vendor database backups remain useful. For SQLite file copies, stop Piped and copy the data
directory including any remaining WAL files. For server databases, use the vendor's consistent
backup procedure. Preserve the matching configuration, key, plugin files and migration history.
Never initialize a new key over restored data.

## Upgrade and recover

- Take a verified backup first. Stop the old service before starting its replacement. Keep schema
  history and checksums intact; never edit them to bypass a startup error.
- Use additive migrations supplied by the new binary. A binary predating the restored schema is not
  a supported rollback; restore its matching database backup as well.
- Normal shutdown stops accepting new work, cancels scripts, waits for remote cleanup, and saves
  output/results for a bounded period before releasing ownership. Interrupted history is recovered
  on restart; scripts are never replayed automatically.
- Unclean ownership takeover may wait for predecessor cleanup. A second live server cannot take over
  the same database. Investigate ownership loss/network errors before restarting repeatedly; do not
  remove a lock or history row manually.
- For an uncertain API mutation, read current resource state before retrying. Use the same request
  ID when retrying an execution request. Never blindly replay terminal input or a remote script
  after losing its acknowledgement.

## Storage and deployment bounds (unreleased after beta7)

`PIPED_MIN_FREE_DISK_MIB` defaults to `256`; supported values are `0` through `1048576`, with `0`
explicitly disabling the local reserve. Process environment wins over the private `.env`.

The app samples its local data, plugin and SQLite volumes every five seconds. A sample older than
fifteen seconds, an unavailable volume or exhausted inodes blocks new work and makes readiness fail.
The authenticated UI shows a capacity warning.

Reads, cancellation and lookup of an already admitted request remain available. A blocked schedule
minute is skipped, without catch-up. An active output producer preserves its last committed block,
then reports failure if capacity becomes limited.

This is headroom protection, not a filesystem quota; other processes and bursts can still exhaust
space between probes. Monitor remote PostgreSQL, MariaDB and MySQL server storage separately.

Exports, restores and plugin writes check their actual local destinations. An export to a healthy
external volume remains possible when the app volume is low. Allow additional space for SQL journals
and staging. Logical recovery decoding is bounded to one TiB independently of the compressed archive
limit, including concatenated gzip members. Backup and restore remain CLI-only, with a new hidden
DSN prompt for server database destinations.

Completed run history and output are kept for 30 days by default. Set
`PIPED_LOG_RETENTION_DAYS` to choose between 1 and 36500 days. Existing explicit settings stay
unchanged, including a previously configured seven-day retention period.

Small execution writes coalesce for up to fifty milliseconds into at most 256 packets and 256 KiB
per transaction; full 64 KiB blocks flush promptly. Callers receive success only after the durable
commit. SQLite retains `synchronous=FULL`. Retention uses indexed, bounded transactions on a minute
maintenance cycle instead of a single large cascade. Compression and idle reclamation remain
asynchronous. The retention indexes are applied through database migrations. Integrated updates
create a verified checkpoint first and restore it if the upgrade fails before commitment. For a
manual upgrade from beta7, take your own verified export and keep the old binary with its matching
backup.

The Compose examples cap each service at one GiB with no additional swap, and set
`GOMEMLIMIT=768MiB`. These are maxima, not preallocated memory. The app has two CPU and 256 PID
limits; the companion has one CPU and 128 PIDs. Adjust the memory and Go soft limit together for
your workload, leaving headroom for non-Go memory. Systemd examples use matching memory and swap
bounds. A five-minute local test ran 100 concurrent SSH scripts across ten jobs, checked 35.4 MB of
masked output and peaked around 214 MiB app RSS. That test does not measure physical HDD/SSD
throughput or simultaneous maximum-memory WASI guests. Up to four plugin guests can consume
additional memory under their existing sandbox limits.

The updater records which images it downloaded. It keeps the current and previous images and cleans
up only older images it introduced that have no tags, shared digests, or container references.
Images already present before the update are left alone. Cleanup waits until recovery finishes, and
a Docker refusal leaves the image in place. Piped never runs a global prune or deletes an image by a
mutable tag. Failed candidate plugin snapshots are removed; current and previous verified snapshots
remain available for recovery.

## Release authenticity (unreleased after beta7)

Before stopping Piped, the updater verifies the signed release manifest using public Sigstore trust
roots, refreshed through authenticated TUF metadata. It checks the official GitHub release workflow,
repository and owner IDs, source commit, and release tag, together with certificate transparency and
signing-time evidence. The manifest identifies the expected binaries, plugin bundle, database
schema, dependency inventory, and immutable container image digest. Downloaded files must also match
the checksum file. If verification or the trust refresh fails, Piped keeps running. TLS exceptions
for plugin connections do not change update trust.

New releases include `release-manifest.json`, `release-manifest.sigstore.json` and
`dependency-inventory.spdx.json`. The SPDX inventory identifies compiled Go modules, Go toolchain
and standard library, locked npm build and runtime dependencies, container CA/timezone data package
versions, and release artifact hashes. It marks unknown licenses as unknown. Release tags
are published only after signed assets exist. Older beta7 binaries do not gain these checks
retroactively. See [security reporting](../SECURITY.md) and
[compatibility promises](COMPATIBILITY.md).

## Diagnose failures

Run `piped diagnose` as the installation's normal user. For Compose, use:

```sh
docker compose exec piped /usr/local/bin/piped diagnose
```

The command checks configuration syntax, database migration status, local capacity, and the running
server's readiness/version without creating a database, applying migrations, starting workers or
changing records. It prints a JSON report with fixed codes and exits unsuccessfully if a check
fails. DSNs, keys, paths, addresses and underlying errors are omitted. It reads the same effective
environment and private configuration as the app; run it inside the service's environment when
settings are supplied there.

`configuration_invalid` means to check the private file's permissions and supported settings.
`database_unavailable` means to check database access and migration history; `migrations_pending`
reports a schema that has not been upgraded. `storage_low` or `storage_unavailable` means to check
the local volumes and free space. `server_not_ready_or_version_mismatch` means the listener is
unreachable, not ready, or running another version. An explicitly disabled disk reserve is shown as
`capacity_check_disabled`, without inventing a free-space measurement.

Plugin failures distinguish `plugin_action_timeout`, `plugin_action_cancelled`,
`plugin_output_limit`, `plugin_protocol_error` and `plugin_runtime_error`. The UI includes the code,
and the host logs one sanitized record per failed action. Guest stderr, inputs, file names, secrets
and raw runtime errors stay out of those records. Repeated failures still quarantine the plugin.

Browser requests have a 20-second deadline, including response bodies. A failed or timed-out write
may have completed: refresh its current state before retrying. Piped never automatically replays
mutations or terminal input.

- Use `/api/v1/runtime` with `runs:read` to check active script counts, pending results, write
  retries, execution ownership, local capacity, and shutdown progress. It returns no user identities
  or connection details. Readiness returns 503 while writes need retrying or Piped is shutting down.
- Check disk capacity, RAM, process/container limits and database availability first. Preserve the
  private configuration and records; use disposable fixtures for faults.
- A timed-out API request does not invalidate a valid session or key. Check connectivity before
  replacing credentials, and follow `Retry-After` and resource versions when retrying.
- SSH requires the documented remote tools. With the default host-key policy, verify fingerprints
  through a trusted channel; unknown/changed keys wait before authentication.
- Enable sudo on both the host and the job when it is needed. Check the remote PTY and sudo
  policies, including permission to clean up remote processes. Stored authentication is sent
  separately from terminal input.
- Output storage failures fail executions; persistence retries do not rerun scripts. Review
  sanitized service logs and durable per-host history. Webhook delivery is best effort and does not
  determine execution status.
- Compression releases reusable pages; physical reclamation is asynchronous and may defer while
  jobs/readers/writers are active. Do not run a blocking rebuild on live data.

## Development and verification

The internal API, MCP, and WebMCP tools are available only in development builds. Use them with the
checkout's development `.env` and data, never production data. Issue short-lived CLI keys with only
the scopes needed, capture them privately, and revoke their IDs in a `finally` block. Create and
delete test records through authenticated interfaces, disable their notifications, and use only
designated test hosts for execution checks.

Run `make check` with bounded Go package and test parallelism, and give SQL test containers explicit
memory and CPU limits. Adjust concurrency to available resources and recheck usage between phases.
Preserve build/module caches unless they are damaged or genuinely too large. Remove only
verification files, containers, volumes and images created by the check. Never use system-wide
Docker pruning or delete deployment data to make a test pass.

Shutdown proceeds in this order: stop accepting work and stop maintenance, cancel SSH sessions, join
remote cleanup and final masking/output, drain result persistence within its budget, join
notifications and background workers, release execution ownership, then close storage. Retrying a
saved result never starts another SSH session.

### Plugin data and secrets

Back up `PIPED_PLUGIN_DATA_DIRECTORY` when configured, alongside the database and its matching
private `.env` encryption key. Restore all three for complete plugin state. Use a separate writable
persistent Docker mount; retain the read-only package mount. The data directory and per-plugin
directories must be private (0700), with private regular files (0600), within the documented quotas.
Links and special files are rejected. Empty configuration grants no file access.

Disabling a package or removing its archive preserves state. Delete saved secret slots through the
plugin's Connection settings (or its scoped API); remove file state through the plugin's SDK
actions.

To remove an uninstalled package's retained files, stop Piped and remove only directories identified
before uninstalling, after checking backups. Default uses `<data-directory>/<plugin-id>`; named
configurations use `<data-directory>/<configuration-id>`. Record the host-generated configuration
IDs from the plugin configuration API while the package is still installed and approved.

Host-recorded action reports and notification selections live in SQL and survive package removal.
Before removing a package, disable its notifications if you also plan to delete the selected
notification target.

After approving an updated archive, review and re-save its notification options and schedules;
subscriptions do not grant authority to a different archive.

Approved replacements with the same plugin ID inherit retained state. Treat backend secret access as
a grant of trust; plugin files are not encrypted secret storage.
