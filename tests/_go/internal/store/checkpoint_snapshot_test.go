package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"piped/tests/testdatabase"
)

func checkpointFixture(t *testing.T) (*Store, Config, context.Context) {
	t.Helper()
	driver, dsn := testdatabase.Settings(t)
	settings := Config{Driver: driver, DSN: dsn, Path: filepath.Join(t.TempDir(), "data", "checkpoint.db")}
	db, err := OpenDatabase(context.Background(), settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	user, err := db.InitAdmin(context.Background(), "checkpoint-admin", "original-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	actorFor(t, db, user, "synthetic-checkpoint-session")
	ctx, err := WithUpdateAuthority(context.Background(), strings.Repeat("17", 32))
	if err != nil {
		t.Fatal(err)
	}
	return db, settings, ctx
}

func TestUpdateCheckpointCapturesOriginalSessionsAndHoldsDatabaseOwnership(t *testing.T) {
	db, settings, ctx := checkpointFixture(t)
	var snapshot bytes.Buffer
	filesCaptured := false
	if err := db.ExportUpdateSnapshot(ctx, &snapshot, func(version DatabaseVersion) error {
		if version.Pending != 0 || len(version.Migrations) == 0 {
			t.Fatal("checkpoint did not bind its complete source schema", version)
		}
		filesCaptured = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !filesCaptured {
		t.Fatal("file snapshot callback was skipped")
	}
	decoder := json.NewDecoder(&snapshot)
	var header checkpointSnapshotHeader
	if err := decoder.Decode(&header); err != nil || header.Format != 1 || header.Database.Driver != db.db.dialect {
		t.Fatal("checkpoint header did not identify the original database", header, err)
	}
	names := []string{}
	sessionsRetained := false
	current := ""
	for {
		var record snapshotRecord
		err := decoder.Decode(&record)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if record.Table != "" {
			current = record.Table
			names = append(names, current)
		}
		if current == "sessions" {
			for _, value := range record.Values {
				sessionsRetained = sessionsRetained || value.Text == "synthetic-checkpoint-session"
			}
		}
	}
	if !sessionsRetained || !slices.Contains(names, "schema_migrations") || !slices.Contains(names, "execution_ownership") || slices.Contains(names, "update_guard") {
		t.Fatal("rollback checkpoint lost original state or copied its live guard", names, sessionsRetained)
	}
	if _, err := db.InitAdmin(context.Background(), "unexpected", "hash"); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatal("published checkpoint released write exclusion", err)
	}
	if active, err := db.UpdateGuardActive(ctx); err != nil || !active {
		t.Fatal("candidate could not observe the still-active write guard", active, err)
	}
	owner, err := db.AcquireExecutionOwner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := ReleaseUpdateGuard(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if active, err := db.UpdateGuardActive(ctx); err != nil || active {
		t.Fatal("committed guard was not released while the candidate owned execution", active, err)
	}
	if err := db.migrate(context.Background()); err != nil {
		t.Fatal("completed checkpoint prevented ordinary database access", err)
	}
}

func TestFailedUpdateCheckpointNeverPublishesOwnershipOrSuccess(t *testing.T) {
	for _, scenario := range []string{"file failure", "writer failure", "missing authority", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			db, _, ctx := checkpointFixture(t)
			var output io.Writer = &bytes.Buffer{}
			failure := errors.New("private checkpoint fixture failure")
			capture := func(DatabaseVersion) error { return nil }
			switch scenario {
			case "file failure":
				capture = func(DatabaseVersion) error { return failure }
			case "writer failure":
				output = checkpointFailingWriter{failure}
			case "missing authority":
				ctx = context.Background()
			case "cancelled":
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelled
			}
			if err := db.ExportUpdateSnapshot(ctx, output, capture); err == nil {
				t.Fatal("failed checkpoint was acknowledged")
			}
			if err := db.migrate(context.Background()); err != nil {
				t.Fatal("unpublished checkpoint retained a database guard", err)
			}
		})
	}
}

type checkpointFailingWriter struct{ err error }

func (writer checkpointFailingWriter) Write([]byte) (int, error) { return 0, writer.err }

func TestCheckpointMigrationCatalogRejectsUnrepresentableNames(t *testing.T) {
	for _, body := range []string{`CREATE TABLE "quoted name" (id INTEGER);`, `CREATE TABLE MixedCase (id INTEGER);`} {
		files := fstest.MapFS{"migrations/sqlite/001_fixture.sql": {Data: []byte(body)}}
		if _, err := checkpointTableNames(files, "sqlite"); err == nil {
			t.Fatal("checkpoint silently omitted an application table", body)
		}
	}
	files := checkpointMigrationFiles{FS: migrations, directory: "migrations/sqlite", count: 0}
	if _, err := files.ReadDir("migrations/sqlite"); err == nil {
		t.Fatal("empty migration prefix accepted")
	}
	files.count = 1
	entries, err := files.ReadDir("migrations/sqlite")
	if err != nil || len(entries) != 1 {
		t.Fatal("checkpoint did not select its original schema prefix", len(entries), err)
	}
	untouched, err := files.ReadDir("migrations/postgres")
	if err != nil || len(untouched) < 2 {
		t.Fatal("checkpoint prefix selection changed a different database's migration directory", len(untouched), err)
	}
}

func TestUpdateCheckpointRefusesIncompleteSourceMigrationHistory(t *testing.T) {
	db, _, ctx := checkpointFixture(t)
	var latest int
	if err := db.db.QueryRowContext(ctx, "SELECT MAX(version) FROM schema_migrations").Scan(&latest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version = ?", latest); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	filesCaptured := false
	operationErr := db.ExportUpdateSnapshot(ctx, &output, func(DatabaseVersion) error {
		filesCaptured = true
		return nil
	})
	if operationErr == nil || !strings.Contains(operationErr.Error(), "complete migration history") || output.Len() != 0 || filesCaptured {
		t.Fatal("backup acknowledged incomplete source migration metadata", operationErr, output.Len(), filesCaptured)
	}
	if active, err := db.UpdateGuardActive(ctx); err != nil || active {
		t.Fatal("rejected source history left the unchanged application fenced", active, err)
	}
	version, err := db.DatabaseVersion(ctx)
	if err != nil || version.Pending != 1 {
		t.Fatal("failed backup applied or changed source migration history", version.Pending, err)
	}
}
