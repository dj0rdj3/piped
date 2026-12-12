package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"piped/internal/auth"
)

type historicalSnapshotMetadata struct {
	Database         DatabaseVersion
	User             User
	DevelopmentKeyID string `json:"development_key_id"`
	PersonalKeyHash  string `json:"personal_key_hash"`
}

func legacySnapshotFixture(t *testing.T) ([]byte, historicalSnapshotMetadata) {
	t.Helper()
	directory := filepath.Join("..", "..", "tests", "_go", "internal", "recovery", "fixtures")
	metadata, err := os.ReadFile(filepath.Join(directory, "beta7.json"))
	if err != nil {
		t.Fatal(err)
	}
	var expected historicalSnapshotMetadata
	if err := json.Unmarshal(metadata, &expected); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(directory, "beta7-database.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, 1<<20))
	if err != nil {
		t.Fatal(err)
	}
	return data, expected
}

func TestHistoricalPositionalAndNamedSnapshotsSurviveAdditiveSchemaEvolution(t *testing.T) {
	legacy, expected := legacySnapshotFixture(t)
	if expected.Database.Format != 1 || ValidateSnapshotVersion(expected.Database) != nil {
		t.Fatal("historical beta7 snapshot version is not supported")
	}
	ctx := context.Background()
	baseline := openTest(t)
	if err := baseline.ImportSnapshot(ctx, bytes.NewReader(legacy), strings.Repeat("a", 64), nil); err != nil {
		t.Fatal(err)
	}
	var named bytes.Buffer
	if err := baseline.ExportSnapshot(ctx, &named, nil); err != nil {
		t.Fatal(err)
	}
	for name, input := range map[string][]byte{"beta7 positional": legacy, "named columns": named.Bytes()} {
		t.Run(name, func(t *testing.T) {
			target := openTest(t)
			applySnapshotEvolution(t, target)
			original := snapshotTables
			snapshotTables = append([]snapshotTable{}, original...)
			snapshotTables[0].columns += ",snapshot_preference"
			snapshotTables = append(snapshotTables, snapshotTable{"snapshot_feature", "id,value"})
			t.Cleanup(func() { snapshotTables = original })
			if err := target.ImportSnapshot(ctx, bytes.NewReader(input), strings.Repeat("b", 64), nil); err != nil {
				t.Fatal(err)
			}
			user, err := target.UserByName(ctx, "beta7-fixture")
			if err != nil || user.ID != expected.User.ID {
				t.Fatal("historical identity changed", user.ID, err)
			}
			if _, _, err := auth.New(target).Login(ctx, "beta7-fixture", "beta7-fixture-password"); err != nil {
				t.Fatal("historical password no longer works", err)
			}
			var preference string
			if err := target.db.QueryRowContext(ctx, "SELECT snapshot_preference FROM users WHERE id = ?", user.ID).Scan(&preference); err != nil || preference != "legacy-default" {
				t.Fatal("new column did not receive its migration default", preference, err)
			}
			var remaining int
			if err := target.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM api_keys WHERE id = ?", expected.DevelopmentKeyID).Scan(&remaining); err != nil || remaining != 0 {
				t.Fatal("historical development key survived restore", remaining, err)
			}
			if key, err := target.ResolveAPIKey(ctx, expected.PersonalKeyHash, time.Now().Unix()); err != nil || key.ID != expected.User.ID || key.APIKeyPurpose() != "production" {
				t.Fatal("personal key authority changed", err)
			}
			// This synthetic future feature has no application API yet. Its fixed
			// migration fixture verifies that new fields and tables also export.
			if _, err := target.db.ExecContext(ctx, "UPDATE users SET snapshot_preference = 'operator-choice' WHERE id = ?", user.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := target.db.ExecContext(ctx, "INSERT INTO snapshot_feature(id,value) VALUES(7,'kept-new-feature')"); err != nil {
				t.Fatal(err)
			}
			var updated bytes.Buffer
			if err := target.ExportSnapshot(ctx, &updated, nil); err != nil {
				t.Fatal(err)
			}
			restored := openTest(t)
			applySnapshotEvolution(t, restored)
			if err := restored.ImportSnapshot(ctx, bytes.NewReader(updated.Bytes()), strings.Repeat("c", 64), nil); err != nil {
				t.Fatal(err)
			}
			if err := restored.db.QueryRowContext(ctx, "SELECT snapshot_preference FROM users WHERE id = ?", user.ID).Scan(&preference); err != nil || preference != "operator-choice" {
				t.Fatal("new column was not preserved", preference, err)
			}
			var feature string
			if err := restored.db.QueryRowContext(ctx, "SELECT value FROM snapshot_feature WHERE id = 7").Scan(&feature); err != nil || feature != "kept-new-feature" {
				t.Fatal("new table was not preserved", feature, err)
			}
		})
	}
}

func applySnapshotEvolution(t *testing.T, db *Store) {
	t.Helper()
	definitions := fstest.MapFS{}
	if err := fs.WalkDir(migrations, "migrations", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			data, err := migrations.ReadFile(name)
			if err != nil {
				return err
			}
			definitions[name] = &fstest.MapFile{Data: data}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	dialect := db.db.dialect
	if dialect == "mariadb" {
		dialect = "mysql"
	}
	entries, err := fs.ReadDir(definitions, "migrations/"+dialect)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise real versioned DDL after the immutable published prefix.
	for index, statement := range []string{"ALTER TABLE users ADD COLUMN snapshot_preference VARCHAR(100) NOT NULL DEFAULT 'legacy-default';", "CREATE TABLE snapshot_feature (id INTEGER PRIMARY KEY, value TEXT NOT NULL);"} {
		name := fmt.Sprintf("migrations/%s/%03d_snapshot_evolution.sql", dialect, len(entries)+index+1)
		definitions[name] = &fstest.MapFile{Data: []byte(statement)}
	}
	ctx := context.Background()
	if db.db.dialect == "mysql" || db.db.dialect == "mariadb" {
		owner, err := db.AcquireExecutionOwner(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer owner.Close()
		if err := db.applyMigrationFiles(ctx, db.db, definitions); err != nil {
			t.Fatal(err)
		}
	} else {
		owner, err := db.AcquireExecutionOwner(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer owner.Close()
		tx, err := db.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := db.applyMigrationFiles(ctx, tx, definitions); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNamedSnapshotHeadersRejectAmbiguityAndUntrustedIdentifiersAtomically(t *testing.T) {
	for _, source := range []string{
		`{"table":"sessions","columns":["id"]}`,
		`{"table":"schema_migrations","columns":["version"]}`,
		`{"table":"users; DROP TABLE users","columns":["id"]}`,
		`{"table":"users","columns":["id); DELETE FROM users; --"]}`,
		`{"table":"users","columns":["id","id"]}`,
		`{"table":"list_state","columns":["version","version"]}`,
		`{"table":"users","columns":[]}`,
		`{"columns":["id"]}`,
		`{"table":"users","columns":["id"],"values":[]}`,
		`{"values":[{"type":"integer","text":"1"}]}`,
		"{\"table\":\"list_state\",\"columns\":[\"version\"]}\n{\"table\":\"list_state\",\"columns\":[\"version\"]}",
		"{\"table\":\"list_state\",\"values\":[{\"type\":\"integer\",\"text\":\"123\"}]}\n{\"table\":\"list_state\",\"columns\":[\"version\"]}",
		"{\"table\":\"list_state\",\"columns\":[\"version\"]}\n{\"table\":\"list_state\",\"values\":[{\"type\":\"integer\",\"text\":\"123\"}]}",
		"{\"table\":\"list_state\",\"columns\":[\"version\"]}\n{}",
	} {
		target := openTest(t)
		var before int64
		if err := target.db.QueryRow("SELECT version FROM list_state").Scan(&before); err != nil {
			t.Fatal(err)
		}
		if err := target.ImportSnapshot(context.Background(), strings.NewReader(source), strings.Repeat("d", 64), nil); err == nil {
			t.Fatal("malformed snapshot was accepted", source)
		}
		var after int64
		if err := target.db.QueryRow("SELECT version FROM list_state").Scan(&after); err != nil || after != before {
			t.Fatal("rejected layout changed target state", after, err)
		}
		if initialized, err := target.HasUsers(context.Background()); err != nil || initialized {
			t.Fatal("rejected layout left partial accounts", err)
		}
	}
}

func TestNamedSnapshotColumnsDetermineValuesRatherThanTheirPositions(t *testing.T) {
	target := openTest(t)
	source := `{"table":"users","columns":["username","id","password_hash","created_at"]}` + "\n" + `{"values":[{"type":"text","text":"ordered-fixture"},{"type":"integer","text":"17"},{"type":"text","text":"preserved-hash"},{"type":"integer","text":"1700000000"}]}`
	if err := target.ImportSnapshot(context.Background(), strings.NewReader(source), strings.Repeat("e", 64), nil); err != nil {
		t.Fatal(err)
	}
	user, err := target.UserByName(context.Background(), "ordered-fixture")
	if err != nil || user.ID != 17 || user.CreatedAt != 1700000000 || user.PasswordHash != "preserved-hash" {
		t.Fatal("column order changed account identity", user.ID, err)
	}
}

func TestLegacySnapshotRefusesAReaderThatCannotRepresentItsHistoricalFields(t *testing.T) {
	original := snapshotTables
	snapshotTables = append([]snapshotTable{}, original...)
	snapshotTables[0].columns = "id,username"
	t.Cleanup(func() { snapshotTables = original })
	layout := snapshotLayout{}
	if _, _, err := layout.selectRecord(snapshotRecord{Table: "users"}); err == nil {
		t.Fatal("legacy reader silently discarded historical fields")
	}
}
