package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"piped/internal/capacity"
)

type capacityAfterPrepare struct {
	deployment
	guard *updateCapacity
	block bool
}

func (target *capacityAfterPrepare) Prepare(ctx context.Context, release Release, current Metadata) error {
	if err := target.deployment.Prepare(ctx, release, current); err != nil {
		return err
	}
	if target.block {
		target.guard.limited, target.block = true, false
	}
	return nil
}

func TestCapacityAbortPermitsHealthyRetryWithoutRestartOrDowntime(t *testing.T) {
	for _, kind := range []string{"native", "docker"} {
		t.Run(kind, func(t *testing.T) {
			bounded, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			var target deployment
			var pending string
			var native *nativeDeployment
			var engine *companionEngine
			guard := &updateCapacity{}
			if kind == "native" {
				native = nativeFixture(t)
				stageFixture(t, native, "v1.0.1", strings.Repeat("a", 64))
				readyFixture(t, native, "v1.0.1")
				if err := native.Start(context.Background()); err != nil {
					t.Fatal(err)
				}
				target, pending = native, native.pending
			} else {
				docker, fixture := companionFixture(t)
				docker.options.Companion = ""
				target, pending, engine = docker, docker.pending, fixture
			}
			wrapper := &capacityAfterPrepare{deployment: target, guard: guard, block: true}
			agent := newTestAgent(t, wrapper)
			if native != nil {
				candidate, err := get(context.Background(), native.download, repository+"/releases/download/v1.0.1/piped-"+runtime.GOARCH, 1<<20)
				if err != nil {
					t.Fatal(err)
				}
				bundle, err := get(context.Background(), agent.download, repository+"/releases/download/v1.0.1/piped-plugins.tar.gz", 1<<20)
				if err != nil {
					t.Fatal(err)
				}
				registerAssetFixtures(t, agent.download, func(string) map[string][]byte {
					return map[string][]byte{"piped-" + runtime.GOARCH: candidate, "piped-plugins.tar.gz": bundle}
				})
				signAgentFixtures(t, agent, "v1.0.0", "v1.0.1")
			}
			ctx := capacity.WithMonitor(bounded, guard)
			agent.apply(ctx, Release{Version: "v1.0.1"})
			if status := agent.snapshot(); status.Message != "Update stopped before restart because local storage capacity is low or unavailable." {
				t.Fatal("capacity refusal did not complete safe cleanup", status)
			}
			current, err := target.Current(context.Background())
			if err != nil || current.Version != "v1.0.0" {
				t.Fatal("preflight changed the installation", current, err)
			}
			if _, err := os.Lstat(pending); !os.IsNotExist(err) {
				t.Fatal("preflight retained a blocking journal", err)
			}
			if _, err := os.Lstat(filepath.Join(agent.directory, officialSnapshotName("v1.0.1"))); !os.IsNotExist(err) {
				t.Fatal("preflight retained its failed plugin candidate", err)
			}
			if native != nil {
				if native.process == nil {
					t.Fatal("capacity refusal lost the original server")
				}
				select {
				case <-native.done:
					t.Fatal("capacity refusal stopped the original server")
				default:
				}
			} else {
				for _, call := range engine.calls {
					if strings.Contains(call, "/stop") || strings.Contains(call, "/rename") || strings.HasSuffix(call, "/start") {
						t.Fatal("capacity refusal caused downtime", call)
					}
				}
			}
			guard.limited = false
			agent.apply(ctx, Release{Version: "v1.0.1"})
			if agent.snapshot().Phase != "complete" {
				t.Fatal("healthy retry could not complete without updater restart", agent.snapshot())
			}
		})
	}
}

func TestNativeAbortPreservesChangedFilesAndRetainedExecutable(t *testing.T) {
	for _, scenario := range []string{"unprepared", "cancelled", "missing binary", "changed binary", "changed previous", "changed pending", "changed stage", "modified pending", "stage already removed", "success"} {
		t.Run(scenario, func(t *testing.T) {
			n := nativeFixture(t)
			ctx := context.Background()
			if scenario == "unprepared" {
				if err := n.Abort(ctx); err != nil {
					t.Fatal(err)
				}
				return
			}
			stageFixture(t, n, "v1.0.1", strings.Repeat("a", 64))
			if err := n.Prepare(preparedFixtureContext(t, ctx, n, "v1.0.1"), Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}); err != nil {
				t.Fatal(err)
			}
			changed := ""
			switch scenario {
			case "cancelled":
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelled
			case "missing binary":
				if err := os.Remove(n.binary); err != nil {
					t.Fatal(err)
				}
			case "stage already removed":
				if err := os.Remove(n.staged); err != nil {
					t.Fatal(err)
				}
			case "modified pending":
				changed = n.pending
				if err := os.WriteFile(changed, []byte("operator-owned"), 0600); err != nil {
					t.Fatal(err)
				}
			case "changed binary", "changed previous", "changed pending", "changed stage":
				changed = map[string]string{"changed binary": n.binary, "changed previous": n.previous, "changed pending": n.pending, "changed stage": n.staged}[scenario]
				if err := os.Rename(changed, changed+".saved"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(changed, []byte("operator-owned"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := n.Abort(ctx)
			success := scenario == "success" || scenario == "stage already removed"
			if (err == nil) != success {
				t.Fatal("unsafe abort outcome", scenario, err)
			}
			if changed != "" {
				if data, err := os.ReadFile(changed); err != nil || string(data) != "operator-owned" {
					t.Fatal("abort altered changed files", err)
				}
			}
			if success {
				if err := n.Abort(context.Background()); err != nil {
					t.Fatal("repeated abort failed", err)
				}
				if _, err := os.Stat(n.previous); err != nil {
					t.Fatal("abort discarded the retained executable", err)
				}
			}
		})
	}
}

func TestDockerAbortRefusesChangedOrUnavailablePreparedState(t *testing.T) {
	for _, scenario := range []string{"unprepared", "malformed", "changed journal", "authorized", "phase", "worker", "inspect", "replacement", "stopped", "candidate cleanup", "compose", "compose changed", "success"} {
		t.Run(scenario, func(t *testing.T) {
			d, e := companionFixture(t)
			if scenario == "unprepared" {
				if err := d.Abort(context.Background()); err != nil {
					t.Fatal(err)
				}
				return
			}
			if strings.HasPrefix(scenario, "compose") {
				d, _ = composeDeploymentFixture(t)
			}
			ctx := preparedFixtureContext(t, context.Background(), d, "v1.0.1")
			if err := d.Prepare(ctx, Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "malformed":
				if err := os.WriteFile(d.pending, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "changed journal":
				changed := d.journal
				changed.Nonce = strings.Repeat("f", 32)
				if err := writeUpdateState(filepath.Dir(d.pending), filepath.Base(d.pending), changed); err != nil {
					t.Fatal(err)
				}
			case "authorized", "phase", "worker":
				if scenario == "authorized" {
					d.journal.Companion.Authorized = true
				} else if scenario == "phase" {
					d.journal.Companion.Phase = "handoff"
				} else {
					d.journal.Companion.Worker = helperWorkerID
				}
				if err := d.saveJournal(); err != nil {
					t.Fatal(err)
				}
			case "inspect":
				e.failure = "GET /containers/piped/json"
			case "replacement", "stopped":
				current := e.containers[oldContainerID]
				if scenario == "replacement" {
					current.ID = newContainerID
				} else {
					current.State.Running = false
				}
				e.containers[oldContainerID] = current
			case "candidate cleanup":
				e.failure = "DELETE /containers/" + d.candidateName()
			case "compose changed":
				if err := os.WriteFile(filepath.Join(d.composeDirectory, composeOverrideName), []byte("operator configuration"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := d.Abort(context.Background())
			success := scenario == "success" || scenario == "compose"
			if (err == nil) != success {
				t.Fatal("unsafe container abort outcome", scenario, err)
			}
			if !success {
				if _, err := os.Lstat(d.pending); err != nil {
					t.Fatal("failed abort discarded recovery authority", err)
				}
			}
			for _, call := range e.calls {
				if strings.Contains(call, "/stop") || strings.Contains(call, "/rename") {
					t.Fatal("abort interrupted a container", call)
				}
			}
		})
	}
}

func TestFailedPreparationAbortKeepsTheRunningInstallationAndExplainsRecovery(t *testing.T) {
	guard := &updateCapacity{}
	target := &capacityDeployment{guard: guard, deploymentFixture: deploymentFixture{fail: "abort"}}
	agent := newTestAgent(t, target)
	agent.apply(capacity.WithMonitor(context.Background(), guard), Release{Version: "v1.0.1"})
	if status := agent.snapshot(); status.Phase != "failed" || !strings.Contains(status.Message, "Prepared state could not be cleaned up") {
		t.Fatal("failed abort was acknowledged or hidden", status)
	}
	for _, call := range target.calls {
		if call == "stop" || call == "replace" || call == "start" {
			t.Fatal("failed abort caused downtime", target.calls)
		}
	}
}

type cancelledPreparation struct {
	deploymentFixture
	cancel         context.CancelFunc
	cleanupContext context.Context
	cleanupError   error
}

func (target *cancelledPreparation) Prepare(ctx context.Context, release Release, current Metadata) error {
	if err := target.deploymentFixture.Prepare(ctx, release, current); err != nil {
		return err
	}
	target.cancel()
	return nil
}

func (target *cancelledPreparation) Abort(ctx context.Context) error {
	target.cleanupContext = ctx
	target.cleanupError = ctx.Err()
	return target.deploymentFixture.Abort(ctx)
}

func TestPreparationAbortHasAnIndependentBoundedContextAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	target := &cancelledPreparation{cancel: cancel}
	agent := newTestAgent(t, target)
	agent.apply(ctx, Release{Version: "v1.0.1"})
	if !errors.Is(ctx.Err(), context.Canceled) || target.cleanupContext == nil {
		t.Fatal("cancelled preparation did not reach cleanup")
	}
	if target.cleanupError != nil {
		t.Fatal("cleanup inherited the cancelled operation", target.cleanupError)
	}
	// apply has returned and cancelled its private cleanup deadline. Inspect
	// the deadline itself rather than mistaking that final cancellation for
	// inheritance from the already-cancelled original operation.
	deadline, bounded := target.cleanupContext.Deadline()
	if !bounded || deadline.Before(time.Now()) || deadline.After(time.Now().Add(time.Minute)) {
		t.Fatal("preparation cleanup was not independently bounded")
	}
	for _, call := range target.calls {
		if call == "stop" || call == "replace" || call == "start" {
			t.Fatal("cancelled preflight interrupted the running installation", target.calls)
		}
	}
}
