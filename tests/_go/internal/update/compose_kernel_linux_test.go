//go:build linux

package update

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func TestComposeKernelFailureContracts(t *testing.T) {
	for _, scenario := range []string{
		"root-open", "pin-stat-path", "pin-open", "pin-stat-file", "pin-read", "pin-mode-swap", "pin-inode-swap", "pin-growth",
		"write-open", "write-data", "write-sync", "write-close", "write-rename", "write-directory-open", "write-directory-sync", "directory-open",
	} {
		testsyscall.Run(t, "TestComposeKernelFailureHelper", scenario)
	}
}

func TestComposeKernelFailureHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	directory := os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY")
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "compose.yaml"), []byte("services: {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "compose.override.yaml")
	before := composeDocumentFixture("homelab", composeOldDigest)
	after := composeDocumentFixture("homelab", composeNewDigest)
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	number, at, errno := uintptr(unix.SYS_OPENAT), 1, unix.EIO
	var boundary func() error
	switch scenario {
	case "pin-stat-path":
		number = unix.SYS_NEWFSTATAT
	case "pin-stat-file":
		number = unix.SYS_FSTAT
	case "pin-read":
		number = unix.SYS_READ
	case "pin-mode-swap":
		errno = 0
		boundary = func() error { return os.Chmod(path, 0644) }
	case "pin-inode-swap":
		errno = 0
		boundary = func() error {
			if err := os.Rename(path, filepath.Join(directory, "old-pin")); err != nil {
				return err
			}
			return os.WriteFile(path, before, 0600)
		}
	case "pin-growth":
		errno = 0
		boundary = func() error { return os.WriteFile(path, bytes.Repeat([]byte{'x'}, 4097), 0600) }
	case "write-data":
		number = unix.SYS_WRITE
	case "write-sync":
		number = unix.SYS_FSYNC
	case "write-close":
		number = unix.SYS_CLOSE
	case "write-rename":
		number = unix.SYS_RENAMEAT
	case "write-directory-open":
		at = 2
	case "write-directory-sync":
		number, at = unix.SYS_FSYNC, 2
	}
	monitor := testsyscall.Notify(t, number, at, errno, boundary)
	switch {
	case scenario == "root-open":
		var opened *os.Root
		opened, err = composeRoot(directory)
		if opened != nil {
			opened.Close()
		}
	case scenario == "directory-open":
		err = syncRoot(root)
	case strings.HasPrefix(scenario, "pin-"):
		_, err = readComposeOverride(root)
	default:
		err = atomicState(root, "compose.override.yaml", after)
	}
	monitor.Stop()
	if !monitor.Hit() || err == nil {
		t.Fatal("intended filesystem failure was not rejected", scenario, monitor.Hit(), err)
	}
	if strings.HasPrefix(scenario, "write-") {
		actual, readErr := os.ReadFile(path)
		if readErr != nil || !bytes.Equal(actual, before) && !bytes.Equal(actual, after) {
			t.Fatal("failed atomic replacement exposed missing or partial desired state", scenario, readErr)
		}
		entries, readErr := os.ReadDir(directory)
		if readErr != nil {
			t.Fatal(readErr)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".piped-update-") {
				t.Fatal("failure left an uncommitted temporary file", entry.Name())
			}
		}
	}
	if scenario == "pin-stat-path" && !errors.Is(err, unix.EIO) {
		t.Fatal("metadata failure was changed into a missing file", err)
	}
}
