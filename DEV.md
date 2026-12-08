# Development

## Install dependencies

From the repository root on Linux:

```bash
sh scripts/setup.sh
```

Setup supports Debian/Ubuntu, Fedora/RHEL, Alpine, Arch, and openSUSE families.
Run as your normal user; native package installation uses `sudo` or `doas`.
Arch setup performs a full system upgrade with `pacman -Syu`. Enabled repositories
must provide the packages; setup does not enable repositories automatically.

Setup installs Make, Bash, Git, OpenSSH, curl, CA certificates, timezone data,
archive/checksum tools, ripgrep, ShellCheck, and a C compiler for race tests.
It keeps compatible Go (1.27.4+) and Node.js (22.18+ within v22, or 24.12+) with npm;
otherwise it installs checksum-verified Go 1.27.4 and Node.js 24.22.2 in `.tools`.
It also downloads Go modules and installs locked frontend dependencies.
Automatic downloads support Linux x86_64 (glibc/musl) and ARM64 (glibc);
ARM64 Alpine needs compatible native Node/npm packages.

Useful setup options:

- `make setup`: rerun setup after Make is installed.
- `sh scripts/setup.sh --skip-system-packages`: provision toolchains and dependencies
  when native prerequisites are already installed, without requesting privileges.
- `sh scripts/setup.sh --system-only`: install only native prerequisites; an administrator
  can run this before you rerun normal setup.

Make finds managed toolchains automatically. For direct Go/Node/npm commands:

```bash
export PATH="$PWD/.tools/go/bin:$PWD/.tools/node/bin:$PATH"
```

## Run locally

For a new checkout, build and create a local configuration:

```bash
make build
PIPED_ENV_FILE="$PWD/.env" ./bin/piped keygen
```

In `.env`, set `PIPED_DATA_DIRECTORY` to the absolute path of the checkout's `data`
directory. Leave `PIPED_DATABASE_PATH` empty to use `piped.db` in that directory.
Create the first account:

```bash
PIPED_ENV_FILE="$PWD/.env" ./bin/piped register
```

Skip `keygen` if the checkout `.env` already exists, and `register` if an account already exists.
Stop any server using port 8080, then run these in separate terminals:

```bash
make dev
```

```bash
make web-dev
```

Open [http://127.0.0.1:5173](http://127.0.0.1:5173), using `127.0.0.1` rather than
`localhost`. Vite proxies `/api/` requests and terminal traffic to the backend on port 8080;
page URLs such as `/api-keys` are served by Vite.
`make dev` explicitly selects the checkout's `.env`, which uses a custom
`PIPED_DATA_DIRECTORY` for existing local data and accounts. The installed defaults
remain `/var/lib/piped/.env` and `/var/lib/piped/piped.db`. Set `PIPED_ENV_FILE` to
choose another configuration file; an explicit `PIPED_DATABASE_PATH` takes precedence
over the data directory. Tests always use temporary fixtures with explicit paths.

For a standalone development server, run `make build-dev`, then
`PIPED_ENV_FILE="$PWD/.env" ./bin/piped-dev --development`. See `./bin/piped-dev --help` for temporary listener,
public URL, database, and env-file overrides, and `init-admin --help` for fixture accounts.
Production and development builds use `CGO_ENABLED=0`; only race tests enable CGO.

For local plugin packaging, the WASI SDK and isolated UI contract, see
[Plugin API 1](docs/PLUGINS.md). No plugins are bundled or enabled by default.

To install a source build, run `make install` with permission to write to
`/usr/local/bin` (or run `make build` followed by `sudo install -m 755 bin/piped
/usr/local/bin/piped`). `PIPED_BIN_PATH` changes the installation destination.
Build artifacts stay in the repository's `bin` directory.

## Project website

The separate landing page and docs use static HTML, Tailwind, and optional
JavaScript for clipboard controls and the table of contents in `web/site/`,
sharing the locked frontend dependencies. Run
`npm --prefix web run site:dev` for live updates at
[http://127.0.0.1:5174/piped/](http://127.0.0.1:5174/piped/). It needs no backend,
database, or application credentials. The loopback development server permits Vite's
live-update styles/socket; deployable HTML retains the strict static content policy.
Preview file access is limited to `web/site/`. Screenshot assets show the actual app
with isolated temporary sample records; refresh them without exposing deployment data.

`make site` builds only `web/dist-site/`; `make site-preview` serves that production
output at [http://127.0.0.1:4174/piped/](http://127.0.0.1:4174/piped/).
`npm --prefix web test -- tests/site tests/src/site` checks documentation links,
metadata, security boundaries, clipboard behavior, and the Pages build. These tests
also run in the normal suite; website JavaScript is included in coverage inventory.

Every push to `main` builds and deploys the matching website to GitHub Pages.
Keep the website and documentation aligned with other published project updates,
and update installation links when publishing a new release. Release and website
deployments may run in parallel. For a manual build-only check, run **Website**
with its publishing input unchecked; enable that input to deploy manually.
Use **GitHub Actions** in the repository's Pages publishing settings and allow
`main` in the `github-pages` environment's deployment branch policy.
The workflow uploads only `web/dist-site/` and grants Pages/OIDC write permissions
only to its gated deployment job. No GitHub settings are changed by local commands.

The canonical URL and `/piped/` base are fixed to this repository's project-site URL.
Update the Vite base, HTML metadata/navigation, sitemap, and tests together before
changing domains or repository paths. Submit the deployed sitemap through Search
Console if desired; a project-site `robots.txt` is below the origin root and cannot
control origin-wide crawler rules.

## Commands

Run Make commands from the repository root.

| Command                     | Purpose                                                                               |
| --------------------------- | ------------------------------------------------------------------------------------- |
| `make setup`                | Install tools and project dependencies.                                               |
| `make dev`                  | Start the development Go backend for Vite.                                            |
| `make web-dev`              | Start Vite with frontend hot reload.                                                  |
| `make site`                 | Build the separate static landing page and documentation.                             |
| `make site-preview`         | Build and preview the static website locally.                                         |
| `make install`              | Install the production binary at `/usr/local/bin/piped` (`PIPED_BIN_PATH` overrides). |
| `make build`                | Build `bin/piped` with the production frontend embedded.                              |
| `make build-dev`            | Build `bin/piped-dev` with development integrations.                                  |
| `make frontend`             | Build production frontend assets.                                                     |
| `make frontend-dev`         | Build development frontend assets.                                                    |
| `make check`                | Run lint, tests, frontend/tooling checks, gosec, and vulnerability scans.             |
| `make lint`                 | Run ShellCheck, gofmt checks, go vet, ESLint, and Prettier checks.                    |
| `make format`               | Apply Go and frontend formatting.                                                     |
| `make test`                 | Run Go tests and race tests in both profiles, plus frontend tests.                    |
| `make coverage`             | Report backend statement and all frontend JS/TS/Vue source coverage.                     |
| `make coverage-all`         | Include coverage from disposable PostgreSQL, MariaDB and MySQL fixtures.              |
| `make check-vuln`           | Scan Go source and tests in both profiles with pinned govulncheck.                    |
| `make check-gosec`          | Run pinned gosec rules for production, development, and the WASI SDK.                |
| `make docker-binary`        | Export a standalone Linux binary to `bin/piped` using Docker.                         |
| `make docker-image`         | Build and load the production scratch image as `piped:local`.                         |
| `make lint-docker`          | Run Dockerfile build checks.                                                          |
| `make check-setup`          | Test setup and production builds in six Linux distribution containers.                |
| `make check-databases`      | Test both backend profiles against the Docker database matrix.                        |
| `make check-plugin-browser` | Test native plugin network isolation in a disposable Docker browser.                  |
| `make check-test-contracts` | Prove selected contract tests reject deliberate faults in temporary overlays.         |
| `make clean`                | Remove `bin`, `web/dist`, and `web/dist-site`.                                        |
| `make clean-cache`          | Remove `.cache`; run only when builds and checks are stopped.                         |

Go tests mirror source paths in `tests/_go/`; frontend tests mirror `web/src/` in
`web/tests/src/`. Shared helpers and fixtures live in the test trees. The underscore
keeps Go's ordinary package discovery from treating private test sources as separate
packages. The Go wrapper uses a temporary standard build overlay for unit tests;
packages containing only tests run directly from their test directories.
Use `go run ./scripts/test-go test -run TestName ./internal/store` for a focused
unit test, or `go run ./scripts/test-go test ./tests/_go/internal/httpserver/integration`
for HTTP regressions. Run these commands from the repository root. Ordinary
`go test ./...` does not load the separated unit tests; use `make test` for the full suite.

Source vulnerability scans use a temporary copy of allowlisted source/build inputs
with the tests placed beside their packages, because the scanner opens source files
outside Go's overlay. The copy excludes deployment data and caches and is removed
after the scan.

Aim for 100% executable line coverage with meaningful assertions. `make coverage`
writes profiles and function summaries for both Go profiles under
`test-results/coverage/`. Vitest/V8 reports all frontend JavaScript, TypeScript and Vue source,
including unimported files, under `test-results/coverage/web/` (HTML, JSON and LCOV).
Production and development tests share one report; an independent inventory check
rejects missing application files. DOM fixtures use jsdom, while native browser
security checks remain separate. Review uncovered behavior and browser regressions;
do not weaken security checks or exclude application code to raise coverage.

Frontend line coverage must remain at 100%. `make coverage-all` requires 100%
combined Go statement coverage and rejects mismatched source instrumentation.
It also runs both Go
profiles against PostgreSQL 18, MariaDB 11.8 and MySQL 8.4 in disposable Docker
containers, then unions those profiles with SQLite coverage in `go-all.out` and
`go-all.txt`. Uncovered blocks remain in the merged denominator. CLI subprocesses
share Go's coverage directory so startup, shutdown and real process exits count.
The database pass uses `--database-packages`: every database-dependent package and
all HTTP integrations run on each family. Pure runtime, SDK, crypto and parser
unit tests run in the full native suite, avoiding redundant heavy guest transfers.
The SDK also runs as an instrumented WASI test binary. Its protocol fixture has a
temporary filesystem solely for coverage output; the production Manager sandbox
and its isolation tests remain unchanged. `sdk-wasi-*.out` includes WASI-only code
that native Linux profiles cannot measure and is included in the combined report.

Derive expected behavior from requirements and API/security contracts. Keep failure
fixtures valid in every respect except the property under test, include successful
boundary controls, and check observable postconditions. Component fixtures preserve
assertion failures even when application error handlers catch them. `make check`
also runs curated fault checks with unchanged tests against baseline and faulty
implementations. They use temporary Go overlays and Vite transforms, never edit
live application source, and write evidence to `test-results/test-contracts.json`.

Local verification defaults to one Go package/frontend worker, two Go scheduler
threads, a `768MiB` Go runtime memory target and a 1536 MiB Node heap. Go's memory
target and Node's heap limit do not cap total process memory. Run one heavy check
at a time and retain headroom for the desktop and database fixture. The Makefile
exports these defaults; explicit `GOFLAGS`, `GOMAXPROCS`, `GOMEMLIMIT`, and
`NODE_OPTIONS` overrides are available when needed. Race checks allow twenty
minutes per package for the process-isolated kernel fault cases.

Docker commands require Docker Engine with Buildx/BuildKit. Container checks clean up
their disposable resources. Setup reports go to `test-results/setup-containers.json`;
the database matrix writes `.cache/database-checks.json`. Use `go run
./scripts/check-databases -parallel 1 -cpus 2 -memory 1g postgres:18 mariadb:11.8
mysql:8.4` for a bounded family check; adjust limits to observed headroom.
Add `-run 'TestName'` for focused regressions; reports record the selection.
Keep build and dependency caches between normal runs. Use `make clean-cache` only
occasionally when caches need repair or have grown excessively, or when requested.
Cleanup commands preserve `.tools`, `.env`, and application data.

`make check-plugin-browser` requires Linux amd64 and the local Docker engine. It uses
a digest-pinned browser image, temporary SQLite/WASI fixtures and no external
container network. Separate Chromium, Firefox and WebKit cases verify custom-view
isolation and continued predefined-control/WASI access. Native Chromium feature
flags exercise embedded enforcement, response-header-only support and absent support;
Firefox and WebKit use their default native-feature settings. Reachable loopback
HTTP/WebSocket and STUN controls distinguish Chromium policy denial from container
isolation. Firefox/WebKit fixtures drive the real Vue form and button without
changing native properties, request headers or application security policies.
No browser automation package is installed. Results go to
`test-results/plugin-native-browser.json`; temporary containers and newly pulled
images are removed afterward.
Chromium also signs in through the rendered form, generates and renames an SSH
credential, verifies its public identity, deletes it, reloads the page, and checks
that logout revokes the session. These workflows use only a temporary database.

`make check-vuln`, `make check`, and binary builds require network access to the Go
module proxy and vulnerability database. govulncheck is pinned in
`scripts/govulncheck.version`; scans fail on errors or findings. Builds also verify
that development integrations are excluded from production artifacts.

`make check-gosec` installs the version pinned in `scripts/gosec.version` into a
temporary directory and runs the default rules against production, development,
local Go tooling, and the WASI SDK. Reports are written to
`test-results/gosec-production.json`, `test-results/gosec-development.json`, and
`test-results/gosec-wasi.json`. Scanner errors and unsuppressed findings fail the
check; reviewed false positives have a rule-specific explanation at the affected
source line. Optional external AI integrations are disabled. The release container
build runs the same runtime-source scans before exporting its binary.

For frontend-only commands, use `npm --prefix web run <script>`; see
[web/package.json](web/package.json) for lint fixes, preview, and individual checks.

## Releases

Push a version tag such as `v1.0.0-beta7` to run `.github/workflows/release.yml`.
It publishes `piped-amd64`, `piped-arm64`, `piped-plugins.tar.gz`, and
`SHA256SUMS` to a GitHub prerelease, and the multi-platform image
`ghcr.io/dj0rdj3/piped:v1.0.0-beta7`. Each beta release also updates
`ghcr.io/dj0rdj3/piped:beta`. Future stable tags such as `v1.0.0` update the
image's `:latest` tag; prereleases leave it unchanged.
The workflow uses the built-in `GITHUB_TOKEN`; no additional secrets are needed.
GitHub Actions must be allowed to write repository contents and packages. Set the
GHCR package visibility to public if anonymous pulls are wanted.

## Docker build and startup

Docker builds need no local Go or Node installation. Run `make docker-image`, or
`make docker-binary` for just the executable. Without Make, use:

```bash
docker buildx build --no-cache-filter checked --platform linux/amd64 --load --tag piped:local .
docker buildx build --no-cache-filter checked --platform linux/amd64 --target binary --output type=local,dest=bin .
```

Make defaults to `DOCKER_PLATFORM=linux/amd64` and `DOCKER_IMAGE=piped:local`;
use `DOCKER_PLATFORM=linux/arm64` for ARM64. The scratch image includes CA certificates
and timezone data and defaults to UID/GID `10001:10001`.

For a new deployment, copy [compose.yaml](compose.yaml) into a separate deployment
directory and select the image you just built. Keep existing deployment files when
upgrading. Run from the repository root:

```bash
export PIPED_UID="$(id -u)" PIPED_GID="$(id -g)" PIPED_IMAGE=piped:local
export PIPED_DOCKER_GID="$(stat -c %g "${PIPED_DOCKER_SOCKET:-/var/run/docker.sock}")"
mkdir -p ~/piped-compose
cp compose.yaml ~/piped-compose/compose.yaml
cd ~/piped-compose
mkdir -m 700 -p .piped-updater-state
sudo install -d -m 700 -o "$(id -u)" -g "$(id -g)" /var/lib/piped
docker compose run --rm --no-deps piped keygen
```

Edit `/var/lib/piped/.env`: set `PIPED_LISTEN=0.0.0.0:8080`,
`PIPED_PUBLIC_URL=https://piped.example.internal`, and `PIPED_TRUSTED_PROXIES=`.
Place an HTTPS reverse proxy in front of `http://127.0.0.1:8080`, preserve the public
Host header, and enable WebSocket upgrades. To use forwarded client IPs, set trusted
proxies to the actual proxy peer IP or narrow CIDR seen inside the container.
Supported process variables override `/var/lib/piped/.env`; unset variables fall
back to that file and then defaults. `PIPED_ENV_FILE` selects another mounted file.
Explicit CLI options have highest precedence. Test tooling removes deployment
variables before starting test processes; tests set their own fixture values.

```bash
docker compose run --rm --no-deps piped register
docker compose up -d piped
```

The mount preserves `/var/lib/piped/.env` and `/var/lib/piped/piped.db`; keep `.env` private and back up both.
Skip key generation or registration for an existing deployment. `/etc/localtime`
uses the host timezone for cron; without it the image uses UTC.
Source builds do not self-update, so start only the `piped` service; the release
updater companion is not needed for this local image.
Use `docker compose logs -f piped` for output and `docker compose stop piped` to stop.
Run Compose from the deployment directory. In a new shell, export the UID/GID, Docker socket group and
`PIPED_IMAGE=piped:local` again; these select Compose settings, not Piped settings.

## Internal development integrations

With explicit development enablement and loopback URLs, `piped-dev` exposes the
internal scoped bearer-key API at `/api/development/v1`, MCP at `/mcp`, and
session-based WebMCP in supported browsers. Discover tools before using them. These
internal integrations are excluded from production; use the existing local development database, never production data.

Issue only needed scopes with `piped-dev api-key --username NAME --ttl 1h --json`.
Capture its token privately in the calling process, send it only as a bearer header,
and revoke the returned ID in a cleanup/finally block with
`piped-dev api-key --revoke ID --json`. Create and remove temporary test records through
the development interfaces, rather than editing SQLite directly.
See [AGENTS.md](AGENTS.md) for access rules and [REQUIREMENTS.md](REQUIREMENTS.md) for scope
and dependency approvals.

The production API remains at `/api/v1` in both builds. It accepts only personal keys
created on the API Keys page. Internal CLI keys work only with `/api/development/v1`
and `/mcp` when development integrations are enabled; neither key type can access the
other API. Development fixture cleanup (`DELETE /api/development/v1/runs/{run}`) is
unavailable in production. See [API.md](API.md) for the production API contract.

## Official plugin release bundle

Run `make plugins` to build `bin/plugins/piped-plugins.tar.gz` with the existing
Docker toolchain. It contains a `piped-plugins` directory with every official
`.piped-plugin` package, `SHA256SUMS`, and `APPROVALS`. The release workflow publishes
this one bundle alongside the application binaries and includes its checksum in
the release's outer `SHA256SUMS`. Plugin source and per-plugin build instructions
are in [`bundled-plugins`](bundled-plugins/README.md). Public setup instructions use
the [official plugin guides](https://dj0rdj3.github.io/piped/docs/official-plugins/).

To verify CLI recovery and environment-only startup in a non-root container with a
read-only root filesystem, build the production binary and run the isolated fixture:

```sh
make build
PIPED_RECOVERY_CONTAINER_TESTS=1 PIPED_RECOVERY_TEST_BINARY="$PWD/bin/piped" go run ./scripts/test-go test -run '^TestContainerBareRestoreAndEnvironmentOnlyStartup$' ./cmd/piped
```

The fixture uses temporary data and a scratch image, publishes no ports, disables
network access, and removes its containers and image afterward.

### Docker updater lifecycle test

With the local Docker engine and the existing `piped:local` test base image available,
run the isolated three-version fixture:

```bash
CGO_ENABLED=0 PIPED_UPDATE_COMPANION_TESTS=1 go run ./scripts/test-go test -v -count=1 -timeout=15m \
  -run '^TestCompanionUpdatesEntireDeploymentFromTheRealUIEndpoint$' ./internal/update
```

It updates both containers twice through the authenticated UI API, checks the
managed image pins, configuration, plugin versions and worker cleanup, and refuses
any Compose invocation after startup. A separate scenario verifies rollback.
Only the copied fixture binaries shorten the release-check cache from one hour to
one second; production settings, official URLs and certificate checks are unchanged.
Add `PIPED_UPDATE_COMPANION_BROWSER=1` to drive the same sequence with browser buttons.
That mode prints a disposable loopback URL, uses the synthetic `update-fixture`
account from the test helper, and waits for each browser update. After observing
the first completion, create the printed next-release fixture marker, then reload
the page to discover the third version. After observing the final success dialog,
create the printed cleanup marker to let the fixture exit. The browser fixture
binds the application only to loopback using Linux host networking. All fixture resources are removed
when the test exits; keep the pre-existing base image and dependency caches.
