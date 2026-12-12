package update

import (
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"piped/internal/recovery"
)

var errNativeRefresh = errors.New("native supervisor refresh owns update completion")

type nativeHandoff struct {
	Format       int    `json:"format"`
	Candidate    string `json:"candidate"`
	Previous     string `json:"previous"`
	Schema       string `json:"schema"`
	SourceSchema string `json:"source_schema,omitempty"`
	Checkpoint   string `json:"checkpoint,omitempty"`
	Phase        string `json:"phase"`
}

func (n *nativeDeployment) handoffState() (nativeHandoff, error) {
	var state nativeHandoff
	if err := readUpdateState(filepath.Dir(n.binary), filepath.Base(n.binary)+".update-handoff", &state); err != nil {
		return state, err
	}
	candidate, candidateErr := parseVersion(state.Candidate)
	previous, previousErr := parseVersion(state.Previous)
	if state.Format != 1 || candidateErr != nil || previousErr != nil || !newer(candidate, previous) || (state.Phase != "candidate" && state.Phase != "rollback") {
		return state, errors.New("invalid native supervisor recovery intent")
	}
	if err := (Metadata{Version: state.Candidate, Schema: state.Schema}).validate(); err != nil {
		return state, err
	}
	if err := (Metadata{Version: state.Previous, Schema: state.previousSchema()}).validate(); err != nil {
		return state, err
	}
	if state.Checkpoint != "" {
		decoded, err := hex.DecodeString(state.Checkpoint)
		if err != nil || len(decoded) != 32 {
			return state, errors.New("invalid native supervisor checkpoint operation")
		}
	}
	if state.previousSchema() != state.Schema && state.Checkpoint == "" {
		return state, errors.New("schema-changing supervisor recovery has no verified checkpoint")
	}
	return state, nil
}

func (state nativeHandoff) previousSchema() string {
	if state.SourceSchema != "" {
		return state.SourceSchema
	}
	return state.Schema // Older handoffs were permitted only within one schema.
}

func (n *nativeDeployment) saveHandoff(state nativeHandoff) error {
	return writeUpdateState(filepath.Dir(n.binary), filepath.Base(n.binary)+".update-handoff", state)
}

func (n *nativeDeployment) prepareNativeHandoff(ctx context.Context, version string) error {
	current, err := n.Current(ctx)
	if err != nil {
		return err
	}
	previous, err := binaryMetadata(ctx, n.previous)
	if err != nil {
		return err
	}
	if current.Version != version || previous.Version != n.supervisorVersion {
		return errors.New("native supervisor identity changed; restart Piped before updating")
	}
	state := nativeHandoff{Format: 1, Candidate: current.Version, Previous: previous.Version, Schema: current.Schema, SourceSchema: previous.Schema, Phase: "candidate"}
	journal, err := n.checkpointJournal()
	if err != nil {
		return err
	}
	if journal.Format != 0 {
		if journal.Source != previous || journal.Target != current {
			return errors.New("native supervisor handoff differs from its verified checkpoint transition")
		}
		state.Checkpoint = journal.Checkpoint
	}
	if previous.Schema != current.Schema && state.Checkpoint == "" {
		return errors.New("schema-changing supervisor handoff requires a verified database checkpoint")
	}
	if err := n.saveHandoff(state); err != nil {
		return err
	}
	status := Status{Current: version, Managed: true, Phase: "checking", Message: "Refreshing the native updater supervisor."}
	return writeUpdateState(n.dataDirectory, progressName, status)
}

func (n *nativeDeployment) validateHandoffBinaries(ctx context.Context, state nativeHandoff) error {
	previous, err := binaryMetadata(ctx, n.previous)
	if err != nil {
		return err
	}
	current, err := n.Current(ctx)
	if err != nil {
		return err
	}
	expected := Metadata{Version: state.Candidate, Schema: state.Schema}
	if current.Version == state.Previous {
		expected = Metadata{Version: state.Previous, Schema: state.previousSchema()}
	}
	if previous.Version != state.Previous || previous.Schema != state.previousSchema() || current != expected {
		return errors.New("native supervisor recovery does not match the retained executables")
	}
	return nil
}

// The first server readiness check does not commit an update. After all old
// workers join, exec loads the new supervisor. Only that supervisor can perform
// the second startup/readiness check and commit both halves of the update.
func (n *nativeDeployment) resumeNativeHandoff(ctx context.Context, agent *Agent, directory string) (bool, error) {
	state, err := n.handoffState()
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	if err := n.validateHandoffBinaries(ctx, state); err != nil {
		return true, err
	}
	if state.Phase == "rollback" {
		if err := n.restore(ctx); err != nil {
			return true, err
		}
		if n.supervisorVersion != state.Previous {
			return true, errNativeRefresh
		}
	} else if n.supervisorVersion != state.Candidate {
		return true, errNativeRefresh
	}
	version, phase, message := state.Candidate, "complete", "Piped, its native updater and installed official plugins were updated successfully."
	if state.Phase == "rollback" {
		version, phase, message = state.Previous, "rolled_back", "The updated supervisor failed. The previous version has been restored."
	}
	err = n.Start(ctx)
	if err == nil {
		err = n.waitNativeReady(ctx, version)
	}
	if err != nil {
		if state.Phase == "rollback" || ctx.Err() != nil {
			return true, err
		}
		recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), updateMaintenanceTimeout)
		defer cancel()
		if err := n.rollbackNativeHandoff(recovery); err != nil {
			return true, err
		}
		return true, errNativeRefresh
	}
	if err := n.commitCheckpoint(ctx, version); err != nil {
		return true, err
	}
	if state.Phase == "candidate" {
		if err := pruneOfficialPlugins(directory, state.Previous, state.Candidate); err != nil {
			slog.Warn("could not remove older official plugin snapshots", "error", err)
		}
	}
	status := Status{Current: version, Managed: true, Phase: phase, Message: message}
	if err := writeUpdateState(directory, progressName, status); err != nil {
		return true, err
	}
	if state.Phase == "rollback" {
		cleanOfficialCandidate(directory, state.Previous, state.Candidate)
	}
	if err := removeJournal(n.pending); err != nil {
		return true, err
	}
	if err := removeJournal(n.binary + ".update-handoff"); err != nil {
		return true, err
	}
	agent.mu.Lock()
	agent.status = status
	agent.mu.Unlock()
	return true, nil
}

func (n *nativeDeployment) rollbackNativeHandoff(ctx context.Context) error {
	_, checkpoint, err := n.activeCheckpointStatus(ctx)
	if err != nil {
		return err
	}
	if checkpoint.Phase == "committed" {
		return recovery.ErrUpgradeCommitted
	}
	if err := n.beginCheckpointRollback(ctx); err != nil {
		return err
	}
	state, err := n.handoffState()
	if err != nil {
		return err
	}
	if err := n.validateHandoffBinaries(ctx, state); err != nil {
		return err
	}
	state.Phase = "rollback"
	if err := n.saveHandoff(state); err != nil {
		return err
	}
	if err := n.Stop(ctx); err != nil {
		return err
	}
	return n.restore(ctx)
}
