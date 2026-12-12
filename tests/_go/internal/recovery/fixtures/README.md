# Historical recovery fixture

`beta7.piped-backup`, `beta7-database.jsonl.gz` and `beta7.json` were generated
with the unmodified application packages from published beta7 commit
`952513f4bd81d0184ba294e830a24dc45ecf25e9`. The extra generator command calls the
old configuration, authentication, domain, admission and recovery interfaces;
it does not write database records through SQL. Nothing executes SSH or sends a
notification. The passive plugin is structurally validated and remains unapproved.

The encrypted backup uses the synthetic passphrase
`beta7-fixture-recovery-passphrase`. Its synthetic account is `beta7-fixture`
with password `beta7-fixture-password`. Only token hashes appear in metadata;
the generated deployment key and encrypted private records stay inside the backup.

The generator source is `beta7-generator.go.fixture`. To regenerate for an explicit
fixture review, extract the exact commit into a private temporary directory,
copy that file to `cmd/historicalfixture/main.go`, and run the old module's
`go run ./cmd/historicalfixture INSTALLATION_DIRECTORY OUTPUT_DIRECTORY` with
`CGO_ENABLED=0`. Use fresh, empty directories and the normal bounded build caches.
Remove the extracted source and installation afterward. Review and update all
artifact and metadata digests together; normal tests never regenerate the fixture.

The tests pin metadata and artifact digests, validate published migration history,
restore into SQLite/PostgreSQL/MariaDB/MySQL, check private-record bindings through
application interfaces, and re-export with the current writer. The store tests also
exercise real additive DDL and prevent interpreting old positional rows using new
column positions. The fixture is historical evidence, not a current-source snapshot
renamed to an older release.
