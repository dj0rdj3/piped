//go:build linux

package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"piped/internal/store"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func TestStorageDirectoryKernelFailuresAndReplacementFailClosed(t *testing.T) {
	for _, scenario := range []string{"base lstat", "base open", "base identity", "base replacement", "entry lstat", "entry identity", "directory read", "plugin open", "unsafe orphan"} {
		t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestStorageDirectoryKernelFaultHelper", scenario) })
	}
}
func TestStorageDirectoryKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	switch scenario {
	case "base lstat", "base open", "base identity", "base replacement", "entry lstat", "entry identity", "directory read", "plugin open", "unsafe orphan":
	default:
		return
	}
	path := filepath.Join(os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY"), "private")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if scenario == "directory read" {
		root, err := os.OpenRoot(path)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		testsyscall.Deny(t, unix.SYS_GETDENTS64, unix.EIO, -1, 0)
		if _, err := storageNames(root); !errors.Is(err, unix.EIO) {
			t.Fatal("failed directory iteration accepted", err)
		}
		return
	}
	number := uintptr(unix.SYS_NEWFSTATAT)
	at := 2
	expected := error(unix.EIO)
	var before func() error
	reject := unix.EIO
	switch scenario {
	case "base open":
		number = unix.SYS_OPENAT
		at = 1
	case "base identity":
		at = 3
		expected = errStorage
	case "base replacement":
		number = unix.SYS_OPENAT
		at = 1
		reject = 0
		expected = errStorage
		before = func() error {
			if err := os.Rename(path, path+"-old"); err != nil {
				return err
			}
			return os.Mkdir(path, 0700)
		}
	case "plugin open":
		number = unix.SYS_OPENAT
		at = 2
	case "unsafe orphan":
		child := filepath.Join(path, "fixture")
		if err := os.Mkdir(child, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(child, ".piped-write-invalid"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		m := &Manager{config: Config{DataDirectory: path}}
		e := newEntry(&Package{Enabled: true, Manifest: storageManifest()})
		if err := m.openStorage(e); err == nil {
			t.Fatal("unsafe abandoned write accepted")
		}
		if e.storage != nil {
			e.storage.Close()
		}
		return
	case "entry lstat":
		at = 4
	case "entry identity":
		at = 5
		expected = errStorage
	}
	monitor := testsyscall.Notify(t, number, at, reject, before)
	defer monitor.Stop()
	if scenario == "entry lstat" || scenario == "entry identity" || scenario == "plugin open" {
		m := &Manager{config: Config{DataDirectory: path}}
		entry := newEntry(&Package{Enabled: true, Manifest: storageManifest()})
		err := m.openStorage(entry)
		if entry.storage != nil {
			entry.storage.Close()
		}
		if !errors.Is(err, expected) || !monitor.Hit() {
			t.Fatal("plugin directory failure bypassed identity checks", scenario, monitor.Calls(), err)
		}
		return
	}
	root, err := privateDirectory(path)
	if root != nil {
		root.Close()
	}
	if root != nil || !errors.Is(err, expected) || !monitor.Hit() {
		t.Fatal("private directory failure returned usable root", scenario, monitor.Calls(), err)
	}
}

func TestStorageOperationKernelFailuresPreserveCommittedFiles(t *testing.T) {
	for _, scenario := range []string{"inventory lstat", "cleanup lstat", "inline write error", "delete cancelled", "commit close error", "commit cancelled"} {
		t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestStorageOperationKernelFaultHelper", scenario) })
	}
}
func TestStorageOperationKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	switch scenario {
	case "inventory lstat", "cleanup lstat", "inline write error", "delete cancelled", "commit close error", "commit cancelled":
	default:
		return
	}
	path := filepath.Join(os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY"), "private")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("state", []byte("committed"), 0600); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{config: Config{Authorize: func(context.Context, store.Actor, string) error { return nil }}}
	configuration := newEntry(&Package{Manifest: storageManifest(), Enabled: true})
	configuration.storage = root
	call := &invocation{entry: configuration}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if scenario == "inventory lstat" || scenario == "cleanup lstat" {
		if scenario == "cleanup lstat" {
			if err := root.WriteFile(".piped-write-0123456789abcdef0123456789abcdef", nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		monitor := testsyscall.Notify(t, unix.SYS_NEWFSTATAT, 1, unix.EIO, nil)
		defer monitor.Stop()
		if scenario == "inventory lstat" {
			_, _, err = storageFiles(root, "")
		} else {
			err = cleanInterruptedWrites(root)
		}
		if !errors.Is(err, unix.EIO) || !monitor.Hit() {
			t.Fatal("failed file metadata read was accepted", scenario, err)
		}
		return
	}
	if strings.HasPrefix(scenario, "commit ") {
		handle := streamControl(t, manager, call, ctx, "storage.open-write", map[string]string{"name": "state"})
		stream := call.streams[handle]
		n, err := stream.file.Write([]byte("replacement"))
		if err != nil || n != 11 {
			t.Fatal("valid staging fixture failed", err)
		}
		stream.position = int64(n)
		failure := unix.EIO
		var before func() error
		if scenario == "commit cancelled" {
			failure = 0
			before = func() error { cancel(); return nil }
		}
		// The inventory reader closes first; the second close is the staged file.
		monitor := testsyscall.Notify(t, unix.SYS_CLOSE, 2, failure, before)
		defer monitor.Stop()
		data, _ := json.Marshal(map[string]uint32{"handle": handle})
		_, err = manager.storageCall(ctx, call, "storage.commit-write", data)
		if err == nil || !monitor.Hit() {
			t.Fatal("interrupted commit reported success", scenario, err)
		}
	} else {
		number := uintptr(unix.SYS_WRITE)
		failure := unix.ENOSPC
		var before func() error
		method := "storage.write"
		data := json.RawMessage(`{"name":"state","data":"bmV3"}`)
		if scenario == "delete cancelled" {
			number = unix.SYS_GETDENTS64
			failure = 0
			before = func() error { cancel(); return nil }
			method = "storage.delete"
			data = json.RawMessage(`{"name":"state"}`)
		}
		monitor := testsyscall.Notify(t, number, 1, failure, before)
		defer monitor.Stop()
		_, err = manager.storageCall(ctx, call, method, data)
		if err == nil || !monitor.Hit() {
			t.Fatal("interrupted inline mutation reported success", scenario, err)
		}
	}
	value, err := root.ReadFile("state")
	if err != nil || string(value) != "committed" {
		t.Fatal("failed operation replaced committed data", scenario, err)
	}
	names, err := storageNames(root)
	if err != nil || len(names) != 1 || names[0] != "state" || len(call.streams) != 0 || call.staging != nil {
		t.Fatal("failed operation retained staging data or capabilities", scenario, names, err)
	}
}

func TestReadStreamRechecksMetadataAfterOpeningFile(t *testing.T) {
	for _, scenario := range []string{"read became public", "read grew past quota", "read stat failed"} {
		t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestReadStreamReplacementFaultHelper", scenario) })
	}
}
func TestReadStreamReplacementFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	switch scenario {
	case "read became public", "read grew past quota", "read stat failed":
	default:
		return
	}
	path := os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY")
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("state", []byte("committed"), 0600); err != nil {
		t.Fatal(err)
	}
	number := uintptr(unix.SYS_OPENAT)
	at := 2
	failure := unix.Errno(0)
	before := func() error { return os.Chmod(filepath.Join(path, "state"), 0644) }
	if scenario == "read grew past quota" {
		before = func() error { return os.Truncate(filepath.Join(path, "state"), 1073741825) }
	}
	if scenario == "read stat failed" {
		number = unix.SYS_FSTAT
		at = 1
		failure = unix.EIO
		before = nil
	}
	monitor := testsyscall.Notify(t, number, at, failure, before)
	defer monitor.Stop()
	call := &invocation{entry: &entry{storage: root}}
	stream, err := openStorageFile(call, "state", false)
	if stream != nil || err == nil || !monitor.Hit() {
		t.Fatal("changed metadata returned read capability", scenario, monitor.Calls(), err)
	}
}
