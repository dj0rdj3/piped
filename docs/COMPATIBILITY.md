# Compatibility and support

This page describes the compatibility promises for upgrades, backups, API clients, and plugins. Beta
behavior may still change, but upgrades must preserve existing records, supported deployment
methods, and documented security protections. Stable releases also follow the versioning promises
below.

See the [security policy](../SECURITY.md) for supported versions and how to report a vulnerability.
For upgrade and recovery instructions, see the [operations guide](OPERATIONS.md).

## If you use the API

The public API is `/api/v1`. Within a stable major version, existing integrations can rely on the
documented routes, required request fields, response meanings, permissions, pagination, and request
IDs used to retry operations safely. New endpoints and optional fields may be added, so clients
should ignore response fields they do not recognize.

A breaking change needs a new API version and instructions for moving to it. Security fixes may
reject unsafe input that an older release accepted; the release notes will explain any changes
clients need to make.

The browser's internal API can change between releases. The development API, MCP, and WebMCP tools
are also internal interfaces and are available only in development builds.

## If you use or write plugins

Plugins using API 1 can rely on the documented manifest format and SDK behavior. Breaking either
requires a new plugin API version.

An upgrade cannot give a plugin or its delegated API key more permissions. New capabilities need
your explicit approval, and a changed third-party archive needs approval again.

Official plugin updates preserve whether the plugin is enabled, along with its configuration,
secrets, files, schedules, and notification subscriptions. Piped updates only archives whose
contents match a verified official release; a matching plugin ID alone is not enough.

## Your configuration and database

Both native and Docker installations use settings in this order:

1. Explicit command-line options.
2. Supported process environment variables.
3. Values in the private `.env` file.
4. Built-in defaults.

Setting changes will be documented, and security settings will keep safe defaults. An upgrade will
not automatically move your database or replace its encryption key. SQLite, PostgreSQL, MariaDB, and
MySQL remain supported, with upgrade and recovery tests for each.

Database changes are recorded as migrations. Published migrations keep their original contents and
checksums; later changes add new migrations. Piped checks that history and refuses to open a
database with damaged, incomplete, or unsupported migration records.

You can install database schema changes from the UI. After stopping the app, Piped creates and
verifies an encrypted checkpoint of the database, configuration, and plugin files. The new version
applies its migrations while writes and scheduled work stay paused. The update commits only when
both the app and updater are ready.

If startup or readiness fails before the update commits, Piped restores the previous schema,
records, and plugin files, then restarts the previous version. Once writes resume after commitment,
automatic rollback cannot overwrite newer records. Keep your own encrypted exports for later
recovery. Never run an older executable against a newer database.

## Your backups

Backup and restore are command-line operations. `piped export FILE` includes the database, effective
configuration, encryption key, plugin archives and files, and the version information needed for
recovery.

Use `piped restore FILE` to restore a backup, or start a bare installation with
`piped --restore FILE`. Piped checks the archive's authenticity and contents before making the
restored installation available. It refuses to overwrite an existing installation.

The terminal asks which database to restore into. For a server database, it asks for a new
connection string (DSN) and hides your input. The archived server address is never silently reused.
Unattended restores can use an explicit private destination configuration file; see the operations
guide for the command.

A restore keeps record IDs, encrypted values, execution history, and personal API keys with their
existing permissions. Browser sessions and development keys are revoked, so you will need to sign in
again.

Backups from beta7 remain readable. New exports use database snapshot format 2, which names the
columns in each table; beta7's format 1 is read using its original column order. The encrypted
archive has its own separate format version.

Older backups are tested after database changes. New columns use current defaults, or `NULL` where
allowed. Data transformations need explicit restore support and tests with historical backups; a SQL
migration alone is insufficient. Unknown fields are rejected rather than silently discarded. Before
support for an old backup format is dropped, there must be a supported reader or a conversion
procedure.

## What to expect from updates

Before installing a release, Piped verifies that it came from this repository's release workflow and
that the downloads match the signed release manifest and checksum file. The manifest identifies the
version, source commit, database schema, binaries, plugin bundle, dependency inventory, and exact
container image.

If the signed proof is missing, the integrated update will not proceed. You would need to verify and
install that release manually. Allowing a self-signed certificate for a homelab plugin connection
does not change these release checks.

Native and Compose updates keep the previous version and recovery state until both the application
and updater are ready. This also applies to consecutive updates. With Compose, another update waits
until the temporary worker has been removed, even if the updater companion restarts during cleanup.

If storage runs low before restart, the application stays running while the updater cleans up the
prepared candidate. After successful cleanup, you can free space and retry without restarting Piped.
If cleanup fails, recovery state is retained and the updater reports what needs attention.

An update started by an older updater still follows that version's behavior until the new supervisor
or companion is running. New protections cannot change beta7's already-running code. The operations
guide explains the restart needed when upgrading an older native installation.
