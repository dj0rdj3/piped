//go:build linux

package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func TestCompanionKernelStateAndOwnershipContracts(t *testing.T) {
	for _, scenario := range []string{"state-open", "state-stat", "state-mode-swap", "state-inode-swap", "authorize-before-rename", "authorize-after-rename", "prune"} {
		testsyscall.Run(t, "TestCompanionKernelStateHelper", scenario)
	}
}
func TestCompanionKernelStateHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	if scenario == "authorize-before-rename" || scenario == "authorize-after-rename" {
		d, e := companionFixture(t)
		preparePair(t, d)
		if err := writeUpdateState(filepath.Dir(d.pending), "worker-ready.json", handoffReady{Nonce: d.journal.Nonce, Container: helperWorkerID, Version: "v1.0.0"}); err != nil {
			t.Fatal(err)
		}
		number, at := uintptr(unix.SYS_RENAMEAT), 4
		if scenario == "authorize-after-rename" {
			number, at = unix.SYS_FSYNC, 8
		}
		monitor := testsyscall.Notify(t, number, at, unix.EIO, nil)
		err := d.beginHandoff(context.Background())
		monitor.Stop()
		if !monitor.Hit() || err == nil {
			t.Fatal("publication fault was not reached", scenario, err)
		}
		var durable dockerJournal
		if err := readUpdateState(filepath.Dir(d.pending), "update.json", &durable); err != nil {
			t.Fatal(err)
		}
		if scenario == "authorize-before-rename" {
			if durable.Companion.Authorized || errors.Is(err, errHandoff) {
				t.Fatal("failed publication transferred ownership", err)
			}
		} else {
			if !durable.Companion.Authorized || !errors.Is(err, errHandoff) {
				t.Fatal("possibly published handoff raced local rollback", err)
			}
		}
		helper, _ := e.current(helperOldID)
		if !helper.State.Running {
			t.Fatal("handoff publication failure stopped helper")
		}
		return
	}
	if scenario == "prune" {
		d, e := authorizedHandoffFixture(t)
		helperProbeFixture(t, d, e)
		if err := d.replaceCompanion(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d.options.Directory, ".piped-plugins-v0.9.0.json"), []byte("old snapshot"), 0600); err != nil {
			t.Fatal(err)
		}
		// Maintenance publishes three additional recovery records before the
		// commit record. The retained-snapshot assertion below proves this fault
		// reaches pruning rather than an earlier temporary-file cleanup.
		monitor := testsyscall.Notify(t, unix.SYS_UNLINKAT, 9, unix.EIO, nil)
		err := d.commitHandoff(context.Background())
		monitor.Stop()
		if !monitor.Hit() || err != nil {
			t.Fatal("optional pruning failure invalidated update", monitor.Hit(), err)
		}
		if _, err := os.Stat(filepath.Join(d.options.Directory, ".piped-plugins-v0.9.0.json")); err != nil {
			t.Fatal("pruning fault missed the old snapshot", err)
		}
		var result handoffResult
		if err := readUpdateState(filepath.Dir(d.pending), "result.json", &result); err != nil || result.Status.Phase != "complete" {
			t.Fatal("pruning failure lost successful completion", result, err)
		}
		return
	}
	directory := os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY")
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "state.json")
	if err := writeUpdateState(directory, "state.json", handoffReady{Nonce: "known"}); err != nil {
		t.Fatal(err)
	}
	number, at, errno := uintptr(unix.SYS_OPENAT), 2, unix.EIO
	var boundary func() error
	switch scenario {
	case "state-stat":
		number, at = unix.SYS_FSTAT, 2
	case "state-mode-swap":
		errno = 0
		boundary = func() error { return os.Chmod(path, 0644) }
	case "state-inode-swap":
		errno = 0
		boundary = func() error {
			if err := os.Rename(path, path+".previous"); err != nil {
				return err
			}
			return os.WriteFile(path, []byte(`{"nonce":"foreign"}`), 0600)
		}
	}
	monitor := testsyscall.Notify(t, number, at, errno, boundary)
	var state handoffReady
	err := readUpdateState(directory, "state.json", &state)
	monitor.Stop()
	if !monitor.Hit() || err == nil {
		t.Fatal("changed or unreadable private state accepted", scenario, monitor.Hit(), state, err)
	}
}
