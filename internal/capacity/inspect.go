package capacity

import (
	"context"
	"time"
)

// Inspect waits for one read-only sample for an operator's diagnostic command.
// HTTP admission and health paths must continue using the cached Snapshot.
func Inspect(ctx context.Context, minimumMiB uint32, paths ...string) State {
	if ctx.Err() != nil {
		return State{Limited: true, MinimumMiB: minimumMiB}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	monitor := Watch(ctx, minimumMiB, paths...)
	return inspectMonitor(ctx, monitor)
}

func inspectMonitor(ctx context.Context, monitor *Monitor) State {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		if monitor.latest.Load() != nil {
			return monitor.State()
		}
		select {
		case <-ctx.Done():
			return State{Limited: true, MinimumMiB: monitor.minimum}
		case <-ticker.C:
		}
	}
}
