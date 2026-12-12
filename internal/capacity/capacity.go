// Package capacity protects local write headroom without putting filesystem I/O
// on readiness, HTTP admission or execution-output acknowledgement paths.
package capacity

import (
	"context"
	"sync/atomic"
	"time"

	"piped/internal/problem"
)

const DefaultMinimumMiB = 256

var ErrLimited = problem.New(problem.Unavailable, "local storage capacity is low or unavailable; free disk space before starting more work")

type contextKey struct{}

type State struct {
	Known        bool
	Limited      bool
	AvailableMiB uint64
	MinimumMiB   uint32
}

type sample struct {
	State
	checked time.Time
}

type Monitor struct {
	minimum uint32
	latest  atomic.Pointer[sample]
	now     func() time.Time
	done    chan struct{}
}

// Watch has one coalesced probe worker, independent of request volume. A stalled
// OS filesystem probe cannot create more workers; its cached result expires and
// fails closed. It owns no database or execution lease and never writes files.
func Watch(ctx context.Context, minimumMiB uint32, paths ...string) *Monitor {
	monitor := &Monitor{minimum: minimumMiB, now: time.Now, done: make(chan struct{})}
	if minimumMiB == 0 {
		monitor.latest.Store(&sample{State: State{Known: true}, checked: time.Now()})
		close(monitor.done)
		return monitor
	}
	go monitor.watch(ctx, append([]string(nil), paths...), availableMiB)
	return monitor
}

func (monitor *Monitor) watch(ctx context.Context, paths []string, probe func(string) (uint64, error)) {
	defer close(monitor.done)
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		state := State{Known: true, MinimumMiB: monitor.minimum}
		found := false
		for _, path := range paths {
			if path == "" {
				continue
			}
			available, err := probe(path)
			if err != nil {
				state.Known = false
				break
			}
			if !found || available < state.AvailableMiB {
				state.AvailableMiB = available
			}
			found = true
		}
		state.Known = state.Known && found
		state.Limited = !state.Known || state.AvailableMiB < uint64(state.MinimumMiB)
		monitor.latest.Store(&sample{State: state, checked: monitor.now()})
		timer.Reset(5 * time.Second)
	}
}

func (monitor *Monitor) State() State {
	if monitor == nil {
		return State{Known: true}
	}
	if monitor.minimum == 0 {
		return State{Known: true}
	}
	latest := monitor.latest.Load()
	if latest == nil || monitor.now().Sub(latest.checked) > 15*time.Second {
		return State{Limited: true, MinimumMiB: monitor.minimum}
	}
	return latest.State
}

// Guard is cached aggregate state, independent of the operating-system probe.
// Execution and update code cannot trigger filesystem work through this port.
type Guard interface{ State() State }

func FromContext(ctx context.Context) Guard {
	monitor, _ := ctx.Value(contextKey{}).(Guard)
	return monitor
}

func WithMonitor(ctx context.Context, monitor Guard) context.Context {
	if monitor == nil {
		return ctx
	}
	return context.WithValue(ctx, contextKey{}, monitor)
}

func Inherit(ctx, source context.Context) context.Context {
	if source == nil {
		return ctx
	}
	return WithMonitor(ctx, FromContext(source))
}

func Snapshot(ctx context.Context) State {
	guard := FromContext(ctx)
	if guard == nil {
		return State{Known: true}
	}
	return guard.State()
}

func Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	state := Snapshot(ctx)
	if !state.Known || state.Limited {
		return ErrLimited
	}
	return nil
}
