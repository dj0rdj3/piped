//go:build linux

package recovery

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"piped/internal/config"
	"piped/internal/store"
	"piped/tests/testdatabase"
	"piped/tests/testsyscall"
)

func TestResumeFilesystemFailuresPreservePendingIntent(t *testing.T) {
	for _, scenario := range []string{"resume-root", "resume-stat", "resume-open", "resume-read"} {
		t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestResumeKernelFaultHelper", scenario) })
	}
	driver, _ := testdatabase.Settings(t)
	if driver != "sqlite" {
		for _, scenario := range []string{"resume-seek", "publish-sync"} {
			t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestResumeKernelFaultHelper", scenario) })
		}
	}
}

func TestResumeKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if !strings.HasPrefix(scenario, "resume-") && scenario != "publish-sync" {
		return
	}
	directory := os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY")
	env := filepath.Join(directory, ".env")
	if err := config.GenerateEnv(env); err != nil {
		t.Fatal(err)
	}
	var snapshot bytes.Buffer
	writer := gzip.NewWriter(&snapshot)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "database.jsonl.gz"), snapshot.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(snapshot.Bytes())
	intent := newRestoreIntent(hex.EncodeToString(digest[:]))
	var target store.Config
	if scenario == "resume-seek" || scenario == "publish-sync" {
		driver, dsn := testdatabase.Settings(t)
		if driver == "sqlite" {
			t.Fatal("server kernel fixture requires a server database")
		}
		target = store.Config{Driver: driver, DSN: dsn}
		data, err := os.ReadFile(env)
		if err != nil {
			t.Fatal(err)
		}
		data = bytes.ReplaceAll(data, []byte("PIPED_DATABASE_DRIVER=sqlite"), []byte("PIPED_DATABASE_DRIVER="+driver))
		data = bytes.ReplaceAll(data, []byte("PIPED_DATABASE_DSN=\n"), []byte("PIPED_DATABASE_DSN="+dsn+"\n"))
		if err := os.WriteFile(env, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if scenario != "publish-sync" {
		if err := writeRestoreJournal(directory, intent); err != nil {
			t.Fatal(err)
		}
	}
	number, at := uintptr(unix.SYS_OPENAT), 1
	switch scenario {
	case "resume-root":
	case "resume-stat":
		number = unix.SYS_NEWFSTATAT
	case "resume-open":
		at = 2
	case "resume-read":
		number = unix.SYS_READ
	case "resume-seek":
		number = unix.SYS_LSEEK
	case "publish-sync":
		number = unix.SYS_FSYNC
		at = 2
	default:
		t.Fatal("unexpected pending recovery fault")
	}
	destination := filepath.Join(t.TempDir(), "not-published")
	monitor := testsyscall.Notify(t, number, at, unix.EIO, nil)
	var result error
	if scenario == "publish-sync" {
		result = publishServerRestore(context.Background(), directory, destination, intent.SnapshotSHA256, target)
	} else {
		result = Resume(context.Background(), env)
	}
	monitor.Stop()
	if !monitor.Hit() || result == nil {
		t.Fatal("pending recovery IO failure acknowledged", scenario, monitor.Calls(), result)
	}
	if scenario != "publish-sync" && !errors.Is(result, unix.EIO) {
		t.Fatal("pending recovery lost IO failure", scenario, result)
	}
	if _, err := os.Stat(filepath.Join(directory, restoreJournal)); err != nil {
		t.Fatal("failed operation discarded pending intent", err)
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed operation published installation", err)
	}
}
