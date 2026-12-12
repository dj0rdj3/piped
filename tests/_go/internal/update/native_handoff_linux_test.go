//go:build linux

package update

import (
	"context"
	"errors"
	"os"
	"testing"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func TestNativeSupervisorDurableStateFailuresKeepRecovery(t *testing.T) {
	for _, scenario := range []string{"save rollback", "commit cleanup"} {
		testsyscall.Run(t, "TestNativeSupervisorStateFaultHelper", scenario)
	}
}

func TestNativeSupervisorStateFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	n, state := preparedNativeHandoff(t)
	if scenario == "save rollback" {
		monitor := testsyscall.Notify(t, unix.SYS_FSYNC, 1, unix.EIO, nil)
		err := n.rollbackNativeHandoff(context.Background())
		monitor.Stop()
		if !monitor.Hit() || err == nil {
			t.Fatal("rollback durability fault was not rejected", monitor.Hit(), err)
		}
		retained, err := n.handoffState()
		if err != nil || retained.Phase != "candidate" {
			t.Fatal("failed publication changed recovery authority", retained, err)
		}
		if err := n.rollbackNativeHandoff(context.Background()); err != nil {
			t.Fatal("failed rollback publication could not retry", err)
		}
	} else if scenario == "commit cleanup" {
		n.supervisorVersion = state.Candidate
		// Atomic publication probes the already renamed temporary name as a
		// file and directory, then removes pending and finally the handoff.
		monitor := testsyscall.Notify(t, unix.SYS_UNLINKAT, 4, unix.EIO, nil)
		_, err := n.resumeNativeHandoff(context.Background(), newAgent(n, n.dataDirectory), n.dataDirectory)
		monitor.Stop()
		if !monitor.Hit() || err == nil {
			t.Fatal("commit cleanup fault was not surfaced", monitor.Hit(), err)
		}
		if _, err := os.Stat(n.pending); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("fixture missed the final cleanup boundary", err)
		}
		if _, err := n.handoffState(); err != nil {
			t.Fatal("failed final cleanup lost repeatable recovery", err)
		}
		if err := n.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := n.resumeNativeHandoff(context.Background(), newAgent(n, n.dataDirectory), n.dataDirectory); err != nil {
			t.Fatal("second startup could not finish interrupted commitment", err)
		}
	} else {
		t.Fatal("unknown native supervisor fault scenario", scenario)
	}
}
