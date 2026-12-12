package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

func TestUpdateCheckpointServerDDLFailuresRetainGuardAndPermitExactRetry(t *testing.T) {
	db, settings, ctx := checkpointFixture(t)
	if db.db.dialect == "sqlite" {
		t.Skip("server DDL boundaries")
	}
	snapshot := compressedCheckpoint(t, db, ctx)
	header, err := readCheckpointSnapshot(ctx, bytes.NewReader(snapshot), nil)
	if err != nil {
		t.Fatal(err)
	}
	original := db.db.DB
	scenarios := []string{"drop", "identity"}
	if db.db.dialect != "postgres" {
		scenarios = append(scenarios, "disable references", "enable references", "data transaction", "data commit")
	}
	for _, scenario := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			var reached atomic.Bool
			fault := &storageFault{}
			fault.execFailure = func(query string) error {
				matches := scenario == "drop" && strings.HasPrefix(query, "DROP TABLE ") ||
					scenario == "identity" && (strings.Contains(query, "AUTO_INCREMENT =") || strings.HasPrefix(query, "SELECT setval")) ||
					scenario == "disable references" && query == "SET SESSION foreign_key_checks = 0" ||
					scenario == "enable references" && query == "SET SESSION foreign_key_checks = 1"
				if matches && reached.CompareAndSwap(false, true) {
					return errInjectedStorage
				}
				return nil
			}
			if scenario == "data transaction" || scenario == "data commit" {
				// In this path DDL executes on the physical session; the only
				// transaction contains the complete restored row stream.
				fault.transactionFailure = func(point string) error {
					if (scenario == "data transaction" && point == "begin" || scenario == "data commit" && point == "commit") && reached.CompareAndSwap(false, true) {
						return errInjectedStorage
					}
					return nil
				}
			}
			pool := sql.OpenDB(faultConnector{driver: original.Driver(), dsn: settings.DSN, fault: fault})
			pool.SetMaxOpenConns(1)
			db.db.DB = pool
			operationErr := db.restoreUpdateSnapshot(ctx, bytes.NewReader(snapshot), header)
			db.db.DB = original
			if err := pool.Close(); err != nil {
				t.Fatal(err)
			}
			if !reached.Load() || !errors.Is(operationErr, errInjectedStorage) {
				t.Fatal("server DDL failure was missed or acknowledged", reached.Load(), operationErr)
			}
			if active, err := db.UpdateGuardActive(ctx); err != nil || !active {
				t.Fatal("failed server restore released its persistent guard", active, err)
			}
			if err := RestoreUpdateSnapshot(ctx, settings, bytes.NewReader(snapshot)); err != nil {
				t.Fatal("server DDL failure prevented a complete retry", err)
			}
			account, err := db.UserByName(ctx, "checkpoint-admin")
			if err != nil || account.PasswordHash != "original-password-hash" {
				t.Fatal("server DDL retry lost original credentials", err)
			}
			var sessions int
			if err := original.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions WHERE token_hash = 'synthetic-checkpoint-session'").Scan(&sessions); err != nil || sessions != 1 {
				t.Fatal("server DDL retry lost the original authenticated session", sessions, err)
			}
		})
	}
	if err := ReleaseUpdateGuard(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UserByName(context.Background(), "checkpoint-admin"); err != nil {
		t.Fatal("completed retry did not permit normal application reads", err)
	}
}

func TestUpdateCheckpointServerWriterLockFailureCannotPublishBackup(t *testing.T) {
	db, settings, ctx := checkpointFixture(t)
	if db.db.dialect == "sqlite" {
		t.Skip("server writer lock")
	}
	original := db.db.DB
	var reached atomic.Bool
	fault := &storageFault{queryFailure: func(query string) error {
		if query == "SELECT id FROM store_lock WHERE id = 1 FOR UPDATE" {
			reached.Store(true)
			return errInjectedStorage
		}
		return nil
	}}
	pool := sql.OpenDB(faultConnector{driver: original.Driver(), dsn: settings.DSN, fault: fault})
	pool.SetMaxOpenConns(1)
	db.db.DB = pool
	var output bytes.Buffer
	filesCaptured := false
	operationErr := db.ExportUpdateSnapshot(ctx, &output, func(DatabaseVersion) error {
		filesCaptured = true
		return nil
	})
	db.db.DB = original
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	if !reached.Load() || !errors.Is(operationErr, errInjectedStorage) || output.Len() != 0 || filesCaptured {
		t.Fatal("backup crossed a failed writer lock", reached.Load(), operationErr, output.Len(), filesCaptured)
	}
	if active, err := db.UpdateGuardActive(ctx); err != nil || active {
		t.Fatal("failed admission claimed a checkpoint guard", active, err)
	}
	if account, err := db.UserByName(context.Background(), "checkpoint-admin"); err != nil || account.PasswordHash != "original-password-hash" {
		t.Fatal("failed writer exclusion changed source credentials", err)
	}
}
