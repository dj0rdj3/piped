//go:build linux

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func TestTerminalKernelFailuresCannotReadAnEchoedPasswordOrHideCancellation(t *testing.T) {
	for _, scenario := range []string{"disable echo", "poll error", "poll interrupted", "read error", "read unavailable"} {
		t.Run(scenario, func(t *testing.T) { testsyscall.Run(t, "TestTerminalKernelFaultHelper", scenario) })
	}
}
func TestTerminalKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	master, slave := terminalPair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	p := &terminalPrompter{ctx: ctx, file: slave, output: io.Discard}
	switch scenario {
	case "disable echo":
		testsyscall.Deny(t, unix.SYS_IOCTL, unix.EIO, 1, unix.TCSETS)
	case "poll error":
		testsyscall.Deny(t, unix.SYS_PPOLL, unix.EIO, -1, 0)
	case "poll interrupted":
		testsyscall.Deny(t, unix.SYS_PPOLL, unix.EINTR, -1, 0)
	case "read error", "read unavailable":
		if _, err := io.WriteString(master, "private-fixture\n"); err != nil {
			t.Fatal(err)
		}
		errno := unix.EIO
		if scenario == "read unavailable" {
			errno = unix.EAGAIN
		}
		testsyscall.Deny(t, unix.SYS_READ, errno, 0, uint32(slave.Fd()))
	default:
		return
	}
	value, err := p.ReadLine("Password: ", scenario == "disable echo")
	if value != "" {
		t.Fatal("failed terminal operation returned a password")
	}
	switch scenario {
	case "disable echo":
		if !errors.Is(err, unix.EIO) || !strings.Contains(err.Error(), "disable password echo") {
			t.Fatal("password read continued when echo could not be disabled", err)
		}
	case "poll error", "read error":
		if !errors.Is(err, unix.EIO) {
			t.Fatal("kernel I/O error was swallowed", err)
		}
	case "poll interrupted", "read unavailable":
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("interrupted/nonblocking input was not retried until caller cancellation", err)
		}
	}
}
