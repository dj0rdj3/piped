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

func TestCheckpointSizeInspectionReadsMetadataWithoutChangingRecords(t *testing.T) {
	ctx := context.Background()
	driver, dsn := testdatabase.Settings(t)
	settings := Config{Driver: driver, DSN: dsn, Path: filepath.Join(t.TempDir(), "data", "piped.db")}
	db, err := OpenDatabase(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.InitAdmin(ctx, "size-fixture", "unchanged password hash"); err != nil {
		t.Fatal(err)
	}
	before, err := db.DatabaseVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	size, err := InspectSnapshotSize(ctx, settings)
	if err != nil || size == 0 {
		t.Fatal("initialized schema has no storage size", size, err)
	}
	after, err := db.DatabaseVersion(ctx)
	if err != nil || after.Schema != before.Schema || len(after.Migrations) != len(before.Migrations) {
		t.Fatal("size inspection changed migrations", err)
	}
	if user, err := db.UserByName(ctx, "size-fixture"); err != nil || user.PasswordHash != "unchanged password hash" {
		t.Fatal("size inspection changed records", err)
	}
}

func TestSQLiteCheckpointSizeUsesReadOnlyFileMetadataIncludingActiveWAL(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(directory, "piped.db")
	if err := os.WriteFile(filename, make([]byte, 8192), 0600); err != nil {
		t.Fatal(err)
	}
	settings := Config{Driver: "sqlite", Path: filename}
	if size, err := InspectSnapshotSize(context.Background(), settings); err != nil || size != 8192 {
		t.Fatal("database file allocation was not included", size, err)
	}
	if err := os.WriteFile(filename+"-wal", make([]byte, 4096), 0600); err != nil {
		t.Fatal(err)
	}
	if size, err := InspectSnapshotSize(context.Background(), settings); err != nil || size != 12288 {
		t.Fatal("uncheckpointed WAL allocation was not included", size, err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 2 {
		t.Fatal("metadata-only estimate opened SQLite or created sidecars", err)
	}
	for _, scenario := range []string{"public", "symlink", "directory"} {
		t.Run(scenario, func(t *testing.T) {
			if err := os.RemoveAll(filename + "-wal"); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "public":
				if err := os.WriteFile(filename+"-wal", nil, 0644); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(filename, filename+"-wal"); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(filename+"-wal", 0700); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := InspectSnapshotSize(context.Background(), settings); err == nil {
				t.Fatal("unsafe WAL metadata accepted")
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := InspectSnapshotSize(ctx, settings); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled metadata inspection continued", err)
	}
}

func TestCheckpointSizeInspectionDoesNotCreateStorageOrDiscloseDSNs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "piped.db")
	for _, settings := range []Config{{Path: path}, {Driver: "postgres", DSN: "postgres://private-user:private-secret@127.0.0.1:1/piped?connect_timeout=1"}, {Driver: "mysql", DSN: "private-user:private-secret@invalid"}, {Driver: "invalid"}} {
		if _, err := InspectSnapshotSize(context.Background(), settings); err == nil || strings.Contains(err.Error(), "private-") {
			t.Fatal("invalid estimate succeeded or exposed connection settings", err)
		}
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("size inspection created storage")
	}
}
