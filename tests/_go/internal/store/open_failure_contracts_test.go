package store

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDatabaseOpenRejectsUnavailablePathsWithoutCreatingFallbackData(t *testing.T) {
	ctx := context.Background()
	t.Run("missing current directory", func(t *testing.T) {
		path := t.TempDir()
		t.Chdir(path)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if db, err := Open(ctx, "relative.db"); err == nil || db != nil {
			t.Fatal("unresolvable relative path accepted")
		}
	})
	t.Run("file parent", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "parent")
		if err := os.WriteFile(parent, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if db, err := Open(ctx, filepath.Join(parent, "db")); err == nil || db != nil {
			t.Fatal("non-directory parent accepted")
		}
	})
	t.Run("unsearchable directory", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "private")
		if err := os.Mkdir(path, 0600); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(path, 0700)
		if db, err := Open(ctx, filepath.Join(path, "db")); err == nil || db != nil {
			t.Fatal("unsearchable directory accepted")
		}
	})
	t.Run("unreadable database", func(t *testing.T) {
		directory := filepath.Join(t.TempDir(), "private")
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(directory, "db")
		if err := os.WriteFile(path, nil, 0000); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(path, 0600)
		if db, err := Open(ctx, path); !errors.Is(err, fs.ErrPermission) || db != nil {
			t.Fatal("unreadable database did not fail at its file-access boundary", err)
		}
	})
	t.Run("invalid database bytes", func(t *testing.T) {
		directory := filepath.Join(t.TempDir(), "private")
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(directory, "db")
		data := []byte("This is deliberately not a SQLite database.")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if db, err := Open(ctx, path); err == nil || db != nil {
			t.Fatal("corrupt database accepted")
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(data) {
			t.Fatal("failed open replaced database bytes", err)
		}
	})
}

func TestDatabaseOpenPreservesRecordsWhenInitializationFails(t *testing.T) {
	for _, scenario := range []string{"migration history", "host membership", "list metadata"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "data", "piped.db")
			db, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			user, err := db.InitAdmin(ctx, "admin", "fixture-hash")
			if err != nil {
				t.Fatal(err)
			}
			actor := actorFor(t, db, user, "fixture-session")
			if _, err := db.SaveHost(ctx, actor, Host{ID: "fixture", Name: "Fixture", Address: "127.0.0.1", Port: 22, Username: "fixture", Tags: []string{"ops"}}, []byte("ciphertext"), nil, true); err != nil {
				t.Fatal(err)
			}
			var queries []string
			switch scenario {
			case "migration history":
				queries = []string{"UPDATE schema_migrations SET checksum = 'damaged' WHERE version = 1"}
			case "host membership":
				queries = []string{"DELETE FROM list_state WHERE version = 2", "DROP TABLE host_tags"}
			case "list metadata":
				queries = []string{"DELETE FROM list_state WHERE version = 1", "DROP TABLE list_entries"}
			}
			for _, query := range queries {
				if _, err := db.db.ExecContext(ctx, query); err != nil {
					t.Fatal(err)
				}
			}
			before := snapshotRows(t, db.db.DB)
			db.Close()
			opened, err := Open(ctx, path)
			if err == nil || opened != nil {
				if opened != nil {
					opened.Close()
				}
				t.Fatal("incomplete initialization reported usable store")
			}
			pool, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			after := snapshotRows(t, pool)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("failed initialization changed existing records")
			}
			var hash string
			if err := pool.QueryRow("SELECT password_hash FROM users WHERE id = ?", user.ID).Scan(&hash); err != nil || hash != "fixture-hash" {
				t.Fatal("failed initialization changed administrator", err)
			}
		})
	}
}

func TestMissingRunOutputDoesNotCreateHistory(t *testing.T) {
	db, actor := archiveFixture(t)
	ctx := context.Background()
	if err := db.AppendOutput(ctx, "missing-run", "host", []byte("orphan")); !errors.Is(err, ErrNotFound) {
		t.Fatal("missing run accepted output", err)
	}
	if err := DeleteCompletedRun(ctx, db, actor, "missing-run"); !errors.Is(err, ErrNotFound) {
		t.Fatal("missing run deletion reported success", err)
	}
}
