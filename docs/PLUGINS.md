# Plugin API 1

Piped supports optional local plugins with a WASI backend, predefined UI components,
and custom isolated HTML/JavaScript views. Source examples live in
[`bundled-plugins`](../bundled-plugins/README.md), starting with
[Proxmox](../bundled-plugins/proxmox/README.md). They use the regular SDK and sandbox
and are disabled until separately packaged, installed, and approved. Plugins
are installed by the deployment operator; browser uploads, registries and remote
installation are not supported. The integrated Piped updater also updates installed
official plugins from the matching verified release bundle.

## Install and approve

A `.piped-plugin` file is a ZIP archive with `manifest.json`, optional
`backend.wasm`, and only the HTML documents referenced by its manifest. Copy reviewed
archives into a dedicated directory and configure the private `.env`:

```dotenv
PIPED_PLUGIN_DIRECTORY=/var/lib/piped/plugins
PIPED_PLUGIN_APPROVALS=inventory@REPLACE_WITH_ARCHIVE_SHA256
```

The directory defaults to `/var/lib/piped/plugins`. Approvals default to empty, so
packages do not execute until approved. A missing directory is treated as empty
when no packages are approved. Installed metadata is visible on **Plugins** without
executing package code. An empty directory setting disables loading.
Approve an exact archive using `id@sha256`, with comma-separated entries for multiple
plugins. `sha256sum inventory.piped-plugin` computes its fingerprint. The fingerprint
pins code, capabilities, manifest and UI together; it is not an author signature.
Review the manifest's capabilities and the package source before approving it.
Third-party and manually replaced archives require reviewing and approving the new
fingerprint. An integrated Piped update verifies the official release bundle and
selects its matching packages for already installed official archives. This
includes rollback and preserves enabled state, configuration, encrypted secrets,
private files, schedules and notification subscriptions. Missing plugins are not
installed, and disabled plugins stay disabled. Original installed archives and
`.env` approvals remain unchanged; verified replacements live in private
`.piped-plugins-VERSION.json` snapshots under `PIPED_DATA_DIRECTORY`. Retain these
snapshots with deployment backups. Official provenance requires an exact match to
the running release bundle or previous verified update history; locally modified
or unmatched older archives retain manual approval and installation rules.

Restart Piped after installing, updating, enabling or disabling packages. Remove an
approval to disable a plugin; remove its archive to uninstall it. An approved package
that is missing, malformed or has a mismatched fingerprint prevents startup. Installed
malformed archives also fail validation; move them out of the configured directory
before restarting. Running packages use an immutable in-memory snapshot, so changing
files cannot change an approved running plugin. Plugin-specific secrets and their
optimistic versions are stored in SQL; ordinary plugin files use a separate local
data directory.

For Docker, mount the directory read-only and set its container path through the environment or `.env`.
Packages run inside Piped; no shell, Node runtime or native plugin libraries are needed.
The backend remains CGO-free.

## Package and manifest

Build into a separate directory containing only the package's runtime files:

```text
package/
  manifest.json
  backend.wasm
  ui/main-details.html
```

The following manifest illustrates both native controls and a custom element. These
are interface examples, not a bundled plugin:

```json
{
  "api": 1,
  "id": "inventory",
  "name": "Inventory",
  "version": "1.0.0",
  "backend": "backend.wasm",
  "capabilities": ["hosts:read"],
  "actions": ["refresh"],
  "views": [{
    "id": "main",
    "title": "Inventory",
    "components": [
      {"id": "refresh", "type": "button", "label": "Refresh", "action": "refresh"},
      {"id": "hosts", "type": "table", "label": "Hosts", "data": "hosts",
       "columns": [{"key": "name", "label": "Name"}, {"key": "address", "label": "Address"}]},
      {"id": "details", "type": "custom", "label": "Details",
       "document": "ui/main-details.html", "height": 320}
    ]
  }]
}
```

IDs are lowercase ASCII letters/digits/hyphens, start with a letter, and contain
at most 48 characters. The API version must be exactly 1. Unknown manifest fields,
capabilities, component types, duplicate IDs, archive paths or unused files are rejected.
The backend may be omitted for a UI-only package with no actions or host calls.

Build an archive and print its approval entry without installing it:

```bash
CGO_ENABLED=0 go run ./scripts/pack-plugin -directory ./package -output ./inventory.piped-plugin
```

Keep the output outside the input directory. The packer creates a new file exclusively;
it never replaces an existing archive or edits `.env`.

## Backend protocol and SDK

Each action starts a fresh WASI command instance. Its stdin contains one JSON object:

```json
{"api":1,"action":"refresh","input":{}}
```

The command writes exactly one result to stdout, then exits successfully:

```json
{"data":{"hosts":[{"name":"Example","address":"example.internal"}]}}
```

For an expected failure, return `{"data":{},"error":"Readable message"}`. Output
is untrusted data: Piped renders text, never HTML or Vue templates. Diagnostics on
stderr are discarded so runtime failures cannot leak internal messages. Actions are
explicit requests. A view can optionally declare `load`, naming one declared action
that runs when opened. Persistent scheduled actions require the separate
`schedule:write` grant described below. Actions are never automatically retried.

The public Go package `piped/pluginapi` supplies `Request`, `Result`, and `Call`.
Go-built backends can use `encoding/json` on stdin/stdout and compile with:

```bash
CGO_ENABLED=0 GOOS=wasip1 GOARCH=wasm go build -trimpath -o ./package/backend.wasm ./your-plugin
```

Other WASI languages can use the same JSON protocol. Capability calls import
`piped_v1.call(i32 requestPointer, i32 requestLength, i32 responsePointer,
i32 responseCapacity) -> i32 responseLength`. A zero return means failure. Requests
are `{"method":"hosts.list","input":{}}`; replies are `{"data":...,"error":...}`.
Buffers live in the guest's exported linear memory. Never retry a write solely
because its result was lost.

Current host operations:

| Operation | Manifest capability | Caller scope | Input |
| --- | --- | --- | --- |
| `hosts.list` | `hosts:read` | `hosts:read` | `{}`; returns public host records |
| `hosts.save` | `hosts:write` | `hosts:write` | Host fields, optional `id`, current `version` for updates |
| `hosts.delete` | `hosts:write` | `hosts:write` | `id` and current `version` |

Save accepts `name`, `address`, `port`, `username`, `credential_id`, `run_as_sudo`,
`tags`, and `version`. It cannot accept passwords or sudo secrets; existing secret
preservation and normal reference checks still apply. These calls use the existing
host service and recheck `plugins:invoke` together with their operation scopes
inside each privileged transaction. They never expose raw SQL,
private keys, encryption keys or another service's internals. Guest errors are generic.
`credentials.list` requires the `credentials:read` grant and caller scope and returns
public credential metadata only. `hosts.reconcile` requires `hosts:read` and
`hosts:write` package grants and fresh caller scopes plus `plugins:invoke`. Its input
is `{source, hosts: [{remote_id, host}], present: [remote_id], create_only: false}`; `source` is an opaque
64-character hex origin fingerprint returned by the HTTPS broker. Host fields match
`pluginapi.Host`, with no ID/version for import. Every host must use a selected SSH
credential. The host tracks ownership by plugin, source and remote ID; it never
adopts manual hosts. `present` includes filtered-out guests so changing filters does
not delete them. Missing owned hosts are deleted even after local edits. Deletion
removes their job selections and exclusions and pauses schedules with no effective
targets; admitted runs and history are preserved.
Set `create_only` to `true` to preserve all fields, secrets and versions of existing
owned hosts and skip names already in use, without adopting the matching host.
Other new hosts are still created, and missing owned hosts are still deleted.
The host checks ownership and occupied names in the same authorized transaction.
`pluginapi.ReconcileHosts(source, hosts, present, createOnly)` exposes this option;
the default wire behavior remains updates when `create_only` is omitted or false.
`pluginapi.MatchHosts(source, candidates)` (`hosts.match`) returns ordered boolean
matches for up to 1000 `{remote_id, name}` candidates, within the existing call
limits. It requires the `hosts:read` grant and fresh caller `hosts:read` and
`plugins:invoke` scopes. Matching checks this plugin/origin's remote IDs and occupied
host names in one read-only snapshot, using the same ASCII case rules as sync.
Names are normalized as host names and limited to 100 characters. It does not
adopt hosts or expose their IDs, credentials or secrets. Previews may use it;
connection tests cannot. Sync still rechecks current state in its write transaction.
All saves, deletions, ownership records and search index updates commit atomically.
At most 1000 records are accepted, also subject to the normal 64 KiB call limit.

### Brokered HTTPS connections

Declare `http:request`, `secrets:read`, the referenced secret slots, and a connection:

```json
"connections": [{
  "id": "provider",
  "origin_secret": "address",
  "authorization_secret": "api-token",
  "authorization_prefix": "Bearer ",
  "paths": ["/inventory", "/nodes/"]
}]
```

Configure the origin and authorization value through **Plugins > Open > Connection**.

A connection may also declare `authorization_username_secret` and
`authorization_separator` to join a separately stored token identity and value
inside the host (for example `PVEAPIToken=` + identity + `=` + token). Both named
slots must be declared, distinct from each other and the origin, and configured;
the separator must contain 1-16 non-control, nonblank characters. Neither value
is supplied to the guest. The assembled header is bounded to 8336 bytes and
rejects control characters.

Manifest `secret_placeholders` maps declared secret names to public example text
(up to 256 bytes, without control characters). These hints appear in native
connection fields; they never populate input values or change stored secrets.

Optional `connection_test` names a declared action and adds **Test connection**
beside **Save connection** in the native connection form. The action requires a
declared HTTPS connection and cannot also be a tracked report action. Tests use
current form values, unchanged saved fields, and pending removals without saving.
The host takes an atomic versioned ciphertext snapshot and overlays temporary
encrypted values in memory. No drafts enter the action's fixed `{}` input or the
guest's secret SDK. This action uses the dedicated test endpoint and cannot be
invoked through the ordinary action API or scheduler. Only `http.request` is
permitted during the test; host, file, schedule, credential, secret-read, and
report operations are denied. Streaming
file I/O is denied too. Guest output is discarded; the native UI receives only
success or a fixed failure. Normal sandbox, HTTPS, scope, and admission limits
still apply. Drafts remain in the form for editing or an explicit save.

Forms can declare `preview_action`, `after_action`, `clean_label`,
`save_connection`, and `connection_preview_label`. The primary `action` saves
public options; `after_action` runs afterward, or alone when the form is unchanged
and `clean_label` is present. `save_connection` groups the native connection save
with this primary action and hides separate connection buttons. A preview button
uses `connection_preview_label` when connection values have changed, otherwise
Preview. Changed connection values are tested first when `connection_test` exists.
Preview uses the dedicated `/actions/{action}/preview` endpoint and never saves
connection values or options. It can use only read SDK operations and the HTTPS
broker; it cannot read secrets directly, write files/hosts/options/schedules,
subscribe notifications, or change sync reports. Returned settings may populate
fields without clearing the dirty state. See the Proxmox example for this workflow.

The broker reads origin, token identity and token from one atomic saved-secret
snapshot for each HTTP request, so concurrent connection edits cannot mix versions.
Temporary connection-test and preview snapshots stay fixed for their invocation.

`dns:lookup` grants `pluginapi.LookupHosts(names)` (`dns.lookup`). It checks names
using the Piped server's resolver, returning ordered `{name,status}` results:
`resolved`, `missing`, or `unavailable`. Names are bounded ASCII DNS names, at most
1000 per call and 253 bytes each. The broker uses at most 16 workers and a shared
two-second deadline. It returns no resolver diagnostics. Invocation authority is
checked before and after lookup. Preview can use it; connection-test actions
cannot. Guests still have no ambient DNS, sockets, environment, or resolver config.

`pluginapi.GetMany(connection, paths, root, fields)` (`http.batch`, `http:request`)
performs up to 128 GETs, filters the JSON responses, and uses at most 16 workers. The whole path
list is validated against the declared connection before any request. One encrypted
snapshot fixes the origin, identity and token for the batch. `root` is a list of up
to eight nested JSON object keys; `fields` selects up to 128 exact keys from that
object, each key at most 64 bytes. Responses expose only `selected` fields and the
opaque `source`; `body` is empty. A failed request has the fixed `error` value
`request unavailable`. Unselected config values never reach the guest. The existing
HTTPS limits and 256 KiB aggregate host-response bound remain; larger batches fail
without exposing partial results. This read-only method is available to previews,
with fresh invoke/secret checks, but is not available to connection-test actions.
The Proxmox example batches config and guest-agent reads through this API.

Origins must be HTTPS without user information, path, query or fragment; specify the port
when needed. The token is sent only to that configured origin. A trailing slash in
a declared path grants its descendants; otherwise a path must match exactly.
Decoded traversal, alternate authorities and unsupported paths are rejected.

`pluginapi.Get("provider", "/inventory?type=vm")` returns `{body, source}`. The host
supplies `Authorization` and `Accept: application/json`; guests cannot supply URLs,
headers, methods or request bodies. No redirects or ambient proxies are allowed.
Server certificates and hostnames are verified by default. A connection's approved
manifest may declare `"insecure_skip_verify": true` to permit an exception. It does
not enable one for a new configuration. In **Connection**, explicitly clear
**Verify server certificate** to use a self-signed endpoint without local DNS or
CA setup. HTTPS remains encrypted, but the server's identity is not verified and
an impersonated endpoint could receive the token. Existing configured connections
inherit their previously approved policy once. The exception applies only to its
connection and participates in versioned saves, draft tests and previews. Guest
input cannot change it.

Alternatively, set `PIPED_PLUGIN_CA_FILE=/absolute/path/homelab-ca.pem` in the
private `.env` and restart. The optional regular PEM file must be at most 1 MiB
and must not be writable by group or others. It extends system roots while
retaining hostname checks; mount it read-only at that path for Docker. Encrypted
installation exports include it. An empty setting uses system roots.

Each request is bounded
to three seconds, response headers to
16 KiB, and body to 128 KiB, within the normal action deadline. Only HTTP 200 is
accepted. All failures are sanitized. Connection secrets stay in host memory.
The caller also needs `plugins:secrets`. Declaring storage or secret access alone
still grants no network access, and custom documents retain empty native network
allowlists. No raw sockets, SSH or shell capabilities are added.

### Scheduled actions

Declare `schedule:write`. `pluginapi.GetSchedule()` returns the current action,
interval, enabled flag, version and next Unix timestamp. Pass the current version
to `pluginapi.SetSchedule(pluginapi.Schedule{Action: "sync", IntervalMinutes: 15, Enabled: true, Version: current.Version})`.
The interval must be 1-1440 minutes and the action must be manifest-declared.
One schedule is stored per plugin configuration. Enabling or editing requires `plugins:write`
and every scope delegated from the package's host/credential/secret grants.

The host stores the approved archive hash and enabling administrator ID, never their
session or API key. Scheduled authority includes only the delegated scopes, remains
bound to that exact archive/action/version, and is checked inside privileged
transactions. Removing the administrator removes its schedules. Package updates
require re-saving the schedule; disabled, removed, unapproved and quarantined
packages do not run. Scheduled actions cannot change their own schedules or invoke
another plugin/action. For a package declaring `schedule:write`, manual file
and secret mutations additionally require `plugins:write` and every delegated scope. This
protects configuration read by stronger scheduled invocations. Reads retain the
usual invocation permission; scheduled state maintenance uses the existing
schedule delegation. Binary writes and atomic commits recheck the same authority.
Secret updates check every delegated scope inside the SQL write transaction, so
an earlier authorization result cannot outlive a scope change. No new permission
bypass is exposed to API callers.

The scheduler starts after execution ownership, commits each interval watermark
before executing, skips missed slots and busy packages, and does not retry failures
or replay work after restart. Delayed timer signals are checked against the current
time rather than replaying expired slots. Actions receive `{}` and retain all WASI limits.
Shutdown cancels and joins them with other plugin work.

### Action status and failure notifications

Declare tracked action IDs in `reports`, for example `"reports": ["sync"]`.
Add a predefined `action-status` component with its `action` set to a tracked ID.
The host records start/finish Unix times and `never`, `running`, `succeeded`,
`failed`, or `interrupted` outcomes for manual and scheduled actions, including
traps, invalid output and resource limits. Status survives restart. An unfinished
attempt from another runtime is shown as interrupted, without replaying it.

`pluginapi.GetActionReport("sync")` (`actions.status`, `storage:read`) reads the
same report. `GET /api/v1/plugins/{plugin}/reports/{action}` requires
`plugins:invoke` and reads without executing the guest. The native component polls
this route every ten seconds and refreshes after actions, without changing forms.

Declare `notifications:send` to use `pluginapi.ListNotificationTargets()` and
`pluginapi.ConfigureActionReport(pluginapi.ReportOptions{Action: "sync", TargetID: target.ID, TargetVersion: target.Version, Version: report.Version})`.
The list requires `notifications:read` and contains only ID, name, enabled flag
and version. Configuring requires `plugins:invoke`, `plugins:write`,
`notifications:read` and `notifications:write`; use an empty target ID to disable.
Scheduled packages also require these notification scopes for schedule delegation
and manual file/secret mutations. Guests cannot forge status or request delivery.

Subscriptions are opt-in and pinned to the exact approved archive and enabling
user. After updating a package, review and save the notification options again.
The host snapshots an enabled target and its encrypted secrets before execution.
Target edits cannot redirect an admitted event. Deleting an assigned target is
blocked until its plugin and job assignments are removed. Deleting its enabling
user disables future notifications. A failure sends once, outside the WASI
five-second deadline, with at most four concurrent deliveries shared with jobs
and a ten-second bound including slot admission. No retries or restart replay.

Existing target templates use `$job` for plugin name, `$host` for action ID,
`$status` for `failed`, and `$output:1` for a fixed safe failure message. Raw guest
errors, inventory and credentials are never included. An optional `report_context`
manifest map can override labels per tracked action, for example
`"report_context": {"sync": {"job": "Proxmox sync", "connection": "proxmox"}}`.
`job` is a bounded display label and `connection` must name a declared connection.
For these reports, `$host` is the validated HTTPS origin from that connection's
saved address. The host snapshots encrypted connection values once per invocation,
so notifications identify the endpoint used even if settings change during execution.
Missing or invalid origins use `Unconfigured endpoint`; userinfo, paths, queries
and fragments are never emitted.
Delivery status is `disabled`, `not-needed` (success), `skipped` (interrupted),
`pending`, `sent`, or `failed`. A pending delivery after restart becomes `unknown`;
it may have reached the receiver. Delivery failures do not change the action outcome.

## Secrets and persistent files

These are opt-in backend capabilities. Approving a package also approves its declared
capabilities and secret names; review changes before approving an update. No network
or provider-protocol capability is added by storage or secret access.

Declare the slots and grants in `manifest.json`:

```json
"secrets": ["api-token"],
"capabilities": ["secrets:read", "storage:read", "storage:write"]
```

Secret names follow the normal lowercase ID rules and are case-sensitive. At most
16 slots may be declared/configured per configuration, each containing 1-4096 UTF-8 bytes,
without NUL. Use **Plugins > Open > Connection** to configure, replace or remove values in a
trusted Piped dialog. Saved values are never returned by the configuration APIs.
Blank inputs preserve configured values; removal is explicit. Retired slots can
be removed after a package changes its declarations. Saves use optimistic versions.

Piped encrypts these values using its existing deployment vault, authenticated
against the plugin ID and secret name. Backends cannot read another plugin's
secrets, undeclared slots, or Piped's SSH, job, notification or deployment secrets.
The calling key must have both `plugins:invoke` and `plugins:secrets`; browser
sessions have administrator authority. Secret configuration requires `plugins:write`,
while metadata requires `plugins:read`.

```go
token, err := pluginapi.ReadSecret("api-token")
if err != nil {
    // Handle an unavailable secret without printing its value.
    return
}
defer clear(token)
// Use token in backend memory. Do not log, return or persist it.
```

Plaintext access trusts the reviewed backend with the assigned secret. Piped does
not forward stored values directly to browser code, but a backend can deliberately
encode them into action results or files. Sandboxing and output masking cannot
prevent that. Clearing SDK/host buffers is best effort, not a guarantee of wiping
all runtime copies. Package authors must keep secrets out of results and files.

For ordinary persistent data, configure a separate private writable directory:

```dotenv
PIPED_PLUGIN_DATA_DIRECTORY=/var/lib/piped/plugin-data
```

The default is `/var/lib/piped/plugin-data`. An empty value disables storage;
an approved package declaring storage capabilities then prevents startup. Piped creates private 0700 directories
`<data-directory>/<plugin-id>/` and 0600 files. Keep the package directory separate
and read-only; Docker needs a separate writable persistent mount for plugin data.

The SDK exposes `ListFiles()`, `ReadFile(name)`, `WriteFile(name, data)`, and
`DeleteFile(name)`. Files contain arbitrary bytes. Storage is a flat namespace:
ASCII filenames of 1-128 characters, starting with a letter/digit and containing
only letters, digits, `.`, `_` and `-`. Directories, paths, links, devices and native
WASI filesystem access are unavailable. For example:

```go
if err := pluginapi.WriteFile("state.json", []byte(`{"cursor":42}`)); err != nil {
    return
}
state, err := pluginapi.ReadFile("state.json")
```

`storage:read` permits list/read; `storage:write` permits write/delete. Both require
fresh `plugins:invoke` caller authority. Limits are **1 GiB/file and 1 GiB of
committed contents/plugin**, with at most 256 files. One file can use the entire
quota. One GiB is 1,073,741,824 bytes. Atomic replacements discount the replaced
file's size, but staging can temporarily require another file's worth of disk space;
open readers keep replaced versions alive until closed.

Use `OpenFile(name)` for an `io.ReadCloser` with `Size()`, or `ReadFileTo(name,
destination)` to stream data out. `CreateFile(name)` returns an `io.Writer` with
`Commit()` and `Close()`; commit publishes an atomic replacement, while close
aborts unpublished data. `WriteFileFrom(name, source)` copies with bounded buffers
and commits only after the source completes successfully. `ReadFile`/`WriteFile`
remain convenience functions for byte slices that fit in the guest's memory;
use the streaming interfaces for large files. For example:

```go
writer, err := pluginapi.CreateFile("cache.bin")
if err != nil {
    return
}
defer writer.Close() // Discard unless Commit succeeds.
// Write bounded chunks, or use WriteFileFrom with an io.Reader.
if _, err := writer.Write(chunk); err != nil {
    return
}
if err := writer.Commit(); err != nil {
    return
}
```

The five-second action deadline, 64 MiB guest memory, 64 KiB JSON input and
256 KiB JSON output limits still apply. There are at most 32 JSON control calls,
two open streams and one staged writer per action. Binary file I/O uses at most
1 MiB/chunk, 65568 calls and 2 GiB of actual transferred bytes/action, enough for
one full-quota read and write without loading a file into memory. Every chunk
rechecks the package grant and caller authority. Streams are invocation-local;
action exit, failure or cancellation closes them and aborts uncommitted files.
The deadline still limits throughput on slower storage or expensive plugin code. Actions of storage-capable plugins
are serialized (concurrent calls return busy). Files are atomically replaced;
interrupted temporary replacements are cleaned at startup. Missing files and quota
failures use the generic host-operation error; writes are never automatically retried.
An error after replacement can mean the replacement happened; inspect before retrying.

For non-Go guests, host methods are `secrets.read` (`{"name":"api-token"}`),
`storage.list` (`{}`), `storage.read`/`storage.delete` (`{"name":"state.json"}`),
and `storage.write` (`{"name":"state.json","data":"BASE64_BYTES"}`). Secret/read
results are base64 JSON strings; lists contain `{name,size}` objects and mutations
return null. These inline read/write methods are bounded to 32 KiB; large files use
the streaming protocol below. The plugin namespace is derived from the running
package, never input.

For streams, `storage.open-read` and `storage.open-write` accept `{"name":"file"}`
and return `{"handle":N,"size":BYTES}` (file size for readers, remaining quota for
writers). Read controls require `storage:read`; write controls require
`storage:write`. `storage.close-read`, `storage.abort-write` and
`storage.commit-write` accept `{"handle":N}` and return null. Do not mix inline
mutations with a staged writer.

Import `piped_v1.file_io(i32 operation, i32 handle, i32 pointer, i32 length) -> i32`
for raw guest-memory transfers: operation 1 reads, operation 2 writes. Return values
are bytes transferred, zero for EOF/empty buffers, or -1 for denied/failed calls.
Lengths are bounded to 1 MiB. Invalid memory ranges are rejected before I/O. Handles
are accessible only in the invocation that opened them; a failed write cannot be
committed. JSON control and binary I/O budgets are independent.

Files are local, unencrypted state and must not contain secrets. Files and encrypted
secrets persist across restarts, approved updates, disabling and archive removal.
Plugin IDs identify this persistent state, so reusing an ID deliberately grants the
new approved package access to its retained state and declared secrets. Back up the
data directory alongside the database and its matching private encryption key.
Remove secrets explicitly through the configuration API and files through the SDK;
an operator may remove an uninstalled plugin's data directory while Piped is stopped.

## Predefined components

Piped renders these with its existing Vue controls and theme:

| Type | Fields |
| --- | --- |
| `text` | `label`; literal `text` or a top-level result `data` key |
| `table` | `label`, top-level array `data` key, `columns` with `key`/`label` |
| `button` | `label`, declared backend `action`; submits an empty object |
| `form` | `label`, declared `action`, `fields` with `id`/`label`/`type`/optional `required` |
| `action-status` | `label`, tracked `action`; host-owned outcome and timestamps above connection fields |
| `custom` | `label`, `document`, integer `height` from 120 to 1200 |

Every component has an `id`. Form field types are `text`, `number`, `checkbox`, and `select`;
the action input uses their field IDs. Results update the current view's data bindings.
Bindings are literal keys, not expressions or nested property paths. A form can
set `data` to a result key containing its saved field values. A `select` field
sets `options` to a result key containing `{value, label}` choices (at most 1000).
Only scalar field values and option labels are rendered; no expressions run.
Action results update their keys without clearing other bindings, so a sync status
does not remove credential choices or saved option values. Tables render at
most 1000 result rows. Local form drafts stay in memory and participate in Piped's
unsaved-change guard. Views do not run backend actions automatically when opened.

## Isolated custom elements

A custom document is a self-contained HTML fragment whose path must be
`ui/<view-id>-<component-id>.html`. Bundle compiled JavaScript/Vue and styles inline;
remote imports, dynamic compilation/eval and external assets are blocked by CSP. It can
render any layout inside its own rectangle, including alongside predefined components.
Use the supplied `--color-*` CSS variables to match the app's theme. Plugin code never
executes in Piped's Vue application or receives its DOM, cookies, bearer tokens or APIs.

The document runs in an iframe with `sandbox="allow-scripts"` and an opaque origin.
It also requires `connectionallowlist="()"` with native embedded enforcement.
Piped checks the reflected `connectionAllowlist` DOM property before fetching any
package HTML. The server independently requires an iframe fetch destination and
exactly one browser-generated `Sec-Required-Connection-Allowlist: ()` header before
returning code, then supplies the matching empty response allowlist. Script cannot
set the `Sec-` header. Missing, malformed, duplicate or weaker requirements are denied.
Direct URL access returns 403 and never delivers plugin HTML or JavaScript.

Browsers without this native enforcement show an unavailable notice for custom
components. Response-header support alone is insufficient, so this can include
current browsers which otherwise support the rest of Piped. Predefined controls,
mixed views' other components, and WASI actions remain usable. There is no browser
name/version allowlist, JavaScript network-API patching or unsafe override.

The HTTP response also enforces CSP sandboxing and denies camera, microphone,
location and clipboard permissions. Its CSP blocks fetch/WebSocket connections,
nested frames, external resources, forms and plugins; Piped's parent frame policy
restricts frame destinations to its own origin. No popups, top navigation,
downloads or same-origin access are granted.
The application's other documents retain their existing anti-framing/CSP protections.

The injected SDK exposes:

```javascript
const theme = await PipedPlugin.ready;
const data = await PipedPlugin.invoke('refresh', {});
await PipedPlugin.setDirty(true);  // Guard navigation while a custom form is dirty.
await PipedPlugin.setDirty(false); // Clear after saving or discarding.
```

After each iframe load, the parent sends a fresh challenge and checks the exact child
window, opaque origin, challenge, document path and per-instance token in the reply.
The instance token is placed only in the intended iframe URL fragment, so it is not
sent in HTTP requests or disclosed by the challenge. A replacement document cannot
gain a bridge merely by claiming the expected path. The document offers
its own MessagePort to the configured parent origin; authority is never transferred
through a wildcard window message. Theme data and action results use only that port.
Navigation revokes the previous port and cancels pending requests; document pagehide
also closes its SDK, including when cached for Back/Forward navigation.
Restoring a cached document requests a fresh load and rotates its instance token.

The bridge invokes only manifest-declared actions as the current user; it cannot fetch
arbitrary Piped routes. Requests are serialized, bounded and limited to 30 messages per
minute per frame, including across document reloads. Closing the view cancels them.
Theme data contains only palette tokens. Custom elements must report their dirty state.
The bridge never forwards cross-plugin requests, and opaque documents have no shared
browser storage. Browser messaging still lets cooperating scripts share data or their
own granted capabilities; sandboxing does not make reviewed custom code trustworthy.

Custom documents disable DNS prefetch and send `webrtc 'block'` in addition to the
mandatory native empty connection allowlist. The native policy covers explicit
outbound connections, including WebRTC, resource hints, workers and navigation; it
is inherited by local-scheme descendants. Unsupported browsers never receive code,
so ignored headers cannot silently weaken this boundary. CSP remains an additional
layer rather than a substitute for native network enforcement.

This isolates browser-initiated explicit network traffic; it is not an OS sandbox
or a guarantee against browser defects, side channels, malicious extensions, or a
user deliberately changing their browser's protections. Cooperating scripts can
still share their own data through browser messaging, as described above. The
bridge exposes only declared actions and never credentials or arbitrary app routes.

## Limits and failure behavior

- At most eight packages, 34 files/package, 8 MiB/archive, 12 MiB expanded/package,
  64 KiB/manifest, and 1 MiB/custom document. Symlinks and extraction paths are refused;
  archives are read in memory and never extracted onto the server filesystem.
- At most 16 views, 32 components/view, 32 actions, 16 fields/form and 12 columns/table.
- Wazero's interpreter runs at most four actions globally, each with a five-second
  deadline, 64 MiB linear memory, 64 KiB input and 256 KiB output. There is no ambient
  filesystem, environment, network, subprocess or server configuration access.
- Preflight bounds table sizes/growth to 32768 entries, functions/types to 8192,
  function bodies to 64 KiB, locals to 4096/function and 262144/module, globals to 256,
  imports to 64, and data segments to 65536. Debug/custom metadata is stripped before
  compilation. Wazero remains responsible for validating program correctness. WASM memory limits are
  not a total process-memory quota; package admission and global concurrency also bound work.
- Guest calls are limited to 512 active function frames per action, including
  module startup. This bounds interpreter stacks outside WASM linear memory.
- At most 32 JSON host calls/action, plus the bounded binary file-I/O budget above.
  Plugin grants and current session/key authority are
  both checked; service mutations recheck authority inside their transactions.
  Guest request and response memory ranges are checked before dispatching operations.
- Five runtime/protocol failures disable that package until Piped restarts. Expected
  application errors do not count. Shutdown cancels and joins in-flight guest work.
- Custom browser code is isolated from application authority; this is not a guarantee
  against every browser/runtime defect or browser resource exhaustion. Only install
  reviewed code, and grant the smallest capabilities it needs.

See [API.md](../API.md) for authenticated action routes. Development transports remain
separate from production, and custom documents are browser-session-only.

Native form fields may declare a `section` label (up to 100 bytes). Adjacent fields
with the same label share a fieldset and legend while retaining one form and its
existing action buttons. A table column may declare `warning`, naming a row key;
a nonempty scalar value produces an accessible warning triangle with that text as
its hover title. These values are rendered as text, never HTML.

A warning column may set `warning_emphasis: true` to show its warning prominently
with a larger red icon and emphasized cell text. It requires a `warning` binding.
The Proxmox preview uses this for unresolved addresses that will be skipped.

## Named configurations

Set `"configurations": true` to expose named, independent configurations through
the native Plugins page. This is available to third-party packages without private
hooks. One Default configuration retains existing settings; up to 32 configurations
are supported in total. Each inherits the same immutable manifest, archive fingerprint and grants.
Returned package metadata is detached from the approved runtime manifest.
No additional package approval is needed. Each has separate encrypted secrets,
private files, schedule, action reports, host ownership and failure isolation,
with the existing per-invocation sandbox and per-configuration storage quotas.
The global four-execution limit remains shared.

`GET /api/v1/plugins/{plugin}/configurations` lists the remaining configurations
(`plugins:read`). `POST` to that path with `{"name":"Lab"}` creates a configuration
(`plugins:write`). Returned `configuration_id` values select existing secrets,
connection-test, preview, action, document and report routes in place of `{plugin}`.
The manifest ID remains the approved package ID. `configuration_name` is display
metadata, never a storage path or permission source. Configuration IDs are generated
by the host and cannot be supplied by a guest.

`DELETE /api/v1/plugins/{plugin}/configurations/{configuration}` removes a
configuration. It requires `plugins:write` and every delegated capability scope
and refuses removal until all active invocations finish, including
overlapping actions from stateless plugins. Default remains permanent unless the manifest declares
shared sync controls (below). It clears encrypted secrets,
schedules and notification assignments atomically. Imported hosts, ownership rows
and private files remain for recovery; a fresh configuration cannot access them.
The browser and keyed development API expose the same operations under their own
authentication boundaries. Removing an archive disables all of its configurations;
reinstalling the same package restores retained configuration metadata and files.

Integrations with shared sync controls use server tabs and New server / Remove server
labels in the native UI. Every server, including Default, can be removed with its
confirmation-protected X. Default has no `configuration_id`; use the manifest ID
as `{configuration}` when deleting it. Removing Default clears its connection and last-sync
state while retaining the shared schedule and notification subscription. Its
removal persists across restarts. Removing the last server leaves New server
available; the approved package remains installed. For shared sync controls,
declare `"configuration_sync":"sync"`
(the action must be declared and tracked, with `schedule:write` and a connection).
`schedule.get/set` then use one package-wide schedule and only that action may be
scheduled. Its notification target and subscription version are shared, while each
configuration retains its own attempt, timing, outcome and delivery record. Other
tracked actions keep their separate options. Native forms invoking this action
sync all configurations with complete saved connections, with at most four requests
at a time. Each request keeps the ordinary per-action deadline and sandbox. A
server failure does not stop the remaining servers. Preview and configuration
saves remain scoped to the selected server. Direct action API calls still address
one configuration; callers can list `connection_configured` configurations and
invoke each one. Removing an added configuration does not change shared options.
