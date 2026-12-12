package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestLogicalSnapshotRoundTripAndTransactionalFailure(t *testing.T) {
	ctx := context.Background()
	source := openTest(t)
	user, err := source.InitAdmin(ctx, "recovery-admin", "original password hash")
	if err != nil {
		t.Fatal(err)
	}
	actorFor(t, source, user, "session-not-exported")
	var snapshot bytes.Buffer
	included := false
	if err := source.ExportSnapshot(ctx, &snapshot, func() error { included = true; return nil }); err != nil || !included {
		t.Fatal("snapshot did not include files under ownership", err)
	}
	if bytes.Contains(snapshot.Bytes(), []byte("session-not-exported")) {
		t.Fatal("browser sessions exported")
	}
	version, err := source.DatabaseVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateSnapshotVersion(version); err != nil {
		t.Fatal(err)
	}
	target := openTest(t)
	digest := sha256.Sum256(snapshot.Bytes())
	id := hex.EncodeToString(digest[:])
	failure := errors.New("publication failed")
	if err := target.ImportSnapshot(ctx, bytes.NewReader(snapshot.Bytes()), id, func() error { return failure }); !errors.Is(err, failure) {
		t.Fatal("publication failure committed database", err)
	}
	if initialized, err := target.HasUsers(ctx); err != nil || initialized {
		t.Fatal("failed restore left partial users", err)
	}
	if err := target.ImportSnapshot(ctx, bytes.NewReader(snapshot.Bytes()), id, nil); err != nil {
		t.Fatal(err)
	}
	restored, err := target.UserByName(ctx, "recovery-admin")
	if err != nil || restored.ID != user.ID || restored.PasswordHash != "original password hash" {
		t.Fatal("restored user changed", err)
	}
	if actual, err := target.RestoredSnapshot(ctx); err != nil || actual != id {
		t.Fatal("commit identity not durable", actual, err)
	}
	if err := target.ImportSnapshot(ctx, bytes.NewReader(snapshot.Bytes()), id, nil); err == nil {
		t.Fatal("populated database overwritten")
	}
	if err := target.ImportSnapshot(ctx, strings.NewReader(""), "invalid", nil); err == nil {
		t.Fatal("invalid restore identity accepted")
	}
	if err := source.ExportSnapshot(ctx, &snapshot, func() error { return failure }); !errors.Is(err, failure) {
		t.Fatal("file failure swallowed", err)
	}
	if err := source.ExportSnapshot(ctx, brokenSnapshotWriter{}, nil); !errors.Is(err, failureSnapshotWrite) {
		t.Fatal("export I/O failure swallowed", err)
	}
	for _, change := range []func(*DatabaseVersion){
		func(v *DatabaseVersion) { v.Pending = 1 }, func(v *DatabaseVersion) { v.Pending = -1 },
		func(v *DatabaseVersion) { v.Format = 999 }, func(v *DatabaseVersion) { v.Driver = "unsupported" }, func(v *DatabaseVersion) { v.Schema = "invalid" }, func(v *DatabaseVersion) { v.Migrations = nil }, func(v *DatabaseVersion) { v.Migrations = append(v.Migrations, MigrationVersion{Version: 999}) }, func(v *DatabaseVersion) { v.Migrations[0].Checksum = "pending" }, func(v *DatabaseVersion) { v.Migrations[0].Version = 2 },
	} {
		copy := version
		copy.Migrations = append([]MigrationVersion{}, version.Migrations...)
		change(&copy)
		if err := ValidateSnapshotVersion(copy); err == nil {
			t.Fatal("unknown migration history accepted", copy)
		}
	}
}

var failureSnapshotWrite = errors.New("snapshot output failed")

type brokenSnapshotWriter struct{}

func (brokenSnapshotWriter) Write([]byte) (int, error) { return 0, failureSnapshotWrite }

func TestLogicalSnapshotRejectsUnknownTablesTypesWidthsAndMalformedRows(t *testing.T) {
	id := strings.Repeat("a", 64)
	for _, record := range []snapshotRecord{{Table: "users; DROP TABLE users", Values: nil}, {Table: "users", Values: nil}, {Table: "list_state", Values: []snapshotValue{{Type: "arbitrary"}}}, {Table: "list_state", Values: []snapshotValue{{Type: "integer", Text: "not a number"}}}} {
		target := openTest(t)
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := target.ImportSnapshot(context.Background(), bytes.NewReader(data), id, nil); err == nil {
			t.Fatal("unsafe snapshot accepted", record)
		}
	}
	target := openTest(t)
	if err := target.ImportSnapshot(context.Background(), strings.NewReader("{broken"), id, nil); err == nil {
		t.Fatal("malformed input accepted")
	}
}

func TestSnapshotCatalogAccountsForEveryPersistedTable(t *testing.T) {
	db := openTest(t)
	query := "SELECT name FROM sqlite_schema WHERE type = 'table'"
	if db.db.dialect == "postgres" {
		query = "SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'"
	} else if db.db.dialect != "sqlite" {
		query = "SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE'"
	}
	rows, err := db.db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	// The live update capability is never transported to another installation.
	expected := map[string]bool{"schema_migrations": true, "sessions": true, "execution_ownership": true, "restore_state": true, "update_guard": true}
	if db.db.dialect == "sqlite" {
		expected["sqlite_sequence"] = true
	} else {
		expected["store_lock"] = true
	}
	for _, table := range snapshotTables {
		expected[table.name] = true
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		if !expected[name] {
			t.Fatal("persistent table missing from recovery contract", name)
		}
		delete(expected, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(expected) != 0 {
		t.Fatal("recovery references missing tables", expected)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	for _, table := range snapshotTables {
		expected := map[string]bool{}
		for _, name := range strings.Split(table.columns, ",") {
			expected[name] = true
		}
		if db.db.dialect == "sqlite" && table.name == "runs" {
			// SQLite's physical source column is trigger; its stable sequence is
			// the implicit rowid. The snapshot contract uses vendor-neutral names.
			if expected["run_source"] {
				delete(expected, "run_source")
				expected["trigger"] = true
			}
			if !expected["run_sequence"] {
				t.Fatal("recovery omitted the stable run sequence")
			}
			delete(expected, "run_sequence")
		}
		for _, name := range snapshotColumnNames(t, db, table.name) {
			if !expected[name] {
				t.Fatal("persistent column missing from recovery contract", table.name, name)
			}
			delete(expected, name)
		}
		if len(expected) != 0 {
			t.Fatal("recovery references missing columns", table.name, expected)
		}
	}
}

func snapshotColumnNames(t *testing.T, db *Store, table string) []string {
	t.Helper()
	query := "SELECT name FROM pragma_table_info(?)"
	if db.db.dialect == "postgres" {
		query = "SELECT column_name FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = ? AND is_generated = 'NEVER'"
	} else if db.db.dialect != "sqlite" {
		query = "SELECT column_name FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND COALESCE(generation_expression, '') = ''"
	}
	// Generated index columns are rebuilt from their source values on import;
	// identity columns remain data and must be included in the snapshot catalog.
	rows, err := db.db.QueryContext(context.Background(), query, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return names
}
