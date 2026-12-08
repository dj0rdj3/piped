package store

import (
	"context"
	"io/fs"
	"testing"
	"testing/fstest"
)

func TestSnapshotVersionCannotBlessUnreadableDefinitionsOrUnknownHistory(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	version, err := db.DatabaseVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, definitions := range []fs.FS{fstest.MapFS{}, unreadableMigration{migrations}} {
		if _, err := db.databaseVersion(ctx, definitions); err == nil {
			t.Fatal("database version accepted unreadable reference definitions")
		}
		if _, err := validateSnapshotVersion(version, definitions); err == nil {
			t.Fatal("recovery accepted unreadable reference definitions")
		}
	}
	if _, err := db.db.ExecContext(ctx, "UPDATE schema_migrations SET checksum = 'damaged' WHERE version = 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DatabaseVersion(ctx); err == nil {
		t.Fatal("database version blessed damaged applied history")
	}
	var checksum string
	if err := db.db.QueryRowContext(ctx, "SELECT checksum FROM schema_migrations WHERE version = 1").Scan(&checksum); err != nil || checksum != "damaged" {
		t.Fatal("inspection silently rewrote damaged history", err)
	}
}
