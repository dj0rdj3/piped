package execution

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"piped/internal/store"
)

func TestHostTerminalTransitionsCannotReviveExecution(t *testing.T) {
	for phase := hostQueued; phase <= hostRunning; phase++ {
		host := &hostExecution{phase: phase}
		if err := host.transition(hostStopped); err != nil {
			t.Fatal("a live host cannot stop", phase, err)
		}
		for next := hostQueued; next <= hostRunning; next++ {
			if err := host.transition(next); !errors.Is(err, ErrInactive) || host.phase != hostStopped {
				t.Fatal("stopped host resumed before result persistence", next, err)
			}
		}
		if err := host.transition(hostPersisted); err != nil {
			t.Fatal(err)
		}
		for next := hostQueued; next < hostPersisted; next++ {
			if err := host.transition(next); !errors.Is(err, ErrInactive) || host.phase != hostPersisted {
				t.Fatal("durable host returned to an earlier phase", next, err)
			}
		}
	}
}

func TestRunResultCombinationIsIndependentOfHostOrder(t *testing.T) {
	statuses := []string{"succeeded", "cancelled", "interrupted", "failed"}
	for left, a := range statuses {
		for right, b := range statuses {
			expected := statuses[max(left, right)]
			if combineStatus(a, b) != expected || combineStatus(b, a) != expected {
				t.Fatal("parallel host order changed outcome precedence", a, b)
			}
		}
	}
}

func TestControllerSeparatesStoppedScriptsFromDurableCompletion(t *testing.T) {
	f := newFixture(t, "parallel", false)
	restore := rejectPersistence(t, f, "run_hosts")
	var calls atomic.Int32
	f.engine.runner = func(context.Context, store.Connection, string, io.Writer, func(io.WriteCloser), func(ssh.PublicKey) error) (*int, error) {
		calls.Add(1)
		code := 0
		return &code, nil
	}
	run := startFixture(t, f)
	controller, err := f.engine.findRun(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	await(t, func() bool {
		controller.mu.Lock()
		defer controller.mu.Unlock()
		if controller.phase != runPersisting {
			return false
		}
		for _, host := range controller.hosts {
			if host.phase != hostStopped || host.result.status != "succeeded" {
				return false
			}
		}
		return true
	})
	if current, err := f.db.Run(context.Background(), f.actor, run.ID); err != nil || current.FinishedAt != 0 {
		t.Fatal("unsaved results were announced as complete", current, err)
	}
	restore()
	finished(t, f, run.ID)
	await(t, func() bool {
		controller.mu.Lock()
		defer controller.mu.Unlock()
		return controller.phase == runPersisted
	})
	if calls.Load() != int32(len(f.hosts)) {
		t.Fatal("result retries repeated scripts", calls.Load())
	}
}

func TestBlockedRunControlDoesNotLockAnotherRun(t *testing.T) {
	f := newFixture(t, "parallel", false)
	f.engine.runner = func(ctx context.Context, _ store.Connection, _ string, _ io.Writer, _ func(io.WriteCloser), _ func(ssh.PublicKey) error) (*int, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	first, second := startFixture(t, f), startFixture(t, f)
	controller, err := f.engine.findRun(context.Background(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	controller.mu.Lock()
	blocked := make(chan struct{})
	defer func() { controller.mu.Unlock(); <-blocked }()
	go func() {
		_, _ = f.engine.Pending(context.Background(), f.actor, first.ID)
		close(blocked)
	}()
	completed := make(chan error, 1)
	go func() {
		_, err := f.engine.Pending(context.Background(), f.actor, second.ID)
		completed <- err
	}()
	select {
	case err := <-completed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("one run's control lock blocked a different run")
	}
	// The deferred unlock lets the blocked call and normal shutdown drain.
}

func TestLateTerminalReadyCallbacksCannotReviveCompletedHistory(t *testing.T) {
	f := newFixture(t, "parallel", false)
	callbacks := make(chan func(io.WriteCloser), len(f.hosts))
	f.engine.runner = func(_ context.Context, _ store.Connection, _ string, _ io.Writer, ready func(io.WriteCloser), _ func(ssh.PublicKey) error) (*int, error) {
		callbacks <- ready
		code := 0
		return &code, nil
	}
	run := startFixture(t, f)
	before := finished(t, f, run.ID)
	for range f.hosts {
		callback := <-callbacks
		callback(nil)
	}
	after, err := f.db.Run(context.Background(), f.actor, run.ID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("late readiness changed durable result", before, after, err)
	}
}

type stateWriteFailure struct {
	resultStorage
	status string
	calls  atomic.Int32
}

func (f *stateWriteFailure) SetRunHost(ctx context.Context, run, host, status, message string, code *int) error {
	if status == f.status {
		f.calls.Add(1)
		return io.ErrUnexpectedEOF
	}
	return f.resultStorage.SetRunHost(ctx, run, host, status, message, code)
}
func TestFailedRunningStateCannotAnnounceSuccessfulExecution(t *testing.T) {
	f := newFixture(t, "parallel", false)
	writes := &stateWriteFailure{resultStorage: f.db, status: "running"}
	f.engine.results = writes
	f.engine.runner = func(_ context.Context, _ store.Connection, _ string, _ io.Writer, ready func(io.WriteCloser), _ func(ssh.PublicKey) error) (*int, error) {
		ready(nil)
		code := 0
		return &code, nil
	}
	run := startFixture(t, f)
	result := finished(t, f, run.ID)
	if result.Status != "failed" || writes.calls.Load() != int32(len(f.hosts)) {
		t.Fatal("failed state storage announced success", result.Status, writes.calls.Load())
	}
	for _, host := range result.Hosts {
		if host.Status != "failed" || host.Message != "Execution state could not be saved" {
			t.Fatal("host lost state failure", host)
		}
	}
}

type failedReconciliation struct{ resultStorage }

func (failedReconciliation) FailUnlaunchedRun(context.Context, string) error {
	return io.ErrUnexpectedEOF
}
func TestUndurableReconciliationRemainsTrackedAfterPersistenceDrain(t *testing.T) {
	persistence, cancel := context.WithCancel(context.Background())
	cancel()
	engine := &Engine{runtimeOwner: &runtimeOwner{owner: &leaseFailure{}, ctx: context.Background(), persistenceCtx: persistence, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}, results: failedReconciliation{}, active: map[string]*runController{}}
	engine.mu.Lock()
	engine.reconcileAdmission("uncertain-admission")
	engine.mu.Unlock()
	engine.wg.Wait()
	controller := engine.active["uncertain-admission"]
	if controller == nil || controller.phase != runRecoveryRequired || engine.pendingPersistence.Load() != 0 {
		t.Fatal("undurable admission lost recovery tracking")
	}
}
