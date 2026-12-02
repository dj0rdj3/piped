# Plugin API 1

Piped supports optional local plugins with a WASI backend, predefined UI components,
and custom isolated HTML/JavaScript views. No product plugins are bundled. Plugins
are installed by the deployment operator; browser uploads, registries and remote
installation are not supported.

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
An update requires reviewing and approving the new fingerprint.

Restart Piped after installing, updating, enabling or disabling packages. Remove an
approval to disable a plugin; remove its archive to uninstall it. An approved package
that is missing, malformed or has a mismatched fingerprint prevents startup. Installed
malformed archives also fail validation; move them out of the configured directory
before restarting. Running packages use an immutable in-memory snapshot, so changing
files cannot change an approved running plugin. Plugin-specific secrets and their
optimistic versions are stored in SQL; ordinary plugin files use a separate local
data directory.

For Docker, mount the directory read-only and use its container path in `.env`.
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
explicit requests, never automatically run, replayed or retried. Background services,
timers and scheduled plugin actions are not part of API 1.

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
host service and fresh transactional authorization. They never expose raw SQL,
private keys, encryption keys or another service's internals. Guest errors are generic.
No network capability is offered yet: future provider plugins will need a separately
reviewed connection interface. Do not assume arbitrary HTTP, SSH or shell access.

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
16 slots may be declared/configured per plugin, each containing 1-4096 UTF-8 bytes,
without NUL. Use **Plugins > Secrets** to configure, replace or remove values in a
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
| `custom` | `label`, `document`, integer `height` from 120 to 1200 |

Every component has an `id`. Form field types are `text`, `number`, and `checkbox`;
the action input uses their field IDs. Results update the current view's data bindings.
Bindings are literal keys, not expressions or nested property paths. Tables render at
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
