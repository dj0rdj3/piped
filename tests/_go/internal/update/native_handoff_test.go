package update

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func preparedNativeHandoff(t *testing.T) (*nativeDeployment, nativeHandoff) {
	t.Helper()
	n := nativeFixture(t)
	n.dataDirectory = privateDirectory(t)
	n.supervisorVersion = "v1.0.0"
	current, err := n.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	stageFixture(t, n, "v1.0.1", current.Schema)
	if err := n.Prepare(preparedFixtureContext(t, context.Background(), n, "v1.0.1"), Release{Version: "v1.0.1"}, current); err != nil {
		t.Fatal(err)
	}
	if err := n.Replace(context.Background()); err != nil {
		t.Fatal(err)
	}
	readyFixture(t, n, "v1.0.1")
	managed, refresh := context.WithCancelCause(context.Background())
	t.Cleanup(func() { refresh(nil) })
	n.refresh = refresh
	if err := n.Healthy(context.Background(), "v1.0.1"); !errors.Is(err, errNativeRefresh) {
		t.Fatal("server readiness committed an update before refreshing its supervisor", err)
	}
	if !errors.Is(context.Cause(managed), errNativeRefresh) {
		t.Fatal("successful verification did not request supervisor refresh")
	}
	if _, err := os.Stat(n.pending); err != nil {
		t.Fatal("supervisor handoff discarded rollback authority", err)
	}
	state, err := n.handoffState()
	if err != nil {
		t.Fatal(err)
	}
	return n, state
}

type nativeRefreshDeploymentFixture struct{ deploymentFixture }

func (f *nativeRefreshDeploymentFixture) Healthy(context.Context, string) error {
	if err := f.call("healthy"); err != nil {
		return err
	}
	return errNativeRefresh
}

func TestNativeRefreshClosesAdmissionWithoutRacingRollback(t *testing.T) {
	fixture := &nativeRefreshDeploymentFixture{}
	agent := newTestAgent(t, fixture)
	agent.apply(context.Background(), Release{Version: "v1.0.1"})
	if !agent.closing || agent.snapshot().Phase != "checking" || slices.Contains(fixture.calls, "rollback") {
		t.Fatal("native refresh raced rollback or claimed early commitment", agent.snapshot(), fixture.calls)
	}
	agent.status.Available = Release{Version: "v1.0.1"}
	if agent.start(context.Background(), "v1.0.1") {
		t.Fatal("native refresh admitted a second update")
	}
}

func TestNativeStartupAndPreparationKeepHandoffFailuresVisible(t *testing.T) {
	n, state := preparedNativeHandoff(t)
	state.Phase = "invalid"
	if err := n.saveHandoff(state); err != nil {
		t.Fatal(err)
	}
	if err := newAgent(n, n.dataDirectory).runNative(context.Background(), n.dataDirectory, n); err == nil {
		t.Fatal("supervisor swallowed rejected startup recovery")
	}
	state.Phase = "candidate"
	if err := n.saveHandoff(state); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(n.binary); err != nil {
		t.Fatal(err)
	}
	if err := n.Healthy(context.Background(), state.Candidate); err == nil || errors.Is(err, errNativeRefresh) {
		t.Fatal("preparation failure transferred supervisor ownership", err)
	}
}

func TestNativeRollbackCannotProceedAfterFailedStopOrRestore(t *testing.T) {
	for _, scenario := range []string{"stop", "restore"} {
		t.Run(scenario, func(t *testing.T) {
			n, state := preparedNativeHandoff(t)
			if scenario == "stop" {
				process, err := os.FindProcess(os.Getpid())
				if err != nil {
					t.Fatal(err)
				}
				if err := process.Release(); err != nil {
					t.Fatal(err)
				}
				n.process = &exec.Cmd{Process: process}
				defer func() { n.process = nil }()
				if err := n.rollbackNativeHandoff(context.Background()); err == nil {
					t.Fatal("failed stop proceeded to restore")
				}
			} else {
				state.Phase = "rollback"
				if err := n.saveHandoff(state); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(n.staged, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(n.staged, "keep"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := n.resumeNativeHandoff(context.Background(), newAgent(n, n.dataDirectory), n.dataDirectory); err == nil {
					t.Fatal("failed restore proceeded to server startup")
				}
			}
			if _, err := os.Stat(n.previous); err != nil {
				t.Fatal("failure discarded retained executable", err)
			}
		})
	}
}

func TestNativeSupervisorExecFailureRestoresOrRetainsRecovery(t *testing.T) {
	for _, scenario := range []string{"exec", "restore failure", "different supervisor", "resume previous"} {
		t.Run(scenario, func(t *testing.T) {
			n, _ := preparedNativeHandoff(t)
			before := Version
			Version = "v1.0.0"
			t.Cleanup(func() { Version = before })
			if scenario == "different supervisor" {
				Version = "v0.9.0"
			}
			readyFixture(t, n, "v1.0.0")
			listen := strings.TrimSuffix(strings.TrimPrefix(n.health, "http://"), "/api/ready")
			n.host = listen
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			execFailure := errors.New("fixture exec rejected")
			calls := 0
			if scenario == "resume previous" {
				done := make(chan struct{})
				go func() {
					defer close(done)
					ticker := time.NewTicker(10 * time.Millisecond)
					defer ticker.Stop()
					client := NewClient(n.dataDirectory, "v1.0.0")
					for {
						select {
						case <-ctx.Done():
							return
						case <-ticker.C:
							var status Status
							if readUpdateState(n.dataDirectory, progressName, &status) == nil && status.Phase == "rolled_back" {
								if _, err := get(ctx, client.client, "http://updater/ready", 4096); err == nil {
									cancel()
									return
								}
							}
						}
					}
				}()
				t.Cleanup(func() { cancel(); <-done })
			}
			args := []string{"--listen", listen}
			err := superviseNative(ctx, n.binary, n.dataDirectory, listen, args, func(path string, argv, environment []string) error {
				calls++
				if path != n.binary || !reflect.DeepEqual(argv, append([]string{n.binary}, args...)) || !reflect.DeepEqual(environment, os.Environ()) {
					t.Fatal("supervisor exec changed its executable, original arguments or environment")
				}
				if scenario == "exec" {
					return nil
				}
				if scenario == "restore failure" {
					if err := os.Remove(n.previous); err != nil {
						t.Fatal(err)
					}
				}
				return execFailure
			})
			if calls != 1 {
				t.Fatal("supervisor did not reach the exec boundary exactly once", calls, err)
			}
			if scenario == "exec" || scenario == "resume previous" {
				if err != nil {
					t.Fatal("valid supervisor transfer or old-code recovery failed", err)
				}
			} else if !errors.Is(err, execFailure) {
				t.Fatal("exec failure disappeared", err)
			}
			if scenario == "resume previous" {
				metadata, err := n.Current(context.Background())
				if err != nil || metadata.Version != "v1.0.0" {
					t.Fatal("failed exec did not restore the previous binary", metadata, err)
				}
				if _, err := os.Stat(n.binary + ".update-handoff"); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("resumed previous supervisor did not complete rollback", err)
				}
			} else if _, err := os.Stat(n.binary + ".update-handoff"); err != nil {
				t.Fatal("incomplete exec discarded recovery intent", err)
			}
		})
	}
}

func TestNativeSupervisorFailedSecondStartupNeverCommitsTheCandidate(t *testing.T) {
	for _, scenario := range []string{"candidate", "rollback unavailable", "cancelled", "previous startup", "progress unavailable", "pending cleanup"} {
		t.Run(scenario, func(t *testing.T) {
			n, state := preparedNativeHandoff(t)
			n.supervisorVersion = state.Candidate
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			directory := n.dataDirectory
			if scenario == "candidate" || scenario == "rollback unavailable" {
				data, err := os.ReadFile(n.binary)
				if err != nil {
					t.Fatal(err)
				}
				// Metadata remains valid, but the real server exits immediately.
				if err := os.WriteFile(n.binary, []byte(strings.Replace(string(data), "trap 'exit 0' TERM", "exit 1", 1)), 0700); err != nil {
					t.Fatal(err)
				}
				n.health = "http://["
			}
			switch scenario {
			case "rollback unavailable":
				if err := os.Mkdir(n.staged, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(n.staged, "keep"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "cancelled":
				cancel()
			case "previous startup":
				if err := n.rollbackNativeHandoff(ctx); err != nil {
					t.Fatal(err)
				}
				n.supervisorVersion = state.Previous
				n.health = "http://["
				ctx, cancel = context.WithTimeout(ctx, 20*time.Millisecond)
				defer cancel()
			case "progress unavailable":
				directory = filepath.Join(n.binary, "unavailable")
			case "pending cleanup":
				if err := os.Remove(n.pending); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(n.pending, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(n.pending, "keep"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			resumed, err := n.resumeNativeHandoff(ctx, newAgent(n, n.dataDirectory), directory)
			if !resumed || err == nil {
				t.Fatal("failed second startup claimed commitment", resumed, err)
			}
			if scenario == "candidate" && !errors.Is(err, errNativeRefresh) {
				t.Fatal("failed candidate did not request the retained supervisor", err)
			}
			if _, err := os.Stat(n.previous); err != nil {
				t.Fatal("failed startup lost rollback binary", err)
			}
			if _, err := n.handoffState(); err != nil {
				t.Fatal("failed startup lost repeatable intent", err)
			}
		})
	}
}

func TestNativeSupervisorAdmissionAndRollbackRejectUnsafeState(t *testing.T) {
	for _, scenario := range []string{"pending handoff", "missing parent", "writable parent"} {
		t.Run(scenario, func(t *testing.T) {
			n := nativeFixture(t)
			switch scenario {
			case "pending handoff":
				if err := os.WriteFile(n.binary+".update-handoff", nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "missing parent":
				n.binary = filepath.Join(filepath.Dir(n.binary), "missing", "piped")
			case "writable parent":
				if err := os.Chmod(filepath.Dir(n.binary), 0777); err != nil {
					t.Fatal(err)
				}
			}
			if err := n.Prepare(preparedFixtureContext(t, context.Background(), n, "v1.0.1"), Release{Version: "v1.0.1"}, Metadata{}); err == nil {
				t.Fatal("unsafe supervisor admission succeeded")
			}
		})
	}
	for _, scenario := range []string{"missing intent", "changed executable", "invalid intent", "mismatched rollback", "healthy rollback", "failed readiness"} {
		t.Run(scenario, func(t *testing.T) {
			n, state := preparedNativeHandoff(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			switch scenario {
			case "missing intent":
				if err := os.Remove(n.binary + ".update-handoff"); err != nil {
					t.Fatal(err)
				}
			case "changed executable":
				executableFixture(t, n.previous, "v9.0.0", state.Schema)
			case "invalid intent":
				if err := os.WriteFile(n.binary+".update-handoff", []byte("bad JSON"), 0600); err != nil {
					t.Fatal(err)
				}
			case "mismatched rollback":
				state.Previous = "v0.9.0"
				if err := n.saveHandoff(state); err != nil {
					t.Fatal(err)
				}
			}
			var err error
			if scenario == "missing intent" || scenario == "changed executable" {
				err = n.rollbackNativeHandoff(ctx)
			} else {
				readyFixture(t, n, "v1.0.0")
				if scenario == "failed readiness" {
					n.health = "http://["
					ctx, cancel = context.WithTimeout(ctx, 20*time.Millisecond)
					defer cancel()
				}
				err = n.Rollback(ctx)
			}
			if scenario == "healthy rollback" {
				if err != nil {
					t.Fatal("healthy explicit rollback failed", err)
				}
			} else if err == nil {
				t.Fatal(scenario, "was ignored")
			}
		})
	}
}

func TestNativeSupervisorMustRefreshBeforeCommittingAndKeepsRecoveryRepeatable(t *testing.T) {
	n, state := preparedNativeHandoff(t)
	agent := newAgent(n, n.dataDirectory)
	resumed, err := n.resumeNativeHandoff(context.Background(), agent, n.dataDirectory)
	if !resumed || !errors.Is(err, errNativeRefresh) || n.process != nil {
		t.Fatal("old supervisor started or committed the new installation", resumed, err)
	}
	if state.Candidate != "v1.0.1" || state.Previous != "v1.0.0" || state.Phase != "candidate" {
		t.Fatal("handoff did not bind both executable versions", state)
	}
	n.supervisorVersion = "v1.0.1"
	resumed, err = n.resumeNativeHandoff(context.Background(), agent, n.dataDirectory)
	if !resumed || err != nil || n.process == nil {
		t.Fatal("new supervisor did not activate the verified installation", resumed, err)
	}
	if status := agent.snapshot(); status.Current != "v1.0.1" || status.Phase != "complete" {
		t.Fatal("successful activation did not persist final UI progress", status)
	}
	for _, path := range []string{n.pending, n.binary + ".update-handoff"} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("committed activation retained a pending operation", path, err)
		}
	}
	if _, err := os.Stat(n.previous); err != nil {
		t.Fatal("activation discarded the previous executable", err)
	}
}

func TestNativeSupervisorRollbackSurvivesASecondInterruption(t *testing.T) {
	n, _ := preparedNativeHandoff(t)
	ctx := context.Background()
	if err := n.rollbackNativeHandoff(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := n.handoffState()
	if err != nil || state.Phase != "rollback" {
		t.Fatal("rollback lost its durable intent", state, err)
	}
	n.supervisorVersion = "v1.0.1"
	agent := newAgent(n, n.dataDirectory)
	resumed, err := n.resumeNativeHandoff(ctx, agent, n.dataDirectory)
	if !resumed || !errors.Is(err, errNativeRefresh) {
		t.Fatal("rollback retained the candidate supervisor", resumed, err)
	}
	if err := n.rollbackNativeHandoff(ctx); err != nil {
		t.Fatal("second interrupted rollback could not repeat safely", err)
	}
	n.supervisorVersion = "v1.0.0"
	readyFixture(t, n, "v1.0.0")
	if _, err := n.resumeNativeHandoff(ctx, agent, n.dataDirectory); err != nil {
		t.Fatal(err)
	}
	if status := agent.snapshot(); status.Current != "v1.0.0" || status.Phase != "rolled_back" {
		t.Fatal("rollback claimed an incorrect running version", status)
	}
}

func TestNativeSupervisorRejectsMalformedOrUnrelatedRecoveryBeforeStartup(t *testing.T) {
	for _, scenario := range []string{"format", "candidate", "previous", "order", "phase", "schema", "missing previous", "missing current", "changed previous", "changed current", "changed schema", "public executable", "symlink executable", "malformed JSON", "public intent"} {
		t.Run(scenario, func(t *testing.T) {
			n, state := preparedNativeHandoff(t)
			n.supervisorVersion = "v1.0.1"
			switch scenario {
			case "format":
				state.Format = 2
			case "candidate":
				state.Candidate = "development"
			case "previous":
				state.Previous = "invalid"
			case "order":
				state.Candidate = state.Previous
			case "phase":
				state.Phase = "unknown"
			case "schema":
				state.Schema = "invalid"
			case "missing previous":
				if err := os.Remove(n.previous); err != nil {
					t.Fatal(err)
				}
			case "missing current":
				if err := os.Remove(n.binary); err != nil {
					t.Fatal(err)
				}
			case "changed previous":
				executableFixture(t, n.previous, "v9.0.0", state.Schema)
			case "changed current":
				executableFixture(t, n.binary, "v9.0.0", state.Schema)
			case "changed schema":
				executableFixture(t, n.binary, state.Candidate, strings.Repeat("b", 64))
			case "public executable":
				if err := os.Chmod(n.binary, 0777); err != nil {
					t.Fatal(err)
				}
			case "symlink executable":
				if err := os.Remove(n.binary); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(n.previous, n.binary); err != nil {
					t.Fatal(err)
				}
			}
			if err := n.saveHandoff(state); err != nil {
				t.Fatal(err)
			}
			if scenario == "malformed JSON" {
				if err := os.WriteFile(n.binary+".update-handoff", []byte("not JSON"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "public intent" {
				if err := os.Chmod(n.binary+".update-handoff", 0644); err != nil {
					t.Fatal(err)
				}
			}
			resumed, err := n.resumeNativeHandoff(context.Background(), newAgent(n, n.dataDirectory), n.dataDirectory)
			if !resumed || err == nil || n.process != nil {
				t.Fatal("invalid native handoff started an executable or lost its error", resumed, err)
			}
			if _, err := os.Lstat(n.pending); err != nil {
				t.Fatal("rejected handoff destroyed recovery", err)
			}
		})
	}
}

func TestNativeSupervisorPreparationRefusesStaleIdentityAndUnsafeState(t *testing.T) {
	for _, scenario := range []string{"current", "previous", "supervisor", "schema", "intent write", "progress write"} {
		t.Run(scenario, func(t *testing.T) {
			n, _ := preparedNativeHandoff(t)
			if err := os.Remove(n.binary + ".update-handoff"); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "current":
				if err := os.Remove(n.binary); err != nil {
					t.Fatal(err)
				}
			case "previous":
				if err := os.Remove(n.previous); err != nil {
					t.Fatal(err)
				}
			case "supervisor":
				n.supervisorVersion = "v0.9.0"
			case "schema":
				executableFixture(t, n.binary, "v1.0.1", strings.Repeat("b", 64))
			case "intent write":
				if err := os.Mkdir(n.binary+".update-handoff", 0700); err != nil {
					t.Fatal(err)
				}
			case "progress write":
				n.dataDirectory = filepath.Join(n.binary, "unavailable")
			}
			if err := n.prepareNativeHandoff(context.Background(), "v1.0.1"); err == nil {
				t.Fatal("unsafe handoff preparation succeeded")
			}
		})
	}
}
