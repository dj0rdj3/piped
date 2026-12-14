package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"piped/tests/testdatabase"
)

func TestServerRestoreInitializationRejectsInvalidAndLocalTargets(t *testing.T) {
	ctx := context.Background()
	for _, operation := range []string{"", "short", strings.Repeat("g", 64)} {
		if db, err := OpenRestoreDatabase(ctx, Config{Driver: "postgres", DSN: "must-not-connect"}, operation); err == nil || db != nil {
			t.Fatal("invalid recovery identity reached a database", err)
		}
	}
	for _, driver := range []string{"", "sqlite", "unsupported"} {
		filename := filepath.Join(t.TempDir(), "must-not-create.db")
		if db, err := OpenRestoreDatabase(ctx, Config{Driver: driver, Path: filename}, strings.Repeat("a", 64)); err == nil || db != nil {
			t.Fatal("invalid server restore target accepted", driver, err)
		}
		if _, err := os.Stat(filename); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("rejected restore constructor created a local database", err)
		}
	}
}

func TestRestoreRejectsPopulatedServerBeforeApplyingAnyPendingMigration(t *testing.T) {
	driver, dsn := testdatabase.Settings(t)
	if driver == "sqlite" {
		t.Skip("server initialization matrix")
	}
	ctx := context.Background()
	settings := Config{Driver: driver, DSN: dsn}
	db, err := OpenDatabase(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	existing, err := db.InitAdmin(ctx, "existing-installation", "preserved password hash")
	if err != nil {
		t.Fatal(err)
	}
	version, err := db.DatabaseVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Recreate the immediately preceding schema in this disposable fixture.
	if _, err := db.db.ExecContext(ctx, "ALTER TABLE jobs DROP COLUMN notification_policy"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version = ?", version.Migrations[len(version.Migrations)-1].Version); err != nil {
		t.Fatal(err)
	}
	before, err := db.DatabaseVersion(ctx)
	if err != nil || before.Pending != 1 {
		t.Fatal("fixture did not retain one unapplied migration", err)
	}
	opened, err := OpenRestoreDatabase(ctx, settings, strings.Repeat("a", 64))
	if opened != nil {
		opened.Close()
	}
	if !errors.Is(err, ErrRestoreDestination) {
		t.Fatal("populated database was not rejected before startup", err)
	}
	after, err := db.DatabaseVersion(ctx)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("failed restore applied migrations to the existing installation", err)
	}
	user, err := db.UserByName(ctx, "existing-installation")
	if err != nil || user.ID != existing.ID || user.PasswordHash != "preserved password hash" {
		t.Fatal("failed restore changed existing records", err)
	}
}

func TestServerRestoreInitializationRecognizesOnlyItsOwnCommittedOperation(t *testing.T) {
	driver, dsn := testdatabase.Settings(t)
	if driver == "sqlite" {
		t.Skip("server initialization matrix")
	}
	ctx := context.Background()
	settings := Config{Driver: driver, DSN: dsn}
	operation := strings.Repeat("a", 64)
	db, err := OpenRestoreDatabase(ctx, settings, operation)
	if err != nil {
		t.Fatal("empty server database rejected", err)
	}
	defer db.Close()
	if _, err := db.InitAdmin(ctx, "committed-account", "original hash"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, "INSERT INTO restore_state(id,snapshot_id) VALUES(1, ?)", operation); err != nil {
		t.Fatal(err)
	}
	resumed, err := OpenRestoreDatabase(ctx, settings, operation)
	if err != nil {
		t.Fatal("matching committed restore could not resume", err)
	}
	resumed.Close()
	wrong, err := OpenRestoreDatabase(ctx, settings, strings.Repeat("b", 64))
	if wrong != nil {
		wrong.Close()
	}
	if !errors.Is(err, ErrRestoreDestination) {
		t.Fatal("another restore adopted existing committed data", err)
	}
}

func TestServerRestoreRejectsForeignTablesAndViewsWithoutChangingThem(t *testing.T) {
	for _, scenario := range []string{"foreign-table", "metadata-view"} {
		t.Run(scenario, func(t *testing.T) {
			driver, dsn := testdatabase.Settings(t)
			if driver == "sqlite" {
				t.Skip("server initialization matrix")
			}
			ctx := context.Background()
			settings := Config{Driver: driver, DSN: dsn}
			db, err := OpenDatabase(ctx, settings)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if scenario == "foreign-table" {
				_, err = db.db.ExecContext(ctx, "CREATE TABLE unrelated_records (id BIGINT)")
			} else {
				if _, err := db.db.ExecContext(ctx, "DROP TABLE list_state"); err != nil {
					t.Fatal(err)
				}
				_, err = db.db.ExecContext(ctx, "CREATE VIEW list_state AS SELECT 1 AS version")
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := db.DatabaseVersion(ctx)
			if err != nil {
				t.Fatal(err)
			}
			opened, err := OpenRestoreDatabase(ctx, settings, strings.Repeat("a", 64))
			if opened != nil {
				opened.Close()
			}
			if !errors.Is(err, ErrRestoreDestination) {
				t.Fatal("nonempty schema was accepted as a restore target", scenario, err)
			}
			after, err := db.DatabaseVersion(ctx)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("failed restore changed schema history", err)
			}
		})
	}
}
