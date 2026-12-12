package execution

import (
	"context"
	"errors"
	"testing"
)

func TestReadCommandsFollowCallerAndServiceCancellation(t *testing.T) {
	f := newFixture(t, "parallel", false)
	for _, service := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		if service {
			f.engine.Close()
		} else {
			cancel()
		}
		if _, err := f.engine.View(ctx, f.actor, "missing"); !errors.Is(err, context.Canceled) {
			t.Fatalf("view ignored cancellation (service=%v): %v", service, err)
		}
		if _, err := f.engine.Output(ctx, f.actor, OutputRequest{RunID: "missing", HostID: "missing"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("output ignored cancellation (service=%v): %v", service, err)
		}
		cancel()
	}
}

func TestOutputCommandsRejectConflictingAndInvalidHistoryCursors(t *testing.T) {
	f := newFixture(t, "parallel", false)
	for _, request := range []OutputRequest{
		{Before: -1}, {Offset: -1}, {Offset: 4097}, {Offset: 1},
		{Before: 1, After: 1}, {Before: 1, Tail: true}, {After: -1},
		{Tail: true, After: 1},
	} {
		request.RunID, request.HostID = "cursor-run", "cursor-host"
		if _, err := f.engine.Output(context.Background(), f.actor, request); !errors.Is(err, ErrOutputCursor) {
			t.Fatalf("invalid output cursor reached history storage: %+v, %v", request, err)
		}
	}
}
