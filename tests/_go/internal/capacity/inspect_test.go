package capacity

import (
	"context"
	"testing"
	"time"
)

func TestDiagnosticInspectionSamplesWithoutCreatingPaths(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	state := Inspect(ctx, 1, t.TempDir())
	if !state.Known || state.MinimumMiB != 1 {
		t.Fatal("diagnostic failed to sample existing local storage", state)
	}
	if disabled := Inspect(ctx, 0, "\x00"); !disabled.Known || disabled.Limited {
		t.Fatal("disabled capacity check performed an invalid filesystem probe", disabled)
	}
	unknown := Inspect(ctx, 1, "\x00")
	if unknown.Known || !unknown.Limited {
		t.Fatal("unavailable storage appeared healthy", unknown)
	}
}

func TestDiagnosticInspectionCancellationBoundsAStalledSample(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if state := Inspect(ctx, 256, t.TempDir()); state.Known || !state.Limited {
		t.Fatal("cancelled inspection appeared healthy", state)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	monitor := &Monitor{minimum: 256, now: time.Now}
	state := inspectMonitor(ctx, monitor)
	if state.Known || !state.Limited || ctx.Err() == nil {
		t.Fatal("stalled filesystem sample did not honor cancellation", state)
	}
}
