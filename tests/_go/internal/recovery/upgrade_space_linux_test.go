//go:build linux

package recovery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/pem"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"piped/internal/config"
	"piped/tests/testsyscall"
)

func TestCheckpointPreflightFilesystemFailuresNeverChangeTheInstallation(t *testing.T) {
	for _, boundary := range []string{"open", "stat", "lstat", "read", "readdir", "statfs"} {
		t.Run(boundary, func(t *testing.T) {
			report := filepath.Join(t.TempDir(), "calls")
			t.Setenv("PIPED_PREFLIGHT_FAULT_REPORT", report)
			t.Setenv("PIPED_PREFLIGHT_FAULT_AT", "0")
			testsyscall.Run(t, "TestCheckpointPreflightKernelHelper", boundary)
			data, err := os.ReadFile(report)
			if err != nil {
				t.Fatal(err)
			}
			count, err := strconv.Atoi(string(data))
			if err != nil || count == 0 {
				t.Fatal("successful metadata control did not reach its filesystem boundary", count, err)
			}
			for at := 1; at <= count; at++ {
				t.Run(strconv.Itoa(at), func(t *testing.T) {
					t.Setenv("PIPED_PREFLIGHT_FAULT_AT", strconv.Itoa(at))
					testsyscall.Run(t, "TestCheckpointPreflightKernelHelper", boundary)
				})
			}
		})
	}
}

func TestCheckpointPreflightCancellationStopsMetadataTraversal(t *testing.T) {
	t.Setenv("PIPED_PREFLIGHT_FAULT_AT", "1")
	testsyscall.Run(t, "TestCheckpointPreflightKernelHelper", "cancel")
}

func TestCheckpointPreflightKernelHelper(t *testing.T) {
	boundary := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if boundary == "" {
		return
	}
	numbers := map[string]uintptr{"open": unix.SYS_OPENAT, "stat": unix.SYS_FSTAT, "lstat": unix.SYS_NEWFSTATAT, "read": unix.SYS_READ, "readdir": unix.SYS_GETDENTS64, "statfs": unix.SYS_STATFS}
	number, found := numbers[boundary]
	if boundary == "cancel" {
		number, found = unix.SYS_GETDENTS64, true
	}
	if !found {
		t.Fatal("unknown preflight filesystem boundary")
	}
	at, err := strconv.Atoi(os.Getenv("PIPED_PREFLIGHT_FAULT_AT"))
	if err != nil {
		t.Fatal(err)
	}
	env := upgradeKernelInstallation(t)
	settings, err := config.LoadConfiguration(env)
	if err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{"plugins/archive.piped-plugin": "reviewed package", "plugin-data/configuration/state": "retained state", ".piped-plugins-v1.0.0.json": "verified identity"} {
		filename := filepath.Join(settings.DataDirectory, name)
		if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	server.Close()
	ca := filepath.Join(settings.DataDirectory, "operator-ca.pem")
	if err := os.WriteFile(ca, certificate, 0600); err != nil {
		t.Fatal(err)
	}
	document, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	document = bytes.Replace(document, []byte("PIPED_PLUGIN_CA_FILE=\n"), []byte("PIPED_PLUGIN_CA_FILE="+ca+"\n"), 1)
	if err := os.WriteFile(env, document, 0600); err != nil {
		t.Fatal(err)
	}
	snapshot := func() map[string][32]byte {
		t.Helper()
		files := map[string][32]byte{}
		if err := filepath.WalkDir(settings.DataDirectory, func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			data, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			files[name] = sha256.Sum256(data)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return files
	}
	before := snapshot()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var monitor *testsyscall.Monitor
	if boundary == "cancel" {
		monitor = testsyscall.NotifyWhen(t, number, func(arguments [6]uint64) bool {
			filename, err := os.Readlink("/proc/self/fd/" + strconv.FormatUint(arguments[0], 10))
			if err == nil && strings.HasPrefix(filename, settings.PluginDirectory) {
				cancel()
				return true
			}
			return false
		}, unix.EIO)
	} else {
		monitor = testsyscall.Notify(t, number, at, unix.EIO, nil)
	}
	operationErr := PreflightUpgradeSpace(ctx, env)
	monitor.Stop()
	if boundary == "cancel" && !errors.Is(operationErr, context.Canceled) {
		t.Fatal("cancelled preflight continued metadata traversal", operationErr)
	}
	count := monitor.Calls()
	if at == 0 && operationErr != nil {
		t.Fatal("read-only preflight control failed", operationErr)
	}
	if at != 0 && !monitor.Hit() {
		t.Fatal("metadata fault was not reached", boundary, at, count)
	}
	// A metadata failure can be safely ignored only by a library that retries
	// successfully. The observable contract is unchanged files and no authority.
	after := snapshot()
	if len(after) != len(before) {
		t.Fatal("read-only preflight created or removed installation files", operationErr)
	}
	for name, digest := range before {
		if after[name] != digest {
			t.Fatal("metadata failure changed installation bytes", name, operationErr)
		}
	}
	if _, err := os.Stat(filepath.Join(settings.DataDirectory, upgradeDirectory)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("read-only preflight created recovery authority", err)
	}
	if err := PreflightUpgradeSpace(context.Background(), env); err != nil {
		t.Fatal("inspection could not be repeated after a transient metadata fault", err)
	}
	if at == 0 {
		if err := os.WriteFile(os.Getenv("PIPED_PREFLIGHT_FAULT_REPORT"), []byte(strconv.Itoa(count)), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
