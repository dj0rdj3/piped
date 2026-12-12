package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRetentionCommitsBoundedProgressAndPreservesActiveAndRecentRuns(t *testing.T) {
	db, actor := archiveFixture(t)
	ctx := context.Background()
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// Over one thousand rows are loaded in a single fixture transaction. Retention
	// must commit a small deletion before it can remove the enclosing run.
	for range 1025 {
		if _, err := tx.ExecContext(ctx, "INSERT INTO run_output(run_id,host_id,data) VALUES ('archive','host',?)", []byte("retained until expiry")); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Unix() + 2
	if more, err := db.purgeRunBatch(ctx, before); err != nil || more {
		t.Fatal("purged an active run", more, err)
	}
	if err := db.SetRunHost(ctx, "archive", "host", "succeeded", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRun(ctx, "archive", "succeeded"); err != nil {
		t.Fatal(err)
	}
	if more, err := db.purgeRunBatch(ctx, 1); err != nil || more {
		t.Fatal("purged a recent run", more, err)
	}
	if more, err := db.purgeRunBatch(ctx, before); err != nil || !more {
		t.Fatal("expired output did not make progress", more, err)
	}
	var count int
	if err := db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM run_output WHERE run_id = 'archive'").Scan(&count); err != nil || count != 897 {
		t.Fatalf("retention transaction was not bounded: remaining=%d error=%v", count, err)
	}
	if _, err := db.Run(ctx, actor, "archive"); err != nil {
		t.Fatal("run deleted before output batches drained", err)
	}
	if err := db.PurgeRuns(ctx, before); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Run(ctx, actor, "archive"); !errors.Is(err, ErrNotFound) {
		t.Fatal("expired run retained after bounded cleanup", err)
	}
	if err := db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM run_admissions WHERE run_id = 'archive'").Scan(&count); err != nil || count != 0 {
		t.Fatal("expired admission leaked", count, err)
	}
}

func TestRetentionRemovesArchivedOutputBeforeHostMetadata(t *testing.T) {
	db, _ := archiveFixture(t)
	ctx := context.Background()
	for range 4 {
		if err := db.AppendOutput(ctx, "archive", "host", []byte("historical bytes")); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetRunHost(ctx, "archive", "host", "succeeded", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRun(ctx, "archive", "succeeded"); err != nil {
		t.Fatal(err)
	}
	if err := db.CompressRunOutput(ctx, "archive", "host"); err != nil {
		t.Fatal(err)
	}
	if more, err := db.purgeRunBatch(ctx, time.Now().Unix()+1); err != nil || !more {
		t.Fatal("archive was not purged", more, err)
	}
	var count int
	if err := db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM run_hosts WHERE run_id = 'archive'").Scan(&count); err != nil || count != 1 {
		t.Fatal("host cascade replaced bounded archive cleanup", count, err)
	}
	if err := db.PurgeRuns(ctx, time.Now().Unix()+1); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := db.PurgeRuns(cancelled, time.Now().Unix()+1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestRetentionFailuresKeepTheFailedTransactionUncommitted(t *testing.T) {
	for _, mode := range []string{"begin", "run query", "run scan", "host query", "host scan", "output query", "output scan", "output read", "output close", "output delete", "host delete", "run delete", "commit"} {
		t.Run(mode, func(t *testing.T) {
			reached := false
			failure := errors.New("retention fixture failed")
			p := &protocolFixture{}
			p.response = func(query string) []driver.Value {
				switch {
				case strings.HasPrefix(query, "SELECT id FROM runs"):
					if mode == "run scan" {
						return []driver.Value{[]byte{0}, int64(1)}
					}
					return []driver.Value{"run"}
				case strings.HasPrefix(query, "SELECT host_id"):
					if mode == "host scan" {
						return []driver.Value{nil}
					}
					if mode == "run delete" {
						return nil
					}
					return []driver.Value{"host"}
				case strings.HasPrefix(query, "SELECT id FROM run_output"):
					if mode == "output scan" {
						return []driver.Value{"bad cursor"}
					}
					if mode == "host delete" {
						return nil
					}
					return []driver.Value{int64(1)}
				case strings.HasPrefix(query, "SELECT first_id"):
					return nil
				}
				return []driver.Value{int64(1)}
			}
			p.failure = func(operation string) error {
				match := mode == "begin" && operation == "begin" || mode == "run query" && strings.HasPrefix(operation, "SELECT id FROM runs") || mode == "host query" && strings.HasPrefix(operation, "SELECT host_id") || mode == "output query" && strings.HasPrefix(operation, "SELECT id FROM run_output") || mode == "output delete" && strings.HasPrefix(operation, "DELETE FROM run_output ") || mode == "host delete" && strings.HasPrefix(operation, "DELETE FROM run_hosts ") || mode == "run delete" && strings.HasPrefix(operation, "DELETE FROM runs ") || mode == "commit" && operation == "commit"
				if match {
					reached = true
					return failure
				}
				return nil
			}
			p.rowFailure = func(query string, next bool) error {
				if strings.HasPrefix(query, "SELECT id FROM run_output") && (mode == "output read" && next || mode == "output close" && !next) {
					reached = true
					return failure
				}
				return nil
			}
			db := protocolStore(t, "sqlite", p)
			if _, err := db.purgeRunBatch(context.Background(), 100); err == nil {
				t.Fatal("failed retention transaction succeeded")
			}
			if !strings.HasSuffix(mode, "scan") && !reached {
				t.Fatal("intended failure not reached")
			}
		})
	}
}

func TestRetentionYieldsAfterBoundedWorkAndRetainsKnownCommittedProgress(t *testing.T) {
	for _, mode := range []string{"window", "cancel after progress", "failure"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			commits := 0
			p := &protocolFixture{response: func(query string) []driver.Value {
				if strings.HasPrefix(query, "SELECT id FROM runs") {
					return []driver.Value{"expired"}
				}
				if strings.HasPrefix(query, "SELECT host_id") {
					return []driver.Value{"host"}
				}
				return []driver.Value{int64(1)}
			}, failure: func(operation string) error {
				if mode == "failure" && operation == "begin" {
					return errors.New("fixture transaction failed")
				}
				if operation == "commit" {
					commits++
					if mode == "cancel after progress" {
						cancel()
					}
				}
				return nil
			}}
			db := protocolStore(t, "sqlite", p)
			err := db.PurgeRuns(ctx, 100)
			switch mode {
			case "window":
				if err != nil || commits != 128 {
					t.Fatal("retention exceeded its bounded work window", commits, err)
				}
			case "cancel after progress":
				if err != nil || commits != 1 {
					t.Fatal("committed progress was lost after the budget ended", commits, err)
				}
			case "failure":
				if err == nil || commits != 0 {
					t.Fatal("failed maintenance was acknowledged", commits, err)
				}
			}
		})
	}
}
