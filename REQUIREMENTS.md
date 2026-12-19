# Piped - current requirements

Updated: 2026-12-19 (Europe/Belgrade). This is the effective contract. Historical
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
tests may enable CGO. Runtime settings use explicit CLI overrides, then supported process environment
variables, then the private .env file, then defaults.

Version tags trigger GitHub Actions releases with Linux binaries named
piped-amd64 and piped-arm64 and SHA-256 checksums, plus a matching
multi-platform image in this repository's GHCR package. Stable releases also update
the image's latest tag; prereleases do not. Beta releases (beta, beta1, beta.1,
and subsequent beta versions) also update the image's beta tag.
The first stable release is v1.0.0. Publish it as a stable release, with the latest
image tag. Earlier beta releases remain prereleases.
Require production integration-exclusion checks and binary vulnerability checks against
the current vulnerability database before publishing. Use the built-in GITHUB_TOKEN with only contents/packages writes for publication.
The release job additionally needs id-token and attestations writes for workflow-bound
Sigstore provenance; verification jobs remain read-only.

Integrated updates support native Linux amd64/arm64 and Linux Docker installations.
Use the existing Piped executable for supervision and Docker updater mode; do not
introduce another updater binary. Show available releases above the navbar links,
with an update modal that follows download, verification, restart and readiness.
Require an authenticated browser session and same-origin mutation protections;
personal/development keys cannot replace software. Only install newer official
releases, keeping stable installations on stable releases. Beta installations may
advance to newer prereleases or stable releases. Source/development builds do not
self-update. Cache release checks and bound network requests and downloads.
Verify signed release provenance and binary SHA-256 checksums before stopping the server; pin Docker replacement
to the pulled image ID. Preserve configuration, encryption keys, data, mounts,
ports, networks, restart policy and container security settings. Keep the previous
executable/container until readiness succeeds, recover interrupted replacements,
and serialize updates. Recovery must retain its backup and remain repeatable after
a second interruption. Close update admission before joining workers at shutdown.
Bound native version-command metadata to 4096 bytes and validate the version and
schema fingerprint consistently for binaries and images. Download and verify the matching official plugin bundle before
stopping Piped. Update installed official plugins in the same operation, including
rollback, while preserving their enabled state, configurations, secrets, files,
schedules and notification subscriptions. Match official provenance by exact archive
fingerprints from the running release bundle or verified update history, never by
ID alone. Keep release-selected snapshots in the private data directory, retain
the current and previous snapshots, and preserve the installed origin approval
identity for delegated operations without expanding their scopes. Do not install
missing plugins, enable disabled plugins or adopt third-party/modified packages.
Third-party archives still require manual approval for every change.
When a manual archive replacement invalidates an enabled schedule or selected
notification, expose that review state and offer explicit confirmation through
the existing authorized settings save. Renew unchanged options without requiring
an edit-and-revert workaround. Keep archive binding, delegated scopes, current
resource versions and fresh transactional authorization. Verified official
approval lineage remains valid without extra confirmation.
Schema-changing UI updates require a verified, encrypted offline checkpoint before
the new application can migrate the database. Restore the original schema, data
and plugin files before starting the previous version if the upgrade fails. Restarting interrupts running jobs; say so
before the update. Keep Docker access in the integrated updater mode outside the
application container, communicating over a private Unix socket. The application
container must retain its existing non-root isolation without Docker access.
Support UI updates for the supplied Compose deployment. Keep the operator's
`compose.yaml` unchanged and own only a private, generated `compose.override.yaml`
containing immutable official image digests for the application and updater services.
Reuse this managed override for subsequent UI updates, both before and after
Compose reconciliation.
Journal both desired images before stopping the app; recover the prior container
and image pins together after interruption or failed readiness. Refuse custom,
unsafe, changed or unrelated override files. Verify Compose project/service labels
and explicit opt-in; project and recovery paths must not be mounted into the app.
The same UI operation replaces the application and its companion. Launch a temporary
worker from the verified installed companion image, retain both previous containers,
and journal the handoff before transferring control. Require authenticated private
readiness from the new companion before committing. Failed handoffs restore both
containers and their image pins; interruption recovery must remain repeatable.
Require persistent bind-mounted companion recovery state outside all application
mount sources, including standalone companion self updates. Resolve the helper
mount destination to its host source before checking application isolation.
Keep subsequent updates blocked until the completed worker has been removed,
so its recovery receipt cannot be overwritten while cleanup is pending.
Persist UI progress through the companion restart and serialize update admission
until the worker finishes. Normal operation must not require a later Compose command.
Clean up the temporary worker and previous containers after successful completion.
Require fixed published host ports before downtime, so Docker can restore the same
UI address on rollback. The supplied Compose deployment already uses a fixed port.
Do not add a Compose runtime/library dependency or give Docker access to the app.
Declare the application's existing readiness/version healthcheck explicitly in
Compose. Keep the companion able to start when the application is unhealthy so
interrupted updates can recover; do not apply the app's HTTP probe to the companion.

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
TypeScript, vue-tsc, and TypeScript-aware ESLint tooling are explicitly approved on
2026-12-07 for the frontend redesign. Keep their versions pinned and type checking
separate from Vite transpilation.
`@remote-dom/core` and `@remote-dom/polyfill` are explicitly approved runtime
dependencies on 2026-12-12 for portable, isolated plugin views. Pin exact versions;
verify their security, size and stock-browser behavior before shipping.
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
  cannot be deleted while referenced by hosts. Host deletion atomically removes that
  host from job selections and exclusions, refreshes affected definitions and versions,
  and pauses schedules with no effective targets. Retain admitted run snapshots/history.

## Jobs, admission and scheduling

- Each job has one script (at most 64 KiB UTF-8), ordered individual hosts, dynamic
  case-sensitive host tags, exclusions, sequential/parallel mode and failure policy.
- Resolve targets transactionally at admission: explicit order first, tag matches in
  stable name/ID order, deduplicated, with exclusions applied before the 1-1000 limit.
  Saved empty tags remain valid for future members. Existing jobs with no targets
  remain editable; disable Run and schedule activation and show a warning triangle
  in the Hosts field. Reject manual admission and enabled schedules with no effective
  targets. A paused schedule must be explicitly re-enabled when targets return. Preserve all picker bulk-select,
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
  Automatic target removal and schedule pausing caused by host deletion use the
  normal hosts:write authority; this does not grant script editing or schedule activation.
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
- By default, unknown/changed SSH host keys require explicit exact-fingerprint approval
  before authentication. Scheduled runs wait too. Accepting trust requires hosts:write
  plus runs:write; denial requires runs:write. Reconnect pins the approved key/endpoint.
  `PIPED_SSH_HOST_KEY_APPROVAL=false` in the private .env explicitly bypasses SSH
  host-key verification for all runs after restart, including changed keys. Default,
  omitted and empty values require approval; reject values other than true/false.
  Bypass does not save or replace approved keys. It permits server impersonation
  and credential exposure; restoring true requires approval of untrusted keys again.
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
- Retain all output until configured expiry; default to 30 days when retention is omitted
  or empty. Preserve explicit retention values from configuration or the environment.
  Purge completed history at startup and in bounded minute maintenance passes.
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
- Jobs default to notifying for every host outcome. Offer "Notify only on fail" to
  suppress successful-host notifications and include failed, cancelled, interrupted
  and skipped outcomes. Preserve an omitted policy on edit, inherit it on copy, and
  snapshot it at admission so edits cannot change an active run.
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

- Publish all official plugins together as one separate `piped-plugins.tar.gz`
  release asset, with per-package checksums and approval fingerprints. Keep plugins
  outside the application binary and container runtime. Public plugin documentation
  must use download/install instructions; source build instructions belong in developer guides.
  Keep the official-plugin overview general. Configuration requirements and behavior
  specific to a plugin belong on that plugin's own page.
- Support opt-in named configurations for ordinary third-party plugins. Preserve
  existing state as Default, allow up to 32 configurations in total and
  isolate encrypted secrets, private files, schedules, reports, host ownership and
  execution failures. Reuse the exact approved archive, immutable manifest and
  sandbox; retain shared global concurrency limits. Removing an added configuration
  clears its connection and any configuration-local schedule/notification settings, refuses removal while any invocation is active,
  and keeps imported hosts and private files. Integrations with shared sync options
  also allow removing Default, persist that removal across restarts and retain
  shared options. An empty server list keeps New server available. Proxmox
  uses this to sync independent, non-clustered servers with overlapping guest IDs.
  Center the selected plugin settings area, keeping its heading and back button
  aligned with the fields. Let plugin tables use the same wide page layout as
  other resource tables, independently of the centered settings form. Proxmox uses server tabs with keyboard navigation and
  a distinct New server tab and per-tab removal X controls that confirm removal,
  preserving unsaved-change checks. Keep its
  connections, host defaults, filters and last-sync results separate,
  but share automatic-sync enablement, interval and failure-notification target.
  Manual Sync and automatic sync cover every configured server with at most four
  concurrent independent invocations. Skip incomplete connections; failure at one
  endpoint must not prevent the others from syncing. Preview stays per server.
  Save and sync saves the selected server values and shared sync options, then
  syncs all configured servers. Occupied host names remain skipped. Failure notifications use `Proxmox sync` for
  `$job` and the affected configuration's saved HTTPS origin and port for `$host`,
  snapshotted with the connection used by that invocation. Invalid/missing addresses
  use a safe placeholder. Never disclose credentials or unvalidated address text.
- Keep bundled plugin examples under the root `bundled-plugins` directory. They
  use the same public SDK, WASI sandbox, package format and exact archive approval
  as third-party plugins, and are never automatically installed or enabled.
  Implement the Proxmox example: read-only token-authenticated HTTPS inventory,
  VMs/CTs and tags as hosts, manual/automatic sync, SSH username and credential,
  editable domain defaulted from each PVE node's DNS search domain, and tag/pool
  filters. Before preview and sync, check each selected guest name using Piped's
  resolver. Keep names that resolve; otherwise prefer a usable guest-agent IP,
  then static LXC network or VM cloud-init config. Prefer IPv4 over IPv6 within
  each source, reject loopback/link-local/multicast/unspecified addresses, and keep
  unresolvable guests visible in the preview with a prominent address warning when
  no usable IP is available. The address cell shows only "No usable address" and
  its warning triangle; details and the explanation that it will be skipped during
  sync stay in the hover message. Skip their creates/updates during sync and preserve
  them in the remote existence snapshot so previous imports are not deleted. Show a warning triangle in the import
  preview with the unresolved original name, including when an IP is used. Report
  lookup failures accurately without claiming a missing record on resolver errors.
  Group settings into Connection, Default host values, Filters, and Sync, with the
  same two actions across all sections. Use the existing form section-header typography and color with
  a horizontal divider extending to the right, consistent gaps, and aligned controls. Track guest IDs through renames/migrations; delete only plugin-created
  hosts missing from a complete successful inventory, including imported hosts
  manually edited afterward. Ownership follows the Piped host ID. Retain filtered-out guests
  and preserve every existing host during sync, including its fields, secrets and
  version. Apply import defaults only when creating a new host. Skip names already
  in use without adopting those hosts or blocking other imports. Keep deletion of
  owned hosts missing from Proxmox independent of this protection against updates,
  and fail inventory writes atomically. Require the same HTTPS origin fingerprint
  for inventory, discovered node domains and guest network data; reject mixed-origin
  data before saving settings or hosts. Persist host-recorded last-sync outcomes for
  manual and automatic attempts, including sandbox failures. Offer opt-in failure
  notifications through an existing enabled Piped target. Keep target endpoints and
  encrypted secrets outside the guest; snapshot the selected configuration at
  admission and pin subscriptions to the approving archive and enabling user.
  Require notification read/write and plugin configuration authority to subscribe.
  Bound delivery, never retry or replay after restart, and expose delivery failures
  independently from sync outcomes. Other product integrations remain future work.
- Support a versioned manifest/SDK, sandboxed WASI backends, predefined Vue-rendered
  controls and custom isolated elements, including both kinds in the same view.
- Install reviewed local ZIP packages, with exact archive SHA-256 approvals in the
  private .env. Verified official replacements installed through the integrated
  Piped updater inherit their installed origin approval; third-party updates still
  require an exact new approval. Plugin execution defaults off. The package directory defaults to
  /var/lib/piped/plugins; a missing directory is empty when no packages are approved. Other package updates require a new approval;
  installation/enablement changes take effect on restart. Do not add remote uploads
  or a marketplace. Fingerprints pin contents and grants, not author identity.
- All user-facing features must work in stock Chrome and Firefox without
  experimental flags or security overrides. Experimental browser APIs must not
  be required for functionality or security. Verify both default browsers.
- Keep custom JavaScript out of Piped's application page and real browser DOM.
  Use network-restricted workers, opaque-origin trusted renderers,
  response-level CSP sandboxing and a private bounded bridge to declared actions.
  Retain application CSP/anti-framing, session/CSRF checks and transport separation.
- Custom HTML/JavaScript must retain enforced network isolation. Package scripts
  execute only in a worker without a real window, navigation, WebRTC or ambient
  application access. A trusted renderer must validate all remote DOM operations
  and prohibit executable markup, navigation and network-bearing elements or
  attributes. Require restrictive worker and renderer CSP before execution;
  refuse direct executable package documents. Keep predefined controls and WASI
  actions available. No user-agent allowlist, network-API monkey-patching or
  unsafe compatibility override. Custom views retain their declared-action SDK,
  themes, events, dynamic rendering and unsaved-change guards.
- WASI commands receive no ambient filesystem, environment, network, SQL, credentials
  or subprocess access. Bound package sizes, memory, tables, decoder counts, execution,
  output, concurrency and host calls. Cancel/join guests on shutdown and quarantine
  repeatedly failing plugins. In-process limits are not a full OS memory quota.
- Host capabilities expose only public host reads and validated host save/delete
  operations through existing services. Require both explicit package grants and fresh
  caller scopes. Never pass application private keys, host/job/notification passwords
  or secrets, or deployment secrets to plugins.
- Add an explicit dns:lookup grant for bounded host-broker lookups (up to 1000
  names, 16 workers, two seconds); do not expose ambient DNS or sockets to WASI.
  Permit read-only preview use, while connection tests remain restricted to their
  existing single HTTPS broker. Support filtered batched HTTPS reads under the
  existing http:request grant: at most 128 approved paths, 16 workers, an atomic
  connection snapshot and bounded selected JSON fields. Keep the action, host-call,
  request/response and transport limits. Validate the entire batch before sending,
  return fixed per-request failures, and require fresh authority before and after.

- Show connection values in the plugin configuration UI through trusted native
  controls; keep them encrypted and write-only behind the scenes, separate from
  backend action inputs and plugin file state. Preserve omitted values, support
  replacement/removal and warn before discarding drafts. Support separate encrypted
  token-identity and token slots, assembled only in the shared HTTPS broker.
  Proxmox shows Address, Token username, and Token with public format placeholders
  and no separate connection-format explanation. Offer Test connection for the
  current form values without saving. Preserve unchanged saved fields and honor
  pending removals. Keep draft values in host memory, outside WASI input, plugin
  secret reads, storage, and logs. Restrict connection-test invocations to the
  HTTPS broker, discard guest output, and preserve drafts after testing. Require
  fresh invoke/secret authority and an atomic versioned snapshot of saved values.
  Testing must not import hosts or change options, schedules, or sync reports.
  Connection tests complete silently on success; show a message only on failure.
  Proxmox exposes exactly two action buttons: Test connection and preview when
  connection values have changed, otherwise Preview; Save and sync when connection
  values or options have changed, otherwise Sync. Testing precedes preview. Preview
  uses current unsaved connection values and options, resolves the editable domain,
  and has read-only SDK access. Show preview results without a redundant ready or
  review-and-save message. Show a per-host Status distinguishing hosts that will be
  imported, existing hosts that will be skipped, and guests skipped for lack of an
  address. Match ownership by plugin/origin/remote ID even after local renames, and
  use the same occupied-name rules as sync. Match through an authorized, bounded,
  read-only SDK operation; never expose ownership records or private host secrets. Refresh
  these statuses after sync. If that refresh fails after committed host writes,
  show unavailable status with a warning instead of changing the sync outcome or
  claiming an import decision. Clear previous action messages. It never saves or changes sync reports. Save and
  sync saves connection values and options before syncing; clean Sync skips saves.
  Do not show redundant "Options saved." or sync-complete confirmations. Last sync
  supplies the sync outcome.
  Place Last sync above the connection fields as an inline label and value, such
  as Last sync: never. Once attempted, show the completion time and outcome together,
  falling back to start time for unfinished attempts, without separate Outcome,
  Started or Finished labels. Color successful outcomes green and failed outcomes
  red, keeping other states neutral and using normal spacing after the inline label. Keep field heights, label
  gaps and row spacing uniform across the connection and import options. Omit redundant dynamic Status headings and the notification-delivery row from this compact view;
  keep the notification selector in import options and delivery metadata in reports.
  Keep Back to plugins
  above the selected plugin heading at the top left.
- Plugins may declare up to 16 named plugin-specific secrets and secrets:read. Use
  trusted Piped forms and scoped metadata/write APIs; values remain write-only through
  those transports and encrypted in SQL, bound to configuration ID and secret name. Preserve omitted
  values, explicitly remove named values, and check optimistic versions transactionally.
  SDK reads require plugins:invoke plus plugins:secrets and the declared package grant.
  Plaintext is supplied only to the backend action's memory. Reviewed backends are
  trusted with assigned values: they must not return, log or persist them; arbitrary
  transformations cannot be reliably blocked or masked.
- Offer SDK file read/write/list/delete operations in a private per-configuration local
  directory, with separate storage:read/storage:write package grants and fresh
  plugins:invoke authority. No ambient WASI filesystem mount. Use traversal-resistant
  root handles, a flat filename namespace, no links/special files, 0700 directories
  and 0600 files. Bound storage to 256 files, 1 GiB/file and 1 GiB/configuration. Serialize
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
- Offer opt-in brokered HTTPS GETs to manifest-declared path prefixes and origins
  configured in encrypted plugin secrets. No guest-selected origins, arbitrary
  headers, proxy use, redirects, raw sockets or ambient network access.
  Verify server certificates and hostnames by default. An exact archive approval
  may opt a connection into `insecure_skip_verify`; the Proxmox package enables it
  as explicitly requested on 2026-12-07. HTTPS and all other broker restrictions
  remain required. This accepts untrusted or mismatched certificates and permits
  endpoint impersonation, potentially exposing its API token. Keep the exception
  scoped to that connection; guest request input cannot change TLS policy.
  Bound requests to three seconds and responses to 128 KiB within the existing
  five-second action deadline and call budget. Keep authorization outside guest memory.
- Offer opt-in persistent scheduled actions, pinned to the approved archive and
  enabling administrator with explicit delegated scopes. Reauthorize every call,
  prevent overlapping actions, skip missed slots, and cancel/join on shutdown.
  Start the scheduler only after application execution ownership is acquired.
  For packages declaring scheduled actions, manual mutations of plugin files or secrets also
  require plugins:write and all delegated scopes; restricted invocations cannot
  alter state later consumed with stronger scheduled authority. Check every delegated
  scope inside the SQL transaction that updates secrets. Recheck streamed writes
  and commits as well. Scheduled actors retain only their delegated scopes.
- Provide scoped credential metadata, generic native select fields, optional view
  load actions and data-bound form hydration. Keep plugin secrets write-only in
  trusted Piped forms. Host reconciliation validates all public fields and applies
  ownership-scoped saves/deletions in one transaction, including cascading host removal
  from jobs and pausing empty-job schedules. Support a creation-only reconciliation
  option that preserves existing owned hosts and skips occupied names atomically.
- Document the package/SDK contract and provide a dependency-free local packaging tool.
  Keep production/development builds CGO-free; examples are source-only and are not
  embedded into production binaries or images.

## UI and resource lists

Preserve routable login/protected pages, safe local return paths, default Jobs landing,
compact neutral styling, personal accents (lime by default), automatic light/dark mode, mobile containment,
keyboard accessibility and guarded backdrop/Escape/unload dismissal. Lock background
scrolling while any dialog is open and route backdrop scrolling to the dialog
(or its terminal). Sequential execution views select the active host on opening
and when execution advances; parallel runs retain manual selection. Use the
project terminal favicon in the app and website. Keep shared table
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
plainly, using connected prose and focused paragraphs rather than enumerating
every field and control. Use lists when they make parallel choices or comparisons
clearer. Avoid slogans, puns, filler, and explanatory screenshot captions. Keep
paths, commands, and environment variable names in prose formatted as inline code
using Markdown backticks or HTML `<code>` elements. Give website inline code a
subtle background and padding, including any `sudo` prefix inside the command. Keep
whitespace outside underlined link labels, including after automatic formatting.
Keep installation and deployment in one guide, with Binary and Docker tabs below
the introduction. Show only the chosen method and its table-of-contents links;
keep HTTPS and first-job guidance shared. Put backups, restores, upgrades and
troubleshooting on a separate maintenance page shared by both installation methods.
Support keyboard tab
navigation and direct section links, with both methods readable without JavaScript.
Highlight the current table-of-contents section as users scroll, respecting hidden
installation panels and preserving native links, keyboard focus and browser history.
Include a complete systemd system
service unit, dedicated piped account setup, and enable, log and stop commands. Omit the repeated
Documentation label above article titles. Do not add View source links to docs
sidebars or repeat the site navigation links below documentation articles.

## Installation paths

Use `/usr/local/lib/piped/piped` for the installed native binary, `/var/lib/piped/.env` for
configuration, and `/var/lib/piped/piped.db` for default SQLite storage. Runtime
paths must not depend on starting from a particular working directory. Set the
process variable `PIPED_ENV_FILE` to select another configuration file. Set `PIPED_DATA_DIRECTORY` in the environment or that private file to change the data root; SQLite
defaults to `piped.db` inside it. An explicit `PIPED_DATABASE_PATH` overrides that
filename. Default plugin paths are `plugins` and `plugin-data` under the data root
when not explicitly configured. Explicit plugin paths override those defaults; empty
values disable package loading or storage. Approval and capability checks remain mandatory. Supported process variables override
matching file values in both binary and Docker deployments. Unset variables fall
back to the file; explicitly empty values retain each setting's existing empty-value
semantics. Validate effective values and keep file permission, syntax and size
checks. Ignore unrelated process variables. An environment-only installation may
start without a .env when the required deployment key is supplied. Source build artifacts remain in `bin`;
`make install` uses `/usr/local/lib/piped/piped`, configurable with `PIPED_BIN_PATH`,
and a command symlink at `/usr/local/bin/piped`, configurable with `PIPED_LINK_PATH`.
Offer the root `install.sh` as the first binary installation option, using one
command to fetch and run it. Preserve manual download and checksum steps as an
alternative. The POSIX-shell installer supports published Linux x86_64/ARM64 binaries
on glibc and musl distributions, verifies the selected release checksum before
publication, refuses existing executable destinations, and never modifies existing
configuration or data. Use private staging, bounded HTTPS-only downloads, atomic
no-clobber publication, and root/sudo/doas only when required for system paths.
Install the executable and its dedicated `/usr/local/lib/piped` directory with mode `755`,
owned by the installing UID:GID, so official release installations support one-click updates
without additional permission changes. Publish a command symlink at `/usr/local/bin/piped`,
so `piped` works on the existing `PATH`. Keep `/usr/local/bin` and `/usr/local/lib` root-owned.
Refuse existing command paths, publish the symlink without clobbering a competing entry,
and remove this attempt's executable if command publication fails. Custom installations can
select an existing command directory with `--link-directory`. Refuse
occupied executable directories instead of taking ownership of unrelated programs. Systemd
instructions transfer the dedicated directory and data to the service account and use the
new executable path. Report unsafe executable/directory permissions and unwritable installation
directories in the update dialog, retaining available-release notifications and blocking update
admission until corrected. Distinguish these problems from missing/inaccessible updater sockets
and failed release checks; never instruct users to enable an already running supervisor.
Keep interactive account creation separate from streamed script input. Do not add
package-manager, service-manager, or runtime-library dependencies. Point binary and checksum download links to the current latest
published stable tag (`v1.1.1`), keeping both on the same release. Use the `:latest`
image tag in installation examples. Keep installation
instructions brief and approachable, with automatic checksum verification before
execution. Use `/var/lib/piped` for documented Docker bind mounts as well.
Docker deployment examples use the shared `compose.yaml` for service startup,
lifecycle commands and integrated image updates. Preserve the non-root user, dropped
capabilities, no-new-privileges, private bind mount, loopback published port,
read-only timezone mount and bounded logging. Keep Compose interpolation settings
separate from the private application configuration. Standalone updater and
one-off recovery commands may retain `docker run` where appropriate.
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

## 2026-12-07 - Approved redesign and CLI recovery

Implement the reviewed modular redesign while preserving all existing features,
UI behavior, data, transport contracts, database families, deployment options and
security guarantees. Feature-owned models and repository ports separate application
commands from SQL; authentication origins are explicit. Keep mirrored test trees
and both 100% coverage requirements, including TypeScript source inventory.

Provide CLI-only `export FILE`, `restore FILE`, `database-version`, and bare-install
startup with `--restore FILE`. Exports contain the complete logical database, private
configuration and deployment key, installed plugin archives, plugin storage and
official replacement snapshots. Require a separate hidden, confirmed export
passphrase; explicit `--passphrase-stdin` supports automation without secrets in argv.
Encrypt with bounded Argon2id and authenticated, ordered, bounded frames with a final
frame that rejects truncation. Hold execution ownership and a writer transaction
through the offline export; refuse a running server and existing export destinations.

Authenticate and stage restores privately before publication. Reject unsafe paths,
links, duplicate members, oversized input, unknown formats and unknown migration
histories. Never overwrite an initialized installation. Prompt in the terminal for a destination database family and a new hidden DSN
for server databases; SQLite is the default. A private `--target-config` file
supports unattended recovery. Never reuse an archived server-database DSN.
Validate in staged SQLite before importing into an empty chosen database; retain
a private recovery journal and transaction identity to reconcile lost commits. Export supports
all database families and retains public IDs, encrypted data, history and personal
keys. Revoke browser sessions and development keys. Keep authenticated source
release/schema metadata. No HTTP/browser recovery endpoints. Schema-changing
UI updates use the automatic checkpoint and rollback procedure described below.
Sync restored files and nested directory entries before publication. Export and
restore share member limits; count tar headers in the decoded stream budget and
allow bounded encryption/compression overhead in the received file limit.

Coalesce masked execution output in at most 64 KiB with a ten-millisecond flush
interval; join and flush before durable completion. Keep FULL/fsync durability
and only expose committed output. Use parameterized multi-row output inserts,
scan pending raw output for compression, and log persistence deferral once per
retry episode. Recovery staging compresses the logical snapshot and bounds row
decoding. Each verification job defaults to one Go package/frontend worker with bounded
Go/Node memory and CPU settings; explicit operator overrides remain available.

New plugin connections verify certificate chains and hostnames by default. An
archive's `insecure_skip_verify` permits an exception; a host-rendered per-connection
setting enables it. Save, test and preview bind trust to the same versioned secret
snapshot and fresh authority. Changing trust requires `plugins:write` and
`plugins:secrets`. Only explicit JSON booleans are accepted; null must not become
a certificate exception in transport or stored configuration.
Existing configured connections inherit their approved policy
once, while new configurations retain safe defaults. Optional
`PIPED_PLUGIN_CA_FILE` selects a bounded operator-owned absolute PEM file extending
system roots. Guest input cannot choose files or disable verification. Include
that file in encrypted recovery and relocate its setting. Keep the existing SSH
approval default and explicit global exception unchanged.

## 2026-12-08 - Environment-first runtime configuration

The user explicitly requested environment precedence in binary and Docker runs.
Resolve explicit CLI flags before supported process variables, private-file values
and defaults. Environment values remain literal; do not parse them as shell or
.env assignments. Required empty secrets fail instead of silently falling back.
Freeze the same effective values used for an encrypted export, including keys and
DSNs supplied only through the environment. Archives and explicit restore target
files are parsed without ambient overrides. Pending/bare restores refuse
conflicting environment overrides to their chosen database, key or managed paths
before opening a database. Keep the new hidden-DSN prompt and safe trust defaults.
Test launchers remove deployment settings while retaining isolated database and
coverage controls, so a developer's ambient DSN cannot redirect test fixtures.

## 2026-12-09 - Approved production readiness hardening

Implement all nine findings from the beta7 production readiness review, preserving
all current features, data, deployment methods, database families and security
guarantees. Do not publish another release during this work. Keep documentation
and the website aligned locally; publication requires a later user instruction.

Fence schema changes against active execution ownership before DDL. Preserve
ordinary CLI access to an unchanged schema and immutable migration checksums.
Bound expanded terminal history and inactive buffers while keeping complete
persisted history accessible by cursor with stable scroll anchors and Unicode.
Refresh native supervisor code during successful updates, with durable handoff,
repeatable interruption recovery and consecutive-update coverage. Align Compose
application shutdown grace with the complete bounded shutdown path.

Gate releases on successful verification of the exact tagged commit. Reuse an
existing successful official main Verification for that SHA, waiting when it is
still running, instead of repeating its checks inside Release. Tags without a
matching main run retain their own read-only verification fallback. A failed,
cancelled or skipped matching run blocks publication.

Select required checks against a successful verified first parent, recording the
parent run, exact candidate commit and complete changed-path list. Backend,
database, dependencies, deployment/build inputs and unknown changes require the
full suite. Frontend, release-tooling and documentation-only changes use their
affected checks without repeating unchanged backend/database tests. Without a
trusted baseline, require full verification. Reuse only official push-to-main
results bound to the exact SHA, workflow path and immutable repository/owner IDs;
never accept fork or PR results. Retain strict coverage thresholds, failed-check
handling, verified CGO-free release artifacts, current binary scans and signed provenance.
Preserve real beta7 artifacts and recovery fixtures; exercise historical upgrades,
restore and additive schema evolution across all database families. Document the
stable API, plugin, database and recovery compatibility promises.

Batch retention work and define capacity warnings, disk reserves and output
pressure behavior without silently discarding retained output or weakening FULL/
fsync durability. Manage only unreferenced updater-owned image versions; never
perform global Docker pruning. Derive configurable deployment resource bounds
from measured workloads, preserving existing admission and execution behavior.
Use method/path-specific frontend request and response contracts with shared
transport verification. Publish and verify workflow-bound release provenance and
a dependency inventory, and document security reporting and support.

The user explicitly approved a pinned github.com/sigstore/sigstore-go verifier and
its required transitive dependencies on 2026-12-09, subject to CGO-free production
and development builds, vulnerability scans and size/resource checks. Keep existing
checksum verification, official-origin restrictions and immutable image pinning.
Perform extensive defensive security checks in isolated local fixtures; do not
test or mutate unrelated systems or the real installation's records.

Recovery compatibility uses independently versioned logical snapshot formats. Keep
reading beta7 format 1 using its immutable positional column layout; write format 2
with named table columns. Preserve the published beta7 migration files and their
checksums, and append versioned migrations for later schema changes. Test genuine
historical archives across all supported databases, including additive defaults,
record identities, encryption, key scopes/revocation, history and plugin files.
Data-transforming migrations need an explicit restore adapter and historical
regression; do not silently discard fields or infer old column positions from the
new schema.

Release preflight authenticates canonical manifests using pinned sigstore-go, public-good
TUF trust roots refreshed without disk caching, exact GitHub issuer/workflow/tag/source
claims, immutable repository and owner IDs, SCTs, transparency-log proofs and observed
signing times. Bound trust-root requests, time and bytes; never inherit plugin trust
exceptions or fall back to unsigned checksums. Match signed hashes against SHA256SUMS
and downloaded bytes; pull Docker by the signed index digest and verify its local
identity before create. Publish the manifest, Sigstore bundle and SPDX dependency
inventory with release assets. Keep security reporting and stable compatibility
policies in SECURITY.md and docs/COMPATIBILITY.md.

Local capacity protection defaults to 256 MiB (`PIPED_MIN_FREE_DISK_MIB`), accepts
0 through 1048576 MiB, and permits explicit 0 to disable. Environment takes
precedence over the private configuration file. Probe operator-controlled local
storage paths with one cached worker; low, unavailable or stale capacity closes
fresh admission and readiness without filesystem I/O on HTTP/control paths.
Idempotent existing admission lookup and reads remain available. Preserve bytes
already acknowledged before failing active output explicitly. Skip blocked schedule
minutes without replay. Guard recovery and plugin write destinations too; external
SQL server capacity remains the database operator's responsibility.

Before update downtime, inspect read-only database/file metadata and local capacity
for estimated checkpoint workspace plus the configured reserve. Do not open SQLite
to estimate its size; include database and active WAL file lengths without creating
sidecars. An estimate cannot replace the offline checkpoint's write checks and
authenticated readback. Explicit reserve opt-out also disables this preflight.

Browser API requests have a 20-second budget covering response bodies. Cancel
superseded or abandoned page reads, preserve the caller's cancellation reason, and
never replay a write automatically. Explain uncertain write outcomes before retry.
Return only bounded, fixed diagnostic identifiers for plugin/runtime failures;
never expose guest stderr, private settings, input, filenames or raw runtime errors.
The read-only `piped diagnose` CLI inspects effective configuration, migration status,
local capacity and readiness with redacted, fixed-field JSON and no migrations,
worker startup or record changes. Keep existing quarantine and action limits.

Group claimed execution output into bounded transactions, retaining FULL durability
and acknowledgements only after commit; never retry uncertain output commits.
Bound retention work per transaction and pass, preserving all unexpired history.
Cap decoded logical recovery data independently of compressed archive bytes.
Supplied Compose limits are editable maxima: app and companion each 1 GiB memory,
no additional swap, Go soft limit 768 MiB, app two CPUs/256 PIDs and companion one
CPU/128 PIDs. Preserve these settings through consecutive updates and rollback.
Do not infer a new SSH concurrency cap from these deployment examples.

Track only updater-observed new image IDs in bounded private recovery state.
Retain the actual running and immediately previous image; remove only independently
verified, unreferenced managed digests with non-forcing, non-pruning deletion.
Pre-existing, tagged, shared or container-referenced images are never reclaimed.
No pending recovery journal may permit image cleanup. Remove validated failed
candidate plugin snapshots while retaining current and previous recovery sources.

## 2026-12-09 - Release 1 review corrections

Correct all four reproduced review findings without changing existing features or
security guarantees. For server migrations, acquire execution exclusion on the same
pinned SQL connection that holds the migration lock and executes DDL. Connection
loss must stop schema work as well as release exclusion; retain unchanged-schema
CLI access and SQLite's inode ownership lock.

After a companion restart, reconcile durable completion receipts after observing
the active journal. Block update admission until the exact worker is confirmed
removed, including transient engine errors and repeated restarts. Reject unrelated
or damaged state; completed historical receipts must not prevent a manual upgrade
once their worker is confirmed absent.

Persist the restored native executable directory before retiring rollback intent,
then persist journal removal separately. A failed restoration barrier retains
repeatable recovery authority and the previous executable.

If the final capacity check refuses a prepared update, abort only that operation's
validated preparation without stopping the running app. Remove failed candidate
plugin snapshots after successful cleanup. Preserve changed files and active
recovery state; surface cleanup errors and give cleanup an independent deadline
when the original update context has been cancelled. Healthy capacity must allow
another UI update without restarting the supervisor or companion. Keep required
checks, meaningful fault regressions and both coverage targets; do not publish.

The final stable-readiness review covers every existing feature and security
boundary, installation, documentation and release tooling. After an interruption
between native executable replacement and supervisor handoff, restore both the
server and supervisor before reopening update admission. Persist supervisor
rollback intent before retiring ordinary recovery intent. A later update may skip
the interrupted candidate; verify recovery and consecutive updates with real
process images. Do not publish during this verification.

## 2026-12-09 - Automatic schema upgrades and human-readable documentation

The user authorized UI upgrades across database schema changes. Preserve signed
release and checksum verification, immutable migrations, all database families,
configuration, keys, records, plugin state, consecutive updates, and interruption
recovery. Stop application writes and workers, create and verify an encrypted
checkpoint, and only then let the candidate apply its schema. Keep ordinary writes
and schedules closed until both the application and updater are ready and the
commit decision is durable. Never roll back acknowledged post-commit writes.

A failed or interrupted pre-commit upgrade restores the exact previous schema and
data before starting the previous application and updater. Restore must be
repeatable after another interruption, hold migration/execution exclusion on the
DDL session, preserve unrelated database objects, and refuse a different
installation, database, key, or operation. MySQL/MariaDB implicit DDL commits need
persistent recovery authority throughout restoration. Backup, restore, or storage
failures retain recovery material and fail closed. Retain only a bounded number
of complete automatic checkpoints; preserve FULL/fsync durability. Manual export,
restore, bare-install restore and its new-DSN prompt remain CLI-only and never
overwrite an initialized installation. No new dependencies are authorized.

Rewrite the remaining user-facing documentation for people using Piped, preserving
its meaning and security guarantees. Keep internal development rules and historical
decisions separate. Do not publish. After implementation and required checks, review
and simplify the change without weakening its guarantees, then review the entire
project again for production readiness. Report each review and its evidence.

## 2026-12-13 - Avoid duplicate and unrelated verification

The user explicitly requested releasing and debugging v1 without redundant checks.
Use one successful exact-commit main verification for a normal main-and-tag push.
Keep a safe standalone-tag fallback and conservative full verification for unknown
or backend inputs. Record scoped reuse against a verified parent; do not label
unchanged backend results as freshly executed. Metadata and CI-only fixes must
receive fresh tooling, lint, formatting, type and coverage checks. Keep all current
features, security guarantees and artifact verification before publication.

## 2026-12-13 - Build tagged releases once and promote verified artifacts

Keep versions tag-driven; do not add a release version file. Build the exact tagged
AMD64/ARM64 binaries, container image and official plugins in one shared build
graph. Retain all production-isolation, CGO-free, source-security and binary-scan
checks. Export the same verified binaries used by the runtime image, pushing only
an untagged immutable image during preparation.

Separate building, asset publication and image tag promotion so failed-job retries
can reuse successful upstream outputs. Retain a bounded immutable prepared artifact
for 14 days, selected by its exact artifact ID and workflow run. Fail on download
digest mismatch. Authenticate a signed build receipt binding every prepared file
to the tag, source commit, official repository/owner, hosted workflow and original
build run/attempt. Reject missing, extra, changed, oversized or symlinked files.
Keep the existing signed release-manifest format and updater verification identity.

Reuse a successful binary scan only when its observed canonical database revision
and pinned scanner still match. Compare revisions, including subsecond precision,
against the live official database, not wall-clock age. If data changed, rescan the
retained binaries without rebuilding the application. Unavailable freshness data,
scanner failures and database changes during rescanning block publication. Sign
and publish only after the final freshness gate; promote version/latest/beta image
tags only after successful signed asset publication. Expired artifacts require
rerunning the build; do not substitute an unsigned or differently versioned build.

Add regression tests and scope checks to this release-tooling change. Do not publish
another release during this work.

## 2026-12-13 - Parallel coverage collection

Speed up coverage orchestration without reducing coverage, excluding source or
weakening tests, assertions, deadlines or security checks. Keep both complete
native build profiles, native/WASI SDK and dependency-fixture measurements,
frontend line coverage, and both database profiles for PostgreSQL 18, MariaDB 11.8
and MySQL 8.4. Keep 100% combined backend statements and 100% frontend executable
lines, including the existing complete source inventory and instrumentation checks.

Split independent coverage producers across separate CI runners. Use the available
GitHub Free concurrency: up to 20 standard-runner jobs, without paid runners or
changes to existing per-runner resource limits. Keep account-wide runner availability
and other workflows within GitHub's enforced limits. Require all
six producers and all 14 backend profiles from the current workflow run and exact
source commit. Reject missing, extra, mismatched, symlinked, filtered or failed
inputs before merging. Validate artifact transport digests and keep the final
combined gate mandatory whenever complete coverage is selected. Failed-job retries
may replace only the same run's corresponding shard; successful parts remain
reusable. Preserve read-only verification permissions and tag/source release gates.

Keep the complete local `make coverage-all` entry point. Add meaningful regression
tests and retain caches. No new dependencies or release publication are authorized.

## 2026-12-14 - Parallel race suites

Speed up both race build profiles using separate standard GitHub-hosted runners,
within the free account's 20-job concurrency limit. Partition whole packages into
store, plugins/recovery, and remaining packages. Keep each package's complete tests,
TestMain, subtests, fuzz seeds and race instrumentation together. Preserve the
30-minute package deadline, scheduler and memory limits, and all assertions and
security checks. Enable CGO only for race tests.

Discover each profile's complete race-enabled package inventory from the unchanged
Makefile patterns through `scripts/test-go`, retaining its private-test overlays
and isolated test environment. Reject invalid or duplicate packages and empty
groups. Every discovered package must run in exactly one group per profile; future
packages belong to the remaining group. Do not filter test cases or relax race
failures. Require all six jobs through the existing exact-source verification and
release gates. Retain successful package inventories with bounded CI reports;
failed discovery or execution must not retain an earlier success report.

Keep full local `test-race-production`, `test-race-development` and `make check`
entry points unchanged. Add regressions, including a real detectable data race,
and run the affected checks. Do not add dependencies or publish another release.

## 2026-12-14 - Bound Docker graph setup separately from assertions

Fix the Docker tooling timeout without weakening tests or security guarantees.
Keep the real `docker buildx bake --print` check mandatory. Render the current
release graph in a setup hook bounded to the existing 20-second command limit;
keep graph assertions under the unchanged five-second test limit. Preserve every
existing assertion, global test defaults, application deadlines and release gate.
Do not use automatic retries, cached graph output or mocked output for the real
check. Failed setup must fail verification.

Add regressions using the real renderer with controlled six-second startup, an
unsafe graph and an operation exceeding the 20-second process limit. Show that
the five-second setup-budget mutation fails. Scope checks to frontend/tooling and
docs; runtime code and backend test selection are unchanged. Do not add dependencies
or publish another release.

## 2026-12-14 - Resource-limited local parallel verification and builds

Make existing local verification and native build commands parallel by default, as explicitly
requested. Reuse CI's complete race package partitions and coverage producers without changing
suite scope, test assertions, per-worker limits, package deadlines, source inventories or the
100% coverage requirements. CI workers keep their existing commands without nested scheduling.
Bound local admission by available CPUs, RAM and cgroup limits, reserving host memory and
falling back to serial work on smaller machines. Keep explicit serial/job-count controls.

Isolate mutable frontend/build/test outputs in temporary snapshots of current public inputs,
including uncommitted changes; never copy private deployment state or original Git configuration.
Preserve normal compiler/dependency caches. Require all selected work, unchanged source and
unchanged checked binary bytes before promoting build outputs. Failed producers, scans, merge
or inventory checks fail the command. Preserve local coverage reports and bounded latest-job
logs under ignored `test-results`; clean temporary workspaces and cancel owned process groups
with time for fixture cleanup. Add regression and failure tests. Do not publish a release.
