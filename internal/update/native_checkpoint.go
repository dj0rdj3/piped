package update

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
	"piped/internal/recovery"
)

type nativeJournal struct {
	Format     int      `json:"format"`
	Source     Metadata `json:"source"`
	Target     Metadata `json:"target"`
	Checkpoint string   `json:"checkpoint,omitempty"`
	BackingUp  bool     `json:"backing_up,omitempty"`
}

func (n *nativeDeployment) checkpointJournal() (nativeJournal, error) {
	var journal nativeJournal
	root, err := os.OpenRoot(filepath.Dir(n.pending))
	if err != nil {
		return journal, err
	}
	defer root.Close()
	name := filepath.Base(n.pending)
	info, err := root.Lstat(name)
	if err != nil {
		return journal, err
	}
	if info.Size() > 4096 || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return journal, errors.New("invalid native update recovery journal")
	}
	file, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return journal, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return journal, err
	}
	if !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
		return journal, errors.New("native checkpoint journal changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil {
		return journal, err
	}
	if len(data) > 4096 {
		return journal, errors.New("native checkpoint journal exceeds 4096 bytes")
	}
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		return journal, nil // Previous same-schema journals contained a release string.
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&journal); err != nil {
		return journal, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return journal, errors.New("invalid native checkpoint journal contents")
	}
	if journal.Format != 1 || journal.Source.validate() != nil || journal.Target.validate() != nil {
		return journal, errors.New("invalid native checkpoint release identity")
	}
	source, _ := parseVersion(journal.Source.Version)
	target, _ := parseVersion(journal.Target.Version)
	if !newer(target, source) {
		return journal, errors.New("native checkpoint does not advance the installed release")
	}
	if journal.Checkpoint != "" {
		decoded, err := hex.DecodeString(journal.Checkpoint)
		if err != nil || len(decoded) != 32 {
			return journal, errors.New("invalid native checkpoint operation")
		}
	}
	return journal, nil
}

func (n *nativeDeployment) checkpointRun(ctx context.Context, binary string, arguments ...string) ([]byte, error) {
	if n.checkpointRunner != nil {
		return n.checkpointRunner(ctx, binary, arguments...)
	}
	bounded, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	command := exec.CommandContext(bounded, binary, append([]string{"update-checkpoint"}, arguments...)...) // #nosec G204 G702 -- Verified retained executable, fixed maintenance command and validated release metadata; never a shell or secret arguments.
	command.Env, command.Stderr = n.env, os.Stderr
	output := &metadataOutput{}
	command.Stdout = output
	command.WaitDelay = time.Second
	if err := command.Run(); err != nil {
		return nil, err
	}
	return output.buffer.Bytes(), nil
}

func (n *nativeDeployment) checkpointStatus(ctx context.Context, binary string, journal nativeJournal) (recovery.UpgradeStatus, error) {
	data, err := n.checkpointRun(ctx, binary, "--action", "status")
	if err != nil {
		return recovery.UpgradeStatus{}, err
	}
	return decodeUpgradeStatus(data, journal.Source, journal.Target, journal.Checkpoint)
}

func (n *nativeDeployment) checkpointExecutable(ctx context.Context, journal nativeJournal) (string, error) {
	for _, path := range []string{n.staged, n.binary} {
		metadata, err := binaryMetadata(ctx, path)
		if err == nil && metadata == journal.Target {
			return path, nil
		}
	}
	// After schema restoration a second interruption may leave only old code.
	metadata, err := binaryMetadata(ctx, n.previous)
	if err == nil && metadata == journal.Source {
		return n.previous, nil
	}
	return "", errors.New("native checkpoint has no matching retained executable")
}

func (n *nativeDeployment) Backup(ctx context.Context) error {
	journal, err := n.checkpointJournal()
	if err != nil {
		return err
	}
	if journal.Format == 0 {
		return errors.New("new updates require a checkpoint-capable recovery journal")
	}
	n.mu.Lock()
	running := n.process != nil
	n.mu.Unlock()
	if running {
		return errors.New("the application must stop before its upgrade checkpoint")
	}
	journal.BackingUp = true
	if err := writeUpdateState(filepath.Dir(n.pending), filepath.Base(n.pending), journal); err != nil {
		return err
	}
	if _, err := n.checkpointRun(ctx, n.previous, "--action", "prepare", "--target-version", journal.Target.Version, "--target-schema", journal.Target.Schema); err != nil {
		return err
	}
	status, err := n.checkpointStatus(ctx, n.previous, journal)
	if err != nil {
		return err
	}
	decoded, decodeErr := hex.DecodeString(status.ID)
	if status.Phase != "ready" || decodeErr != nil || len(decoded) != 32 {
		return errors.New("native checkpoint was not verified before replacement")
	}
	journal.Checkpoint = status.ID
	return writeUpdateState(filepath.Dir(n.pending), filepath.Base(n.pending), journal)
}

func (n *nativeDeployment) restoreCheckpoint(ctx context.Context) error {
	journal, err := n.activeCheckpointJournal()
	if errors.Is(err, os.ErrNotExist) || err == nil && journal.Format == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	if !journal.BackingUp && journal.Checkpoint == "" {
		return nil // The old executable stopped before checkpoint creation began.
	}
	binary, err := n.checkpointExecutable(ctx, journal)
	if err != nil {
		return err
	}
	status, err := n.checkpointStatus(ctx, binary, journal)
	if err != nil || status.ID == "" {
		return err
	}
	if status.Phase == "committed" {
		return recovery.ErrUpgradeCommitted
	}
	if journal.Checkpoint == "" {
		journal.Checkpoint = status.ID
		if err := writeUpdateState(filepath.Dir(n.pending), filepath.Base(n.pending), journal); err != nil {
			return err
		}
	}
	if status.Phase == "ready" || status.Phase == "restoring" {
		metadata, err := binaryMetadata(ctx, binary)
		if err != nil || metadata != journal.Target {
			return errors.New("the verified candidate executable is required to restore an upgraded database")
		}
	}
	_, err = n.checkpointRun(ctx, binary, "--action", "restore")
	return err
}

func (n *nativeDeployment) activeCheckpointJournal() (nativeJournal, error) {
	journal, err := n.checkpointJournal()
	if !errors.Is(err, os.ErrNotExist) {
		return journal, err
	}
	state, err := n.handoffState()
	if err != nil {
		return journal, err
	}
	if state.Checkpoint == "" {
		return journal, nil
	}
	journal = nativeJournal{Format: 1, Source: Metadata{Version: state.Previous, Schema: state.previousSchema()}, Target: Metadata{Version: state.Candidate, Schema: state.Schema}, Checkpoint: state.Checkpoint, BackingUp: true}
	return journal, nil
}

func (n *nativeDeployment) activeCheckpointStatus(ctx context.Context) (nativeJournal, recovery.UpgradeStatus, error) {
	journal, err := n.activeCheckpointJournal()
	if errors.Is(err, os.ErrNotExist) || err == nil && journal.Format == 0 {
		return journal, recovery.UpgradeStatus{}, nil
	}
	if err != nil {
		return journal, recovery.UpgradeStatus{}, err
	}
	if journal.Checkpoint == "" {
		return journal, recovery.UpgradeStatus{}, nil
	}
	binary, err := n.checkpointExecutable(ctx, journal)
	if err != nil {
		return journal, recovery.UpgradeStatus{}, err
	}
	status, err := n.checkpointStatus(ctx, binary, journal)
	return journal, status, err
}

func (n *nativeDeployment) commitCheckpoint(ctx context.Context, version string) error {
	journal, status, err := n.activeCheckpointStatus(ctx)
	if err != nil || status.ID == "" {
		return err
	}
	current, err := n.Current(ctx)
	if err != nil {
		return err
	}
	expected := journal.Target
	if status.Phase == "restored" || status.Phase == "rolled_back" {
		expected = journal.Source
	}
	if current != expected || current.Version != version {
		return errors.New("native checkpoint commit does not match the ready executable")
	}
	_, err = n.checkpointRun(ctx, n.binary, "--action", "commit")
	if err != nil {
		return err
	}
	return n.waitNativeReady(ctx, version)
}

func (n *nativeDeployment) beginCheckpointRollback(ctx context.Context) error {
	journal, status, err := n.activeCheckpointStatus(ctx)
	if err != nil || status.ID == "" {
		return err
	}
	if status.Phase == "committed" {
		return recovery.ErrUpgradeCommitted
	}
	binary, err := n.checkpointExecutable(ctx, journal)
	if err != nil {
		return err
	}
	_, err = n.checkpointRun(ctx, binary, "--action", "rollback-intent")
	return err
}
