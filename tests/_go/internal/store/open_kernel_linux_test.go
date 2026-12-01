//go:build linux

package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func TestDatabasePermissionAndCloseFailuresCannotReturnUsableStore(t *testing.T) {
	for _, scenario := range []string{"database chmod", "database close"} {
		t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestDatabaseOpenKernelFaultHelper", scenario) })
	}
}
func TestDatabaseOpenKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario != "database chmod" && scenario != "database close" {
		return
	}
	directory := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "piped.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	probe, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	descriptor := uint32(probe.Fd())
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	if scenario == "database chmod" {
		testsyscall.Deny(t, unix.SYS_FCHMOD, unix.EIO, -1, 0)
	} else {
		testsyscall.Deny(t, unix.SYS_CLOSE, unix.EIO, 0, descriptor)
	}
	db, err := Open(context.Background(), path)
	if db != nil || !errors.Is(err, unix.EIO) {
		if db != nil {
			db.Close()
		}
		t.Fatal("failed file permission/durability stage returned usable database", scenario, err)
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatal("failed database open changed file privacy", err)
	}
}

func TestDatabaseDirectoryMetadataAndExecutionLockFailuresFailClosed(t *testing.T) {
	for _, scenario := range []string{"directory metadata", "execution flock"} {
		t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestDatabaseMetadataKernelFaultHelper", scenario) })
	}
}
func TestDatabaseMetadataKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario != "directory metadata" && scenario != "execution flock" {
		return
	}
	directory := filepath.Join(os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY"), "private")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "piped.db")
	if scenario == "execution flock" {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		testsyscall.Deny(t, unix.SYS_FLOCK, unix.EIO, -1, 0)
		release, err := lockSQLiteExecution(path)
		if release != nil || !errors.Is(err, unix.EIO) {
			t.Fatal("failed flock granted execution authority", err)
		}
		return
	}
	monitor := testsyscall.Notify(t, unix.SYS_NEWFSTATAT, 2, unix.EIO, nil)
	defer monitor.Stop()
	db, err := Open(context.Background(), path)
	if db != nil || !errors.Is(err, unix.EIO) || !monitor.Hit() {
		t.Fatal("unknown directory privacy returned usable database", monitor.Calls(), err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unverified directory was mutated", err)
	}
}
