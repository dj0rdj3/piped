//go:build linux

package recovery

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"piped/internal/config"
	"piped/internal/store"
	"piped/tests/testidentity"
	"piped/tests/testsyscall"
)

func TestRecoveryFilesystemFailuresNeverPublishPartialInstallations(t *testing.T) {
	// These filesystem contracts run against local SQLite. Server transaction
	// failures have their own database matrix and do not need repeated disk copies.
	if os.Getenv("PIPED_TEST_DATABASE_CONFIG") != "" {
		t.Skip("local filesystem contracts run in the native profiles")
	}
	env, host := installationDatabase(t, "sqlite", "")
	settings, err := config.LoadConfiguration(env)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(context.Background(), settings.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	account, err := db.UserByName(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	testidentity.Session(t, db, account.User, "source-oracle")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "source.piped-backup")
	if err := Export(context.Background(), env, archive, "development", []byte("pipeline recovery fixture secret")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_RECOVERY_SOURCE_ENV", env)
	t.Setenv("PIPED_RECOVERY_SOURCE_ARCHIVE", archive)
	t.Setenv("PIPED_RECOVERY_SOURCE_HOST", host)
	for _, operation := range []string{"export", "restore"} {
		for _, boundary := range []string{"open", "stat", "lstat", "seek", "read", "write", "close", "mkdir", "sync", "link", "rename", "remove"} {
			t.Run(operation+"/"+boundary, func(t *testing.T) {
				report := filepath.Join(t.TempDir(), "boundaries")
				t.Setenv("PIPED_RECOVERY_FAULT_REPORT", report)
				t.Setenv("PIPED_RECOVERY_FAULT_AT", "0")
				testsyscall.Run(t, "TestRecoveryPipelineKernelFaultHelper", operation+":"+boundary)
				data, err := os.ReadFile(report)
				if err != nil {
					t.Fatal(err)
				}
				count, err := strconv.Atoi(string(data))
				if err != nil {
					t.Fatal(err)
				}
				for at := 1; at <= count; at++ {
					t.Run(strconv.Itoa(at), func(t *testing.T) {
						t.Setenv("PIPED_RECOVERY_FAULT_AT", strconv.Itoa(at))
						testsyscall.Run(t, "TestRecoveryPipelineKernelFaultHelper", operation+":"+boundary)
					})
				}
				if operation == "restore" && boundary == "sync" {
					t.Run("cancel-before-publication", func(t *testing.T) {
						if count < 2 {
							t.Fatal("positive control did not sync the stage and publication")
						}
						t.Setenv("PIPED_RECOVERY_FAULT_AT", strconv.Itoa(count-1))
						t.Setenv("PIPED_RECOVERY_CANCEL", "1")
						testsyscall.Run(t, "TestRecoveryPipelineKernelFaultHelper", operation+":"+boundary)
					})
				}
			})
		}
	}
}

func TestRecoveryPipelineKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if !strings.Contains(scenario, ":") {
		return
	}
	operation, boundary, _ := strings.Cut(scenario, ":")
	numbers := map[string]uintptr{"open": unix.SYS_OPENAT, "stat": unix.SYS_FSTAT, "lstat": unix.SYS_NEWFSTATAT, "seek": unix.SYS_LSEEK, "read": unix.SYS_READ, "write": unix.SYS_WRITE, "close": unix.SYS_CLOSE, "mkdir": unix.SYS_MKDIRAT, "sync": unix.SYS_FSYNC, "link": unix.SYS_LINKAT, "rename": unix.SYS_RENAMEAT, "remove": unix.SYS_UNLINKAT}
	number, ok := numbers[boundary]
	if !ok {
		t.Fatal("unexpected pipeline boundary")
	}
	at, err := strconv.Atoi(os.Getenv("PIPED_RECOVERY_FAULT_AT"))
	if err != nil {
		t.Fatal(err)
	}
	env := os.Getenv("PIPED_RECOVERY_SOURCE_ENV")
	archive := os.Getenv("PIPED_RECOVERY_SOURCE_ARCHIVE")
	host := os.Getenv("PIPED_RECOVERY_SOURCE_HOST")
	directory := os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY")
	output := filepath.Join(directory, "export.piped-backup")
	destination := filepath.Join(directory, "new-parent", "restored", ".env")
	password := []byte("pipeline recovery fixture secret")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errno := unix.EIO
	var before func() error
	cancellation := os.Getenv("PIPED_RECOVERY_CANCEL") == "1"
	if cancellation {
		errno = 0
		before = func() error { cancel(); return nil }
	}
	monitor := testsyscall.Notify(t, number, at, errno, before)
	if operation == "export" {
		err = Export(ctx, env, output, "development", password)
	} else {
		err = Restore(ctx, archive, destination, password, store.Config{})
	}
	monitor.Stop()
	count := monitor.Calls()
	if at == 0 && err != nil {
		t.Fatal("positive recovery control failed", err)
	}
	if at != 0 && !monitor.Hit() {
		t.Fatal("pipeline fault was not reached", operation, boundary, at, count)
	}
	if cancellation {
		if !errors.Is(err, context.Canceled) {
			t.Fatal("publication did not report caller cancellation", err)
		}
		if _, statErr := os.Stat(filepath.Dir(destination)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatal("cancelled restore published installation", statErr)
		}
	}
	if operation == "export" {
		if _, statErr := os.Stat(output); statErr == nil {
			check := filepath.Join(t.TempDir(), "check", ".env")
			if err := Restore(context.Background(), output, check, password, store.Config{}); err != nil {
				t.Fatal("partial export was published", boundary, at, err)
			}
			verifyPipelineInstallation(t, check, host, false)
		} else if !errors.Is(statErr, os.ErrNotExist) || err == nil {
			t.Fatal("export acknowledged a missing artifact", statErr, err)
		}
	} else if _, statErr := os.Stat(filepath.Dir(destination)); statErr == nil {
		verifyPipelineInstallation(t, destination, host, false)
	} else if !errors.Is(statErr, os.ErrNotExist) || err == nil {
		t.Fatal("restore acknowledged a missing installation", statErr, err)
	}
	verifyPipelineInstallation(t, env, host, true)
	if err := os.WriteFile(os.Getenv("PIPED_RECOVERY_FAULT_REPORT"), []byte(strconv.Itoa(count)), 0600); err != nil {
		t.Fatal(err)
	}
}

func verifyPipelineInstallation(t *testing.T, env, host string, source bool) {
	t.Helper()
	ctx := context.Background()
	settings, err := config.LoadConfiguration(env)
	if err != nil {
		t.Fatal("published configuration is unusable", err)
	}
	db, err := store.Open(ctx, settings.DatabasePath)
	if err != nil {
		t.Fatal("installation database is unusable", err)
	}
	defer db.Close()
	if err := db.VerifyVault(ctx, settings.Vault); err != nil {
		t.Fatal("installation key or encrypted data changed", err)
	}
	account, err := db.UserByName(ctx, "admin")
	if err != nil || account.ID != 1 || account.PasswordHash == "" {
		t.Fatal("installation account changed", err)
	}
	actor, err := db.Session(ctx, "source-oracle", time.Now().Unix())
	if !source {
		actor = testidentity.Session(t, db, account.User, fmt.Sprint("restored-oracle-", os.Getpid()))
		err = nil
	}
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := db.Hosts(ctx, actor)
	if err != nil || len(hosts) != 1 || hosts[0].ID != host || !hosts[0].HasPassword {
		t.Fatal("installation records changed", err)
	}
	for _, name := range []string{"plugins/example.piped-plugin", "plugin-data/config-one/state", ".piped-plugins-v1.0.0-beta5.json"} {
		if data, err := os.ReadFile(filepath.Join(filepath.Dir(env), name)); err != nil || len(data) == 0 {
			t.Fatal("installation file was lost", name, err)
		}
	}
}
