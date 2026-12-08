//go:build linux

package recovery

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func TestRestoredDirectoryEntriesAreDurableBeforePublication(t *testing.T) {
	for _, scenario := range []string{"order", "root", "read", "sync-open", "sync", "close", "cancel", "cancel-between"} {
		t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestRestoreDirectoryKernelFaultHelper", scenario) })
	}
}

func TestRestoreDirectoryKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	directory := os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY")
	deepest := filepath.Join(directory, "plugin-data", "config")
	if err := os.MkdirAll(deepest, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deepest, "state"), []byte("retained plugin bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var leaf *os.Root
	if scenario == "close" || scenario == "sync-open" {
		var err error
		leaf, err = os.OpenRoot(deepest)
		if err != nil {
			t.Fatal(err)
		}
		defer leaf.Close()
	}
	number, at, errno := uintptr(unix.SYS_FSYNC), 1, unix.EIO
	var before func() error
	switch scenario {
	case "order":
		errno = 0
		before = func() error {
			entries, err := os.ReadDir("/proc/self/fd")
			if err != nil {
				return err
			}
			for _, entry := range entries {
				name, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
				if err == nil && name == deepest {
					return nil
				}
			}
			return fmt.Errorf("directory syncing did not start with its deepest child")
		}
	case "root":
		number = unix.SYS_OPENAT
	case "read":
		number = unix.SYS_GETDENTS64
	case "sync-open":
		number, at = unix.SYS_OPENAT, 2
	case "sync":
	case "close":
		number, at = unix.SYS_CLOSE, 2
	case "cancel":
		cancel()
		errno = 0
	case "cancel-between":
		errno = 0
		before = func() error { cancel(); return nil }
	default:
		t.Fatal("unexpected directory durability scenario")
	}
	monitor := testsyscall.Notify(t, number, at, errno, before)
	var err error
	if leaf != nil {
		err = syncRestoreDirectory(ctx, leaf, ".")
	} else {
		err = syncRestoreDirectories(ctx, directory)
	}
	monitor.Stop()
	switch scenario {
	case "order":
		if err != nil || monitor.Calls() != 3 {
			t.Fatal("not every directory was synced once", monitor.Calls(), err)
		}
	case "cancel", "cancel-between":
		if !errors.Is(err, context.Canceled) {
			t.Fatal("directory sync ignored cancellation", err)
		}
	default:
		if !monitor.Hit() || !errors.Is(err, unix.EIO) {
			t.Fatal("failed directory sync was acknowledged", monitor.Calls(), err)
		}
	}
	data, err := os.ReadFile(filepath.Join(deepest, "state"))
	if err != nil || string(data) != "retained plugin bytes" {
		t.Fatal("directory sync changed restored content", err)
	}
}
