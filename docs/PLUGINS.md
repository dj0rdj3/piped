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

Both settings default to empty: no packages are loaded or executed. Set only the
directory to inspect installed metadata on **Plugins** without executing code.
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
files cannot change an approved running plugin. No plugin state is stored in SQL.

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
- At most 32 host calls/action. Plugin grants and current session/key authority are
  both checked; service mutations recheck authority inside their transactions.
  Guest request and response memory ranges are checked before dispatching operations.
- Five runtime/protocol failures disable that package until Piped restarts. Expected
  application errors do not count. Shutdown cancels and joins in-flight guest work.
- Custom browser code is isolated from application authority; this is not a guarantee
  against every browser/runtime defect or browser resource exhaustion. Only install
  reviewed code, and grant the smallest capabilities it needs.

See [API.md](../API.md) for authenticated action routes. Development transports remain
separate from production, and custom documents are browser-session-only.
