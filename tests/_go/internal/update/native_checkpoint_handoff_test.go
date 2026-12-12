package update

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/recovery"
)

func TestNativeHandoffValidatesHistoricalSchemaAndCurrentCheckpointJournal(t *testing.T) {
	for _, scenario := range []string{"legacy schema", "invalid historical schema", "missing journal", "different transition", "missing verified checkpoint"} {
		t.Run(scenario, func(t *testing.T) {
			n, journal, _, _ := nativeCheckpointFixture(t)
			n.dataDirectory = privateDirectory(t)
			n.supervisorVersion = journal.Source.Version
			if err := os.Rename(n.staged, n.binary); err != nil {
				t.Fatal(err)
			}
			if scenario == "legacy schema" || scenario == "invalid historical schema" {
				state := nativeHandoff{Format: 1, Candidate: journal.Target.Version, Previous: journal.Source.Version, Schema: journal.Target.Schema, Phase: "candidate"}
				if scenario == "invalid historical schema" {
					state.SourceSchema = "not-a-schema-fingerprint"
				}
				if err := n.saveHandoff(state); err != nil {
					t.Fatal(err)
				}
				actual, err := n.handoffState()
				if scenario == "legacy schema" {
					if err != nil || actual.previousSchema() != journal.Target.Schema {
						t.Fatal("same-schema historical handoff lost its source fingerprint", err)
					}
				} else if err == nil {
					t.Fatal("handoff accepted an invalid historical schema identity")
				}
				return
			}
			if scenario == "missing journal" {
				if err := os.Remove(n.pending); err != nil {
					t.Fatal(err)
				}
			} else if scenario == "different transition" {
				journal.Source.Version = "v0.9.0"
				if err := writeUpdateState(filepath.Dir(n.pending), filepath.Base(n.pending), journal); err != nil {
					t.Fatal(err)
				}
			}
			operationErr := n.prepareNativeHandoff(context.Background(), journal.Target.Version)
			if scenario == "missing journal" {
				if !errors.Is(operationErr, os.ErrNotExist) {
					t.Fatal("supervisor handoff did not propagate missing checkpoint authority", operationErr)
				}
			} else {
				message := "differs from its verified checkpoint transition"
				if scenario == "missing verified checkpoint" {
					message = "requires a verified database checkpoint"
				}
				if operationErr == nil || !strings.Contains(operationErr.Error(), message) {
					t.Fatal("supervisor handoff did not reach its missing/unrelated checkpoint boundary", operationErr)
				}
			}
			if _, err := os.Stat(n.binary + ".update-handoff"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refused handoff published supervisor replacement authority", err)
			}
		})
	}
}

func TestNativeHandoffCannotChooseRollbackAfterCommitOrFailedDirectionCheck(t *testing.T) {
	for _, scenario := range []string{"committed", "status failure", "intent failure"} {
		t.Run(scenario, func(t *testing.T) {
			n, journal, status, calls := nativeCheckpointFixture(t)
			journal.Checkpoint = status.ID
			if err := writeUpdateState(filepath.Dir(n.pending), filepath.Base(n.pending), journal); err != nil {
				t.Fatal(err)
			}
			if scenario == "committed" {
				status.Phase = "committed"
			}
			failure := errors.New("synthetic maintenance direction failure")
			previous := n.checkpointRunner
			reached := false
			n.checkpointRunner = func(ctx context.Context, binary string, arguments ...string) ([]byte, error) {
				if scenario == "status failure" && arguments[1] == "status" || scenario == "intent failure" && arguments[1] == "rollback-intent" {
					reached = true
					return nil, failure
				}
				return previous(ctx, binary, arguments...)
			}
			err := n.rollbackNativeHandoff(context.Background())
			if scenario == "committed" {
				if !errors.Is(err, recovery.ErrUpgradeCommitted) {
					t.Fatal("committed writes became eligible for supervisor rollback", err)
				}
			} else if !reached || !errors.Is(err, failure) {
				t.Fatal("supervisor rollback crossed a failed direction check", reached, err)
			}
			for _, call := range *calls {
				if call != "status" {
					t.Fatal("refused rollback ran a maintenance mutation", strings.Join(*calls, ","))
				}
			}
		})
	}
}

func TestNativeHandoffRetainsAuthorityAfterCommitOrCleanupFailure(t *testing.T) {
	for _, scenario := range []string{"commit", "cleanup"} {
		t.Run(scenario, func(t *testing.T) {
			n, journal, status, _ := nativeCheckpointFixture(t)
			n.dataDirectory = privateDirectory(t)
			n.supervisorVersion = journal.Target.Version
			journal.Checkpoint = status.ID
			if err := writeUpdateState(filepath.Dir(n.pending), filepath.Base(n.pending), journal); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(n.staged, n.binary); err != nil {
				t.Fatal(err)
			}
			state := nativeHandoff{Format: 1, Candidate: journal.Target.Version, Previous: journal.Source.Version, Schema: journal.Target.Schema, SourceSchema: journal.Source.Schema, Checkpoint: status.ID, Phase: "candidate"}
			if err := n.saveHandoff(state); err != nil {
				t.Fatal(err)
			}
			readyFixture(t, n, journal.Target.Version)
			retained := n.pending
			blocked := filepath.Join(n.dataDirectory, "blocked-cleanup")
			if err := os.Mkdir(blocked, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(blocked, "operator-note"), []byte("preserve me"), 0600); err != nil {
				t.Fatal(err)
			}
			failure := errors.New("synthetic candidate commit failure")
			committed, injected := false, false
			n.checkpointRunner = func(_ context.Context, binary string, arguments ...string) ([]byte, error) {
				switch arguments[1] {
				case "status":
					if committed && scenario == "cleanup" && !injected {
						injected = true
						n.pending = blocked
					}
					return json.Marshal(status)
				case "commit":
					if binary != n.binary {
						t.Fatal("handoff committed an executable other than the ready candidate")
					}
					if scenario == "commit" && !injected {
						injected = true
						return nil, failure
					}
					committed, status.Phase = true, "committed"
					return nil, nil
				default:
					t.Fatal("handoff attempted an unrelated maintenance mutation", arguments)
					return nil, failure
				}
			}
			agent := newAgent(n, n.dataDirectory)
			resumed, operationErr := n.resumeNativeHandoff(context.Background(), agent, n.dataDirectory)
			if !resumed || !injected || operationErr == nil || agent.snapshot().Phase == "complete" {
				t.Fatal("failed handoff reported completion", resumed, injected, operationErr)
			}
			if _, err := os.Stat(retained); err != nil {
				t.Fatal("failed handoff discarded the checkpoint journal", err)
			}
			if _, err := n.handoffState(); err != nil {
				t.Fatal("failed handoff discarded supervisor recovery authority", err)
			}
			if err := n.Close(); err != nil {
				t.Fatal(err)
			}
			n.pending = retained
			if resumed, err := n.resumeNativeHandoff(context.Background(), agent, n.dataDirectory); !resumed || err != nil {
				t.Fatal("retained handoff could not finish after failure recovery", resumed, err)
			}
			if status.Phase != "committed" || agent.snapshot().Phase != "complete" || agent.snapshot().Current != journal.Target.Version {
				t.Fatal("retried handoff lost its committed candidate identity", agent.snapshot())
			}
			for _, marker := range []string{retained, n.binary + ".update-handoff"} {
				if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("completed handoff retained unfinished authority", err)
				}
			}
			if err := n.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
