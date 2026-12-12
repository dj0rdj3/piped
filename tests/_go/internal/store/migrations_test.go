package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMigrationHistoryRejectsCorruptionAcrossDrivers(t *testing.T) {
	for name, statement := range map[string]string{
		"gap":      "DELETE FROM schema_migrations WHERE version = 2",
		"zero":     "INSERT INTO schema_migrations(version, checksum) VALUES (0, 'invalid')",
		"negative": "INSERT INTO schema_migrations(version, checksum) VALUES (-1, 'invalid')",
		"future":   "INSERT INTO schema_migrations(version, checksum) VALUES (999, 'future')",
		"pending":  "UPDATE schema_migrations SET checksum = 'pending' WHERE version = 1",
		"tampered": "UPDATE schema_migrations SET checksum = 'tampered' WHERE version = 1",
	} {
		t.Run(name, func(t *testing.T) {
			db := openTest(t)
			ctx := context.Background()
			user, err := db.InitAdmin(ctx, "admin", "unchanged-hash")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.db.ExecContext(ctx, statement); err != nil {
				t.Fatal(err)
			}
			if err := db.migrate(ctx); err == nil {
				t.Fatal("corrupt history was accepted")
			}
			stored, err := db.UserByName(ctx, user.Username)
			if err != nil || stored != user {
				t.Fatalf("rejected migration changed existing account data: %v", err)
			}
		})
	}
}

func TestFailedMigrationPreservesTransactionalOrPendingHistory(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	var latest int
	if err := db.db.QueryRowContext(ctx, "SELECT MAX(version) FROM schema_migrations").Scan(&latest); err != nil {
		t.Fatal(err)
	}
	// Leave the final schema in place but remove its history record so its DDL
	// fails. Only nontransactional MySQL/MariaDB DDL may leave a pending marker.
	if _, err := db.db.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version = ?", latest); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.migrate(ctx); err == nil {
			t.Fatal("partially applied schema was accepted")
		}
		var checksum string
		err := db.db.QueryRowContext(ctx, "SELECT checksum FROM schema_migrations WHERE version = ?", latest).Scan(&checksum)
		if db.db.dialect == "mysql" || db.db.dialect == "mariadb" {
			if err != nil || checksum != "pending" {
				t.Fatalf("interrupted DDL was not marked pending: %q %v", checksum, err)
			}
		} else if err != sql.ErrNoRows {
			t.Fatalf("failed transactional migration committed history: %q %v", checksum, err)
		}
	}
}

func TestPublishedMigrationHistoryAndLegacySnapshotLayoutAreImmutable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "tests", "_go", "internal", "store", "fixtures", "beta7-schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != "c4b278da802f593965fe74bb8fbda0179811b02cd1da723267edff8545a6fb70" {
		t.Fatal("published migration fixture changed; preserve the reviewed beta7 baseline")
	}
	var published struct {
		Commit     string
		Migrations map[string]string
		Columns    map[string]string
	}
	if err := json.Unmarshal(raw, &published); err != nil {
		t.Fatal(err)
	}
	if published.Commit != "952513f4bd81d0184ba294e830a24dc45ecf25e9" || len(published.Migrations) != 104 {
		t.Fatal("historical fixture is not the published beta7 migration catalog")
	}
	for name, checksum := range published.Migrations {
		body, err := migrations.ReadFile(strings.TrimPrefix(name, "internal/store/"))
		if err != nil {
			t.Fatal("published migration removed", name, err)
		}
		if fmt.Sprintf("%x", sha256.Sum256(body)) != checksum {
			t.Fatal("published migration changed", name)
		}
	}
	if !reflect.DeepEqual(legacySnapshotColumns, published.Columns) {
		t.Fatal("legacy positional snapshot interpretation changed")
	}
	// New versioned migrations may add or alter tables. Their admission and
	// transactional behavior is exercised by the schema-evolution regressions.
}
