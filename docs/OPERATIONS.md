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
sudo curl -fL -o /usr/local/bin/piped "https://github.com/dj0rdj3/piped/releases/download/v1.0.0-beta6/piped-$(uname -m | sed 's/^x86_64$/amd64/;s/^aarch64$/arm64/')"
```

Verify the download, then prepare the data directory and start Piped:

```bash
curl -fsSL https://github.com/dj0rdj3/piped/releases/download/v1.0.0-beta6/SHA256SUMS |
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
The binary and checksum links use the same beta release tag, `v1.0.0-beta6`.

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

Install [Docker Engine](https://docs.docker.com/engine/install/). Run the following
as your normal user with Docker access:

```bash
piped_image=ghcr.io/dj0rdj3/piped:beta
docker pull "$piped_image"
sudo install -d -m 700 -o "$(id -u)" -g "$(id -g)" /var/lib/piped
docker run --rm --user "$(id -u):$(id -g)" \
  --mount type=bind,src="/var/lib/piped",dst=/var/lib/piped \
  "$piped_image" keygen
```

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
port published below.

### Start Docker

```bash
docker run --rm -it --user "$(id -u):$(id -g)" \
  --mount type=bind,src="/var/lib/piped",dst=/var/lib/piped \
  "$piped_image" register

docker run -d --name piped --restart unless-stopped \
  --user "$(id -u):$(id -g)" \
  --cap-drop ALL --security-opt no-new-privileges=true \
  --mount type=bind,src="/var/lib/piped",dst=/var/lib/piped \
  --mount type=bind,src=/etc/localtime,dst=/etc/localtime,readonly \
  -p 127.0.0.1:8080:8080 "$piped_image"
```

Open your HTTPS hostname. The bind mount preserves `.env` and `piped.db`;
back up both. Settings are read from `/var/lib/piped/.env`. `PIPED_ENV_FILE` can select another
mounted file; other process environment variables do not override its settings. The localtime mount uses the host timezone for
cron; without it the image uses UTC. Skip registration for an existing account.

`:beta` follows the latest beta release; `:latest` follows stable releases.
Use `docker logs -f piped` for logs and `docker stop piped` to stop the service.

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
`-p 127.0.0.1:8080:8080`. Leave trusted proxies empty unless you need forwarded
client IPs for rate limiting. For a host binary, trust only `127.0.0.1/32`; for
Docker, trust only the actual proxy peer address seen by Piped, which may be the
bridge gateway. Never trust all addresses. Restart Piped after editing the file:
`sudo systemctl restart piped` for the system service or `docker restart piped`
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
to the configuration and data. Docker's `--restart unless-stopped` handles container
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

For Docker, run updater mode from the **same image** in a companion container.
Use the application's UID/GID and shared data directory. For the installation
commands above:

```bash
docker run -d --name piped-updater --restart unless-stopped \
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
Use `--state-directory` for another private path. Compose/Swarm/Kubernetes-managed
deployments should use their own deployment manager instead of this mode, so its
desired state cannot overwrite a UI update. The configured application container
must be persistent (`--rm` is unsupported).

Downloads and metadata must pass verification before the running installation is
stopped. An interrupted replacement is recovered on the next supervisor/updater
start; a candidate that fails readiness is replaced with the previous version.
The previous native executable is retained as `piped.previous` beside the installed
file, including after rollback, so recovery can be repeated after an interruption.
Keep the application container's Piped healthcheck enabled for update and recovery
readiness checks. Configuration, encryption keys and database files are never replaced by the
updater. Releases that change the database schema require a manual upgrade with
a verified backup, because restoring just an executable cannot undo migrations.
Use `journalctl -u piped` or `docker logs piped-updater` for failure diagnostics.

## Back up and restore

Back up the database and separately back up its matching private .env encryption key.
Keep both backups access-controlled. Losing the key makes encrypted values unrecoverable.

For a simple SQLite backup, stop Piped cleanly, ensure no process is using the database,
then copy the data directory including any remaining WAL files. Do not copy just the
main file while the database is running. For server databases, use the vendor's consistent
backup/snapshot procedure with matching schema/history and preserve the deployment key.

To restore, stop the service, retain the failed installation for diagnosis, restore a
consistent backup plus its matching configuration/key and private ownership/permissions,
and start the matching application version. Verify login, public metadata and a harmless
controlled SSH job. Never initialize a fresh key over an existing deployment.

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
