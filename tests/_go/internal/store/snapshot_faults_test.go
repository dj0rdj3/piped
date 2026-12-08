package store

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Snapshot failures must not change source data or leave a partial destination.
// Probe actual driver boundaries, then inject one failure at each boundary.
func TestSnapshotStorageFailuresPreserveSourceAndDestinationAtomicity(t *testing.T) {
	ctx := context.Background()
	for _, operation := range []string{"export", "import", "version", "restore-identity"} {
		t.Run(operation, func(t *testing.T) {
			for _, corrupt := range []bool{false, true} {
				points := []string{}
				for at := 0; at <= len(points); at++ {
					source := newAtomicFixture(t)
					var snapshot bytes.Buffer
					if err := source.db.ExportSnapshot(ctx, &snapshot, nil); err != nil {
						t.Fatal(err)
					}
					db := source.db
					if operation == "import" {
						var err error
						db, err = Open(ctx, filepath.Join(t.TempDir(), "data", "piped.db"))
						if err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() { db.Close() })
					}
					if operation == "restore-identity" {
						if _, err := db.db.ExecContext(ctx, "INSERT INTO restore_state(id,snapshot_id) VALUES(1, ?)", strings.Repeat("a", 64)); err != nil {
							t.Fatal(err)
						}
					}
					original := db.db.DB
					before := snapshotRows(t, original)
					fault := &storageFault{at: at, corruptRows: corrupt}
					pool := sql.OpenDB(faultConnector{driver: original.Driver(), dsn: db.sqliteDSN, fault: fault})
					pool.SetMaxOpenConns(1)
					db.db.DB = pool
					var err error
					switch operation {
					case "export":
						err = db.ExportSnapshot(ctx, io.Discard, nil)
					case "import":
						err = db.ImportSnapshot(ctx, bytes.NewReader(snapshot.Bytes()), strings.Repeat("b", 64), nil)
					case "version":
						_, err = db.DatabaseVersion(ctx)
					case "restore-identity":
						_, err = db.RestoredSnapshot(ctx)
					}
					db.db.DB = original
					if closeErr := pool.Close(); closeErr != nil {
						t.Fatal(closeErr)
					}
					after := snapshotRows(t, original)
					if at == 0 {
						if err != nil {
							t.Fatal("positive snapshot control failed", operation, err)
						}
						points = fault.points
						if (operation != "import") != reflect.DeepEqual(before, after) {
							t.Fatal("positive control did not perform the expected read or import", operation)
						}
					} else {
						if fault.calls < at || err == nil {
							t.Fatal("snapshot storage fault was not rejected", operation, at, points[at-1], err)
						}
						if !reflect.DeepEqual(before, after) {
							t.Fatal("failed snapshot changed durable data", operation, at, points[at-1])
						}
					}
					db.Close()
					source.db.Close()
				}
			}
		})
	}
}
