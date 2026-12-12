package update

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func TestOfficialPluginFilesystemFaultsCannotApproveUnverifiedCode(t *testing.T) {
	for _, scenario := range []string{"root", "lstat", "open", "stat", "swap", "permissions", "read", "stage", "prune-root", "prune-list", "prune-remove"} {
		t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestOfficialPluginKernelFaultHelper", scenario) })
	}
}

func TestOfficialPluginKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	directory := os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY")
	archive := officialArchive(t, "fixture", "1.0.0")
	snapshot := officialPlugins{Version: "v1.0.0", Packages: map[string][]byte{"fixture": archive}}
	data, _ := json.Marshal(snapshot)
	path := filepath.Join(directory, officialSnapshotName("v1.0.0"))
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	spare := filepath.Join(directory, "spare")
	if err := os.WriteFile(spare, data, 0600); err != nil {
		t.Fatal(err)
	}
	client := officialHTTP(t, officialBundle(t, snapshot.Packages), officialBundle(t, snapshot.Packages))
	number, at, errno := uintptr(unix.SYS_OPENAT), 1, unix.EIO
	var before func() error
	switch scenario {
	case "root", "prune-root":
	case "lstat":
		number = unix.SYS_NEWFSTATAT
	case "open":
		at = 2
	case "stat":
		number = unix.SYS_FSTAT
		at = 2
	case "swap":
		at = 2
		errno = 0
		before = func() error { return os.Rename(spare, path) }
	case "permissions":
		at = 2
		errno = 0
		before = func() error { return os.Chmod(path, 0644) }
	case "read":
		number = unix.SYS_READ
	case "stage":
		number = unix.SYS_WRITE
	case "prune-list":
		number = unix.SYS_GETDENTS64
	case "prune-remove":
		number = unix.SYS_UNLINKAT
	default:
		t.Fatal("unknown plugin filesystem scenario", scenario)
	}
	monitor := testsyscall.Notify(t, number, at, errno, before)
	var err error
	if scenario == "stage" {
		err = prepareOfficialPlugins(fixtureProofContext(context.Background(), client, "v1.0.0", "v1.0.1"), client, directory, "v1.0.0", "v1.0.1")
	} else if len(scenario) > 6 && scenario[:6] == "prune-" {
		err = pruneOfficialPlugins(directory, "v1.0.1", "v1.0.2")
	} else {
		_, err = OfficialPluginUpdates(directory, "v1.0.0")
	}
	monitor.Stop()
	if !monitor.Hit() || err == nil {
		t.Fatal("filesystem boundary did not fail closed", scenario, monitor.Calls(), err)
	}
}
