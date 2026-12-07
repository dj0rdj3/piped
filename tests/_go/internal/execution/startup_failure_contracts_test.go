package execution

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"piped/internal/secrets"
	"piped/internal/store"
)

func TestExecutionStartupRejectsInvalidConfigurationBeforeOpeningStorage(t *testing.T) {
	f := newFixture(t, "parallel", false)
	for _, days := range []int{0, 36501} {
		if engine, err := New(context.Background(), nil, f.vault, nil, days, false); engine != nil || !errors.Is(err, ErrInput) {
			t.Fatal("invalid retention accepted", err)
		}
	}
	if engine, err := New(context.Background(), nil, nil, nil, 7, false); engine != nil || !errors.Is(err, ErrInput) {
		t.Fatal("missing encryption accepted", err)
	}
}

func TestExecutionStartupFailurePreservesHistoryAndReleasesOwnership(t *testing.T) {
	for _, phase := range []string{"vault", "claim", "recover"} {
		t.Run(phase, func(t *testing.T) {
			f := newFixture(t, "sequential", false)
			if f.configuration.Driver != "sqlite" {
				t.Skip("SQLite transaction fault fixture")
			}
			f.engine.Close()
			ctx := context.Background()
			admitted, err := f.db.AdmitRun(ctx, f.actor, store.RunAdmission{ID: "pending-startup", RequestID: "pending-startup", JobID: f.job.ID, Version: f.job.Version})
			if err != nil {
				t.Fatal(err)
			}
			before, err := f.db.Run(ctx, f.actor, admitted.PublicRun().ID)
			if err != nil {
				t.Fatal(err)
			}
			inspection, err := sql.Open("sqlite", f.databasePath)
			if err != nil {
				t.Fatal(err)
			}
			defer inspection.Close()
			vault := f.vault
			if phase == "vault" {
				vault, err = secrets.New(bytes.Repeat([]byte{61}, 32))
				if err != nil {
					t.Fatal(err)
				}
			} else {
				query := "CREATE TRIGGER fixture_startup_failure BEFORE UPDATE ON execution_ownership BEGIN SELECT RAISE(ABORT,'fixture startup storage failure'); END"
				if phase == "recover" {
					query = "CREATE TRIGGER fixture_startup_failure BEFORE UPDATE ON run_hosts WHEN NEW.finished_at > 0 BEGIN SELECT RAISE(ABORT,'fixture recovery storage failure'); END"
				}
				if _, err := inspection.Exec(query); err != nil {
					t.Fatal(err)
				}
				defer inspection.Exec("DROP TRIGGER fixture_startup_failure")
			}
			failed, err := New(ctx, f.db, vault, slog.New(slog.NewTextHandler(io.Discard, nil)), 7, false)
			if failed != nil {
				failed.Close()
			}
			if err == nil || failed != nil {
				t.Fatal("failed initialization returned usable execution controller")
			}
			after, err := f.db.Run(ctx, f.actor, before.ID)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("startup failure changed unfinished history", before, after, err)
			}
			replacement, err := f.db.AcquireExecutionOwner(ctx)
			if err != nil {
				t.Fatal("failed startup retained ownership", err)
			}
			if err := replacement.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOwnershipMonitorStopsAdmissionWhenItsSessionCloses(t *testing.T) {
	f := newFixture(t, "parallel", false)
	if err := f.engine.owner.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.engine.Done():
	case <-time.After(4 * time.Second):
		t.Fatal("closed ownership session did not stop controller")
	}
	if !errors.Is(f.engine.Err(), ErrOwnershipLost) || f.engine.Ready() {
		t.Fatal("closed owner still reported a healthy controller", f.engine.Err())
	}
}

func TestTakeoverWaitHonorsCallerCancellationAndOwnershipLoss(t *testing.T) {
	f := newFixture(t, "parallel", false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitForTakeover(ctx, f.engine.owner); !errors.Is(err, context.Canceled) {
		t.Fatal("takeover ignored caller cancellation", err)
	}
	f.engine.Close()
	owner, err := f.db.AcquireExecutionOwner(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	owner.Close()
	ctx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := waitForTakeover(ctx, owner); !errors.Is(err, ErrOwnershipLost) {
		t.Fatal("takeover ignored closed owner", err)
	}
}
