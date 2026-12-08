# Application boundaries

The current contract is [REQUIREMENTS.md](../REQUIREMENTS.md). Historical decisions
are separate from this description of the implementation.

## Execution

`execution.Engine` owns admission, scheduling, database ownership and the active run
registry. Each admitted run has one controller and its own mutex. Host phases move
from queued/connecting/awaiting approval/running to stopped, then persisted. A stopped
script cannot resume; its immutable result can still be awaiting a storage retry.
The parent completes only after every host result is durable. Failed persistence
never invokes the SSH runner again. A bounded shutdown drain leaves unfinished
history recoverable by the next owner.

Manual admissions can carry a caller-generated request identity. Its user, job,
reviewed version and run ID are committed with the snapshot. Repeated requests
reauthorize and return public history, without obtaining connections or launching
scripts. An uncertain COMMIT is reconciled against that exact server-generated run
ID. Identities expire with retained run history; remote execution has no exactly-once
guarantee. Scheduled admissions retain their transactional minute watermark and
unfinished-run overlap check.

`lifecycle` defines request, storage, input, cleanup, ownership and shutdown budgets.
Request cancellation does not stop admitted scripts. Persistence has a separate drain
context; ownership loss cancels both execution and stale persistence authority.

## Application and transports

Feature services own models, validation, encryption and complete application
operations. Their repository ports describe atomic use cases; `store` implements
those ports and rechecks fresh authority, optimistic versions and references inside
transactions. Public list contracts live in `pagination`. Browser table reads use
the feature service rather than accessing SQL through authentication.

`access` owns public users, sealed session/key/schedule/plugin origins and scopes.
Private authentication records have a separate type that rejects JSON serialization.
Authenticated callers retain a one-way password-record version, never an Argon2id
hash. Reauthentication reads the current hash through a private authorized operation;
every following mutation still checks its caller's password version transactionally.
Plugin identities wrap their originating session, key or schedule, retaining its
restrictions and the fresh plugin-invocation check.

`config` owns environment-over-file precedence, private configuration parsing,
defaults and file rules; `secrets`
owns vault cryptography. Execution commands and public read results are typed in
`execution`; HTTP, terminal sockets and development MCP call application operations.
Transport code decodes input and formats public results. Cookie/CSRF, production-key
and development-key authentication stay separate. Development integrations remain
excluded by build constraints and production asset checks.

The frontend uses strict TypeScript and a separate Vue type check. Public API,
plugin and terminal contracts are typed; incoming network and plugin messages still
undergo runtime validation. The output buffer, terminal viewport, socket transport
and refresh controller retain separate ownership and cancellation lifetimes.

## Plugins

`plugins.Manager` snapshots reviewed local archives and requires an operator-approved
SHA-256 for execution. Wazero interprets each action in a fresh bounded WASI instance;
preflight limits cover decoder vectors and function tables as well as linear memory.
Host calls intersect manifest grants with freshly checked caller authority, then use
the existing host service. No database, raw secrets or ambient system access is exposed.
Shutdown cancels and joins active guests. Immutable approved packages own archive
bytes, manifests, compiled modules and approval lineage. Configurations own stable
connection identities, storage, activity and quarantine. They share approved code
without copying mutable package entries. Repeated runtime failures quarantine only
the affected configuration.

Plugin UI manifests describe data-only controls rendered by Piped's Vue components.
Custom documents instead run in opaque-origin, response-sandboxed frames, communicating
through a per-frame MessagePort that only invokes declared backend actions. The parent
retains cookies and authentication, and its normal documents remain unframeable.
Deployment configuration owns installation and exact approval. SQL owns encrypted
connection secrets, versioned certificate policies, configurations, delegated schedules,
inventory ownership, action reports and notification subscriptions. Plugin files live
in bounded private per-configuration directories. Shared automatic-sync and notification
options retain the package namespace when Default is removed. See
[the complete contract](PLUGINS.md).

HTTPS brokers capture credentials and trust in one versioned snapshot. Archives
only permit exceptions; host connection configuration enables them. New connections
verify certificates. Optional operator-owned PEM roots extend system roots, retaining
hostname verification. Guests cannot select certificate files or change policy.

## Storage

Dialect descriptors own connection invariants, parameter binding, writer locking,
durability checks, ownership queries and maintenance cancellation. SQLite retains its
private-file protections. Server transactions serialize authorization and mutations
through the existing writer lock. Schemas remain explicit vendor-specific immutable
migrations; the same behavioral tests run against every supported database family.

Paginated reads count/filter/seek in SQL and hydrate only selected public rows and
relations, under one authorized transaction. Explicit ID reads also load only the
selected records. A public metadata index stores Go-folded
search text and binary name/ID ordering, preserving Unicode semantics across database
collations. Resource writes maintain it atomically. Host changes refresh affected job
search, respecting tag selection and exclusions; host-name search is available only
with fresh hosts:read authority. Personal-key metadata is owner-filtered. No passwords,
key hashes, ciphertext, scripts or secret values enter the list index.

Masked output is coalesced in a bounded buffer before multi-row durable inserts.
The short timer flushes quiet prompts, and completion joins and flushes before host
finalization. Compression scans remaining raw output; retention and FULL/fsync
durability remain unchanged.

The first open backfills the index transactionally from existing public metadata.
Failure leaves the original records intact and retries on the next open. Complete
unpaged reads remain available for integration clients and form choices.

## Updates and recovery

`update` owns verified release preparation and native/container replacement journals.
Deployment adapters retain platform-specific rollback details and previous artifacts
until readiness. Schema fingerprints prevent unattended schema-changing updates.

`recovery` owns CLI-only encrypted installation exports and staged restore. A logical
snapshot catalog covers persistent state across all database families; catalog tests
reject missing tables. Independent format versions and exact migration checksums
reject unknown histories. Version inspection never creates or migrates storage.

Export holds offline execution ownership and a writer transaction through database
and file capture. Its compressed spool lives beside the archive. Restore authenticates
bounded ordered frames, validates private archive members and stages in local SQLite.
It never contacts an archived DSN. Publication selects SQLite or a new empty server
database supplied by the operator. A unique durable restore identity, snapshot integrity digest and private journal
reconcile publication with an uncertain SQL commit before services start. Browser
sessions and development keys are revoked; public IDs and encryption bindings survive.

## Verification

Shared test-database helpers inject stalled replies and lost admission COMMITs before
or after server success. Invariant tests cover non-replay, persistence separation,
revocation, fencing, bounded contexts, masking, output history and shutdown. Pagination
regressions cover Unicode/literal search, stale cursors, relationship changes, owner
isolation, backfill and bounded row loading. `make check` adds lint, both build profiles,
race checks, frontend tests and source vulnerability scans. The Docker database runner
applies explicit CPU/memory limits and removes its disposable fixtures.
