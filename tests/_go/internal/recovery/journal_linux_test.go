//go:build linux

package recovery

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"piped/tests/testsyscall"
	"strings"
	"testing"
)

func TestRestoreJournalCannotAcknowledgeFailedDurability(t *testing.T) {
	for _, scenario := range []string{"write", "sync", "close"} {
		t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestRestoreJournalKernelFaultHelper", scenario) })
	}
}

func TestRestoreJournalKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	number := uintptr(unix.SYS_FSYNC)
	switch scenario {
	case "write":
		number = unix.SYS_WRITE
	case "close":
		number = unix.SYS_CLOSE
	case "sync":
	default:
		t.Fatal("unexpected journal fault scenario")
	}
	monitor := testsyscall.Notify(t, number, 1, unix.EIO, nil)
	err := writeRestoreJournal(os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY"), newRestoreIntent(strings.Repeat("a", 64)))
	monitor.Stop()
	if !monitor.Hit() || !errors.Is(err, unix.EIO) {
		t.Fatal("journal durability failure was acknowledged", scenario, monitor.Calls(), err)
	}
}
