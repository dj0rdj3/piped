package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
)

func TestUpdateGuardExcludesOtherControllersAndWriters(t *testing.T) {
	db := openTest(t)
	ctx, err := WithUpdateAuthority(context.Background(), strings.Repeat("31", 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.db.claimUpdateGuard(ctx, db.db.DB); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InitAdmin(context.Background(), "blocked", "hash"); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatal("checkpoint allowed an unrelated writer", err)
	}
	if err := db.migrate(context.Background()); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatal("checkpoint allowed an unrelated migration", err)
	}
	if owner, err := db.AcquireExecutionOwner(context.Background()); !errors.Is(err, ErrUpdateInProgress) || owner != nil {
		if owner != nil {
			owner.Close()
		}
		t.Fatal("checkpoint allowed another execution controller", err)
	}
	other, err := WithUpdateAuthority(context.Background(), strings.Repeat("62", 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []func(context.Context, migrationConnection) error{db.db.claimUpdateGuard, db.db.clearUpdateGuard} {
		if err := action(other, db.db.DB); !errors.Is(err, ErrUpdateInProgress) {
			t.Fatal("another checkpoint could adopt or release ownership", err)
		}
		if err := action(context.Background(), db.db.DB); err == nil {
			t.Fatal("missing checkpoint authority was accepted")
		}
	}
	if err := db.db.claimUpdateGuard(ctx, db.db.DB); err != nil {
		t.Fatal("checkpoint could not resume", err)
	}
	if _, err := db.InitAdmin(ctx, "restored", "hash"); err != nil {
		t.Fatal("checkpoint owner could not write", err)
	}
	if _, err := db.db.ExecContext(context.Background(), "UPDATE users SET username = 'changed'"); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatal("direct database write bypassed checkpoint ownership", err)
	}
	if err := db.db.clearUpdateGuard(ctx, db.db.DB); err != nil {
		t.Fatal(err)
	}
	if err := db.db.clearUpdateGuard(ctx, db.db.DB); err != nil {
		t.Fatal("repeated completion failed", err)
	}
	if err := db.migrate(context.Background()); err != nil {
		t.Fatal("completed checkpoint kept blocking ordinary access", err)
	}
}

func TestUpdateGuardRejectsMalformedAuthority(t *testing.T) {
	for _, token := range []string{"", "invalid", strings.Repeat("11", 31), strings.Repeat("11", 33)} {
		if ctx, err := WithUpdateAuthority(context.Background(), token); err == nil || ctx != nil {
			t.Fatal("invalid checkpoint authority accepted", token)
		}
		if ctx, err := WithUpdateMigrationAuthority(context.Background(), token); err == nil || ctx != nil {
			t.Fatal("invalid checkpoint startup authority accepted", token)
		}
	}
}

func TestUpdateCandidateCannotMigrateAConfiguredDatabaseWithoutItsOperationGuard(t *testing.T) {
	db, settings, ctx := checkpointFixture(t)
	startup, err := WithUpdateMigrationAuthority(context.Background(), strings.Repeat("17", 32))
	if err != nil {
		t.Fatal(err)
	}
	if opened, err := OpenDatabase(startup, settings); err == nil || opened != nil {
		if opened != nil {
			opened.Close()
		}
		t.Fatal("candidate adopted a database that did not contain its live operation guard")
	}
	if err := db.db.claimUpdateGuard(ctx, db.db.DB); err != nil {
		t.Fatal(err)
	}
	opened, err := OpenDatabase(startup, settings)
	if err != nil {
		t.Fatal("matching operation could not migrate its own database", err)
	}
	defer opened.Close()
	if err := ReleaseUpdateGuard(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if _, err := opened.db.ExecContext(startup, "UPDATE users SET terminal_font_size = 13"); err != nil {
		t.Fatal("completed startup capability blocked ordinary post-commit writes", err)
	}
}

func TestUpdateGuardStorageFailuresStayVisible(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres", "mysql", "mariadb"} {
		for _, scenario := range []string{"metadata query", "metadata read", "guard query", "guard read", "guard close", "guard scan", "claim", "clear", "no table", "empty"} {
			t.Run(dialect+"/"+scenario, func(t *testing.T) {
				fault := errors.New("checkpoint fixture failure")
				p := &protocolFixture{guardResponse: func(query string) []driver.Value {
					if strings.Contains(query, "COUNT(*)") {
						if scenario == "no table" {
							return []driver.Value{int64(0)}
						}
						return []driver.Value{int64(1)}
					}
					if scenario == "guard scan" {
						return []driver.Value{"extra", "columns"}
					}
					return nil
				}}
				p.failure = func(query string) error {
					if scenario == "metadata query" && strings.Contains(query, "COUNT(*)") || scenario == "guard query" && strings.HasPrefix(query, "SELECT token_hash") || scenario == "claim" && strings.HasPrefix(query, "INSERT INTO update_guard") || scenario == "clear" && strings.HasPrefix(query, "DELETE FROM update_guard") {
						return fault
					}
					return nil
				}
				p.rowFailure = func(query string, close bool) error {
					if scenario == "metadata read" && strings.Contains(query, "COUNT(*)") || scenario == "guard read" && strings.HasPrefix(query, "SELECT token_hash") && !close || scenario == "guard close" && strings.HasPrefix(query, "SELECT token_hash") && close {
						return fault
					}
					return nil
				}
				db := protocolStore(t, dialect, p)
				ctx, err := WithUpdateAuthority(context.Background(), strings.Repeat("ab", 32))
				if err != nil {
					t.Fatal(err)
				}
				if scenario == "claim" {
					err = db.db.claimUpdateGuard(ctx, db.db.DB)
				} else if scenario == "clear" {
					err = db.db.clearUpdateGuard(ctx, db.db.DB)
				} else {
					err = db.db.checkUpdateGuard(ctx, db.db.DB)
				}
				if scenario == "no table" || scenario == "empty" {
					if err != nil {
						t.Fatal(err)
					}
				} else if err == nil {
					t.Fatal("checkpoint storage failure was hidden")
				}
			})
		}
	}
}
