package update

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func TestUpdaterFilesystemFailuresDoNotInstallCandidates(t *testing.T) {
	for _, scenario := range []string{"stage-sync", "stage-mode", "backup-link", "socket-remove", "socket-stat", "socket-bind", "socket-mode", "socket-accept", "state-stat", "restore-cleanup"} {
		testsyscall.Run(t, "TestUpdaterKernelFaultHelper", scenario)
	}
}

func TestUpdaterKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	directory := os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY")
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	var monitor *testsyscall.Monitor
	var err error
	switch scenario {
	case "restore-cleanup":
		n := nativeFixture(t)
		stageFixture(t, n, "v1.0.1", strings.Repeat("a", 64))
		if err := n.Prepare(preparedFixtureContext(t, context.Background(), n, "v1.0.1"), Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
		monitor = testsyscall.Notify(t, unix.SYS_UNLINKAT, 2, unix.EIO, nil)
		err = n.restore(context.Background())
		monitor.Stop()
		if _, readErr := os.Stat(n.previous); readErr != nil {
			t.Fatal("failed recovery consumed backup", readErr)
		}
		if _, readErr := os.Stat(n.staged); readErr != nil {
			t.Fatal("fixture did not reach post-rename cleanup", readErr)
		}
		if retryErr := n.restore(context.Background()); retryErr != nil {
			t.Fatal("recovery could not be retried", retryErr)
		}
	case "stage-sync":
		monitor = testsyscall.Notify(t, unix.SYS_FSYNC, 1, unix.EIO, nil)
		err = writeExclusive(filepath.Join(directory, "stage"), []byte("candidate"), 0700)
	case "stage-mode", "backup-link":
		n := nativeFixture(t)
		stageFixture(t, n, "v1.0.1", strings.Repeat("a", 64))
		number := uintptr(unix.SYS_FCHMODAT)
		if scenario == "backup-link" {
			number = unix.SYS_LINKAT
		}
		monitor = testsyscall.Notify(t, number, 1, unix.EPERM, nil)
		err = n.Prepare(preparedFixtureContext(t, context.Background(), n, "v1.0.1"), Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)})
		monitor.Stop()
		metadata, readErr := n.Current(context.Background())
		if readErr != nil || metadata.Version != "v1.0.0" {
			t.Fatal("kernel failure changed installed executable", metadata, readErr)
		}
	case "socket-remove", "socket-stat", "socket-bind", "socket-mode", "socket-accept":
		if scenario == "socket-remove" {
			listener, listenErr := net.Listen("unix", socketPath(directory))
			if listenErr != nil {
				t.Fatal(listenErr)
			}
			listener.(*net.UnixListener).SetUnlinkOnClose(false)
			listener.Close()
		}
		number, at := uintptr(unix.SYS_BIND), 1
		switch scenario {
		case "socket-remove":
			number = unix.SYS_UNLINKAT
		case "socket-stat":
			number = unix.SYS_NEWFSTATAT
			at = 2
		case "socket-mode":
			number = unix.SYS_FCHMODAT
		case "socket-accept":
			number = unix.SYS_ACCEPT4
		}
		monitor = testsyscall.Notify(t, number, at, unix.EPERM, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		err = newAgent(&deploymentFixture{}, "").serveTarget(ctx, directory, func() error { return nil })
	case "state-stat":
		state := filepath.Join(directory, "state")
		if err := os.Mkdir(state, 0700); err != nil {
			t.Fatal(err)
		}
		monitor = testsyscall.Notify(t, unix.SYS_NEWFSTATAT, 2, unix.EIO, nil)
		err = DockerUpdater(context.Background(), DockerOptions{Container: "piped", Directory: directory, StateDirectory: state, Socket: "/tmp/missing-updater-engine.sock", ComposeDirectory: ""})
	default:
		t.Fatal("unknown updater fault scenario", scenario)
	}
	monitor.Stop()
	if !monitor.Hit() || err == nil {
		t.Fatal("intended kernel boundary was not rejected", scenario, monitor.Hit(), err)
	}
}

func TestNativeRecoveryFailuresRemainVisible(t *testing.T) {
	for _, scenario := range []string{"missing-backup", "unreadable-journal", "occupied-stage"} {
		t.Run(scenario, func(t *testing.T) {
			n := nativeFixture(t)
			switch scenario {
			case "missing-backup":
				if err := os.WriteFile(n.pending, []byte("pending"), 0600); err != nil {
					t.Fatal(err)
				}
			case "unreadable-journal":
				n.pending = filepath.Join(n.binary, "child")
			case "occupied-stage":
				if err := os.Mkdir(n.staged, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(n.staged, "keep"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := newAgent(n, "").runNative(ctx, privateDirectory(t), n); err == nil {
				t.Fatal("unsafe startup recovery succeeded")
			}
		})
	}
	for _, scenario := range []string{"stop", "restore", "metadata", "start"} {
		t.Run("rollback-"+scenario, func(t *testing.T) {
			n := nativeFixture(t)
			if scenario != "restore" {
				if err := os.Link(n.binary, n.previous); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(n.pending, []byte("pending"), 0600); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "stop":
				process, err := os.FindProcess(os.Getpid())
				if err != nil {
					t.Fatal(err)
				}
				if err := process.Release(); err != nil {
					t.Fatal(err)
				}
				n.process = &exec.Cmd{Process: process}
				defer func() { n.process = nil }()
			case "metadata":
				if err := os.Remove(n.previous); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(n.previous, []byte("#!/bin/sh\nprintf 'bad JSON'\n"), 0700); err != nil {
					t.Fatal(err)
				}
			case "start":
				data := executableFixture(t, n.previous, "v1.0.0", strings.Repeat("a", 64))
				data = bytes.Replace(data, []byte("\nexit 0\n"), []byte("\nrm -- \"$0\"\nexit 0\n"), 1)
				if err := os.WriteFile(n.previous, data, 0700); err != nil {
					t.Fatal(err)
				}
			}
			err := n.Rollback(context.Background())
			if err == nil {
				t.Fatal("rollback failure claimed recovery")
			}
			if scenario == "start" && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("fixture did not reach the missing restart executable", err)
			}
		})
	}
	n := nativeFixture(t)
	if err := os.Link(n.binary, n.previous); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(n.staged, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.staged, "keep"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := n.restore(context.Background()); err == nil {
		t.Fatal("failed staged cleanup ignored")
	}
	journal := filepath.Join(t.TempDir(), "journal")
	if err := os.Mkdir(journal, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(journal, "keep"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := removeJournal(journal); err == nil {
		t.Fatal("failed journal cleanup ignored")
	}
}

func TestHealthProbesRejectRedirectsMalformedAddressesAndLateReadiness(t *testing.T) {
	if err := Healthcheck(context.Background(), "127.0.0.1:bad", "v1.0.0"); err == nil {
		t.Fatal("invalid health address accepted")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "https://foreign.example", 302) }))
	defer server.Close()
	if err := Healthcheck(context.Background(), strings.TrimPrefix(server.URL, "http://"), "v1.0.0"); err == nil {
		t.Fatal("health probe followed redirect")
	}
	n := nativeFixture(t)
	n.health = "http://["
	n.client = healthClient()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := n.Healthy(ctx, "v1.0.0"); err == nil {
		t.Fatal("invalid health target accepted")
	}
	probes := 0
	ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := waitReady(ctx, func() bool { probes++; return probes == 2 }); err != nil || probes != 2 {
		t.Fatal("readiness polling did not wait for readiness", probes, err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if err := waitReady(ctx, func() bool { t.Error("cancelled readiness still probed"); return true }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
