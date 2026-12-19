# Development

## Install dependencies

From the repository root on Linux:

```bash
sh scripts/setup.sh
```

Setup supports Debian/Ubuntu, Fedora/RHEL, Alpine, Arch, and openSUSE families. Run as your normal
user; native package installation uses `sudo` or `doas`. Arch setup performs a full system upgrade
with `pacman -Syu`. Enabled repositories must provide the packages; setup does not enable
repositories automatically.

Setup installs Make, Bash, Git, OpenSSH, curl, CA certificates, timezone data, archive/checksum
tools, ripgrep, ShellCheck, and a C compiler for race tests. It keeps compatible Go (1.27.5+) and
Node.js (22.18+ within v22, or 24.12+) with npm; otherwise it installs checksum-verified Go 1.27.5
and Node.js 24.22.2 in `.tools`. It also downloads Go modules and installs locked frontend
dependencies. Automatic downloads support Linux x86_64 (glibc/musl) and ARM64 (glibc); ARM64 Alpine
needs compatible native Node/npm packages.

Useful setup options:

- `make setup`: rerun setup after Make is installed.
- `sh scripts/setup.sh --skip-system-packages`: provision toolchains and dependencies when native
  prerequisites are already installed, without requesting privileges.
- `sh scripts/setup.sh --system-only`: install only native prerequisites; an administrator can run
  this before you rerun normal setup.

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

In `.env`, set `PIPED_DATA_DIRECTORY` to the absolute path of the checkout's `data` directory. Leave
`PIPED_DATABASE_PATH` empty to use `piped.db` in that directory. Create the first account:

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

Open [http://127.0.0.1:5173](http://127.0.0.1:5173), using `127.0.0.1` rather than `localhost`. Vite
proxies `/api/` requests and terminal traffic to the backend on port 8080; page URLs such as
`/api-keys` are served by Vite. `make dev` explicitly selects the checkout's `.env`, which uses a
custom `PIPED_DATA_DIRECTORY` for existing local data and accounts. The installed defaults remain
`/var/lib/piped/.env` and `/var/lib/piped/piped.db`. Set `PIPED_ENV_FILE` to choose another
configuration file; an explicit `PIPED_DATABASE_PATH` takes precedence over the data directory.
Tests always use temporary fixtures with explicit paths.

For a standalone development server, run `make build-dev`, then
`PIPED_ENV_FILE="$PWD/.env" ./bin/piped-dev --development`. See `./bin/piped-dev --help` for
temporary listener, public URL, database, and env-file overrides, and `init-admin --help` for
fixture accounts. Production and development builds use `CGO_ENABLED=0`; only race tests enable CGO.

For local plugin packaging, the WASI SDK and isolated UI contract, see
[Plugin API 1](docs/PLUGINS.md). No plugins are bundled or enabled by default.

To install a source build, run `make install` with permission to create `/usr/local/lib/piped`
and the command symlink at `/usr/local/bin/piped`. `PIPED_BIN_PATH` changes the executable
destination; `PIPED_LINK_PATH` changes the command symlink. Build artifacts stay in the
repository's `bin` directory.

## Project website

The website in `web/site/` is separate from the app. It uses static HTML, Tailwind, and optional
JavaScript for copy buttons and the table of contents, with the existing locked frontend
dependencies. Run `npm --prefix web run site:dev` to preview it at
[http://127.0.0.1:5174/piped/](http://127.0.0.1:5174/piped/). No backend, database, or app
credentials are needed.

The loopback preview allows Vite's live-update styles and socket; deployable HTML keeps the strict
static content policy. Preview file access is limited to `web/site/`. Capture app screenshots with
isolated sample records so deployment data never enters website assets.

`make site` builds only `web/dist-site/`; `make site-preview` serves that production output at
[http://127.0.0.1:4174/piped/](http://127.0.0.1:4174/piped/).
`npm --prefix web test -- tests/site tests/src/site` checks documentation links, metadata, security
boundaries, clipboard behavior, and the Pages build. These tests also run in the normal suite;
website JavaScript is included in coverage inventory.

Every push to `main` builds and deploys the matching website to GitHub Pages. Keep the website and
documentation aligned with other published project updates, and update installation links when
publishing a new release. Release and website deployments may run in parallel. For a manual
build-only check, run **Website** with its publishing input unchecked; enable that input to deploy
manually. Use **GitHub Actions** in the repository's Pages publishing settings and allow `main` in
the `github-pages` environment's deployment branch policy. The workflow uploads only
`web/dist-site/` and grants Pages/OIDC write permissions only to its gated deployment job. No GitHub
settings are changed by local commands.

The canonical URL and `/piped/` base are fixed to this repository's project-site URL. Update the
Vite base, HTML metadata/navigation, sitemap, and tests together before changing domains or
repository paths. Submit the deployed sitemap through Search Console if desired; a project-site
`robots.txt` is below the origin root and cannot control origin-wide crawler rules.

## Commands

Run Make commands from the repository root.

| Command                         | Purpose                                                                               |
| ------------------------------- | ------------------------------------------------------------------------------------- |
| `make setup`                    | Install tools and project dependencies.                                               |
| `make dev`                      | Start the development Go backend for Vite.                                            |
| `make web-dev`                  | Start Vite with frontend hot reload.                                                  |
| `make site`                     | Build the separate static landing page and documentation.                             |
| `make site-preview`             | Build and preview the static website locally.                                         |
| `make install`                  | Install under `/usr/local/lib/piped` with a `piped` command symlink (`PIPED_BIN_PATH`/`PIPED_LINK_PATH` override). |
| `make build`                    | Build `bin/piped` with the production frontend embedded.                              |
| `make build-dev`                | Build `bin/piped-dev` with development integrations.                                  |
| `make frontend`                 | Build production frontend assets.                                                     |
| `make frontend-dev`             | Build development frontend assets.                                                    |
| `make check`                    | Run lint, tests, frontend/tooling checks, gosec, and vulnerability scans.             |
| `make lint`                     | Run ShellCheck, gofmt checks, go vet, ESLint, and Prettier checks.                    |
| `make format`                   | Apply Go and frontend formatting.                                                     |
| `make test`                     | Run Go tests and race tests in both profiles, plus frontend tests.                    |
| `make coverage`                 | Report backend statement and all frontend JS/TS/Vue source coverage.                  |
| `make coverage-all`             | Include coverage from disposable PostgreSQL, MariaDB and MySQL fixtures.              |
| `make check-vuln`               | Scan Go source and tests in both profiles with pinned govulncheck.                    |
| `make check-gosec`              | Run pinned gosec rules for production, development, and the WASI SDK.                 |
| `make docker-binary`            | Export a standalone Linux binary to `bin/piped` using Docker.                         |
| `make docker-image`             | Build and load the production scratch image as `piped:local`.                         |
| `make lint-docker`              | Run Dockerfile build checks.                                                          |
| `make check-setup`              | Test setup and production builds in six Linux distribution containers.                |
| `make check-install`            | Test verified binary installation in seven Linux distribution containers.             |
| `make check-databases`          | Test both backend profiles against the Docker database matrix.                        |
| `make check-plugin-browser`     | Test portable plugin rendering and isolation in disposable Docker browsers.           |
| `make check-update-integration` | Build a local image and test native, Docker and Compose updates and rollback.         |
| `make check-test-contracts`     | Prove selected contract tests reject deliberate faults in temporary overlays.         |
| `make clean`                    | Remove `bin`, `web/dist`, and `web/dist-site`.                                        |
| `make clean-cache`              | Remove `.cache`; run only when builds and checks are stopped.                         |

Local verification and native builds run independent jobs in parallel by default. The pool
uses available CPUs, RAM and container memory limits, reserving memory for the rest of the
machine. Each worker keeps the existing Go/Node limits and test deadlines. Small machines
fall back to one job. Use `LOCAL_JOBS=1` to serialize the pool, or `LOCAL_PARALLEL=0` for
the original Make recipes; CI already schedules its workers separately. Commands with custom
package lists, test wrappers, cache paths or coverage matrix/report paths also use the
original recipes, preserving those overrides.

You can combine commands in one pool:

```sh
make check coverage-all build build-dev
```

Workers use temporary public-source snapshots, including uncommitted changes, with separate
frontend outputs and test files. Backend test workers use production frontend assets, matching
CI. They share installed dependencies and ordinary build caches;
private configuration, live data and the checkout's Git configuration are not copied. Git
ignore rules are respected in checkouts; source archives use the public-file allowlist. Editing
source while checks run prevents their outputs from being copied back. Successful builds still
require binary vulnerability scans and production/development isolation checks. The latest job
logs, retained reports and result are in `test-results/local/last/`; temporary workspaces are
removed afterwards. Scanner, contract, race and native coverage summaries keep their usual
paths under `test-results/` as well.
An unexpected coordinator exit retains its workspace; inspect the recorded owner and any
remaining workers before removing that directory. Coverage keeps the same strict combined
gate and all supported database families. Fresh coverage
measurements bypass Go's test-result cache so auxiliary profiles are recreated on every run;
compiler and dependency caches remain enabled.

Go tests mirror source paths in `tests/_go/`; frontend tests mirror `web/src/` in `web/tests/src/`.
Shared helpers and fixtures live in the test trees. The underscore keeps Go's ordinary package
discovery from treating private test sources as separate packages. The Go wrapper uses a temporary
standard build overlay for unit tests; packages containing only tests run directly from their test
directories. Use `go run ./scripts/test-go test -run TestName ./internal/store` for a focused unit
test, or `go run ./scripts/test-go test ./tests/_go/internal/httpserver/integration` for HTTP
regressions. Run these commands from the repository root. Ordinary `go test ./...` does not load the
separated unit tests; use `make test` for the full suite.

For mutation checks that build guest code, use
`go run ./scripts/test-go --overlay=PATH test ...`. This merges the supplied overlay with the
private tests and passes it to nested Go builds, including WASI guests.

Source vulnerability scans use a temporary copy of allowlisted source/build inputs with the tests
placed beside their packages, because the scanner opens source files outside Go's overlay. The copy
excludes deployment data and caches and is removed after the scan.

Use meaningful assertions and keep frontend executable line coverage at 100%. `make coverage` writes
backend profiles and function summaries for both Go build profiles to `test-results/coverage/`.
Vitest/V8 writes frontend HTML, JSON, and LCOV reports to `test-results/coverage/web/`.

The frontend report includes every application JavaScript, TypeScript, and Vue source, including
unimported files. Production and development tests share the report; an independent inventory
rejects missing files. DOM fixtures use jsdom, with native browser security checks run separately.
Investigate uncovered behavior and browser regressions rather than weakening checks or excluding
code.

Frontend line coverage must remain at 100%. `make coverage-all` requires 100% combined Go statement
coverage and rejects mismatched source instrumentation. It also runs both Go profiles against
PostgreSQL 18, MariaDB 11.8 and MySQL 8.4 in disposable Docker containers, then unions those
profiles with SQLite coverage in `go-all.out` and `go-all.txt`. Uncovered blocks remain in the
merged denominator. CLI subprocesses share Go's coverage directory so startup, shutdown and real
process exits count.

CI collects coverage in six independent parts: the full production and development suites,
PostgreSQL, MariaDB, MySQL, and frontend coverage. Each database part still runs both build
profiles. CI allows up to 20 suite jobs at once, matching GitHub Free's standard-runner limit;
all 20 current jobs can run on separate runners with the existing memory and test-parallelism
limits. Other account activity and runner availability can still cause queueing.
The final job requires all six parts and all 14 backend profiles,
checks their source commit and database results, and runs the same strict merge and frontend
inventory checks. Missing or failed parts cannot satisfy the verification or release gate.

The first parallel run collected all six parts in 22 minutes 45 seconds, compared with
95 minutes 41 seconds for the earlier serial job. The final merge waits for the other suites.
Runner setup, artifact transfers, queueing and cold compiler caches affect the actual saving.
Successful parts remain available for 14 days when retrying a failed job in the
same run. After they expire, rerun all jobs.
`make coverage-all` still runs the complete check locally. Individual `coverage-production`,
`coverage-development`, `coverage-frontend` and `coverage-databases` targets use the same tests.

The database pass uses `--database-packages`: every database-dependent package and all HTTP
integrations run on each family. Pure runtime, SDK, crypto and parser unit tests run in the full
native suite, avoiding redundant heavy guest transfers. Database checks default to one package at a
time. With enough spare memory, set `DATABASE_TEST_PARALLELISM=2` for `make coverage-all` or
`make check-databases`.

The SDK also runs as an instrumented WASI test binary. Its protocol fixture has a temporary
filesystem solely for coverage output; the production Manager sandbox and its isolation tests remain
unchanged. `sdk-wasi-*.out` includes WASI-only code that native Linux profiles cannot measure and is
included in the combined report.

Derive expected behavior from requirements and API/security contracts. Keep failure fixtures valid
in every respect except the property under test, include successful boundary controls, and check
observable postconditions. Component fixtures preserve assertion failures even when application
error handlers catch them. `make check` also runs curated fault checks with unchanged tests against
baseline and faulty implementations. They use temporary Go overlays and Vite transforms, never edit
live application source, and write evidence to `test-results/test-contracts.json`.

Local checks default to one Go package or frontend worker at a time, two Go scheduler threads, a
`768MiB` Go memory target, and a 1536 MiB Node heap. The Go target and Node heap limit do not cap
total process memory. Run one heavy check at a time and leave headroom for the desktop and database
fixture.

The Makefile supplies these defaults; override `GOFLAGS`, `GOMAXPROCS`, `GOMEMLIMIT`, or
`NODE_OPTIONS` when needed. Race tests have a thirty-minute budget per package for the
process-isolated kernel fault cases.

CI splits each race build profile into three jobs: store, plugins/recovery, and all remaining
packages. Each job discovers the full package inventory with the same race and build tags, then
runs its assigned packages through `scripts/test-go`. Every package stays together, including its
private tests, `TestMain` and subtests; new packages automatically join the remaining group. All six
jobs must pass. Successful jobs retain their inventories in the bounded verification artifacts.
The local `test-race-production` and `test-race-development` targets still run their full profiles.

The release graph test renders the current Bake file using Docker's `--print` mode.
That setup has a 20-second limit; the graph assertions keep the normal five-second
test limit. This accommodates tool startup while preserving the bounded command and
all release checks. Regressions cover delayed startup, unsafe graphs and process timeouts.

The full-quota plugin storage test transfers real 1 GiB files through the SDK, including
replacement and overflow checks. Set `PIPED_TEST_FILE_STREAM_DIRECTORY` to a fast scratch directory
when the default temporary filesystem cannot sustain that transfer within the unchanged five-second
action deadline. CI uses `/dev/shm` so this correctness test does not depend on hosted disk
throughput or repeatedly write gigabytes to SSDs. Allow at least 2 GiB of space for atomic replacement.
Keep the ordinary `TMPDIR` executable for Go tooling; this override affects only the file fixture.

Verification uploads any available reports after a failure. If setup or a suite fails before
creating reports, the empty upload is skipped without adding another error. Only a successful
suite records its checked commit, and publication still requires every suite to succeed.
`test-results/` stays ignored by Git.

Filesystem fault tests leave standard I/O and Go's poller descriptors available. Their
kernel filters exempt these descriptors before user notification; trapping a scheduler
wakeup can deadlock the process, and injecting an error there can crash the runtime.
Application file operations still receive the selected errors. Keep the existing fault
watchdog, race detection, kernel-fault assertions and strict coverage requirements.

Docker commands require Docker Engine with Buildx/BuildKit. Container checks clean up their
disposable resources. Setup reports go to `test-results/setup-containers.json`; the database matrix
writes `.cache/database-checks.json`. Use
`go run ./scripts/check-databases -parallel 1 -cpus 2 -memory 2g postgres:18 mariadb:11.8 mysql:8.4`
for a bounded family check; adjust limits to observed headroom. The Make targets use a 2 GiB
database-container and tmpfs budget so long MySQL suites retain headroom for server memory and
temporary data. Add `-run 'TestName'` for focused regressions; reports record the selection. Keep
build and dependency caches between normal runs. Use `make clean-cache` only occasionally when
caches need repair or have grown excessively, or when requested. Cleanup commands preserve `.tools`,
`.env`, and application data.

`make check-plugin-browser` requires Linux amd64 and the local Docker engine. It uses a
digest-pinned browser image, temporary SQLite/WASI fixtures and no external container network.
Separate Chromium, Firefox and WebKit cases verify custom-view isolation and continued
predefined-control/WASI access.

All three engines use standard browser features, with no experimental connection policy flags.
Reachable loopback HTTP/WebSocket controls distinguish the plugin's CSP/worker isolation from
container isolation. The fixtures verify classic scripts, precompiled Vue, native input events
and initial form values, as well as blocked navigation, imports, stylesheet/font/image requests,
storage and WebRTC. Forged renderer packets have independent unit and controlled-fault regressions.

No browser automation package is installed. Results go to `test-results/plugin-native-browser.json`;
temporary containers and newly pulled images are removed afterward. Chromium also signs in through
the rendered form, generates and renames an SSH credential, verifies its public identity, deletes
it, reloads the page, and checks that logout revokes the session. These workflows use only a
temporary database.

`make check-vuln`, `make check`, and binary builds require network access to the Go module proxy and
vulnerability database. govulncheck is pinned in `scripts/govulncheck.version`; scans fail on errors
or findings. Builds also verify that development integrations are excluded from production
artifacts.

`make check-gosec` installs the version pinned in `scripts/gosec.version` into a temporary directory
and runs the default rules against production, development, local Go tooling, and the WASI SDK.
Reports are written to `test-results/gosec-production.json`, `test-results/gosec-development.json`,
and `test-results/gosec-wasi.json`. Scanner errors and unsuppressed findings fail the check;
reviewed false positives have a rule-specific explanation at the affected source line. Optional
external AI integrations are disabled. The release container build runs the same runtime-source
scans before exporting its binary.

For frontend-only commands, use `npm --prefix web run <script>`; see
[web/package.json](web/package.json) for lint fixes, preview, and individual checks.

## Releases

Push a version tag such as `v1.1.1` to run `.github/workflows/release.yml`. After verification,
it publishes `piped-amd64`, `piped-arm64`, `piped-plugins.tar.gz`, checksums, signed provenance,
and the dependency inventory to a GitHub release, plus the multi-platform image
`ghcr.io/dj0rdj3/piped:v1.1.1`. Stable releases also update `ghcr.io/dj0rdj3/piped:latest`.
Beta releases are marked as prereleases and update `ghcr.io/dj0rdj3/piped:beta`; prereleases
leave `:latest` unchanged. The workflow uses the built-in `GITHUB_TOKEN`; no additional secrets
are needed. GitHub Actions must be allowed to write repository contents and packages and issue
workflow-bound attestations. Set the GHCR package visibility to public if anonymous pulls are wanted.

If signed assets are published but image promotion did not finish, run the
`Promote release image` workflow with the published tag. It authenticates the
published manifest against the tag's source commit and official hosted workflow
before promoting its existing image digest. It does not rebuild release assets.

## Docker build and startup

Docker builds need no local Go or Node installation. Run `make docker-image`, or
`make docker-binary` for just the executable. Without Make, use:

```bash
docker buildx build --no-cache-filter checked --platform linux/amd64 --load --tag piped:local .
docker buildx build --no-cache-filter checked --platform linux/amd64 --target binary --output type=local,dest=bin .
```

Make defaults to `DOCKER_PLATFORM=linux/amd64` and `DOCKER_IMAGE=piped:local`; use
`DOCKER_PLATFORM=linux/arm64` for ARM64. The scratch image includes CA certificates and timezone
data and defaults to UID/GID `10001:10001`.

For a new deployment, copy [compose.yaml](compose.yaml) into a separate deployment directory and
select the image you just built. Keep existing deployment files when upgrading. Run from the
repository root:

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
`PIPED_PUBLIC_URL=https://piped.example.internal`, and `PIPED_TRUSTED_PROXIES=`. Place an HTTPS
reverse proxy in front of `http://127.0.0.1:8080`, preserve the public Host header, and enable
WebSocket upgrades. To use forwarded client IPs, set trusted proxies to the actual proxy peer IP or
narrow CIDR seen inside the container. Supported process variables override `/var/lib/piped/.env`;
unset variables fall back to that file and then defaults. `PIPED_ENV_FILE` selects another mounted
file. Explicit CLI options have highest precedence. Test tooling removes deployment variables before
starting test processes; tests set their own fixture values.

```bash
docker compose run --rm --no-deps piped register
docker compose up -d piped
```

The mount preserves `/var/lib/piped/.env` and `/var/lib/piped/piped.db`; keep `.env` private and
back up both. Skip key generation or registration for an existing deployment. `/etc/localtime` uses
the host timezone for cron; without it the image uses UTC. Source builds do not self-update, so
start only the `piped` service; the release updater companion is not needed for this local image.
Use `docker compose logs -f piped` for output and `docker compose stop piped` to stop. Run Compose
from the deployment directory. In a new shell, export the UID/GID, Docker socket group and
`PIPED_IMAGE=piped:local` again; these select Compose settings, not Piped settings.

## Internal development integrations

With explicit development enablement and loopback URLs, `piped-dev` exposes the internal scoped
bearer-key API at `/api/development/v1`, MCP at `/mcp`, and session-based WebMCP in supported
browsers. Discover tools before using them. These internal integrations are excluded from
production; use the existing local development database, never production data.

Issue only needed scopes with `piped-dev api-key --username NAME --ttl 1h --json`. Capture its token
privately in the calling process, send it only as a bearer header, and revoke the returned ID in a
cleanup/finally block with `piped-dev api-key --revoke ID --json`. Create and remove temporary test
records through the development interfaces, rather than editing SQLite directly. See
[AGENTS.md](AGENTS.md) for access rules and [REQUIREMENTS.md](REQUIREMENTS.md) for scope and
dependency approvals.

The production API remains at `/api/v1` in both builds. It accepts only personal keys created on the
API Keys page. Internal CLI keys work only with `/api/development/v1` and `/mcp` when development
integrations are enabled; neither key type can access the other API. Development fixture cleanup
(`DELETE /api/development/v1/runs/{run}`) is unavailable in production. See [API.md](API.md) for the
production API contract.

## Official plugin release bundle

Run `make plugins` to build `bin/plugins/piped-plugins.tar.gz` with the existing Docker toolchain.
It contains a `piped-plugins` directory with every official `.piped-plugin` package, `SHA256SUMS`,
and `APPROVALS`. The release workflow publishes this one bundle alongside the application binaries
and includes its checksum in the release's outer `SHA256SUMS`. Plugin source and per-plugin build
instructions are in [`bundled-plugins`](bundled-plugins/README.md). Public setup instructions use
the [official plugin guides](https://dj0rdj3.github.io/piped/docs/official-plugins/).

To verify CLI recovery and environment-only startup in a non-root container with a read-only root
filesystem, build the production binary and run the isolated fixture:

```sh
make build
PIPED_RECOVERY_CONTAINER_TESTS=1 PIPED_RECOVERY_TEST_BINARY="$PWD/bin/piped" go run ./scripts/test-go test -run '^TestContainerBareRestoreAndEnvironmentOnlyStartup$' ./cmd/piped
```

The fixture uses temporary data and a scratch image, publishes no ports, disables network access,
and removes its containers and image afterward.

### Native updater lifecycle test

The normal Go suite runs a real native update sequence: two successful UI API updates and a failed
second startup that restores the previous supervisor. It checks both process images, private
journals, session continuity and official plugin activation. Only the copied fixture binaries use
local release URLs and a one-second release-check cache; authentication and verification remain
enabled.

The browser API client maps each HTTP method and path to its request and response values. Compiler
tests under `web/tests/types` reject invalid requests and token access on readable resources. Go
tests compare the route catalog and public DTO field names with these declarations. The
compiler-host mutation test also proves that accepting bodies on GET requests is detected. Runtime
input validation remains in the server handlers and application services.

### Docker updater lifecycle test

With the local Docker engine and the existing `piped:local` test base image available, run the
isolated three-version fixture:

```bash
CGO_ENABLED=0 PIPED_UPDATE_COMPANION_TESTS=1 go run ./scripts/test-go test -v -count=1 -timeout=15m \
  -run '^TestCompanionUpdatesEntireDeploymentFromTheRealUIEndpoint$' ./internal/update
```

It updates both containers twice through the authenticated UI API, checks the managed image pins,
configuration, plugin versions and worker cleanup, and refuses any Compose invocation after startup.
A separate scenario verifies rollback. Only the copied fixture binaries shorten the release-check
cache from one hour to one second; production settings, official URLs and certificate checks are
unchanged.

Add `PIPED_UPDATE_COMPANION_BROWSER=1` to drive the same sequence with browser buttons. That mode
prints a disposable loopback URL, uses the synthetic `update-fixture` account from the test helper,
and waits for each browser update. After observing the first completion, create the printed
next-release fixture marker, then reload the page to discover the third version. After observing the
final success dialog, create the printed cleanup marker to let the fixture exit.

The browser fixture binds the application only to loopback using Linux host networking. All fixture
resources are removed when the test exits; keep the pre-existing base image and dependency caches.

### Verification and release gating

The `Verification` workflow runs on pull requests and `main`. It compares the complete Git diff
with a successful verified first parent and records that source/run relationship. Backend,
database, dependency, deployment/build and unknown changes run the full matrix: `make check`,
`make coverage-all`, browser isolation, update/recovery integration, capacity, artifact and
installation checks. A missing or untrusted baseline also requires the full matrix.

Frontend-only changes run frontend lint, type checks, coverage, browser and artifact checks.
Release-metadata and verification-tooling changes run fresh frontend/tooling checks. Documentation
changes run the site checks. These scopes preserve the existing results for unchanged inputs;
they do not report that skipped backend suites were freshly run. Reports are retained for 14 days.

Release waits for the successful official main verification of its exact tag commit and reuses it.
If no main run exists for that SHA, it runs the reusable verification itself. Failed main checks
block publication. Workflow, event, source and immutable repository identities must match;
a result from another commit or a fork cannot satisfy the gate. All required selected jobs and
the scope preparation must succeed before verification returns the checked commit.

Versions still come from tags. Release builds both CGO-free architectures, the runtime image
and official plugins together through `release.bake.hcl`. Shared build stages run once, including
production isolation and security checks. The exported binaries are the ones copied into the
container. Preparation pushes an immutable image without assigning release or channel tags.

The build uploads a prepared artifact for 14 days. Publication downloads its exact artifact ID,
checks the transport digest and authenticates a signed receipt covering every file, tag, commit,
repository and original workflow run/attempt. It reuses scans only while the pinned scanner and
the observed Go vulnerability database revision still match. Changed data triggers scans of the
existing binaries; unavailable or changing data blocks publication. Release then signs the existing
canonical manifest and publishes the assets. A separate job promotes the verified image digest.

Use GitHub's **Re-run failed jobs** to retry publication or image promotion without repeating a
successful build. Rerunning the build itself intentionally rebuilds and rescans. If its retained
artifact expired, rerun the build rather than substituting another run's artifacts. A published
release is never overwritten by a retry.

Verification uses standard Ubuntu runners, which are free for this public repository, with a
20-job cap matching GitHub Free. The account-wide limit also covers other workflows and
repositories. Local `make check` still runs the complete recipe. Branch protection is configured
separately. See GitHub's [concurrency limits](https://docs.github.com/en/actions/reference/limits)
and [runner billing](https://docs.github.com/en/billing/concepts/product-billing/github-actions).
