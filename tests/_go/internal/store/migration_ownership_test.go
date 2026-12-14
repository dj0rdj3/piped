package store

import (
	"context"
	"errors"
	"testing"
)

func TestSchemaChangesRefuseActiveExecutionOwner(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	account, err := db.InitAdmin(ctx, "migration-owner", "preserved-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := db.AcquireExecutionOwner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	// Reconstruct the beta6 schema prefix only in this disposable fixture.
	previous := 32
	if db.db.dialect != "sqlite" {
		previous = 33
	}
	dropRetentionIndex := "DROP INDEX runs_retention"
	if db.db.dialect == "mysql" || db.db.dialect == "mariadb" {
		dropRetentionIndex += " ON runs"
	}
	// Simulate a newly opened beta6 database, before guard-table initialization.
	db.db.guarded = false
	for _, query := range []string{"DROP TABLE plugin_connection_trust", "DROP TABLE restore_state", dropRetentionIndex, "DROP TABLE update_guard", "ALTER TABLE jobs DROP COLUMN notification_policy"} {
		if _, err := db.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.db.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version > ?", previous); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); !errors.Is(err, ErrExecutionOwned) {
		t.Fatalf("schema migration ran while a server owned execution: %v", err)
	}
	var latest int
	if err := db.db.QueryRowContext(ctx, "SELECT MAX(version) FROM schema_migrations").Scan(&latest); err != nil || latest != previous {
		t.Fatalf("refused migration changed history: %d, %v", latest, err)
	}
	if err := owner.Check(ctx); err != nil {
		t.Fatal("refused migration disturbed the live owner", err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal("offline migration did not resume", err)
	}
	stored, err := db.UserByName(ctx, account.Username)
	if err != nil || stored != account {
		t.Fatal("migration changed the existing administrator", err)
	}
}
