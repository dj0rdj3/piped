package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

type unreadableMigration struct{ fs.FS }

func (f unreadableMigration) Open(name string) (fs.File, error) {
	if strings.HasSuffix(name, ".sql") {
		return nil, errInjectedStorage
	}
	return f.FS.Open(name)
}
func (f unreadableMigration) ReadDir(name string) ([]fs.DirEntry, error) {
	return fs.ReadDir(f.FS, name)
}

func TestInvalidMigrationArtifactsCannotApplyPartialSchema(t *testing.T) {
	valid := fstest.MapFS{"migrations/sqlite/001_fixture.sql": {Data: []byte("CREATE TABLE fixture_records (id INTEGER PRIMARY KEY, value TEXT NOT NULL); INSERT INTO fixture_records VALUES (7,'preserved');")}}
	for _, tc := range []struct {
		name  string
		files fs.FS
		valid bool
	}{
		{"missing directory", fstest.MapFS{}, false},
		{"sequence gap", fstest.MapFS{"migrations/sqlite/002_fixture.sql": valid["migrations/sqlite/001_fixture.sql"]}, false},
		{"unreadable SQL", unreadableMigration{valid}, false},
		{"valid schema", valid, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "fixture.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			pool.SetMaxOpenConns(1)
			s := &Store{db: &database{DB: pool, dialect: "sqlite"}}
			before := snapshotRows(t, pool)
			tx, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			err = s.applyMigrationFiles(ctx, tx, tc.files)
			if err != nil {
				tx.Rollback()
			} else {
				err = tx.Commit()
			}
			if (err == nil) != tc.valid {
				t.Fatal("migration artifact validation changed its contract", tc.name, err)
			}
			if !tc.valid {
				if !reflect.DeepEqual(before, snapshotRows(t, pool)) {
					t.Fatal("failed migration changed schema or records")
				}
				return
			}
			var value string
			if err := pool.QueryRow("SELECT value FROM fixture_records WHERE id = 7").Scan(&value); err != nil || value != "preserved" {
				t.Fatal("valid artifact did not apply its expected schema and seed", err)
			}
		})
	}
}

func TestServerMigrationHistoryReadFailuresStopBeforeDDL(t *testing.T) {
	for _, phase := range []string{"history create", "invalid version type"} {
		t.Run(phase, func(t *testing.T) {
			p := &protocolFixture{response: func(q string) []driver.Value {
				if strings.HasPrefix(q, "SELECT COUNT(*) FROM information_schema.tables") {
					return []driver.Value{int64(0)}
				}
				if strings.Contains(q, "schema_migrations") {
					return []driver.Value{"invalid-version", "fixture-checksum"}
				}
				return []driver.Value{int64(1)}
			}}
			if phase == "history create" {
				p.failure = func(q string) error {
					if strings.HasPrefix(q, "CREATE TABLE IF NOT EXISTS schema_migrations") {
						return errInjectedStorage
					}
					return nil
				}
			}
			s := protocolStore(t, "postgres", p)
			if err := s.migrateServer(context.Background()); err == nil {
				t.Fatal("invalid migration history accepted")
			}
			for _, q := range p.calls {
				if strings.HasPrefix(q, "INSERT INTO schema_migrations") || strings.HasPrefix(q, "UPDATE schema_migrations") {
					t.Fatal("invalid history advanced migration watermark", q)
				}
			}
		})
	}
}
