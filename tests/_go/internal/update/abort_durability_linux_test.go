//go:build linux

package update

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"
	"piped/tests/testsyscall"
)

func TestNativeRollbackAndAbortRetainAuthorityAcrossDurabilityFailures(t *testing.T) {
	for _, scenario := range []string{"restore barrier", "restore journal", "abort unlink", "abort barrier", "abort journal", "prepared stage missing", "prepared marker missing"} {
		testsyscall.Run(t, "TestNativeRecoveryBarrierFaultHelper", scenario)
	}
}

func TestNativeRecoveryBarrierFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	native := nativeFixture(t)
	stageFixture(t, native, "v1.0.1", strings.Repeat("a", 64))
	ctx := preparedFixtureContext(t, context.Background(), native, "v1.0.1")
	current := Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}
	if strings.HasPrefix(scenario, "prepared ") {
		path := native.staged
		if scenario == "prepared marker missing" {
			path = native.pending
		}
		// The fourth sync is publication of the just-written pending marker.
		monitor := testsyscall.Notify(t, unix.SYS_FSYNC, 4, 0, func() error { return os.Remove(path) })
		err := native.Prepare(ctx, Release{Version: "v1.0.1"}, current)
		monitor.Stop()
		if !monitor.Hit() || err == nil || native.preparation != nil {
			t.Fatal("disappearing preflight state was acknowledged", monitor.Hit(), err)
		}
		return
	}
	if err := native.Prepare(ctx, Release{Version: "v1.0.1"}, current); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(scenario, "restore ") {
		if err := native.Replace(ctx); err != nil {
			t.Fatal(err)
		}
	}
	number, at := uintptr(unix.SYS_FSYNC), 1
	if strings.HasSuffix(scenario, "journal") {
		at = 2
	}
	if scenario == "abort unlink" {
		number = unix.SYS_UNLINKAT
	}
	var intentMissing atomic.Bool
	monitor := testsyscall.Notify(t, number, at, unix.EIO, func() error {
		_, err := os.Lstat(native.pending)
		intentMissing.Store(errors.Is(err, os.ErrNotExist))
		return nil
	})
	var err error
	if strings.HasPrefix(scenario, "restore ") {
		err = native.restore(context.Background())
	} else {
		err = native.Abort(context.Background())
	}
	monitor.Stop()
	if !monitor.Hit() || err == nil {
		t.Fatal("durability fault was not surfaced", monitor.Hit(), err)
	}
	if !strings.HasSuffix(scenario, "journal") && intentMissing.Load() {
		t.Fatal("intent was removed before restoration or cleanup became durable")
	}
	if _, err := os.Stat(native.previous); err != nil {
		t.Fatal("durability failure consumed the retained executable", err)
	}
	if strings.HasPrefix(scenario, "restore ") {
		if err := native.restore(context.Background()); err != nil {
			t.Fatal("interrupted restoration could not repeat", err)
		}
	} else if !strings.HasSuffix(scenario, "journal") {
		if err := native.Abort(context.Background()); err != nil {
			t.Fatal("partial abort could not repeat", err)
		}
	}
}

func TestDockerPreparationAbortRetainsJournalWhenRemovalFails(t *testing.T) {
	testsyscall.Run(t, "TestDockerAbortJournalFaultHelper", "docker abort journal")
}

func TestDockerAbortJournalFaultHelper(t *testing.T) {
	if os.Getenv("PIPED_TEST_SYSCALL_FAULT") != "docker abort journal" {
		return
	}
	d, e := companionFixture(t)
	ctx := preparedFixtureContext(t, context.Background(), d, "v1.0.1")
	if err := d.Prepare(ctx, Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	monitor := testsyscall.Notify(t, unix.SYS_UNLINKAT, 1, unix.EIO, nil)
	err := d.Abort(context.Background())
	monitor.Stop()
	if !monitor.Hit() || err == nil {
		t.Fatal("failed journal removal was acknowledged", monitor.Hit(), err)
	}
	if _, err := os.Stat(d.pending); err != nil {
		t.Fatal("failed abort lost its journal", err)
	}
	old, ok := e.current(oldContainerID)
	if !ok || !old.State.Running || old.Name != "/piped" {
		t.Fatal("failed abort changed the application")
	}
	if err := d.Abort(context.Background()); err != nil {
		t.Fatal("journal cleanup could not retry", err)
	}
}

func TestNativeStartupRollbackIntentPublicationFailurePreservesAuthority(t *testing.T) {
	testsyscall.Run(t, "TestNativeStartupIntentFaultHelper", "native startup intent")
}

func TestNativeStartupIntentFaultHelper(t *testing.T) {
	if os.Getenv("PIPED_TEST_SYSCALL_FAULT") != "native startup intent" {
		return
	}
	n := interruptedNativeReplacement(t)
	monitor := testsyscall.Notify(t, unix.SYS_FSYNC, 1, unix.EIO, nil)
	err := newAgent(n, n.dataDirectory).runNative(context.Background(), n.dataDirectory, n)
	monitor.Stop()
	if !monitor.Hit() || err == nil || errors.Is(err, errNativeRefresh) {
		t.Fatal("failed supervisor intent publication proceeded with recovery", monitor.Hit(), err)
	}
	for _, path := range []string{n.pending, n.previous} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal("failed supervisor intent publication discarded recovery authority", err)
		}
	}
	if n.process != nil {
		t.Fatal("failed supervisor intent publication started a child")
	}
}
