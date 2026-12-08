# Operations

Use the [current requirements](../REQUIREMENTS.md) for guarantees, [DEV.md](../DEV.md)
for builds/Docker commands and [API.md](../API.md) for integration contracts.

## Deploy and start

1. Install a release binary or GHCR image using the [README](../README.md#install).
   Source builds use make build or the production Docker target with CGO disabled.
   Production artifacts must pass integration-exclusion and binary vulnerability checks.
2. Use `/var/lib/piped` for persistent data and configuration. Run piped keygen only for a new deployment,
   piped register only before the first account, then piped with no runtime flags.
3. Keep .env a regular 0600 file and SQLite's directory 0700. Retain the same data
   directory and encryption key across restarts and upgrades. Do not print the key/DSN.
4. Network access requires an HTTPS reverse proxy, its exact PIPED_PUBLIC_URL, preserved
   Host and WebSocket forwarding. Bind/publish the backend privately; trust only actual
   proxy peer addresses. See DEV.md for the non-root Docker bind-mount procedure.
5. /api/health reports HTTP availability. /api/ready reports execution readiness
   without issuing a database query per probe; it uses monitored ownership and pending
   persistence state. Check startup logs for successful initialization;
   a competing execution owner, damaged migrations or wrong vault key must fail startup.
   Direct backend probes must send the configured public-origin or listener Host,
   including its port; forwarded host headers do not satisfy this check.

## Binary installation

Download the latest Linux beta release (x86_64 or ARM64):

```bash
sudo curl -fL -o /usr/local/bin/piped "https://github.com/dj0rdj3/piped/releases/download/v1.0.0-beta7/piped-$(uname -m | sed 's/^x86_64$/amd64/;s/^aarch64$/arm64/')"
```

Verify the download, then prepare the data directory and start Piped:

```bash
curl -fsSL https://github.com/dj0rdj3/piped/releases/download/v1.0.0-beta7/SHA256SUMS |
  sed -n "s|  piped-$(uname -m | sed 's/^x86_64$/amd64/;s/^aarch64$/arm64/')$|  /usr/local/bin/piped|p" |
  sha256sum -c - &&
sudo chmod 755 /usr/local/bin/piped &&
sudo install -d -m 700 -o "$(id -u)" -g "$(id -g)" /var/lib/piped &&
piped keygen &&
piped register &&
piped
```

Open [http://127.0.0.1:8080](http://127.0.0.1:8080) and sign in. Piped uses
`/var/lib/piped/.env` and `/var/lib/piped/piped.db`, regardless of the working
directory. For an existing installation, skip `keygen` and `register`.
The binary and checksum links use the same beta release tag, `v1.0.0-beta7`.

To use another configuration file, set `PIPED_ENV_FILE` before running any command:

```bash
PIPED_ENV_FILE=/srv/piped/.env piped
```

Set `PIPED_DATA_DIRECTORY` in that file to choose the data directory. SQLite uses
`piped.db` in that directory unless `PIPED_DATABASE_PATH` selects another file. Plugin archive
and storage paths remain configurable through `PIPED_PLUGIN_DIRECTORY` and
`PIPED_PLUGIN_DATA_DIRECTORY`. Paths may be absolute or relative to the process's
working directory; use absolute paths for services.

For network access, set `PIPED_PUBLIC_URL` in `.env` to your exact HTTPS origin.
Use a reverse proxy that preserves the Host header and forwards WebSocket
connections to `http://127.0.0.1:8080`. Keep the backend listener private.
[Nginx with a self-signed certificate](#nginx-with-a-self-signed-certificate) provides
a complete example for binary and Docker installations.
[.env.example](../.env.example) lists supported settings.

Set `PIPED_SSH_HOST_KEY_APPROVAL=false` in the private `.env` and restart Piped
to skip SSH fingerprint approval for manual and scheduled runs, including changed
keys. This permits server impersonation and credential exposure. The default is
`true`; omitted or empty values also require approval. Bypassed connections do
not save approvals. Restore `true` and restart to resume verification.

## Docker installation

Install [Docker Engine](https://docs.docker.com/engine/install/) and its
[Compose plugin](https://docs.docker.com/compose/install/). Run these commands as
your normal user with Docker access, in a separate deployment directory:

```bash
mkdir -p ~/piped-compose
cd ~/piped-compose
export PIPED_UID="$(id -u)" PIPED_GID="$(id -g)"
export PIPED_DOCKER_GID="$(stat -c %g "${PIPED_DOCKER_SOCKET:-/var/run/docker.sock}")"
mkdir -m 700 -p .piped-updater-state
sudo install -d -m 700 -o "$(id -u)" -g "$(id -g)" /var/lib/piped
```

Save the following as `compose.yaml`, also available in the repository's
[Compose example](../compose.yaml):

```yaml
services:
  piped:
    image: ${PIPED_IMAGE:-ghcr.io/dj0rdj3/piped:beta}
    container_name: piped
    user: '${PIPED_UID:?Set PIPED_UID}:${PIPED_GID:?Set PIPED_GID}'
    restart: unless-stopped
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
    image: ${PIPED_IMAGE:-ghcr.io/dj0rdj3/piped:beta}
    user: '${PIPED_UID:?Set PIPED_UID}:${PIPED_GID:?Set PIPED_GID}'
    restart: unless-stopped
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

Run Compose commands from this deployment directory. Export `PIPED_UID` and
`PIPED_GID` and `PIPED_DOCKER_GID` again in a new shell, or save those non-secret IDs in Compose's `.env`
next to `compose.yaml`. That interpolation file is separate from Piped's private
`/var/lib/piped/.env`; do not copy the deployment key into it or use the private
file as Compose's `env_file`. `PIPED_IMAGE` optionally selects another image;
it defaults to the official beta image. The companion alone mounts the Docker
socket and Compose project, granting it engine control; the application does not.
For rootless Docker, set `PIPED_DOCKER_SOCKET` to its local Unix socket before
computing the socket group. Keep the project and `.piped-updater-state` outside
all directories mounted into the application.

### Docker configuration

Edit `/var/lib/piped/.env`, preserving the generated encryption key:

```dotenv
PIPED_LISTEN=0.0.0.0:8080
PIPED_PUBLIC_URL=https://piped.example.com
PIPED_TRUSTED_PROXIES=
```

Replace `piped.example.com` with your HTTPS hostname. Configure a reverse proxy
to `http://127.0.0.1:8080` that preserves the Host header and forwards WebSocket
connections. Leave trusted proxies empty unless forwarded client IPs are needed;
then trust only the actual proxy peer IP or a narrow CIDR.
The [Nginx example](#nginx-with-a-self-signed-certificate) works with the loopback
port published by the Compose file.

### Start Docker Compose

```bash
docker compose run --rm --no-deps piped register
docker compose up -d
```

Open your HTTPS hostname. The bind mount preserves `.env` and `piped.db`;
back up both. Supported process variables override values in `/var/lib/piped/.env`; unset
variables fall back to the file and then defaults. `PIPED_ENV_FILE` selects another
mounted file. Add runtime overrides under the service's `environment` mapping;
Compose does not automatically forward exported host variables into the container.
Explicit CLI options have highest precedence. Empty process values
use each setting's empty-value behavior; they do not fall back to the file. The localtime mount uses the host timezone for
cron; without it the image uses UTC. Skip registration for an existing account.

`:beta` follows the latest beta release; `:latest` follows stable releases.
Use `docker compose logs -f piped` for logs and `docker compose stop piped` to stop
the service. `docker compose down` removes containers and the Compose network;
the bind-mounted data remains on the host.
The commands use Docker's compressed, rotating [`local` logs](https://docs.docker.com/engine/logging/drivers/local/), capped at three
10 MB files per container. Adjust those limits to your diagnostic retention needs.
Native systemd installations use the host's journald retention policy.

## Nginx with a self-signed certificate

This example runs Nginx on the same Linux host as Piped and serves
`https://piped.example.com`. Install Nginx and OpenSSL 3 using your distribution's
packages. Point that hostname at the server using local DNS or each client's hosts
file. Replace `piped.example.com` throughout with your hostname.

### Configure Piped

Edit `/var/lib/piped/.env`, keeping its generated encryption key:

```dotenv
PIPED_LISTEN=127.0.0.1:8080
PIPED_PUBLIC_URL=https://piped.example.com
PIPED_TRUSTED_PROXIES=
```

For Docker, keep `PIPED_LISTEN=0.0.0.0:8080` inside the container and publish only
`127.0.0.1:8080:8080` in Compose's `ports`. Leave trusted proxies empty unless you need forwarded
client IPs for rate limiting. For a host binary, trust only `127.0.0.1/32`; for
Docker, trust only the actual proxy peer address seen by Piped, which may be the
bridge gateway. Never trust all addresses. Restart Piped after editing the file:
`sudo systemctl restart piped` for the system service or `docker compose restart piped`
for Docker.

### Create the certificate

Run this single command on the Nginx host, replacing `piped.example.com` with
your hostname. It creates a self-signed certificate and a private key without
interactive prompts:

```bash
sudo openssl req -x509 -newkey rsa:2048 -noenc -days 365 \
  -subj "/CN=piped.example.com" \
  -addext "subjectAltName=DNS:piped.example.com" \
  -addext "basicConstraints=critical,CA:FALSE" \
  -keyout /etc/ssl/private/piped.key -out /etc/ssl/certs/piped.crt
```

The subject alternative name must match the browser hostname. To use an IP address
instead, use `IP:192.0.2.10` in that extension and the same address in
`PIPED_PUBLIC_URL` and Nginx's `server_name` and redirect. OpenSSL creates the key
with private permissions. Keep it on the server; distribute only the certificate.
Use fresh filenames if either output file already exists.

### Configure Nginx

Create `/etc/nginx/conf.d/piped.conf` with the following content. It must be
included inside Nginx's existing `http` block; the `map` belongs outside the
`server` blocks. This example uses the standard root master process to read the
private key. Allow inbound TCP ports 80 and 443 from your intended clients; keep
port 8080 private.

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

The proxy preserves the original Host and WebSocket upgrades for interactive
terminals. It replaces incoming client-IP headers because Nginx is the only
public-facing proxy in this example. For a non-default HTTPS port, update the
listener, redirect and `PIPED_PUBLIC_URL` to include that port.

Disable Nginx's packaged default site before reloading. On Debian/Ubuntu, use
`sudo unlink /etc/nginx/sites-enabled/default` if that symlink exists.

Validate the configuration before reloading:

```bash
sudo nginx -t && sudo systemctl reload nginx
```

### Trust and verify

Verify the certificate's SHA-256 fingerprint through a trusted channel before
importing `piped.crt` into each client's OS/browser certificate store as a trusted
server certificate. Browser trust procedures vary; use a private CA or a publicly
trusted certificate if your browser cannot trust an individual server certificate.
Trust the certificate before signing in. Piped does not send HSTS. Never
distribute `piped.key` or disable TLS verification.

```bash
openssl x509 -in /etc/ssl/certs/piped.crt -noout -sha256 -fingerprint
curl --fail --cacert /etc/ssl/certs/piped.crt https://piped.example.com/api/health
```

Open `https://piped.example.com`, sign in, and verify live terminal output and
input with a harmless job on a test host. Renew before the 365-day expiry, update
Nginx's certificate paths, validate and reload, and install the replacement
certificate on clients.

## Move an existing installation

Stop Piped before moving its files. Copy the existing `.env` and SQLite database,
including any remaining `-wal` and `-shm` files, into `/var/lib/piped`. Keep the same
encryption key and private permissions. Set `PIPED_DATABASE_PATH=/var/lib/piped/piped.db`
in the moved configuration, then start `/usr/local/bin/piped`. Verify login and your
saved records before removing the old copy. Piped never moves an existing database
automatically. External databases keep their existing DSN.

## Remote host requirements

Remote hosts need Linux, SSH with PTY support, Bash, `stty`, `sleep`, `mktemp`,
`chmod`, and `rm`; non-root jobs also need `setpriv`, and job secrets need `base64`.

## Run the binary on boot

After the binary installation, stop any foreground instance with Ctrl+C. Create the
service account and give it ownership of Piped's data:

```bash
id piped >/dev/null 2>&1 || sudo useradd --system --user-group --home-dir /var/lib/piped --shell /bin/false piped
sudo chown -R piped:piped /var/lib/piped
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
ExecStart=/usr/local/bin/piped
Restart=on-failure
RestartSec=5
UMask=0077
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
```

Enable the service and start Piped:

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now piped
```

Use `sudo journalctl -u piped -f` for logs and `sudo systemctl stop piped` before
replacing the binary. For custom paths, update `ExecStart` and `WorkingDirectory`,
set `Environment=PIPED_ENV_FILE=/path/to/.env`, and give the `piped` account access
to the configuration and data. Compose's `restart: unless-stopped` handles container
restarts when Docker starts.

## Integrated updates

Release builds check for newer official releases after sign-in. Stable releases
stay on the stable channel; prereleases can advance to newer prereleases or stable
releases. Open **Update available** at the top of the navigation, then **Update**.
The modal follows verification, restart, readiness and recovery. It can be closed
and reopened while the update continues. Reload the page when the update succeeds.
Restarting interrupts running jobs; finish important work first.

The same update downloads and verifies the matching official plugin bundle.
Already installed official plugins follow the selected Piped version, including
rollback, with their enabled state, settings, secrets, files, schedules and
notification subscriptions retained. Missing plugins are not installed and disabled
plugins stay disabled. Third-party and locally modified archives keep their manual
approval rules. Official provenance must match the running release bundle or
previous verified update history. Unmatched older archives need a manual upgrade.
Verified replacements use private `.piped-plugins-VERSION.json` snapshots under
`PIPED_DATA_DIRECTORY`; keep the current and previous snapshots with backups. The
installed archives and `.env` approvals are not rewritten.

Everything is included in `piped`. Native release builds supervise their server
process automatically. One-click replacement requires an installation directory
writable by the service account. For the systemd service above, stop Piped, move
only the executable into a dedicated directory, and preserve its command path:

```bash
sudo systemctl stop piped
sudo install -d -m 755 -o piped -g piped /opt/piped
sudo install -m 755 -o piped -g piped /usr/local/bin/piped /opt/piped/piped
sudo ln -sfn /opt/piped/piped /usr/local/bin/piped
sudo systemctl start piped
```

Keep this directory dedicated to Piped. The configuration and database stay at
their existing paths. Foreground installations use the same ownership rule with
their own account. Read-only/package-managed installations retain notifications
but must be upgraded by their package/deployment manager. Development/source
builds never replace themselves.

The Compose installation above starts the same integrated updater in the
`piped-updater` service. Use **Update available** in the UI as for a native
installation. Only the companion receives Docker access; the app communicates
over its private Unix socket. Keep its project directory mounted at the same
absolute path as on the host, and retain the private `.piped-updater-state`
directory across companion replacement.

The application's initial Compose healthcheck runs `piped healthcheck`, verifying local
`/api/ready` and the running release version. It runs every ten seconds with a
three-second timeout, a thirty-second startup period and three retries. The
companion disables the image's inherited HTTP probe because it serves a Unix
socket. Its startup must not depend on application health: it needs to recover
an unhealthy application after an interrupted update.

Before downtime, the updater verifies the selected release, matching plugins,
schema fingerprint and official registry image digest. It records recovery
intent, then publishes a private, generated `compose.override.yaml` that pins
both services' images. Your `compose.yaml` and interpolation `.env` remain
unchanged. A temporary worker, started from the trusted installed companion image,
then replaces the companion itself. Both previous containers remain available
until the application passes its healthcheck and the new companion proves readiness
through its private recovery state. The worker removes itself after completion. A second update remains blocked until
Docker confirms that worker has been removed.
The entire update finishes from the UI; no subsequent `docker compose up -d` is needed.
Failed readiness restores both previous containers and their pinned images.
An interrupted worker resumes the recorded operation when Docker restarts it.
Each subsequent UI update replaces the same managed override; manifests do not
accumulate. Failed updates restore the pins from immediately before that update.

Use normal `docker compose` commands from the project directory, so its automatic
override is included. Do not omit it with an explicit `-f compose.yaml`. Keep the
generated override with the deployment and its backups; do not edit it or combine
other settings into it. Existing custom `compose.override.yaml` files are refused
rather than overwritten. This integration supports the supplied, single-instance
layout; Swarm and Kubernetes remain deployment-manager operations. Use fixed published
host ports, as in the example. Automatically allocated ports are refused before
stopping either service because restarting the retained container could change
its address. The companion must be a persistent, independently named container;
`--updater-container piped-updater` enables its coordinated replacement.

Wait for a UI update or recovery to finish before editing manifests or running
Compose reconciliation. The updater refuses changed image pins, unrelated
projects, unsafe files and mounts exposing its project/recovery state to the app.
If verification or recovery fails, retain the private recovery directory, temporary
worker and previous containers. Inspect `docker compose logs piped-updater` and
`docker logs piped-update-handoff-NONCE` (using the worker's actual name), then
resolve the cause before retrying. Do not remove recovery records or manually
reconcile Compose while a worker owns the operation.
Releases with schema changes still require a verified backup and manual upgrade.

For manual deployment changes, stop the updater before changing its managed pin.
Select the desired official version in `PIPED_IMAGE` and retain it in Compose's
interpolation `.env`. Remove only the generated image override after any update
has finished, then pull and recreate through Compose using that selected version.
Keep the matching database backup when moving to an older schema.

For an existing **standalone container not managed by Compose**, updater mode can
run from the same image in a companion container. The following example assumes
that application container is named `piped`, with the UID/GID and data directory
shown above:

```bash
docker run -d --name piped-updater --restart unless-stopped \
  --log-driver local --log-opt max-size=10m --log-opt max-file=3 \
  --no-healthcheck \
  --user "$(id -u):$(id -g)" \
  --group-add "$(stat -c %g /var/run/docker.sock)" \
  --cap-drop ALL --security-opt no-new-privileges=true \
  -v /var/lib/piped:/var/lib/piped \
  -v /var/run/docker.sock:/var/run/docker.sock \
  ghcr.io/dj0rdj3/piped:beta updater --container piped
```

Only updater mode receives Docker access, which grants control of the engine.
The application container must not mount the Docker socket. For rootless Docker,
mount its local socket at `/var/run/docker.sock` instead. Keep the companion image
current when updating deployment configuration, after any update has finished.
Recovery state stays in the companion's private `/tmp/piped-updater` directory
across ordinary container restarts. To preserve it across companion replacement,
bind a separate private host directory there; never mount it into the application.
Use `--state-directory` for another private path. The example above updates only the
application. To update the standalone companion from the UI too, bind a separate
private host directory at the same absolute path in the companion, select it with
`--state-directory`, and add `--updater-container piped-updater`. Keep that state
outside application mounts. Preflight resolves the companion bind mount to its
host source and refuses missing persistence or overlap with any application mount.
Both containers must be persistent (`--rm` is unsupported)
and any published host ports must be fixed.

For integrated updates, downloads and metadata must pass verification before the
running installation is stopped. An interrupted replacement is recovered on the next supervisor/updater
start; a candidate that fails readiness is replaced with the previous version.
The previous native executable is retained as `piped.previous` beside the installed
file, including after rollback, so recovery can be repeated after an interruption.
Keep the application container's Piped healthcheck enabled for update and recovery
readiness checks. Configuration, encryption keys and database files are never replaced by the
updater. Releases that change the database schema require a manual upgrade with
a verified backup, because restoring just an executable cannot undo migrations.
Use `journalctl -u piped`, `docker compose logs piped`, or, for the standalone
companion, `docker logs piped-updater` for failure diagnostics.

## Back up and restore

Stop Piped before exporting. Run the command as the service account with its private
configuration selected. Choose a destination outside the live data and plugin
directories. The encrypted export includes the logical database, matching
effective configuration and encryption key (including environment values),
installed plugin archives, plugin storage, and
retained official plugin snapshots. Keep the separate recovery passphrase somewhere
safe; neither the archive nor the passphrase alone can recover the installation.

```sh
PIPED_ENV_FILE=/var/lib/piped/.env /usr/local/bin/piped export /secure/installation.piped-backup
```

The terminal hides and confirms the export passphrase. Existing destinations are
never replaced. `piped database-version` reports validated applied migration
checksums, the executable's schema fingerprint and pending migrations without
modifying the database.

Restore into a new, absent or empty installation directory. Keep the old installation
for diagnosis, and use a binary that recognizes the archive's migration history.
Its parent directory must be writable by the service account. Publication renames
a private staged directory, so the destination itself must not be a mount point.
Use a child of the writable data directory, including inside a Docker data mount.

```sh
PIPED_ENV_FILE=/var/lib/piped/restored/.env /usr/local/bin/piped restore /secure/installation.piped-backup
```

The terminal asks for the recovery passphrase and destination database family.
SQLite is the default. PostgreSQL, MariaDB and MySQL require a **new DSN**, entered
with input hidden, for an empty destination database. The archived DSN is never
reused. Configuration and plugin paths are relocated to the new installation;
the original encryption key and public record IDs are preserved. Browser sessions
and development keys are revoked; personal keys remain valid. Verify login, plugin
files and a harmless SSH job before replacing the old service configuration.
Retain the selected `PIPED_ENV_FILE` path in that service configuration.
An existing server database is checked before migrations; populated or unrelated
databases are refused. Recovery may reopen populated data only when its committed
transaction identity matches the pending restore journal.

A bare installation can restore and then start in one command:

```sh
PIPED_ENV_FILE=/var/lib/piped/restored/.env /usr/local/bin/piped --restore /secure/installation.piped-backup
```

For automation, `--passphrase-stdin` reads one passphrase from standard input.
Restore also requires `--target-config /private/destination.env`, a private regular
configuration file containing the destination `PIPED_DATABASE_DRIVER` and, for a
server database, `PIPED_DATABASE_DSN`. Keep this file outside the empty restore
directory. Never put passphrases or DSNs in command arguments. Restores have no
browser or HTTP endpoint. Before starting the restored service, align any
environment overrides with the selected database, key and relocated paths. A bare
or pending restore refuses conflicting overrides before connecting; after fixing
them, start normally rather than repeating an already completed restore.

For Docker, stop the service with `docker compose stop piped` and prepare the
owner-writable data mount as in the installation steps,
then restore into its `restored` child. The archive mount is read-only:

```sh
docker run --rm -it --user "$(id -u):$(id -g)" \
  --cap-drop ALL --security-opt no-new-privileges=true \
  --env PIPED_ENV_FILE=/var/lib/piped/restored/.env \
  --mount type=bind,src=/var/lib/piped,dst=/var/lib/piped \
  --mount type=bind,src=/secure/installation.piped-backup,dst=/restore.piped-backup,readonly \
  ghcr.io/dj0rdj3/piped:beta restore /restore.piped-backup
```

Use the destination database's Docker network when needed. Review the restored
listener and public URL using the Docker configuration instructions, then start
the normal Compose service after adding `PIPED_ENV_FILE` under the application's `environment`:

```yaml
    environment:
      PIPED_ENV_FILE: /var/lib/piped/restored/.env
```

Also set the companion's `--directory` to `/var/lib/piped/restored` so its private
updater socket uses the restored data root. Run `docker compose up -d` and retain
both settings whenever the containers are recreated. A bare container can use `--restore` in the same way,
continuing into server startup after restoration.

Recovery authenticates and validates files, migration history, database rows and
the encryption key in private staging before publication. Interrupted server
restores retain a recovery journal; restart with the published configuration to
reconcile the SQL commit before services start. Do not remove that journal manually.
Restore syncs files and nested directories before publication so acknowledged
plugin files survive a power loss without adding syncs to ordinary reads.
The complete compressed logical snapshot is staged on disk, so allow space for it,
the restored database and plugin files. Export and restore stream bounded chunks;
large installations still need an appropriate maintenance window and free capacity.
Export stages its compressed snapshot beside the destination archive, avoiding
memory-backed temporary storage for large exports.
Failed commands remove their private staging files. An abrupt process termination
before publication can leave a sibling `.piped-restore-*` directory; remove an
abandoned stage only after stopping restore commands and retaining the encrypted
archive. A published restore journal must instead be reconciled by Piped.

Vendor database backups remain useful. For SQLite file copies, stop Piped and copy
the data directory including any remaining WAL files. For server databases, use the
vendor's consistent backup procedure. Preserve the matching configuration, key,
plugin files and migration history. Never initialize a new key over restored data.

## Upgrade and recover

- Take a verified backup first. Stop the old service before starting its replacement.
  Keep schema history and checksums intact; never edit them to bypass a startup error.
- Use additive migrations supplied by the new binary. A binary predating the restored
  schema is not a supported rollback; restore its matching database backup as well.
- Normal shutdown stops admission, cancels scripts, joins remote cleanup and drains
  output/results for a bounded period before releasing ownership. Interrupted history
  is recovered on restart; scripts are never replayed automatically.
- Unclean ownership takeover may wait for predecessor cleanup. A second live server
  cannot take over the same database. Investigate ownership loss/network errors before
  restarting repeatedly; do not remove a lock or history row manually.
- For an uncertain API mutation, read current resource state before retrying. Use the
  same supported admission identity when retrying an execution request. Never blindly
  replay terminal input or a remote script after losing its acknowledgement.

## Diagnose failures

- Use /api/v1/runtime with runs:read for aggregate active scripts, pending results,
  persistence retries, ownership loss and shutdown phase. This returns no identities
  or connection details. Readiness returns 503 during a persistence retry or shutdown.
- Check disk capacity, RAM, process/container limits and database availability first.
  Preserve the private configuration and records; use disposable fixtures for faults.
- API deadlines return retryable errors without invalidating valid sessions/keys.
  Verify connectivity before replacing credentials. Respect Retry-After and versions.
- SSH requires the documented remote tools. With the default host-key policy, verify
  fingerprints through a trusted channel; unknown/changed keys wait before authentication.
- Sudo needs both host and job authorization. Verify target PTY/sudo policy and cleanup
  privileges. Stored authentication stays separate from terminal input.
- Output storage failures fail executions; persistence retries do not rerun scripts.
  Review sanitized service logs and durable per-host history. Webhook delivery is best
  effort and does not determine execution status.
- Compression releases reusable pages; physical reclamation is asynchronous and may
  defer while jobs/readers/writers are active. Do not run a blocking rebuild on live data.

## Development and verification

Internal API/MCP/WebMCP are for the local development build and existing development
.env/data only. Use short-lived least-scope CLI keys captured privately; revoke their
IDs in finally blocks. Create/delete fixture records through authenticated interfaces,
disable fixture notifications and never use unrelated hosts for execution tests.

Run make check with bounded Go package/test parallelism and SQL containers with explicit
memory/CPU limits. Adapt concurrency to observed headroom and recheck resources between phases.
Preserve build/module caches unless they are damaged or genuinely too large. Remove
only verification files, containers, volumes and images created by the check. Never use
system-wide Docker pruning or delete deployment data to make a test pass.

Shutdown dependency order: stop admission and maintenance, cancel SSH sessions,
join remote cleanup and final masking/output, drain result persistence within its
budget, join notifications and background workers, release execution ownership,
then close storage. Result retries never invoke the SSH session factory.

### Plugin data and secrets

Back up `PIPED_PLUGIN_DATA_DIRECTORY` when configured, alongside the database and
its matching private `.env` encryption key. Restore all three for complete plugin
state. Use a separate writable persistent Docker mount; retain the read-only
package mount. The data directory and per-plugin directories must be private
(0700), with private regular files (0600), within the documented quotas. Links and
special files are rejected. Empty configuration grants no file access.

Disabling a package or removing its archive preserves state. Delete saved secret
slots through the plugin's Connection settings (or its scoped API); remove file state through the
plugin's SDK actions. To remove an uninstalled package's retained files, stop Piped
and remove only directories identified before uninstalling, after checking backups.
Default uses `<data-directory>/<plugin-id>`; named configurations use
`<data-directory>/<configuration-id>`. Record the host-generated configuration IDs
from the plugin configuration API while the package is still installed and approved.
Host-recorded action reports and notification selections live in SQL and survive
package removal. Before removing a package, disable its notifications if
you also plan to delete the selected notification target. After approving an
updated archive, review and re-save its notification options and schedules;
subscriptions do not grant authority to a different archive.

Approved replacements with the same plugin ID inherit retained state. Treat backend
secret access as a grant of trust; plugin files are not encrypted secret storage.
