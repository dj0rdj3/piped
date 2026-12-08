# Official Proxmox plugin

A regular WASI plugin demonstrating predefined forms, credential selection,
encrypted connection secrets, bounded HTTPS requests, private file storage,
scheduled actions, and atomic host reconciliation. It is disabled by default and
uses no private Piped implementation APIs or native plugin hooks.

See the [Proxmox documentation page](https://dj0rdj3.github.io/piped/docs/official-plugins/proxmox/) for setup and usage.

## Build and approve

Run from the repository root:

```bash
mkdir -p bin/plugins/proxmox
CGO_ENABLED=0 GOOS=wasip1 GOARCH=wasm go build -buildvcs=false -trimpath -o bin/plugins/proxmox/backend.wasm ./bundled-plugins/proxmox
cp bundled-plugins/proxmox/package/manifest.json bin/plugins/proxmox/manifest.json
CGO_ENABLED=0 go run ./scripts/pack-plugin -directory bin/plugins/proxmox -output bin/plugins/proxmox.piped-plugin
```

The packer refuses to overwrite an existing archive. Review the source and manifest,
copy the archive to `PIPED_PLUGIN_DIRECTORY`, add the printed `proxmox@sha256`
approval to the private `.env`, and restart Piped. Each rebuilt archive requires
its own approval. `PIPED_PLUGIN_DATA_DIRECTORY` must be enabled.

## Connect and import

Open **Plugins > Proxmox**. Set **Address** to the HTTPS origin including
the port, for example `https://pve.example.com:8006`. Set **Token username** to
`USER@REALM!TOKEN_NAME` and **Token** to `TOKEN_SECRET`.
Blank unchanged fields use their saved values; pending removals are honored.
Connection changes are saved together with import options when you sync.
Connection values are encrypted and never included in plugin input or output.
HTTPS and certificate verification are enabled by default. For a self-signed
endpoint, explicitly clear **Verify server certificate** for this connection;
local DNS or a CA is optional. HTTPS remains encrypted, but the server's identity
is not verified and an impersonated endpoint could receive the API token.
Alternatively, configure `PIPED_PLUGIN_CA_FILE` with a trusted PEM CA and keep
verification enabled. Existing configured connections retain their approved policy.

Use a dedicated read-only Proxmox token with `VM.Audit` on `/vms` and
`Sys.Audit` on `/nodes`, propagated to their children. Both the user and a
privilege-separated token need those audit permissions. No write privileges
are needed. Keep visibility stable: a guest hidden from the
token is indistinguishable from a removed guest in the inventory response.

Settings are grouped into **Connection**, **Default host values**, **Filters**,
and **Sync**. Choose an SSH credential, username and optional tag/pool filters.
Leave **Sync automatically** unchecked for manual sync, or check it for automatic
sync. The initial username is `root`; the initial
interval is 15 minutes. Automatic sync is off until explicitly selected and saved.

Choose **Test connection and preview** after changing connection values, or
**Preview** otherwise. Testing runs before preview. Neither action saves drafts
or changes hosts, schedules, or last-sync status. Short guest names use the PVE node's first
DNS search domain. A single node's discovered domain fills the editable Domain
field; with multiple nodes, an empty field continues to use each node's domain.
Inventory, node domains and guest network data must share the same connection
origin; a concurrent change to another Proxmox address aborts the import.
Existing fully qualified guest names remain intact. To override the discovered
domain, edit Domain and preview again before importing.

Optionally choose **Notify on sync failure** to select an enabled target from
Piped's Notifications page. The default is **Disabled**. Saving requires
notification read/write permissions as well as plugin configuration permissions.

Review the preview and choose **Save and sync** to save the selected server's
connection, defaults and filters, save the shared sync options, and sync all
configured servers. When nothing has changed, the button reads **Sync** and uses
saved settings without saving again. Automatic sync uses saved settings.

The preview's **Status** column shows **Will import**, **Already exists - skipped**,
or **Skipped - no usable address**. Existing imports are recognised by their remote
IDs even after local renames, and occupied names are skipped. Matching is read-only;
sync rechecks current state transactionally. Statuses refresh after sync. If that
refresh fails after committed writes, rows show **Status unavailable** with a
warning to preview again, while the sync outcome remains unchanged.

Tags and pools accept comma-separated, case-sensitive names. A guest must match
one selected tag and one selected pool when both filters are populated. Empty
filters include all guests. VMs and CTs are included even when stopped; templates
are excluded. Proxmox semicolon-separated tags become Piped tags.

## Ownership and failure behavior

A guest is identified by its VM/CT type and VMID, independently of its name and
node. Renames and migrations preserve the Piped host ID. Sync creates new hosts
and leaves every existing host unchanged, including names, addresses, SSH settings,
tags, secrets and versions. Defaults apply only to newly created hosts. A name
already in use is skipped without adopting the matching host or blocking other
imports. Manual edits to an
imported host do not remove its ownership: remote deletion still deletes that host
by ID.

Only hosts created by this plugin for the same connection origin can be deleted.
A guest excluded by a filter is retained; a guest missing from a successfully read
inventory is deleted. Changing the connection origin starts a separate inventory
and leaves the old origin's hosts intact. Deleted hosts are removed from job
selections and exclusions in the same transaction. Jobs left without effective
hosts have their schedules paused and cannot run until targets return.
Invalid inventory and credential reference failures roll back the entire inventory transaction,
including search indexes and ownership records. If an acknowledgement is lost,
refresh hosts before retrying; durable guest mappings prevent duplicate imports.

All remote reads and validation finish before any host changes. A failed request,
invalid inventory, unsupported hostname/tag, missing credential, failed inventory write, or
exceeded sandbox limit fails the sync. The five-second action budget, 32 host-call
budget, 64 KiB request limit, and 128 KiB HTTPS response limit also apply; oversized
inventories are rejected rather than partially imported. Batched reads retain
those bounds; individual optional guest-agent/config failures do not abort a sync.
Proxmox is never modified.

Every selected guest's proposed hostname is checked from the Piped server before
preview and sync. A working DNS name is kept. When DNS fails, the plugin prefers
an IP from the QEMU guest agent, then static LXC `netN` or VM cloud-init `ipconfigN`
settings. It prefers IPv4 over IPv6 and excludes loopback, link-local, multicast,
and unspecified addresses. Guest-agent interfaces matching configured NICs take
priority over unrelated virtual networks. Stopped VMs can use static cloud-init
addresses; DHCP/auto config values are not IP addresses. If no usable IP is found, the guest stays in the preview with a prominent
address warning and is skipped during sync. A previously imported host remains
unchanged; skipped guests stay in the existence snapshot and cannot be deleted
merely because address discovery failed. For an IP fallback, a warning triangle beside the preview name explains which
original DNS record is missing or could not be checked, even when an IP is used.
Manual sync refreshes the preview and warnings too.

Guest-agent reads need `VM.GuestAgent.Audit`, included in the current `PVEAuditor`
role. Config reads need `VM.Audit`; node DNS reads need `Sys.Audit`. Agent access is
optional: stopped guests, disabled agents, missing privileges or unavailable agent
responses fall back to config. Custom cloud-init snippets and live DHCP addresses
without a guest agent are not inspected. A configured IP is not a reachability
check. DNS timeout/failure warnings are distinct from missing-record warnings.

Scheduled actions use the same WASI entry point and sandbox as manual actions.
Schedules persist without retaining a session or API key, are pinned to the exact
approved archive, skip missed intervals, and never retry a failed inventory action.
Re-save options after approving an updated archive. Disable automatic sync and save
to stop scheduling, or remove its archive approval and restart to disable execution.

## Source guide

- `package/manifest.json`: declared capabilities, connection paths, secret names,
  load action, native form/select controls, preview table, and sync action.
- `main.go`: the JSON command entry point and inventory logic. Its injected SDK
  call function keeps native tests independent of the WASI host.
- `tests/_go/bundled-plugins/proxmox`: contract tests, failure cases, and provider
  fixtures. `tests/_go/internal/plugins/integrations_test.go` also compiles and
  executes this actual example inside Piped's runtime against a local TLS fixture.

Proxmox endpoint contracts were checked against the upstream
[cluster inventory source](https://github.com/proxmox/pve-manager/blob/master/PVE/API2/Cluster.pm)
and [node DNS source](https://github.com/proxmox/pve-manager/blob/master/PVE/API2/Nodes.pm).

## Last sync and failure notifications

**Last sync**, above the connection fields, uses an inline summary such as
**Last sync: never** and shows the latest manual or automatic
attempt's completion time in your local time and its outcome on the same line.
Unfinished attempts show their start time instead. Successful outcomes are green
and failed outcomes are red. It
refreshes every ten seconds and after manual actions without resetting your form.
Sandbox traps and timeouts count as failures; an unfinished attempt after restart
is interrupted. This records attempts rather than retaining a history.

Notifications use the selected Piped target's existing template. `$job` is
`Proxmox sync`, `$host` is the configuration's saved HTTPS endpoint including its port, `$status` is `failed`, and `$output:1` is a fixed
safe message. Proxmox responses, guest inventory and credentials are never included.
Missing or invalid addresses use `Unconfigured endpoint`. Successful
syncs do not notify. Delivery results remain available in the action-report API and never change
sync results. There are no retries or restart replay; `unknown` means delivery
may have happened before shutdown. After approving a new archive, change an option
and choose **Save and sync** to renew its notifications and schedule. Restore the
original value and choose **Save and sync** again if needed. An unchanged form only
offers **Sync** and does not save configuration. See the [shared SDK contract](../../docs/PLUGINS.md#action-status-and-failure-notifications).

## Independent servers

Choose a server tab on the plugin page. **New server** creates another
named server with separate encrypted connection values, host defaults, filters
and last-sync status. Automatic sync, interval and failure-notification target are
shared. Both manual and automatic sync run all configured servers; Preview uses
the selected server. Incomplete connections are skipped. Each server runs in its
own bounded invocation, so one failed endpoint does not block other servers. Use one per independent server
or cluster; VM/CT IDs may overlap. Existing settings stay under **Default**.
There are at most 32 servers, each using the same approved archive and
sandbox limits. Guest names remain globally unique in Piped: occupied names are
skipped. The X beside a server tab confirms removal before clearing its connection, while retaining
imported hosts, private files and the shared sync options.
Default can also be removed. Removal persists across restarts; if no servers
remain, use **New server** to add one.
