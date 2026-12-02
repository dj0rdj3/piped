package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestSQLiteCheckpointFailuresStopMaintenance(t *testing.T) {
	for _, failed := range []string{"PASSIVE", "TRUNCATE"} {
		t.Run(failed, func(t *testing.T) {
			var checkpoints []string
			reached := false
			p := &protocolFixture{}
			p.failure = func(query string) error {
				for _, mode := range []string{"PASSIVE", "TRUNCATE"} {
					if query == "PRAGMA wal_checkpoint("+mode+")" {
						checkpoints = append(checkpoints, mode)
						if mode == failed {
							reached = true
							return errInjectedStorage
						}
					}
				}
				return nil
			}
			p.response = func(query string) []driver.Value {
				switch query {
				case "PRAGMA freelist_count":
					return []driver.Value{int64(0)}
				case "PRAGMA wal_checkpoint(PASSIVE)":
					return []driver.Value{int64(0), int64(7), int64(7)}
				default:
					t.Errorf("unexpected maintenance query: %s", query)
					return nil
				}
			}
			maintenance := sql.OpenDB(p)
			defer maintenance.Close()
			foreground := protocolStore(t, "sqlite", &protocolFixture{})
			r := &SQLiteReclaimer{db: maintenance, foreground: foreground.db.DB}
			// Test error propagation without depending on Step's short idle budget.
			more, err := r.reclaim(context.Background())
			if !reached || more || !errors.Is(err, errInjectedStorage) {
				t.Fatal("checkpoint failure was skipped or reported as successful maintenance", reached, more, err)
			}
			want := []string{"PASSIVE"}
			if failed == "TRUNCATE" {
				want = append(want, "TRUNCATE")
			}
			if !reflect.DeepEqual(checkpoints, want) {
				t.Fatal("maintenance continued after a checkpoint failure", checkpoints)
			}
		})
	}
}

func TestSQLiteReclamationPreparationRejectsReadWriteAndModeFailures(t *testing.T) {
	for _, phase := range []string{"read mode", "set mode", "verify mode", "mode unchanged", "success"} {
		t.Run(phase, func(t *testing.T) {
			reads := 0
			p := &protocolFixture{}
			p.failure = func(q string) error {
				if q == "PRAGMA auto_vacuum" {
					reads++
					if phase == "read mode" && reads == 1 || phase == "verify mode" && reads == 2 {
						return errInjectedStorage
					}
				}
				if phase == "set mode" && q == "PRAGMA auto_vacuum = INCREMENTAL" {
					return errInjectedStorage
				}
				return nil
			}
			p.response = func(string) []driver.Value {
				if reads == 1 || phase == "mode unchanged" {
					return []driver.Value{int64(0)}
				}
				return []driver.Value{int64(2)}
			}
			db := sql.OpenDB(p)
			defer db.Close()
			conn, err := db.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			err = prepareSQLiteReclamation(context.Background(), conn)
			if (err == nil) != (phase == "success") {
				t.Fatal("unusable reclamation connection reported ready", phase, err)
			}
		})
	}
}

func TestSQLiteReclamationReadFailuresNeverReportMaintenanceSuccess(t *testing.T) {
	for _, phase := range []string{"freelist", "vacuum iteration", "vacuum close"} {
		t.Run(phase, func(t *testing.T) {
			foreground := openTest(t)
			p := &protocolFixture{response: func(q string) []driver.Value {
				if q == "PRAGMA freelist_count" {
					return []driver.Value{int64(33)}
				}
				return []driver.Value{int64(1)}
			}}
			p.failure = func(q string) error {
				if phase == "freelist" && q == "PRAGMA freelist_count" {
					return errInjectedStorage
				}
				return nil
			}
			p.rowFailure = func(q string, iteration bool) error {
				if q == "PRAGMA incremental_vacuum(32)" && (phase == "vacuum iteration" && iteration || phase == "vacuum close" && !iteration) {
					return errInjectedStorage
				}
				return nil
			}
			maintenance := sql.OpenDB(p)
			defer maintenance.Close()
			r := &SQLiteReclaimer{db: maintenance, foreground: foreground.db.DB}
			if more, err := r.Step(context.Background()); more || !errors.Is(err, errInjectedStorage) {
				t.Fatal("failed reclamation was swallowed or reported as successful progress", phase, more, err)
			}
		})
	}
}

func TestSQLiteReclaimerRejectsInvalidLocationAndCancelledConnection(t *testing.T) {
	db := openTest(t)
	if db.db.dialect != "sqlite" {
		t.Skip("SQLite connection boundary")
	}
	original := db.sqliteDSN
	db.sqliteDSN = "%invalid"
	if r, err := db.NewSQLiteReclaimer(context.Background()); r != nil || err == nil {
		t.Fatal("invalid maintenance location accepted")
	}
	db.sqliteDSN = original
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r, err := db.NewSQLiteReclaimer(ctx); r != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled maintenance connection reported ready", err)
	}
}

func TestServerReclamationFailureAndInterruptionNeverReachUnsafeDDL(t *testing.T) {
	t.Run("unsupported engine", func(t *testing.T) {
		p := &protocolFixture{}
		db := protocolStore(t, "sqlite", p)
		if err := db.ReclaimServerOutput(context.Background(), context.Background()); err != nil || len(p.calls) != 0 {
			t.Fatal("unsupported engine performed maintenance", err)
		}
	})
	for _, phase := range []string{"already interrupted", "connection failure", "interrupted after metadata", "DDL refused", "success"} {
		t.Run(phase, func(t *testing.T) {
			interrupt, cancel := context.WithCancel(context.Background())
			defer cancel()
			if phase == "already interrupted" {
				cancel()
			}
			p := &protocolFixture{}
			p.failure = func(q string) error {
				if phase == "connection failure" && q == "connect" || phase == "DDL refused" && strings.HasPrefix(q, "ALTER TABLE ") {
					return errInjectedStorage
				}
				return nil
			}
			p.response = func(q string) []driver.Value {
				switch {
				case strings.Contains(q, "SELECT EXISTS"):
					return []driver.Value{false}
				case strings.Contains(q, "DATA_FREE"):
					if phase == "interrupted after metadata" {
						cancel()
					}
					return []driver.Value{int64(1048576)}
				default:
					return []driver.Value{int64(1)}
				}
			}
			db := protocolStore(t, "mariadb", p)
			err := db.ReclaimServerOutput(context.Background(), interrupt)
			if (err == nil) != (phase == "success") {
				t.Fatal("reclamation lost refusal or cancellation", phase, err)
			}
			for _, q := range p.calls {
				if strings.HasPrefix(q, "ALTER TABLE ") && phase != "success" && phase != "DDL refused" {
					t.Fatal("interrupted reclamation reached DDL", q)
				}
				if strings.Contains(q, "ALGORITHM=COPY") || strings.Contains(q, "OPTIMIZE TABLE") {
					t.Fatal("reclamation fell back to blocking table copy", q)
				}
			}
		})
	}
}

func TestPostgresReclamationStopsAfterFailedSafeVacuum(t *testing.T) {
	for _, failAt := range []int{0, 1, 2} {
		t.Run(fmt.Sprint("failure=", failAt), func(t *testing.T) {
			vacuums := 0
			p := &protocolFixture{response: func(query string) []driver.Value {
				if strings.Contains(query, "SELECT EXISTS") {
					return []driver.Value{false}
				}
				return []driver.Value{int64(1)}
			}, failure: func(query string) error {
				if strings.HasPrefix(query, "VACUUM ") {
					if !strings.HasPrefix(query, "VACUUM (SKIP_LOCKED) ") {
						t.Error("reclamation attempted blocking vacuum", query)
					}
					vacuums++
					if vacuums == failAt {
						return errInjectedStorage
					}
				}
				return nil
			}}
			db := protocolStore(t, "postgres", p)
			err := db.ReclaimServerOutput(context.Background(), context.Background())
			if failAt == 0 {
				if err != nil || vacuums != 2 {
					t.Fatal("valid reclamation failed", vacuums, err)
				}
			} else if !errors.Is(err, errInjectedStorage) || vacuums != failAt {
				t.Fatal("failed safe vacuum was swallowed or followed by more work", vacuums, err)
			}
		})
	}
}

func TestPostgresReclamationInterruptionsCannotBeginNextVacuum(t *testing.T) {
	for _, afterMetadata := range []bool{true, false} {
		t.Run(fmt.Sprint("after metadata=", afterMetadata), func(t *testing.T) {
			interrupt, cancel := context.WithCancel(context.Background())
			defer cancel()
			vacuums := 0
			p := &protocolFixture{response: func(query string) []driver.Value {
				if strings.Contains(query, "SELECT EXISTS") {
					if afterMetadata {
						cancel()
					}
					return []driver.Value{false}
				}
				return []driver.Value{int64(1)}
			}, failure: func(query string) error {
				if strings.HasPrefix(query, "VACUUM ") {
					vacuums++
					cancel()
				}
				return nil
			}}
			db := protocolStore(t, "postgres", p)
			err := db.ReclaimServerOutput(context.Background(), interrupt)
			expected := 1
			if afterMetadata {
				expected = 0
			}
			if !errors.Is(err, context.Canceled) || vacuums != expected {
				t.Fatal("interrupted reclamation began another vacuum", vacuums, expected, err)
			}
		})
	}
}
