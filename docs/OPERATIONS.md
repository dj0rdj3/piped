# Operations

Use the [current requirements](../REQUIREMENTS.md) for guarantees, [DEV.md](../DEV.md)
for builds/Docker commands and [API.md](../API.md) for integration contracts.

## Deploy and start

1. Install a release binary or GHCR image using the [README](../README.md#install).
   Source builds use make build or the production Docker target with CGO disabled.
   Production artifacts must pass integration-exclusion and binary vulnerability checks.
2. Use a persistent private working directory. Run piped keygen only for a new deployment,
   piped register only before the first account, then piped with no runtime flags.
3. Keep .env a regular 0600 file and SQLite's directory 0700. Retain the same working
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

For a new Linux installation with `curl` and `sha256sum` installed:

```bash
piped_arch=$(uname -m | sed 's/^x86_64$/amd64/;s/^aarch64$/arm64/')
mkdir -m 700 "$HOME/piped"
cd "$HOME/piped"
piped_release=https://github.com/dj0rdj3/piped/releases/latest/download
curl -fLO "$piped_release/piped-$piped_arch"
curl -fLO "$piped_release/SHA256SUMS"
sha256sum --ignore-missing -c SHA256SUMS
mv "piped-$piped_arch" piped
chmod 700 piped
./piped keygen
./piped register
./piped
```

Always start from `$HOME/piped`. Configuration is in `.env`, and SQLite defaults
to `data/piped.db`. Skip `keygen` and `register` for an initialized installation.
The default URL follows GitHub's latest stable release. For beta binaries or a
specific version, set `piped_release` to
`https://github.com/dj0rdj3/piped/releases/download/TAG`, using the tag from
[Releases](https://github.com/dj0rdj3/piped/releases). GitHub excludes prereleases
from its [latest release](https://docs.github.com/en/rest/releases/releases#get-the-latest-release).

For network access, set `PIPED_PUBLIC_URL` in `.env` to your exact HTTPS origin.
Use a reverse proxy that preserves the Host header and forwards WebSocket
connections to `http://127.0.0.1:8080`. Keep the backend listener private.
[.env.example](../.env.example) lists supported settings.

## Docker installation

Install [Docker Engine](https://docs.docker.com/engine/install/). Run the following
as your normal user with Docker access:

```bash
piped_image=ghcr.io/dj0rdj3/piped:beta
docker pull "$piped_image"
mkdir -m 700 "$HOME/piped-data"
docker run --rm --user "$(id -u):$(id -g)" \
  --mount type=bind,src="$HOME/piped-data",dst=/var/lib/piped \
  "$piped_image" keygen
```

### Docker configuration

Edit `$HOME/piped-data/.env`, preserving the generated encryption key:

```dotenv
PIPED_LISTEN=0.0.0.0:8080
PIPED_PUBLIC_URL=https://piped.example.com
PIPED_TRUSTED_PROXIES=
```

Replace `piped.example.com` with your HTTPS hostname. Configure a reverse proxy
to `http://127.0.0.1:8080` that preserves the Host header and forwards WebSocket
connections. Leave trusted proxies empty unless forwarded client IPs are needed;
then trust only the actual proxy peer IP or a narrow CIDR.

### Start Docker

```bash
docker run --rm -it --user "$(id -u):$(id -g)" \
  --mount type=bind,src="$HOME/piped-data",dst=/var/lib/piped \
  "$piped_image" register

docker run -d --name piped --restart unless-stopped \
  --user "$(id -u):$(id -g)" \
  --cap-drop ALL --security-opt no-new-privileges=true \
  --mount type=bind,src="$HOME/piped-data",dst=/var/lib/piped \
  --mount type=bind,src=/etc/localtime,dst=/etc/localtime,readonly \
  -p 127.0.0.1:8080:8080 "$piped_image"
```

Open your HTTPS hostname. The bind mount preserves `.env` and `data/piped.db`;
back up both. Settings are read from the mounted `.env`, not `--env-file` or
container environment variables. The localtime mount uses the host timezone for
cron; without it the image uses UTC. Skip registration for an existing account.

`:beta` follows the newest beta; use `:v1.0.0-beta1` to pin a version.
Use `docker logs -f piped` for logs and `docker stop piped` to stop the service.

## Remote host requirements

Remote hosts need Linux, SSH with PTY support, Bash, `stty`, `sleep`, `mktemp`,
`chmod`, and `rm`; non-root jobs also need `setpriv`, and job secrets need `base64`.

## Run the binary on boot

For the README's `$HOME/piped` installation on a Linux system with systemd,
stop any foreground instance and run `mkdir -p ~/.config/systemd/user`.
Save the following as `~/.config/systemd/user/piped.service`:

```ini
[Unit]
Description=Piped SSH job runner
After=network.target

[Service]
WorkingDirectory=%h/piped
ExecStart=%h/piped/piped
Restart=on-failure
RestartSec=5
UMask=0077
NoNewPrivileges=true

[Install]
WantedBy=default.target
```

Enable the service and allow it to run after logout and at boot:

```bash
systemctl --user daemon-reload
systemctl --user enable --now piped
sudo loginctl enable-linger "$USER"
```

Use `journalctl --user -u piped -f` for logs and `systemctl --user stop piped`
before replacing the binary. Docker's documented `--restart unless-stopped`
handles container restarts when Docker starts.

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
- SSH requires approved host keys and the documented remote tools. Verify fingerprints
  through a trusted channel. Unknown/changed keys wait before authentication.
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
slots through Plugins > Secrets (or its scoped API); remove file state through the
plugin's SDK actions. To remove an uninstalled package's retained files, stop Piped
and remove only its `<data-directory>/<plugin-id>` directory after checking backups.
Approved replacements with the same plugin ID inherit retained state. Treat backend
secret access as a grant of trust; plugin files are not encrypted secret storage.
