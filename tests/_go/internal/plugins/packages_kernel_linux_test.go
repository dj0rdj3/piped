//go:build linux

package plugins

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func TestPackageLoaderRejectsFilesystemFailures(t *testing.T) {
	for _, scenario := range []string{"listing open", "listing read", "archive open", "archive read", "archive close"} {
		t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestPackageFilesystemFaultHelper", scenario) })
	}
}
func TestPackageFilesystemFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	var number uintptr
	at := 1
	switch scenario {
	case "listing open":
		number = unix.SYS_OPENAT
		at = 2
	case "listing read":
		number = unix.SYS_GETDENTS64
	case "archive open":
		number = unix.SYS_OPENAT
		at = 3
	case "archive read":
		number = unix.SYS_READ
	case "archive close":
		number = unix.SYS_CLOSE
	default:
		return
	}
	directory := os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY")
	m := manifest()
	m.Backend = ""
	m.Actions = nil
	if err := os.WriteFile(filepath.Join(directory, "fixture.piped-plugin"), archive(t, m, nil), 0600); err != nil {
		t.Fatal(err)
	}
	monitor := testsyscall.Notify(t, number, at, unix.EIO, nil)
	defer monitor.Stop()
	packages, err := loadPackages(directory, nil, nil)
	if err == nil || packages != nil || !monitor.Hit() {
		t.Fatal("filesystem failure returned installed packages", scenario, monitor.Calls(), err)
	}
	if scenario == "listing open" || scenario == "listing read" || scenario == "archive open" {
		if !errors.Is(err, unix.EIO) {
			t.Fatal("filesystem cause lost", scenario, err)
		}
	}
}
