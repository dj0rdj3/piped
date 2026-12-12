package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestUpdateCheckpointDatabaseFailuresPreserveEverySourceRow(t *testing.T) {
	// Enumerate real SQLite driver boundaries without rebuilding the database
	// for each failure. Every failed export must leave exactly the original rows
	// and permit a clean retry. Vendor-session failures run in the SQL matrix.
	ctx, err := WithUpdateAuthority(context.Background(), strings.Repeat("17", 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, corrupt := range []bool{false, true} {
		t.Run(map[bool]string{false: "driver failure", true: "invalid row value"}[corrupt], func(t *testing.T) {
			settings := Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "data", "source.db")}
			db, err := OpenDatabase(context.Background(), settings)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.InitAdmin(context.Background(), "checkpoint-fault-admin", "retained credential bytes"); err != nil {
				t.Fatal(err)
			}
			original := db.db.DB
			before := snapshotRows(t, original)
			var points []string
			for at := 0; at <= len(points); at++ {
				t.Run(strconv.Itoa(at), func(t *testing.T) {
					fault := &storageFault{at: at, corruptRows: corrupt}
					pool := sql.OpenDB(faultConnector{driver: original.Driver(), dsn: db.sqliteDSN, fault: fault})
					pool.SetMaxOpenConns(1)
					db.db.DB = pool
					var output bytes.Buffer
					operationErr := db.ExportUpdateSnapshot(ctx, &output, nil)
					db.db.DB = original
					if err := pool.Close(); err != nil {
						t.Fatal(err)
					}
					if at == 0 {
						if operationErr != nil || output.Len() == 0 || len(fault.points) == 0 {
							t.Fatal("successful checkpoint control failed", operationErr)
						}
						points = append([]string(nil), fault.points...)
						if err := ReleaseUpdateGuard(ctx, settings); err != nil {
							t.Fatal(err)
						}
					} else if fault.calls < at || operationErr == nil {
						t.Fatal("a database failure was missed or acknowledged as a verified checkpoint", at, points[at-1], fault.calls, operationErr)
					}
					if after := snapshotRows(t, original); !reflect.DeepEqual(before, after) {
						t.Fatal("failed checkpoint changed source rows or retained its write guard", at)
					}
				})
			}
			var retry bytes.Buffer
			if err := db.ExportUpdateSnapshot(ctx, &retry, nil); err != nil {
				t.Fatal("database failures prevented a subsequent complete checkpoint", err)
			}
			if err := ReleaseUpdateGuard(ctx, settings); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type checkpointRecordWriter struct {
	bytes.Buffer
	at, calls int
}

func (writer *checkpointRecordWriter) Write(data []byte) (int, error) {
	writer.calls++
	if writer.calls == writer.at {
		return 0, io.ErrClosedPipe
	}
	return writer.Buffer.Write(data)
}

func TestUpdateCheckpointRejectsEveryFailedOutputRecordWithoutPublishingGuard(t *testing.T) {
	db, settings, ctx := checkpointFixture(t)
	control := &checkpointRecordWriter{}
	if err := db.ExportUpdateSnapshot(ctx, control, nil); err != nil || control.calls < 2 {
		t.Fatal("checkpoint control did not include its header and table records", err)
	}
	if err := ReleaseUpdateGuard(ctx, settings); err != nil {
		t.Fatal(err)
	}
	for at := 1; at <= control.calls; at++ {
		writer := &checkpointRecordWriter{at: at}
		if err := db.ExportUpdateSnapshot(ctx, writer, nil); !errors.Is(err, io.ErrClosedPipe) || writer.calls != at {
			t.Fatal("an incomplete checkpoint record was acknowledged", at, writer.calls, err)
		}
		if active, err := db.UpdateGuardActive(ctx); err != nil || active {
			t.Fatal("incomplete output left the source write-fenced", at, active, err)
		}
		account, err := db.UserByName(context.Background(), "checkpoint-admin")
		if err != nil || account.PasswordHash != "original-password-hash" {
			t.Fatal("failed output changed original credentials", at, err)
		}
	}
}

func TestUpdateCheckpointRestoreFailuresRemainAtomicAndRetryable(t *testing.T) {
	// Use the actual SQLite engine and fail each driver boundary in turn. The
	// expected outcome is atomicity: either the complete source is restored or
	// the candidate remains intact behind its guard, ready for another attempt.
	db, settings, ctx := checkpointFixture(t)
	if db.db.dialect != "sqlite" {
		t.Skip("SQLite transactional DDL; implicit-commit databases have a separate retry contract")
	}
	snapshot := compressedCheckpoint(t, db, ctx)
	header, err := readCheckpointSnapshot(ctx, bytes.NewReader(snapshot), nil)
	if err != nil {
		t.Fatal(err)
	}
	original := db.db.DB
	sourceRows := snapshotRows(t, original)
	sourceSchema := checkpointSchemaRows(t, original)
	for _, corrupt := range []bool{false, true} {
		if _, err := original.ExecContext(ctx, "UPDATE users SET password_hash = 'candidate credential bytes'"); err != nil {
			t.Fatal(err)
		}
		candidateRows := snapshotRows(t, original)
		var points []string
		for at := 0; at <= len(points); at++ {
			t.Run(strconv.FormatBool(corrupt)+"/"+strconv.Itoa(at), func(t *testing.T) {
				fault := &storageFault{at: at, corruptRows: corrupt}
				pool := sql.OpenDB(faultConnector{driver: original.Driver(), dsn: db.sqliteDSN, fault: fault})
				pool.SetMaxOpenConns(1)
				db.db.DB = pool
				operationErr := db.restoreUpdateSnapshot(ctx, bytes.NewReader(snapshot), header)
				db.db.DB = original
				if err := pool.Close(); err != nil {
					t.Fatal(err)
				}
				if at == 0 {
					if operationErr != nil || len(fault.points) == 0 {
						t.Fatal("successful restore control failed", operationErr)
					}
					points = append([]string(nil), fault.points...)
				} else {
					if fault.calls < at {
						t.Fatal("restore fault was not reached", at, points[at-1], fault.calls)
					}
				}
				if !reflect.DeepEqual(sourceSchema, checkpointSchemaRows(t, original)) {
					t.Fatal("transactional restore changed the original table, index or constraint definitions", at, operationErr)
				}
				actual := snapshotRows(t, original)
				if operationErr != nil {
					if !reflect.DeepEqual(candidateRows, actual) {
						t.Fatal("a failed transactional restore published partial rows", at, operationErr)
					}
				} else {
					if !reflect.DeepEqual(sourceRows, actual) {
						t.Fatal("acknowledged restore did not publish the complete source", at)
					}
					if _, err := original.ExecContext(ctx, "UPDATE users SET password_hash = 'candidate credential bytes'"); err != nil {
						t.Fatal(err)
					}
				}
				// A cleanup failure after COMMIT may leave the complete source. In
				// either outcome ordinary callers must still be unable to write.
				if _, err := db.InitAdmin(context.Background(), "unauthorized-recovery-writer", "hash"); !errors.Is(err, ErrUpdateInProgress) {
					t.Fatal("restore failure released its private write fence", err)
				}
			})
		}
		// Every next attempt must reach its selected boundary after the earlier
		// failure. Complete the chain with one successful retry rather than
		// rebuilding the same successful database again after every injection.
		if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(snapshot)); err != nil {
			t.Fatal("chained interrupted restores could not be completed", err)
		}
		if !reflect.DeepEqual(sourceRows, snapshotRows(t, original)) || !reflect.DeepEqual(sourceSchema, checkpointSchemaRows(t, original)) {
			t.Fatal("completed retry lost original rows or schema definitions")
		}
	}
}

func checkpointSchemaRows(t *testing.T, db *sql.DB) [][4]string {
	t.Helper()
	rows, err := db.Query("SELECT type, name, tbl_name, COALESCE(sql, '') FROM sqlite_schema ORDER BY type, name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result [][4]string
	for rows.Next() {
		var row [4]string
		if err := rows.Scan(&row[0], &row[1], &row[2], &row[3]); err != nil {
			t.Fatal(err)
		}
		result = append(result, row)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return result
}
