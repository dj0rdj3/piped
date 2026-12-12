package update

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func interruptedNativeReplacement(t *testing.T) *nativeDeployment {
	t.Helper()
	n := nativeFixture(t)
	n.dataDirectory = privateDirectory(t)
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
	// A restart loads the installed candidate before startup restores the old
	// executable. Admission must wait until both processes run restored code.
	n.supervisorVersion = "v1.0.1"
	return n
}

func TestInterruptedNativeReplacementReloadsTheRestoredSupervisor(t *testing.T) {
	n := interruptedNativeReplacement(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := newAgent(n, n.dataDirectory).runNative(ctx, n.dataDirectory, n)
	if !errors.Is(err, errNativeRefresh) {
		t.Fatal("restoration left the candidate supervisor running", err)
	}
	state, err := n.handoffState()
	if err != nil || state.Phase != "rollback" || state.Previous != "v1.0.0" {
		t.Fatal("restored supervisor refresh lost durable recovery authority", state, err)
	}
	if n.process != nil {
		t.Fatal("server started before restored supervisor refresh")
	}
}

func TestInterruptedNativeReplacementPreservesAuthorityOnRecoveryFailure(t *testing.T) {
	for _, scenario := range []string{"previous missing", "current missing", "different supervisor", "different schema", "damaged checkpoint", "ordinary restoration", "restoration"} {
		t.Run(scenario, func(t *testing.T) {
			n := interruptedNativeReplacement(t)
			switch scenario {
			case "previous missing":
				if err := os.Remove(n.previous); err != nil {
					t.Fatal(err)
				}
			case "current missing":
				if err := os.Remove(n.binary); err != nil {
					t.Fatal(err)
				}
			case "different supervisor":
				n.supervisorVersion = "v1.0.2"
			case "different schema":
				executableFixture(t, n.binary, "v1.0.1", strings.Repeat("b", 64))
			case "damaged checkpoint":
				if err := os.WriteFile(n.pending, []byte(`{"format":1,"unexpected":true}`), 0600); err != nil {
					t.Fatal(err)
				}
			case "ordinary restoration":
				// Restoration happened before a prior directory sync failed, so
				// the old executable is running with ordinary intent still present.
				n.supervisorVersion = "v1.0.0"
				if err := os.Remove(n.binary); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(n.previous, n.binary); err != nil {
					t.Fatal(err)
				}
				fallthrough
			case "restoration":
				if err := os.Mkdir(n.staged, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(n.staged, "operator-owned"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := newAgent(n, n.dataDirectory).runNative(context.Background(), n.dataDirectory, n)
			if err == nil || errors.Is(err, errNativeRefresh) {
				t.Fatal("failed recovery started or refreshed the installation", scenario, err)
			}
			if _, err := os.Stat(n.pending); err != nil {
				t.Fatal("failed startup discarded ordinary recovery intent", err)
			}
			if n.process != nil {
				t.Fatal("failed recovery started a server")
			}
		})
	}
}

func TestRestoredNativeSupervisorCanSkipTheInterruptedCandidateOnItsNextUpdate(t *testing.T) {
	n := interruptedNativeReplacement(t)
	ctx := context.Background()
	if err := newAgent(n, n.dataDirectory).runNative(ctx, n.dataDirectory, n); !errors.Is(err, errNativeRefresh) {
		t.Fatal(err)
	}
	n.supervisorVersion = "v1.0.0"
	readyFixture(t, n, "v1.0.0")
	if resumed, err := n.resumeNativeHandoff(ctx, newAgent(n, n.dataDirectory), n.dataDirectory); !resumed || err != nil {
		t.Fatal("restored supervisor could not finish recovery", resumed, err)
	}
	for _, marker := range []string{n.pending, n.binary + ".update-handoff"} {
		if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("completed recovery retained an admission-blocking marker", err)
		}
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	stageFixture(t, n, "v1.0.2", strings.Repeat("a", 64))
	current, err := n.Current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Prepare(preparedFixtureContext(t, ctx, n, "v1.0.2"), Release{Version: "v1.0.2"}, current); err != nil {
		t.Fatal("next update could not prepare", err)
	}
	if err := n.Replace(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.prepareNativeHandoff(ctx, "v1.0.2"); err != nil {
		t.Fatal("skipping the interrupted candidate prevented the next supervisor refresh", err)
	}
}

func TestNativeStartupCompletesAnInterruptedCheckpointBeforeOpeningAdmission(t *testing.T) {
	for _, scenario := range []string{"success", "start failure", "readiness failure", "commit failure", "post-commit readiness failure", "cleanup failure"} {
		t.Run(scenario, func(t *testing.T) {
			n, journal, status, _ := nativeCheckpointFixture(t)
			n.dataDirectory = privateDirectory(t)
			n.supervisorVersion = journal.Source.Version
			journal.Checkpoint = status.ID
			if err := writeUpdateState(filepath.Dir(n.pending), filepath.Base(n.pending), journal); err != nil {
				t.Fatal(err)
			}
			retained := n.pending
			readyFixture(t, n, journal.Source.Version)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			failure := errors.New("synthetic recovered application failure")
			restored, committed, reached := false, false, false
			n.checkpointRunner = func(_ context.Context, binary string, arguments ...string) ([]byte, error) {
				switch arguments[1] {
				case "status":
					if restored && n.process != nil && scenario == "readiness failure" {
						reached = true
						cancel()
						return nil, failure
					}
					if committed && scenario == "cleanup failure" {
						reached = true
						n.pending = filepath.Join(n.dataDirectory, "absent", "pending")
					}
					if committed && scenario == "post-commit readiness failure" {
						reached = true
						cancel()
					}
					return json.Marshal(status)
				case "restore":
					if binary != n.staged {
						t.Fatal("startup restored SQL with unverified source code")
					}
					restored, status.Phase = true, "restored"
					if scenario == "start failure" {
						reached = true
						if err := os.Chmod(n.previous, 0600); err != nil {
							t.Fatal(err)
						}
					}
					return nil, nil
				case "commit":
					if !restored || binary != n.binary {
						t.Fatal("source commit preceded restoration or used a retained candidate")
					}
					if scenario == "commit failure" {
						reached = true
						return nil, failure
					}
					committed, status.Phase = true, "rolled_back"
					return nil, nil
				default:
					t.Fatal("startup ran an unexpected maintenance operation", arguments)
					return nil, failure
				}
			}
			agent := newAgent(n, n.dataDirectory)
			if scenario == "success" {
				joined := make(chan struct{})
				defer func() { cancel(); <-joined }()
				go func() {
					defer close(joined)
					ticker := time.NewTicker(time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-ctx.Done():
							return
						case <-ticker.C:
							if agent.snapshot().Phase == "rolled_back" {
								cancel()
								return
							}
						}
					}
				}()
			}
			err := agent.runNative(ctx, n.dataDirectory, n)
			if scenario == "success" {
				if !restored || !committed || agent.snapshot().Phase != "rolled_back" || err != nil {
					t.Fatal("startup opened admission before complete source recovery", restored, committed, agent.snapshot(), err)
				}
				if _, err := os.Stat(retained); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("complete recovered startup retained an unfinished journal", err)
				}
			} else if !reached || err == nil {
				t.Fatal("failed recovered startup was acknowledged", reached, err)
			} else if _, err := os.Stat(retained); err != nil {
				t.Fatal("failed recovered startup lost repeatable recovery authority", err)
			}
			if err := n.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
