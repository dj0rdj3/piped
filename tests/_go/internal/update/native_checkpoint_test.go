package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"piped/internal/recovery"
)

func nativeCheckpointFixture(t *testing.T) (*nativeDeployment, nativeJournal, *recovery.UpgradeStatus, *[]string) {
	t.Helper()
	n := nativeFixture(t)
	current, err := n.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	journal := nativeJournal{Format: 1, Source: current, Target: Metadata{Version: "v1.0.1", Schema: strings.Repeat("b", 64)}, BackingUp: true}
	if err := os.Link(n.binary, n.previous); err != nil {
		t.Fatal(err)
	}
	executableFixture(t, n.staged, journal.Target.Version, journal.Target.Schema)
	if err := writeUpdateState(filepath.Dir(n.pending), filepath.Base(n.pending), journal); err != nil {
		t.Fatal(err)
	}
	status := &recovery.UpgradeStatus{ID: strings.Repeat("7", 64), Source: journal.Source.Version, Target: journal.Target.Version, SourceSchema: journal.Source.Schema, TargetSchema: journal.Target.Schema, Phase: "ready"}
	calls := &[]string{}
	n.checkpointRunner = func(ctx context.Context, binary string, arguments ...string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(arguments) < 2 || arguments[0] != "--action" {
			t.Fatal("maintenance command lost its fixed action", arguments)
		}
		*calls = append(*calls, arguments[1])
		switch arguments[1] {
		case "prepare":
			if binary != n.previous || !reflect.DeepEqual(arguments, []string{"--action", "prepare", "--target-version", "v1.0.1", "--target-schema", strings.Repeat("b", 64)}) {
				t.Fatal("backup did not use the retained source and verified target", binary, arguments)
			}
			return nil, nil
		case "status":
			return json.Marshal(status)
		case "restore":
			if binary != n.staged {
				t.Fatal("database restore did not run the verified candidate", binary)
			}
			return nil, nil
		default:
			t.Fatal("unexpected maintenance mutation", arguments)
			return nil, errors.New("unexpected action")
		}
	}
	return n, journal, status, calls
}

func TestNativeCheckpointBacksUpOfflineAndBindsRollbackToCandidateAndOperation(t *testing.T) {
	n, _, status, calls := nativeCheckpointFixture(t)
	ctx := context.Background()
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Backup(ctx); err == nil || len(*calls) != 0 {
		t.Fatal("backup ran while the application was still writing", err, *calls)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Backup(ctx); err != nil {
		t.Fatal(err)
	}
	journal, err := n.checkpointJournal()
	if err != nil || journal.Checkpoint != status.ID || !reflect.DeepEqual(*calls, []string{"prepare", "status"}) {
		t.Fatal("verified checkpoint was not durably bound before replacement", journal.Checkpoint, err, *calls)
	}
	if err := n.restoreCheckpoint(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*calls, []string{"prepare", "status", "status", "restore"}) {
		t.Fatal("rollback did not verify the checkpoint before restoring", *calls)
	}
	status.Phase = "committed"
	if err := n.restoreCheckpoint(ctx); !errors.Is(err, recovery.ErrUpgradeCommitted) {
		t.Fatal("native rollback could overwrite acknowledged writes", err)
	}
	if (*calls)[len(*calls)-1] != "status" {
		t.Fatal("committed checkpoint invoked restore", *calls)
	}
	status.Phase, status.ID = "ready", strings.Repeat("8", 64)
	if err := n.restoreCheckpoint(ctx); err == nil {
		t.Fatal("native rollback adopted another checkpoint operation")
	}
}

func TestNativeCheckpointRejectsUnverifiedOrMismatchedBackupBeforeReplacement(t *testing.T) {
	for _, scenario := range []string{"not ready", "wrong source", "wrong target", "wrong schema", "invalid operation", "prepare failure", "status failure", "malformed status", "missing status", "missing candidate"} {
		t.Run(scenario, func(t *testing.T) {
			n, _, status, _ := nativeCheckpointFixture(t)
			switch scenario {
			case "not ready":
				status.Phase = "creating"
			case "wrong source":
				status.Source = "v0.9.0"
			case "wrong target":
				status.Target = "v1.1.0"
			case "wrong schema":
				status.TargetSchema = strings.Repeat("c", 64)
			case "invalid operation":
				status.ID = "invalid"
			case "prepare failure", "status failure", "malformed status", "missing status":
				previous := n.checkpointRunner
				n.checkpointRunner = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
					if args[1]+" failure" == scenario {
						return nil, errors.New("maintenance failure")
					}
					if args[1] == "status" && scenario == "malformed status" {
						return []byte(`{"untrusted":true}`), nil
					}
					if args[1] == "status" && scenario == "missing status" {
						return []byte(`{}`), nil
					}
					return previous(ctx, binary, args...)
				}
			case "missing candidate":
				if err := os.Remove(n.staged); err != nil {
					t.Fatal(err)
				}
				if err := n.restoreCheckpoint(context.Background()); err == nil {
					t.Fatal("old code could restore a schema it did not know")
				}
				return
			}
			if err := n.Backup(context.Background()); err == nil {
				t.Fatal("unsafe backup was admitted", scenario)
			}
			journal, err := n.checkpointJournal()
			if err != nil || journal.Checkpoint != "" {
				t.Fatal("failed backup published a usable checkpoint", err)
			}
		})
	}
}

func TestNativeCheckpointJournalRefusesUnsafeFilesAndAmbiguousIdentities(t *testing.T) {
	for _, scenario := range []string{"format", "source", "target", "older target", "operation", "trailing JSON", "invalid JSON", "public file", "oversized", "symlink"} {
		t.Run(scenario, func(t *testing.T) {
			n, journal, _, _ := nativeCheckpointFixture(t)
			switch scenario {
			case "format":
				journal.Format = 2
			case "source":
				journal.Source.Schema = "invalid"
			case "target":
				journal.Target.Version = "unknown"
			case "older target":
				journal.Target.Version = "v0.9.0"
			case "operation":
				journal.Checkpoint = "invalid"
			}
			data, err := json.Marshal(journal)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "trailing JSON" {
				data = append(data, []byte(` {}`)...)
			} else if scenario == "invalid JSON" {
				data = []byte(`{`)
			} else if scenario == "oversized" {
				data = bytes.Repeat([]byte{' '}, 4097)
			}
			if err := os.WriteFile(n.pending, data, 0600); err != nil {
				t.Fatal(err)
			}
			if scenario == "public file" {
				if err := os.Chmod(n.pending, 0644); err != nil {
					t.Fatal(err)
				}
			} else if scenario == "symlink" {
				if err := os.Rename(n.pending, n.pending+".source"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(n.pending+".source", n.pending); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := n.checkpointJournal(); err == nil {
				t.Fatal("unsafe native checkpoint journal accepted", scenario)
			}
		})
	}
}

func TestNativeCheckpointRetainsLegacyRecoveryAndBoundsChildCommands(t *testing.T) {
	n := nativeFixture(t)
	if err := n.restoreCheckpoint(context.Background()); err != nil {
		t.Fatal("absent checkpoint blocked ordinary recovery", err)
	}
	if err := os.WriteFile(n.pending, []byte("v1.0.1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := n.restoreCheckpoint(context.Background()); err != nil {
		t.Fatal("legacy same-schema recovery was lost", err)
	}
	if err := n.Backup(context.Background()); err == nil {
		t.Fatal("new update could start using a legacy journal without a checkpoint")
	}
	n.checkpointRunner = nil // Exercise the real bounded child-command adapter.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := n.checkpointRun(ctx, n.binary, "--action", "status"); err == nil {
		t.Fatal("unresponsive maintenance child ignored its deadline")
	}
	if _, err := n.checkpointRun(context.Background(), filepath.Join(t.TempDir(), "absent"), "--action", "status"); err == nil {
		t.Fatal("failed maintenance child was acknowledged")
	}
}

func TestNativeHandoffSeparatesSchemasAndRequiresCheckpointForSchemaRecovery(t *testing.T) {
	n, state := preparedNativeHandoff(t)
	state.SourceSchema = strings.Repeat("b", 64)
	if err := n.saveHandoff(state); err != nil {
		t.Fatal(err)
	}
	if _, err := n.handoffState(); err == nil {
		t.Fatal("schema-changing recovery did not require a checkpoint")
	}
	state.Checkpoint = "invalid"
	if err := n.saveHandoff(state); err != nil {
		t.Fatal(err)
	}
	if _, err := n.handoffState(); err == nil {
		t.Fatal("malformed checkpoint operation was accepted")
	}
	state.Checkpoint = strings.Repeat("7", 64)
	if err := n.saveHandoff(state); err != nil {
		t.Fatal(err)
	}
	if _, err := n.handoffState(); err != nil {
		t.Fatal("backed-up transition could not retain distinct source and target schemas", err)
	}
	executableFixture(t, n.previous, state.Previous, state.SourceSchema)
	if err := n.validateHandoffBinaries(context.Background(), state); err != nil {
		t.Fatal("valid source and candidate identities were treated as one schema", err)
	}
	if err := removeJournal(n.pending); err != nil {
		t.Fatal(err)
	}
	journal, err := n.activeCheckpointJournal()
	if err != nil || journal.Source.Schema != state.SourceSchema || journal.Target.Schema != state.Schema || journal.Checkpoint != state.Checkpoint {
		t.Fatal("handoff lost database recovery authority after ordinary intent retirement", err)
	}
}

func TestNativeRecoveryRefusesDamagedJournalBeforeAnyMaintenance(t *testing.T) {
	n, _, _, calls := nativeCheckpointFixture(t)
	if err := os.WriteFile(n.pending, []byte(`{"format":1,"untrusted":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	for name, operation := range map[string]func(context.Context) error{
		"backup": n.Backup, "restore": n.restoreCheckpoint, "rollback intent": n.beginCheckpointRollback,
		"full restore": n.restore, "rollback": n.Rollback,
		"readiness": func(ctx context.Context) error { return n.Healthy(ctx, "v1.0.1") },
		"commit":    func(ctx context.Context) error { return n.commitCheckpoint(ctx, "v1.0.1") },
	} {
		t.Run(name, func(t *testing.T) {
			if err := operation(context.Background()); err == nil || len(*calls) != 0 {
				t.Fatal("damaged recovery identity admitted an executable mutation", err, *calls)
			}
		})
	}
}

func TestNativeRestorePublishesRecoveredOperationBeforeRestoringDatabase(t *testing.T) {
	n, _, status, calls := nativeCheckpointFixture(t)
	previous := n.checkpointRunner
	restored := false
	n.checkpointRunner = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[1] == "restore" {
			journal, err := n.checkpointJournal()
			if err != nil || journal.Checkpoint != status.ID {
				t.Fatal("database restore began without durable operation identity", journal.Checkpoint, err)
			}
			restored = true
		}
		return previous(ctx, binary, args...)
	}
	if err := n.restoreCheckpoint(context.Background()); err != nil || !restored || !reflect.DeepEqual(*calls, []string{"status", "restore"}) {
		t.Fatal("lost preparation acknowledgement did not reconcile before restoration", restored, *calls, err)
	}
}

func TestNativeMaintenanceCommandReturnsOnlyItsBoundedOutput(t *testing.T) {
	n := nativeFixture(t)
	n.checkpointRunner = nil
	binary := filepath.Join(privateDirectory(t), "maintenance")
	// This controlled executable checks argv/environment without a shell command
	// string being constructed by the updater. No real deployment data is read.
	program := "#!/bin/sh\n[ \"$1\" = update-checkpoint ] && [ \"$2\" = --action ] && [ \"$3\" = status ] && [ \"$PIPED_UPDATE_CHILD\" = 1 ] || exit 9\nprintf '%s' '{\"phase\":\"ready\"}'\n"
	if err := os.WriteFile(binary, []byte(program), 0700); err != nil {
		t.Fatal(err)
	}
	output, err := n.checkpointRun(context.Background(), binary, "--action", "status")
	if err != nil || string(output) != `{"phase":"ready"}` {
		t.Fatal("successful maintenance lost its fixed command, environment or output", string(output), err)
	}
}

func TestNativeCheckpointCommitRefusesChangedExecutableAndPropagatesFailure(t *testing.T) {
	for _, scenario := range []string{"wrong executable", "missing executable", "candidate command failure", "restored command failure", "rolled back command failure"} {
		t.Run(scenario, func(t *testing.T) {
			n, journal, status, calls := nativeCheckpointFixture(t)
			journal.Checkpoint = status.ID
			if err := writeUpdateState(filepath.Dir(n.pending), filepath.Base(n.pending), journal); err != nil {
				t.Fatal(err)
			}
			version := journal.Target.Version
			if scenario == "missing executable" || scenario == "candidate command failure" {
				if err := os.Remove(n.binary); err != nil {
					t.Fatal(err)
				}
				if scenario == "candidate command failure" {
					if err := os.Rename(n.staged, n.binary); err != nil {
						t.Fatal(err)
					}
				}
			} else if scenario == "restored command failure" || scenario == "rolled back command failure" {
				version = journal.Source.Version
				status.Phase = "restored"
				if scenario == "rolled back command failure" {
					status.Phase = "rolled_back"
				}
			}
			previous := n.checkpointRunner
			commitAttempted := false
			failure := errors.New("synthetic maintenance commit failure")
			n.checkpointRunner = func(ctx context.Context, binary string, arguments ...string) ([]byte, error) {
				if len(arguments) >= 2 && arguments[1] == "commit" {
					commitAttempted = true
					if binary != n.binary {
						t.Fatal("commit selected a retained executable instead of the ready application")
					}
					return nil, failure
				}
				return previous(ctx, binary, arguments...)
			}
			err := n.commitCheckpoint(context.Background(), version)
			if err == nil || len(*calls) != 1 || (*calls)[0] != "status" {
				t.Fatal("changed or failed executable was acknowledged as committed", err, *calls)
			}
			commandFailure := strings.HasSuffix(scenario, "command failure")
			if commitAttempted != commandFailure || commandFailure && !errors.Is(err, failure) {
				t.Fatal("commit skipped identity checks or swallowed its command failure", commitAttempted, err)
			}
			retained, readErr := n.checkpointJournal()
			if readErr != nil || retained.Checkpoint != status.ID {
				t.Fatal("failed commit discarded recovery authority", readErr)
			}
		})
	}
}

func TestNativeCheckpointRollbackRefusesCommitAndMissingRetainedExecutables(t *testing.T) {
	for _, scenario := range []string{"committed", "missing before status", "missing after status"} {
		t.Run(scenario, func(t *testing.T) {
			n, journal, status, calls := nativeCheckpointFixture(t)
			journal.Checkpoint = status.ID
			if err := writeUpdateState(filepath.Dir(n.pending), filepath.Base(n.pending), journal); err != nil {
				t.Fatal(err)
			}
			removeExecutables := func() {
				for _, path := range []string{n.binary, n.previous, n.staged} {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
			}
			if scenario == "committed" {
				status.Phase = "committed"
			} else if scenario == "missing before status" {
				removeExecutables()
			} else {
				previous := n.checkpointRunner
				n.checkpointRunner = func(ctx context.Context, binary string, arguments ...string) ([]byte, error) {
					output, err := previous(ctx, binary, arguments...)
					if arguments[1] == "status" {
						removeExecutables()
					}
					return output, err
				}
			}
			err := n.beginCheckpointRollback(context.Background())
			if err == nil || scenario == "committed" && !errors.Is(err, recovery.ErrUpgradeCommitted) {
				t.Fatal("unsafe checkpoint rollback was admitted", err)
			}
			for _, call := range *calls {
				if call != "status" {
					t.Fatal("refused rollback executed a maintenance mutation", *calls)
				}
			}
			if _, err := os.Stat(n.pending); err != nil {
				t.Fatal("refused rollback discarded its recovery journal", err)
			}
		})
	}
}

func TestLegacyNativeHandoffDoesNotInventCheckpointAuthority(t *testing.T) {
	n, state := preparedNativeHandoff(t)
	if state.Checkpoint != "" {
		t.Fatal("legacy handoff fixture unexpectedly has checkpoint authority")
	}
	if err := removeJournal(n.pending); err != nil {
		t.Fatal(err)
	}
	journal, err := n.activeCheckpointJournal()
	if err != nil || journal.Format != 0 || journal.Checkpoint != "" {
		t.Fatal("legacy same-schema handoff was assigned a new database capability", journal, err)
	}
}

func TestNativeCheckpointCommitAndRollbackUseTheVerifiedExecutable(t *testing.T) {
	n, journal, status, calls := nativeCheckpointFixture(t)
	journal.Checkpoint = status.ID
	if err := writeUpdateState(filepath.Dir(n.pending), filepath.Base(n.pending), journal); err != nil {
		t.Fatal(err)
	}
	previous := n.checkpointRunner
	n.checkpointRunner = func(ctx context.Context, binary string, arguments ...string) ([]byte, error) {
		if arguments[1] == "rollback-intent" || arguments[1] == "commit" {
			wanted := n.staged
			if arguments[1] == "commit" {
				wanted = n.binary
			}
			if binary != wanted {
				t.Fatal("maintenance used a different executable", arguments[1], binary)
			}
			*calls = append(*calls, arguments[1])
			return nil, nil
		}
		return previous(ctx, binary, arguments...)
	}
	if err := n.beginCheckpointRollback(context.Background()); err != nil {
		t.Fatal("verified rollback decision failed", err)
	}
	if !reflect.DeepEqual(*calls, []string{"status", "rollback-intent"}) {
		t.Fatal("rollback intent skipped identity validation", *calls)
	}
	if err := os.Rename(n.staged, n.binary); err != nil {
		t.Fatal(err)
	}
	readyFixture(t, n, journal.Target.Version)
	if err := n.commitCheckpoint(context.Background(), journal.Target.Version); err != nil {
		t.Fatal("verified candidate commit did not complete readiness", err)
	}
	if !reflect.DeepEqual(*calls, []string{"status", "rollback-intent", "status", "commit", "status"}) {
		t.Fatal("commit skipped private identity or repeated a mutation", *calls)
	}
}

func TestNativeCheckpointRestoreRequiresRetainedVerifiedCode(t *testing.T) {
	n, _, _, calls := nativeCheckpointFixture(t)
	for _, name := range []string{n.staged, n.binary, n.previous} {
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := n.restoreCheckpoint(context.Background()); err == nil || len(*calls) != 0 {
		t.Fatal("restore ran without code that could validate both schemas", err, *calls)
	}
	if _, err := os.Stat(n.pending); err != nil {
		t.Fatal("refused restore discarded its recovery journal", err)
	}
}

func TestNativePreparationRequiresReleaseProofBeforeChangingFiles(t *testing.T) {
	n := nativeFixture(t)
	current, err := n.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	stageFixture(t, n, "v1.0.1", current.Schema)
	if err := n.Prepare(context.Background(), Release{Version: "v1.0.1"}, current); err == nil {
		t.Fatal("native update accepted an unauthenticated release identity")
	}
	actual, err := n.Current(context.Background())
	if err != nil || actual != current {
		t.Fatal("unverified preparation changed the installed executable", err)
	}
	if _, err := os.Stat(n.pending); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unverified preparation published replacement authority", err)
	}
}

func TestNativeRollbackKeepsRecoveryAuthorityWhenSourceCommitFails(t *testing.T) {
	n, journal, status, _ := nativeCheckpointFixture(t)
	journal.Checkpoint = status.ID
	if err := writeUpdateState(filepath.Dir(n.pending), filepath.Base(n.pending), journal); err != nil {
		t.Fatal(err)
	}
	readyFixture(t, n, journal.Source.Version)
	previous := n.checkpointRunner
	failure := errors.New("synthetic source commit failure")
	commitReached := false
	n.checkpointRunner = func(ctx context.Context, binary string, arguments ...string) ([]byte, error) {
		switch arguments[1] {
		case "rollback-intent":
			return nil, nil
		case "restore":
			status.Phase = "restored"
			return nil, nil
		case "commit":
			commitReached = true
			return nil, failure
		default:
			return previous(ctx, binary, arguments...)
		}
	}
	if err := n.Rollback(context.Background()); !commitReached || !errors.Is(err, failure) {
		t.Fatal("failed source commit was acknowledged as a complete rollback", commitReached, err)
	}
	if _, err := os.Stat(n.pending); err != nil {
		t.Fatal("failed source commit discarded repeatable recovery authority", err)
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
}
