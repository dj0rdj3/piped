package execution

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"golang.org/x/crypto/ssh"
	"io"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"piped/internal/store"
)

type boundaryAuthority struct {
	commandAuthority
	calls atomic.Int32
	after func(int, context.Context) error
}

func (a *boundaryAuthority) Authorize(ctx context.Context, actor store.Actor, scope string) error {
	if err := a.commandAuthority.Authorize(ctx, actor, scope); err != nil {
		return err
	}
	return a.after(int(a.calls.Add(1)), ctx)
}

func TestControlsRejectMissingHostWithoutChangingSelectedHost(t *testing.T) {
	f, run, controller, host := controlFixture(t)
	ctx := context.Background()
	missing := "missing-fixture-host"
	commands := []func() error{
		func() error { return f.engine.Cancel(ctx, f.actor, HostRequest{RunID: run.ID, HostID: missing}) },
		func() error {
			return f.engine.Input(ctx, f.actor, InputRequest{RunID: run.ID, HostID: missing, Data: "forbidden"})
		},
		func() error {
			return f.engine.Approve(ctx, f.actor, ApprovalRequest{RunID: run.ID, HostID: missing, Fingerprint: "reviewed-key", Accept: false})
		},
	}
	for _, command := range commands {
		if err := command(); err == nil {
			t.Fatal("missing host accepted")
		}
	}
	controller.mu.Lock()
	defer controller.mu.Unlock()
	if host.ctx.Err() != nil || host.pending == nil || len(host.decision) != 0 {
		t.Fatal("missing-host request changed another host")
	}
}

func TestControlCancellationAtAuthorityBoundaryCannotChangeHostState(t *testing.T) {
	for _, operation := range []string{"cancel", "approve", "pending", "runtime"} {
		t.Run(operation, func(t *testing.T) {
			f, run, controller, host := controlFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			at := 2
			if operation == "runtime" {
				at = 1
			}
			f.engine.authority = &boundaryAuthority{commandAuthority: f.db, after: func(n int, _ context.Context) error {
				if n == at {
					cancel()
				}
				return nil
			}}
			var err error
			switch operation {
			case "cancel":
				err = f.engine.Cancel(ctx, f.actor, HostRequest{RunID: run.ID, HostID: f.hosts[0].ID})
			case "approve":
				err = f.engine.Approve(ctx, f.actor, ApprovalRequest{RunID: run.ID, HostID: f.hosts[0].ID, Fingerprint: "reviewed-key", Accept: false})
			case "pending":
				_, err = f.engine.Pending(ctx, f.actor, run.ID)
			case "runtime":
				_, err = f.engine.Runtime(ctx, f.actor)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatal("cancelled control accepted", err)
			}
			controller.mu.Lock()
			defer controller.mu.Unlock()
			if host.ctx.Err() != nil || host.pending == nil || len(host.decision) != 0 {
				t.Fatal("cancelled operation changed execution state")
			}
		})
	}
}

func TestStaleApprovalCannotPublishTrustOrSignalRunner(t *testing.T) {
	f, run, controller, host := controlFixture(t)
	controller.mu.Lock()
	host.phase = hostConnecting
	controller.mu.Unlock()
	err := f.engine.Approve(context.Background(), f.actor, ApprovalRequest{RunID: run.ID, HostID: f.hosts[0].ID, Fingerprint: "reviewed-key", Accept: true})
	if !errors.Is(err, ErrApproval) {
		t.Fatal("stale approval accepted", err)
	}
	controller.mu.Lock()
	defer controller.mu.Unlock()
	if host.pending == nil || len(host.decision) != 0 {
		t.Fatal("stale approval consumed live challenge")
	}
}

func TestPendingAndRuntimeDoNotDiscloseDataToInvalidAuthority(t *testing.T) {
	f := newFixture(t, "parallel", false)
	ctx := context.Background()
	if _, err := f.engine.Pending(ctx, f.actor, "bad\x00id"); !errors.Is(err, ErrInput) {
		t.Fatal("malformed run accepted", err)
	}
	if _, err := f.engine.Runtime(ctx, store.Actor{}); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("anonymous runtime accepted", err)
	}
}

type failingTerminalWriter struct{}

func (failingTerminalWriter) Write([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (failingTerminalWriter) Close() error              { return nil }

func TestTerminalSessionRejectsMissingAuthorityAndCancellationAfterRecheck(t *testing.T) {
	session := newCommandSession(context.Background())
	defer session.Cancel()
	session.input = failingTerminalWriter{}
	if err := session.Input(context.Background(), "fixture", nil); !errors.Is(err, ErrInput) {
		t.Fatal("input without authority admitted", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := session.Input(ctx, "fixture", func(context.Context) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled admission reached terminal", err)
	}
	if err := session.Input(context.Background(), "fixture", func(context.Context) error { return nil }); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("terminal write failure was swallowed", err)
	}
}

func TestCancelledControlsAndMissingTerminalCannotMutateExecution(t *testing.T) {
	f, run, controller, host := controlFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, err := range []error{
		f.engine.Cancel(ctx, f.actor, HostRequest{RunID: run.ID, HostID: f.hosts[0].ID}),
		f.engine.Input(ctx, f.actor, InputRequest{RunID: run.ID, HostID: f.hosts[0].ID, Data: "forbidden"}),
		f.engine.Approve(ctx, f.actor, ApprovalRequest{RunID: run.ID, HostID: f.hosts[0].ID, Fingerprint: "reviewed-key", Accept: true}),
	} {
		if !errors.Is(err, context.Canceled) {
			t.Fatal("cancelled control accepted", err)
		}
	}
	controller.mu.Lock()
	host.session = nil
	controller.mu.Unlock()
	if err := f.engine.Input(context.Background(), f.actor, InputRequest{RunID: run.ID, HostID: f.hosts[0].ID, Data: "forbidden"}); !errors.Is(err, ErrInactive) {
		t.Fatal("missing terminal accepted input", err)
	}
}

func TestRuntimeCountsActiveAndUndurableHostsSeparately(t *testing.T) {
	f := newFixture(t, "parallel", false)
	f.engine.mu.Lock()
	f.engine.active["fixture"] = &runController{phase: runPersisting, hosts: map[string]*hostExecution{
		"connecting": {phase: hostConnecting}, "running": {phase: hostRunning}, "stopped": {phase: hostStopped}, "saved": {phase: hostPersisted},
	}}
	f.engine.active["final-result"] = &runController{phase: runRecoveryRequired, hosts: map[string]*hostExecution{}}
	f.engine.mu.Unlock()
	defer func() {
		f.engine.mu.Lock()
		delete(f.engine.active, "fixture")
		delete(f.engine.active, "final-result")
		f.engine.mu.Unlock()
	}()
	status := f.engine.runtimeStatus()
	if status.ActiveRuns != 2 || status.ActiveScripts != 2 || status.PendingResults != 2 || status.BusyRuns != 0 {
		t.Fatal("runtime conflated execution and persistence", status)
	}
}

type shortTerminalWriter struct{}

func (shortTerminalWriter) Write(data []byte) (int, error) { return len(data) - 1, nil }
func (shortTerminalWriter) Close() error                   { return nil }

func TestTerminalSessionReportsShortWriteWithoutRetry(t *testing.T) {
	s := newCommandSession(context.Background())
	defer s.Cancel()
	s.input = shortTerminalWriter{}
	if err := s.Input(context.Background(), "fixture", func(context.Context) error { return nil }); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal("short terminal write reported delivery", err)
	}
}

func TestBlockedControlsRespectCallerDeadlineWithoutChangingHost(t *testing.T) {
	for _, operation := range []string{"cancel", "input", "pending", "approve"} {
		t.Run(operation, func(t *testing.T) {
			f, run, controller, host := controlFixture(t)
			controller.mu.Lock()
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			var err error
			switch operation {
			case "cancel":
				err = f.engine.Cancel(ctx, f.actor, HostRequest{RunID: run.ID, HostID: f.hosts[0].ID})
			case "input":
				err = f.engine.Input(ctx, f.actor, InputRequest{RunID: run.ID, HostID: f.hosts[0].ID, Data: "forbidden"})
			case "pending":
				_, err = f.engine.Pending(ctx, f.actor, run.ID)
			case "approve":
				err = f.engine.Approve(ctx, f.actor, ApprovalRequest{RunID: run.ID, HostID: f.hosts[0].ID, Fingerprint: "reviewed-key", Accept: true})
			}
			unchanged := host.ctx.Err() == nil && host.pending != nil && len(host.decision) == 0
			controller.mu.Unlock()
			if !errors.Is(err, context.DeadlineExceeded) || !unchanged {
				t.Fatal("blocked control exceeded deadline or changed state", operation, err)
			}
		})
	}
}

func TestAdmissionCancelledWhileWaitingForLockDoesNotCreateHistory(t *testing.T) {
	f := newFixture(t, "sequential", false)
	entered := make(chan struct{})
	f.engine.maintenanceMu.Lock()
	f.engine.maintenanceCancel = func() { close(entered) }
	f.engine.maintenanceMu.Unlock()
	f.engine.mu.Lock()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := f.engine.Start(ctx, f.actor, StartRequest{JobID: f.job.ID, Version: f.job.Version, RequestID: "cancelled-lock"})
		result <- err
	}()
	<-entered
	cancel()
	err := <-result
	f.engine.mu.Unlock()
	f.engine.maintenanceMu.Lock()
	f.engine.maintenanceCancel = nil
	f.engine.maintenanceMu.Unlock()
	if !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled admission accepted", err)
	}
	runs, err := f.db.Runs(context.Background(), f.actor, f.job.ID)
	if err != nil || len(runs) != 0 {
		t.Fatal("cancelled admission created history", runs, err)
	}
}

func TestPersistenceCannotFinishLiveHostOrRewriteDurableHost(t *testing.T) {
	f, run, controller, host := controlFixture(t)
	connection := store.Connection{Host: f.hosts[0]}
	if err := f.engine.persistHost(context.Background(), run.ID, f.job.Name, connection, host); !errors.Is(err, ErrInactive) {
		t.Fatal("live host result persisted", err)
	}
	controller.mu.Lock()
	host.phase = hostPersisted
	controller.mu.Unlock()
	if err := f.engine.persistHost(context.Background(), "missing-run", f.job.Name, connection, host); err != nil {
		t.Fatal("durable host was written again", err)
	}
}

func TestTerminalQueueCancellationNeverCallsAuthorityOrWrites(t *testing.T) {
	session := newCommandSession(context.Background())
	defer session.Cancel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 128 {
		if err := session.Input(ctx, "forbidden", func(context.Context) error { t.Error("cancelled input reached authority"); return nil }); !errors.Is(err, context.Canceled) {
			t.Fatal("cancelled input accepted", err)
		}
	}
	session.inputGate <- struct{}{}
	session.Cancel()
	if err := session.Input(context.Background(), "forbidden", func(context.Context) error { t.Error("stopped session reached authority"); return nil }); !errors.Is(err, ErrInactive) {
		t.Fatal("stopped queue accepted input", err)
	}
	<-session.inputGate
}

func TestCancelledHistoryRequestCannotDiscloseRuns(t *testing.T) {
	f := newFixture(t, "sequential", false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if runs, err := f.engine.History(ctx, f.actor, f.job.ID); !errors.Is(err, context.Canceled) || len(runs) != 0 {
		t.Fatal("cancelled history released metadata", runs, err)
	}
}

type missingAdmissionOutcome struct{ admissionStorage }

func (missingAdmissionOutcome) AdmitRun(context.Context, store.Actor, store.RunAdmission) (store.Admission, error) {
	return nil, nil
}
func TestMissingAdmissionOutcomeCannotLaunchScripts(t *testing.T) {
	f := newFixture(t, "sequential", false)
	f.engine.admissions = missingAdmissionOutcome{admissionStorage: f.db}
	if run, err := f.engine.Start(context.Background(), f.actor, StartRequest{JobID: f.job.ID, Version: f.job.Version, RequestID: "invalid-storage-outcome"}); err == nil || run.ID != "" {
		t.Fatal("missing admission result launched execution", run.ID, err)
	}
	if len(f.engine.active) != 0 {
		t.Fatal("missing outcome created controller")
	}
}

func TestHostKeyChecksRespectPinnedTrustTerminalStateAndStorageFailure(t *testing.T) {
	for _, scenario := range []string{"already trusted", "cancelled lookup", "terminal host", "failed state storage"} {
		t.Run(scenario, func(t *testing.T) {
			f, run, controller, host := controlFixture(t)
			key, err := ssh.NewPublicKey(ed25519.PublicKey(bytes.Repeat([]byte{23}, 32)))
			if err != nil {
				t.Fatal(err)
			}
			target := f.hosts[0]
			before, err := f.db.Run(context.Background(), f.actor, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "already trusted":
				if err := f.db.ApproveHostKey(context.Background(), f.actor, target.ID, target.Address, target.Port, string(ssh.MarshalAuthorizedKey(key))); err != nil {
					t.Fatal(err)
				}
			case "cancelled lookup":
				host.cancel()
			case "terminal host":
				controller.mu.Lock()
				host.phase = hostPersisted
				controller.mu.Unlock()
			case "failed state storage":
				controller.mu.Lock()
				host.phase = hostConnecting
				host.pending = nil
				controller.mu.Unlock()
				f.engine.results = &stateWriteFailure{resultStorage: f.db, status: "awaiting_approval"}
			}
			err = f.engine.checkHostKey(host, target, key, run.ID)
			switch scenario {
			case "already trusted":
				if err != nil {
					t.Fatal("pinned key required renewed approval", err)
				}
			case "cancelled lookup":
				if !errors.Is(err, context.Canceled) {
					t.Fatal("cancelled trust read accepted", err)
				}
			case "terminal host":
				if !errors.Is(err, ErrInactive) {
					t.Fatal("terminal host accepted new trust challenge", err)
				}
			case "failed state storage":
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatal("failed approval-state write reported success", err)
				}
			}
			after, err := f.db.Run(context.Background(), f.actor, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if scenario != "cancelled lookup" {
				var beforeHost, afterHost store.RunHost
				for _, item := range before.Hosts {
					if item.HostID == target.ID {
						beforeHost = item
					}
				}
				for _, item := range after.Hosts {
					if item.HostID == target.ID {
						afterHost = item
					}
				}
				if !reflect.DeepEqual(beforeHost, afterHost) {
					t.Fatal("trust check changed selected host history", beforeHost, afterHost)
				}
			}
		})
	}
}

func TestShutdownBeforeDurableAdmissionCannotReachStorage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	engine := &Engine{runtimeOwner: &runtimeOwner{ctx: ctx}}
	engine.mu.Lock()
	defer engine.mu.Unlock()
	if run, err := engine.admit(context.Background(), store.Actor{}, StartRequest{JobID: "job", Version: 1, RequestID: "shutdown-race"}); !errors.Is(err, ErrInactive) || run.ID != "" {
		t.Fatal("stopped coordinator reached durable admission", run.ID, err)
	}
}
