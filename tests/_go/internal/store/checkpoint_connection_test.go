package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckpointSessionCannotRunBeforeBothLocksAndGuardValidation(t *testing.T) {
	for _, dialect := range []string{"postgres", "mysql", "mariadb"} {
		for _, scenario := range []string{"success", "connect", "migration lock", "migration unavailable", "execution lock", "execution unavailable", "guard", "action", "closed pool"} {
			if dialect == "postgres" && scenario == "migration unavailable" {
				continue // PostgreSQL's blocking advisory lock has no false result.
			}
			t.Run(dialect+"/"+scenario, func(t *testing.T) {
				p := &protocolFixture{}
				migration := func(q string) bool {
					return strings.Contains(q, "pg_advisory_lock(") || strings.Contains(q, ".piped.migrations")
				}
				execution := func(q string) bool {
					return strings.Contains(q, "pg_try_advisory_lock(") || strings.Contains(q, ".piped.execution")
				}
				p.failure = func(q string) error {
					if scenario == "connect" && q == "connect" || scenario == "migration lock" && migration(q) || scenario == "execution lock" && execution(q) || scenario == "guard" && strings.Contains(q, "update_guard") {
						return errInjectedStorage
					}
					return nil
				}
				p.response = func(q string) []driver.Value {
					if scenario == "migration unavailable" && migration(q) || scenario == "execution unavailable" && execution(q) {
						return []driver.Value{false}
					}
					return []driver.Value{true}
				}
				db := protocolStore(t, dialect, p)
				if scenario == "closed pool" {
					if err := db.db.DB.Close(); err != nil {
						t.Fatal(err)
					}
				}
				called := false
				err := db.checkpointConnection(context.Background(), func(*sql.Conn) error {
					called = true
					if scenario == "action" {
						return errInjectedStorage
					}
					return nil
				})
				if scenario == "success" {
					if err != nil || !called {
						t.Fatal("valid locked session did not run its operation", called, err)
					}
				} else if err == nil || called != (scenario == "action") {
					t.Fatal("checkpoint ran before acquiring and validating its session", called, err, p.calls)
				}
				if scenario != "connect" && scenario != "closed pool" && p.closes != 1 {
					t.Fatal("checkpoint returned a session holding recovery locks to the pool", p.closes, p.calls)
				}
			})
		}
	}
}

func TestCheckpointOpeningRefusesMissingOrUnsafeDestination(t *testing.T) {
	for _, settings := range []Config{
		{Path: filepath.Join(t.TempDir(), "absent.db")},
		{Driver: "sqlite", DSN: "unsupported SQLite DSN"},
		{Driver: "unknown"},
		{Driver: "postgres", DSN: "%invalid"},
	} {
		if db, err := openCheckpointStore(context.Background(), settings); err == nil || db != nil {
			if db != nil {
				db.Close()
			}
			t.Fatal("checkpoint opened an invalid or missing database", err)
		}
		if settings.Path != "" {
			if _, err := os.Lstat(settings.Path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("checkpoint access created its missing destination", err)
			}
		}
	}
}

func TestCheckpointOpeningRequiresDurabilityAndClosesFailedPools(t *testing.T) {
	for _, scenario := range []string{"connect", "durability query", "durability disabled", "success"} {
		t.Run(scenario, func(t *testing.T) {
			p := &protocolFixture{}
			p.failure = func(q string) error {
				if scenario == "connect" && q == "connect" || scenario == "durability query" && q == "SHOW fsync" {
					return errors.New("synthetic private DSN or server error")
				}
				return nil
			}
			p.response = func(q string) []driver.Value {
				if q != "SHOW fsync" {
					t.Error("checkpoint opening unexpectedly migrated or changed the database", q)
				}
				if scenario == "durability disabled" {
					return []driver.Value{"off"}
				}
				return []driver.Value{"on"}
			}
			original := postgresAdapter.open
			postgresAdapter.open = func(Config) (*sql.DB, error) { return sql.OpenDB(p), nil }
			defer func() { postgresAdapter.open = original }()
			db, err := openCheckpointStore(context.Background(), Config{Driver: "postgres", DSN: "isolated protocol fixture"})
			if scenario == "success" {
				if err != nil || db == nil {
					t.Fatal("durable database was refused", err)
				}
				db.Close()
			} else if err == nil || db != nil || strings.Contains(err.Error(), "synthetic private") {
				t.Fatal("failed database opening returned usable storage or disclosed server details", err)
			}
			if scenario != "connect" && p.closes != 1 {
				t.Fatal("database opening leaked its failed pool", p.closes)
			}
		})
	}
}

func TestCheckpointGuardReleaseRequiresWriterOrderingAndMatchingAuthority(t *testing.T) {
	for _, scenario := range []string{"success", "begin", "writer lock", "delete", "commit", "missing authority", "wrong authority"} {
		t.Run(scenario, func(t *testing.T) {
			digest := sha256.Sum256(bytes.Repeat([]byte{0xab}, 32))
			expectedHash := hex.EncodeToString(digest[:])
			ctx, err := WithUpdateAuthority(context.Background(), strings.Repeat("ab", 32))
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "missing authority" {
				ctx = context.Background()
			} else if scenario == "wrong authority" {
				ctx, err = WithUpdateAuthority(context.Background(), strings.Repeat("cd", 32))
				if err != nil {
					t.Fatal(err)
				}
			}
			p := &protocolFixture{}
			reached := false
			p.failure = func(query string) error {
				if scenario == query || scenario == "writer lock" && strings.Contains(query, "store_lock") || scenario == "delete" && strings.HasPrefix(query, "DELETE FROM update_guard") {
					reached = true
					return errInjectedStorage
				}
				return nil
			}
			p.response = func(query string) []driver.Value {
				if query == "SHOW fsync" {
					return []driver.Value{"on"}
				}
				return []driver.Value{int64(1)}
			}
			p.guardResponse = func(query string) []driver.Value {
				if strings.Contains(query, "COUNT(*)") {
					return []driver.Value{int64(1)}
				}
				return []driver.Value{expectedHash}
			}
			original := postgresAdapter.open
			postgresAdapter.open = func(Config) (*sql.DB, error) { return sql.OpenDB(p), nil }
			defer func() { postgresAdapter.open = original }()
			operationErr := ReleaseUpdateGuard(ctx, Config{Driver: "postgres", DSN: "isolated guard-release fixture"})
			if scenario == "success" {
				if operationErr != nil {
					t.Fatal("matching authority could not release its guard", operationErr)
				}
			} else if operationErr == nil || !reached && scenario != "missing authority" && scenario != "wrong authority" {
				t.Fatal("guard release crossed a failed prerequisite", reached, operationErr)
			}
			deletes, commits := 0, 0
			for _, query := range p.calls {
				if strings.HasPrefix(query, "DELETE FROM update_guard") {
					deletes++
				}
				if query == "commit" {
					commits++
				}
			}
			wantDeletes, wantCommits := 0, 0
			if scenario == "success" || scenario == "delete" || scenario == "commit" {
				wantDeletes = 1
			}
			if scenario == "success" || scenario == "commit" {
				wantCommits = 1
			}
			if deletes != wantDeletes || commits != wantCommits || p.closes != 1 {
				t.Fatal("guard release mutated before exclusion/authority or retained its pool", deletes, commits, p.closes, p.calls)
			}
		})
	}
}

func TestServerMigrationCannotPassAnotherUpdateGuard(t *testing.T) {
	for _, dialect := range []string{"postgres", "mysql", "mariadb"} {
		t.Run(dialect, func(t *testing.T) {
			p := &protocolFixture{guardResponse: func(query string) []driver.Value {
				if strings.Contains(query, "COUNT(*)") {
					return []driver.Value{int64(1)}
				}
				return []driver.Value{"another-operation"}
			}}
			db := protocolStore(t, dialect, p)
			if err := db.migrateServer(context.Background()); !errors.Is(err, ErrUpdateInProgress) {
				t.Fatal("migration crossed a different operation's persistent guard", err)
			}
			unlocked := false
			for _, query := range p.calls {
				if strings.Contains(query, "pg_advisory_unlock") || strings.Contains(query, "RELEASE_LOCK") {
					unlocked = true
				}
				if strings.HasPrefix(query, "CREATE ") || strings.HasPrefix(query, "ALTER ") || strings.HasPrefix(query, "DROP ") || strings.HasPrefix(query, "INSERT ") {
					t.Fatal("blocked migration changed schema or history", query)
				}
			}
			if !unlocked {
				t.Fatal("blocked migration retained its session lock")
			}
		})
	}
}

func TestServerMigrationPropagatesUnavailableHistoryBeforeDDL(t *testing.T) {
	for _, dialect := range []string{"postgres", "mysql", "mariadb"} {
		t.Run(dialect, func(t *testing.T) {
			reached := false
			p := &protocolFixture{failure: func(query string) error {
				if strings.Contains(query, "schema_migrations") {
					reached = true
					return errInjectedStorage
				}
				return nil
			}}
			db := protocolStore(t, dialect, p)
			if err := db.migrateServer(context.Background()); !reached || !errors.Is(err, errInjectedStorage) {
				t.Fatal("migration ignored unavailable source history", reached, err)
			}
			for _, query := range p.calls {
				if strings.Contains(query, ".piped.execution") || strings.Contains(query, "pg_try_advisory_lock") || strings.HasPrefix(query, "CREATE ") || strings.HasPrefix(query, "ALTER ") || strings.HasPrefix(query, "INSERT ") {
					t.Fatal("unreadable history acquired execution or changed schema", query)
				}
			}
		})
	}
}
