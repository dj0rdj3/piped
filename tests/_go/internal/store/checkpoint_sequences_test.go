package store

import (
	"bytes"
	"context"
	"database/sql/driver"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"piped/tests/testdatabase"
)

func TestCheckpointSequenceNamesFromPostgresCatalogAreQuoted(t *testing.T) {
	// Valid catalog identifiers can contain spaces, case, quotes and SQL-like
	// text. They must remain one identifier rather than changing the query.
	p := &protocolFixture{}
	readIdentity := false
	p.response = func(query string) []driver.Value {
		switch {
		case strings.Contains(query, "information_schema.columns"):
			return []driver.Value{"users", "id", int64(1)}
		case strings.Contains(query, "FROM pg_class"):
			return []driver.Value{`Homelab "; DROP TABLE users;--`, `Users " identity`}
		case query == `SELECT last_value, is_called FROM "Homelab ""; DROP TABLE users;--"."Users "" identity"`:
			readIdentity = true
			return []driver.Value{int64(500), true}
		default:
			t.Error("unexpected catalog or identity query", query)
			return nil
		}
	}
	db := protocolStore(t, "postgres", p)
	sequences, err := db.checkpointSequences(context.Background(), db.db.DB, []snapshotTable{{name: "users", columns: "id"}})
	if err != nil || !readIdentity || !reflect.DeepEqual(sequences, []checkpointSequence{{Table: "users", Column: "id", Value: 500, Called: true}}) {
		t.Fatal("valid quoted catalog names lost the identity high watermark", sequences, readIdentity, err)
	}
}

func TestCheckpointIdentityInspectionPropagatesCatalogFailures(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres", "mysql", "mariadb"} {
		for _, scenario := range []string{"success", "inventory query", "inventory scan", "inventory iteration", "inventory close", "statistics reset", "sequence query", "sequence missing", "sequence scan", "sequence close", "value query", "value missing", "value scan", "value close"} {
			if scenario == "statistics reset" && dialect != "mysql" || strings.HasPrefix(scenario, "sequence ") && dialect != "postgres" || strings.HasPrefix(scenario, "value ") && dialect != "postgres" {
				continue
			}
			t.Run(dialect+"/"+scenario, func(t *testing.T) {
				phase := func(q string) string {
					switch {
					case strings.HasPrefix(q, "SET SESSION"):
						return "statistics reset"
					case strings.Contains(q, "FROM pg_class"):
						return "sequence"
					case strings.HasPrefix(q, "SELECT last_value"):
						return "value"
					default:
						return "inventory"
					}
				}
				reached := false
				p := &protocolFixture{}
				p.failure = func(q string) error {
					if scenario == phase(q)+" query" || scenario == "statistics reset" && phase(q) == scenario {
						reached = true
						return errInjectedStorage
					}
					return nil
				}
				p.response = func(q string) []driver.Value {
					if scenario == phase(q)+" missing" {
						reached = true
						return nil
					}
					if scenario == phase(q)+" scan" {
						reached = true
						return []driver.Value{true} // Missing required catalog fields.
					}
					switch phase(q) {
					case "sequence":
						return []driver.Value{"public", "users_id_seq"}
					case "value":
						return []driver.Value{int64(500), true}
					default:
						column := "id"
						if dialect == "sqlite" {
							column = ""
						}
						return []driver.Value{"users", column, int64(500)}
					}
				}
				p.rowFailure = func(q string, next bool) error {
					if scenario == phase(q)+" iteration" && next || scenario == phase(q)+" close" && !next {
						reached = true
						return errInjectedStorage
					}
					return nil
				}
				db := protocolStore(t, dialect, p)
				sequences, err := db.checkpointSequences(context.Background(), db.db.DB, []snapshotTable{{name: "users", columns: "id"}})
				if scenario == "success" {
					if err != nil || len(sequences) != 1 || sequences[0].Table != "users" || sequences[0].Value != 500 {
						t.Fatal("successful identity inspection lost its high watermark", sequences, err)
					}
				} else if !reached || err == nil || sequences != nil {
					t.Fatal("unreadable catalog was acknowledged as a complete identity inventory", reached, sequences, err)
				}
			})
		}
	}
}

func TestCheckpointIdentityRestoreStopsOnDatabaseFailure(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres", "mysql", "mariadb"} {
		boundaries := []string{"set"}
		if dialect == "sqlite" {
			boundaries = []string{"delete", "set"}
		}
		for _, boundary := range boundaries {
			t.Run(dialect+"/"+boundary, func(t *testing.T) {
				reached, subsequent := false, false
				p := &protocolFixture{}
				p.failure = func(query string) error {
					if reached {
						subsequent = true
					}
					if boundary == "delete" || !strings.HasPrefix(query, "DELETE") {
						reached = true
						return errInjectedStorage
					}
					return nil
				}
				db := protocolStore(t, dialect, p)
				header := checkpointSnapshotHeader{Sequences: []checkpointSequence{{Table: "users", Column: "id", Value: 501, Called: true}, {Table: "hosts", Column: "id", Value: 900, Called: true}}}
				err := db.restoreCheckpointSequences(context.Background(), db.db.DB, header)
				if !reached || subsequent || err != errInjectedStorage {
					t.Fatal("failed identity update was acknowledged or followed by another identity change", reached, subsequent, err)
				}
			})
		}
	}
}

func TestPostgresCheckpointRestoresInsideQuotedSearchPath(t *testing.T) {
	dialect, dsn := testdatabase.Settings(t)
	if dialect != "postgres" {
		t.Skip("PostgreSQL schema search path")
	}
	ctx := context.Background()
	pool, err := openPostgres(Config{Driver: dialect, DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// This literal deliberately exercises case, spaces and an embedded quote.
	if _, err := pool.ExecContext(ctx, `CREATE SCHEMA "Homelab ""Lab"`); err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Scheme != "postgres" && parsed.Scheme != "postgresql" {
		t.Fatal("PostgreSQL integration fixture must supply a URL DSN")
	}
	query := parsed.Query()
	query.Set("search_path", `"Homelab ""Lab"`)
	// PostgreSQL connection URIs use percent escapes, not HTML form '+' spaces.
	parsed.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	settings := Config{Driver: dialect, DSN: parsed.String()}
	selected, err := openPostgres(settings)
	if err != nil {
		t.Fatal(err)
	}
	defer selected.Close()
	var current, path string
	if err := selected.QueryRowContext(ctx, "SELECT COALESCE(current_schema(), ''), current_setting('search_path')").Scan(&current, &path); err != nil || current != `Homelab "Lab` {
		t.Fatal("integration fixture did not select its quoted schema", current, path, err)
	}
	db, err := OpenDatabase(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.InitAdmin(ctx, "quoted-schema-admin", "original hash"); err != nil {
		t.Fatal(err)
	}
	ctx, err = WithUpdateAuthority(ctx, strings.Repeat("17", 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `SELECT setval(pg_get_serial_sequence('users','id'),500,true)`); err != nil {
		t.Fatal(err)
	}
	snapshot := compressedCheckpoint(t, db, ctx)
	if _, err := db.db.ExecContext(ctx, "UPDATE users SET password_hash = 'candidate hash'"); err != nil {
		t.Fatal(err)
	}
	if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(snapshot)); err != nil {
		t.Fatal("quoted schema could not be restored", err)
	}
	if err := ReleaseUpdateGuard(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(context.Background(), "INSERT INTO users(username,password_hash,created_at) VALUES('next-schema-admin','next hash',1)"); err != nil {
		t.Fatal(err)
	}
	account, err := db.UserByName(context.Background(), "next-schema-admin")
	if err != nil {
		t.Fatal(err)
	}
	if account.ID != 501 {
		t.Fatal("quoted-schema rollback lost identity allocation", account.ID)
	}
	original, err := db.UserByName(context.Background(), "quoted-schema-admin")
	if err != nil || original.PasswordHash != "original hash" {
		t.Fatal("quoted-schema rollback lost original credentials", err)
	}
}
