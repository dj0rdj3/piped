//go:build linux

package config

import (
	"bytes"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func caFixture(t *testing.T) []byte {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
}

func TestOperatorCAReadReturnsAnIndependentValidatedSnapshot(t *testing.T) {
	certificate := caFixture(t)
	filename := filepath.Join(t.TempDir(), "operator.pem")
	if err := os.WriteFile(filename, certificate, 0644); err != nil {
		t.Fatal(err)
	}
	data, err := ReadPluginCAFile(filename)
	if err != nil || !bytes.Equal(data, certificate) {
		t.Fatal("valid operator certificate changed", err)
	}
	data[0] ^= 1
	unchanged, err := os.ReadFile(filename)
	if err != nil || !bytes.Equal(unchanged, certificate) {
		t.Fatal("caller mutation changed operator trust", err)
	}
	for _, name := range []string{"", "relative.pem", filename + ".missing", filepath.Dir(filename)} {
		if data, err := ReadPluginCAFile(name); err == nil || len(data) != 0 {
			t.Fatal("unsafe CA selection returned trust material", name, err)
		}
	}
}

func TestOperatorCAReadRejectsFilesystemFailuresAndConcurrentReplacement(t *testing.T) {
	for _, scenario := range []string{"open", "stat", "read", "replace", "permissions", "grow"} {
		t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestOperatorCAKernelFaultHelper", scenario) })
	}
}

func TestOperatorCAKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	directory := os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY")
	filename := filepath.Join(directory, "operator.pem")
	replacement := filepath.Join(directory, "replacement.pem")
	certificate := caFixture(t)
	for _, name := range []string{filename, replacement} {
		if err := os.WriteFile(name, certificate, 0600); err != nil {
			t.Fatal(err)
		}
	}
	number, errno := uintptr(unix.SYS_OPENAT), unix.EIO
	var before func() error
	switch scenario {
	case "open":
	case "stat":
		number = unix.SYS_FSTAT
	case "read":
		number = unix.SYS_READ
	case "replace":
		errno = 0
		before = func() error { return os.Rename(replacement, filename) }
	case "permissions":
		errno = 0
		before = func() error { return os.Chmod(filename, 0666) }
	case "grow":
		number, errno = unix.SYS_READ, 0
		before = func() error { return os.WriteFile(filename, bytes.Repeat([]byte{'x'}, 1048577), 0600) }
	default:
		t.Fatal("unexpected CA file scenario")
	}
	monitor := testsyscall.Notify(t, number, 1, errno, before)
	data, err := ReadPluginCAFile(filename)
	monitor.Stop()
	if !monitor.Hit() || err == nil || len(data) != 0 {
		t.Fatal("failed or changed CA file was accepted", scenario, monitor.Calls(), err)
	}
}
