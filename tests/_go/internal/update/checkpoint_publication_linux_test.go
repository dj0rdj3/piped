//go:build linux

package update

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"
	"piped/internal/recovery"
	"piped/tests/testsyscall"
)

func TestContainerCheckpointPublicationPreservesRecoveryAuthority(t *testing.T) {
	for _, scenario := range []string{"recovered identity", "committed decision", "rollback decision"} {
		testsyscall.Run(t, "TestContainerCheckpointPublicationKernelHelper", scenario)
	}
}

func TestContainerCheckpointPublicationKernelHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	ctx := context.Background()
	var d *dockerDeployment
	var engine *companionEngine
	var model *maintenanceModel
	var status recovery.UpgradeStatus
	wanted := int32(4)
	if scenario == "recovered identity" {
		d, model = dockerMaintenanceFixture(t)
		cp := d.journal.Checkpoint
		cp.Source = Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}
		cp.Target = Metadata{Version: "v1.0.1", Schema: strings.Repeat("b", 64)}
		cp.Image, cp.BackingUp = imageID, true
		status = recovery.UpgradeStatus{ID: strings.Repeat("7", 64), Source: cp.Source.Version, Target: cp.Target.Version, SourceSchema: cp.Source.Schema, TargetSchema: cp.Target.Schema, Phase: "ready"}
		model.onStart = func(args []string) {
			if args[2] == "status" {
				model.output = encodeFixture(t, status)
				return
			}
			if args[2] != "restore" {
				t.Error("unexpected maintenance action", args)
			}
			status.Phase = "restored"
		}
		model.handle = func(r *http.Request) (int, string) {
			if strings.HasSuffix(r.URL.Path, "/"+oldContainerID+"/json") {
				return 200, encodeFixture(t, d.old)
			}
			if strings.HasSuffix(r.URL.Path, "/disconnect") {
				return 200, ""
			}
			t.Error("unexpected recovery request", r.Method, r.URL)
			return 500, "unexpected"
		}
		if err := d.saveJournal(); err != nil {
			t.Fatal(err)
		}
	} else {
		d, engine = authorizedHandoffFixture(t)
		probe := *d
		helperProbeFixture(t, &probe, engine)
		if scenario == "committed decision" {
			if err := d.replaceCompanion(ctx); err != nil {
				t.Fatal(err)
			}
			if err := d.commitContainerCheckpoint(ctx, d.journal.Companion.Version); err != nil {
				t.Fatal(err)
			}
		} else if scenario == "rollback decision" {
			wanted = 7
			engine.failure = "GET /containers/" + helperOldID + "/json"
		} else {
			t.Fatal("unknown publication fault", scenario)
		}
	}
	directory := filepath.Dir(d.pending)
	var writes atomic.Int32
	monitor := testsyscall.NotifyWhen(t, unix.SYS_WRITE, func(args [6]uint64) bool {
		path, _ := os.Readlink("/proc/self/fd/" + strconv.FormatUint(args[0], 10))
		if filepath.Dir(path) != directory || !strings.HasPrefix(filepath.Base(path), ".piped-update-") {
			return false
		}
		return writes.Add(1) == wanted
	}, unix.EIO)
	var operationErr error
	if scenario == "recovered identity" {
		operationErr = d.restoreContainerCheckpoint(ctx, d.old)
	} else {
		operationErr = d.completeHandoff(ctx)
	}
	monitor.Stop()
	if !monitor.Hit() || !errors.Is(operationErr, unix.EIO) {
		t.Fatal("publication fault was not reached or was acknowledged", writes.Load(), operationErr)
	}
	var durable dockerJournal
	if err := readUpdateState(directory, filepath.Base(d.pending), &durable); err != nil {
		t.Fatal("publication lost durable recovery authority", err)
	}
	if scenario == "recovered identity" {
		if d.journal.Checkpoint.ID != status.ID || durable.Checkpoint.ID != "" || durable.Checkpoint.Maintenance != nil || model.starts != 1 || status.Phase != "ready" {
			t.Fatal("failed identity publication restored data or acknowledged unpublished authority", model.starts, status.Phase)
		}
		d.journal = durable
		if err := d.restoreContainerCheckpoint(ctx, d.old); err != nil {
			t.Fatal("identity recovery could not be retried", err)
		}
		if status.Phase != "restored" || d.journal.Checkpoint.ID != status.ID || model.starts != 3 {
			t.Fatal("retry lost identity or skipped exact restoration")
		}
		return
	}
	wantedPhase, wantedSQL := "committed", "committed"
	if scenario == "rollback decision" {
		wantedPhase, wantedSQL = "rolling_back", "ready"
	}
	if d.journal.Companion.Phase != wantedPhase || durable.Companion.Phase != "handoff" || durable.Checkpoint.Maintenance != nil || engine.checkpoint.Phase != wantedSQL {
		t.Fatal("failed publication crossed or lost its database decision", d.journal.Companion.Phase, durable.Companion.Phase, engine.checkpoint.Phase)
	}
	for _, id := range []string{oldContainerID, helperOldID, newContainerID} {
		if _, ok := engine.current(id); !ok {
			t.Fatal("failed publication discarded a recoverable service", id)
		}
	}
	d.journal = durable
	engine.failure = ""
	if err := d.completeHandoff(ctx); err != nil {
		t.Fatal("retained decision could not be reconciled", err)
	}
	app, _ := engine.current("piped")
	helper, _ := engine.current("piped-updater")
	// An unpublished rollback direction leaves the durable handoff undecided.
	// Once the transient failure clears, its retry may finish the verified
	// candidate; it must not treat the failed write as a durable rollback.
	if app.ID != newContainerID || helper.ID != helperNewID || !app.State.Running || !helper.State.Running || engine.checkpoint.Phase != "committed" {
		t.Fatal("retry selected the wrong service pair or database decision", app.ID, helper.ID, engine.checkpoint.Phase)
	}
}
