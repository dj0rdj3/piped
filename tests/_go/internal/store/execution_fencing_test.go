package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestExecutionOwnerRejectsUnclaimedForeignAndSupersededGenerations(t *testing.T) {
	for _, scenario := range []string{"unclaimed", "foreign database", "superseded generation", "closed"} {
		t.Run(scenario, func(t *testing.T) {
			db := openTest(t)
			owner, err := db.AcquireExecutionOwner(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close()
			if scenario != "unclaimed" {
				if _, err := owner.Claim(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			target := db
			switch scenario {
			case "foreign database":
				target = openTest(t)
			case "superseded generation":
				// Model a committed takeover in an isolated fixture; stale writers must
				// fail even when their local session has not noticed ownership loss yet.
				if _, err := db.db.Exec(`UPDATE execution_ownership SET token = ? WHERE id = 1`, "replacement-generation"); err != nil {
					t.Fatal(err)
				}
			case "closed":
				if err := owner.Close(); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := target.db.BeginTx(owner.Context(context.Background()), nil)
			if tx != nil {
				tx.Rollback()
			}
			if !errors.Is(err, ErrExecutionOwnershipLost) {
				t.Fatalf("stale controller retained write authority: %v", err)
			}
			select {
			case <-owner.Lost():
			default:
				t.Fatal("ownership loss was not announced")
			}
			err = owner.MarkStopped(context.Background())
			if scenario == "foreign database" && err != nil {
				t.Fatalf("foreign write attempt disturbed the original database owner: %v", err)
			}
			if scenario != "foreign database" && !errors.Is(err, ErrExecutionOwnershipLost) {
				t.Fatalf("stale owner cleared a generation: %v", err)
			}
			if scenario == "superseded generation" {
				var token string
				if err := db.db.QueryRow(`SELECT token FROM execution_ownership WHERE id = 1`).Scan(&token); err != nil || token != "replacement-generation" {
					t.Fatal("stale shutdown changed the replacement generation", err)
				}
			}
		})
	}
}

func TestExecutionOwnershipLossIsConcurrentAndCloseIsIdempotent(t *testing.T) {
	db := openTest(t)
	owner, err := db.AcquireExecutionOwner(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { owner.Close() })
	if _, err := owner.Claim(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := owner.MarkStopped(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 16 {
		group.Add(1)
		go func() {
			defer group.Done()
			if !errors.Is(owner.Check(context.Background()), ErrExecutionOwnershipLost) {
				t.Error("closed controller passed its health check")
			}
		}()
	}
	group.Wait()
	if err := owner.Close(); err != nil {
		t.Fatal("repeated release failed", err)
	}
	replacement, err := db.AcquireExecutionOwner(context.Background())
	if err != nil {
		t.Fatal("release retained the database lock", err)
	}
	defer replacement.Close()
	dirty, err := replacement.Claim(context.Background())
	if err != nil || dirty {
		t.Fatal("clean shutdown required an unfinished-work drain", err)
	}
}

func TestExecutionDiscardEventuallyReleasesSessionAndPreservesDirtyGeneration(t *testing.T) {
	db, actor, job := scheduledJobFixture(t)
	owner, err := db.AcquireExecutionOwner(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { owner.Close() })
	if _, err := owner.Claim(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AdmitRun(owner.Context(context.Background()), actor, RunAdmission{ID: "discarded-run", RequestID: "discarded-run", JobID: job.ID, Version: job.Version}); err != nil {
		t.Fatal(err)
	}
	if err := owner.Discard(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(owner.Check(context.Background()), ErrExecutionOwnershipLost) {
		t.Fatal("discarded controller retained write authority")
	}
	// Socket teardown does not acknowledge server-side lock release. It may
	// briefly remain owned, but must become available within a bounded budget.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	var replacement *ExecutionOwner
	for {
		replacement, err = db.AcquireExecutionOwner(ctx)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrExecutionOwned) {
			t.Fatal("discarded session could not be replaced", err)
		}
		select {
		case <-ctx.Done():
			t.Fatal("discarded session retained its database lock")
		case <-ticker.C:
		}
	}
	defer replacement.Close()
	dirty, err := replacement.Claim(ctx)
	if err != nil || !dirty {
		t.Fatal("unacknowledged shutdown lost its recovery requirement", err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal("repeated stale close failed", err)
	}
	unexpected, err := db.AcquireExecutionOwner(ctx)
	if unexpected != nil {
		unexpected.Close()
	}
	if !errors.Is(err, ErrExecutionOwned) {
		t.Fatal("stale close released replacement ownership", err)
	}
}

func TestExecutionOwnerHonorsCancelledAcquisitionAndClaims(t *testing.T) {
	db := openTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	owner, err := db.AcquireExecutionOwner(ctx)
	if owner != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled acquisition obtained ownership", err)
	}
	owner, err = db.AcquireExecutionOwner(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if _, err := owner.Claim(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled claim changed ownership", err)
	}
	if db.db.dialect == "sqlite" {
		if err := owner.Check(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal("SQLite health check ignored cancellation", err)
		}
	}
}
