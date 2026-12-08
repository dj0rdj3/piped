//go:build linux

package recovery

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func TestRecoveryFilesystemFailuresCannotAcknowledgeIncompleteWork(t *testing.T) {
	for _, scenario := range []string{
		"source-root", "source-lstat", "source-open", "source-stat", "source-read", "source-swap", "source-size", "walk-read",
		"extract-root", "extract-mkdir", "extract-write", "extract-sync",
		"directory-open", "directory-sync", "cleanup-root", "cleanup-remove", "cleanup-sync", "cleanup-journal", "cleanup-final-sync",
	} {
		t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestRecoveryFilesystemKernelFaultHelper", scenario) })
	}
}

func TestRecoveryFilesystemKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	directory := os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY")
	source := filepath.Join(directory, "source")
	replacement := filepath.Join(directory, "replacement")
	for _, path := range []string{source, replacement} {
		if err := os.WriteFile(path, []byte("original data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var packed bytes.Buffer
	compressed := gzip.NewWriter(&packed)
	writer := tar.NewWriter(compressed)
	member := "manifest.json"
	if scenario == "extract-mkdir" {
		member = "plugin-data/config/state"
	}
	if err := writer.WriteHeader(&tar.Header{Name: member, Size: 2, Mode: 0600, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, "{}"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(scenario, "cleanup-") {
		for _, name := range []string{"database.jsonl.gz", "piped.db", "piped.db-wal", "piped.db-shm", restoreJournal} {
			if err := os.WriteFile(filepath.Join(directory, name), []byte("private staged data"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	number, at, errno := uintptr(unix.SYS_OPENAT), 1, unix.EIO
	var before func() error
	switch scenario {
	case "source-root", "extract-root", "directory-open", "cleanup-root":
	case "source-lstat":
		number = unix.SYS_NEWFSTATAT
	case "source-open":
		at = 2
	case "source-stat":
		number = unix.SYS_FSTAT
		at = 2
	case "source-read":
		number = unix.SYS_READ
	case "source-swap":
		at = 2
		errno = 0
		before = func() error { return os.Rename(replacement, source) }
	case "source-size":
		at = 2
		errno = 0
		before = func() error { return os.Truncate(source, 1) }
	case "walk-read":
		number = unix.SYS_GETDENTS64
	case "extract-mkdir":
		number = unix.SYS_MKDIRAT
	case "extract-write":
		number = unix.SYS_WRITE
	case "extract-sync", "directory-sync", "cleanup-sync":
		number = unix.SYS_FSYNC
	case "cleanup-remove":
		number = unix.SYS_UNLINKAT
	case "cleanup-journal":
		number = unix.SYS_UNLINKAT
		at = 5
	case "cleanup-final-sync":
		number = unix.SYS_FSYNC
		at = 2
	default:
		t.Fatal("unexpected recovery filesystem scenario")
	}
	monitor := testsyscall.Notify(t, number, at, errno, before)
	var err error
	switch {
	case strings.HasPrefix(scenario, "source-"):
		err = archiveFile(context.Background(), &archiveWriter{Writer: tar.NewWriter(io.Discard)}, directory, "source", "plugin-data/config/state")
	case scenario == "walk-read":
		err = archiveDirectory(context.Background(), &archiveWriter{Writer: tar.NewWriter(io.Discard)}, directory, "plugin-data")
	case strings.HasPrefix(scenario, "extract-"):
		err = extractArchive(context.Background(), directory, bytes.NewReader(packed.Bytes()))
	case strings.HasPrefix(scenario, "directory-"):
		err = syncDirectory(directory)
	default:
		err = finishRestore(directory)
	}
	monitor.Stop()
	if !monitor.Hit() || err == nil {
		t.Fatal("filesystem failure was acknowledged", scenario, monitor.Calls(), err)
	}
	if strings.HasPrefix(scenario, "cleanup-") && scenario != "cleanup-final-sync" {
		if _, err := os.Stat(filepath.Join(directory, restoreJournal)); err != nil {
			t.Fatal("unfinished cleanup removed recovery intent", err)
		}
	}
}
