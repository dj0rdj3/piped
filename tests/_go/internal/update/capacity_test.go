package update

import (
	"context"
	"strings"
	"testing"

	"piped/internal/capacity"
)

type updateCapacity struct {
	limited bool
	minimum uint32
}

func (state *updateCapacity) State() capacity.State {
	return capacity.State{Known: true, Limited: state.limited, MinimumMiB: state.minimum, AvailableMiB: uint64(state.minimum) + 1024}
}

type capacityDeployment struct {
	deploymentFixture
	guard *updateCapacity
}

func (target *capacityDeployment) Prepare(ctx context.Context, release Release, current Metadata) error {
	err := target.deploymentFixture.Prepare(ctx, release, current)
	target.guard.limited = true
	return err
}

func TestUpdateCapacityPreflightCannotStopTheRunningInstallation(t *testing.T) {
	for _, when := range []string{"before download", "after download"} {
		t.Run(when, func(t *testing.T) {
			guard := &updateCapacity{limited: when == "before download", minimum: 256}
			target := &capacityDeployment{guard: guard}
			agent := newTestAgent(t, target)
			agent.apply(capacity.WithMonitor(context.Background(), guard), Release{Version: "v1.0.1"})
			status := agent.snapshot()
			if status.Phase != "failed" {
				t.Fatal("limited capacity updated software", status)
			}
			for _, call := range target.calls {
				if call == "stop" || call == "replace" || call == "start" {
					t.Fatal("capacity failure caused downtime", target.calls)
				}
			}
		})
	}
}

func TestNativeStagingRespectsItsOwnDestinationReserveBeforeWriting(t *testing.T) {
	native := nativeFixture(t)
	stageFixture(t, native, "v1.0.1", strings.Repeat("a", 64))
	ctx := preparedFixtureContext(t, context.Background(), native, "v1.0.1")
	ctx = capacity.WithMonitor(ctx, &updateCapacity{minimum: ^uint32(0)})
	if err := native.Prepare(ctx, Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}); err == nil {
		t.Fatal("candidate staging consumed reserved disk")
	}
}
