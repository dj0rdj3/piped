//go:build linux

package testsyscall

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestFilesystemFaultsPreserveRuntimeDescriptors(t *testing.T) {
	for _, mode := range []string{
		"notify/write", "notify-when/write", "deny/write",
		"notify/read", "notify-when/read", "deny/read",
	} {
		t.Run(mode, func(t *testing.T) {
			Run(t, "TestFilesystemDescriptorKernelHelper", "descriptor/"+mode)
		})
	}
}

func TestFilesystemDescriptorKernelHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if !strings.HasPrefix(scenario, "descriptor/") {
		return
	}
	mode := strings.TrimPrefix(scenario, "descriptor/")
	reading := strings.HasSuffix(mode, "/read")
	event, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Close(event); err != nil {
			t.Error(err)
		}
	})
	file, err := os.Create(filepath.Join(t.TempDir(), "application-data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	payload := []byte("retained application bytes")
	if reading {
		if _, err := file.Write(payload); err != nil {
			t.Fatal(err)
		}
		if _, err := file.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
	}
	var wake [8]byte
	binary.NativeEndian.PutUint64(wake[:], 1)
	if reading {
		if _, err := unix.Write(event, wake[:]); err != nil {
			t.Fatal(err)
		}
	}
	number := uintptr(unix.SYS_WRITE)
	if reading {
		number = unix.SYS_READ
	}
	applicationDescriptor := int(file.Fd())
	var monitor *Monitor
	if strings.HasPrefix(mode, "notify-when/") {
		monitor = NotifyWhen(t, number, func(args [6]uint64) bool {
			if args[0] != uint64(applicationDescriptor) {
				t.Error("filesystem notification reached a runtime or diagnostic descriptor", args[0])
				return false
			}
			return true
		}, unix.EIO)
		defer monitor.Stop()
	} else if strings.HasPrefix(mode, "notify/") {
		monitor = Notify(t, number, 1, unix.EIO, nil)
		defer monitor.Stop()
	} else if strings.HasPrefix(mode, "deny/") {
		Deny(t, number, unix.EIO, -1, 0)
	} else {
		t.Fatal("unknown descriptor fixture", mode)
	}
	if !reading {
		if n, err := unix.Write(event, wake[:]); err != nil || n != 8 {
			t.Fatal("filesystem fault reached an event descriptor", n, err)
		}
	}
	var received [8]byte
	if n, err := unix.Read(event, received[:]); err != nil || n != 8 || binary.NativeEndian.Uint64(received[:]) != 1 {
		t.Fatal("filesystem fault changed an event notification", n, err, received)
	}
	if reading {
		if n, err := unix.Read(0, received[:]); err != nil || n != 0 {
			t.Fatal("filesystem fault reached the test process input", n, err)
		}
	} else {
		for _, descriptor := range []int{1, 2} {
			if _, err := unix.Write(descriptor, []byte("descriptor fixture\n")); err != nil {
				t.Fatal("filesystem fault reached test diagnostics", descriptor, err)
			}
		}
	}
	if reading {
		buffer := bytes.Repeat([]byte{0xa5}, len(payload))
		_, err = unix.Read(applicationDescriptor, buffer)
		if !errors.Is(err, unix.EIO) || !bytes.Equal(buffer, bytes.Repeat([]byte{0xa5}, len(payload))) {
			t.Fatal("application read was not rejected without returning bytes", err, buffer)
		}
	} else {
		if _, err := unix.Write(applicationDescriptor, payload); !errors.Is(err, unix.EIO) {
			t.Fatal("application write did not receive the injected error", err)
		}
	}
	if monitor != nil {
		monitor.Stop()
		if !monitor.Hit() || monitor.Calls() != 1 {
			t.Fatal("fault did not select exactly the application operation", monitor.Hit(), monitor.Calls())
		}
	}
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	wantedSize := int64(0)
	if reading {
		wantedSize = int64(len(payload))
	}
	if info.Size() != wantedSize {
		t.Fatal("filesystem fault changed retained application data", info.Size())
	}
}
