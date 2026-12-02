# Piped - current requirements

Updated: 2026-12-02 (Europe/Belgrade). This is the effective contract. Historical
requests and architectural decisions are in [docs/DECISIONS.md](docs/DECISIONS.md);
procedures are in [docs/OPERATIONS.md](docs/OPERATIONS.md). [API.md](API.md) specifies
transport payloads and [AGENTS.md](AGENTS.md) specifies working rules. Update this
contract when an agreed requirement changes; record the reason in the decision log.

## Scope and priorities

Security takes priority over simplification and convenience. Keep the service clean,
small and understandable, with meaningful regression and failure coverage. Intended
use is a private homelab, 100+ hosts, 1-10 administrators and 5-10 simultaneous jobs.
Every account is an administrator; hosts, credentials and jobs are shared. Preserve
all existing functionality and established UI behavior during architectural work.

Reassess designs against current standards and established best practices before
implementation. Choose the simplest complete solution, verify changeable guidance
against authoritative sources, and explain material tradeoffs. Existing code is
not a reason to retain an inferior design. Never take shortcuts merely to finish
sooner or compromise security, correctness, stability, or required verification.

Go backend; Vue, Tailwind utility classes and Lucide frontend; embedded production
assets. SQLite is the default; PostgreSQL, MariaDB and MySQL remain supported.
Deliver a standalone Linux binary and a non-root scratch Docker image with CA roots
and timezone data. Production and development builds use CGO_ENABLED=0. Only race
tests may enable CGO. Runtime settings come from the private .env file.

Version tags trigger GitHub Actions releases with Linux binaries named
piped-amd64 and piped-arm64 and SHA-256 checksums, plus a matching
multi-platform image in this repository's GHCR package. Stable releases also update
the image's latest tag; prereleases do not. Beta releases (beta, beta1, beta.1,
and subsequent beta versions) also update the image's beta tag.
The first release is v1.0.0-beta1 and must be marked as a prerelease.
Require production integration-exclusion checks and fresh binary vulnerability scans
before publishing. Use the built-in GITHUB_TOKEN with only contents/packages writes.

Compatibility with old internal code or application versions is not required. Preserve
supported compatibility features, including the database families, and existing data.

No new libraries without explicit approval, including test/development libraries.
Approved direct Go dependencies are modernc.org/sqlite, go-sql-driver/mysql, pgx/v5,
x/crypto, x/sys, coder/websocket and the development-only official Go MCP SDK, with
needed existing transitive dependencies. Wazero is explicitly approved on 2026-11-29
for the pure-Go plugin runtime; pin its version in go.mod/go.sum.
Approved frontend/tooling dependencies are
Vue, Tailwind, @lucide/vue, Vite and its Vue/Tailwind plugins, ESLint and Prettier.
Vitest, @vitest/coverage-v8 and jsdom are approved development-only libraries on
2026-12-01 for full frontend source coverage and component tests.
ShellCheck and pinned govulncheck are approved development tools. Gosec is explicitly
approved on 2026-12-02. Run its default rules on production and development Go
sources and the WASI SDK, including local Go tooling. Fail checks on scanner errors
or unsuppressed findings, disable optional external AI integrations, and document
any reviewed false positive at its exact source location. Do not disable rules or
exclude application source to silence findings. Pin the scanner in
`scripts/gosec.version` and include it in `make check` and release container checks.
Exact versions are recorded in `go.mod`, `go.sum`, npm lockfiles,
`scripts/govulncheck.version`, and `scripts/gosec.version`.

Keep frontend executable line coverage at 100%, including all application
JavaScript, Vue components and the plugin document SDK. Require 100% combined
backend statement coverage across both build profiles, native/WASI SDK execution
and all supported database families. Report each metric honestly. Tests derive
expectations from contracts and must reject private error disclosure, partial
failed writes and stale execution updates.

Out of scope: unrelated workflows, file transfer, uploads, jump hosts, automatic key
installation, general-purpose SSH shells, new roles, log downloads and an audit trail.
Configurable SSH concurrency, script timeouts and automatic script retries remain
unapproved. Refactoring does not authorize dropping databases or existing features.

## Authentication and trust boundaries

- Local username/password login; 8-128 Unicode characters; bounded Argon2id work
  (64 MiB, three iterations, one lane). No public signup or default credentials.
- Initial account uses interactive piped register with hidden confirmation. piped
  starts the server; piped keygen exclusively creates a new private configuration.
- Sessions use 256-bit random tokens, store only SHA-256 hashes, and expire after
  eight hours. HttpOnly, SameSite=Strict cookies; HTTPS uses Secure and __Host-.
- Logout revokes its session. Password changes revoke all of the user's sessions
  and API keys. Prevent self-deletion and deletion of the last administrator.
- Browser user management and personal-key management require current-password
  confirmation. Ordinary host/job/credential/notification writes do not.
- Recheck session/key ownership, expiry, scopes and password version inside every
  privileged transaction. Keys cannot create other keys. Never trust a client actor.
- Require same-origin browser mutations and the custom request header. Keep CSP,
  anti-framing, nosniff, no-store and HTTPS protections. Do not send the
  `Strict-Transport-Security` (HSTS) header. HTTP is loopback-only;
  network deployment requires an HTTPS reverse proxy and a private backend listener.
- All routes accept only the configured public-origin or listener Host, including
  its port. Forwarded host headers cannot change this check.
- Resolve forwarded IPs only through configured trusted proxy peers, walking from
  the nearest trusted hop. Invalid/oversized chains fall back to the socket peer.
  Forwarding never changes origin/host/development access checks.
- Bound authentication to ten attempts per fifteen minutes per IP/account, password
  work to two concurrent derivations, limiter memory to 4096 keys, and bearer traffic
  to 120 requests/minute per IP/key. Bound JSON bodies and expensive key imports.
- API requests have a 15-second budget, with shorter bounded storage/control work.
  Storage deadlines are retryable failures; they do not invalidate valid credentials.

## Encryption, credentials and hosts

- Keep .env private (0600), regular and outside version control. The deployment key
  is 32 random bytes, base64 encoded. Verify the vault before using stored secrets.
- Use authenticated encryption bound to record ID and field/name. Keep credentials,
  passphrases, host passwords, sudo passwords and named secret values encrypted.
  Never return application private keys, passwords or named secret values through
  browser, HTTP or MCP transports. Explicitly assigned plugin secrets may be read
  only by an approved WASI backend through its SDK, as described below.
- SSH credentials support Ed25519 generation and RSA/ECDSA/Ed25519 imports, including
  protected keys. Verify public/private consistency, supported sizes and bounded KDF
  costs. Public keys may be copied; private keys cannot be exported after creation.
- Derive generated public-key comments from app username/system hostname. Preserve
  supplied import comments. Paste/file inputs must preserve forms on picker cancel.
- Hosts have names, DNS/IP addresses, SSH ports, usernames, tags, either reusable SSH
  keys or per-host passwords, and optional sudo capability/passwords. Preserve omitted
  secrets; explicitly clear sudo secrets when requested or when sudo is disabled.
- Apply optimistic versions and transactional reference checks. Assigned credentials
  and individually selected hosts cannot be deleted while referenced by definitions.

## Jobs, admission and scheduling

- Each job has one script (at most 64 KiB UTF-8), ordered individual hosts, dynamic
  case-sensitive host tags, exclusions, sequential/parallel mode and failure policy.
- Resolve targets transactionally at admission: explicit order first, tag matches in
  stable name/ID order, deduplicated, with exclusions applied before the 1-1000 limit.
  Saved empty tags remain valid for future members. Preserve all picker bulk-select,
  partial-tag, exclusion, ordering and hidden-selection semantics.
- Admit an immutable snapshot of script, connections, effective sudo policy, secret
  ciphertext and selected enabled notification configurations. Check current versions
  and authority atomically; refuse changed/deleted references.
- Copies check source version/read authority and re-encrypt secret values for the new
  job ID without returning plaintext. Omitted fields preserve supported edit semantics;
  copies default to paused scheduling and inherit reviewed notification selections.
- Named job secrets: at most 16, uppercase safe environment names of 1-64 characters,
  UTF-8 values of 1-4096 bytes, no NUL, at most 64 KiB total. Reserve runtime/startup/
  loader/command-search variables. Omit to preserve, [] to remove, omit value to retain.
- Recurring jobs use five-field cron in the server's timezone. Preserve numeric/name,
  range/list/step, day-field and DST rules and next-three-occurrence previews.
- Start scheduling at the next minute, skip missed slots and overlaps, never catch up
  or queue occurrences. Recheck current minute, version, activation/watermark and
  persisted unfinished runs at admission. Edits do not retroactively run a minute.
- jobs:write plus runs:write is required to enable or edit an enabled schedule.
  Persistent schedules do not depend on the creator's session/key remaining active.
- Require a durable request identity for every manual admission; retries retrieve
  existing history without script replay. Created and existing results are distinct;
  only an explicit uncertain-commit error authorizes reconciliation. Fresh authority and request identity/fingerprint checks remain mandatory.

## Execution, ownership and terminal history

- One server owns a database's executions. Acquire ownership before recovery; reject
  competing controllers and fence execution writes against the current generation
  and live SQL ownership session. Ownership loss stops admission and stale writes.
- Explicitly distinguish remote execution completion from durable result completion.
  Retry persistence independently per host without replaying scripts. Keep unfinished
  admissions/results tracked and prevent scheduled overlap while finalization is pending.
- Lost admission acknowledgements must reconcile the exact admission without starting
  uncertain scripts twice. Restart recovers history and preserves durable host outcomes;
  it never replays scripts. Do not claim exactly-once remote execution over SSH.
- Join workers before releasing ownership or closing storage. Cancel remote work first,
  flush masking/output with a bounded persistence drain, and keep shutdown bounded.
- Unknown/changed SSH host keys require explicit exact-fingerprint approval before
  authentication. Scheduled runs wait too. Accepting trust requires hosts:write plus
  runs:write; denial requires runs:write. Reconnect pins the approved key/endpoint.
- A job elevates only when both job and host enable sudo; root connects directly.
  Separate sudo authentication from script input, support passwordless sudo, preserve
  managed sudo argv behavior, and require no_new_privs/setpriv for non-root scripts.
- Secret injection uses bounded echo-free frames after privilege setup. Never pass
  values through command arguments, files or eval. Mask exact values and PTY CRLF forms
  across packet boundaries before persistence. Transformed/partial/exfiltrated values
  cannot be reliably masked; administrator scripts and remote accounts are trusted.
- Input targets the selected script's terminal, including Ctrl+C/Ctrl+D. Queued
  input follows caller cancellation and rechecks authority before writing; admitted
  input is delivered once with a bounded wait and is never automatically retried. Per-host
  cancellation kills its process group/children and follows stop-other-hosts policy.
  Deliberately detached processes escaping the group are outside the guarantee.
- Runs outlive HTTP requests, modal closure and navigation. Preserve durable output and
  restore selected public job/run/host IDs; never persist drafts, output or credentials
  in browser storage. Genuine failure outranks interruption (exit 130), then cancellation.
- Browser sockets require exact origin and session authorization, never bearer keys.
  Reauthorize operations and idle connections, bound them to four/session and 64 total,
  input to 4096 bytes, frames to 32 KiB and network writes to ten seconds.
- Independent control/status and output channels preserve input responsiveness. Grant
  one bounded output page at a time with monotonic acknowledgements; never retry input.
  Subscribe before replay and announce completion only after final output is delivered.
  Upgraded sockets outlive handshake deadlines; individual operations stay bounded.
- Initial history loads the latest 256 KiB; older history pages preserve byte offsets,
  split UTF-8/control sequences, scroll anchors and live appends. Virtualize terminal
  rows, retain scroll/follow state and bound temporary flood tests with watchdogs.
- Retain all output until configured expiry; purge completed history at startup/hourly.
  Compress finished-host output asynchronously into bounded indexed gzip blocks, atomically
  replacing raw rows while preserving cursors/bytes. Retry incomplete compression;
  reject corrupt blocks and keep healthy tails readable without scanning older archives.
- Reclaim SQLite space incrementally with bounded yielding steps. Startup conversion
  precedes recovery and must preserve records on failure. Server reclamation runs only
  when idle, respects scheduled/manual admission priority, uses bounded cancellation
  and safe vendor operations, and never falls back to blocking full table copies.

## Notifications and interfaces

- Reusable explicit webhook targets support GET/POST/PUT, readable URL/header templates,
  JSON/plain-text bodies, enabled/default flags, optimistic versions and named encrypted
  secrets. Destinations may be internal; verify TLS and disable redirects/ambient proxies.
- Notification names/placeholders are case-insensitive; preserve encrypted name bindings.
  Up to 16 secret values (1-4096 bytes); reject duplicate/reserved/unknown names and unsafe
  expanded URLs/headers. Origins and header names remain literal.
- Support $host/$job/$status/$output/$output:N and $$; validate JSON before/after expansion,
  escape values by context, limit templates to 64 KiB/rendered bodies to 1 MiB and output
  to 256 KiB. GET has an empty plain-text body. Select at most 64 targets per job.
- Deliver asynchronously once per host completion, with four concurrent deliveries and
  ten-second request limits. Delivery failure does not change run outcomes. No durable
  notification queue, retries or restart replay. Log sanitized diagnostics only.
- Preserve browser routes and production /api/v1 with explicit scoped personal keys.
  Keys use 256 random bits, persist hashes, reveal raw tokens once, and are owner-managed.
  Expiries are 1h/1d/7d/30d/90d/no expiration; default 30d, explicit zero means no expiry.
- Development HTTP /api/development/v1, MCP /mcp, WebMCP, key issuance and fixture cleanup
  are internal and absent from production artifacts. They require development builds,
  explicit enablement, loopback and their separate expiring scoped key namespace/purpose.
- All transports share validation/application commands and transactional authorization.
  WebMCP reads use browser sessions and writes open regular forms for user completion.
  Production and development keys cannot access each other's transports.

## Plugin foundation

- Build the plugin system now; individual Proxmox, Docker, CA and other product
  plugins remain future work. Do not implement the earlier brainstormed integrations.
- Support a versioned manifest/SDK, sandboxed WASI backends, predefined Vue-rendered
  controls and custom isolated elements, including both kinds in the same view.
- Install reviewed local ZIP packages, with exact archive SHA-256 approvals in the
  private .env. Plugin execution defaults off. The package directory defaults to
  /var/lib/piped/plugins; a missing directory is empty when no packages are approved. Updates require a new approval;
  installation/enablement changes take effect on restart. Do not add remote uploads
  or a marketplace. Fingerprints pin contents and grants, not author identity.
- Keep custom JavaScript out of Piped's application page. Use opaque-origin frames,
  response-level CSP sandboxing and a private bounded bridge to declared actions.
  Retain application CSP/anti-framing, session/CSRF checks and transport separation.
- Custom HTML/JavaScript must have native browser network isolation before any
  package code is delivered or executed. Require an empty embedded connection
  allowlist and its browser-generated request proof; refuse direct navigation and
  weaker/missing policies. Fail closed on unsupported browsers with a clear notice,
  while keeping predefined controls and WASI actions available. No user-agent
  allowlist, JavaScript API monkey-patching, or unsafe compatibility override.
- WASI commands receive no ambient filesystem, environment, network, SQL, credentials
  or subprocess access. Bound package sizes, memory, tables, decoder counts, execution,
  output, concurrency and host calls. Cancel/join guests on shutdown and quarantine
  repeatedly failing plugins. In-process limits are not a full OS memory quota.
- Host capabilities expose only public host reads and validated host save/delete
  operations through existing services. Require both explicit package grants and fresh
  caller scopes. Never pass application private keys, host/job/notification passwords
  or secrets, or deployment secrets to plugins.
- Plugins may declare up to 16 named plugin-specific secrets and secrets:read. Use
  trusted Piped forms and scoped metadata/write APIs; values remain write-only through
  those transports and encrypted in SQL, bound to plugin ID and name. Preserve omitted
  values, explicitly remove named values, and check optimistic versions transactionally.
  SDK reads require plugins:invoke plus plugins:secrets and the declared package grant.
  Plaintext is supplied only to the backend action's memory. Reviewed backends are
  trusted with assigned values: they must not return, log or persist them; arbitrary
  transformations cannot be reliably blocked or masked.
- Offer SDK file read/write/list/delete operations in a private per-plugin local
  directory, with separate storage:read/storage:write package grants and fresh
  plugins:invoke authority. No ambient WASI filesystem mount. Use traversal-resistant
  root handles, a flat filename namespace, no links/special files, 0700 directories
  and 0600 files. Bound storage to 256 files, 1 GiB/file and 1 GiB/plugin. Serialize
  storage-capable plugin actions, replace files atomically, and recover interrupted
  temporary writes. Large files use bounded binary streaming, with at most two open
  streams and one staged writer/action. Keep JSON controls limited to 32 calls/action;
  separately limit binary file I/O to 65568 calls, 1 MiB/chunk and 2 GiB transferred
  per action, with fresh grants/authority and the existing five-second deadline.
  Close streams and abort uncommitted files on action exit/cancellation. Quotas count
  committed contents; atomic replacements can temporarily need an additional file's
  space, and open readers retain old versions until closed. Storage is opt-in through
  PIPED_PLUGIN_DATA_DIRECTORY (default /var/lib/piped/plugin-data); empty explicitly
  disables storage. Access still requires an approved package declaring the storage
  capability and fresh caller authority. Preserve files and encrypted secrets
  across restarts, approved package updates, disabling and archive removal. Cleanup
  is explicit. These grants add no network, subprocess or application-database access.
- Provide an authenticated Plugins page and scoped list/action APIs. Custom documents
  accept browser sessions only. Keep UI consistent, drafts guarded and late responses
  isolated. The installed catalog is explicitly limited to eight packages.
- Document the package/SDK contract and provide a dependency-free local packaging tool.
  Keep production/development builds CGO-free and ship no example/product plugins.

## UI and resource lists

Preserve routable login/protected pages, safe local return paths, default Jobs landing,
compact neutral styling, personal accents (lime by default), automatic light/dark mode, mobile containment,
keyboard accessibility and guarded backdrop/Escape/unload dismissal. Keep shared table
controls/64px rows, search/filter/count/loading/error/empty states and secret form guards.
Use DD MMM [YYYY], HH:MM timestamps; omit the current client year. Execution dates are
client-local; schedule previews retain server-local calendar time and a timezone label.

All six resource tables have cancellable infinite scroll with viewport-based initial
batches, serialized stable-cursor prefetch, full-collection search and accurate counts.
Retain loaded rows on failures, allow explicit retry and ignore stale account/page results.
Move paginated queries into storage without losing authorized job-host search, tags,
exclusions, Unicode ordering, ID selections or complete unpaged integration/form reads.

Personal Settings is a protected page reached through the sidebar account button's
floating menu, with Settings and Logout. Persist terminal font and integer size
(10-32 px) on the user record; default to system monospace at 12 px. Use only
supported device-installed monospace font choices with a fallback. Preview draft
preferences, guard unsaved changes, and apply saved preferences to terminal output and input.
Personal accent choices are lime (default), emerald, sky, violet, rose, and amber.
Preview the accent in Settings and apply the saved choice to buttons, navigation,
and focus indicators across the authenticated app in automatic light/dark mode.
Persist it on the user record alongside terminal preferences. Settings writes
target only the authenticated owner with fresh transactional authority.

## Project website

Maintain a separate static landing page and documentation site for GitHub Pages at
`https://dj0rdj3.github.io/piped/`. Use HTML, Tailwind and simple JavaScript with the
existing approved frontend tooling. Draw visual inspiration from Laravel Nightwatch
and use Piped's default lime accent (#b5e543). Keep content crawlable without
JavaScript, with descriptive metadata, canonical URLs, structured data, a sitemap,
responsive navigation and accessible interactions. Keep website assets separate from
the embedded app and runtime artifacts. Use local assets and no analytics or runtime
CDN dependencies. Keep the website and documentation aligned with every published
project update. Every push to `main` automatically deploys GitHub Pages; this has
standing user approval. Retain a manual workflow with deployment disabled by default
for build-only checks. Other pushes, releases and GitHub settings changes still need
user approval. Release assets and the matching website may deploy in parallel.
Restrict website preview file access to its own source directory.
Show real application screenshots rather than fabricated interfaces. Capture them
with temporary sample data; keep private deployment records out of website assets.
Use direct product and documentation language. Describe features and setup steps
plainly; avoid slogans, puns, filler, and explanatory screenshot captions. Keep
paths, commands, and environment variable names in prose formatted as inline code
using Markdown backticks or HTML `<code>` elements. Give website inline code a
subtle background and padding, including any `sudo` prefix inside the command. Keep
whitespace outside underlined link labels, including after automatic formatting.
Keep installation and deployment in one guide, with Binary and Docker tabs below
the introduction. Show only the chosen method and its table-of-contents links;
keep HTTPS, first-job, backup and upgrade guidance shared. Support keyboard tab
navigation and direct section links, with both methods readable without JavaScript.
Highlight the current table-of-contents section as users scroll, respecting hidden
installation panels and preserving native links, keyboard focus and browser history.
Include a complete systemd system
service unit, dedicated piped account setup, and enable, log and stop commands. Omit the repeated
Documentation label above article titles. Do not add View source links to docs
sidebars or repeat the site navigation links below documentation articles.

## Installation paths

Use `/usr/local/bin/piped` for the installed binary, `/var/lib/piped/.env` for
configuration, and `/var/lib/piped/piped.db` for default SQLite storage. Runtime
paths must not depend on starting from a particular working directory. Set the
process variable `PIPED_ENV_FILE` to select another configuration file. Set `PIPED_DATA_DIRECTORY` in that private file to change the data root; SQLite
defaults to `piped.db` inside it. An explicit `PIPED_DATABASE_PATH` overrides that
filename. Default plugin paths are `plugins` and `plugin-data` under the data root
when not explicitly configured. Explicit plugin paths override those defaults; empty
values disable package loading or storage. Approval and capability checks remain mandatory. No other process
variables override runtime settings. Source build artifacts remain in `bin`;
`make install` uses `/usr/local/bin/piped`, configurable with `PIPED_BIN_PATH`.
Use a single direct curl download command with architecture detection and the final
binary destination. Point binary and checksum download links to the current latest
published beta tag (`v1.0.0-beta4`), keeping both on the same release. Use the `:beta`
image tag in installation examples. Keep installation
instructions brief and approachable, with automatic checksum verification before
execution. Use `/var/lib/piped` for documented Docker bind mounts as well.
The current development installation retains its checkout `.env` and existing data
directory through an explicit custom `PIPED_DATA_DIRECTORY`. `make dev` selects the
checkout configuration explicitly; standalone development commands select it with
`PIPED_ENV_FILE`. Do not move or duplicate this installation into system directories.
Existing installations must retain their encryption key and all records when moved;
do not automatically relocate or replace databases at application startup.

## Configuration, compatibility and verification

Keep tests in separate mirrored trees: Go tests in `tests/_go/`, frontend tests in
`web/tests/src/`, with helpers and fixtures under the test directories. Preserve
package-private Go coverage through the standard build overlay used by
`scripts/test-go`; do not expand production APIs for testing. Every line should be
simple, useful and readable, with code quality and security taking priority.
Every code change must add or update meaningful automated tests in the same change
to cover every executable line introduced or changed, including implementation and
tooling code. Cover successful behavior, boundaries, failures and security properties
while preserving coverage of existing behavior. Maintain the 100% coverage targets;
never weaken checks, exclude application code, lower thresholds or inflate assertions
to improve a metric.
Derive test expectations independently from requirements, security contracts and
observable outcomes. Do not reproduce production logic or preserve existing bugs
as expected behavior. Review the whole suite under this rule, including mocks and
fixtures, and demonstrate that representative regressions reject faulty behavior.
Go reports statement coverage for production and development profiles. Vitest/V8
reports original JavaScript and Vue source coverage across both frontend profiles,
including unimported files at zero coverage. Verify that every application `.js`
and `.vue` file and the plugin document bridge appears in the report; missing files
must fail the coverage check. Keep DOM fixtures separate from source, preserve
native browser security regressions, and never equate coverage with correctness.

Supported settings and defaults remain in [.env.example](.env.example), generated
configuration and runtime defaults; update all together on change. Preserve the private
configuration and its encryption key when relocating files, all existing records, the 500 retained credentials and reusable caches.
Database migrations are checksummed and immutable once committed. New changes are
additive; reject corrupt/pending/unknown histories. Switching database families does not
migrate data automatically. Historical reset/migration-squash instructions are completed.
The explicitly requested personal-settings exception edits the existing users-table
migrations. Keep checksum enforcement intact and do not reset or rewrite existing
databases automatically. The existing local development database was reconciled
on explicit request after a verified backup and exact schema/history checks;
other old initialized schemas still require separate coordination.

Use gofmt/go vet, ESLint/Prettier and ShellCheck; builds/tests do not replace linting.
Scope verification to the affected code. Frontend-only and documentation-site
changes require relevant frontend tests and coverage, ESLint, Prettier, site
builds, link checks and affected browser interactions, without backend tests or
database matrices. Documentation-only prose changes require formatting, link and
consistency checks. Backend and cross-cutting code changes require `make check`
and `make coverage-all`: both production/development suites, race checks, linting,
security scans and all supported database families. Verify affected browser
interactions/security, HTTP/MCP/WebMCP behavior, and build/artifact isolation as well.
Exercise real protocol faults, concurrency, shutdown, authentication, masking, sudo,
compression, pagination and UI races. Defect regressions must reject the faulty
behavior and pass with the correction. Do not declare completion while required
tests or checks fail or remain unrun; report blockers explicitly.
Use authenticated development interfaces for temporary live records and revoke keys in
finally blocks; destructive checks use isolated fixtures. Monitor RAM/disk and adapt
bounded Docker/build/test concurrency to use available resources with reserve headroom.
Remove task artifacts, containers/volumes and newly pulled images; keep existing caches.
