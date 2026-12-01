//go:build linux

package credentials

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"piped/internal/secrets"
	"piped/internal/store"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func TestUnavailableSystemHostnameCannotInitializeCredentialService(t *testing.T) {
	testsyscall.Run(t, "TestCredentialHostnameFaultHelper", "hostname")
}
func TestCredentialHostnameFaultHelper(t *testing.T) {
	if os.Getenv("PIPED_TEST_SYSCALL_FAULT") != "hostname" {
		return
	}
	db, err := store.Open(context.Background(), filepath.Join(os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY"), "data", "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	vault, err := secrets.New(bytes.Repeat([]byte{17}, 32))
	if err != nil {
		t.Fatal(err)
	}
	service, err := New(context.Background(), db, vault)
	if err != nil {
		t.Fatal("valid hostname fixture did not initialize", err)
	}
	testsyscall.Deny(t, unix.SYS_UNAME, unix.EIO, -1, 0)
	// Linux falls back to reading /proc when uname is unavailable.
	testsyscall.Deny(t, unix.SYS_OPENAT, unix.EIO, 2, unix.O_RDONLY|unix.O_CLOEXEC)
	created, err := New(context.Background(), service.store, service.vault)
	if created != nil || !errors.Is(err, unix.EIO) || !strings.Contains(err.Error(), "read system hostname") {
		t.Fatal("unavailable hostname returned usable credential service", err)
	}
}
