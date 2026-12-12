//go:build linux

package update

import (
	"bytes"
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
	"piped/tests/testsyscall"
)

func TestNativeCheckpointJournalHandlesIOFailuresAndConcurrentFileChanges(t *testing.T) {
	for _, scenario := range []string{"open", "stat", "read", "replacement", "permissions", "growth"} {
		testsyscall.Run(t, "TestNativeCheckpointJournalKernelHelper", scenario)
	}
}

func TestNativeCheckpointJournalKernelHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	n, _, _, calls := nativeCheckpointFixture(t)
	original, err := os.ReadFile(n.pending)
	if err != nil {
		t.Fatal(err)
	}
	number, errno := uintptr(unix.SYS_OPENAT), unix.EIO
	switch scenario {
	case "stat":
		number = unix.SYS_FSTAT
	case "read", "growth":
		number = unix.SYS_READ
	case "open", "replacement", "permissions":
	default:
		t.Fatal("unknown native checkpoint journal fault")
	}
	if scenario == "replacement" || scenario == "permissions" || scenario == "growth" {
		errno = 0 // Change the fixture, then let the actual syscall execute.
	}
	monitor := testsyscall.NotifyWhen(t, number, func(arguments [6]uint64) bool {
		path, _ := os.Readlink("/proc/self/fd/" + strconv.FormatUint(arguments[0], 10))
		wanted := n.pending
		if number == unix.SYS_OPENAT {
			wanted = filepath.Dir(n.pending)
		}
		if path != wanted {
			return false
		}
		switch scenario {
		case "replacement":
			if err := os.Rename(n.pending, n.pending+".retained"); err != nil {
				t.Error(err)
			}
			if err := os.WriteFile(n.pending, original, 0600); err != nil {
				t.Error(err)
			}
		case "permissions":
			if err := os.Chmod(n.pending, 0644); err != nil {
				t.Error(err)
			}
		case "growth":
			if err := os.WriteFile(n.pending, bytes.Repeat([]byte{'x'}, 4097), 0600); err != nil {
				t.Error(err)
			}
		}
		return true
	}, errno)
	_, operationErr := n.checkpointJournal()
	monitor.Stop()
	if !monitor.Hit() || operationErr == nil || len(*calls) != 0 {
		t.Fatal("native recovery accepted failed or changed journal input", monitor.Hit(), operationErr, *calls)
	}
	if scenario == "growth" && !strings.Contains(operationErr.Error(), "exceeds 4096") {
		t.Fatal("concurrent journal growth bypassed its read bound", operationErr)
	}
	if scenario != "growth" {
		actual, err := os.ReadFile(n.pending)
		if err != nil || !bytes.Equal(actual, original) {
			t.Fatal("journal validation changed retained recovery contents", err)
		}
	}
}

func TestNativeCheckpointJournalDoesNotCreateMissingRecoveryRoots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent", "pending")
	n := &nativeDeployment{pending: path}
	journal, err := n.checkpointJournal()
	if !errors.Is(err, os.ErrNotExist) || journal.Format != 0 {
		t.Fatal("missing recovery root was acknowledged as usable authority", journal, err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("journal inspection created its missing parent", err)
	}
}

func TestNativeCheckpointPublicationFailureCannotStartReplacementOrRestore(t *testing.T) {
	for _, scenario := range []string{"backup intent", "verified backup", "recovered operation"} {
		testsyscall.Run(t, "TestNativeCheckpointPublicationKernelHelper", scenario)
	}
}

func TestNativeCheckpointPublicationKernelHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	n, _, _, calls := nativeCheckpointFixture(t)
	var statusRead atomic.Bool
	previous := n.checkpointRunner
	n.checkpointRunner = func(ctx context.Context, binary string, arguments ...string) ([]byte, error) {
		output, err := previous(ctx, binary, arguments...)
		if arguments[1] == "status" {
			statusRead.Store(true)
		}
		return output, err
	}
	original, err := os.ReadFile(n.pending)
	if err != nil {
		t.Fatal(err)
	}
	monitor := testsyscall.NotifyWhen(t, unix.SYS_WRITE, func(arguments [6]uint64) bool {
		path, _ := os.Readlink("/proc/self/fd/" + strconv.FormatUint(arguments[0], 10))
		if filepath.Dir(path) != filepath.Dir(n.pending) || path == n.pending {
			return false
		}
		return scenario == "backup intent" || statusRead.Load()
	}, unix.EIO)
	var operationErr error
	if scenario == "recovered operation" {
		operationErr = n.restoreCheckpoint(context.Background())
	} else {
		operationErr = n.Backup(context.Background())
	}
	monitor.Stop()
	if !monitor.Hit() || operationErr == nil {
		t.Fatal("failed recovery publication was not reached or was acknowledged", monitor.Hit(), operationErr)
	}
	journal, err := n.checkpointJournal()
	if err != nil || journal.Checkpoint != "" {
		t.Fatal("failed publication acknowledged a verified operation", err)
	}
	for _, call := range *calls {
		if call != "prepare" && call != "status" {
			t.Fatal("failed publication proceeded to a database restore", *calls)
		}
	}
	if scenario == "backup intent" {
		actual, err := os.ReadFile(n.pending)
		if err != nil || !bytes.Equal(actual, original) || len(*calls) != 0 {
			t.Fatal("failed intent publication changed authority or started a backup", err, *calls)
		}
	}
	if err := n.Backup(context.Background()); err != nil {
		t.Fatal("retained preparation could not be retried", err)
	}
	if err := n.restoreCheckpoint(context.Background()); err != nil {
		t.Fatal("retained checkpoint could not be restored after recovery", err)
	}
}

func TestNativeRestoredCheckpointInspectionFailuresRetainAuthority(t *testing.T) {
	for _, scenario := range []string{"restored inspection", "startup inspection"} {
		testsyscall.Run(t, "TestNativeRestoredInspectionKernelHelper", scenario)
	}
}

func TestNativeRestoredInspectionKernelHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	n, journal, status, _ := nativeCheckpointFixture(t)
	n.dataDirectory = privateDirectory(t)
	journal.Checkpoint = status.ID
	if err := writeUpdateState(filepath.Dir(n.pending), filepath.Base(n.pending), journal); err != nil {
		t.Fatal(err)
	}
	var restored atomic.Bool
	previous := n.checkpointRunner
	n.checkpointRunner = func(ctx context.Context, binary string, arguments ...string) ([]byte, error) {
		if arguments[1] == "restore" {
			status.Phase = "restored"
			restored.Store(true)
			return nil, nil
		}
		return previous(ctx, binary, arguments...)
	}
	wanted := int32(1)
	if scenario == "startup inspection" {
		wanted = 2
	}
	var inspections atomic.Int32
	monitor := testsyscall.NotifyWhen(t, unix.SYS_READ, func(arguments [6]uint64) bool {
		fd := strconv.FormatUint(arguments[0], 10)
		path, _ := os.Readlink("/proc/self/fd/" + fd)
		if path != n.pending || !restored.Load() {
			return false
		}
		metadata, err := os.ReadFile("/proc/self/fdinfo/" + fd)
		if err != nil {
			t.Error("fixture could not inspect its owned journal descriptor", err)
			return false
		}
		// Select the first read of each inspection, excluding its EOF read.
		if !strings.Contains("\n"+string(metadata), "\npos:\t0\n") {
			return false
		}
		return inspections.Add(1) == wanted
	}, unix.EIO)
	var operationErr error
	if scenario == "startup inspection" {
		operationErr = newAgent(n, n.dataDirectory).runNative(context.Background(), n.dataDirectory, n)
	} else {
		operationErr = n.restore(context.Background())
	}
	monitor.Stop()
	if !monitor.Hit() || operationErr == nil || !restored.Load() || n.process != nil {
		t.Fatal("failed restored-state inspection was acknowledged or started a server", monitor.Hit(), restored.Load(), operationErr)
	}
	retained, err := n.checkpointJournal()
	if err != nil || retained.Checkpoint != status.ID {
		t.Fatal("failed inspection discarded restored checkpoint authority", err)
	}
	current, err := n.Current(context.Background())
	if err != nil || current != journal.Source {
		t.Fatal("failed inspection lost the restored source executable", current, err)
	}
	if err := n.restore(context.Background()); err != nil {
		t.Fatal("restored checkpoint inspection could not be retried", err)
	}
}

func TestNativeRollbackRejectsLateDamagedSupervisorIntent(t *testing.T) {
	testsyscall.Run(t, "TestNativeLateHandoffKernelHelper", "late handoff")
}

func TestNativeLateHandoffKernelHelper(t *testing.T) {
	if os.Getenv("PIPED_TEST_SYSCALL_FAULT") != "late handoff" {
		return
	}
	n := nativeFixture(t)
	if err := os.Link(n.binary, n.previous); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(n.pending, []byte("legacy same-schema intent"), 0600); err != nil {
		t.Fatal(err)
	}
	readyFixture(t, n, "v1.0.0")
	var ready atomic.Bool
	base := n.client.Transport
	n.client.Transport = transportFunc(func(request *http.Request) (*http.Response, error) {
		response, err := base.RoundTrip(request)
		if err == nil && response.StatusCode == http.StatusOK {
			ready.Store(true)
		}
		return response, err
	})
	const damaged = `{"format":1,"unexpected":true}`
	monitor := testsyscall.NotifyWhen(t, unix.SYS_FSYNC, func(arguments [6]uint64) bool {
		path, _ := os.Readlink("/proc/self/fd/" + strconv.FormatUint(arguments[0], 10))
		if path != filepath.Dir(n.binary) || !ready.Load() {
			return false
		}
		if err := os.WriteFile(n.binary+".update-handoff", []byte(damaged), 0600); err != nil {
			t.Error(err)
		}
		return true
	}, 0)
	operationErr := n.Rollback(context.Background())
	monitor.Stop()
	if !monitor.Hit() || operationErr == nil || !ready.Load() {
		t.Fatal("late supervisor corruption was not reached or was acknowledged", monitor.Hit(), operationErr)
	}
	if contents, err := os.ReadFile(n.binary + ".update-handoff"); err != nil || string(contents) != damaged {
		t.Fatal("failed supervisor validation discarded the damaged recovery evidence", err)
	}
	current, err := n.Current(context.Background())
	if err != nil || current.Version != "v1.0.0" {
		t.Fatal("late supervisor corruption lost the recovered source", current, err)
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
}
