//go:build linux

// Package testsyscall injects kernel errors only into a disposable test process.
package testsyscall

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func Run(t *testing.T, helper, scenario string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.v", "-test.run=^"+helper+"$")
	if testing.CoverMode() != "" && os.Getenv("GOCOVERDIR") != "" {
		command.Args = append(command.Args, "-test.gocoverdir="+os.Getenv("GOCOVERDIR"))
	}
	// Each helper finishes its assertions and stops injection before exiting.
	// Keep race detection and caller options, without its default one-second
	// main-goroutine exit sleep for every disposable fault process.
	// https://go.dev/doc/articles/race_detector#Options
	command.Env = append(os.Environ(), "PIPED_TEST_SYSCALL_FAULT="+scenario, "PIPED_TEST_SYSCALL_DIRECTORY="+t.TempDir(), "GORACE="+os.Getenv("GORACE")+" atexit_sleep_ms=0")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("kernel fault contract %s failed: %v: %s", scenario, err, output)
	}
	if !strings.Contains(string(output), "--- PASS: "+helper) {
		t.Fatalf("kernel fault helper did not run: %s", output)
	}
}

func runtimeDescriptorGuards(t *testing.T, number uintptr) []unix.SockFilter {
	t.Helper()
	if number != unix.SYS_READ && number != unix.SYS_WRITE {
		return nil
	}
	// Initialize Go's poller before identifying its permanent descriptors.
	// Trapping its wakeup eventfd can stop the runtime before the notification
	// listener can answer. These descriptors must bypass the filter in-kernel.
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal("initialize fault fixture poller", err)
	}
	if err := errors.Join(reader.Close(), writer.Close()); err != nil {
		t.Fatal("close poller initialization pipes", err)
	}
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal("inspect fault fixture descriptors", err)
	}
	descriptors := []uint32{0, 1, 2}
	for _, entry := range entries {
		target, err := os.Readlink("/proc/self/fd/" + entry.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal("identify fault fixture descriptor", err)
		}
		if target != "anon_inode:[eventfd]" && target != "anon_inode:[eventpoll]" {
			continue
		}
		descriptor, err := strconv.ParseUint(entry.Name(), 10, 32)
		if err != nil {
			t.Fatal("invalid fault fixture descriptor", err)
		}
		descriptors = append(descriptors, uint32(descriptor))
	}
	guards := []unix.SockFilter{
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: uint32(number), Jt: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16},
	}
	for _, descriptor := range descriptors {
		guards = append(guards,
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: descriptor, Jf: 1},
			unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
		)
	}
	return append(guards, unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0})
}

// Deny attaches a stateless errno filter to this locked test thread. It never
// changes the parent process and cannot relax an inherited sandbox. The thread
// exits with its test goroutine; do not unlock or reuse it for other work.
// argument=-1 matches the syscall; otherwise match one 32-bit argument too.
// Read/write faults preserve standard I/O and Go's poller descriptors.
func Deny(t *testing.T, number uintptr, errno unix.Errno, argument int, value uint32) {
	t.Helper()
	var arch uint32
	switch runtime.GOARCH {
	case "amd64":
		arch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		arch = unix.AUDIT_ARCH_AARCH64
	default:
		t.Fatalf("unsupported fault-test architecture %s", runtime.GOARCH)
	}
	guards := runtimeDescriptorGuards(t, number)
	runtime.LockOSThread()
	program := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: arch, Jt: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_KILL_PROCESS},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
	}
	program = append(program, guards...)
	skip := uint8(1)
	if argument >= 0 {
		skip = 3
	}
	program = append(program, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: uint32(number), Jf: skip})
	if argument >= 0 {
		program = append(program, unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: uint32(16 + argument*8)}, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: value, Jf: 1})
	}
	program = append(program, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(errno)}, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW})
	filter := unix.SockFprog{Len: uint16(len(program)), Filter: &program[0]}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal("set no-new-privileges for fault fixture", err)
	}
	if err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&filter)), 0, 0); err != nil {
		t.Fatal("install process-local syscall fault", err)
	}
	runtime.KeepAlive(program)
}

// Notification and response layouts are the Linux seccomp user-notification ABI.
// They are confined to this test helper and never linked into the application.
type syscallData struct {
	Number      int32
	Arch        uint32
	Instruction uint64
	Arguments   [6]uint64
}
type notification struct {
	ID    uint64
	PID   uint32
	Flags uint32
	Data  syscallData
}
type notificationResponse struct {
	ID    uint64
	Value int64
	Error int32
	Flags uint32
}
type notificationSizes struct {
	Notification uint16
	Response     uint16
	Data         uint16
}
type Monitor struct {
	calls   atomic.Int32
	hit     atomic.Bool
	stopped atomic.Bool
	joined  chan struct{}
}

func (m *Monitor) Calls() int { return int(m.calls.Load()) }
func (m *Monitor) Hit() bool  { return m.hit.Load() }

// Stop disables injection. The listener must continue allowing this thread's
// syscalls until the disposable process exits: closing it would return ENOSYS.
func (m *Monitor) Stop() { m.stopped.Store(true) }

// Notify rejects one selected syscall occurrence, allowing earlier and later
// calls to execute normally. A separate unfiltered thread answers notifications.
// before runs at the selected boundary, allowing a controlled fixture rename.
// Read/write faults preserve standard I/O and Go's poller descriptors.
func Notify(t *testing.T, number uintptr, at int, errno unix.Errno, before func() error) *Monitor {
	return notify(t, number, at, errno, before, nil)
}

// NotifyWhen fails the first syscall selected by an observable fixture state or
// descriptor. It avoids depending on unrelated setup syscall counts.
func NotifyWhen(t *testing.T, number uintptr, when func([6]uint64) bool, errno unix.Errno) *Monitor {
	return notify(t, number, 0, errno, nil, when)
}

func notify(t *testing.T, number uintptr, at int, errno unix.Errno, before func() error, when func([6]uint64) bool) *Monitor {
	t.Helper()
	var sizes notificationSizes
	_, _, sizeError := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_GET_NOTIF_SIZES, 0, uintptr(unsafe.Pointer(&sizes)))
	if sizeError != 0 {
		t.Fatal("query syscall notification ABI", sizeError)
	}
	if uintptr(sizes.Notification) != unsafe.Sizeof(notification{}) || uintptr(sizes.Response) != unsafe.Sizeof(notificationResponse{}) || uintptr(sizes.Data) != unsafe.Sizeof(syscallData{}) {
		t.Fatal("unsupported syscall notification ABI", sizes)
	}
	var arch uint32
	switch runtime.GOARCH {
	case "amd64":
		arch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		arch = unix.AUDIT_ARCH_AARCH64
	default:
		t.Fatalf("unsupported fault-test architecture %s", runtime.GOARCH)
	}
	guards := runtimeDescriptorGuards(t, number)
	runtime.LockOSThread()
	program := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: arch, Jt: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_KILL_PROCESS},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS},
	}
	program = append(program, guards...)
	program = append(program,
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: uint32(number), Jf: 1},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_USER_NOTIF},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
	)
	filter := unix.SockFprog{Len: uint16(len(program)), Filter: &program[0]}
	monitor := &Monitor{joined: make(chan struct{})}
	started := make(chan struct{})
	descriptors := make(chan uintptr, 1)
	go func() {
		runtime.LockOSThread()
		defer close(monitor.joined)
		close(started)
		fd, ok := <-descriptors
		if !ok {
			return
		}
		defer unix.Close(int(fd))
		for {
			ready := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
			n, err := unix.Poll(ready, 20)
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if err != nil {
				t.Error("poll syscall notification", err)
				return
			}
			if n == 0 {
				continue
			}
			var request notification
			_, _, receiveErr := unix.Syscall(unix.SYS_IOCTL, fd, unix.SECCOMP_IOCTL_NOTIF_RECV, uintptr(unsafe.Pointer(&request)))
			if receiveErr == unix.EINTR || receiveErr == unix.ENOENT {
				continue
			}
			if receiveErr != 0 {
				t.Error("receive syscall notification", receiveErr)
				return
			}
			response := notificationResponse{ID: request.ID, Flags: unix.SECCOMP_USER_NOTIF_FLAG_CONTINUE}
			call := monitor.calls.Add(1)
			if !monitor.stopped.Load() && !monitor.hit.Load() && (int(call) == at || when != nil && when(request.Data.Arguments)) {
				monitor.hit.Store(true)
				if before != nil {
					if err := before(); err != nil {
						t.Error("prepare kernel fault boundary", err)
					}
				}
				if errno != 0 {
					response.Flags = 0
					response.Error = -int32(errno)
				}
			}
			_, _, sendErr := unix.Syscall(unix.SYS_IOCTL, fd, unix.SECCOMP_IOCTL_NOTIF_SEND, uintptr(unsafe.Pointer(&response)))
			if sendErr != 0 && sendErr != unix.ENOENT {
				t.Error("answer syscall notification", sendErr)
				return
			}
		}
	}()
	<-started
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		close(descriptors)
		<-monitor.joined
		t.Fatal(err)
	}
	fd, _, errnoInstall := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_NEW_LISTENER, uintptr(unsafe.Pointer(&filter)))
	runtime.KeepAlive(program)
	if errnoInstall != 0 {
		close(descriptors)
		<-monitor.joined
		t.Fatal("install syscall notification fixture", errnoInstall)
	}

	descriptors <- fd

	return monitor
}
