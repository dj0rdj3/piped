package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/tests/testdatabase"
)

func TestDatabaseInspectionDoesNotCreateOrMigrateStorage(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "data", "piped.db")
	if _, err := InspectDatabaseVersion(ctx, Config{Path: path}); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("absent database inspection", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("inspection created storage", err)
	}
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	before, err := db.DatabaseVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Remove only the final history row in an isolated fixture. Inspection must
	// report pending work and leave it pending, unlike normal startup migration.
	last := before.Migrations[len(before.Migrations)-1].Version
	if _, err := db.db.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version = ?", last); err != nil {
		t.Fatal(err)
	}
	after, err := InspectDatabaseVersion(ctx, Config{Driver: "sqlite", Path: path})
	if err != nil || after.Pending != 1 || len(after.Migrations) != len(before.Migrations)-1 {
		t.Fatal("inspection migrated or misreported history", after, err)
	}
	var count int
	if err := db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version = ?", last).Scan(&count); err != nil || count != 0 {
		t.Fatal("inspection rewrote history", err)
	}
	if _, err := InspectDatabaseVersion(ctx, Config{Path: path, DSN: "should not be accepted"}); err == nil {
		t.Fatal("SQLite DSN ignored")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectDatabaseVersion(ctx, Config{Path: path}); err == nil {
		t.Fatal("public database inspected")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(path), "linked.db")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectDatabaseVersion(ctx, Config{Path: link}); err == nil {
		t.Fatal("symlink database inspected")
	}
	if err := os.Chmod(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectDatabaseVersion(ctx, Config{Path: path}); err == nil {
		t.Fatal("public database directory inspected")
	}
}

func TestServerInspectionValidatesExistingHistoryAndSanitizesConnectionFailures(t *testing.T) {
	ctx := context.Background()
	for _, settings := range []Config{
		{Driver: "unsupported"},
		{Driver: "postgres", DSN: "postgres://private-user:private-secret@%invalid"},
		{Driver: "mysql", DSN: "private-user:private-secret@invalid"},
		{Driver: "postgres", DSN: "postgres://private-user:private-secret@127.0.0.1:1/piped?sslmode=disable&connect_timeout=1"},
		{Driver: "mysql", DSN: "private-user:private-secret@tcp(127.0.0.1:1)/piped?timeout=1s"},
		{Driver: "mariadb", DSN: "private-user:private-secret@tcp(127.0.0.1:1)/piped?timeout=1s"},
	} {
		if _, err := InspectDatabaseVersion(ctx, settings); err == nil || strings.Contains(err.Error(), "private-") {
			t.Fatal("invalid inspection accepted or disclosed credentials", err)
		}
	}
	driver, dsn := testdatabase.Settings(t)
	if driver == "sqlite" {
		return
	}
	settings := Config{Driver: driver, DSN: dsn}
	db, err := OpenDatabase(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	version, err := InspectDatabaseVersion(ctx, settings)
	if err != nil || version.Driver != driver || version.Pending != 0 || len(version.Migrations) == 0 {
		t.Fatal("server history inspection", err)
	}
}

func TestDatabaseInspectionRejectsRelativePathsWithoutWorkingDirectory(t *testing.T) {
	directory := t.TempDir()
	t.Chdir(directory)
	if err := os.Remove(directory); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectDatabaseVersion(context.Background(), Config{Driver: "sqlite", Path: "must-not-create.db"}); err == nil {
		t.Fatal("relative inspection resolved without a working directory")
	}
}
