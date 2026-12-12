//go:build linux

package recovery

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"piped/internal/config"
	"piped/tests/testsyscall"
)

func TestUpgradePathValidationRefusesAnUnavailableExecutableIdentity(t *testing.T) {
	testsyscall.Run(t, "TestCheckpointExecutableIdentityFaultHelper", "checkpoint-executable")
}

func TestCheckpointExecutableIdentityFaultHelper(t *testing.T) {
	if os.Getenv("PIPED_TEST_SYSCALL_FAULT") != "checkpoint-executable" {
		return
	}
	base := t.TempDir()
	settings := &config.Configuration{DataDirectory: base, DatabaseDriver: "sqlite", DatabasePath: filepath.Join(base, "piped.db"), PluginDirectory: filepath.Join(base, "plugins")}
	if err := ValidateInstallationPaths(settings, filepath.Join(base, ".env")); err != nil {
		t.Fatal("valid executable identity control failed", err)
	}
	monitor := testsyscall.Notify(t, unix.SYS_READLINKAT, 1, unix.EIO, nil)
	err := ValidateInstallationPaths(settings, filepath.Join(base, ".env"))
	monitor.Stop()
	if !monitor.Hit() || !errors.Is(err, unix.EIO) {
		t.Fatal("missing executable identity did not close path validation", monitor.Hit(), err)
	}
	if _, err := os.Lstat(filepath.Join(base, ".piped-upgrade")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed validation created recovery authority", err)
	}
}
