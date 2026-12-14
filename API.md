# Production API

Use `/api/v1` on your normal Piped origin. The production API is available in both builds and
requires a personal API key. HTTPS is required for network deployments; plain HTTP is allowed only
on loopback. Cross-origin browser requests are rejected.

Software updates use browser-session endpoints, separate from the personal-key API.
`GET /api/update` returns the installed version, advertised official release, updater availability,
phase, and public message. `POST /api/update` accepts `{"version":"vMAJOR.MINOR.PATCH"}` for that
advertised release and returns `202 {"accepted":true}`. It requires the usual same-origin and
custom-header checks; personal and development keys cannot use either endpoint. If a reply is lost,
poll status rather than repeating the update request.

The `backing_up` phase creates and verifies an encrypted checkpoint before replacement. Migrations
run with writes and scheduled work paused. If the upgrade fails, Piped restores the checkpoint
before starting the previous version.

See the [stable compatibility policy](docs/COMPATIBILITY.md) for versioning promises.

## Keys and authentication

Sign in and open **API Keys**. Choose a name, scopes, and expiry, then confirm your current
password. Copy the `piped_key_...` token immediately; it is shown only once.

Expiry presets are **1h**, **1d**, **7d**, **30d**, **90d**, and **No expiration**. The default is
30d. A key with no expiration still becomes invalid when revoked, when its owner changes password,
or when the account is deleted. Its metadata uses `expires_at: 0`.

The session-authenticated creation request must explicitly supply `expires_in_hours: 0` for no
expiration. Positive lifetimes range from 1 to 2160 hours. Only owners can list and revoke their
keys. Revocation takes effect at subsequent authorization checks; password changes and account
deletion revoke all owned keys.

Send the token only in `Authorization: Bearer <key>`, never in a URL. Session cookies cannot
authenticate this API, and bearer keys cannot create, list, or revoke keys. Use a secret manager or
private environment variable for your client:

```bash
curl --fail-with-body \
  -H "Authorization: Bearer $PIPED_API_KEY" \
  https://piped.example.internal/api/v1/jobs
```

Avoid logging request headers or using verbose HTTP tracing with a real key. Only SHA-256 token
digests are stored. Key lists contain metadata, never token values. Internal `piped_dev_...` keys
are rejected by this API, including in development builds.

## Scopes

| Scope                                        | Permission                                                                                                 |
| -------------------------------------------- | ---------------------------------------------------------------------------------------------------------- |
| `users:read` / `users:write`                 | List / create, delete users, and change passwords.                                                         |
| `credentials:read` / `credentials:write`     | List public SSH credential metadata / generate, import, rename, delete credentials.                        |
| `hosts:read` / `hosts:write`                 | List / create, update, delete hosts.                                                                       |
| `jobs:read` / `jobs:write`                   | List definitions and preview cron / create, update, delete jobs.                                           |
| `notifications:read` / `notifications:write` | List webhook target metadata / create, update, delete targets.                                             |
| `runs:read` / `runs:write`                   | Read history and output / execute, send input, cancel, and approve host keys.                              |
| `plugins:read` / `plugins:invoke`            | List plugin metadata / invoke an approved action and its granted SDK operations.                           |
| `plugins:write` / `plugins:secrets`          | Configure plugin-specific secrets and schedules / permit SDK secret reads and protected HTTPS connections. |

Write scopes do not imply read scopes. Enabling or editing an enabled schedule also requires
`runs:write`; approving a host key also requires `hosts:write`. Job copying requires `jobs:read` as
well as `jobs:write`. Latest-run summaries require `runs:read`. `users:write` grants administrator
account changes; select it only when needed. Plugin host calls additionally require the
corresponding `hosts:read` or `hosts:write` scope and the package's explicit capability grant.
`plugins:invoke` grants neither.

## Plugins

`GET /api/v1/plugins/{plugin}/reports/{action}` requires `plugins:invoke`. For a manifest-tracked
action, it returns the last host-recorded outcome, start/finish Unix times, notification delivery
state, selected target ID and configuration version. It never invokes WASI or exposes notification
endpoints or secrets. The browser and keyed development APIs share this route under their respective
prefixes. See [action reports](docs/PLUGINS.md#action-status-and-failure-notifications).

`GET /api/v1/plugins/{plugin}/secrets` requires `plugins:read` and returns
`{"version":0,"secret_names":[],"verify_certificates":{}}`. `PUT` requires `plugins:write` and
accepts `{"version":0,"secrets":[{"name":"api-token","value":"NEW_VALUE"}]}`. Omitted names or
values preserve existing values. `{"name":"api-token","remove":true}` removes a value; it cannot
also include `value`. Only declared slots accept new values; retired slots may be removed. Duplicate
names and invalid values are rejected.

The optional `verify_certificates` object maps declared connection IDs to booleans. Omitted entries
preserve their current policy; absent saved policies verify by default. Disabling verification
requires the approved manifest exception. Changing policy also requires `plugins:secrets`, checked
inside the same transaction as the secrets and version. Stale versions return 409. Responses contain
metadata only, never secret values.

Browser `/api` and development `/api/development/v1` equivalents share these rules. There is no
transport route for reading plaintext; a declared backend SDK read requires both `plugins:invoke`
and `plugins:secrets`, plus `secrets:read` in the approved package. See the plugin API guide for
secret access and file quotas.

`POST /api/v1/plugins/{plugin}/connection-test` requires `plugins:invoke` and `plugins:secrets`,
plus a manifest `connection_test` action. It accepts the same
`{version,secrets,verify_certificates?}` shape as the secret editor, with at most 16 unique
connection slots. Current values override saved values only for this test; omitted values use an
atomic snapshot at the supplied version, and removals suppress fallback. Stale versions return 409.

Drafts stay in host memory, encrypted between broker requests, and never enter SQL, plugin action
input, secret reads, or file state. The sandbox permits only the declared HTTPS broker during
connection tests.

Success returns 204 with no body; failures use fixed public errors. Plugin output is discarded. The
declared test action cannot use the ordinary action endpoint. The browser and development endpoints
follow the same rules.

`POST /api/v1/plugins/{plugin}/actions/{action}/preview` runs a declared form `preview_action` with
`{input:{...},version,secrets:[...],verify_certificates?}`. It requires `plugins:invoke`, plus
`plugins:secrets` when connections are declared. Connection values use the same temporary versioned
snapshot as connection tests. Ordinary fields enter guest input; private connection values never do.
Only read SDK calls and the declared HTTPS broker are allowed; secret SDK reads, writes,
subscriptions, streaming writes and sync-report updates are denied. The response is the normal
public action result. A preview action cannot use the ordinary action endpoint or scheduler. The
browser and development endpoints follow the same rules.

`GET /api/v1/plugins` returns `{"plugins":[...]}` with each package's `manifest`, `sha256`,
`enabled` and `state` (`disabled`, `enabled`, or `failed`). No executable code, private files or
secrets are returned.

`POST /api/v1/plugins/{plugin}/actions/{action}` accepts `{"input":{...}}` and returns
`{"data":{...},"error":"optional plugin message"}`. The action must be declared in an approved,
enabled package. Expected plugin errors use the result's `error`; invalid input, missing/disabled
actions, authorization and runtime failures use ordinary HTTP errors. Inputs are at most 64 KiB,
output at most 256 KiB, with a five-second runtime deadline. Busy/failed runtimes return 503; do not
automatically retry actions, because a host mutation may already have committed.

The browser-session equivalents are `/api/plugins` and `/api/plugins/{plugin}/actions/{action}`. The
development API shares these routes under `/api/development/v1` when enabled, with its separate
development keys. The same action route exposes declared credential metadata, bounded origin-pinned
HTTPS GETs, atomic owned-host reconciliation, and persistent scheduled actions through the public
SDK. These are explicit capability grants; no native product plugin routes or ambient network access
are added. Optional view `load` actions use the same route and authorization. See
[docs/PLUGINS.md](docs/PLUGINS.md) for connection configuration, schedule delegation, ownership, and
resource limits.

Custom documents at `/api/plugins/{plugin}/views/{view}/{component}` require a browser session and
`Sec-Fetch-Dest: iframe`. Direct navigation and fetch requests return 403. Responses run only the
trusted renderer and SDK bridge under a fresh script nonce and opaque-origin CSP sandbox. Package
HTML stays encoded as data; its scripts run in a network-restricted worker and its DOM updates
pass the presentation allowlist. No experimental browser policy is required. No bearer counterpart
exists. Installation and approvals are deployment-only operations. See
[Plugin API 1](docs/PLUGINS.md) for the manifest, SDK, and isolation rules.

Plugin packages that declare `configurations` support `GET` and `POST`
`/plugins/{plugin}/configurations` and `DELETE` `/plugins/{plugin}/configurations/{configuration}`
under each authenticated API prefix. Creation accepts `{"name":"Lab"}` and returns a package with a
host-generated `configuration_id` and `configuration_name`. Use that ID on the existing plugin
secret, test, preview, action, document and report routes. The manifest retains its original
approved ID. List requires `plugins:read`; creation requires `plugins:write`; deletion also requires
the plugin's delegated scopes and refuses active execution. Packages declaring shared sync controls
also allow deleting Default; other packages keep it permanent. Default removal preserves shared sync
options and persists across restarts. See
[named configurations](docs/PLUGINS.md#named-configurations).

## Requests and responses

Send `Content-Type: application/json` with JSON object bodies. Unknown fields, `null`, arrays, and
scalar bodies are rejected. Use `{}` when a JSON operation has no fields. Bearer operations do not
need the browser CSRF header or a current-password field.

Collection responses wrap their arrays in `users`, `credentials`, `hosts`, `jobs`, or `runs`.
`GET /me` returns `user`, including personal `settings`. Create and update responses wrap the
resource in `user`, `credential`, `host`, or `job`. Rename, delete, password, and terminal-control
operations return HTTP 204. Starting a run returns `run` with HTTP 201.

Account, key, resource, and run timestamps are Unix seconds; schedule-preview `occurrences` are RFC
3339 strings with offsets and a separate `server_timezone`. Resource IDs are strings except numeric
user IDs.

Host/job edits and deletes require the current numeric `version`; stale versions return 409. Delete
requests for these resources use a JSON body with `version`.

Host deletion atomically removes its job selections and exclusions and advances affected job
versions. Jobs with no effective targets have their schedules paused; their definitions and admitted
run history remain. Empty existing jobs can be edited, but cannot run or have scheduling enabled
until they have effective targets. This cascade is part of `hosts:write`; it does not require or
grant arbitrary `jobs:write` access.

Passwords, private keys, passphrases, and job secret values are never returned.

## Endpoints

Paths below are relative to `/api/v1`. `{id}` is the resource ID. Run operations use `{run}` and
`{host}` from run metadata.

| Method         | Path                                      | Required scope                               |
| -------------- | ----------------------------------------- | -------------------------------------------- |
| GET            | `/me`                                     | Any valid personal key                       |
| GET / POST     | `/users`                                  | `users:read` / `users:write`                 |
| DELETE         | `/users/{id}`                             | `users:write`                                |
| POST           | `/users/{id}/password`                    | `users:write`                                |
| GET / POST     | `/credentials`                            | `credentials:read` / `credentials:write`     |
| PATCH / DELETE | `/credentials/{id}`                       | `credentials:write`                          |
| GET / POST     | `/hosts`                                  | `hosts:read` / `hosts:write`                 |
| PUT / DELETE   | `/hosts/{id}`                             | `hosts:write`                                |
| GET / POST     | `/notifications`                          | `notifications:read` / `notifications:write` |
| PUT / DELETE   | `/notifications/{id}`                     | `notifications:write`                        |
| GET / POST     | `/jobs`                                   | `jobs:read` / `jobs:write`                   |
| PUT / DELETE   | `/jobs/{id}`                              | `jobs:write`                                 |
| GET            | `/jobs/schedule-preview?cron=...`         | `jobs:read`                                  |
| POST           | `/jobs/{id}/run`                          | `runs:write`                                 |
| GET            | `/jobs/{id}/runs`                         | `runs:read`                                  |
| GET            | `/runs/{run}`                             | `runs:read`                                  |
| GET            | `/runs/{run}/hosts/{host}/output?after=0` | `runs:read`                                  |
| POST           | `/runs/{run}/hosts/{host}/input`          | `runs:write`                                 |
| POST           | `/runs/{run}/hosts/{host}/cancel`         | `runs:write`                                 |
| POST           | `/runs/{run}/hosts/{host}/host-key`       | `runs:write` + `hosts:write`                 |

Key management and WebSocket terminals use browser sessions and are not exposed here. Deleting saved
execution history is an internal development operation, unavailable through the production API.

### Request examples

Create a user: `{"username":"automation","password":"a-long-unique-password"}`. Change a user's
password: `{"password":"another-long-unique-password"}`. You cannot delete your own account or the
last administrator.

Generate an SSH credential: `{"name":"Deploy","mode":"generate"}`. Import instead with
`mode: "import"`, `private_key`, optional `public_key`, and optional `passphrase`. Rename with
`{"name":"New name"}`. Credential responses contain public metadata only.

Create a password-authenticated host:

```json
{
  "name": "Example host",
  "address": "server.example.internal",
  "port": 22,
  "username": "deploy",
  "password": "replace-with-a-secret",
  "run_as_sudo": false,
  "tags": ["linux"]
}
```

For key authentication, supply `credential_id` instead of `password`. On updates, omitting a
password preserves it; an empty `sudo_password` clears that secret. Disabling sudo removes its
password, and selecting a credential removes the host's SSH password. Use PUT with the full editable
settings and current `version`.

Create a job:

```json
{
  "name": "Check uptime",
  "script": "uptime",
  "host_ids": ["HOST_ID"],
  "host_tags": ["linux"],
  "excluded_host_ids": [],
  "execution_mode": "sequential",
  "stop_on_failure": true,
  "run_as_sudo": false,
  "schedule": { "enabled": false, "cron": "0 2 * * *" },
  "secrets": []
}
```

Targets combine ordered `host_ids` and `host_tags` (either may be empty). Each run resolves tags
against current host membership, includes each host once, and appends additional tag matches in
host-name/ID order after individual hosts. Tags match exactly; matching any selected tag is enough.
Runs snapshot their targets, so later tag changes affect only future runs. At most 1000 hosts may
resolve; no matches returns an error. `excluded_host_ids` excludes up to 1000 distinct existing
hosts from tag matches without clearing tags; new matching hosts still join future runs. Exclusions
cannot overlap `host_ids`. Omitted exclusions or `[]` clear them on save. Rechecking an excluded
host removes its exclusion. Host limits apply after exclusions.

`execution_mode` accepts `sequential` or `parallel`. Scripts are limited to 64 KiB UTF-8. Cron uses
five fields in the server timezone. Omit `schedule` or `secrets` on updates to preserve them. A
supplied secrets array replaces the list; entries have `name` and optional `value`, where an omitted
value preserves that named secret. An empty array removes all secrets. Copy using
`copy_from: {"id":"SOURCE_ID", "version":1}` in a creation request; secret copying happens on the
server.

Start a job with POST `/jobs/{id}/run` and `{"version":1,"request_id":"unique-reviewed-start"}`,
using the current job version. Approve a pending host key with
`{"fingerprint":"SHA256:...","accept":true}`, using the fingerprint from run metadata; deny it with
`accept:false`. Send terminal input with `{"data":"text\n"}`. Cancel a host with POST
`/runs/{run}/hosts/{host}/cancel`; no body is required.

Output responses contain `chunks` with an `id` and base64-encoded `data`. Pass the last chunk ID as
`after` to read forward. Use `tail=1` without `after` for the bounded recent tail and a `truncated`
flag.

To read backward, use `before=ID&offset=BYTES`. This reads the page before an immutable byte cursor,
including the first `offset` bytes of its boundary chunk when nonzero. Offsets range from 0 to 4096.
Do not combine `before` with `tail` or a nonzero `after`. Responses include `has_more`. Recent-tail
and backward pages are limited to 256 KiB or 4096 chunks, whichever comes first; remaining persisted
output stays accessible through cursors.

## Errors and limits

Errors are JSON: `{"error":"message"}`. A fixed host diagnostic may also appear as `code`, for
example `{"error":"plugin action failed or exceeded its limits","code":"plugin_action_timeout"}`.
Codes contain only lowercase letters, digits and underscores, with at most 64 characters. They
never contain guest output, secrets or underlying transport errors. Typical statuses: 400 invalid input, 401
missing/expired/revoked key, 403 missing scope or rejected origin/host, 404 missing resource, 409
conflicting version/state, 415 wrong content type, 429 rate limit, and 503 busy authentication work
or a timed-out request. JSON bodies have endpoint-specific limits and an overall 1 MiB bearer
request limit.

API requests have a 15-second processing budget. Deadline responses include `Retry-After: 2` and do
not invalidate the key. Re-read resource state before retrying a timed-out mutation, since its write
may already have committed.

Job starts require a `request_id` in the JSON body or `Idempotency-Key` header (1-128 ASCII
letters/digits or `-_.:`). If both are supplied they must match. Reuse the same identity and
reviewed job/version after an uncertain response to retrieve that user's previously accepted run
without starting scripts again. Rebinding an identity to another job/version returns 409; every
retry rechecks authorization. The identity is retained with run history and expires when that
history is purged. Generate a new identity for each intentionally new execution; do not retry
expired identities. Scheduling already identifies occurrences by job and minute and never replays
missed slots. These guarantees do not imply exactly-once remote SSH execution.

Bearer requests are limited to 120 per minute per client IP and per key. HTTP 429 includes
`Retry-After: 60`. Authentication attempts for browser key management retain the separate
login/password-confirmation limits. All API responses use `Cache-Control: no-store`. Keys,
ownership, expiry, and scopes are rechecked for authorized operations, including inside database
write transactions.

The internal development API is a separate transport at `/api/development/v1`, uses CLI-issued
development keys, and is compiled out of production along with MCP, WebMCP, and fixture-cleanup
handlers. See [DEV.md](DEV.md).

### Webhook notification targets

`GET /notifications` returns `targets`; POST/PUT return `target`. Create with:

```json
{
  "type": "webhook",
  "name": "Chat",
  "method": "POST",
  "content_type": "application/json",
  "body": "{\"text\":\"$job on $host: $status\\n$output:10\"}",
  "enabled": true,
  "default_enabled": true,
  "endpoint": {
    "url": "https://chat.example.internal/webhook/$token",
    "headers": { "Authorization": "Bearer $token" }
  },
  "secrets": [{ "name": "token", "value": "replace-with-secret" }]
}
```

Targets require an immutable `type` discriminator, currently `webhook`. Unsupported or omitted types
are rejected.

URL and header templates are stored unencrypted and returned under `endpoint`. PUT requires the
current `version`; omit `endpoint` to preserve it, or replace the whole URL/header map.
`secret_names` lists the named secrets; their encrypted values are never returned. Keep private
values in `secrets` and reference a secret named `token` as `$token` in the body, URL path or query,
or header values. Substitution is case-insensitive and runs once; `$$` emits a literal dollar. URL
secret values are escaped for their path/query component and cannot change the URL origin. Header
names are literal, and expanded values must pass HTTP header validation.

Omit `secrets` on edit to preserve the list. A supplied array replaces it: entries with `value`
create or replace a secret; entries without `value` preserve an existing name. An explicit `[]`
removes all secrets. Undefined references reject the entire update, including removal of a
referenced secret.

Use up to 16 secrets, each with a 1-64 character name (`[A-Za-z_][A-Za-z0-9_]*`) and a 1-4096 byte
UTF-8 value without null characters. `host`, `job`, `status`, and `output` are reserved in every
case.

Secret names differing only in case are duplicates. Built-ins also ignore case: `$HOST`, `$Job`, and
`$OUTPUT:10` behave like their lowercase spellings. Edits can preserve an existing secret using any
casing without changing its value. Existing stored spellings remain valid; pre-existing names
conflicting with a built-in or each other must be renamed/replaced or removed before that target can
send again.

DELETE takes `{"version": 1}`; assigned targets must be removed from jobs first.

`method` accepts POST, PUT, or GET. `content_type` accepts `application/json` or `text/plain`; GET
requires an empty plain-text body. Transport headers and Content-Type cannot be overridden. HTTPS
certificates are verified, redirects and ambient proxies are disabled, and HTTP(S) internal homelab
URLs are supported. Requests time out after ten seconds, with four concurrent deliveries.

JSON body templates must be valid JSON before expansion, with all variables inside strings and
outside escape sequences. Rendered bodies, including literal text, are limited to 1 MiB; invalid or
oversized bodies are never sent.

Job requests/responses include `notification_policy`: `always` (default) or
`non_success` (the "Notify only on fail" option). The latter suppresses successful
hosts and includes failed, cancelled, interrupted and skipped outcomes. Omission
preserves the policy on edit and inherits it on copy. Admission snapshots the policy.

Job requests/responses include `notification_target_ids` (at most 64). On creation, omission selects
enabled default targets; an explicit `[]` selects none. On edit, omission preserves the selection;
on duplication, omission copies the source selection. Changing defaults does not change saved jobs.
The selected enabled configurations are captured when the run is accepted, so later edits do not
redirect active runs.

One notification is sent when each host finishes: `$host` is the remote host name, `$job` the job
name, and `$status` is `succeeded`, `failed`, `interrupted`, or `cancelled`. `$output:N` selects the
last N lines (1-1000); `$output` selects the latest output, capped at 256 KiB. Only saved,
secret-masked output is used. `$$` emits a literal dollar. Substitutions occur once, and JSON
substitutions are escaped as string contents. Templates are limited to 64 KiB, rendered bodies to 1
MiB. Delivery runs independently of SSH execution. Failures are logged with sanitized errors,
without changing the job result. There are no automatic retries, durable queue, or restart replay;
shutdown cancels pending deliveries.

### Resource list pagination

Users, credentials, hosts, jobs, and notification lists accept optional `limit` (1-200), `cursor`
(the previous `page.next_cursor`), and `q` (case-insensitive search). Hosts also accept an exact
`tag` filter. Responses include `page: {total, matched, next_cursor}`; an empty cursor ends the
list. Host pages also include the full `tags` list. Omit `limit` for the complete list. Jobs search
includes effective host names when the key also has `hosts:read`. List reads can select up to 100
comma-separated `ids`; authorization and secret protection are unchanged.

`GET /api/health` checks HTTP availability. `GET /api/ready` returns 200 when Piped can run work, or
503 when execution ownership is lost, persistence needs retrying, local capacity is blocked, or
shutdown has started. A successful response contains a generic status and the running version,
without private details.

Authenticated `GET /api/runtime` and `GET /api/v1/runtime` require `runs:read`. They return
aggregate execution counts, pending persistence, local capacity, ownership-loss, and shutdown state.
A controller with a busy state lock is counted in `busy_runs` rather than delaying the snapshot; its
script and result counts are omitted. Development clients can read the same payload through
`get_runtime_status`.

## Personal settings

`PUT /settings` requires `users:write` and updates only the key owner's preferences. Send
`terminal_font` (`system`, `dejavu`, `liberation`, `menlo`, `consolas`, or `courier`), integer
`terminal_font_size` (10-32 px), and `accent_color` (`lime`, `emerald`, `sky`, `violet`, `rose`, or
`amber`). All fields are required. The response is
`{ "settings": { "accent_color": "lime", "terminal_font": "system", "terminal_font_size": 12 } }`.
New users default to lime and system monospace at 12 px. `GET /me` includes these values under
`user.settings`. Browser sessions use the same body at `PUT /api/settings` and receive preferences
at login and `GET /api/auth/me`; settings do not require current-password confirmation.
