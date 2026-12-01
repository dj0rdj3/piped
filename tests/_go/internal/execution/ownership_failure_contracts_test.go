package execution

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type leaseFailure struct {
	lost    chan struct{}
	check   func() error
	failure string
	calls   []string
}

func (l *leaseFailure) Context(ctx context.Context) context.Context { return ctx }
func (l *leaseFailure) Lost() <-chan struct{}                       { return l.lost }
func (l *leaseFailure) Check(context.Context) error                 { return l.check() }
func (l *leaseFailure) operation(name string) error {
	l.calls = append(l.calls, name)
	if l.failure == name {
		return errors.New("private lease failure")
	}
	return nil
}
func (l *leaseFailure) Discard() error                    { return l.operation("discard") }
func (l *leaseFailure) MarkStopped(context.Context) error { return l.operation("mark") }
func (l *leaseFailure) Close() error                      { return l.operation("close") }

func TestLeaseHeartbeatFailureStopsAdmissionAndPersistence(t *testing.T) {
	for _, scenario := range []string{"storage failure", "cancelled check"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			persistence, stop := context.WithCancel(context.Background())
			defer stop()
			var logs bytes.Buffer
			lease := &leaseFailure{lost: make(chan struct{}), check: func() error {
				if scenario == "cancelled check" {
					cancel()
				}
				return errors.New("fixture heartbeat unavailable")
			}}
			owner := &runtimeOwner{owner: lease, ctx: ctx, cancel: cancel, stopPersistence: stop, logger: slog.New(slog.NewTextHandler(&logs, nil))}
			var workers sync.WaitGroup
			owner.startMonitor(&workers)
			done := make(chan struct{})
			go func() { workers.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("failed heartbeat did not stop monitor")
			}
			if ctx.Err() == nil {
				t.Fatal("failed heartbeat left admission alive")
			}
			if scenario == "storage failure" && (persistence.Err() == nil || !owner.ownershipLost.Load()) {
				t.Fatal("lost lease left persistence authority alive")
			}
			if scenario == "cancelled check" && strings.Contains(logs.String(), "ownership lost") {
				t.Fatal("normal cancellation misreported lost ownership")
			}
		})
	}
}

func TestLeaseReleasePreservesDirtyGenerationAndStillClosesAfterMarkFailure(t *testing.T) {
	for _, scenario := range []string{"discard", "mark", "close"} {
		t.Run(scenario, func(t *testing.T) {
			lease := &leaseFailure{lost: make(chan struct{}), failure: scenario}
			var logs bytes.Buffer
			owner := &runtimeOwner{owner: lease, logger: slog.New(slog.NewTextHandler(&logs, nil))}
			owner.release(scenario == "discard")
			want := "mark,close"
			if scenario == "discard" {
				want = "discard"
			}
			if strings.Join(lease.calls, ",") != want || !strings.Contains(logs.String(), "failed") || strings.Contains(logs.String(), "private lease failure") {
				t.Fatal("unsafe lease release sequence or diagnostic", lease.calls, logs.String())
			}
		})
	}
}

func TestReadinessFailsImmediatelyWhenLeaseLossIsSignalled(t *testing.T) {
	lost := make(chan struct{})
	engine := &Engine{runtimeOwner: &runtimeOwner{owner: &leaseFailure{lost: lost}, ctx: context.Background()}}
	if !engine.Ready() {
		t.Fatal("healthy lease unavailable")
	}
	close(lost)
	if engine.Ready() {
		t.Fatal("readiness ignored lease loss while monitor was pending")
	}
}
