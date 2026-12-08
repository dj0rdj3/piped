package store

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"

	"piped/tests/testdatabase"
)

func TestRestoreDestinationStorageFailuresNeverAuthorizeOrChangeSchema(t *testing.T) {
	driver, dsn := testdatabase.Settings(t)
	if driver == "sqlite" {
		t.Skip("server destination guard matrix")
	}
	ctx := context.Background()
	db, err := OpenDatabase(ctx, Config{Driver: driver, DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	original := db.db.DB
	db.restoreOperation = strings.Repeat("a", 64)
	for _, committed := range []bool{false, true} {
		if committed {
			if _, err := db.InitAdmin(ctx, "recovered-admin", "unchanged hash"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.db.ExecContext(ctx, "INSERT INTO restore_state(id,snapshot_id) VALUES(1,?)", db.restoreOperation); err != nil {
				t.Fatal(err)
			}
		}
		before, err := db.DatabaseVersion(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, corrupt := range []bool{false, true} {
			var points []string
			for at := 0; at <= len(points); at++ {
				fault := &storageFault{at: at, corruptRows: corrupt}
				pool := sql.OpenDB(faultConnector{driver: original.Driver(), dsn: dsn, fault: fault})
				pool.SetMaxOpenConns(1)
				result := db.checkRestoreDestination(ctx, pool)
				if err := pool.Close(); err != nil {
					t.Fatal(err)
				}
				if at == 0 {
					if result != nil {
						t.Fatal("empty or same-operation destination rejected", result)
					}
					points = fault.points
				} else if fault.calls < at || result == nil {
					t.Fatal("failed database inspection authorized restore", committed, corrupt, at, points[at-1], result)
				}
				after, err := db.DatabaseVersion(ctx)
				if err != nil || !reflect.DeepEqual(before, after) {
					t.Fatal("destination inspection changed migration history", err)
				}
				if committed {
					account, err := db.UserByName(ctx, "recovered-admin")
					if err != nil || account.PasswordHash != "unchanged hash" {
						t.Fatal("inspection changed destination account", err)
					}
				} else if initialized, err := db.HasUsers(ctx); err != nil || initialized {
					t.Fatal("inspection changed empty destination", err)
				}
			}
		}
	}
	// No table inventory can be trusted when the current schema is inaccessible.
	closed, err := sql.Open("mysql", "operator:secret@tcp(127.0.0.1:1)/absent")
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	if err := db.checkRestoreDestination(ctx, closed); err == nil || errors.Is(err, ErrRestoreDestination) {
		t.Fatal("inspection storage failure misreported", err)
	}
}
